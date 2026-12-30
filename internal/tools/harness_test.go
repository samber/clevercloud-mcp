package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/limits"
	"github.com/samber/clevercloud-mcp/internal/obs"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	// successContentBlocks is the text blocks of a successful result.
	successContentBlocks = 1

	testUserID    = "user_1"
	testToken     = "good-token"
	testClientID  = "client_1"
	otherToken    = "other-token"
	otherClientID = "client_2"
	// testMetadataURL is what the 401 header must point to.
	testMetadataURL = "https://mcp.example.com/.well-known/oauth-protected-resource"
	// testRateBudget is a per-minute budget no test reaches by accident.
	testRateBudget = 1000

	orgA     = "orga_1"
	orgB     = "orga_2"
	appOne   = "app_1"
	appTwo   = "app_2"
	appForgn = "app_x"

	addonOne   = "addon_1"
	addonTwo   = "addon_2"
	addonForgn = "addon_x"

	// Raw secrets the fake holds; no tool output may ever contain them.
	leakDBValue    = "s3cr3t-db-pass"
	leakCredURL    = "postgres://u:p4ss@h/db" //nolint:gosec // G101: a fake credential the tests assert is never shown
	leakAddonValue = "pgpass-value"
	leakAddonHost  = "dbhost.example"
	plainPort      = "8080"

	keyStatus = "status"

	// Argument names of the tools and the masked marker, shared by the tests.
	argOrg      = "organisation_id"
	argApp      = "application_id"
	argAddon    = "addon_id"
	argFormat   = "response_format"
	maskedValue = "[masked]"

	// mcpauth's verifier stores the ids under these keys; the package does not
	// export them.
	extraUserID   = "mcpauth.user_id"
	extraClientID = "mcpauth.client_id"
)

// fakeGrants is an in-memory GrantReader keyed by user and client.
type fakeGrants struct {
	mu  sync.Mutex
	m   map[string]grants.Grant
	err error
	// panics makes GrantFor panic, as a broken store driver would.
	panics bool
	// reads counts GrantFor calls.
	reads int
}

func grantKey(userID, clientID string) string { return userID + "/" + clientID }

func (f *fakeGrants) set(userID, clientID string, g grants.Grant) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.m[grantKey(userID, clientID)] = g
}

func (f *fakeGrants) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.reads
}

func (f *fakeGrants) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.err = err
}

// AddGrantItem adds one resource to the stored grant, as the store does.
func (f *fakeGrants) AddGrantItem(_ context.Context, userID, clientID string, kind grants.Kind, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	g := f.m[grantKey(userID, clientID)]

	switch kind {
	case grants.KindApp:
		g.Apps = append(slices.Clone(g.Apps), id)
	case grants.KindAddon:
		g.Addons = append(slices.Clone(g.Addons), id)
	case grants.KindOrg:
		return grants.ErrInvalidRequest
	}

	f.m[grantKey(userID, clientID)] = g

	return nil
}

func (f *fakeGrants) GrantFor(_ context.Context, userID, clientID string) (grants.Grant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.reads++

	if f.panics {
		panic("fake store driver failure")
	}

	if f.err != nil {
		return grants.Grant{}, f.err
	}

	g, ok := f.m[grantKey(userID, clientID)]
	if !ok {
		return grants.Grant{}, store.ErrNoGrant
	}

	return g, nil
}

// fakeClients hands out real Clever clients pointed at the fake, bound to the
// grant the middleware loaded.
type fakeClients struct {
	api  *clever.Client
	cred clever.Credentials

	mu  sync.Mutex
	err error
	// panics makes Client panic inside a tool call, as a bug in a handler would.
	panics bool
}

func (f *fakeClients) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.err = err
}

