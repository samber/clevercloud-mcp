package clevertest_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
)

const (
	callbackURL = "https://mcp.example.test/oauth/clever/callback"

	orgOne   = "orga_1"
	orgTwo   = "orga_2"
	appOne   = "app_1"
	appTwo   = "app_2"
	addonOne = "addon_1"
	// addonOneReal is the add-on's real id, the second name the add-on routes accept.
	addonOneReal = "postgresql_real-1"

	secretEnvName = "DATABASE_PASSWORD"
	addonEnvName  = "POSTGRESQL_ADDON_PASSWORD"

	lineZero  = "line zero"
	lineOne   = "line one"
	lineThree = "line three"
	lineFour  = "line four"
	pathSelf  = "/v2/self"

	userOne = "user_one"
	userTwo = "user_two"

	// testTimeout bounds every blocking wait of a test so a hang fails instead of stalling the run.
	testTimeout = 10 * time.Second
	// pollInterval is how often a test polls for an asynchronous effect.
	pollInterval = 5 * time.Millisecond
)

func fixtureOne() []clevertest.Org {
	return []clevertest.Org{{
		ID:   orgOne,
		Name: "Acme",
		Apps: []clevertest.App{{
			ID:     appOne,
			Name:   "web",
			Env:    map[string]string{secretEnvName: "s3cret-db-password", "PORT": "8080", "API_TOKEN": "tok-123"}, //nolint:gosec // G101: fake credentials for the fixture.
			Logs:   []string{lineZero, lineOne, "line two", lineThree, lineFour},
			Linked: []string{addonOne},
		}},
		Addons: []clevertest.Addon{{
			ID:     addonOne,
			RealID: addonOneReal,
			Name:   "main-db",
			Env:    map[string]string{addonEnvName: "addon-pw", "POSTGRESQL_ADDON_HOST": "db.example.test"},
			Logs:   []string{"addon boot", "addon ready"},
		}},
	}}
}

func fixtureTwo() []clevertest.Org {
	return []clevertest.Org{{
		ID:   orgTwo,
		Name: "Other",
		Apps: []clevertest.App{{ID: appTwo, Name: "secret-app", Env: map[string]string{"OTHER": "x"}}},
	}}
}

// newTwoUsers starts a fake with two users owning disjoint organisations.
func newTwoUsers(t *testing.T, opts ...clevertest.Option) (*clevertest.Server, clever.Credentials, clever.Credentials) {
	t.Helper()

	srv := clevertest.New(t, opts...)
	one := srv.AddUser(userOne, fixtureOne())
	two := srv.AddUser(userTwo, fixtureTwo())

	return srv, one, two
}

func newOneUser(t *testing.T, opts ...clevertest.Option) (*clevertest.Server, clever.Credentials) {
	t.Helper()

	srv := clevertest.New(t, opts...)

	return srv, srv.AddUser(userOne, fixtureOne())
}

func newClient(srv *clevertest.Server) *clever.Client {
	return clever.New(clever.Config{BaseURL: srv.URL(), Consumer: srv.Consumer()})
}

// noRedirect makes the HTTP client hand back a 3xx instead of following it.
func noRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func signedRequest(t *testing.T, srv *clevertest.Server, c clever.Consumer, cred clever.Credentials, method, path string, at time.Time) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL()+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	nonce, err := clever.NewNonce()
	if err != nil {
		t.Fatal(err)
	}

	if err := clever.Sign(req, c, cred, nonce, at); err != nil {
		t.Fatal(err)
	}

	return req
}

// call sends a correctly signed request and returns the status and the body.
func call(t *testing.T, srv *clevertest.Server, cred clever.Credentials, method, path string) (int, []byte) {
	t.Helper()

	return send(t, signedRequest(t, srv, srv.Consumer(), cred, method, path, time.Now()))
}

func send(t *testing.T, req *http.Request) (int, []byte) {
	t.Helper()

	resp, err := noRedirect().Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	}()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, body
}

func mustJSON(t *testing.T, body []byte) any {
	t.Helper()

	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("not JSON: %v: %s", err, body)
	}

	return v
}

func wantStatus(t *testing.T, srv *clevertest.Server, cred clever.Credentials, method, path string, want int) []byte {
	t.Helper()

	got, body := call(t, srv, cred, method, path)
	if got != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, got, want, body)
	}

	return body
}

func lastRecorded(t *testing.T, srv *clevertest.Server) clevertest.Recorded {
	t.Helper()

	reqs := srv.Requests()
	if len(reqs) == 0 {
		t.Fatal("no request recorded")
	}

	return reqs[len(reqs)-1]
}

func errKind(t *testing.T, err error) clever.Kind {
	t.Helper()

	var ce *clever.Error
	if !errors.As(err, &ce) {
		t.Fatalf("not a *clever.Error: %v", err)
	}

	return ce.Kind
}

func wantUnauthorized(t *testing.T, req *http.Request) {
	t.Helper()

	if got, body := send(t, req); got != http.StatusUnauthorized || !json.Valid(body) {
		t.Errorf("status %d body %s, want 401 with a JSON body", got, body)
	}
}

func TestFake_RecordsValidSignature(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	wantStatus(t, srv, cred, http.MethodGet, pathSelf, http.StatusOK)

	rec := lastRecorded(t, srv)
	if !rec.SignatureOK || rec.Operation != "self" || rec.Status != http.StatusOK || rec.Method != http.MethodGet || rec.Path != pathSelf || rec.User != userOne {
		t.Errorf("unexpected record %+v", rec)
	}
}

func TestFake_RejectsBadSignature(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	now := time.Now()

	badConsumer := srv.Consumer()
	badConsumer.Secret += "x"

	tampered := signedRequest(t, srv, srv.Consumer(), cred, http.MethodGet, pathSelf, now)
	tampered.URL.Path = "/v2/summary"

	tests := map[string]*http.Request{
		"wrong token secret":          signedRequest(t, srv, srv.Consumer(), clever.Credentials{Token: cred.Token, Secret: cred.Secret + "x"}, http.MethodGet, pathSelf, now),
		"wrong consumer secret":       signedRequest(t, srv, badConsumer, cred, http.MethodGet, pathSelf, now),
		"request modified after sign": tampered,
		"unknown token":               signedRequest(t, srv, srv.Consumer(), clever.Credentials{Token: "ghost", Secret: "x"}, http.MethodGet, pathSelf, now),
		"no token at all":             signedRequest(t, srv, srv.Consumer(), clever.Credentials{}, http.MethodGet, pathSelf, now),
	}

	for name, req := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			wantUnauthorized(t, req)
		})
	}
}

