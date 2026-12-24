package clever_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	namesPath    = "/promql/api/v1/label/__name__/values"
	metadataPath = "/promql/api/v1/metadata"
	namesOp      = "promql_names"
	metadataOp   = "promql_metadata"
)

// proxyRequests returns the parameters of the requests the fake served for op.
func proxyRequests(srv *clevertest.Server, op string) []url.Values {
	var out []url.Values

	for _, r := range srv.Requests() {
		if r.Operation == op {
			v, _ := url.ParseQuery(r.RawQuery)
			out = append(out, v)
		}
	}

	return out
}

func names(c clever.MetricCatalog) []string {
	out := make([]string, 0, len(c.Metrics))
	for _, m := range c.Metrics {
		out = append(out, m.Name)
	}

	return out
}

func TestListMetrics_ResourceListsNamesWithMetadata(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant())

	cat, err := u.ListMetrics(t.Context(), orgA, grants.KindApp, appOne)
	if err != nil {
		t.Fatal(err)
	}

	want := clevertest.DefaultMetricNames()
	if got := names(cat); !slices.Equal(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}

	for _, m := range cat.Metrics {
		if m.Type != "gauge" || m.Help != "help of "+m.Name {
			t.Errorf("metadata of %s = %q / %q", m.Name, m.Type, m.Help)
		}

		if m.Name == clevertest.UnlistedMetricName {
			t.Errorf("a name the listing did not return was shown")
		}
	}

	reqs := proxyRequests(srv, namesOp)
	if len(reqs) != 1 {
		t.Fatalf("%d name requests, want 1", len(reqs))
	}

	// The proxy refuses a match[] without a __name__ matcher: the token scopes the
	// listing, so no selector is sent.
	if reqs[0].Has("match[]") {
		t.Errorf("selector sent: %q", reqs[0].Get("match[]"))
	}

	if got := reqs[0].Get("limit"); got != strconv.Itoa(clever.MaxMetricNames+1) {
		t.Errorf("limit = %q", got)
	}

	if n := countOps(srv, "stats_token_app"); n != 1 {
		t.Errorf("%d application mints, want 1", n)
	}
}

func TestListMetrics_OrganisationUsesAnOrganisationToken(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant())

	cat, err := u.ListMetrics(t.Context(), orgA, grants.KindOrg, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(cat.Metrics) == 0 {
		t.Fatal("no names")
	}

	reqs := proxyRequests(srv, namesOp)
	if len(reqs) != 1 || reqs[0].Has("match[]") {
		t.Errorf("name requests = %v, want one without a selector", reqs)
	}

	if n := countOps(srv, "stats_token"); n != 1 || countMints(srv) != 1 {
		t.Errorf("%d organisation mints of %d, want 1 of 1", n, countMints(srv))
	}

	for _, r := range srv.Requests() {
		if r.Operation == "stats_token" && string(r.Body) != `{"applications":["metrics"],"ttl":"PT15M"}` {
			t.Errorf("mint body = %s, want the metrics data family and an ISO 8601 lifetime", r.Body)
		}
	}

	// The organisation token is cached on its own: a second listing mints nothing.
	if _, err := u.ListMetrics(t.Context(), orgA, grants.KindOrg, ""); err != nil {
		t.Fatal(err)
	}

	if n := countMints(srv); n != 1 {
		t.Errorf("%d mints after two listings, want 1", n)
	}
}

func TestListMetrics_AddonUsesItsPublicID(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant())

	if _, err := u.ListMetrics(t.Context(), orgA, grants.KindAddon, addonOneReal); err != nil {
		t.Fatal(err)
	}

	// The token is minted on the add-on's own route, under its public id: the
	// token scopes the listing.
	var paths []string

	for _, r := range srv.Requests() {
		if r.Operation == "stats_token_addon" {
			paths = append(paths, r.Path)
		}
	}

	if want := "/v4/stats/organisations/" + orgA + "/resources/" + addonOne + "/tokens/read"; len(paths) != 1 || paths[0] != want {
		t.Errorf("add-on mints = %v, want one on %s", paths, want)
	}

	if n := countMints(srv); n != 1 {
		t.Errorf("%d mints, want 1", n)
	}
}

