package tools

import (
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/limits"
)

// costBudget is the read budget the cost probe starts from: above every
// tool's cost, so the probe counts what one call spent.
const costBudget = 10

// readCost runs one call of tool with args under a fresh read budget, then
// counts how many plain reads still fit: the difference is what the call spent.
func readCost(t *testing.T, g grants.Grant, tool string, args obj) int {
	t.Helper()

	h := newHarness(t, withGrant(g), withFixture(logsFixture([]string{"x"}, []string{"y"})),
		withOnlyTools(tool, toolListOrganisations), withLimiter(limits.New(costBudget, testRateBudget)))

	h.ok(tool, args, nil)

	left := 0

	for range costBudget {
		if h.call(toolListOrganisations, obj{}).IsError {
			break
		}

		left++
	}

	return costBudget - left
}

// Every upstream call a tool makes is charged, so the global budget, which
// protects the shared OAuth consumer, counts what Clever Cloud sees.
func TestFanOutReads_PayEveryUpstreamCall(t *testing.T) {
	t.Parallel()

	metrics := readAll()
	metrics.MetricsEnabled = true

	cases := []struct {
		name string
		g    grants.Grant
		tool string
		args obj
		want int
	}{
		{"get_application: app and deployments", readAll(), toolGetApplication, obj{argOrg: orgA, argApp: appOne}, 2},
		{"list_env with linked add-ons", readAll(), toolListEnv, obj{argOrg: orgA, argApp: appOne, argLinked: true}, 2},
		{"list_env alone", readAll(), toolListEnv, obj{argOrg: orgA, argApp: appOne}, 1},
		{"get_addon: lookup and read", readAll(), toolGetAddon, obj{argOrg: orgA, argAddon: addonOne}, 2},
		{"query_metrics app: mint and query", metrics, toolQueryMetrics, obj{argOrg: orgA, argApp: appOne, argQuery: cpuSeriesName}, 2},
		{"query_metrics add-on: lookup, mint and query", metrics, toolQueryMetrics, obj{argOrg: orgA, argAddon: addonOne, argQuery: cpuSeriesName}, 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := readCost(t, tc.g, tc.tool, tc.args); got != tc.want {
				t.Errorf("cost = %d, want %d", got, tc.want)
			}
		})
	}
}

// A refused call costs no database read: the user's token is taken before
// the grant is loaded, so a looping client is bounded by its bucket.
func TestGate_RateLimitBeforeGrantRead(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withLimiter(limits.New(1, testRateBudget)))

	h.ok(toolListOrganisations, obj{}, nil)

	before := h.grants.readCount()

	if text := h.failText(toolListOrganisations, obj{}); !strings.HasPrefix(text, msgRateLimitedPrefix) {
		t.Fatalf("second call = %q, want a rate limit", text)
	}

	if _, err := h.session.ListTools(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "rate") {
		t.Fatalf("tools/list err = %v, want a rate limit", err)
	}

	if n := h.grants.readCount() - before; n != 0 {
		t.Fatalf("%d grant read(s) after the budget ran out", n)
	}
}

// Ids are checked at the tool boundary: a huge or odd id never reaches a
// signed URL.
func TestTools_RefuseMalformedIDs(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 129)

	cases := map[string]struct {
		tool string
		args obj
	}{
		"long organisation":   {toolListApplications, obj{argOrg: long}},
		"slash in app":        {toolGetApplication, obj{argOrg: orgA, argApp: "app/../x"}},
		"space in add-on":     {toolGetAddon, obj{argOrg: orgA, argAddon: "addon 1"}},
		"quote in logs app":   {toolGetLogs, obj{argOrg: orgA, argApp: `a"b`}},
		"long metrics add-on": {toolQueryMetrics, obj{argOrg: orgA, argAddon: long, argQuery: cpuSeriesName}},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := readAll()
			g.MetricsEnabled = true

			h := newHarness(t, withGrant(g), withOnlyTools(tc.tool))

			h.failText(tc.tool, tc.args)

			if n := len(h.fake.Requests()); n != 0 {
				t.Fatalf("%d request(s) reached Clever Cloud", n)
			}
		})
	}

	// Redeploy items too.
	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy))
	h.failText(toolRedeploy, items(item(orgA, long)))

	if n := len(h.fake.Requests()); n != 0 {
		t.Fatalf("redeploy: %d request(s) reached Clever Cloud", n)
	}
}