func TestFake_MalformedAuthorizationRejected(t *testing.T) {
	t.Parallel()

	srv, _ := newOneUser(t)

	for _, header := range []string{"", "Bearer abc", "OAuth", `OAuth oauth_token="x"`, "OAuth oauth_token=%zz", `OAuth oauth_token="%zz"`} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL()+pathSelf, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		if header != "" {
			req.Header.Set("Authorization", header)
		}

		wantUnauthorized(t, req)
	}
}

func TestFake_FailedRequestIsRecordedAsNotSigned(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	bad := clever.Credentials{Token: cred.Token, Secret: "nope"}

	send(t, signedRequest(t, srv, srv.Consumer(), bad, http.MethodGet, pathSelf, time.Now()))

	rec := lastRecorded(t, srv)
	if rec.SignatureOK || rec.Status != http.StatusUnauthorized || rec.User != "" {
		t.Errorf("record %+v, want unsigned 401 with no user", rec)
	}
}

func approve(t *testing.T, authorizeURL string) *url.URL {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, authorizeURL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := noRedirect().Do(req)
	if err != nil {
		t.Fatal(err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize status %d, want 302", resp.StatusCode)
	}

	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}

	return loc
}

// approveFor approves authorizeURL, checks the callback it redirects to and returns the verifier.
func approveFor(t *testing.T, authorizeURL string, reqCred clever.Credentials) string {
	t.Helper()

	loc := approve(t, authorizeURL)

	if loc.Scheme+"://"+loc.Host+loc.Path != callbackURL {
		t.Errorf("redirect to %q, want the callback", loc)
	}

	if got := loc.Query().Get("oauth_token"); got != reqCred.Token {
		t.Errorf("callback oauth_token %q, want the request token", got)
	}

	verifier := loc.Query().Get("oauth_verifier")
	if verifier == "" {
		t.Fatal("no oauth_verifier in the callback")
	}

	return verifier
}

func TestFake_AccessTokenFlow(t *testing.T) {
	t.Parallel()

	srv := clevertest.New(t)
	srv.AddUser(userOne, fixtureOne())

	c := newClient(srv)
	ctx := t.Context()

	reqCred, authorizeURL, err := c.RequestToken(ctx, callbackURL)
	if err != nil {
		t.Fatalf("request token: %v", err)
	}

	verifier := approveFor(t, authorizeURL, reqCred)

	// A wrong verifier is refused and does not burn the right one.
	if _, err := c.AccessToken(ctx, reqCred, "wrong"); err == nil || errKind(t, err) != clever.KindUnauthorized {
		t.Errorf("wrong verifier: %v, want KindUnauthorized", err)
	}

	access, err := c.AccessToken(ctx, reqCred, verifier)
	if err != nil {
		t.Fatalf("access token: %v", err)
	}

	if access.Token == "" || access.Token == reqCred.Token {
		t.Errorf("access token %q should be fresh", access.Token)
	}

	self, err := c.Self(ctx, access)
	if err != nil || self.ID != userOne {
		t.Errorf("self with the minted token: %+v %v, want %q", self, err, userOne)
	}

	if _, err := c.AccessToken(ctx, reqCred, verifier); err == nil || errKind(t, err) != clever.KindUnauthorized {
		t.Errorf("verifier reuse: %v, want KindUnauthorized", err)
	}

	wantOperations(t, srv, "oauth_request_token", "oauth_authorize", "oauth_access_token", "self")
}

func wantOperations(t *testing.T, srv *clevertest.Server, want ...string) {
	t.Helper()

	var ops []string
	for _, r := range srv.Requests() {
		ops = append(ops, r.Operation)
	}

	for _, w := range want {
		if !slices.Contains(ops, w) {
			t.Errorf("operation %q not recorded in %v", w, ops)
		}
	}
}

func TestFake_AuthorizeUserOption(t *testing.T) {
	t.Parallel()

	srv := clevertest.New(t, clevertest.WithAuthorizeUser(userTwo))
	srv.AddUser(userOne, fixtureOne())
	srv.AddUser(userTwo, fixtureTwo())

	c := newClient(srv)

	reqCred, authorizeURL, err := c.RequestToken(t.Context(), callbackURL)
	if err != nil {
		t.Fatal(err)
	}

	access, err := c.AccessToken(t.Context(), reqCred, approve(t, authorizeURL).Query().Get("oauth_verifier"))
	if err != nil {
		t.Fatal(err)
	}

	self, err := c.Self(t.Context(), access)
	if err != nil {
		t.Fatal(err)
	}

	if self.ID != userTwo {
		t.Errorf("self %q, want %q", self.ID, userTwo)
	}
}

func TestFake_RecordsRevocation(t *testing.T) {
	t.Parallel()

	srv, one, two := newTwoUsers(t)
	c := newClient(srv)
	ctx := t.Context()

	if got := srv.RevokedTokens(); len(got) != 0 {
		t.Fatalf("revoked before any call: %v", got)
	}

	// Revoking another user's token is a 404 and revokes nothing.
	if err := c.RevokeToken(ctx, one, two.Token); err == nil || errKind(t, err) != clever.KindNotFound {
		t.Errorf("revoking a foreign token: %v, want KindNotFound", err)
	}

	if got := srv.RevokedTokens(); len(got) != 0 {
		t.Fatalf("foreign revocation recorded: %v", got)
	}

	if _, err := c.Self(ctx, two); err != nil {
		t.Fatalf("foreign token should still work: %v", err)
	}

	if err := c.RevokeToken(ctx, one, one.Token); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	if got := srv.RevokedTokens(); len(got) != 1 || got[0] != one.Token {
		t.Errorf("RevokedTokens() = %v, want [%s]", got, one.Token)
	}

	if _, err := c.Self(ctx, one); err == nil || errKind(t, err) != clever.KindUnauthorized {
		t.Errorf("a revoked token must answer 401, got %v", err)
	}

	got := srv.RevokedTokens()
	got[0] = "mutated"

	if srv.RevokedTokens()[0] != one.Token {
		t.Error("RevokedTokens must return a copy")
	}
}