func TestListMetrics_SelectionRules(t *testing.T) {
	t.Parallel()

	only := metricsGrant()
	only.ResourceMode, only.Apps = grants.ModeOnly, []string{appOne}

	// A selection of listed resources serves a listed resource and refuses the
	// whole organisation, before any request.
	u, srv := metricsClient(t, only)

	if _, err := u.ListMetrics(t.Context(), orgA, grants.KindApp, appOne); err != nil {
		t.Fatalf("granted resource: %v", err)
	}

	before := len(srv.Requests())

	if _, err := u.ListMetrics(t.Context(), orgA, grants.KindOrg, ""); !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Errorf("organisation under a selection: err = %v, want ErrResourceNotGranted", err)
	}

	if _, err := u.ListMetrics(t.Context(), orgA, grants.KindApp, appTwo); !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Errorf("ungranted resource: err = %v, want ErrResourceNotGranted", err)
	}

	if n := len(srv.Requests()) - before; n != 0 {
		t.Errorf("%d request(s) sent for refused listings", n)
	}
}

func TestListMetrics_RefusalsSendNothing(t *testing.T) {
	t.Parallel()

	off := metricsGrant()
	off.MetricsEnabled = false

	cases := []struct {
		name  string
		grant grants.Grant
		org   string
		kind  grants.Kind
		id    string
		want  error
	}{
		{"metrics off, resource", off, orgA, grants.KindApp, appOne, grants.ErrMetricsDisabled},
		{"metrics off, organisation", off, orgA, grants.KindOrg, "", grants.ErrMetricsDisabled},
		{"quote in id", metricsGrant(), orgA, grants.KindApp, `a"} or {x="1`, grants.ErrInvalidRequest},
		{"quote in org, resource", metricsGrant(), quoteInjection, grants.KindApp, appOne, grants.ErrInvalidRequest},
		{"quote in org, organisation", metricsGrant(), quoteInjection, grants.KindOrg, "", grants.ErrInvalidRequest},
		{"organisation with a resource id", metricsGrant(), orgA, grants.KindOrg, appOne, grants.ErrInvalidRequest},
		{"unknown kind", metricsGrant(), orgA, "cluster", appOne, grants.ErrInvalidRequest},
		{"empty kind", metricsGrant(), orgA, "", "", grants.ErrInvalidRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			u, srv := metricsClient(t, tc.grant)

			if _, err := u.ListMetrics(t.Context(), tc.org, tc.kind, tc.id); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}

			if n := len(srv.Requests()); n != 0 {
				t.Errorf("%d requests sent", n)
			}
		})
	}
}

func TestListMetrics_OrganisationOutsideTheGrantIsRefused(t *testing.T) {
	t.Parallel()

	g := metricsGrant()
	g.OrgMode, g.Orgs = grants.ModeOnly, []string{orgA}

	u, srv := metricsClient(t, g)

	if _, err := u.ListMetrics(t.Context(), orgB, grants.KindOrg, ""); !errors.Is(err, grants.ErrOrgNotGranted) {
		t.Errorf("err = %v, want ErrOrgNotGranted", err)
	}

	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}

func TestListMetrics_HostileNamesAreDropped(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 201)
	body := fmt.Sprintf(`{"status":"success","data":["ok_name","bad name","x{y}","","a\"b","1starts_with_digit",%q,"ok_name","a:b","a\tb"]}`, long)

	u, _ := metricsClient(t, metricsGrant(), clevertest.WithBody(namesPath, body))

	cat, err := u.ListMetrics(t.Context(), orgA, grants.KindApp, appOne)
	if err != nil {
		t.Fatal(err)
	}

	if got, want := names(cat), []string{"a:b", "ok_name"}; !slices.Equal(got, want) {
		t.Errorf("names = %v, want %v", got, want)
	}
}