func (f *fakeClients) Client(_ context.Context, userID string, g grants.Grant) (*clever.UserClient, error) {
	f.mu.Lock()
	err, panics := f.err, f.panics
	f.mu.Unlock()

	if panics {
		panic("fake client factory failure")
	}

	if err != nil {
		return nil, err
	}

	if userID != testUserID {
		return nil, fmt.Errorf("unexpected user %q", userID)
	}

	return f.api.For(f.cred, g), nil
}

type fakeToucher struct {
	mu      sync.Mutex
	touched []string
}

func (f *fakeToucher) TouchUser(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.touched = append(f.touched, id)

	return nil
}

func (f *fakeToucher) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.touched)
}

// fakeVerifier accepts the two test tokens, with the ids where mcpauth reads them.
func fakeVerifier(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	var clientID string

	switch token {
	case testToken:
		clientID = testClientID
	case otherToken:
		clientID = otherClientID
	default:
		return nil, fmt.Errorf("%w: unknown token", auth.ErrInvalidToken)
	}

	return &auth.TokenInfo{
		Scopes:     []string{"clevercloud"},
		Expiration: time.Now().Add(time.Hour),
		UserID:     testUserID,
		Extra:      map[string]any{extraUserID: testUserID, extraClientID: clientID},
	}, nil
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// lines decodes every JSON log record whose msg is msg.
func (b *syncBuffer) lines(t *testing.T, msg string) []map[string]any {
	t.Helper()

	var out []map[string]any

	for raw := range strings.SplitSeq(strings.TrimSpace(b.String()), "\n") {
		if raw == "" {
			continue
		}

		var rec map[string]any
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			t.Fatalf("log line %q is not JSON: %v", raw, err)
		}

		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}

	return out
}

// fixture is the Clever Cloud account behind every test: a personal space, an
// organisation with two applications and two add-ons, and a foreign one.
func fixture() []clevertest.Org {
	return []clevertest.Org{
		{ID: testUserID, Name: "Me"},
		{
			ID: orgA, Name: "Acme",
			Apps: []clevertest.App{
				{
					ID: appOne, Name: "web",
					Env: map[string]string{
						"DB_PASSWORD": leakDBValue,
						"FOO":         leakCredURL,
						"PORT":        plainPort,
					},
					Linked: []string{addonOne},
					Deployments: []clevertest.Deployment{
						{UUID: "dep_1", State: "OK", Commit: "abcdef0123456789abcdef0123456789abcdef01", Date: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)},
						{UUID: "dep_2", State: "FAIL", Commit: "1234567890abcdef1234567890abcdef12345678", Date: time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)},
					},
				},
				{ID: appTwo, Name: "worker"},
			},
			Addons: []clevertest.Addon{
				{ID: addonOne, RealID: "real_1", Name: "db", Env: map[string]string{"POSTGRESQL_ADDON_PASSWORD": leakAddonValue, "POSTGRESQL_ADDON_HOST": leakAddonHost}},
				{ID: addonTwo, RealID: "real_2", Name: "cache", Env: map[string]string{"REDIS_PASSWORD": "r3dis"}},
			},
		},
		{
			ID: orgB, Name: "Other",
			Apps:   []clevertest.App{{ID: appForgn, Name: "foreign"}},
			Addons: []clevertest.Addon{{ID: addonForgn, RealID: "real_x", Name: "foreign-db"}},
		},
	}
}

// readAll is a read-only grant on everything, metrics on.
func readAll() grants.Grant {
	return grants.Grant{
		UserID: testUserID, ClientID: testClientID, Access: grants.AccessRead,
		OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll, MetricsEnabled: true,
	}
}

func writeAll() grants.Grant {
	g := readAll()
	g.Access = grants.AccessWrite

	return g
}

// everythingOn is writeAll with billing and deletions switched on.
func everythingOn() grants.Grant {
	g := writeAll()
	g.BillingEnabled, g.DeleteEnabled = true, true
	g.S3ListEnabled, g.S3GetEnabled, g.S3WriteEnabled = true, true, true

	for _, e := range grants.Engines {
		g.SetDatabase(e, true, true)
	}

	return g
}

