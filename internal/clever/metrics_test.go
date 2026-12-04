package clever_test

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

func metricsClient(t *testing.T, g grants.Grant, opts ...clevertest.Option) (*clever.UserClient, *clevertest.Server) {
	t.Helper()

	srv := clevertest.New(t, opts...)
	cred := srv.AddUser(testUser, []clevertest.Org{
		{ID: orgA, Name: "A", Apps: []clevertest.App{{ID: appOne, Name: "site"}}, Addons: []clevertest.Addon{{ID: addonOne, RealID: addonOneReal, Name: "db"}}},
		{ID: orgB, Name: "B", Apps: []clevertest.App{{ID: appForgn, Name: "other"}}},
	})
	c := clever.New(clever.Config{BaseURL: srv.URL(), MetricsURL: srv.MetricsURL(), Consumer: srv.Consumer(), Log: slog.New(slog.DiscardHandler)})

	return c.For(cred, g), srv
}

func metricsGrant() grants.Grant {
	return grants.Grant{UserID: testUser, ClientID: "client_1", Access: grants.AccessRead, OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll, MetricsEnabled: true}
}

func countOps(srv *clevertest.Server, op string) int {
	n := 0

	for _, r := range srv.Requests() {
		if r.Operation == op {
			n++
		}
	}

	return n
}

func TestMetrics_TokenIsReusedPerOrgAndResource(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant())

	for range 3 {
		if _, err := u.Metrics(t.Context(), orgA, appOne, clever.MetricCPU, time.Hour); err != nil {
			t.Fatal(err)
		}
	}

	if n := countOps(srv, "stats_token"); n != 1 {
		t.Errorf("%d token requests for 3 queries, want 1", n)
	}

	if _, err := u.Metrics(t.Context(), orgB, appForgn, clever.MetricCPU, time.Hour); err != nil {
		t.Fatal(err)
	}

	if n := countOps(srv, "stats_token"); n != 2 {
		t.Errorf("%d token requests after a second organisation, want 2", n)
	}
}

func TestMetrics_RefusalsSendNothing(t *testing.T) {
	t.Parallel()

	off := metricsGrant()
	off.MetricsEnabled = false

	only := metricsGrant()
	only.ResourceMode, only.Apps = grants.ModeOnly, []string{"app_other"}

	cases := []struct {
		name  string
		grant grants.Grant
		org   string
		id    string
		m     clever.Metric
		rng   time.Duration
		want  error
	}{
		{"metrics off", off, orgA, appOne, clever.MetricCPU, time.Hour, grants.ErrMetricsDisabled},
		{"resource selection", only, orgA, appOne, clever.MetricCPU, time.Hour, grants.ErrResourceNotGranted},
		{"quote in id", metricsGrant(), orgA, `a"} or {x="1`, clever.MetricCPU, time.Hour, grants.ErrInvalidRequest},
		{"quote in org", metricsGrant(), `o",x="`, appOne, clever.MetricCPU, time.Hour, grants.ErrInvalidRequest},
		{"unknown metric", metricsGrant(), orgA, appOne, "gpu", time.Hour, grants.ErrInvalidRequest},
		{"no range", metricsGrant(), orgA, appOne, clever.MetricCPU, 0, grants.ErrInvalidRequest},
		{"range too long", metricsGrant(), orgA, appOne, clever.MetricCPU, clever.MaxMetricsRange + time.Second, grants.ErrInvalidRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u, srv := metricsClient(t, tc.grant)

			if _, err := u.Metrics(t.Context(), tc.org, tc.id, tc.m, tc.rng); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}

			if n := len(srv.Requests()); n != 0 {
				t.Errorf("%d requests sent", n)
			}
		})
	}
}

func TestMetrics_GrantedResourceUnderASelectionIsServed(t *testing.T) {
	t.Parallel()

	g := metricsGrant()
	g.ResourceMode, g.Apps = grants.ModeOnly, []string{appOne}

	u, srv := metricsClient(t, g, clevertest.WithForeignSeries())

	res, err := u.ResourceMetrics(t.Context(), orgA, grants.KindApp, appOne, clever.MetricCPU, time.Hour)
	if err != nil || len(res.Series) != 1 || res.Dropped != 1 {
		t.Fatalf("result %+v, err %v", res, err)
	}

	if n := countOps(srv, "stats_token"); n != 1 {
		t.Errorf("%d mints", n)
	}
}

func TestMetrics_SeriesOutsideTheRequestAreDropped(t *testing.T) {
	t.Parallel()

	u, _ := metricsClient(t, metricsGrant(), clevertest.WithForeignSeries())

	res, err := u.ResourceMetrics(t.Context(), orgA, grants.KindApp, appOne, clever.MetricMemory, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Series) != 1 || res.Series[0].AppID != appOne || res.Dropped != 1 || len(res.Series[0].Points) != 1 {
		t.Errorf("result = %+v", res)
	}
}

func TestMetrics_NamesAreFixed(t *testing.T) {
	t.Parallel()

	names := clever.MetricNames()
	if len(names) != 5 {
		t.Fatalf("names = %v", names)
	}

	for _, n := range names {
		if m, ok := clever.ParseMetric(string(n)); !ok || m != n {
			t.Errorf("ParseMetric(%q) = %q, %v", n, m, ok)
		}
	}

	if _, ok := clever.ParseMetric("cpu{x}"); ok {
		t.Error("an unlisted name parsed")
	}
}
