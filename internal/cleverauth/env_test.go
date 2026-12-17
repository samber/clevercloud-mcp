package cleverauth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	_ "modernc.org/sqlite" // database/sql driver of the raw connection used to break the store

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/cleverauth"
	"github.com/samber/clevercloud-mcp/internal/crypto"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/mcpauth/conformance"
	"github.com/samber/clevercloud-mcp/internal/obs"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	testUserID   = "user_1"
	callbackPath = "/oauth/clever/callback"
	selectPath   = "/oauth/clever/select"
	// clientRedirect is where the MCP clients of the tests send the browser back.
	clientRedirect = "https://client.example.com/callback"
	clientA        = "client-a"
	clientB        = "client-b"
	testScope      = "clever"
	testSecret     = "0123456789abcdef0123456789abcdef"
	clientState    = "client-state-123"
	// clientVerifier is the PKCE verifier of every authorization request.
	clientVerifier = "0123456789abcdef0123456789abcdef0123456789abcdef"
	// rawDSN opens a second connection on the store's file while the store holds its own.
	rawDSN = "?_pragma=busy_timeout(5000)"

	orgAcme = "orga_acme"
	orgSide = "orga_side"
	appAPI  = "app_a1"
	appWeb  = "app_a2"
	appBlog = "app_s1"
	appPers = "app_p1"
	addonPG = "addon_a1"
)

// tapTransport records the answer of every request-token call, which holds the
// request token secret the tests must find nowhere in what is parked.
type tapTransport struct {
	base http.RoundTripper

	mu      sync.Mutex
	secrets []string
	access  []string
}

func (t *tapTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	isRequest := strings.HasSuffix(req.URL.Path, "/oauth/request_token")

	if err != nil || (!isRequest && !strings.HasSuffix(req.URL.Path, "/oauth/access_token")) {
		return resp, err
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if err := resp.Body.Close(); err != nil {
		return nil, err
	}

	resp.Body = io.NopCloser(bytes.NewReader(raw))

	if form, err := url.ParseQuery(string(raw)); err == nil {
		t.mu.Lock()
		if isRequest {
			t.secrets = append(t.secrets, form.Get("oauth_token_secret"))
		} else {
			t.access = append(t.access, form.Get("oauth_token"))
		}
		t.mu.Unlock()
	}

	return resp, nil
}

func (t *tapTransport) requestSecrets() []string {
	t.mu.Lock()
	defer t.mu.Unlock()

	return append([]string(nil), t.secrets...)
}

// accessTokens lists the access tokens the fake handed out at the exchange, in order.
func (t *tapTransport) accessTokens() []string {
	t.mu.Lock()
	defer t.mu.Unlock()

	return append([]string(nil), t.access...)
}

// env is the adapter wired to a fake Clever Cloud, a temporary store and a real
// mcpauth server that renders its pages.
type env struct {
	t      *testing.T
	fake   *clevertest.Server
	client *clever.Client
	tap    *tapTransport
	st     *store.Store
	up     *cleverauth.Upstream
	as     *mcpauth.Server
	srv    *httptest.Server
	logs   *conformance.LogRecorder
	kr     *crypto.Keyring
	dbPath string
	// cred is the access token the fake minted when it added the first user.
	cred clever.Credentials
	// clock is the adapter's clock: tests move it past a session's deadline.
	clock *testClock
	// reg holds the metrics the adapter reports.
	reg *prometheus.Registry
}

// testClock is the real time plus an offset a test can advance.
type testClock struct{ offset atomic.Int64 }

func (c *testClock) now() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }

func (c *testClock) advance(d time.Duration) { c.offset.Add(int64(d)) }

func accountOrgs() []clevertest.Org {
	return []clevertest.Org{
		{ID: testUserID, Name: "alice", Apps: []clevertest.App{{ID: appPers, Name: "personal-app"}}},
		{
			ID: orgAcme, Name: "Acme",
			Apps:   []clevertest.App{{ID: appAPI, Name: "api-prod"}, {ID: appWeb, Name: "web"}},
			Addons: []clevertest.Addon{{ID: addonPG, Name: "pg-main"}},
		},
		{ID: orgSide, Name: "Side project", Apps: []clevertest.App{{ID: appBlog, Name: "blog"}}},
	}
}

