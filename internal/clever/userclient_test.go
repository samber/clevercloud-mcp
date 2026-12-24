package clever_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	testUser = "user_1"
	orgA     = "orga_1"
	orgB     = "orga_2"

	appOne = "app_1"
	// appOneName is the name the fixture gives appOne.
	appOneName = "web"
	appTwo     = "app_2"
	appForgn   = "app_x"

	addonOne     = "addon_1"
	addonOneReal = "real_1"
	addonTwo     = "addon_2"
	addonTwoReal = "real_2"
	addonForgn   = "addon_x"

	opGetAddon = "get_addon"
	opAddonEnv = "addon_env"

	passwordValue = "p4ss-w0rd"

	// orgNameAcme is the name the fixtures give orgA.
	orgNameAcme = "Acme"
	// providerPostgres is the provider id of a PostgreSQL add-on.
	providerPostgres = "postgresql-addon"

	// caseZeroGrant names the table row that sends a grant allowing nothing.
	caseZeroGrant = "zero grant"
)

// countingTransport counts and records every request that leaves the client, so a
// test can assert that a refused call sent nothing.
type countingTransport struct {
	mu    sync.Mutex
	paths []string
	inner http.RoundTripper
}

func (c *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.paths = append(c.paths, req.Method+" "+req.URL.Path)
	c.mu.Unlock()

	return c.inner.RoundTrip(req)
}

func (c *countingTransport) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.paths)
}

// testClock is a clock a test moves by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.t = c.t.Add(d)
}

type harness struct {
	client *clever.Client
	fake   *clevertest.Server
	rt     *countingTransport
	clock  *testClock
	cred   clever.Credentials
}

func fixture() []clevertest.Org {
	logLines := []string{"line zero", "line one", "line two"}

	return []clevertest.Org{
		{
			ID: orgA, Name: orgNameAcme,
			Apps: []clevertest.App{
				{
					ID: appOne, Name: appOneName, Logs: logLines,
					Env:     map[string]string{"DB_PASSWORD": passwordValue, "A_PLAIN": "x"},
					Linked:  []string{addonOne, addonTwo},
					Exposed: map[string]string{"EXPOSED_B": "b-value", "EXPOSED_A": "a-value"},
					TCP:     []clevertest.Redirection{{Namespace: namespaceDefault, Port: 5000}},
					UDP:     []clevertest.Redirection{{Namespace: namespaceDefault, Port: 5001}},
					Deployments: []clevertest.Deployment{
						{UUID: "dep_1", State: "OK", Commit: "abc123", Date: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)},
					},
				},
				{ID: appTwo, Name: "worker"},
			},
			Addons: []clevertest.Addon{
				{ID: addonOne, RealID: addonOneReal, Name: "db", Env: map[string]string{"POSTGRESQL_ADDON_URI": "postgres://u:" + passwordValue + "@h/db"}, Logs: logLines},
				{ID: addonTwo, RealID: addonTwoReal, Name: "cache", Env: map[string]string{"REDIS_PASSWORD": "r3dis"}},
			},
		},
		{
			ID: orgB, Name: "Other",
			Apps:   []clevertest.App{{ID: appForgn, Name: "foreign"}},
			Addons: []clevertest.Addon{{ID: addonForgn, RealID: "real_x", Name: "foreign-db"}},
		},
	}
}

func newHarness(t *testing.T, opts ...clevertest.Option) *harness {
	t.Helper()

	return newHarnessWith(t, fixture(), opts...)
}

// newHarnessWith is newHarness over the given organisations.
func newHarnessWith(t *testing.T, orgs []clevertest.Org, opts ...clevertest.Option) *harness {
	t.Helper()

	fake := clevertest.New(t, opts...)
	cred := fake.AddUser(testUser, orgs)
	rt := &countingTransport{inner: http.DefaultTransport}
	clock := &testClock{t: time.Now()}

	c := clever.New(clever.Config{
		BaseURL:   fake.URL(),
		PromQLURL: fake.PromQLURL(),
		Warp10URL: fake.Warp10URL(),
		Consumer:  fake.Consumer(),
		HTTP:      &http.Client{Transport: rt},
		Log:       slog.New(slog.DiscardHandler),
		Now:       clock.Now,
	})

	return &harness{client: c, fake: fake, rt: rt, clock: clock, cred: cred}
}

// user binds the harness credentials to g.
func (h *harness) user(g grants.Grant) *clever.UserClient { return h.client.For(h.cred, g) }

