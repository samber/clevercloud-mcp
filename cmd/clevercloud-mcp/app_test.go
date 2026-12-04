package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/config"
	"github.com/samber/clevercloud-mcp/internal/crypto"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/mcpauth/conformance"
	"github.com/samber/clevercloud-mcp/internal/obs"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	testKeys = "A:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	// newerKey is the key a rotation puts before testKeys' key.
	newerKey = "B:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
	// testRateLimit is generous: no test here exercises the limits.
	testRateLimit = 1000
	// testClientRedirect is the redirect URI of the clients the tests register.
	testClientRedirect = "https://client.example.com/callback"
	// fieldClientID names the OAuth client id field.
	fieldClientID = "client_id"
	// tokenForm is the media type of token requests.
	tokenForm = "application/x-www-form-urlencoded"

	// testCleverUser is the Clever Cloud user the fake signs in.
	testCleverUser = "user_1"
	orgPersonal    = testCleverUser
	orgAcme        = "orga_acme"
	appAPI         = "app_a1"
	appWeb         = "app_a2"
	appPersonal    = "app_p1"
	nameAPI        = "api-prod"
	nameWeb        = "web"
	namePersonal   = "personal-app"
)

// accountOrgs is the fake user's account: a personal space and one organisation.
func accountOrgs() []clevertest.Org {
	return []clevertest.Org{
		{ID: orgPersonal, Name: "alice", Apps: []clevertest.App{{ID: appPersonal, Name: namePersonal}}},
		{ID: orgAcme, Name: "Acme", Apps: []clevertest.App{{ID: appAPI, Name: nameAPI}, {ID: appWeb, Name: nameWeb}}},
	}
}

// appOptions shapes a test app.
type appOptions struct {
	// auth goes to mcpauth.New as given, apart from Issuer and Resource, which
	// name the test server.
	auth mcpauth.Config
	// fake holds the options of the fake Clever Cloud.
	fake []clevertest.Option
	// upstream replaces the Clever Cloud sign-in (nullable).
	upstream mcpauth.Upstream
}

// testApp is the server as serve wires it, with Clever Cloud faked.
type testApp struct {
	srv  *httptest.Server
	fake *clevertest.Server
	st   *store.Store
	app  *app
	// handler is the app's handler, also served by srv.
	handler http.Handler
	// endStreams closes the built app's draining channel: it ends the
	// long-lived MCP streams.
	endStreams func()
	reg        *prometheus.Registry
}

// newTestApp builds the server serve builds, at a new httptest URL, with a fake
// Clever Cloud behind its sign-in.
func newTestApp(t *testing.T, opts appOptions) *testApp {
	t.Helper()

	a := &testApp{reg: prometheus.NewRegistry()}

	var served atomic.Pointer[http.Handler]

	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*served.Load()).ServeHTTP(w, r)
	}))
	t.Cleanup(a.srv.Close)

	a.fake = clevertest.New(t, opts.fake...)
	a.fake.AddUser(testCleverUser, accountOrgs())
	a.st = openTestStore(t)

	auth := opts.auth
	auth.Issuer = a.srv.URL
	auth.Resource = a.srv.URL + "/mcp"

	base, err := url.Parse(a.srv.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}

	site, err := url.Parse(testSiteURL)
	if err != nil {
		t.Fatalf("parse site URL: %v", err)
	}

	log := auth.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	kr, err := crypto.ParseKeyring(testKeys)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	draining, endStreams := newDraining()
	a.endStreams = endStreams

	built, err := newApp(appDeps{
		cfg: config.Config{
			BaseURL: base, SiteURL: site, EnableDCR: auth.EnableDCR,
			CleverAPIURL: a.fake.URL(), CleverConsumerKey: a.fake.Consumer().Key, CleverConsumerSecret: a.fake.Consumer().Secret,
			RateLimitReads: testRateLimit, RateLimitWrites: testRateLimit, RateLimitGlobal: testRateLimit,
		},
		auth:      auth,
		st:        a.st,
		authStore: a.st.AuthStore(auth.Now),
		keyring:   kr,
		log:       log,
		metrics:   obs.NewMetrics(a.reg),
		draining:  draining,
		upstream:  opts.upstream,
	})
	if err != nil {
		t.Fatalf("newApp: %v", err)
	}

	a.app = built
	a.handler = built.handler
	served.Store(&a.handler)

	return a
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()

	kr, err := crypto.ParseKeyring(testKeys)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "db.sqlite"), kr)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	return st
}

