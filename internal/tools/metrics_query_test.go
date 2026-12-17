package tools

import (
	"maps"
	"net/url"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
)

const (
	argQuery = "query"
	argStep  = "step"

	promRangeRoute = "/promql/api/v1/query_range"
)

func queryArgs(query string, extra obj) obj {
	args := obj{argOrg: orgA, argApp: appOne, argQuery: query}
	maps.Copy(args, extra)

	return args
}

func TestQueryMetrics_PromQLInstant(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics))

	var out obj

	h.ok(toolQueryMetrics, queryArgs("max(cpu_usage_percent)", nil), &out)

	queries := promQueries(t, h)
	if len(queries) != 1 {
		t.Fatalf("queries = %q", queries)
	}

	for _, want := range []string{`owner_id="orga_1"`, `app_id="app_1"`, "max("} {
		if !strings.Contains(queries[0], want) {
			t.Errorf("sent query %q lacks %s", queries[0], want)
		}
	}

	if out["query"] != "max(cpu_usage_percent)" || out["note"] != queryNote {
		t.Errorf("output = %v", out)
	}

	if _, has := out["metric"]; has {
		t.Errorf("a PromQL answer carries a metric: %v", out)
	}

	if n := len(list(t, out, "series")); n != 1 {
		t.Errorf("series = %d", n)
	}
}

func TestQueryMetrics_PromQLRange(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics))

	var out obj

	h.ok(toolQueryMetrics, queryArgs("cpu_usage_percent", obj{argRange: "6h", argStep: "15m"}), &out)

	var rangeReqs int

	for _, r := range fakeOps(h, opPromQL) {
		if r.Path == promRangeRoute {
			rangeReqs++

			v, err := url.ParseQuery(r.RawQuery)
			if err != nil || v.Get("step") != "900" {
				t.Errorf("range request %q, err %v", r.RawQuery, err)
			}
		}
	}

	if rangeReqs != 1 {
		t.Fatalf("%d range requests, want 1", rangeReqs)
	}

	if out["step"] != "15m" || out["range"] != "6h" {
		t.Errorf("output = %v", out)
	}
}

func TestQueryMetrics_PromQLDefaultsRangeToOneHour(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics))

	var out obj

	h.ok(toolQueryMetrics, queryArgs("cpu_usage_percent", obj{argStep: "5m"}), &out)

	if out["range"] != defaultMetricRange {
		t.Errorf("range = %v, want %s", out["range"], defaultMetricRange)
	}
}

func TestQueryMetrics_PromQLRefusalsSendNothing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		args obj
		want func() string
	}{
		{"foreign app matcher", queryArgs(`cpu_usage_percent{app_id="app_2"}`, nil), nil},
		{"foreign owner matcher", queryArgs(`cpu_usage_percent{owner_id="orga_2"}`, nil), nil},
		{"regexp on the app", queryArgs(`cpu_usage_percent{app_id=~".+"}`, nil), nil},
		{"does not parse", queryArgs("cpu_usage_percent{", nil), nil},
		{"no selector", queryArgs("1 + 1", nil), nil},
		{"range without step", queryArgs("cpu_usage_percent", obj{argRange: "6h"}), nil},
		{"unknown step", queryArgs("cpu_usage_percent", obj{argStep: "2m"}), nil},
		{"unknown range", queryArgs("cpu_usage_percent", obj{argStep: "5m", argRange: "3h"}), nil},
		{"too many points", queryArgs("cpu_usage_percent", obj{argStep: "1m", argRange: "1h"}), nil},
		{"too long", queryArgs(strings.Repeat("cpu_usage_percent + ", 200)+"cpu_usage_percent", nil), nil},
		{"metric and query", queryArgs("cpu_usage_percent", obj{argMetric: metricCPU}), msgBadMetricsInput},
		{"neither", obj{argOrg: orgA, argApp: appOne}, msgBadMetricsInput},
		{"blank query", queryArgs("   ", nil), msgBadMetricsInput},
		{"step with metric", metricArgs(obj{argStep: "5m"}), msgBadMetricsInput},
		{"quote in the app id", queryArgs("cpu_usage_percent", obj{argApp: `app_1"} or {owner_id=~".+"`}), msgBadMetricsInput},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, withOnlyTools(toolQueryMetrics))

			got := h.failText(toolQueryMetrics, tc.args)
			if tc.want != nil && got != tc.want() {
				t.Errorf("refusal = %q, want %q", got, tc.want())
			}

			if tc.want == nil && !strings.HasPrefix(got, "invalid query: ") {
				t.Errorf("refusal = %q, want an invalid query message", got)
			}

			if strings.Contains(got, "orga_2") && !strings.Contains(strings.ToLower(got), "fixed by this connection") {
				t.Errorf("refusal does not explain itself: %q", got)
			}

			if n := len(fakeOps(h, opStatsToken)) + len(fakeOps(h, opPromQL)); n != 0 {
				t.Errorf("%d metrics requests for a refused call", n)
			}
		})
	}
}