func TestListMetrics_NamesAreCapped(t *testing.T) {
	t.Parallel()

	many := make([]string, 0, clever.MaxMetricNames+50)
	for i := range clever.MaxMetricNames + 50 {
		many = append(many, fmt.Sprintf("metric_%03d", i))
	}

	u, _ := metricsClient(t, metricsGrant(), clevertest.WithMetricNames(many...))

	cat, err := u.ListMetrics(t.Context(), orgA, grants.KindApp, appOne)
	if err != nil {
		t.Fatal(err)
	}

	if len(cat.Metrics) != clever.MaxMetricNames || !cat.Truncated {
		t.Errorf("%d names, truncated %v", len(cat.Metrics), cat.Truncated)
	}

	// Exactly at the cap is not truncated.
	exact, _ := metricsClient(t, metricsGrant(), clevertest.WithMetricNames(many[:clever.MaxMetricNames]...))

	cat, err = exact.ListMetrics(t.Context(), orgA, grants.KindApp, appOne)
	if err != nil || len(cat.Metrics) != clever.MaxMetricNames || cat.Truncated {
		t.Errorf("at the cap: %d names, truncated %v, err %v", len(cat.Metrics), cat.Truncated, err)
	}
}

func TestListMetrics_NoNamesIsNotAnError(t *testing.T) {
	t.Parallel()

	u, srv := metricsClient(t, metricsGrant(), clevertest.WithMetricNames())

	cat, err := u.ListMetrics(t.Context(), orgA, grants.KindApp, appOne)
	if err != nil || len(cat.Metrics) != 0 || cat.Truncated {
		t.Fatalf("catalog %+v, err %v", cat, err)
	}

	if n := len(proxyRequests(srv, metadataOp)); n != 0 {
		t.Errorf("%d metadata request(s) for an empty listing", n)
	}
}

func TestListMetrics_MetadataIsBestEffort(t *testing.T) {
	t.Parallel()

	cases := map[string]clevertest.Option{
		"upstream 500": clevertest.WithStatus(metadataPath, http.StatusInternalServerError),
		"not found":    clevertest.WithStatus(metadataPath, http.StatusNotFound),
		"not json":     clevertest.WithBody(metadataPath, "<html>"),
		"not success":  clevertest.WithBody(metadataPath, `{"status":"error"}`),
	}

	for name, opt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u, _ := metricsClient(t, metricsGrant(), opt)

			cat, err := u.ListMetrics(t.Context(), orgA, grants.KindApp, appOne)
			if err != nil {
				t.Fatalf("a metadata failure failed the listing: %v", err)
			}

			if !cat.HelpMissing || len(cat.Metrics) != len(clevertest.DefaultMetricNames()) {
				t.Errorf("catalog %+v", cat)
			}

			for _, m := range cat.Metrics {
				if m.Type != "" || m.Help != "" {
					t.Errorf("%s kept metadata %q / %q", m.Name, m.Type, m.Help)
				}
			}
		})
	}
}