// operations lists the fake's recorded operation names, oldest first.
func (h *harness) operations() []string {
	var out []string

	for _, r := range h.fake.Requests() {
		out = append(out, r.Operation)
	}

	return out
}

func countOp(ops []string, name string) int {
	n := 0

	for _, o := range ops {
		if o == name {
			n++
		}
	}

	return n
}

// onlyGrant selects the listed resources of orgA, read-only.
func onlyGrant(apps, addons []string) grants.Grant {
	return grants.Grant{
		UserID: testUser, ClientID: "client_1", Access: grants.AccessRead,
		OrgMode: grants.ModeOnly, Orgs: []string{orgA},
		ResourceMode: grants.ModeOnly, Apps: apps, Addons: addons,
		MetricsEnabled: true,
	}
}

func writeGrant(apps, addons []string) grants.Grant {
	g := onlyGrant(apps, addons)
	g.Access = grants.AccessWrite

	return g
}

func allGrant() grants.Grant {
	return grants.Grant{
		UserID: testUser, ClientID: "client_1", Access: grants.AccessWrite,
		OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll, MetricsEnabled: true,
	}
}

func TestWall_DeniesBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	tests := []struct {
		name  string
		grant grants.Grant
		call  func(u *clever.UserClient) error
		want  error
	}{
		{"redeploy read-only", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Redeploy(ctx, orgA, appOne, true)
			return err
		}, grants.ErrReadOnly},
		{"redeploy org outside", writeGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Redeploy(ctx, orgB, appForgn, true)
			return err
		}, grants.ErrOrgNotGranted},
		{"redeploy app outside", writeGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Redeploy(ctx, orgA, appTwo, true)
			return err
		}, grants.ErrResourceNotGranted},
		{"applications org outside", onlyGrant(nil, nil), func(u *clever.UserClient) error {
			_, err := u.Applications(ctx, orgB)
			return err
		}, grants.ErrOrgNotGranted},
		{"addons org outside", onlyGrant(nil, nil), func(u *clever.UserClient) error {
			_, err := u.Addons(ctx, orgB)
			return err
		}, grants.ErrOrgNotGranted},
		{"application org outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Application(ctx, orgB, appForgn)
			return err
		}, grants.ErrOrgNotGranted},
		{"application app outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Application(ctx, orgA, appTwo)
			return err
		}, grants.ErrResourceNotGranted},
		{"deployments org outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Deployments(ctx, orgB, appForgn)
			return err
		}, grants.ErrOrgNotGranted},
		{"deployments app outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Deployments(ctx, orgA, appTwo)
			return err
		}, grants.ErrResourceNotGranted},
		{"env org outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Env(ctx, orgB, appForgn)
			return err
		}, grants.ErrOrgNotGranted},
		{"env app outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Env(ctx, orgA, appTwo)
			return err
		}, grants.ErrResourceNotGranted},
		{"linked env org outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.LinkedAddonEnv(ctx, orgB, appForgn)
			return err
		}, grants.ErrOrgNotGranted},
		{"linked env app outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.LinkedAddonEnv(ctx, orgA, appTwo)
			return err
		}, grants.ErrResourceNotGranted},
		{"app logs org outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Logs(ctx, orgB, appForgn, clever.LogQuery{})
			return err
		}, grants.ErrOrgNotGranted},
		{"app logs app outside", onlyGrant([]string{appOne}, nil), func(u *clever.UserClient) error {
			_, err := u.Logs(ctx, orgA, appTwo, clever.LogQuery{})
			return err
		}, grants.ErrResourceNotGranted},
		{"addon logs org outside", onlyGrant(nil, []string{addonOne}), func(u *clever.UserClient) error {
			_, err := u.Logs(ctx, orgB, addonForgn, clever.LogQuery{Kind: grants.KindAddon})
			return err
		}, grants.ErrOrgNotGranted},
		{"addon org outside", onlyGrant(nil, []string{addonOne}), func(u *clever.UserClient) error {
			_, err := u.Addon(ctx, orgB, addonForgn)
			return err
		}, grants.ErrOrgNotGranted},
		{"addon env org outside", onlyGrant(nil, []string{addonOne}), func(u *clever.UserClient) error {
			_, err := u.AddonEnv(ctx, orgB, addonForgn)
			return err
		}, grants.ErrOrgNotGranted},
		{caseZeroGrant, grants.Grant{}, func(u *clever.UserClient) error {
			_, err := u.Applications(ctx, orgA)
			return err
		}, grants.ErrOrgNotGranted},
		{"unknown log kind", allGrant(), func(u *clever.UserClient) error {
			_, err := u.Logs(ctx, orgA, appOne, clever.LogQuery{Kind: grants.KindOrg})
			return err
		}, grants.ErrInvalidRequest},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)

			err := tc.call(h.user(tc.grant))
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if n := h.rt.count(); n != 0 {
				t.Fatalf("%d request(s) left the client: %v", n, h.rt.paths)
			}

			if reqs := h.fake.Requests(); len(reqs) != 0 {
				t.Fatalf("the server saw %d request(s)", len(reqs))
			}
		})
	}
}

