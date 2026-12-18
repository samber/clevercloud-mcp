package tools

import (
	"context"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	argRange = "range"

	// cpuSeriesName is a metric name the fake proxy lists.
	cpuSeriesName = "cpu_usage_percent"

	opPromQL     = "promql_query"
	opStatsToken = "stats_token"
)

func metricArgs(extra obj) obj {
	args := obj{argOrg: orgA, argApp: appOne, argQuery: cpuSeriesName}
	maps.Copy(args, extra)

	return args
}

// promQueries returns the PromQL text of every query the fake received.
func promQueries(t *testing.T, h *harness) []string {
	t.Helper()

	var out []string

	for _, r := range fakeOps(h, opPromQL) {
		q, err := url.ParseQuery(r.RawQuery)
		if err != nil {
			t.Fatal(err)
		}

		out = append(out, q.Get("query"))
	}

	return out
}

func TestQueryMetrics_QueriesUseGrantIDs(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics))

	var out obj

	h.ok(toolQueryMetrics, metricArgs(nil), &out)

	queries := promQueries(t, h)

	if len(queries) != 1 || !strings.Contains(queries[0], `owner_id="orga_1"`) || !strings.Contains(queries[0], `app_id="app_1"`) {
		t.Fatalf("queries = %q, want one pinned to orga_1 and app_1", queries)
	}

	if series := list(t, out, "series"); len(series) != 1 {
		t.Errorf("series = %v", series)
	}

	// Anything the caller supplies that is not a granted id never reaches a query.
	for name, args := range map[string]obj{
		"quote in the app id": metricArgs(obj{argApp: `app_1"} or {owner_id=~".+"`}),
		"selector in the org": metricArgs(obj{argOrg: `orga_1",app_id=~".*`}),
		"free metric":         metricArgs(obj{argQuery: `up{app_id=~".+"}`}),
		"free range":          metricArgs(obj{argRange: "1h] or vector(1) #"}),
	} {
		h.failText(toolQueryMetrics, args)

		if n := len(promQueries(t, h)); n != 1 {
			t.Fatalf("%s: %d queries reached the fake, want only the first", name, n)
		}
	}
}

func TestQueryMetrics_AddonUsesItsPublicID(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics))

	h.ok(toolQueryMetrics, obj{argOrg: orgA, argAddon: realAddonID, argQuery: "mem_used_percent"}, nil)

	queries := promQueries(t, h)
	if len(queries) != 1 || !strings.Contains(queries[0], `app_id="`+addonOne+`"`) || strings.Contains(queries[0], "real_1") {
		t.Errorf("queries = %q, want the add-on's public id", queries)
	}
}

func TestQueryMetrics_ForeignSeriesDropped(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics), withFake(clevertest.WithForeignSeries()))

	var out obj

	res := h.ok(toolQueryMetrics, metricArgs(nil), &out)

	if series := list(t, out, "series"); len(series) != 1 {
		t.Errorf("series = %v, want only the requested application's", series)
	}

	if text := resultText(res); strings.Contains(text, clevertest.ForeignAppID) || strings.Contains(text, "orga_foreign") {
		t.Errorf("a foreign series reached the output: %s", text)
	}

	if want := "1 series outside your selection were hidden"; out["warning"] != want {
		t.Errorf("warning = %v, want %q", out["warning"], want)
	}
}

func TestQueryMetrics_DisabledMintsNoToken(t *testing.T) {
	t.Parallel()

	g := writeAll()
	g.MetricsEnabled = false

	h := newHarness(t, withGrant(g), withOnlyTools(toolQueryMetrics, toolListOrganisations))

	if slices.Contains(toolNames(t, h.session), toolQueryMetrics) {
		t.Error("query_metrics is listed with metrics off")
	}

	if got := h.failText(toolQueryMetrics, metricArgs(nil)); got != msgNotAvailable {
		t.Errorf("refusal = %q, want %q", got, msgNotAvailable)
	}

	if n := len(fakeOps(h, opStatsToken)) + len(fakeOps(h, opPromQL)); n != 0 {
		t.Errorf("%d stats requests reached the fake with metrics off", n)
	}

	// Below the registry gate, the client's wall refuses the same call.
	uc, err := h.clients.Client(context.Background(), testUserID, g)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := uc.QueryPromQL(context.Background(), orgA, grants.KindApp, appOne, clever.PromQuery{Query: cpuSeriesName}); err == nil {
		t.Error("the client served metrics with metrics off")
	}

	if n := len(fakeOps(h, opStatsToken)); n != 0 {
		t.Errorf("%d token requests from the wall-level call", n)
	}
}

func TestQueryMetrics_TokenNotSharedAcrossOrgs(t *testing.T) {
	t.Parallel()

	orgs := fixture()
	h := newHarness(t, withOnlyTools(toolQueryMetrics), withFixture(orgs))

	h.ok(toolQueryMetrics, metricArgs(nil), nil)
	h.ok(toolQueryMetrics, obj{argOrg: orgB, argApp: appForgn, argQuery: cpuSeriesName}, nil)

	mints := fakeOps(h, opStatsToken)
	if len(mints) != 2 || mints[0].Path == mints[1].Path {
		t.Fatalf("%d token requests %v, want one per organisation", len(mints), mints)
	}

	// The same organisation and resource again reuses its token.
	h.ok(toolQueryMetrics, metricArgs(obj{argQuery: "disk_used_percent"}), nil)

	if n := len(fakeOps(h, opStatsToken)); n != 2 {
		t.Errorf("%d token requests after a repeat, want 2", n)
	}

	if n := len(fakeOps(h, opPromQL)); n != 3 {
		t.Errorf("%d queries, want 3", n)
	}
}