// servedConfig is the configuration serve loads, for authConfig.
func servedConfig(t *testing.T) config.Config {
	t.Helper()

	site, err := url.Parse(testSiteURL)
	if err != nil {
		t.Fatalf("parse site URL: %v", err)
	}

	return config.Config{BaseURL: &url.URL{Scheme: "https", Host: "clevercloud-mcp.example.com", Path: "/"}, SiteURL: site, EnableDCR: true}
}

// servedAuthConfig is the authorization config serve builds.
func servedAuthConfig(t *testing.T, log *slog.Logger) mcpauth.Config {
	t.Helper()

	kr, err := crypto.ParseKeyring(testKeys)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	return authConfig(servedConfig(t), kr, log, obs.NewMetrics(prometheus.NewRegistry()))
}

// TestAuthConfig_SecretsFromKeyring: the authorization server signs with the
// HKDF secret of the active key and still verifies with the older keys', in
// keyring order, and gets this server's scope, callback and refresh lifetime.
func TestAuthConfig_SecretsFromKeyring(t *testing.T) {
	t.Parallel()

	kr, err := crypto.ParseKeyring(newerKey + "," + testKeys)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	cfg := authConfig(servedConfig(t), kr, nil, obs.NewMetrics(prometheus.NewRegistry()))

	secret, rotated := kr.HMACSecrets("mcpauth-secret")
	if string(cfg.Secret) != string(secret) || len(cfg.RotatedSecrets) != 1 || string(cfg.RotatedSecrets[0]) != string(rotated[0]) {
		t.Errorf("secrets = %x, %x; want the keyring's mcpauth-secret derivations", cfg.Secret, cfg.RotatedSecrets)
	}

	if cfg.CallbackPath != "/oauth/clever/callback" || cfg.Scope != "clever" || cfg.RefreshTTL.Hours() != 180*24 {
		t.Errorf("callback %q, scope %q, refresh %v; want /oauth/clever/callback, clever, 180 days",
			cfg.CallbackPath, cfg.Scope, cfg.RefreshTTL)
	}

	if cfg.Issuer != "https://clevercloud-mcp.example.com" || !cfg.EnableDCR {
		t.Errorf("issuer %q, DCR %v; want the base URL without its slash, DCR on", cfg.Issuer, cfg.EnableDCR)
	}

	if cfg.ScopeSentence != authScopeSentence || cfg.NextStep != authNextStep || cfg.Branding.SiteURL != testSiteURL {
		t.Errorf("consent lines %q, %q, site %q", cfg.ScopeSentence, cfg.NextStep, cfg.Branding.SiteURL)
	}
}

// plain follows no redirect and keeps no cookie: the Clever Cloud console.
var plain = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// registerClient registers a public client by dynamic registration and returns its id.
func registerClient(t *testing.T, base string) string {
	t.Helper()

	body, err := json.Marshal(map[string]any{
		"client_name": "Test client", "redirect_uris": []string{testClientRedirect}, "token_endpoint_auth_method": "none",
	})
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}

	doc := send(t, http.MethodPost, base+"/oauth/register", "application/json", string(body), http.StatusCreated)

	id, ok := doc[fieldClientID].(string)
	if !ok || id == "" {
		t.Fatalf("registration without a client_id: %v", doc)
	}

	return id
}

func send(t *testing.T, method, target, contentType, body string, want int) map[string]any {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	req.Header.Set("Content-Type", contentType)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}

	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", target, err)
	}

	if resp.StatusCode != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, target, resp.StatusCode, want, raw)
	}

	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode %s: %v", target, err)
	}

	return doc
}

// onlyAPI is the selection of the tests: the Acme organisation and its
// api-prod application alone, read-only, metrics on (the page's defaults).
func onlyAPI(f url.Values) {
	f.Set("org_mode", "only")
	f.Add("org", orgAcme)
	f.Set("resource_mode", "only")
	f.Add("app", appAPI)
}

// onlyWeb is the selection of a second client: the same organisation, the web
// application alone.
func onlyWeb(f url.Values) {
	f.Set("org_mode", "only")
	f.Add("org", orgAcme)
	f.Set("resource_mode", "only")
	f.Add("app", appWeb)
}

