package tools

import (
	"context"
	"fmt"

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

	// promQLRulesHead tells the assistant how a query is accepted; the limits
	// follow, built from the code's constants (promQLRules).
	promQLRulesHead = "query is PromQL over the promql_name values (MetricsQL functions parse too, but WITH templates are refused). Write no owner_id or app_id matcher: the server adds both to every selector, " +
		"and refuses a query that names another one. Without step the query is instant (use range selectors such as [1h]); with step it is a range query over range. " +
		"Label names such as instance come from Clever Cloud: read them from the series of a first answer before grouping by them. "

	// groupingNote says what the simple mode returns and where grouping lives.
	groupingNote = "With metric, each series is one average over the chosen range, as Clever Cloud labels it (per instance or per volume). " +
		"To group, aggregate, take a maximum or see a trend over time, send a PromQL query instead (query_rules, example_queries)."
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
	PromQLName    string   `json:"promql_name" jsonschema:"metric name to use in a PromQL query of query_metrics"`
	Unit          string   `json:"unit"`
	Meaning       string   `json:"meaning"`
	ResourceKinds []string `json:"resource_kinds" jsonschema:"what the metric can be read for"`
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
	Metrics []metricInfoItem `json:"metrics"`
	Count   int              `json:"count"`
	Ranges  []string         `json:"ranges" jsonschema:"values of the range argument, shortest first"`
	// DefaultRange is used when the range argument is left out.
	DefaultRange string          `json:"default_range"`
	MaxRange     string          `json:"max_range" jsonschema:"the longest range query_metrics accepts"`
	Steps        []string        `json:"steps" jsonschema:"values of the step argument of a PromQL range query, shortest first"`
	QueryRules   string          `json:"query_rules" jsonschema:"how to write the query argument of query_metrics"`
	Examples     []promQLExample `json:"example_queries" jsonschema:"PromQL queries to adapt; each one is a valid set of arguments for query_metrics"`
	Grouping     string          `json:"grouping"`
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
				Name: string(n), PromQLName: clever.MetricSeriesName(n), Unit: d.unit, Meaning: d.meaning,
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
			Steps:        metricStepNames(),
			QueryRules:   promQLRules(),
			Examples:     promQLExamples(),
		}, nil
	})
}

// promQLRules is the query rules with the limits the client enforces.
func promQLRules() string {
	return promQLRulesHead + fmt.Sprintf("At most %d characters; a range and step that give %d points or more are refused.", clever.MaxQueryLen, clever.MaxRangePoints)
}

// promQLExamples builds example calls from the metric list, so they never
// name a metric that does not exist. A test sends each one through the tool.
func promQLExamples() []promQLExample {
	cpu := clever.MetricSeriesName(clever.MetricCPU)
	mem := clever.MetricSeriesName(clever.MetricMemory)
	rx := clever.MetricSeriesName(clever.MetricNetworkIn)

	return []promQLExample{
		{Query: "max(" + cpu + ")", Meaning: "the busiest instance now (instant query)"},
		{Query: "max_over_time(" + mem + "[6h])", Meaning: "peak memory over the last six hours (instant query)"},
		{Query: "avg by (instance) (" + cpu + ")", Range: "6h", Step: "15m", Meaning: "cpu of each instance over six hours (range query)"},
		{Query: "sum(" + rx + ")", Range: "24h", Step: "1h", Meaning: "incoming traffic through the day (range query)"},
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