func TestQueryMetrics_BadInputRefused(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics))

	text := h.failText(toolQueryMetrics, obj{argOrg: orgA, argApp: appOne})
	if text != msgBadMetricsInput() {
		t.Errorf("refusal = %q", text)
	}

	for _, want := range []string{strings.Join(metricStepNames(), ", "), strings.Join(metricRangeNames(), ", "), "example", toolListMetrics} {
		if !strings.Contains(text, want) {
			t.Errorf("refusal does not name %q: %s", want, text)
		}
	}

	if got := h.failText(toolQueryMetrics, obj{argOrg: orgA, argApp: appOne, argAddon: addonOne, argQuery: cpuSeriesName}); got != msgBadMetricsInput() {
		t.Errorf("both ids: %q", got)
	}

	// The removed simple mode is refused by the schema, not run.
	if res := h.call(toolQueryMetrics, obj{argOrg: orgA, argApp: appOne, "metric": "cpu"}); !res.IsError {
		t.Error("the removed metric argument was accepted")
	}

	if n := len(fakeOps(h, opStatsToken)) + len(fakeOps(h, opPromQL)); n != 0 {
		t.Errorf("%d metrics requests for refused calls", n)
	}
}

func TestQueryMetrics_ResourceSelection(t *testing.T) {
	t.Parallel()

	selection := func() grants.Grant {
		g := onlyGrant([]string{appOne}, []string{addonOne})
		g.MetricsEnabled = true

		return g
	}

	t.Run("a granted application is served with one mint", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, withOnlyTools(toolQueryMetrics), withGrant(selection()))

		var out obj

		h.ok(toolQueryMetrics, metricArgs(nil), &out)

		if n := len(list(t, out, "series")); n != 1 {
			t.Errorf("series = %d", n)
		}

		if n := len(fakeOps(h, opStatsToken)); n != 1 {
			t.Errorf("%d mints, want 1", n)
		}
	})

	t.Run("a granted add-on by its real id is served", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, withOnlyTools(toolQueryMetrics), withGrant(selection()))

		h.ok(toolQueryMetrics, obj{argOrg: orgA, argAddon: realAddonID, argQuery: cpuSeriesName}, nil)
	})

	t.Run("an ungranted application is refused with no mint", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, withOnlyTools(toolQueryMetrics), withGrant(selection()))

		if got := h.failText(toolQueryMetrics, metricArgs(obj{argApp: appTwo})); got != msgNotGrantedResource {
			t.Errorf("refusal = %q, want %q", got, msgNotGrantedResource)
		}

		if n := len(fakeOps(h, opStatsToken)) + len(fakeOps(h, opPromQL)); n != 0 {
			t.Errorf("%d metrics requests for an ungranted application", n)
		}
	})

	t.Run("an ungranted organisation is refused with no mint", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, withOnlyTools(toolQueryMetrics), withGrant(selection()))

		if got := h.failText(toolQueryMetrics, metricArgs(obj{argOrg: orgB, argApp: appForgn})); got != msgNotGrantedOrg {
			t.Errorf("refusal = %q, want %q", got, msgNotGrantedOrg)
		}

		if n := len(fakeOps(h, opStatsToken)); n != 0 {
			t.Errorf("%d mints", n)
		}
	})

	t.Run("foreign series are dropped", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t, withOnlyTools(toolQueryMetrics), withGrant(selection()), withFake(clevertest.WithForeignSeries()))

		var out obj

		res := h.ok(toolQueryMetrics, metricArgs(nil), &out)

		if n := len(list(t, out, "series")); n != 1 || strings.Contains(resultText(res), clevertest.ForeignAppID) {
			t.Errorf("series = %d in %s", n, resultText(res))
		}

		if out["warning"] != "1 series outside your selection were hidden" {
			t.Errorf("warning = %v", out["warning"])
		}
	})

	t.Run("metrics off under a selection is still refused with no mint", func(t *testing.T) {
		t.Parallel()

		g := selection()
		g.MetricsEnabled = false

		h := newHarness(t, withOnlyTools(toolQueryMetrics), withGrant(g))

		if got := h.failText(toolQueryMetrics, metricArgs(nil)); got != msgNotAvailable {
			t.Errorf("refusal = %q", got)
		}

		if n := len(fakeOps(h, opStatsToken)); n != 0 {
			t.Errorf("%d mints", n)
		}
	})
}

func TestQueryMetrics_StatsTokenNeverInOutputOrLogs(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolQueryMetrics), withLogLevel(slog.LevelDebug))

	res := h.ok(toolQueryMetrics, metricArgs(nil), nil)

	tokens := h.fake.IssuedMetricsTokens()
	if len(tokens) != 1 {
		t.Fatalf("%d tokens issued", len(tokens))
	}

	structured := resultText(res)
	logs := h.logs.String()

	for _, haystack := range []string{structured, logs} {
		if strings.Contains(haystack, tokens[0]) {
			t.Fatalf("the stats token appears in:\n%s", haystack)
		}
	}
}