// connect runs an MCP client's whole sign-in against a: authorization request,
// consent, the Clever Cloud console (the fake), the selection page that mutate
// edits, then the code exchange. It returns the client's access token.
func connect(t *testing.T, a *testApp, clientID string, mutate func(url.Values)) string {
	t.Helper()

	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))

	b := conformance.NewBrowser(t, a.srv.URL)
	q := url.Values{
		"response_type": {"code"}, fieldClientID: {clientID}, "redirect_uri": {testClientRedirect},
		"state": {"client-state-1"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"}, "scope": {authScope}, "resource": {a.srv.URL + "/mcp"},
	}

	consent := b.Get("/oauth/authorize?" + q.Encode())
	if consent.Status != http.StatusOK {
		t.Fatalf("authorize = %d, want the consent page: %s", consent.Status, consent.Body)
	}

	console := b.Consent(consent, conformance.ActionApprove).Location()
	if console == nil || !strings.HasPrefix(console.String(), a.fake.URL()+"/v2/oauth/authorize") {
		t.Fatalf("after consent: Location %v, want the Clever Cloud console", console)
	}

	page := b.Get(approveAtConsole(t, console).String())
	if page.Status != http.StatusOK || !strings.Contains(page.Body, `name="org_mode"`) {
		t.Fatalf("callback answered %d, want the selection page: %s", page.Status, page.Body)
	}

	back := submitSelection(t, b, page, mutate)

	loc := back.Location()
	if loc == nil || !strings.HasPrefix(loc.String(), testClientRedirect) || loc.Query().Get("code") == "" {
		t.Fatalf("selection ended with %d %v, want a code for the client: %s", back.Status, loc, back.Body)
	}

	tok := send(t, http.MethodPost, a.srv.URL+"/oauth/token", tokenForm, url.Values{
		"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "redirect_uri": {testClientRedirect},
		fieldClientID: {clientID}, "code_verifier": {verifier}, "resource": {a.srv.URL + "/mcp"},
	}.Encode(), http.StatusOK)

	access, ok := tok["access_token"].(string)
	if !ok || access == "" {
		t.Fatalf("token response without an access token: %v", tok)
	}

	return access
}

// approveAtConsole plays the user's approval at the console and returns the
// callback URL it sends the browser back to.
func approveAtConsole(t *testing.T, console *url.URL) *url.URL {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, console.String(), nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	resp, err := plain.Do(req)
	if err != nil {
		t.Fatalf("GET console: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	loc, err := resp.Location()
	if err != nil {
		t.Fatalf("console answered %d without a Location: %v", resp.StatusCode, err)
	}

	return loc
}

var (
	checkedInput = regexp.MustCompile(`<input[^>]*\schecked[^>]*>`)
	nameAttr     = regexp.MustCompile(`\sname="([^"]*)"`)
	valueAttr    = regexp.MustCompile(`\svalue="([^"]*)"`)
)

// submitSelection posts the selection form of page after mutate edited its fields.
func submitSelection(t *testing.T, b *conformance.Browser, page conformance.Answer, mutate func(url.Values)) conformance.Answer {
	t.Helper()

	action, form := conformance.ConsentForm(t, page)

	// A browser also sends the controls that are checked on the page.
	for _, tag := range checkedInput.FindAllString(page.Body, -1) {
		name, value := nameAttr.FindStringSubmatch(tag), valueAttr.FindStringSubmatch(tag)
		if name == nil || value == nil {
			t.Fatalf("checked input without a name or a value: %s", tag)
		}

		form.Add(html.UnescapeString(name[1]), html.UnescapeString(value[1]))
	}

	if mutate != nil {
		mutate(form)
	}

	return b.Post(action, form)
}

// bearer adds an access token to every request.
type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)

	return http.DefaultTransport.RoundTrip(r)
}

// session opens an MCP session on endpoint with token.
func session(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)

	cs, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: &http.Client{Transport: bearer{token: token}},
		MaxRetries: -1, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() { _ = cs.Close() })

	return cs
}

// call runs a tool and returns its result.
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}

	return res
}

// toolText joins the text parts of a tool result.
func toolText(res *mcp.CallToolResult) string {
	var parts []string

	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}

	return strings.Join(parts, " ")
}

// toolNames lists the tools the session sees.
func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()

	var names []string

	for tool, err := range cs.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatalf("tools/list: %v", err)
		}

		names = append(names, tool.Name)
	}

	return names
}