func TestApplications_FilteredByGrant(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	apps, err := h.user(onlyGrant([]string{appOne}, nil)).Applications(context.Background(), orgA)
	if err != nil {
		t.Fatal(err)
	}

	if len(apps) != 1 || apps[0].ID != appOne || apps[0].Name != appOneName {
		t.Fatalf("apps = %+v", apps)
	}

	if apps[0].VariantSlug != runtimeNode || apps[0].State == "" {
		t.Fatalf("app fields not decoded: %+v", apps[0])
	}
}

func TestLists_NeverReturnUngrantedIDs(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ctx := context.Background()
	u := h.user(onlyGrant([]string{appOne}, []string{addonOne}))

	// The fake answers with every application and add-on of the organisation, and
	// every organisation of the user.
	apps, err := u.Applications(ctx, orgA)
	if err != nil {
		t.Fatal(err)
	}

	for _, a := range apps {
		if a.ID != appOne {
			t.Errorf("ungranted application %q returned", a.ID)
		}
	}

	addons, err := u.Addons(ctx, orgA)
	if err != nil {
		t.Fatal(err)
	}

	if len(addons) != 1 || addons[0].ID != addonOne {
		t.Fatalf("addons = %+v", addons)
	}

	orgs, err := u.Organisations(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if len(orgs) != 1 || orgs[0].ID != orgA || orgs[0].Name != orgNameAcme {
		t.Fatalf("orgs = %+v (the personal space and %s must be stripped)", orgs, orgB)
	}

	all, err := h.user(allGrant()).Organisations(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if len(all) != 3 {
		t.Fatalf("an all-organisations grant must see the personal space and both organisations, got %+v", all)
	}
}

func TestDetails_DecodeTheFieldsTheToolsNeed(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ctx := context.Background()
	u := h.user(onlyGrant([]string{appOne}, []string{addonOne}))

	app, err := u.Application(ctx, orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	want := clever.ApplicationDetail{
		Application:  clever.Application{ID: appOne, Name: appOneName, State: "SHOULD_BE_UP", Zone: zoneParis, Branch: "master", VariantSlug: "node"},
		Version:      "24",
		MinInstances: 1, MaxInstances: 1, MaxFlavor: "XS",
		Domains: []string{"web.example.test"},
	}

	if app.LastDeploy.IsZero() {
		t.Fatalf("last deploy not decoded: %+v", app)
	}

	app.LastDeploy = time.Time{}

	if !reflect.DeepEqual(app, want) {
		t.Fatalf("app = %+v, want %+v", app, want)
	}
}

func TestAddonAndDeployments_DecodeTheFieldsTheToolsNeed(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ctx := context.Background()
	u := h.user(onlyGrant([]string{appOne}, []string{addonOne}))

	addon, err := u.Addon(ctx, orgA, addonOne)
	if err != nil {
		t.Fatal(err)
	}

	wantAddon := clever.AddonDetail{
		Addon:  clever.Addon{ID: addonOne, Name: "db", ProviderID: providerPostgres, PlanSlug: "dev", Zone: zoneParis},
		RealID: addonOneReal, PlanName: "DEV",
	}
	if addon != wantAddon {
		t.Fatalf("addon = %+v, want %+v", addon, wantAddon)
	}

	deps, err := u.Deployments(ctx, orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	wantDeps := []clever.Deployment{{ID: "dep_1", State: "OK", Commit: "abc123", Time: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)}}
	if !reflect.DeepEqual(deps, wantDeps) {
		t.Fatalf("deployments = %+v, want %+v", deps, wantDeps)
	}
}

func TestAddon_RealIDResolvesToPublicID(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	env, err := h.user(onlyGrant(nil, []string{addonOne})).AddonEnv(context.Background(), orgA, addonOneReal)
	if err != nil {
		t.Fatal(err)
	}

	if len(env) != 1 || env[0].Name != "POSTGRESQL_ADDON_URI" {
		t.Fatalf("env = %+v", env)
	}

	reqs := h.fake.Requests()
	if len(reqs) != 2 || reqs[0].Operation != opGetAddon || reqs[1].Operation != opAddonEnv {
		t.Fatalf("requests = %+v", reqs)
	}

	// The call that was checked is the call that is sent: the public id.
	if !strings.HasSuffix(reqs[1].Path, "/addons/"+addonOne+"/env") {
		t.Fatalf("env path = %q, want the public id", reqs[1].Path)
	}
}

// stubTransport answers every request with one canned answer.
type stubTransport struct {
	status int
	body   string
	hits   atomic.Int32
	paths  []string
	mu     sync.Mutex
}

func (s *stubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.hits.Add(1)
	s.mu.Lock()
	s.paths = append(s.paths, req.Method+" "+req.URL.Path)
	s.mu.Unlock()

	return &http.Response{
		StatusCode: s.status,
		Status:     http.StatusText(s.status),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(s.body)),
		Request:    req,
	}, nil
}

func TestAddon_LookupFailureRefuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"not found", http.StatusNotFound, `{"message":"no"}`},
		{"forbidden", http.StatusForbidden, `{"message":"no"}`},
		{"server error", http.StatusInternalServerError, `{"message":"boom"}`},
		{"garbage", http.StatusOK, `<<not json>>`},
		{"no public id", http.StatusOK, `{"realId":"real_1"}`},
		{"other add-on answered", http.StatusOK, `{"id":"addon_other","realId":"other_real"}`},
		{"empty answer", http.StatusOK, ``},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stub := &stubTransport{status: tc.status, body: tc.body}
			c := clever.New(clever.Config{
				BaseURL: "https://clever.example.test", Consumer: clever.Consumer{Key: "k", Secret: "s"},
				HTTP: &http.Client{Transport: stub}, Log: slog.New(slog.DiscardHandler),
			})
			u := c.For(clever.Credentials{Token: "t", Secret: "s"}, onlyGrant(nil, []string{addonOne}))

			_, err := u.AddonEnv(context.Background(), orgA, addonOneReal)
			if !errors.Is(err, clever.ErrAddonLookup) {
				t.Fatalf("err = %v, want ErrAddonLookup", err)
			}

			// Only the lookup was sent, never the call it guards.
			for _, p := range stub.paths {
				if !strings.HasSuffix(p, "/addons/"+addonOneReal) {
					t.Errorf("request %q is not the lookup", p)
				}
			}

			if stub.hits.Load() == 0 {
				t.Fatal("no lookup was made")
			}
		})
	}
}