// readEvents reads SSE events (id, event, data) from body until n are read or the
// stream ends; it returns what it read and whether the stream ended.
func readEvents(t *testing.T, r *bufio.Reader, n int) ([]clever.SSEEvent, bool) {
	t.Helper()

	var (
		events []clever.SSEEvent
		cur    clever.SSEEvent
		seen   bool
	)

	for len(events) < n {
		line, err := r.ReadString('\n')
		if err != nil {
			return events, true
		}

		line = strings.TrimRight(line, "\r\n")

		switch {
		case line == "":
			if seen {
				events = append(events, cur)
				cur, seen = clever.SSEEvent{}, false
			}
		case strings.HasPrefix(line, "id: "):
			cur.ID, seen = strings.TrimPrefix(line, "id: "), true
		case strings.HasPrefix(line, "event: "):
			cur.Event, seen = strings.TrimPrefix(line, "event: "), true
		case strings.HasPrefix(line, "data: "):
			cur.Data, seen = strings.TrimPrefix(line, "data: "), true
		}
	}

	return events, false
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(testTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(pollInterval)
	}
}

// openStream opens a signed log stream and returns its reader; the body closes at cleanup.
func openStream(ctx context.Context, t *testing.T, srv *clevertest.Server, cred clever.Credentials, path string) *bufio.Reader {
	t.Helper()

	req := signedRequest(t, srv, srv.Consumer(), cred, http.MethodGet, path, time.Now()).WithContext(ctx)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	})

	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d content type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	return bufio.NewReader(resp.Body)
}

func TestFake_EndlessLogsNeverEnds(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t, clevertest.WithEndlessLogs())

	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()

	br := openStream(ctx, t, srv, cred, "/v4/logs/organisations/"+orgOne+"/applications/"+appOne+"/logs")

	// The five stored lines come first, then the stream keeps producing.
	const batch = 5

	events, ended := readEvents(t, br, batch)
	if ended || len(events) != batch {
		t.Fatalf("read %d events, ended=%v", len(events), ended)
	}

	for _, ev := range events {
		if ev.Event != "APPLICATION_LOG" {
			t.Errorf("event %q, want APPLICATION_LOG", ev.Event)
		}
	}

	more, ended := readEvents(t, br, batch)
	if ended || len(more) != batch {
		t.Fatalf("stream stopped producing: %d events, ended=%v", len(more), ended)
	}

	for _, ev := range more {
		if ev.Event == "END_OF_STREAM" {
			t.Fatal("an endless stream sent END_OF_STREAM")
		}
	}

	if srv.OpenStreams() != 1 {
		t.Errorf("OpenStreams() = %d, want 1 while reading", srv.OpenStreams())
	}

	// A client disconnect must release the handler so the test server can close.
	cancel()

	waitFor(t, "the handler to return after the client disconnected", func() bool { return srv.OpenStreams() == 0 })
}

// readLogMessages reads a whole finite log stream and returns the message of each
// event and whether the stream was cut before END_OF_STREAM.
func readLogMessages(t *testing.T, srv *clevertest.Server, cred clever.Credentials, path, lastID string) ([]string, bool) {
	t.Helper()

	req := signedRequest(t, srv, srv.Consumer(), cred, http.MethodGet, path, time.Now())
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	}()

	events, more, _, err := clever.ReadSSE(t.Context(), resp.Body, 100, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	var msgs []string

	for _, ev := range events {
		var data struct {
			Message string `json:"message"`
		}

		if err := json.Unmarshal([]byte(ev.Data), &data); err != nil {
			t.Fatalf("data %q: %v", ev.Data, err)
		}

		msgs = append(msgs, data.Message)
	}

	return msgs, more
}

func rfc3339Query(name string, index int) string {
	return name + "=" + url.QueryEscape(clevertest.LineTime(index).Format(time.RFC3339))
}

