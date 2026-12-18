package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolListMetrics = "list_metrics"

	// listMetricsExtraCalls is what a listing costs beyond the pipeline's token,
	// which covers one of its three requests: the stats token mint, the name
	// listing and the metadata read.
	listMetricsExtraCalls = 2

	// scopeOrganisation and scopeResource say what a listing covers.
	scopeOrganisation = "organisation"
	scopeResource     = "resource"

	// promQLRulesHead tells the assistant how a query is accepted; the limits
	// follow, built from the code's constants (promQLRules).
	promQLRulesHead = "query is PromQL over the metric names listed here (MetricsQL functions parse too, but WITH templates are refused). Write no owner_id or app_id matcher: the server adds both to every selector, " +
		"and refuses a query that names another one. Without step the query is instant (use range selectors such as [1h]); with step it is a range query over range. " +
		"Label names such as instance come from Clever Cloud: read them from the series of a first answer before grouping by them. "

	// noHelpNote explains a listing whose names carry no type or help.
	noHelpNote = "Type and help text were not available; the names are still valid in a query."
)

// msgListNeedsResource answers a whole-organisation listing the connection's
// selection of applications and add-ons refuses.
func msgListNeedsResource() string {
	return "this connection reaches only some applications and add-ons, so metric names cannot be listed for the whole organisation; " +
		`name one: {"organisation_id":"orga_...","application_id":"app_..."} (or addon_id)`
}

type listMetricsInput struct {
	orgArg
	ApplicationID string `json:"application_id,omitempty" jsonschema:"application id from list_applications; leave out both ids to list the whole organisation"`
	AddonID       string `json:"addon_id,omitempty" jsonschema:"add-on id from list_addons; leave out both ids to list the whole organisation"`
}

type metricInfoItem struct {
	Name string `json:"name" jsonschema:"metric name to use in a PromQL query of query_metrics"`
	Type string `json:"type,omitempty" jsonschema:"gauge, counter or another Prometheus type, when Clever Cloud says"`
	Help string `json:"help,omitempty" jsonschema:"what the metric measures, as Clever Cloud words it; untrusted text"`
}

// promQLExample is one ready-to-send PromQL call: its query and, for a range
// query, its range and step.
type promQLExample struct {
	Query   string `json:"query"`
	Range   string `json:"range,omitempty" jsonschema:"set with step for a range query"`
	Step    string `json:"step,omitempty"`
	Meaning string `json:"meaning"`
}

type metricsListOutput struct {
	OrganisationID string           `json:"organisation_id"`
	ResourceID     string           `json:"resource_id,omitempty"`
	Scope          string           `json:"scope" jsonschema:"organisation or resource: what the names cover"`
	Metrics        []metricInfoItem `json:"metrics"`
	Count          int              `json:"count"`
	Truncated      bool             `json:"truncated" jsonschema:"true when only the first names are listed"`
	Note           string           `json:"note,omitempty"`
	Ranges         []string         `json:"ranges" jsonschema:"values of the range argument, shortest first"`
	// DefaultRange is used when the range argument is left out.
	DefaultRange string          `json:"default_range"`
	MaxRange     string          `json:"max_range" jsonschema:"the longest range query_metrics accepts"`
	Steps        []string        `json:"steps" jsonschema:"values of the step argument of a PromQL range query, shortest first"`
	QueryRules   string          `json:"query_rules" jsonschema:"how to write the query argument of query_metrics"`
	Examples     []promQLExample `json:"example_queries" jsonschema:"PromQL queries to adapt, built on the first listed name; each one is a valid set of arguments for query_metrics"`
}

func (o metricsListOutput) resultCount() int { return o.Count }