func TestListMetrics_MetadataTextIsBounded(t *testing.T) {
	t.Parallel()

	help := strings.Repeat("é", 500)

	raw, err := json.Marshal(map[string]any{"status": "success", "data": map[string]any{
		"cpu_usage_percent": []map[string]string{{"type": "<script>", "help": help}},
		"disk_used_percent": []map[string]string{{"type": "counter", "help": "ok"}},
	}})
	if err != nil {
		t.Fatal(err)
	}

	body := string(raw)

	u, _ := metricsClient(t, metricsGrant(), clevertest.WithMetricNames("cpu_usage_percent", "disk_used_percent", "mem_used_percent"), clevertest.WithBody(metadataPath, body))

	cat, err := u.ListMetrics(t.Context(), orgA, grants.KindApp, appOne)
	if err != nil {
		t.Fatal(err)
	}

	byName := map[string]clever.MetricInfo{}
	for _, m := range cat.Metrics {
		byName[m.Name] = m
	}

	cpu := byName["cpu_usage_percent"]
	if cpu.Type != "" {
		t.Errorf("an unknown type was kept: %q", cpu.Type)
	}

	if n := utf8.RuneCountInString(cpu.Help); n > 200 || !utf8.ValidString(cpu.Help) || n == 0 {
		t.Errorf("help has %d runes, valid %v", n, utf8.ValidString(cpu.Help))
	}

	if disk := byName["disk_used_percent"]; disk.Type != "counter" || disk.Help != "ok" {
		t.Errorf("disk = %+v", disk)
	}

	if mem := byName["mem_used_percent"]; mem.Type != "" || mem.Help != "" {
		t.Errorf("a name with no metadata entry got %+v", mem)
	}

	if cat.HelpMissing {
		t.Error("an answer of the expected shape was reported missing")
	}
}

func TestListMetrics_NameFailuresAreErrors(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		opt  clevertest.Option
		kind clever.Kind
	}{
		"upstream 500": {clevertest.WithStatus(namesPath, http.StatusInternalServerError), clever.KindUpstream},
		"not json":     {clevertest.WithBody(namesPath, "oops"), clever.KindMalformed},
		"not success":  {clevertest.WithBody(namesPath, `{"status":"error","data":[]}`), clever.KindMalformed},
		"wrong shape":  {clevertest.WithBody(namesPath, `{"status":"success","data":{"a":1}}`), clever.KindMalformed},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u, _ := metricsClient(t, metricsGrant(), tc.opt)

			_, err := u.ListMetrics(t.Context(), orgA, grants.KindApp, appOne)

			var ce *clever.Error
			if !errors.As(err, &ce) || ce.Kind != tc.kind {
				t.Errorf("err = %v, want kind %v", err, tc.kind)
			}
		})
	}
}

func TestListMetrics_CancelledContextIsAnError(t *testing.T) {
	t.Parallel()

	u, _ := metricsClient(t, metricsGrant())

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := u.ListMetrics(ctx, orgA, grants.KindApp, appOne); err == nil {
		t.Fatal("a cancelled context listed metrics")
	}
}

func TestListMetrics_ObserverCountsScopeAndResult(t *testing.T) {
	t.Parallel()

	srv := clevertest.New(t)
	cred := srv.AddUser(testUser, []clevertest.Org{{ID: orgA, Name: "A", Apps: []clevertest.App{{ID: appOne, Name: "listed"}}}})
	obs := newDiscoveryObserver()

	c := clever.New(clever.Config{BaseURL: srv.URL(), PromQLURL: srv.PromQLURL(), Warp10URL: srv.Warp10URL(), Consumer: srv.Consumer(), Observer: obs})

	off := metricsGrant()
	off.MetricsEnabled = false

	_, _ = c.For(cred, metricsGrant()).ListMetrics(t.Context(), orgA, grants.KindApp, appOne)
	_, _ = c.For(cred, metricsGrant()).ListMetrics(t.Context(), orgA, grants.KindOrg, "")
	_, _ = c.For(cred, off).ListMetrics(t.Context(), orgA, grants.KindOrg, "")

	for key, want := range map[string]int{
		clever.DiscoveryResource + "/" + clever.PromQLOk:          1,
		clever.DiscoveryOrganisation + "/" + clever.PromQLOk:      1,
		clever.DiscoveryOrganisation + "/" + clever.PromQLRefused: 1,
		clever.DiscoveryResource + "/" + clever.PromQLFailed:      0,
	} {
		if got := obs.count(key); got != want {
			t.Errorf("%s = %d, want %d", key, got, want)
		}
	}
}