func TestAddon_LookupNetworkFailureRefuses(t *testing.T) {
	t.Parallel()

	c := clever.New(clever.Config{
		BaseURL: "http://127.0.0.1:1", Consumer: clever.Consumer{Key: "k", Secret: "s"},
		Log: slog.New(slog.DiscardHandler),
	})
	u := c.For(clever.Credentials{Token: "t", Secret: "s"}, onlyGrant(nil, []string{addonOne}))

	if _, err := u.AddonEnv(context.Background(), orgA, addonOneReal); !errors.Is(err, clever.ErrAddonLookup) {
		t.Fatalf("err = %v, want ErrAddonLookup", err)
	}
}

func TestAddon_ForeignRealIDIsNotGranted(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := h.user(onlyGrant(nil, []string{addonOne})).AddonEnv(context.Background(), orgA, addonTwoReal)
	if !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Fatalf("err = %v, want ErrResourceNotGranted", err)
	}

	ops := h.operations()
	if len(ops) != 1 || ops[0] != opGetAddon {
		t.Fatalf("operations = %v, want only the lookup", ops)
	}

	// A public id that is not listed is refused the same way, without even the
	// lookup: nothing at all is sent for it.
	_, err = h.user(onlyGrant(nil, []string{addonOne})).Addon(context.Background(), orgA, addonTwo)
	if !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Fatalf("err = %v, want ErrResourceNotGranted", err)
	}

	if ops := h.operations(); len(ops) != 1 {
		t.Fatalf("operations = %v, want only the first call's lookup", ops)
	}
}