func TestFake_FiniteLogsHonorQueryAndLastEventID(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	base := "/v4/logs/organisations/" + orgOne + "/applications/" + appOne + "/logs"

	tests := []struct {
		name   string
		query  string
		lastID string
		want   []string
	}{
		{"everything", "", "", []string{lineZero, lineOne, "line two", lineThree, lineFour}},
		{"limit", "?limit=2", "", []string{lineZero, lineOne}},
		{"limit zero means none", "?limit=0", "", nil},
		{"since", "?" + rfc3339Query("since", 3), "", []string{lineThree, lineFour}},
		{"until is exclusive", "?" + rfc3339Query("until", 2), "", []string{lineZero, lineOne}},
		{"since and limit", "?" + rfc3339Query("since", 1) + "&limit=1", "", []string{lineOne}},
		{"last event id resumes after that event", "", "3", []string{lineThree, lineFour}},
		{"last event id past the end", "", "99", nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, more := readLogMessages(t, srv, cred, base+tc.query, tc.lastID)
			if more {
				t.Error("a finite stream must end with END_OF_STREAM")
			}

			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("resource logs of an add-on by real id", func(t *testing.T) {
		t.Parallel()

		got, _ := readLogMessages(t, srv, cred, "/v4/logs/organisations/"+orgOne+"/resources/"+addonOneReal+"/logs", "")
		if !slices.Equal(got, []string{"addon boot", "addon ready"}) {
			t.Errorf("got %q", got)
		}
	})

	t.Run("event names", func(t *testing.T) {
		t.Parallel()

		for path, want := range map[string]string{
			base: "APPLICATION_LOG",
			"/v4/logs/organisations/" + orgOne + "/resources/" + addonOne + "/logs": "RESOURCE_LOG",
		} {
			br := openStream(t.Context(), t, srv, cred, path)

			events, _ := readEvents(t, br, 1)
			if len(events) != 1 || events[0].Event != want {
				t.Errorf("%s: events %+v, want event %s", path, events, want)
			}
		}
	})

	t.Run("foreign add-on or app is 404", func(t *testing.T) {
		t.Parallel()

		wantStatus(t, srv, cred, http.MethodGet, "/v4/logs/organisations/"+orgOne+"/applications/"+appTwo+"/logs", http.StatusNotFound)
		wantStatus(t, srv, cred, http.MethodGet, "/v4/logs/organisations/"+orgTwo+"/applications/"+appTwo+"/logs", http.StatusNotFound)
		wantStatus(t, srv, cred, http.MethodGet, "/v4/logs/organisations/"+orgOne+"/resources/nope/logs", http.StatusNotFound)
	})
}

func TestFake_ReplayedNonceRejected(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)

	first := signedRequest(t, srv, srv.Consumer(), cred, http.MethodGet, "/v2/self", time.Now())
	if got, _ := send(t, first); got != http.StatusOK {
		t.Fatalf("first use: status %d, want 200", got)
	}

	replay, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL()+"/v2/self", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	replay.Header.Set("Authorization", first.Header.Get("Authorization"))

	if got, _ := send(t, replay); got != http.StatusUnauthorized {
		t.Errorf("replay: status %d, want 401", got)
	}

	// The same nonce at another timestamp is a different triple.
	other := signedRequest(t, srv, srv.Consumer(), cred, http.MethodGet, "/v2/self", time.Now().Add(-time.Second))
	if got, _ := send(t, other); got != http.StatusOK {
		t.Errorf("fresh nonce: status %d, want 200", got)
	}
}

func TestFake_ForeignResourceIs404(t *testing.T) {
	t.Parallel()

	srv, one, two := newTwoUsers(t)

	own := []string{
		"/v2/organisations/" + orgOne + "/applications",
		"/v2/organisations/" + orgOne + "/applications/" + appOne,
		"/v2/organisations/" + orgOne + "/applications/" + appOne + "/env",
		"/v2/organisations/" + orgOne + "/applications/" + appOne + "/deployments",
		"/v2/organisations/" + orgOne + "/addons",
		"/v2/organisations/" + orgOne + "/addons/" + addonOne + "/env",
	}

	for _, p := range own {
		wantStatus(t, srv, one, http.MethodGet, p, http.StatusOK)
	}

	foreign := []string{
		// Another user's organisation.
		"/v2/organisations/" + orgTwo + "/applications",
		"/v2/organisations/" + orgTwo + "/applications/" + appTwo,
		"/v2/organisations/" + orgTwo + "/applications/" + appTwo + "/env",
		"/v2/organisations/" + orgTwo + "/addons",
		// Another user's application under the caller's own organisation.
		"/v2/organisations/" + orgOne + "/applications/" + appTwo,
		"/v2/organisations/" + orgOne + "/applications/" + appTwo + "/env",
		"/v2/organisations/" + orgOne + "/applications/" + appTwo + "/deployments",
		"/v2/organisations/" + orgOne + "/applications/" + appTwo + "/addons/env",
		"/v2/organisations/" + orgOne + "/addons/addon_nope",
		"/v2/organisations/" + orgOne + "/addons/addon_nope/env",
		"/v2/organisations/nope/applications",
	}

	for _, p := range foreign {
		body := wantStatus(t, srv, one, http.MethodGet, p, http.StatusNotFound)
		if strings.Contains(string(body), "secret-app") || strings.Contains(string(body), appTwo+`"`) {
			t.Errorf("%s leaked data: %s", p, body)
		}
	}

	// The same holds in the other direction, and for writes.
	wantStatus(t, srv, two, http.MethodGet, "/v2/organisations/"+orgOne+"/applications", http.StatusNotFound)
	wantStatus(t, srv, one, http.MethodPost, "/v2/organisations/"+orgTwo+"/applications/"+appTwo+"/instances", http.StatusNotFound)

	if status, _ := postMint(t, srv, one, "/v4/stats/organisations/"+orgTwo+"/tokens/read", mintBody); status != http.StatusNotFound {
		t.Errorf("foreign organisation mint: status %d, want 404", status)
	}

	for _, r := range srv.Requests() {
		if r.Operation == "redeploy_application" && r.Status == http.StatusOK {
			t.Error("a foreign redeploy succeeded")
		}
	}
}

func TestFake_AddonLookupByRealID(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)

	for _, id := range []string{addonOne, addonOneReal} {
		body := wantStatus(t, srv, cred, http.MethodGet, "/v2/organisations/"+orgOne+"/addons/"+id, http.StatusOK)

		var got struct {
			ID     string `json:"id"`
			RealID string `json:"realId"`
		}

		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}

		if got.ID != addonOne || got.RealID != addonOneReal {
			t.Errorf("lookup %q returned id %q realId %q", id, got.ID, got.RealID)
		}

		env := wantStatus(t, srv, cred, http.MethodGet, "/v2/organisations/"+orgOne+"/addons/"+id+"/env", http.StatusOK)
		if !strings.Contains(string(env), addonEnvName) {
			t.Errorf("env by %q lacks %s: %s", id, addonEnvName, env)
		}
	}
}

func TestFake_UnknownConsumerRejected(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)

	other := clever.Consumer{Key: "someone-else", Secret: srv.Consumer().Secret}

	req := signedRequest(t, srv, other, cred, http.MethodGet, "/v2/self", time.Now())
	if got, _ := send(t, req); got != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", got)
	}

	// Through the real client too, and for the request-token step.
	c := clever.New(clever.Config{BaseURL: srv.URL(), Consumer: other})

	if _, err := c.Self(t.Context(), cred); err == nil || errKind(t, err) != clever.KindUnauthorized {
		t.Errorf("Self: %v, want KindUnauthorized", err)
	}

	if _, _, err := c.RequestToken(t.Context(), callbackURL); err == nil || errKind(t, err) != clever.KindUnauthorized {
		t.Errorf("RequestToken: %v, want KindUnauthorized", err)
	}
}

func TestFake_SkewedTimestampRejected(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)

	tests := []struct {
		name string
		skew time.Duration
		want int
	}{
		{"in step", 0, http.StatusOK},
		{"4 minutes behind", -4 * time.Minute, http.StatusOK},
		{"4 minutes ahead", 4 * time.Minute, http.StatusOK},
		{"6 minutes behind", -6 * time.Minute, http.StatusUnauthorized},
		{"6 minutes ahead", 6 * time.Minute, http.StatusUnauthorized},
		{"a day behind", -24 * time.Hour, http.StatusUnauthorized},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := signedRequest(t, srv, srv.Consumer(), cred, http.MethodGet, "/v2/self", time.Now().Add(tc.skew))
			if got, body := send(t, req); got != tc.want {
				t.Errorf("status %d, want %d: %s", got, tc.want, body)
			}
		})
	}
}

