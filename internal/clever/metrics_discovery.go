package clever

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// GUESS block of the discovery: the label-values and metadata routes of the
// Prometheus-compatible proxy, and whether it honours match[] and limit.
const (
	// promQLLabelValuesPath lists the values of the __name__ label: the metric names.
	promQLLabelValuesPath = "/api/v1/label/__name__/values"
	// promQLMetadataPath lists help and type text per metric name.
	promQLMetadataPath = "/api/v1/metadata"
	// matchParam is the series selector that narrows a label-values request.
	matchParam = "match[]"
	// limitParam and limitPerMetricParam cap the answer of the two routes.
	limitParam          = "limit"
	limitPerMetricParam = "limit_per_metric"
)

const (
	// MaxMetricNames caps the names a listing returns: a name costs the assistant
	// context, and a proxy that ignores the match[] selector may answer with every
	// name the token sees.
	MaxMetricNames = 200
	// maxMetadataNames is the limit sent to the metadata route. The route cannot
	// be asked for a set of names, so the limit sits well above MaxMetricNames:
	// the names we hold must be among the answer.
	maxMetadataNames = 2000
	// maxMetricHelpRunes caps the help text kept per name: it is untrusted text
	// written by whoever feeds the proxy.
	maxMetricHelpRunes = 200
	// maxMetricNameLen bounds one name, as a PromQL identifier.
	maxMetricNameLen = 200
)

// metricNamePattern is what a metric name may be: a PromQL identifier. Anything
// else is dropped before it reaches the assistant or a query.
var metricNamePattern = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)

// metricTypes are the types Prometheus metadata may carry; any other text is dropped.
var metricTypes = []string{"counter", "gauge", "histogram", "gaugehistogram", "summary", "info", "stateset", "unknown"}

// MetricInfo is one metric name the proxy knows, with its type and help text when
// the metadata route answered. Help is untrusted text.
type MetricInfo struct {
	Name string
	Type string
	Help string
}

// MetricCatalog is the metric names visible for an organisation or a resource.
type MetricCatalog struct {
	Metrics []MetricInfo
	// Truncated is true when more than MaxMetricNames names were left.
	Truncated bool
	// HelpMissing is true when the metadata route failed: names are listed without
	// type and help.
	HelpMissing bool
}

// ListMetrics lists the metric names the proxy holds for one application or
// add-on, or, with kind grants.KindOrg and no resource id, for a whole
// organisation (which a selection of listed applications and add-ons refuses).
// Order of checks, none after a request except the add-on lookup: the metrics
// class and the organisation, the ids, the resource against the grant, then the
// token and the requests. The selector sent to the proxy narrows the answer; it
// is not the guard: the token and the grant are.
func (u *UserClient) ListMetrics(ctx context.Context, org string, kind grants.Kind, resourceID string) (MetricCatalog, error) {
	scope := DiscoveryResource
	if kind == grants.KindOrg {
		scope = DiscoveryOrganisation
	}

	cat, err := u.listMetrics(ctx, org, kind, resourceID)

	u.c.observer.MetricsDiscovery(scope, promQLResult(err))

	return cat, err
}

func (u *UserClient) listMetrics(ctx context.Context, org string, kind grants.Kind, resourceID string) (MetricCatalog, error) {
	token, matcher, err := u.discoveryTarget(ctx, org, kind, resourceID)
	if err != nil {
		return MetricCatalog{}, err
	}

	raw, err := u.c.sendMetrics(ctx, token, promQLLabelValuesPath, url.Values{
		matchParam: {matcher},
		limitParam: {strconv.Itoa(MaxMetricNames + 1)},
	})
	if err != nil {
		return MetricCatalog{}, err
	}

	names, truncated, err := parseMetricNames(raw)
	if err != nil {
		return MetricCatalog{}, err
	}

	cat := MetricCatalog{Truncated: truncated, Metrics: make([]MetricInfo, 0, len(names))}
	for _, n := range names {
		cat.Metrics = append(cat.Metrics, MetricInfo{Name: n})
	}

	if len(names) == 0 {
		return cat, nil
	}

	// The metadata route is not scoped by the token to a resource: it only
	// decorates names already listed, and a failure leaves them bare.
	meta, err := u.c.sendMetrics(ctx, token, promQLMetadataPath, url.Values{
		limitParam:          {strconv.Itoa(maxMetadataNames)},
		limitPerMetricParam: {"1"},
	})
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return MetricCatalog{}, &Error{Kind: KindUnreachable, Cause: cerr}
		}

		u.c.log.WarnContext(ctx, "clever metric metadata unavailable", ErrorAttr(err))

		cat.HelpMissing = true

		return cat, nil
	}

	if !applyMetadata(cat.Metrics, meta) {
		cat.HelpMissing = true
	}

	return cat, nil
}

