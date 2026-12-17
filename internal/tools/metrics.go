package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolQueryMetrics = "query_metrics"
	// metricsExtraCalls is what a metrics read costs beyond the pipeline's
	// token: the stats token mint, then the PromQL query.
	metricsExtraCalls = 1

	// maxSeriesLabels caps the extra labels shown per series: they are untrusted
	// text and a series with hundreds floods the context.
	maxSeriesLabels = 8
	// maxPointsPerSeries caps the points of one series. A query answers one
	// average per series today, so the cap only guards a proxy that returns more.
	maxPointsPerSeries = 60
)

// metricRanges maps the range argument to its duration; it is the whole list a
// call may use, so a range is always bounded (the longest is clever.MaxMetricsRange).
var metricRanges = map[string]time.Duration{
	"1h":  time.Hour,
	"6h":  6 * time.Hour,
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
}

const defaultMetricRange = "1h"

// metricSteps maps the step argument of a PromQL range query to its duration. A
// short list keeps the number of points of an answer predictable: the client
// refuses a range and step that give 60 points or more.
var metricSteps = map[string]time.Duration{
	"1m":  time.Minute,
	"5m":  5 * time.Minute,
	"15m": 15 * time.Minute,
	"1h":  time.Hour,
	"6h":  6 * time.Hour,
}

func metricStepNames() []string {
	names := make([]string, 0, len(metricSteps))
	for n := range metricSteps {
		names = append(names, n)
	}

	slices.SortFunc(names, func(a, b string) int { return cmpDuration(metricSteps[a], metricSteps[b]) })

	return names
}

// metricsExampleQuery is the PromQL example shown in errors and descriptions: a
// name from the metric list, with no owner_id or app_id matcher (the server adds them).
const metricsExampleQuery = "avg(cpu_usage_percent)"

// msgBadQuery explains a refused PromQL query: the reason (from the client, with
// untrusted text cleaned), the rules and an example.
func msgBadQuery(reason string) string {
	return fmt.Sprintf("invalid query: %s; write PromQL over the metric names of list_metrics without owner_id or app_id matchers (the server limits every selector to the resource), "+
		"and give step (%s) with range (%s) for a range query; example: "+
		`{"organisation_id":"orga_...","application_id":"app_...","query":"%s","range":"6h","step":"15m"}`,
		clean(reason), strings.Join(metricStepNames(), ", "), strings.Join(metricRangeNames(), ", "), metricsExampleQuery)
}

func metricRangeNames() []string {
	names := make([]string, 0, len(metricRanges))
	for n := range metricRanges {
		names = append(names, n)
	}

	slices.SortFunc(names, func(a, b string) int { return cmpDuration(metricRanges[a], metricRanges[b]) })

	return names
}

func cmpDuration(a, b time.Duration) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}

	return 0
}

func metricNameList() string {
	names := clever.MetricNames()
	parts := make([]string, len(names))

	for i, n := range names {
		parts[i] = string(n)
	}

	return strings.Join(parts, ", ")
}

// msgBadMetricsInput lists the valid metrics and ranges, with an example.
func msgBadMetricsInput() string {
	return fmt.Sprintf(`invalid input: give exactly one of application_id or addon_id, and either a metric among %s with a range among %s (default %s), `+
		`or a PromQL query (see list_metrics; add step for a range query); `+
		`example: {"organisation_id":"orga_...","application_id":"app_...","metric":"cpu","range":"1h"}`,
		metricNameList(), strings.Join(metricRangeNames(), ", "), defaultMetricRange)
}

type queryMetricsInput struct {
	orgArg
	ApplicationID string `json:"application_id,omitempty" jsonschema:"application id from list_applications; give this or addon_id"`
	AddonID       string `json:"addon_id,omitempty" jsonschema:"add-on id from list_addons; give this or application_id"`
	Metric        string `json:"metric,omitempty" jsonschema:"one of: cpu, memory, disk, network_in, network_out; give this or query"`
	Range         string `json:"range,omitempty" jsonschema:"1h (default), 6h, 24h or 7d: with metric the average is taken over this range; with query and step it is the window of the range query"`
	Query         string `json:"query,omitempty" jsonschema:"PromQL query instead of metric; use the metric names of list_metrics and no owner_id or app_id matcher, the server limits every selector to the resource"`
	Step          string `json:"step,omitempty" jsonschema:"with query: makes it a range query over range, one point per step: 1m, 5m, 15m, 1h or 6h; leave out for an instant query"`
}

