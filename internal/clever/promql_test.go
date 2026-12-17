package clever_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/VictoriaMetrics/metricsql"

	"github.com/samber/clevercloud-mcp/internal/clever"
)

// cpuSeries is a metric name the queries of these tests select.
const cpuSeries = "cpu_usage_percent"

// groupIsPinned reports whether one selector group carries exactly the granted
// owner_id and app_id equality and no other value of those two labels.
func groupIsPinned(group []metricsql.LabelFilter, org, id string) bool {
	owners, apps, foreign := 0, 0, 0

	for _, f := range group {
		switch {
		case isEquality(f, "owner_id", org):
			owners++
		case isEquality(f, "app_id", id):
			apps++
		case f.Label == "owner_id" || f.Label == "app_id":
			foreign++
		}
	}

	return owners == 1 && apps == 1 && foreign == 0
}

// isEquality reports whether f is the plain equality label="value".
func isEquality(f metricsql.LabelFilter, label, value string) bool {
	return f.Label == label && !f.IsNegative && !f.IsRegexp && f.Value == value
}

// pinnedGroups parses a scoped query and returns how many selector groups it
// holds and how many of them carry exactly the granted owner_id and app_id
// equality (and no other value of those two labels).
func pinnedGroups(t *testing.T, scoped, org, id string) (total, pinned int) {
	t.Helper()

	expr, err := metricsql.Parse(scoped)
	if err != nil {
		t.Fatalf("scoped query %q does not parse: %v", scoped, err)
	}

	metricsql.VisitAll(expr, func(e metricsql.Expr) {
		me, ok := e.(*metricsql.MetricExpr)
		if !ok {
			return
		}

		for _, group := range me.LabelFilterss {
			total++

			if groupIsPinned(group, org, id) {
				pinned++
			}
		}
	})

	return total, pinned
}

func TestScopeQuery_PinsEverySelector(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		query string
		// groups is the number of selector groups the scoped query must hold.
		groups int
	}{
		{"bare metric", cpuSeries, 1},
		{"with labels", `cpu_usage_percent{instance="i-1"}`, 1},
		{"own pinned matchers", `cpu_usage_percent{owner_id="orga_a",app_id="app_1"}`, 1},
		{"rollup", "avg_over_time(cpu_usage_percent[1h])", 1},
		{"aggregation", "sum by (instance) (rate(net_rx_bytes_rate[5m]))", 1},
		{"subquery", "max_over_time(rate(net_rx_bytes_rate[5m])[1h:5m])", 1},
		{"binary operands", "mem_used_percent / cpu_usage_percent", 2},
		{"or operator", "mem_used_percent or cpu_usage_percent", 2},
		{"or groups in braces", `{__name__="cpu_usage_percent",instance="a" or __name__="mem_used_percent",instance="b"}`, 2},
		{"empty braces", "{}", 1},
		{"name regexp", `{__name__=~".+"}`, 1},
		{"offset", "cpu_usage_percent offset 1h", 1},
		{"nested functions", "round(avg(cpu_usage_percent) + avg(mem_used_percent), 0.1)", 2},
		{"surrounding spaces", "  cpu_usage_percent  ", 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scoped, err := clever.ScopeQuery(tc.query, "orga_a", "app_1")
			if err != nil {
				t.Fatalf("ScopeQuery(%q) = %v", tc.query, err)
			}

			total, pinned := pinnedGroups(t, scoped, "orga_a", "app_1")
			if total != tc.groups || pinned != tc.groups {
				t.Errorf("ScopeQuery(%q) = %q: %d groups, %d pinned, want %d of each", tc.query, scoped, total, pinned, tc.groups)
			}
		})
	}
}

func TestScopeQuery_Refusals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		query string
	}{
		{"empty", ""},
		{"blank", "   \n\t"},
		{"too long", cpuSeries + strings.Repeat(" + cpu_usage_percent", clever.MaxQueryLen)},
		{"does not parse", "cpu_usage_percent{"},
		{"unbalanced paren", "sum(cpu_usage_percent"},
		{"no selector", "1 + 1"},
		{"foreign app", `cpu_usage_percent{app_id="app_other"}`},
		{"foreign owner", `cpu_usage_percent{owner_id="orga_other"}`},
		{"app regexp", `cpu_usage_percent{app_id=~".+"}`},
		{"owner regexp", `cpu_usage_percent{owner_id=~"orga_.*"}`},
		{"app regexp matching the grant", `cpu_usage_percent{app_id=~"app_1"}`},
		{"app negation", `cpu_usage_percent{app_id!="app_other"}`},
		{"foreign app in the second or group", `{__name__="cpu_usage_percent",app_id="app_1" or __name__="cpu_usage_percent",app_id="app_other"}`},
		{"foreign app in the second operand", `cpu_usage_percent or mem_used_percent{app_id="app_other"}`},
		{"foreign app in a subquery", `max_over_time(cpu_usage_percent{app_id="app_other"}[1h:5m])`},
		{"with template", "WITH (x = cpu_usage_percent) x + x"},
		{"with template, any case", "wIth (x = cpu_usage_percent) x"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scoped, err := clever.ScopeQuery(tc.query, "orga_a", "app_1")
			if !errors.Is(err, clever.ErrInvalidQuery) {
				t.Errorf("ScopeQuery(%q) = %q, %v; want ErrInvalidQuery", tc.query, scoped, err)
			}

			if scoped != "" {
				t.Errorf("a refused query returned text %q", scoped)
			}
		})
	}
}

func TestScopeQuery_RefusesUnsafeIDs(t *testing.T) {
	t.Parallel()

	cases := []struct{ name, org, id string }{
		{"quote in app", "orga_a", `app_1"} or {x="1`},
		{"quote in org", `o",x="`, "app_1"},
		{"empty app", "orga_a", ""},
		{"empty org", "", "app_1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := clever.ScopeQuery(cpuSeries, tc.org, tc.id); !errors.Is(err, clever.ErrInvalidQuery) {
				t.Errorf("err = %v, want ErrInvalidQuery", err)
			}
		})
	}
}

func TestScopeQuery_ParseErrorDoesNotEchoWholeQuery(t *testing.T) {
	t.Parallel()

	_, err := clever.ScopeQuery("cpu_usage_percent{"+strings.Repeat("x", 1500), "orga_a", "app_1")
	if err == nil {
		t.Fatal("no error")
	}

	if len(err.Error()) > 400 {
		t.Errorf("error is %d bytes: it quotes the query", len(err.Error()))
	}
}
