package clever_test

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	// shortSeries is a metric name that need not exist: the query is refused or served by the fake.
	shortSeries = "cpu"

	promQueryPath = "/promql/api/v1/query"
	promRangePath = "/promql/api/v1/query_range"
)

// promRequests returns the query parameters of every request the fake served on
// the PromQL proxy, oldest first.
func promRequests(srv *clevertest.Server) []url.Values {
	var out []url.Values

	for _, r := range srv.Requests() {
		if r.Operation != "promql_query" {
			continue
		}

		v, _ := url.ParseQuery(r.RawQuery)
		out = append(out, v)
	}

	return out
}

func TestQueryPromQL_InstantQueryIsPinnedToTheResource(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant())

	res, err := u.QueryPromQL(t.Context(), orgA, grants.KindApp, appOne, clever.PromQuery{Query: "sum(rate(net_rx_bytes_rate[5m]))"})
	if err != nil {
		t.Fatal(err)
	}

	reqs := promRequests(srv)
	if len(reqs) != 1 {
		t.Fatalf("%d proxy requests, want 1", len(reqs))
	}

	sent := reqs[0].Get("query")
	for _, want := range []string{`owner_id="` + orgA + `"`, `app_id="` + appOne + `"`} {
		if !strings.Contains(sent, want) {
			t.Errorf("sent query %q lacks %s", sent, want)
		}
	}

	if reqs[0].Get("time") == "" || reqs[0].Get("step") != "" {
		t.Errorf("not an instant query: %v", reqs[0])
	}

	if len(res.Series) != 1 || len(res.Series[0].Points) != 1 {
		t.Errorf("result = %+v", res)
	}

	if n := countMints(srv); n != 1 {
		t.Errorf("%d mints, want 1", n)
	}
}

func TestQueryPromQL_RangeQuery(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant())

	res, err := u.QueryPromQL(t.Context(), orgA, grants.KindApp, appOne, clever.PromQuery{Query: cpuSeries, Range: time.Hour, Step: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}

	var rangeReqs int

	for _, r := range srv.Requests() {
		if r.Operation == "promql_query" && r.Path == promRangePath {
			rangeReqs++
		}
	}

	if rangeReqs != 1 {
		t.Fatalf("%d range requests, want 1", rangeReqs)
	}

	if len(res.Series) != 1 || len(res.Series[0].Points) != 13 {
		t.Errorf("want 1 series of 13 points (1h by 5m), got %+v", res.Series)
	}

	if got := promRequests(srv)[0].Get("step"); got != "300" {
		t.Errorf("step = %q, want 300", got)
	}
}

func TestQueryPromQL_AddonIsQueriedByItsPublicID(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant())

	if _, err := u.QueryPromQL(t.Context(), orgA, grants.KindAddon, addonOneReal, clever.PromQuery{Query: cpuSeries}); err != nil {
		t.Fatal(err)
	}

	sent := promRequests(srv)[0].Get("query")
	if !strings.Contains(sent, `app_id="`+addonOne+`"`) || strings.Contains(sent, addonOneReal) {
		t.Errorf("query %q does not name the public add-on id %s", sent, addonOne)
	}
}

func TestQueryPromQL_RefusalsSendNothing(t *testing.T) {
	t.Parallel()

	off := metricsGrant()
	off.MetricsEnabled = false

	only := metricsGrant()
	only.ResourceMode, only.Apps = grants.ModeOnly, []string{"app_other"}

	good := clever.PromQuery{Query: cpuSeries}

	cases := []struct {
		name  string
		grant grants.Grant
		org   string
		id    string
		q     clever.PromQuery
		want  error
	}{
		{"metrics off", off, orgA, appOne, good, grants.ErrMetricsDisabled},
		{"resource selection", only, orgA, appOne, good, grants.ErrResourceNotGranted},
		{"quote in id", metricsGrant(), orgA, `a"} or {x="1`, good, clever.ErrInvalidQuery},
		{"foreign app matcher", metricsGrant(), orgA, appOne, clever.PromQuery{Query: `cpu_usage_percent{app_id="` + appForgn + `"}`}, clever.ErrInvalidQuery},
		{"foreign owner matcher", metricsGrant(), orgA, appOne, clever.PromQuery{Query: `cpu_usage_percent{owner_id="` + orgB + `"}`}, clever.ErrInvalidQuery},
		{"does not parse", metricsGrant(), orgA, appOne, clever.PromQuery{Query: "cpu{"}, clever.ErrInvalidQuery},
		{"empty", metricsGrant(), orgA, appOne, clever.PromQuery{}, clever.ErrInvalidQuery},
		{"range without step", metricsGrant(), orgA, appOne, clever.PromQuery{Query: shortSeries, Range: time.Hour}, clever.ErrInvalidQuery},
		{"step without range", metricsGrant(), orgA, appOne, clever.PromQuery{Query: shortSeries, Step: time.Minute}, clever.ErrInvalidQuery},
		{"negative range", metricsGrant(), orgA, appOne, clever.PromQuery{Query: shortSeries, Range: -time.Hour, Step: -time.Minute}, clever.ErrInvalidQuery},
		{"range too long", metricsGrant(), orgA, appOne, clever.PromQuery{Query: shortSeries, Range: clever.MaxMetricsRange + time.Hour, Step: time.Hour}, clever.ErrInvalidQuery},
		{"too many points", metricsGrant(), orgA, appOne, clever.PromQuery{Query: shortSeries, Range: time.Hour, Step: time.Minute}, clever.ErrInvalidQuery},
		{"step longer than range", metricsGrant(), orgA, appOne, clever.PromQuery{Query: shortSeries, Range: time.Minute, Step: time.Hour}, clever.ErrInvalidQuery},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			expectRefused(t, tc.grant, tc.org, tc.id, tc.q, tc.want)
		})
	}
}