type metricPoint struct {
	Time  string  `json:"time"`
	Value float64 `json:"value"`
}

type metricSeriesItem struct {
	Labels map[string]string `json:"labels,omitempty" jsonschema:"extra labels of the series; untrusted text"`
	Points []metricPoint     `json:"points"`
}

type metricsOutput struct {
	OrganisationID string             `json:"organisation_id"`
	ResourceID     string             `json:"resource_id"`
	Metric         string             `json:"metric,omitempty"`
	Query          string             `json:"query,omitempty" jsonschema:"the PromQL query as you sent it; the server added the resource matchers"`
	Range          string             `json:"range,omitempty"`
	Step           string             `json:"step,omitempty"`
	Series         []metricSeriesItem `json:"series"`
	Count          int                `json:"count"`
	Truncated      bool               `json:"truncated" jsonschema:"true when only the first series are listed"`
	Warning        string             `json:"warning,omitempty"`
	Note           string             `json:"note"`
}

func (o metricsOutput) resultCount() int { return o.Count }

const queryNote = "PromQL answer: one series per label set. An instant query has one point per series, a range query one point per step. Every selector was limited to this resource by the server."

const metricsNote = "Each point is the average over the range, one per series; the values are percentages for cpu, memory and disk and bytes per second for network_in and network_out."

func registerMetrics(s *Server) {
	registerListMetrics(s)

	register(s, Spec{
		Name:  toolQueryMetrics,
		Title: "Query metrics",
		Description: "Reads the metrics of one application or add-on, in one of two ways. " +
			"Simple: metric (cpu, memory, disk, network_in or network_out), averaged over a range of 1h, 6h, 24h or 7d. " +
			"PromQL: query, for anything else, such as a trend over time, one instance, a maximum or a rate; add step for a range query, one point per step. " +
			"Use it for \"is my app under load\" or \"is the disk filling up\". Give exactly one of application_id or addon_id. " +
			"In a PromQL query never write owner_id or app_id matchers: the server limits every selector to the resource. " +
			"Only available when the owner allowed metrics for this connection. " +
			"Call list_metrics first to see the metric names, units, ranges, steps and example queries. " +
			"Take organisation_id from list_organisations, application_id from list_applications and addon_id from list_addons.",
		Access: Read,
		Class:  grants.ClassMetrics,
	}, func(ctx context.Context, c *clever.UserClient, in queryMetricsInput) (metricsOutput, error) {
		req, err := parseMetricsInput(in)
		if err != nil {
			return metricsOutput{}, err
		}

		// The mint and the query, plus the add-on id lookup: charged as if the
		// stats token were not cached, which keeps the count an upper bound.
		extra := metricsExtraCalls
		if req.kind == grants.KindAddon {
			extra += addonLookupCalls
		}

		if err := chargeExtra(ctx, extra); err != nil {
			return metricsOutput{}, err
		}

		out := metricsOutput{OrganisationID: clean(in.OrganisationID), ResourceID: clean(req.id), Range: req.rangeName}

		var res clever.MetricsResult

		if req.query != "" {
			res, err = c.QueryPromQL(ctx, in.OrganisationID, req.kind, req.id, clever.PromQuery{Query: req.query, Range: metricRanges[req.rangeName], Step: metricSteps[req.stepName]})
			if errors.Is(err, clever.ErrInvalidQuery) {
				return metricsOutput{}, newToolError(msgBadQuery(strings.TrimPrefix(err.Error(), clever.ErrInvalidQuery.Error()+": ")))
			}

			out.Query, out.Step, out.Note = clean(req.query), req.stepName, queryNote
		} else {
			res, err = c.ResourceMetrics(ctx, in.OrganisationID, req.kind, req.id, req.metric, metricRanges[req.rangeName])
			out.Metric, out.Note = string(req.metric), metricsNote
		}

		if err != nil {
			return metricsOutput{}, err
		}

		out.Series = make([]metricSeriesItem, 0, len(res.Series))
		for _, sr := range res.Series {
			out.Series = append(out.Series, seriesItem(sr))
		}

		out.Count, out.Truncated = len(out.Series), res.Truncated

		if res.Dropped > 0 {
			out.Warning = strconv.Itoa(res.Dropped) + " series outside your selection were hidden"
		}

		return out, nil
	})
}