// onlyApp selects orgA and the listed resources, read-only.
func onlyGrant(apps, addons []string) grants.Grant {
	return grants.Grant{
		UserID: testUserID, ClientID: testClientID, Access: grants.AccessRead,
		OrgMode: grants.ModeOnly, Orgs: []string{orgA},
		ResourceMode: grants.ModeOnly, Apps: apps, Addons: addons,
	}
}

type harness struct {
	t       *testing.T
	fake    *clevertest.Server
	grants  *fakeGrants
	clients *fakeClients
	toucher *fakeToucher
	logs    *syncBuffer
	reg     *prometheus.Registry
	srv     *httptest.Server
	session *mcp.ClientSession
	// server is the tools server behind srv, for tests that read what it keeps.
	server *Server
}

type harnessConfig struct {
	deps       Deps
	extra      []func(*Server)
	wrap       func(http.Handler) http.Handler
	logLevel   slog.Level
	fakeOpts   []clevertest.Option
	grant      grants.Grant
	fixture    []clevertest.Org
	noGrantRow bool
}

type harnessOption func(*harnessConfig)

func withLimiter(l *limits.Limiter) harnessOption {
	return func(c *harnessConfig) { c.deps.Limiter = l }
}

func withTools(groups ...func(*Server)) harnessOption {
	return func(c *harnessConfig) { c.extra = append(c.extra, groups...) }
}

// withOnlyTools registers just the named tools; see Deps.onlyTools.
func withOnlyTools(names ...string) harnessOption {
	return func(c *harnessConfig) {
		// The test-only tools are not part of the catalog subset.
		c.deps.onlyTools = map[string]struct{}{toolTestWrite: {}, toolTestMetrics: {}}
		for _, n := range names {
			c.deps.onlyTools[n] = struct{}{}
		}
	}
}

// withClock sets the clock of the fan-out tools' time budget.
func withClock(now func() time.Time) harnessOption {
	return func(c *harnessConfig) { c.deps.now = now }
}

// withScrubClock sets the clock of the scrub cache and of the retired values.
func withScrubClock(now func() time.Time) harnessOption {
	return func(c *harnessConfig) { c.deps.scrubNow = now }
}

func withLogLevel(level slog.Level) harnessOption {
	return func(c *harnessConfig) { c.logLevel = level }
}

func withWrap(wrap func(http.Handler) http.Handler) harnessOption {
	return func(c *harnessConfig) { c.wrap = wrap }
}

func withFake(opts ...clevertest.Option) harnessOption {
	return func(c *harnessConfig) { c.fakeOpts = append(c.fakeOpts, opts...) }
}

func withGrant(g grants.Grant) harnessOption {
	return func(c *harnessConfig) { c.grant = g }
}

func withFixture(orgs []clevertest.Org) harnessOption {
	return func(c *harnessConfig) { c.fixture = orgs }
}

func withoutGrantRow() harnessOption {
	return func(c *harnessConfig) { c.noGrantRow = true }
}

// frozenLimiter returns a limiter whose clock stands still, so a test that
// counts the tokens a call took never sees one refill: at 64 reads a minute a
// token comes back every 0.94 s, and a slow CI runner outlasts that.
func frozenLimiter(readsPerMin, writesPerMin int) *limits.Limiter {
	frozen := time.Now()

	return limits.New(readsPerMin, writesPerMin, limits.WithClock(func() time.Time { return frozen }))
}