// redeploy asks for a redeploy without cache and returns the deployment id.
func redeploy(t *testing.T, srv *clevertest.Server, cred clever.Credentials) string {
	t.Helper()

	body := wantStatus(t, srv, cred, http.MethodPost, "/v2/organisations/"+orgOne+"/applications/"+appOne+"/instances?useCache=false", http.StatusOK)

	var msg struct {
		DeploymentID string `json:"deploymentId"`
		Type         string `json:"type"`
	}

	if err := json.Unmarshal(body, &msg); err != nil || msg.DeploymentID == "" || msg.Type != "success" {
		t.Fatalf("answer %s: %v", body, err)
	}

	return msg.DeploymentID
}

func TestFake_RedeployRecorded(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	deployments := "/v2/organisations/" + orgOne + "/applications/" + appOne + "/deployments"

	if list, ok := mustJSON(t, wantStatus(t, srv, cred, http.MethodGet, deployments, http.StatusOK)).([]any); !ok || len(list) != 0 {
		t.Fatalf("deployments before the redeploy: %v", list)
	}

	deploymentID := redeploy(t, srv, cred)

	rec := lastRecorded(t, srv)
	if rec.Operation != "redeploy_application" || rec.RawQuery != "useCache=false" || rec.Method != http.MethodPost || !rec.SignatureOK {
		t.Errorf("record %+v", rec)
	}

	after, ok := mustJSON(t, wantStatus(t, srv, cred, http.MethodGet, deployments, http.StatusOK)).([]any)
	if !ok || len(after) != 1 {
		t.Fatalf("deployments after: %v", after)
	}

	if dep, isMap := after[0].(map[string]any); !isMap || dep["uuid"] != deploymentID {
		t.Errorf("deployment %v does not carry deployment id %q", after[0], deploymentID)
	}
}

type envPairs []struct{ Name, Value string }

func (p envPairs) names() []string {
	out := make([]string, len(p))
	for i, e := range p {
		out[i] = e.Name
	}

	return out
}

func (p envPairs) has(name, value string) bool {
	return slices.ContainsFunc(p, func(e struct{ Name, Value string }) bool { return e.Name == name && e.Value == value })
}

func getEnv(t *testing.T, srv *clevertest.Server, cred clever.Credentials, path string) envPairs {
	t.Helper()

	var env envPairs
	if err := json.Unmarshal(wantStatus(t, srv, cred, http.MethodGet, path, http.StatusOK), &env); err != nil {
		t.Fatal(err)
	}

	return env
}

func TestFake_EnvIncludesAddonCredentials(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	app := "/v2/organisations/" + orgOne + "/applications/" + appOne

	env := getEnv(t, srv, cred, app+"/env")
	if names := env.names(); !slices.IsSorted(names) || len(names) != 3 || !env.has(secretEnvName, "s3cret-db-password") {
		t.Errorf("app env %+v, want 3 pairs sorted by name including %s", env, secretEnvName)
	}

	var linked []struct {
		ProviderID string   `json:"provider_id"`
		AddonID    string   `json:"addon_id"`
		AddonName  string   `json:"addon_name"`
		Env        envPairs `json:"env"`
	}

	if err := json.Unmarshal(wantStatus(t, srv, cred, http.MethodGet, app+"/addons/env", http.StatusOK), &linked); err != nil {
		t.Fatal(err)
	}

	if len(linked) != 1 || linked[0].AddonID != addonOne || linked[0].AddonName != "main-db" || linked[0].ProviderID == "" {
		t.Fatalf("linked env %+v", linked)
	}

	if !linked[0].Env.has(addonEnvName, "addon-pw") {
		t.Errorf("linked env lacks the add-on credential: %+v", linked[0].Env)
	}

	addonEnv := getEnv(t, srv, cred, "/v2/organisations/"+orgOne+"/addons/"+addonOne+"/env")
	if got := addonEnv.names(); !slices.Equal(got, []string{"POSTGRESQL_ADDON_HOST", addonEnvName}) {
		t.Errorf("add-on env names %v, want 2 sorted names", got)
	}
}

// mintBody is the stats token request body Clever Cloud takes.
const mintBody = `{"applications":["metrics"],"ttl":"PT15M"}`

// postMint sends a signed stats token request with body to path.
func postMint(t *testing.T, srv *clevertest.Server, cred clever.Credentials, path, body string) (int, []byte) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/json")

	nonce, err := clever.NewNonce()
	if err != nil {
		t.Fatal(err)
	}

	if err := clever.Sign(req, srv.Consumer(), cred, nonce, time.Now()); err != nil {
		t.Fatal(err)
	}

	return send(t, req)
}

func metricsToken(t *testing.T, srv *clevertest.Server, cred clever.Credentials, org string) string {
	t.Helper()

	path := "/v4/stats/organisations/" + org + "/tokens/read"

	status, body := postMint(t, srv, cred, path, mintBody)
	if status != http.StatusCreated {
		t.Fatalf("POST %s: status %d, want 201: %s", path, status, body)
	}

	var tok struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expiresAt"`
	}

	if err := json.Unmarshal(body, &tok); err != nil || tok.Token == "" || tok.ExpiresAt == "" {
		t.Fatalf("token answer %s: %v", body, err)
	}

	exp, err := time.Parse(time.RFC3339Nano, tok.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}

	if d := time.Until(exp); d < 14*time.Minute || d > 15*time.Minute {
		t.Errorf("token valid for %v, want the 15 minutes asked for", d)
	}

	return tok.Token
}

// The fake takes the mint body Clever Cloud takes and refuses the others, the
// old guess (a list of application ids and a number of seconds) first.
func TestFake_StatsTokenBody(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	orgRoute := "/v4/stats/organisations/" + orgOne + "/tokens/read"
	appRoute := "/v4/stats/organisations/" + orgOne + "/resources/" + appOne + "/tokens/read"

	for _, body := range []string{
		`{"applications":["` + appOne + `"],"ttl":900}`,
		`{"applications":[],"ttl":"PT15M"}`,
		`{"applications":["metrics"],"ttl":900}`,
		`{"applications":["metrics"],"ttl":"15m"}`,
		`{"applications":["metrics","accessLogs"],"ttl":"PT15M"}`,
		`not json`,
	} {
		for _, path := range []string{orgRoute, appRoute} {
			if status, answer := postMint(t, srv, cred, path, body); status != http.StatusBadRequest {
				t.Errorf("%s with %s: status %d, want 400: %s", path, body, status, answer)
			}
		}
	}

	for _, path := range []string{orgRoute, appRoute, "/v4/stats/organisations/" + orgOne + "/resources/" + addonOne + "/tokens/read"} {
		if status, answer := postMint(t, srv, cred, path, mintBody); status != http.StatusCreated {
			t.Errorf("%s: status %d, want 201: %s", path, status, answer)
		}
	}

	// The add-on is told apart from the application on the shared route.
	if rec := lastRecorded(t, srv); rec.Operation != "stats_token_addon" {
		t.Errorf("add-on mint recorded as %q, want stats_token_addon", rec.Operation)
	}

	// A resource of another organisation, or none, is not found.
	for _, id := range []string{appTwo, "app_nope", "addon_nope"} {
		path := "/v4/stats/organisations/" + orgOne + "/resources/" + id + "/tokens/read"
		if status, _ := postMint(t, srv, cred, path, mintBody); status != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, status)
		}
	}
}

