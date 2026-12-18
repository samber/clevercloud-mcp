package clever_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// quoteInjection is an organisation id that tries to close a quote in a selector.
const quoteInjection = `o",x="`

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

// queryCPU is the cheapest call that mints a stats token and reads the proxy: an
// instant query over one series name.
func queryCPU(ctx context.Context, u *clever.UserClient, org, id string) (clever.MetricsResult, error) {
	return u.QueryPromQL(ctx, org, grants.KindApp, id, clever.PromQuery{Query: cpuSeries})
}

func TestMetrics_TokenIsReusedPerOrgAndResource(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant())

	for range 3 {
		if _, err := queryCPU(t.Context(), u, orgA, appOne); err != nil {
			t.Fatal(err)
		}
	}

	if n := countOps(srv, "stats_token"); n != 1 {
		t.Errorf("%d token requests for 3 queries, want 1", n)
	}

	if _, err := queryCPU(t.Context(), u, orgB, appForgn); err != nil {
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
		want  error
	}{
		{"metrics off", off, orgA, appOne, grants.ErrMetricsDisabled},
		{"resource selection", only, orgA, appOne, grants.ErrResourceNotGranted},
		{"quote in id", metricsGrant(), orgA, `a"} or {x="1`, clever.ErrInvalidQuery},
		{"quote in org", metricsGrant(), quoteInjection, appOne, clever.ErrInvalidQuery},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u, srv := metricsClient(t, tc.grant)

			if _, err := queryCPU(t.Context(), u, tc.org, tc.id); !errors.Is(err, tc.want) {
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

	res, err := queryCPU(t.Context(), u, orgA, appOne)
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

	res, err := queryCPU(t.Context(), u, orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Series) != 1 || res.Series[0].AppID != appOne || res.Dropped != 1 || len(res.Series[0].Points) != 1 {
		t.Errorf("result = %+v", res)
	}
}