func newEnv(t *testing.T, orgs []clevertest.Org, opts ...clevertest.Option) *env {
	t.Helper()

	fake := clevertest.New(t, opts...)
	cred := fake.AddUser(testUserID, orgs)

	tap := &tapTransport{base: http.DefaultTransport}
	client := clever.New(clever.Config{BaseURL: fake.URL(), Consumer: fake.Consumer(), HTTP: &http.Client{Transport: tap}})

	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	kr, err := crypto.ParseKeyring(key)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "db.sqlite")

	st, err := store.Open(t.Context(), dbPath, kr)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	logs := conformance.NewLogRecorder()
	clock := &testClock{}
	reg := prometheus.NewRegistry()
	up := cleverauth.New(cleverauth.Config{
		Observer: obs.NewMetrics(reg),
		Now:      clock.now,
		Client:   client, Store: st, Keyring: kr, CallbackURL: srv.URL + callbackPath, SelectURL: selectPath,
		Log: logs.Logger(),
	})

	as, err := mcpauth.New(mcpauth.Config{
		Issuer:        srv.URL,
		Scope:         testScope,
		ScopeSentence: "read your Clever Cloud account",
		RefreshTTL:    time.Hour,
		CallbackPath:  callbackPath,
		Secret:        []byte(testSecret),
		PageTemplates: cleverauth.PageTemplates(),
		Logger:        logs.Logger(),
	}, st.AuthStore(nil), up)
	if err != nil {
		t.Fatalf("mcpauth.New: %v", err)
	}

	up.UsePages(as)
	up.UseResumer(as)
	as.Mount(mux)
	mux.HandleFunc("POST "+selectPath, up.HandleSelection)

	e := &env{t: t, fake: fake, client: client, tap: tap, st: st, up: up, as: as, srv: srv, logs: logs, kr: kr, dbPath: dbPath, cred: cred, clock: clock, reg: reg}
	e.registerClient(clientA)
	e.registerClient(clientB)

	return e
}

func (e *env) registerClient(id string) {
	e.t.Helper()

	if err := e.st.AuthStore(nil).SaveClient(context.Background(), &mcpauth.Client{
		ID: id, Source: mcpauth.ClientSourceDCR, Name: id, RedirectURIs: []string{clientRedirect},
	}); err != nil {
		e.t.Fatalf("SaveClient %s: %v", id, err)
	}
}

// challenge is the S256 PKCE challenge of clientVerifier.
func challenge() string {
	sum := sha256.Sum256([]byte(clientVerifier))

	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// authorizeURL is a valid authorization request of clientID.
func (e *env) authorizeURL(clientID string) string {
	q := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {clientRedirect}, "state": {clientState},
		"code_challenge": {challenge()}, "code_challenge_method": {"S256"}, "scope": {testScope},
		"resource": {e.srv.URL + "/mcp"},
	}

	return e.srv.URL + "/oauth/authorize?" + q.Encode()
}

// plain follows no redirect and keeps no cookie: the Clever Cloud console.
var plain = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// toConsole starts the sign-in of clientID up to the page of the Clever Cloud
// console and returns the console URL the browser is sent to.
func (e *env) toConsole(b *conformance.Browser, clientID string) *url.URL {
	e.t.Helper()

	consent := b.Get(e.authorizeURL(clientID))
	if consent.Status != http.StatusOK {
		e.t.Fatalf("authorize = %d, want the consent page: %s", consent.Status, consent.Body)
	}

	to := b.Consent(consent, conformance.ActionApprove)

	loc := to.Location()
	if loc == nil || !strings.HasPrefix(loc.String(), e.fake.URL()+"/v2/oauth/authorize") {
		e.t.Fatalf("after consent: status %d, Location %v, want the console: %s", to.Status, loc, to.Body)
	}

	return loc
}