// metricsRequest is a validated query_metrics call: a templated metric, or a
// PromQL query with its optional step.
type metricsRequest struct {
	kind grants.Kind
	id   string
	// metric is set for a templated call, query for a PromQL one; never both.
	metric clever.Metric
	query  string
	// rangeName is always set; stepName only for a PromQL range query.
	rangeName string
	stepName  string
}

func parseMetricsInput(in queryMetricsInput) (metricsRequest, error) {
	var req metricsRequest

	if err := in.valid(); err != nil {
		return req, err
	}

	switch {
	case in.ApplicationID != "" && in.AddonID == "":
		req.kind, req.id = grants.KindApp, in.ApplicationID
	case in.AddonID != "" && in.ApplicationID == "":
		req.kind, req.id = grants.KindAddon, in.AddonID
	default:
		return req, newToolError(msgBadMetricsInput())
	}

	if !validID(req.id) {
		return req, newToolError(msgBadMetricsInput())
	}

	// Exactly one of metric and query.
	if (in.Metric == "") == (strings.TrimSpace(in.Query) == "") {
		return req, newToolError(msgBadMetricsInput())
	}

	req.rangeName = in.Range

	if in.Query != "" {
		return parsePromQLInput(in, req)
	}

	if in.Step != "" {
		return req, newToolError(msgBadMetricsInput())
	}

	metric, ok := clever.ParseMetric(in.Metric)
	if !ok {
		return req, newToolError(msgBadMetricsInput())
	}

	req.metric = metric

	if req.rangeName == "" {
		req.rangeName = defaultMetricRange
	}

	if _, ok := metricRanges[req.rangeName]; !ok {
		return req, newToolError(msgBadMetricsInput())
	}

	return req, nil
}

// parsePromQLInput validates the time arguments of a PromQL call. The query
// text itself is checked by the client, which owns the parser.
func parsePromQLInput(in queryMetricsInput, req metricsRequest) (metricsRequest, error) {
	req.query = in.Query

	switch {
	case in.Step == "" && in.Range != "":
		// A range without a step would be silently ignored by an instant query.
		return req, newToolError(msgBadQuery("range needs a step (instant queries take no range; write a range selector such as [1h] in the query)"))
	case in.Step == "":
		return req, nil
	}

	if _, ok := metricSteps[in.Step]; !ok {
		return req, newToolError(msgBadQuery("unknown step " + in.Step))
	}

	req.stepName = in.Step

	if req.rangeName == "" {
		req.rangeName = defaultMetricRange
	}

	if _, ok := metricRanges[req.rangeName]; !ok {
		return req, newToolError(msgBadQuery("unknown range " + req.rangeName))
	}

	return req, nil
}

// seriesItem copies a series with bounded, cleaned text.
func seriesItem(s clever.Series) metricSeriesItem {
	item := metricSeriesItem{Points: make([]metricPoint, 0, len(s.Points))}

	if len(s.Labels) > 0 {
		keys := make([]string, 0, len(s.Labels))
		for k := range s.Labels {
			keys = append(keys, k)
		}

		slices.Sort(keys)

		item.Labels = map[string]string{}

		for _, k := range keys[:min(len(keys), maxSeriesLabels)] {
			item.Labels[clean(k)] = clean(s.Labels[k])
		}
	}

	for _, p := range s.Points[:min(len(s.Points), maxPointsPerSeries)] {
		item.Points = append(item.Points, metricPoint{Time: p.Time.UTC().Format(time.RFC3339), Value: p.Value})
	}

	return item
}