func registerListMetrics(s *Server) {
	register(s, Spec{
		Name:  toolListMetrics,
		Title: "List available metrics",
		Description: "Lists the metric names query_metrics can read, as Clever Cloud's metrics store holds them, with their type and help when known, plus the time ranges and steps allowed and example queries. " +
			"Call it before query_metrics, to write a PromQL query over real names. " +
			"Give organisation_id alone to list the names of the whole organisation, or add application_id or addon_id for one resource; " +
			"when the connection reaches only some applications and add-ons, the whole-organisation form is refused and one resource must be named. " +
			"Take organisation_id from list_organisations, application_id from list_applications and addon_id from list_addons. " +
			"Only available when the owner allowed metrics for this connection.",
		Access: Read,
		Class:  grants.ClassMetrics,
	}, func(ctx context.Context, c *clever.UserClient, in listMetricsInput) (metricsListOutput, error) {
		kind, id, err := parseListMetricsInput(in)
		if err != nil {
			return metricsListOutput{}, err
		}

		extra := listMetricsExtraCalls
		if kind == grants.KindAddon {
			extra += addonLookupCalls
		}

		if err := chargeExtra(ctx, extra); err != nil {
			return metricsListOutput{}, err
		}

		cat, err := c.ListMetrics(ctx, in.OrganisationID, kind, id)
		if errors.Is(err, grants.ErrResourceNotGranted) && kind == grants.KindOrg {
			return metricsListOutput{}, newToolError(msgListNeedsResource())
		}

		if err != nil {
			return metricsListOutput{}, err
		}

		return metricsListFrom(in.OrganisationID, kind, id, cat), nil
	})
}

// parseListMetricsInput validates the ids of a listing: none (the organisation),
// or exactly one resource.
func parseListMetricsInput(in listMetricsInput) (grants.Kind, string, error) {
	if err := in.valid(); err != nil {
		return "", "", err
	}

	switch {
	case in.ApplicationID == "" && in.AddonID == "":
		return grants.KindOrg, "", nil
	case in.ApplicationID != "" && in.AddonID == "" && validID(in.ApplicationID):
		return grants.KindApp, in.ApplicationID, nil
	case in.AddonID != "" && in.ApplicationID == "" && validID(in.AddonID):
		return grants.KindAddon, in.AddonID, nil
	}

	return "", "", newToolError(`invalid input: give no id for the whole organisation, or exactly one of application_id or addon_id; example: {"organisation_id":"orga_...","application_id":"app_..."}`)
}

func metricsListFrom(org string, kind grants.Kind, id string, cat clever.MetricCatalog) metricsListOutput {
	items := make([]metricInfoItem, 0, len(cat.Metrics))
	for _, m := range cat.Metrics {
		items = append(items, metricInfoItem{Name: clean(m.Name), Type: clean(m.Type), Help: clean(m.Help)})
	}

	out := metricsListOutput{
		OrganisationID: clean(org),
		ResourceID:     clean(id),
		Scope:          scopeResource,
		Metrics:        items,
		Count:          len(items),
		Truncated:      cat.Truncated,
		Ranges:         metricRangeNames(),
		DefaultRange:   defaultMetricRange,
		MaxRange:       longestRangeName(),
		Steps:          metricStepNames(),
		QueryRules:     promQLRules(),
		// Never nil: the output schema types it as an array.
		Examples: []promQLExample{},
	}

	if kind == grants.KindOrg {
		out.Scope = scopeOrganisation
	}

	if cat.HelpMissing {
		out.Note = noHelpNote
	}

	if len(items) > 0 {
		out.Examples = promQLExamples(items[0].Name)
	}

	return out
}

// promQLRules is the query rules with the limits the client enforces.
func promQLRules() string {
	return promQLRulesHead + fmt.Sprintf("At most %d characters; a range and step that give %d points or more are refused.", clever.MaxQueryLen, clever.MaxRangePoints)
}

// promQLExamples builds example calls on one listed name, so they never name a
// metric that does not exist. A test sends each one through the tool.
func promQLExamples(name string) []promQLExample {
	return []promQLExample{
		{Query: "max(" + name + ")", Meaning: "the highest value across series now (instant query)"},
		{Query: "max_over_time(" + name + "[6h])", Meaning: "the peak over the last six hours (instant query)"},
		{Query: "avg by (instance) (" + name + ")", Range: "6h", Step: "15m", Meaning: "the average of each instance over six hours (range query)"},
		{Query: "sum(" + name + ")", Range: "24h", Step: "1h", Meaning: "the total through the day (range query)"},
	}
}

// longestRangeName is the name of the longest range query_metrics accepts.
func longestRangeName() string {
	names := metricRangeNames()
	if len(names) == 0 {
		return ""
	}

	return names[len(names)-1]
}