// approveAtConsole plays the user's approval and returns the callback URL the
// console sends the browser back to.
func (e *env) approveAtConsole(console *url.URL) *url.URL {
	e.t.Helper()

	req, err := http.NewRequestWithContext(e.t.Context(), http.MethodGet, console.String(), nil)
	if err != nil {
		e.t.Fatalf("request: %v", err)
	}

	resp, err := plain.Do(req)
	if err != nil {
		e.t.Fatalf("GET console: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		e.t.Fatalf("close: %v", err)
	}

	loc, err := resp.Location()
	if err != nil {
		e.t.Fatalf("console answered %d without a Location: %v", resp.StatusCode, err)
	}

	return loc
}

// selectionPage runs a whole sign-in of clientID as the fake's first user and
// returns the page the browser lands on after the callback.
func (e *env) selectionPage(b *conformance.Browser, clientID string) conformance.Answer {
	e.t.Helper()

	page := b.Get(e.approveAtConsole(e.toConsole(b, clientID)).String())
	if page.Status != http.StatusOK || !strings.Contains(page.Body, `name="org_mode"`) {
		e.t.Fatalf("callback answered %d, want the selection page: %s", page.Status, page.Body)
	}

	return page
}

// submit posts the selection form of page after mutate edited its fields.
func (e *env) submit(b *conformance.Browser, page conformance.Answer, mutate func(url.Values)) conformance.Answer {
	e.t.Helper()

	action, form := conformance.ConsentForm(e.t, page)

	// A browser also sends the controls that are checked on the page.
	for _, tag := range regexp.MustCompile(`<input[^>]*\schecked[^>]*>`).FindAllString(page.Body, -1) {
		name := regexp.MustCompile(`\sname="([^"]*)"`).FindStringSubmatch(tag)
		value := regexp.MustCompile(`\svalue="([^"]*)"`).FindStringSubmatch(tag)

		if name == nil || value == nil {
			e.t.Fatalf("checked input without a name or a value: %s", tag)
		}

		form.Add(html.UnescapeString(name[1]), html.UnescapeString(value[1]))
	}

	if mutate != nil {
		mutate(form)
	}

	return b.Post(action, form)
}

// submitted is a whole sign-in of clientID ending with the form mutate edits.
func (e *env) submitted(clientID string, mutate func(url.Values)) conformance.Answer {
	e.t.Helper()

	b := conformance.NewBrowser(e.t, e.srv.URL)

	return e.submit(b, e.selectionPage(b, clientID), mutate)
}

// wantCode asserts that a redirect carries an authorization code back to the client.
func wantCode(t *testing.T, a conformance.Answer) {
	t.Helper()

	loc := a.Location()
	if loc == nil || !strings.HasPrefix(loc.String(), clientRedirect) || loc.Query().Get("code") == "" {
		t.Fatalf("answer = %d (Location %v), want a redirect with a code: %s", a.Status, loc, a.Body)
	}
}

// wantNoCode asserts that nothing was sent back to the client with a code.
func wantNoCode(t *testing.T, a conformance.Answer) {
	t.Helper()

	if loc := a.Location(); loc != nil && loc.Query().Get("code") != "" {
		t.Fatalf("a code was issued: %s", loc)
	}
}

// wantPage asserts an HTML page of status whose body holds each of parts.
func wantPage(t *testing.T, a conformance.Answer, status int, parts ...string) {
	t.Helper()

	if a.Status != status || a.Location() != nil {
		t.Fatalf("answer = %d (Location %v), want a page %d: %s", a.Status, a.Location(), status, a.Body)
	}

	for _, p := range parts {
		if !strings.Contains(a.Body, p) {
			t.Errorf("page lacks %q: %s", p, a.Body)
		}
	}
}

// wantNoGrant asserts that no grant is stored for the user and clientID.
func (e *env) wantNoGrant(clientID string) {
	e.t.Helper()

	if _, err := e.st.GrantFor(e.t.Context(), e.user().ID, clientID); err == nil {
		e.t.Fatalf("a grant is stored for %s, want none", clientID)
	}
}

// user returns the stored user of the fake's first account.
func (e *env) user() store.User {
	e.t.Helper()

	u, err := e.st.UserByCleverID(e.t.Context(), testUserID)
	if err != nil {
		e.t.Fatalf("user not stored: %v", err)
	}

	return u
}

// grant returns the stored grant of the user for clientID.
func (e *env) grant(clientID string) grants.Grant {
	e.t.Helper()

	g, err := e.st.GrantFor(e.t.Context(), e.user().ID, clientID)
	if err != nil {
		e.t.Fatalf("GrantFor %s: %v", clientID, err)
	}

	return g
}

// storedToken returns the user's stored Clever Cloud token.
func (e *env) storedToken() clever.Credentials {
	e.t.Helper()

	tok, err := e.st.CleverToken(e.t.Context(), e.user().ID)
	if err != nil {
		e.t.Fatalf("CleverToken: %v", err)
	}

	return clever.Credentials{Token: tok.Token, Secret: tok.Secret}
}

// operations lists the operations the fake saw, in order.
func (e *env) operations() []string {
	var ops []string
	for _, r := range e.fake.Requests() {
		ops = append(ops, r.Operation)
	}

	return ops
}

func (e *env) sawOperation(name string) bool {
	return slices.Contains(e.operations(), name)
}

// rawDB opens a second connection on the store's file.
func (e *env) rawDB() *sql.DB {
	e.t.Helper()

	db, err := sql.Open("sqlite", e.dbPath+rawDSN)
	if err != nil {
		e.t.Fatalf("open raw db: %v", err)
	}

	e.t.Cleanup(func() {
		if err := db.Close(); err != nil {
			e.t.Errorf("close raw db: %v", err)
		}
	})

	return db
}

// inputTag returns the <input> of the page with name and value.
func inputTag(body, name, value string) (string, bool) {
	re := regexp.MustCompile(`<input[^>]*name="` + regexp.QuoteMeta(name) + `"[^>]*value="` + regexp.QuoteMeta(value) + `"[^>]*>`)
	tag := re.FindString(body)

	return tag, tag != ""
}

// isChecked reports whether the input with name and value is on the page, checked.
func isChecked(body, name, value string) bool {
	tag, ok := inputTag(body, name, value)

	return ok && strings.Contains(tag, "checked")
}

var plainPoster = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// rawPost posts form to the selection route with exactly the Cookie header
// given (none when empty), and returns the status and body.
func (e *env) rawPost(cookie, action string, form url.Values) (int, string) {
	e.t.Helper()

	req, err := http.NewRequestWithContext(e.t.Context(), http.MethodPost, e.srv.URL+action, strings.NewReader(form.Encode()))
	if err != nil {
		e.t.Fatalf("request: %v", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}

	resp, err := plainPoster.Do(req)
	if err != nil {
		e.t.Fatalf("POST selection: %v", err)
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read: %v", err)
	}

	return resp.StatusCode, string(body)
}
