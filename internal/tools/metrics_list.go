package tools

import (
	"context"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolListMetrics = "list_metrics"

	// Resource kinds query_metrics accepts, as the assistant names them.
	resourceKindApplication = "application"
	resourceKindAddon       = "add-on"

	// unitPercent and unitBytesPerSecond are the units of the metric values.
	unitPercent        = "percent"
	unitBytesPerSecond = "bytes per second"

	// groupingNote says there is no group-by: every series is already one
	// average over the range, per instance or per volume as Clever Cloud labels it.
	groupingNote = "No grouping or aggregation option exists: each series is one average over the chosen range, and the series carry Clever Cloud's own labels."
)

// metricDescriptions explains each metric of clever.MetricNames in words and
// gives its unit. A test fails when a metric has no entry, so a new metric
// cannot reach the assistant undocumented.
var metricDescriptions = map[clever.Metric]struct{ unit, meaning string }{
	clever.MetricCPU:        {unitPercent, "processor use"},
	clever.MetricMemory:     {unitPercent, "memory in use"},
	clever.MetricDisk:       {unitPercent, "disk space in use"},
	clever.MetricNetworkIn:  {unitBytesPerSecond, "incoming network traffic"},
	clever.MetricNetworkOut: {unitBytesPerSecond, "outgoing network traffic"},
}

type listMetricsInput struct{}

type metricInfoItem struct {
	Name          string   `json:"name" jsonschema:"value of the metric argument of query_metrics"`
	Unit          string   `json:"unit"`
	Meaning       string   `json:"meaning"`
	ResourceKinds []string `json:"resource_kinds" jsonschema:"what the metric can be read for"`
}

type metricsListOutput struct {
	Metrics []metricInfoItem `json:"metrics"`
	Count   int              `json:"count"`
	Ranges  []string         `json:"ranges" jsonschema:"values of the range argument, shortest first"`
	// DefaultRange is used when the range argument is left out.
	DefaultRange string `json:"default_range"`
	MaxRange     string `json:"max_range" jsonschema:"the longest range query_metrics accepts"`
	Grouping     string `json:"grouping"`
}

func (o metricsListOutput) resultCount() int { return o.Count }

func registerListMetrics(s *Server) {
	register(s, Spec{
		Name:  toolListMetrics,
		Title: "List available metrics",
		Description: "Lists the metrics query_metrics can answer: each name with its unit, what it measures and whether it applies to applications or add-ons, plus the time ranges allowed and the grouping options. " +
			"Call it before query_metrics, to pick a valid metric and range. It reads no data and needs no ids. " +
			"Only available when the owner allowed metrics for this connection.",
		Access: Read,
		Class:  grants.ClassMetrics,
	}, func(context.Context, *clever.UserClient, listMetricsInput) (metricsListOutput, error) {
		names := clever.MetricNames()
		items := make([]metricInfoItem, 0, len(names))

		for _, n := range names {
			d := metricDescriptions[n]
			items = append(items, metricInfoItem{
				Name: string(n), Unit: d.unit, Meaning: d.meaning,
				ResourceKinds: []string{resourceKindApplication, resourceKindAddon},
			})
		}

		return metricsListOutput{
			Metrics:      items,
			Count:        len(items),
			Ranges:       metricRangeNames(),
			DefaultRange: defaultMetricRange,
			MaxRange:     longestRangeName(),
			Grouping:     groupingNote,
		}, nil
	})
}

// longestRangeName is the name of the longest range query_metrics accepts.
func longestRangeName() string {
	names := metricRangeNames()
	if len(names) == 0 {
		return ""
	}

	return names[len(names)-1]
}