// discoveryTarget runs the checks of a listing and returns the token and the
// series selector to send. The ids are written into the selector, so their shape
// is checked first.
func (u *UserClient) discoveryTarget(ctx context.Context, org string, kind grants.Kind, resourceID string) (token, matcher string, err error) {
	if kind == grants.KindOrg {
		if resourceID != "" {
			return "", "", grants.ErrInvalidRequest
		}

		if err := u.grant.Allows(grants.ClassMetrics, grants.Ref{Kind: grants.KindOrg, ID: org}); err != nil {
			return "", "", err //nolint:wrapcheck // callers match the grants errors with errors.Is.
		}

		if !idPattern.MatchString(org) {
			return "", "", grants.ErrInvalidRequest
		}

		token, err = u.orgStatsToken(ctx, org)

		return token, "{" + labelOwner + `="` + org + `"}`, err
	}

	id, err := u.checkMetricsTarget(ctx, org, kind, resourceID)
	if err != nil {
		return "", "", err
	}

	token, err = u.statsToken(ctx, org, kind, id)

	return token, "{" + labelOwner + `="` + org + `",` + labelApp + `="` + id + `"}`, err
}

// labelValuesAnswer is the Prometheus label-values answer (GUESS: the proxy's shape).
type labelValuesAnswer struct {
	Status string   `json:"status"`
	Data   []string `json:"data"`
}

// parseMetricNames keeps the valid names of a label-values answer, sorted and
// without duplicates, cut at MaxMetricNames. An invalid name is dropped, not an error.
func parseMetricNames(raw []byte) (names []string, truncated bool, err error) {
	var ans labelValuesAnswer
	if err := json.Unmarshal(raw, &ans); err != nil || ans.Status != "success" {
		return nil, false, &Error{Kind: KindMalformed}
	}

	for _, n := range ans.Data {
		if len(n) <= maxMetricNameLen && metricNamePattern.MatchString(n) {
			names = append(names, n)
		}
	}

	slices.Sort(names)

	names = slices.Compact(names)
	if len(names) > MaxMetricNames {
		names, truncated = names[:MaxMetricNames], true
	}

	return names, truncated, nil
}

// metadataAnswer is the Prometheus metadata answer (GUESS: the proxy's shape).
type metadataAnswer struct {
	Status string                         `json:"status"`
	Data   map[string][]metadataEntryWire `json:"data"`
}

type metadataEntryWire struct {
	Type string `json:"type"`
	Help string `json:"help"`
}

// applyMetadata fills the type and help of the listed names from a metadata
// answer and reports whether the answer had the expected shape. A name with no
// entry stays bare. The text is cut and stripped of invalid UTF-8; callers clean
// it further before showing it.
func applyMetadata(infos []MetricInfo, raw []byte) bool {
	var ans metadataAnswer
	if err := json.Unmarshal(raw, &ans); err != nil || ans.Status != "success" {
		return false
	}

	for i, info := range infos {
		entries := ans.Data[info.Name]
		if len(entries) == 0 {
			continue
		}

		if slices.Contains(metricTypes, entries[0].Type) {
			infos[i].Type = entries[0].Type
		}

		infos[i].Help = cutRunes(strings.ToValidUTF8(entries[0].Help, ""), maxMetricHelpRunes)
	}

	return true
}

// cutRunes returns s cut to at most n runes.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}

	return string([]rune(s)[:n])
}
