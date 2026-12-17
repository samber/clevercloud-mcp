package tools

import (
	"context"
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
	return fmt.Sprintf(`invalid input: give exactly one of application_id or addon_id, a metric among %s, and a range among %s (default %s); `+
		`example: {"organisation_id":"orga_...","application_id":"app_...","metric":"cpu","range":"1h"}`,
		metricNameList(), strings.Join(metricRangeNames(), ", "), defaultMetricRange)
}

type queryMetricsInput struct {
	orgArg
	ApplicationID string `json:"application_id,omitempty" jsonschema:"application id from list_applications; give this or addon_id"`
	AddonID       string `json:"addon_id,omitempty" jsonschema:"add-on id from list_addons; give this or application_id"`
	Metric        string `json:"metric" jsonschema:"one of: cpu, memory, disk, network_in, network_out"`
	Range         string `json:"range,omitempty" jsonschema:"1h (default), 6h, 24h or 7d: the average is taken over this range"`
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
	Metric         string             `json:"metric"`
	Range          string             `json:"range"`
	Series         []metricSeriesItem `json:"series"`
	Count          int                `json:"count"`
	Truncated      bool               `json:"truncated" jsonschema:"true when only the first series are listed"`
	Warning        string             `json:"warning,omitempty"`
	Note           string             `json:"note"`
}

func (o metricsOutput) resultCount() int { return o.Count }

const metricsNote = "Each point is the average over the range, one per series; the values are percentages for cpu, memory and disk and bytes per second for network_in and network_out."

func registerMetrics(s *Server) {
	registerListMetrics(s)

	register(s, Spec{
		Name:  toolQueryMetrics,
		Title: "Query metrics",
		Description: "Reads one metric (cpu, memory, disk, network_in or network_out) of one application or add-on, averaged over a range of 1h, 6h, 24h or 7d. " +
			"Use it for \"is my app under load\" or \"is the disk filling up\". Give exactly one of application_id or addon_id. " +
			"Only available when the owner allowed metrics for this connection. " +
			"Call list_metrics first to see the metrics, units and ranges it accepts. " +
			"Take organisation_id from list_organisations, application_id from list_applications and addon_id from list_addons.",
		Access: Read,
		Class:  grants.ClassMetrics,
	}, func(ctx context.Context, c *clever.UserClient, in queryMetricsInput) (metricsOutput, error) {
		kind, id, metric, rangeName, err := parseMetricsInput(in)
		if err != nil {
			return metricsOutput{}, err
		}

		// The mint and the query, plus the add-on id lookup: charged as if the
		// stats token were not cached, which keeps the count an upper bound.
		extra := metricsExtraCalls
		if kind == grants.KindAddon {
			extra += addonLookupCalls
		}

		if err := chargeExtra(ctx, extra); err != nil {
			return metricsOutput{}, err
		}

		res, err := c.ResourceMetrics(ctx, in.OrganisationID, kind, id, metric, metricRanges[rangeName])
		if err != nil {
			return metricsOutput{}, err
		}

		series := make([]metricSeriesItem, 0, len(res.Series))
		for _, sr := range res.Series {
			series = append(series, seriesItem(sr))
		}

		out := metricsOutput{
			OrganisationID: clean(in.OrganisationID),
			ResourceID:     clean(id),
			Metric:         string(metric),
			Range:          rangeName,
			Series:         series,
			Count:          len(series),
			Truncated:      res.Truncated,
			Note:           metricsNote,
		}

		if res.Dropped > 0 {
			out.Warning = strconv.Itoa(res.Dropped) + " series outside your selection were hidden"
		}

		return out, nil
	})
}

func parseMetricsInput(in queryMetricsInput) (kind grants.Kind, id string, metric clever.Metric, rangeName string, err error) {
	if err = in.valid(); err != nil {
		return kind, id, metric, rangeName, err
	}

	switch {
	case in.ApplicationID != "" && in.AddonID == "":
		kind, id = grants.KindApp, in.ApplicationID
	case in.AddonID != "" && in.ApplicationID == "":
		kind, id = grants.KindAddon, in.AddonID
	default:
		return kind, id, metric, rangeName, newToolError(msgBadMetricsInput())
	}

	if !validID(id) {
		return kind, id, metric, rangeName, newToolError(msgBadMetricsInput())
	}

	metric, ok := clever.ParseMetric(in.Metric)
	if !ok {
		return kind, id, metric, rangeName, newToolError(msgBadMetricsInput())
	}

	rangeName = in.Range
	if rangeName == "" {
		rangeName = defaultMetricRange
	}

	if _, ok := metricRanges[rangeName]; !ok {
		return kind, id, metric, rangeName, newToolError(msgBadMetricsInput())
	}

	return kind, id, metric, rangeName, nil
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