func TestQueryMetrics_PromQLForeignSeriesDropped(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics), withFake(clevertest.WithForeignSeries()))

	var out obj

	res := h.ok(toolQueryMetrics, queryArgs("cpu_usage_percent", nil), &out)

	if text := resultText(res); strings.Contains(text, clevertest.ForeignAppID) || strings.Contains(text, "orga_foreign") {
		t.Errorf("a foreign series reached the output: %s", text)
	}

	if n := len(list(t, out, "series")); n != 1 {
		t.Errorf("series = %d, want 1", n)
	}
}

func TestQueryMetrics_PromQLRespectsTheSelection(t *testing.T) {
	t.Parallel()

	g := onlyGrant([]string{appOne}, []string{addonOne})
	g.MetricsEnabled = true

	h := newHarness(t, withOnlyTools(toolQueryMetrics), withGrant(g))

	h.ok(toolQueryMetrics, queryArgs("cpu_usage_percent", nil), nil)

	if got := h.failText(toolQueryMetrics, queryArgs("cpu_usage_percent", obj{argApp: appTwo})); got != msgNotGrantedResource {
		t.Errorf("refusal = %q, want %q", got, msgNotGrantedResource)
	}

	if n := len(fakeOps(h, opPromQL)); n != 1 {
		t.Errorf("%d queries, want only the granted one", n)
	}
}

func TestQueryMetrics_PromQLNeedsMetricsOn(t *testing.T) {
	t.Parallel()

	g := writeAll()
	g.MetricsEnabled = false

	h := newHarness(t, withGrant(g), withOnlyTools(toolQueryMetrics, toolListOrganisations))

	if got := h.failText(toolQueryMetrics, queryArgs("cpu_usage_percent", nil)); got != msgNotAvailable {
		t.Errorf("refusal = %q, want %q", got, msgNotAvailable)
	}

	if n := len(fakeOps(h, opStatsToken)) + len(fakeOps(h, opPromQL)); n != 0 {
		t.Errorf("%d metrics requests with metrics off", n)
	}
}

func TestListMetrics_TeachesPromQL(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListMetrics))

	var out obj

	res := h.ok(toolListMetrics, obj{}, &out)
	text := resultText(res)

	for _, want := range []string{"promql_name", "cpu_usage_percent", "steps", "15m", "query_rules", "example_queries", "owner_id"} {
		if !strings.Contains(text, want) {
			t.Errorf("list_metrics does not mention %q: %s", want, text)
		}
	}

	if examples, ok := out["example_queries"].([]any); !ok || len(examples) == 0 {
		t.Errorf("example_queries = %v", out["example_queries"])
	}

	if strings.Contains(text, "No grouping or aggregation option exists") {
		t.Error("list_metrics still says no aggregation exists")
	}
}

// Every example list_metrics gives must be a call query_metrics accepts, so the
// examples cannot drift from the metric names or the limits.
func TestListMetrics_ExamplesAreValidCalls(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics))

	examples := promQLExamples()
	if len(examples) == 0 {
		t.Fatal("no example")
	}

	for _, ex := range examples {
		args := queryArgs(ex.Query, nil)
		if ex.Range != "" {
			args[argRange] = ex.Range
		}

		if ex.Step != "" {
			args[argStep] = ex.Step
		}

		h.ok(toolQueryMetrics, args, nil)
	}

	if n := len(promQueries(t, h)); n != len(examples) {
		t.Errorf("%d queries reached the fake for %d examples", n, len(examples))
	}
}