func TestAddonCache_ServesRepeatedCalls(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	u := h.user(onlyGrant(nil, []string{addonOne}))

	for range 3 {
		if _, err := u.AddonEnv(context.Background(), orgA, addonOneReal); err != nil {
			t.Fatal(err)
		}
	}

	ops := h.operations()
	if countOp(ops, opGetAddon) != 1 || countOp(ops, opAddonEnv) != 3 {
		t.Fatalf("operations = %v, want one lookup and three env reads", ops)
	}
}

func TestAddonCache_NotSharedAcrossUsers(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ctx := context.Background()
	first := h.user(onlyGrant(nil, []string{addonOne}))
	second := h.user(onlyGrant(nil, []string{addonOne}))

	if _, err := first.AddonEnv(ctx, orgA, addonOneReal); err != nil {
		t.Fatal(err)
	}

	if _, err := second.AddonEnv(ctx, orgA, addonOneReal); err != nil {
		t.Fatal(err)
	}

	if n := countOp(h.operations(), opGetAddon); n != 2 {
		t.Fatalf("lookups = %d, want 2: each bound client resolves for itself", n)
	}
}

func TestAddonCache_ExpiresAfterTTL(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ctx := context.Background()
	u := h.user(onlyGrant(nil, []string{addonOne}))

	call := func() {
		t.Helper()

		if _, err := u.AddonEnv(ctx, orgA, addonOneReal); err != nil {
			t.Fatal(err)
		}
	}

	call()
	h.clock.advance(clever.AddonCacheTTL - time.Second)
	call()

	if n := countOp(h.operations(), opGetAddon); n != 1 {
		t.Fatalf("lookups before the TTL = %d, want 1", n)
	}

	h.clock.advance(2 * time.Second)
	call()

	if n := countOp(h.operations(), opGetAddon); n != 2 {
		t.Fatalf("lookups after the TTL = %d, want 2", n)
	}
}

func TestAddonCache_DoesNotSkipTheGrantCheck(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ctx := context.Background()
	u := h.user(onlyGrant(nil, []string{addonOne}))

	// The mapping real_2 -> addon_2 is cached by the first refusal; the second
	// call must be refused from the cache, not let through.
	for i := range 2 {
		_, err := u.AddonEnv(ctx, orgA, addonTwoReal)
		if !errors.Is(err, grants.ErrResourceNotGranted) {
			t.Fatalf("call %d: err = %v, want ErrResourceNotGranted", i, err)
		}
	}

	if n := countOp(h.operations(), opGetAddon); n != 1 {
		t.Fatalf("lookups = %d, want 1 (the second call hit the cache)", n)
	}

	if n := countOp(h.operations(), opAddonEnv); n != 0 {
		t.Fatalf("an ungranted add-on's env was requested %d time(s)", n)
	}
}

func TestAddonCache_DoesNotCacheFailures(t *testing.T) {
	t.Parallel()

	h := newHarness(t, clevertest.WithStatus("/v2/organisations/"+orgA+"/addons/"+addonOneReal, http.StatusNotFound))
	u := h.user(onlyGrant(nil, []string{addonOne}))

	for range 2 {
		if _, err := u.AddonEnv(context.Background(), orgA, addonOneReal); !errors.Is(err, clever.ErrAddonLookup) {
			t.Fatalf("err = %v", err)
		}
	}

	if n := countOp(h.operations(), opGetAddon); n != 2 {
		t.Fatalf("lookups = %d, want 2 (a failure is not cached)", n)
	}
}

func TestUpstream401IsErrUpstreamAuth(t *testing.T) {
	t.Parallel()

	h := newHarness(t, clevertest.WithStatus("/v2/organisations", http.StatusUnauthorized))

	_, err := h.user(allGrant()).Organisations(context.Background())
	if !errors.Is(err, clever.ErrUpstreamAuth) {
		t.Fatalf("err = %v, want ErrUpstreamAuth", err)
	}

	var ce *clever.Error
	if !errors.As(err, &ce) || ce.Kind != clever.KindUnauthorized || ce.Status != http.StatusUnauthorized {
		t.Fatalf("the *Error must stay reachable, got %v", err)
	}
}