// newHarness serves the MCP endpoint over httptest with a fake Clever Cloud
// behind real clients, metrics on a private registry and JSON logs in a buffer.
// The default connection (testToken) holds readAll.
func newHarness(t *testing.T, opts ...harnessOption) *harness {
	t.Helper()

	cfg := harnessConfig{logLevel: slog.LevelInfo, grant: readAll(), fixture: fixture()}
	cfg.deps = Deps{
		Store:               &fakeToucher{},
		Limiter:             limits.New(testRateBudget, testRateBudget),
		Verifier:            fakeVerifier,
		ResourceMetadataURL: testMetadataURL,
		Version:             "test",
	}

	for _, o := range opts {
		o(&cfg)
	}

	h := &harness{t: t, logs: &syncBuffer{}, reg: prometheus.NewRegistry(), toucher: &fakeToucher{}}
	h.fake = clevertest.New(t, cfg.fakeOpts...)
	cred := h.fake.AddUser(testUserID, cfg.fixture)
	h.grants = &fakeGrants{m: map[string]grants.Grant{}}

	if !cfg.noGrantRow {
		h.grants.set(testUserID, testClientID, cfg.grant)
	}

	h.clients = &fakeClients{
		api:  clever.New(clever.Config{BaseURL: h.fake.URL(), PromQLURL: h.fake.PromQLURL(), Warp10URL: h.fake.Warp10URL(), Consumer: h.fake.Consumer(), Log: slog.New(slog.DiscardHandler)}),
		cred: cred,
	}

	cfg.deps.Store = h.toucher
	cfg.deps.Clever = h.clients
	cfg.deps.Grants = h.grants
	cfg.deps.GrantItems = h.grants
	cfg.deps.Metrics = obs.NewMetrics(h.reg)
	cfg.deps.Logger = slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: cfg.logLevel}))

	h.server = newServer(cfg.deps, append(slices.Clone(catalog), cfg.extra...))

	handler := h.server.Handler()
	if cfg.wrap != nil {
		handler = cfg.wrap(handler)
	}

	h.srv = httptest.NewServer(handler)
	t.Cleanup(h.srv.Close)
	h.session = h.connectAs(testToken, "")

	return h
}

// bearerTransport adds a bearer token to every request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)

	return http.DefaultTransport.RoundTrip(r)
}

// connectAs opens a session with token; version "" negotiates the default.
func (h *harness) connectAs(token, version string) *mcp.ClientSession {
	h.t.Helper()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             h.srv.URL,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: token}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}

	cs, err := client.Connect(context.Background(), transport, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		h.t.Fatalf("Connect(%q): %v", version, err)
	}

	h.t.Cleanup(func() {
		if err := cs.Close(); err != nil {
			h.t.Logf("close session: %v", err)
		}
	})

	return cs
}

// call runs a tool and returns its result; protocol errors fail the test.
func (h *harness) call(name string, args any) *mcp.CallToolResult {
	h.t.Helper()

	return h.callOn(h.session, name, args)
}

func (h *harness) callOn(cs *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	h.t.Helper()

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		h.t.Fatalf("CallTool(%s): %v", name, err)
	}

	return res
}

// ok runs a tool, requires success and decodes its structured output into out.
func (h *harness) ok(name string, args, out any) *mcp.CallToolResult {
	h.t.Helper()

	res := h.call(name, args)
	if res.IsError {
		h.t.Fatalf("%s: tool error %q", name, resultText(res))
	}

	requireSerializedOutput(h.t, name, res)

	if out != nil {
		raw, err := json.Marshal(res.StructuredContent)
		if err != nil {
			h.t.Fatalf("marshal structured content: %v", err)
		}

		if err := json.Unmarshal(raw, out); err != nil {
			h.t.Fatalf("decode %s output %s: %v", name, raw, err)
		}
	}

	return res
}

// failText runs a tool, requires a tool error and returns its text.
func (h *harness) failText(name string, args any) string {
	h.t.Helper()

	res := h.call(name, args)
	if !res.IsError {
		h.t.Fatalf("%s: IsError = false, want a tool error; got %s", name, resultText(res))
	}

	return resultText(res)
}

func resultText(res *mcp.CallToolResult) string {
	var parts []string

	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}

	return strings.Join(parts, "\n")
}