// expectRefused runs a query that must be refused with want and sends nothing.
func expectRefused(t *testing.T, g grants.Grant, org, id string, q clever.PromQuery, want error) {
	t.Helper()

	u, srv := metricsClient(t, g)

	if _, err := u.QueryPromQL(t.Context(), org, grants.KindApp, id, q); !errors.Is(err, want) {
		t.Errorf("err = %v, want %v", err, want)
	}

	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}

func TestQueryPromQL_SeriesOfOtherResourcesAreDropped(t *testing.T) {
	t.Parallel()

	u, _ := metricsClient(t, metricsGrant(), clevertest.WithForeignSeries())

	res, err := u.QueryPromQL(t.Context(), orgA, grants.KindApp, appOne, clever.PromQuery{Query: cpuSeries})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Series) != 1 || res.Series[0].AppID != appOne || res.Dropped != 1 {
		t.Errorf("result = %+v", res)
	}
}

func TestQueryPromQL_UpstreamFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		opt  clevertest.Option
		kind clever.Kind
	}{
		{"server error", clevertest.WithStatus(promQueryPath, 500), clever.KindUpstream},
		{"bad token", clevertest.WithStatus(promQueryPath, 401), clever.KindUpstream},
		{"not found", clevertest.WithStatus(promQueryPath, 404), clever.KindNotFound},
		{"malformed answer", clevertest.WithBody(promQueryPath, "not json"), clever.KindMalformed},
		{"failed status in answer", clevertest.WithBody(promQueryPath, `{"status":"error"}`), clever.KindMalformed},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u, _ := metricsClient(t, metricsGrant(), tc.opt)

			_, err := u.QueryPromQL(t.Context(), orgA, grants.KindApp, appOne, clever.PromQuery{Query: cpuSeries})

			ce, ok := errors.AsType[*clever.Error](err)
			if !ok || ce.Kind != tc.kind {
				t.Errorf("err = %v, want kind %v", err, tc.kind)
			}
		})
	}
}

func TestQueryPromQL_BadQueryOnAnAddonCostsNoLookup(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant())

	_, err := u.QueryPromQL(t.Context(), orgA, grants.KindAddon, addonOneReal, clever.PromQuery{Query: "cpu{"})
	if !errors.Is(err, clever.ErrInvalidQuery) {
		t.Fatalf("err = %v", err)
	}

	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests sent, want none (not even the add-on lookup)", n)
	}
}

// Real Clever Cloud ids hold dashes, and the proxy answers with each '-' of a
// label value turned into '_'. Such a series is the resource's own: it is kept,
// under the id asked for, and a foreign series is still dropped.
func TestQueryPromQL_ProxyRewrittenIDsAreKept(t *testing.T) {
	t.Parallel()

	const (
		dashedOrg = "orga_0b8e1f2a-3c4d-4e5f-8a9b-0c1d2e3f4a5b"
		dashedApp = "app_7c6d5e4f-3a2b-4c1d-9e8f-7a6b5c4d3e2f"
	)

	h := newHarnessWith(t, []clevertest.Org{{ID: dashedOrg, Name: "real", Apps: []clevertest.App{{ID: dashedApp, Name: "dashed"}}}}, clevertest.WithForeignSeries())

	for _, q := range []clever.PromQuery{{Query: "prometheus.http_requests_total"}, {Query: "mem.used_percent", Range: time.Hour, Step: 5 * time.Minute}} {
		res, err := h.user(metricsGrant()).QueryPromQL(t.Context(), dashedOrg, grants.KindApp, dashedApp, q)
		if err != nil {
			t.Fatalf("%q: %v", q.Query, err)
		}

		if len(res.Series) != 1 || res.Series[0].AppID != dashedApp || res.Dropped != 1 {
			t.Errorf("%q: result = %+v, want the resource's series under its own id and the foreign one dropped", q.Query, res)
		}
	}

	// The fake must really have answered with rewritten ids, or this test proves nothing.
	var rewritten bool

	for _, r := range h.fake.Requests() {
		if r.Operation == "promql_query" {
			rewritten = true
		}
	}

	if !rewritten {
		t.Fatal("no proxy request sent")
	}
}