func TestUpstreamOtherStatusesKeepTheirKind(t *testing.T) {
	t.Parallel()

	h := newHarness(t, clevertest.WithStatus("/v2/organisations", http.StatusForbidden))

	_, err := h.user(allGrant()).Organisations(context.Background())
	if errors.Is(err, clever.ErrUpstreamAuth) {
		t.Fatal("a 403 must not read as an authentication failure")
	}

	var ce *clever.Error
	if !errors.As(err, &ce) || ce.Kind != clever.KindForbidden {
		t.Fatalf("err = %v", err)
	}
}

func TestLogs_StopsAtCapAndMarksMore(t *testing.T) {
	t.Parallel()

	h := newHarness(t, clevertest.WithEndlessLogs())
	u := h.user(onlyGrant([]string{appOne}, []string{addonOne}))

	// A zero query reads the recent lines up to the cap, however long the stream.
	page, err := u.Logs(context.Background(), orgA, appOne, clever.LogQuery{})
	if err != nil {
		t.Fatal(err)
	}

	if !page.More || len(page.Lines) == 0 || len(page.Lines) > clever.MaxLogLines {
		t.Fatalf("more=%v lines=%d", page.More, len(page.Lines))
	}

	if page.Lines[0].Message != "line zero" || !page.Lines[0].Time.Equal(clevertest.LineTime(0)) || page.Lines[0].Instance != "instance_1" {
		t.Fatalf("first line = %+v", page.Lines[0])
	}

	last := page.Lines[len(page.Lines)-1]
	if !page.Next.After(last.Time) {
		t.Fatalf("next = %v must be after the last line %v", page.Next, last.Time)
	}

	// A smaller limit is honoured and also reported as more available.
	page, err = u.Logs(context.Background(), orgA, appOne, clever.LogQuery{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}

	if len(page.Lines) != 5 || !page.More {
		t.Fatalf("lines=%d more=%v", len(page.Lines), page.More)
	}
}

func TestLogs_AddonStreamByRealID(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	page, err := h.user(onlyGrant(nil, []string{addonOne})).Logs(context.Background(), orgA, addonOneReal, clever.LogQuery{Kind: grants.KindAddon, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}

	if len(page.Lines) != 2 {
		t.Fatalf("addon lines = %d", len(page.Lines))
	}

	// The stream is requested with the public id that was checked.
	for _, r := range h.fake.Requests() {
		if r.Operation == "resource_logs" && !strings.Contains(r.Path, "/resources/"+addonOne+"/") {
			t.Fatalf("resource log path = %q, want the public id", r.Path)
		}
	}
}

// The window and limit are sent; nothing else ever is. An upstream text filter
// would match raw lines before the scrub: a yes/no oracle on secrets.
// onlyWindowParams fails unless rawQuery holds only since, until and limit.
func onlyWindowParams(t *testing.T, rawQuery string) {
	t.Helper()

	sent, err := url.ParseQuery(rawQuery)
	if err != nil {
		t.Fatal(err)
	}

	for key := range sent {
		if key != "since" && key != "until" && key != "limit" {
			t.Errorf("query sends %q; only since, until and limit are allowed", key)
		}
	}
}

func TestLogs_WindowIsSentAndNoFilterEver(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	u := h.user(onlyGrant([]string{appOne}, nil))

	since := clevertest.LineTime(1)
	until := clevertest.LineTime(2)

	page, err := u.Logs(context.Background(), orgA, appOne, clever.LogQuery{Since: since, Until: until, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	if len(page.Lines) != 1 || page.Lines[0].Message != "line one" || page.More {
		t.Fatalf("page = %+v", page)
	}

	var rawQuery string

	for _, r := range h.fake.Requests() {
		if r.Operation == "application_logs" {
			rawQuery = r.RawQuery
		}
	}

	for _, want := range []string{"since=", "until=", "limit=10"} {
		if !strings.Contains(rawQuery, want) {
			t.Errorf("query %q lacks %q", rawQuery, want)
		}
	}

	onlyWindowParams(t, rawQuery)

	// A negative limit is clamped to at least one line.
	page, err = u.Logs(context.Background(), orgA, appOne, clever.LogQuery{Limit: -4})
	if err != nil {
		t.Fatal(err)
	}

	if len(page.Lines) != 1 {
		t.Fatalf("lines = %d, want 1", len(page.Lines))
	}
}

func TestLogs_DeploymentIDIsSentForApplicationsOnly(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	if _, err := h.user(onlyGrant([]string{appOne}, nil)).Logs(context.Background(), orgA, appOne, clever.LogQuery{DeploymentID: deploymentID, Limit: 1}); err != nil {
		t.Fatal(err)
	}

	if _, err := h.user(onlyGrant(nil, []string{addonOne})).Logs(context.Background(), orgA, addonOneReal, clever.LogQuery{Kind: grants.KindAddon, DeploymentID: deploymentID, Limit: 1}); err != nil {
		t.Fatal(err)
	}

	for _, r := range h.fake.Requests() {
		switch r.Operation {
		case "application_logs":
			if !strings.Contains(r.RawQuery, "deploymentId=dep_1") {
				t.Errorf("application query %q lacks deploymentId", r.RawQuery)
			}
		case "resource_logs":
			if strings.Contains(r.RawQuery, "deploymentId") {
				t.Errorf("add-on query %q must not carry deploymentId", r.RawQuery)
			}
		}
	}
}

func TestRedeploy_WriteGrantCallsFake(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	u := h.user(writeGrant([]string{appOne}, nil))

	id, err := u.Redeploy(context.Background(), orgA, appOne, true)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(id, "deployment_") {
		t.Fatalf("deployment id = %q", id)
	}

	if _, err := u.Redeploy(context.Background(), orgA, appOne, false); err != nil {
		t.Fatal(err)
	}

	var queries []string

	for _, r := range h.fake.Requests() {
		if r.Operation != "redeploy_application" {
			continue
		}

		if r.Method != http.MethodPost || r.Path != "/v2/organisations/"+orgA+"/applications/"+appOne+"/instances" || !r.SignatureOK {
			t.Fatalf("request = %+v", r)
		}

		queries = append(queries, r.RawQuery)
	}

	if !slices.Equal(queries, []string{"", "useCache=no"}) {
		t.Fatalf("queries = %v", queries)
	}
}

func TestEnv_ReturnsRawValuesForMasking(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ctx := context.Background()
	u := h.user(onlyGrant([]string{appOne}, []string{addonOne}))

	env, err := u.Env(ctx, orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	want := clever.EnvSet{{Name: "A_PLAIN", Value: "x"}, {Name: "DB_PASSWORD", Value: passwordValue}}
	if !slices.Equal(env, want) {
		t.Fatalf("env = %+v, want %+v (raw values, in the order given)", env, want)
	}

	addonEnv, err := u.AddonEnv(ctx, orgA, addonOne)
	if err != nil {
		t.Fatal(err)
	}

	if len(addonEnv) != 1 || !strings.Contains(addonEnv[0].Value, passwordValue) {
		t.Fatalf("addon env = %+v", addonEnv)
	}
}

func TestLinkedAddonEnv_OnlyGrantedAddons(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	// app_1 is linked to addon_1 and addon_2; only addon_1 is granted.
	env, err := h.user(onlyGrant([]string{appOne}, []string{addonOne})).LinkedAddonEnv(context.Background(), orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	if len(env) != 1 || env[0].Name != "POSTGRESQL_ADDON_URI" {
		t.Fatalf("env = %+v: the credentials of an ungranted add-on leaked", env)
	}

	if env[0].AddonID != addonOne || env[0].AddonName != "db" {
		t.Fatalf("env[0] = %+v, want the owning add-on %s / db", env[0], addonOne)
	}

	all, err := h.user(allGrant()).LinkedAddonEnv(context.Background(), orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	if len(all) != 2 {
		t.Fatalf("all = %+v", all)
	}

	if all[1].AddonID != addonTwo || all[1].AddonName != "cache" || all[1].Name != "REDIS_PASSWORD" {
		t.Fatalf("all[1] = %+v, want the second add-on's variable", all[1])
	}
}

func TestConcurrentCallsAreRaceFree(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ctx := context.Background()
	u := h.user(writeGrant([]string{appOne}, []string{addonOne}))

	var wg sync.WaitGroup

	for i := range 40 {
		wg.Go(func() {
			var err error

			switch i % 6 {
			case 0:
				_, err = u.Applications(ctx, orgA)
			case 1:
				_, err = u.AddonEnv(ctx, orgA, addonOneReal)
			case 2:
				_, err = u.Logs(ctx, orgA, appOne, clever.LogQuery{Limit: 2})
			case 3:
				_, err = u.Env(ctx, orgA, appOne)
			case 4:
				_, err = u.Organisations(ctx)
			default:
				_, err = u.Addon(ctx, orgA, addonOneReal)
			}

			if err != nil {
				t.Errorf("call %d: %v", i, err)
			}
		})
	}

	wg.Wait()
}