// requireSerializedOutput fails unless a successful result carries exactly one
// text block holding the JSON of its structured content: clients such as
// claude.ai hand only the content to the model.
func requireSerializedOutput(t *testing.T, name string, res *mcp.CallToolResult) {
	t.Helper()

	if len(res.Content) != successContentBlocks {
		t.Fatalf("%s: %d content blocks, want %d", name, len(res.Content), successContentBlocks)
	}

	var fromText, fromStructured any
	if err := json.Unmarshal([]byte(resultText(res)), &fromText); err != nil {
		t.Fatalf("%s: content JSON %q: %v", name, resultText(res), err)
	}

	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("%s: marshal structured content: %v", name, err)
	}

	if err := json.Unmarshal(raw, &fromStructured); err != nil {
		t.Fatalf("%s: decode structured content %s: %v", name, raw, err)
	}

	if !reflect.DeepEqual(fromText, fromStructured) {
		t.Errorf("%s: content JSON %s differs from structured content %s", name, resultText(res), raw)
	}
}

// toolNames lists the tools the session sees, sorted.
func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()

	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}

	slices.Sort(names)

	return names
}

// metricValue returns the counter value of the first series of the named
// family whose labels match, or 0 when none does.
func metricValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) float64 {
	t.Helper()

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	for _, f := range families {
		if f.GetName() != name {
			continue
		}

	next:
		for _, metric := range f.GetMetric() {
			for _, l := range metric.GetLabel() {
				if labels[l.GetName()] != l.GetValue() {
					continue next
				}
			}

			return metric.GetCounter().GetValue()
		}
	}

	return 0
}

// toolLine returns the "tool call" log line of tool.
func toolLine(t *testing.T, buf *syncBuffer, tool string) map[string]any {
	t.Helper()

	for _, rec := range buf.lines(t, "tool call") {
		if rec["tool"] == tool {
			return rec
		}
	}

	t.Fatalf("no tool call line for %s in:\n%s", tool, buf.String())

	return nil
}

// Test-only tools, registered through the unexported hook.
const (
	toolTestWrite   = "test_write"
	toolTestMetrics = "test_metrics"
)

type noArgs struct{}

type testOut struct {
	Done bool `json:"done"`
}

// testWriteTool registers a write tool whose body is run.
func testWriteTool(run func(ctx context.Context)) func(*Server) {
	return func(s *Server) {
		register(s, Spec{
			Name: toolTestWrite, Title: "Test write", Description: "Test-only write tool.",
			Access: Write, Class: grants.ClassWrite,
		}, func(ctx context.Context, _ *clever.UserClient, _ noArgs) (testOut, error) {
			if run != nil {
				run(ctx)
			}

			return testOut{Done: true}, nil
		})
	}
}

// testMetricsTool registers a read tool of the metrics class.
func testMetricsTool() func(*Server) {
	return func(s *Server) {
		register(s, Spec{
			Name: toolTestMetrics, Title: "Test metrics", Description: "Test-only metrics tool.",
			Access: Read, Class: grants.ClassMetrics,
		}, func(context.Context, *clever.UserClient, noArgs) (testOut, error) {
			return testOut{Done: true}, nil
		})
	}
}

var errBoom = errors.New("boom")

// withDraining sets Deps.Draining.
func withDraining(ch <-chan struct{}) harnessOption {
	return func(c *harnessConfig) { c.deps.Draining = ch }
}

// unlabeledMetricValue returns the value of the counter or gauge named name
// that has no label, or 0 when it is not registered.
func unlabeledMetricValue(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	for _, f := range families {
		if f.GetName() != name {
			continue
		}

		for _, metric := range f.GetMetric() {
			if len(metric.GetLabel()) > 0 {
				continue
			}

			if g := metric.GetGauge(); g != nil {
				return g.GetValue()
			}

			return metric.GetCounter().GetValue()
		}
	}

	return 0
}