// The proxy answers with the label values rewritten, like Clever Cloud's: '-'
// to '_' in the ids, '.' to '_' in the name; and the name listing refuses a
// match[] without a __name__ matcher.
func TestFake_ProxyRewritesLabelsAndRefusesBareMatch(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	token := metricsToken(t, srv, cred, orgOne)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		srv.PromQLURL()+"/api/v1/query?time=1700000000&query="+url.QueryEscape(`mem.used_percent{app_id="app_a-b",owner_id="orga_c-d"}`), http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	req.SetBasicAuth("metrics", token)

	status, body := send(t, req)
	if status != http.StatusOK || !strings.Contains(string(body), `"app_id":"app_a_b"`) ||
		!strings.Contains(string(body), `"owner_id":"orga_c_d"`) || !strings.Contains(string(body), `"__name__":"mem_used_percent"`) {
		t.Errorf("status %d, answer %s: want rewritten labels", status, body)
	}

	for match, want := range map[string]int{`{owner_id="orga_1"}`: http.StatusBadRequest, `{__name__=~"cpu.*"}`: http.StatusOK} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			srv.PromQLURL()+"/api/v1/label/__name__/values?match[]="+url.QueryEscape(match), http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		req.SetBasicAuth("metrics", token)

		if got, answer := send(t, req); got != want {
			t.Errorf("match[]=%s: status %d, want %d: %s", match, got, want, answer)
		}
	}
}

// promQuery runs a query and returns the status and the app ids of the series.
func promQuery(t *testing.T, srv *clevertest.Server, token, query string) (int, []string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.PromQLURL()+"/api/v1/query?query="+url.QueryEscape(query)+"&time=1700000000", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	if token != "" {
		req.SetBasicAuth("metrics", token)
	}

	status, body := send(t, req)
	if status != http.StatusOK {
		return status, nil
	}

	var res struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  []any             `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}

	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("answer %s: %v", body, err)
	}

	if res.Status != "success" || res.Data.ResultType != "vector" {
		t.Fatalf("answer %s", body)
	}

	var apps []string

	for _, s := range res.Data.Result {
		if s.Metric["owner_id"] == "" || len(s.Value) != 2 {
			t.Errorf("series %+v lacks owner_id or value", s)
		}

		apps = append(apps, s.Metric["app_id"])
	}

	slices.Sort(apps)

	return status, apps
}

func TestFake_ForeignSeriesOption(t *testing.T) {
	t.Parallel()

	const query = `cpu_usage{app_id="app_1", owner_id="orga_1"}`

	t.Run("selectors only", func(t *testing.T) {
		t.Parallel()

		srv, cred := newOneUser(t)
		token := metricsToken(t, srv, cred, orgOne)

		status, apps := promQuery(t, srv, token, query)
		if status != http.StatusOK || !slices.Equal(apps, []string{appOne}) {
			t.Errorf("status %d apps %v, want [app_1]", status, apps)
		}

		rec := lastRecorded(t, srv)
		if rec.Operation != "promql_query" || !strings.Contains(rec.RawQuery, url.QueryEscape(query)) {
			t.Errorf("record %+v does not keep the exact query", rec)
		}
	})

	t.Run("foreign series", func(t *testing.T) {
		t.Parallel()

		srv, cred := newOneUser(t, clevertest.WithForeignSeries())
		token := metricsToken(t, srv, cred, orgOne)

		_, apps := promQuery(t, srv, token, query)
		if len(apps) != 2 || !slices.Contains(apps, appOne) || !slices.Contains(apps, clevertest.ForeignAppID) {
			t.Errorf("apps %v, want app_1 plus the foreign one", apps)
		}
	})

	t.Run("regex selector", func(t *testing.T) {
		t.Parallel()

		srv, cred := newOneUser(t)
		token := metricsToken(t, srv, cred, orgOne)

		_, apps := promQuery(t, srv, token, `up{app_id=~"app_1|app_9"}`)
		if !slices.Equal(apps, []string{"app_1", "app_9"}) {
			t.Errorf("apps %v", apps)
		}
	})

	t.Run("bad or missing token", func(t *testing.T) {
		t.Parallel()

		srv, _ := newOneUser(t)

		for _, tok := range []string{"", "not-a-token"} {
			if status, _ := promQuery(t, srv, tok, query); status != http.StatusUnauthorized {
				t.Errorf("token %q: status %d, want 401", tok, status)
			}
		}
	})
}

func TestFake_StatusAndDelayOptions(t *testing.T) {
	t.Parallel()

	t.Run("status with JSON error body", func(t *testing.T) {
		t.Parallel()

		for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
			srv, cred := newOneUser(t, clevertest.WithStatus("/v2/self", code))

			got, body := call(t, srv, cred, http.MethodGet, "/v2/self")
			if got != code || !json.Valid(body) {
				t.Errorf("code %d: status %d body %s", code, got, body)
			}

			// Other paths are untouched.
			wantStatus(t, srv, cred, http.MethodGet, "/v2/summary", http.StatusOK)

			if rec := srv.Requests()[0]; rec.Status != code {
				t.Errorf("recorded status %d, want %d", rec.Status, code)
			}
		}
	})

	t.Run("429 with Retry-After", func(t *testing.T) {
		t.Parallel()

		srv, cred := newOneUser(t, clevertest.WithStatus("/v2/summary", http.StatusTooManyRequests), clevertest.WithRetryAfter("/v2/summary", 7))

		resp, err := http.DefaultClient.Do(signedRequest(t, srv, srv.Consumer(), cred, http.MethodGet, "/v2/summary", time.Now()))
		if err != nil {
			t.Fatal(err)
		}

		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}

		if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "7" {
			t.Errorf("status %d Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
		}
	})

	t.Run("delay", func(t *testing.T) {
		t.Parallel()

		const delay = 400 * time.Millisecond

		srv, cred := newOneUser(t, clevertest.WithDelay("/v2/self", delay))

		start := time.Now()

		wantStatus(t, srv, cred, http.MethodGet, pathSelf, http.StatusOK)

		if took := time.Since(start); took < delay {
			t.Errorf("answered in %v, want at least %v", took, delay)
		}

		// A client that gives up sooner than the delay sees its own deadline.
		ctx, cancel := context.WithTimeout(t.Context(), delay/10)
		defer cancel()

		req := signedRequest(t, srv, srv.Consumer(), cred, http.MethodGet, "/v2/self", time.Now()).WithContext(ctx)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()

			t.Error("the delayed request should have timed out")
		} else if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err %v, want a deadline error", err)
		}
	})
}

func TestFake_ResponsesDecodeWithClientTypes(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	c := newClient(srv)

	self, err := c.Self(t.Context(), cred)
	if err != nil || self.ID != userOne || self.Name == "" {
		t.Fatalf("Self: %+v %v", self, err)
	}

	sum, err := c.Summary(t.Context(), cred)
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}

	if sum.User.ID != userOne {
		t.Errorf("summary user %q", sum.User.ID)
	}

	if len(sum.Organisations) != 1 || sum.Organisations[0].ID != orgOne ||
		len(sum.Organisations[0].Applications) != 1 || sum.Organisations[0].Applications[0].ID != appOne ||
		len(sum.Organisations[0].Addons) != 1 || sum.Organisations[0].Addons[0].ID != addonOne {
		t.Errorf("summary organisations %+v", sum.Organisations)
	}

	// The generated api package may only be imported by package clever (see
	// TestAPIPackageOnlyImportedByClever), so the shapes are checked against the
	// spec schemas directly: required fields, JSON types and enum values.
	ex := newSchemaChecker(t)
	org := "/v2/organisations/" + orgOne
	app := org + "/applications/" + appOne

	cases := []struct {
		method, path, spec, status string
	}{
		// The redeploy runs first so the deployments list below is not empty.
		{http.MethodPost, app + "/instances", "/v2/organisations/{id}/applications/{appId}/instances", "200"},
		{http.MethodGet, "/v2/self", "/v2/self", "200"},
		{http.MethodGet, "/v2/summary", "/v2/summary", "200"},
		{http.MethodGet, "/v2/organisations", "/v2/organisations", "200"},
		{http.MethodGet, org + "/applications", "/v2/organisations/{id}/applications", "200"},
		{http.MethodGet, app, "/v2/organisations/{id}/applications/{appId}", "200"},
		{http.MethodGet, org + "/addons", "/v2/organisations/{id}/addons", "200"},
		{http.MethodGet, org + "/addons/" + addonOne, "/v2/organisations/{id}/addons/{addonId}", "200"},
		{http.MethodGet, app + "/deployments", "/v2/organisations/{id}/applications/{appId}/deployments", "200"},
		{http.MethodGet, app + "/env", "/v2/organisations/{id}/applications/{appId}/env", "200"},
		{http.MethodGet, app + "/addons/env", "/v2/organisations/{id}/applications/{appId}/addons/env", "200"},
		{http.MethodGet, org + "/addons/" + addonOne + "/env", "/v2/organisations/{id}/addons/{addonId}/env", "200"},
		{http.MethodGet, app + "/vhosts", "/v2/organisations/{id}/applications/{appId}/vhosts", "200"},
		{http.MethodGet, app + "/instances", "/v2/organisations/{id}/applications/{appId}/instances", "200"},
		{http.MethodGet, app + "/tcpRedirs", "/v2/organisations/{id}/applications/{appId}/tcpRedirs", "200"},
		{http.MethodGet, app + "/udpRedirs", "/v2/organisations/{id}/applications/{appId}/udpRedirs", "200"},
		{http.MethodGet, "/v2/products/addonproviders", "/v2/products/addonproviders", "200"},
		{http.MethodGet, "/v2/products/flavors", "/v2/products/flavors", "200"},
		{http.MethodGet, "/v4/products/zones", "/v4/products/zones", "200"},
		{http.MethodPut, app + "/vhosts/new.example.test", "/v2/organisations/{id}/applications/{appId}/vhosts/{domain}", "200"},
		{http.MethodDelete, app + "/vhosts/new.example.test", "/v2/organisations/{id}/applications/{appId}/vhosts/{domain}", "200"},
		{http.MethodDelete, app + "/instances", "/v2/organisations/{id}/applications/{appId}/instances", "200"},
		{http.MethodDelete, "/v2/self/tokens/" + cred.Token, "/v2/self/tokens/{token}", "200"},
	}

	// Sequential on purpose: the last case revokes the token the others use.
	for _, tc := range cases {
		body := wantStatus(t, srv, cred, tc.method, tc.path, http.StatusOK)
		ex.check(t, tc.method, tc.spec, tc.status, mustJSON(t, body))
	}
}

func TestFake_UnknownRouteIs404JSON(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)

	for _, p := range []string{"/", "/v2/nope", "/v2/self/extra", "/v2/organisations/" + orgOne + "/applications/" + appOne + "/env/extra"} {
		body := wantStatus(t, srv, cred, http.MethodGet, p, http.StatusNotFound)
		if !json.Valid(body) {
			t.Errorf("%s: body %q is not JSON", p, body)
		}
	}

	// Wrong method on a known route.
	wantStatus(t, srv, cred, http.MethodPost, "/v2/self", http.StatusNotFound)
	wantStatus(t, srv, cred, http.MethodDelete, "/v2/organisations/"+orgOne+"/applications", http.StatusNotFound)
}

func TestFake_PersonalSpaceIsListedFirst(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	c := newClient(srv)

	var orgs []struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal(wantStatus(t, srv, cred, http.MethodGet, "/v2/organisations", http.StatusOK), &orgs); err != nil {
		t.Fatal(err)
	}

	self, err := c.Self(t.Context(), cred)
	if err != nil {
		t.Fatal(err)
	}

	sum, err := c.Summary(t.Context(), cred)
	if err != nil {
		t.Fatal(err)
	}

	if len(orgs) != 2 || orgs[0].ID != userOne || orgs[1].ID != orgOne {
		t.Errorf("organisations %+v, want the personal space %q then %s", orgs, userOne, orgOne)
	}

	if self.ID != userOne || sum.User.ID != userOne {
		t.Errorf("self %q and summary user %q must both equal the personal space id %q", self.ID, sum.User.ID, userOne)
	}

	wantStatus(t, srv, cred, http.MethodGet, "/v2/organisations/"+userOne+"/applications", http.StatusOK)
}

func TestFake_PersonalSpaceCanBeSeeded(t *testing.T) {
	t.Parallel()

	srv := clevertest.New(t)
	one := srv.AddUser(userOne, []clevertest.Org{{
		ID:     userOne,
		Name:   "me",
		Apps:   []clevertest.App{{ID: "app_personal", Name: "mine", Env: map[string]string{"K": "v"}, Logs: []string{"hello"}}},
		Addons: []clevertest.Addon{{ID: "addon_personal", RealID: "real_personal", Name: "pdb"}},
	}, fixtureOne()[0]})
	two := srv.AddUser(userTwo, fixtureTwo())

	base := "/v2/organisations/" + userOne
	wantStatus(t, srv, one, http.MethodGet, base+"/applications/app_personal", http.StatusOK)
	wantStatus(t, srv, one, http.MethodGet, base+"/applications/app_personal/env", http.StatusOK)
	wantStatus(t, srv, one, http.MethodGet, base+"/addons/real_personal", http.StatusOK)
	wantStatus(t, srv, one, http.MethodGet, "/v4/logs/organisations/"+userOne+"/applications/app_personal/logs", http.StatusOK)

	var orgs []struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal(wantStatus(t, srv, one, http.MethodGet, "/v2/organisations", http.StatusOK), &orgs); err != nil {
		t.Fatal(err)
	}

	if len(orgs) != 2 || orgs[0].ID != userOne || orgs[1].ID != orgOne {
		t.Errorf("organisations %+v, want no duplicate of the personal space", orgs)
	}

	sum, err := newClient(srv).Summary(t.Context(), one)
	if err != nil || len(sum.User.Applications) != 1 || sum.User.Applications[0].ID != "app_personal" || len(sum.User.Addons) != 1 {
		t.Errorf("summary user %+v err %v, want the personal resources", sum.User, err)
	}

	// Another user cannot reach it.
	wantStatus(t, srv, two, http.MethodGet, base+"/applications", http.StatusNotFound)
	wantStatus(t, srv, two, http.MethodGet, base+"/applications/app_personal", http.StatusNotFound)
}

// fatalRecorder stands in for the test's testing.TB: Fatalf records the message
// and ends the calling goroutine, as the real one does, without failing the test.
type fatalRecorder struct {
	testing.TB

	mu  sync.Mutex
	msg string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.mu.Lock()
	f.msg = fmt.Sprintf(format, args...)
	f.mu.Unlock()

	runtime.Goexit()
}

// fatalOf runs fn in its own goroutine (Fatalf calls runtime.Goexit) and returns
// the recorded fatal message, empty when fn did not call Fatalf.
func fatalOf(t *testing.T, fn func(tb testing.TB)) string {
	t.Helper()

	rec := &fatalRecorder{TB: t}
	done := make(chan struct{})

	go func() {
		defer close(done)

		fn(rec)
	}()

	select {
	case <-done:
	case <-time.After(testTimeout):
		t.Fatal("timed out")
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()

	return rec.msg
}

func TestFake_DuplicateOrgIDFailsTheTest(t *testing.T) {
	t.Parallel()

	tests := map[string]func(srv *clevertest.Server){
		"same id twice in one call": func(srv *clevertest.Server) {
			srv.AddUser(userOne, []clevertest.Org{{ID: orgOne}, {ID: orgOne}})
		},
		"id owned by another user": func(srv *clevertest.Server) {
			srv.AddUser(userOne, fixtureOne())
			srv.AddUser(userTwo, fixtureOne())
		},
		"id equal to another user's personal space": func(srv *clevertest.Server) {
			srv.AddUser(userOne, nil)
			srv.AddUser(userTwo, []clevertest.Org{{ID: userOne}})
		},
		"user added twice": func(srv *clevertest.Server) {
			srv.AddUser(userOne, nil)
			srv.AddUser(userOne, nil)
		},
	}

	for name, fn := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var srv *clevertest.Server

			msg := fatalOf(t, func(tb testing.TB) {
				tb.Helper()

				srv = clevertest.New(tb)
				fn(srv)
			})

			if !strings.Contains(msg, "clevertest:") || !strings.Contains(msg, "already") {
				t.Errorf("fatal message %q, want a clear clevertest message", msg)
			}
		})
	}

	t.Run("distinct ids are fine", func(t *testing.T) {
		t.Parallel()

		if msg := fatalOf(t, func(tb testing.TB) {
			tb.Helper()

			srv := clevertest.New(tb)
			srv.AddUser(userOne, fixtureOne())
			srv.AddUser(userTwo, fixtureTwo())
		}); msg != "" {
			t.Errorf("unexpected fatal %q", msg)
		}
	})
}

func TestFake_RequestsReturnsACopyAndNeverRecordsSecrets(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)
	wantStatus(t, srv, cred, http.MethodGet, "/v2/self", http.StatusOK)

	reqs := srv.Requests()
	reqs[0].Path = "mutated"

	if srv.Requests()[0].Path != "/v2/self" {
		t.Error("Requests must return a copy")
	}

	for _, r := range srv.Requests() {
		if strings.Contains(string(r.Body), cred.Secret) || strings.Contains(r.RawQuery, cred.Token) {
			t.Errorf("record %+v holds a credential", r)
		}
	}
}

func TestFake_ConcurrentRequests(t *testing.T) {
	t.Parallel()

	srv, cred := newOneUser(t)

	const workers = 16

	var wg sync.WaitGroup

	for range workers {
		wg.Go(func() {
			status, _ := call(t, srv, cred, http.MethodGet, "/v2/organisations/"+orgOne+"/applications")
			if status != http.StatusOK {
				t.Errorf("status %d", status)
			}

			_ = srv.Requests()
		})
	}

	wg.Wait()

	if got := len(srv.Requests()); got != workers {
		t.Errorf("recorded %d requests, want %d", got, workers)
	}
}
