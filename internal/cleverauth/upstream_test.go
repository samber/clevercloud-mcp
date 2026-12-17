package cleverauth_test

import (
	"bytes"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/cleverauth"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/mcpauth/conformance"
)

const (
	// pendingA and pendingB are two sign-in ids started by hand.
	pendingA = "pending-a"
	pendingB = "pending-b"

	titleNotCompleted = "Sign-in not completed"
	titleDenied       = "Access not authorized"
	titleInternal     = "Something went wrong"
	// triggerRefuseTokenSave makes every write of a Clever Cloud token row fail,
	// after the user row is saved.
	triggerRefuseTokenSave = `CREATE TRIGGER refuse_token_save BEFORE INSERT ON clever_tokens
		BEGIN SELECT RAISE(ABORT, 'token save refused'); END`
)

// start runs Start for a sign-in of an MCP client named id, by hand.
func (e *env) start(id string) (*mcpauth.Pending, *url.URL) {
	e.t.Helper()

	p := &mcpauth.Pending{ID: id, Kind: mcpauth.KindMCP}
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, e.srv.URL+"/oauth/consent", nil)

	if err := e.up.Start(rec, req, p); err != nil {
		e.t.Fatalf("Start: %v", err)
	}

	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("Start status = %d, want 303", rec.Code)
	}

	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		e.t.Fatalf("parse Location: %v", err)
	}

	return p, loc
}

func TestStart_RedirectsToAuthorizeWithSealedParkedSecret(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	pa, loc := e.start(pendingA)
	pb, _ := e.start(pendingB)

	if !strings.HasPrefix(loc.String(), e.fake.URL()+"/v2/oauth/authorize?oauth_token=") {
		t.Fatalf("Location = %s, want the console's authorize URL", loc)
	}

	secrets := e.tap.requestSecrets()
	if len(secrets) != 2 || secrets[0] == "" {
		t.Fatalf("request token secrets seen = %q, want 2", secrets)
	}

	for _, p := range []*mcpauth.Pending{pa, pb} {
		for _, s := range secrets {
			if bytes.Contains(p.AppData(), []byte(s)) {
				t.Fatalf("parked app data holds a request token secret in clear: %s", p.AppData())
			}
		}
	}

	cred, err := cleverauth.OpenParked(e.up, pendingA, pa.AppData())
	if err != nil {
		t.Fatalf("a sign-in cannot open its own parked data: %v", err)
	}

	if cred.Token != loc.Query().Get("oauth_token") || cred.Secret != secrets[0] {
		t.Errorf("parked credentials do not match what Clever Cloud issued to sign-in A")
	}

	if _, err := cleverauth.OpenParked(e.up, pendingB, pa.AppData()); err == nil {
		t.Fatal("the blob parked for sign-in A opened under sign-in B")
	}
}

func TestStart_CallbackCarriesTheState(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	_, loc := e.start(pendingA)

	cb := e.approveAtConsole(loc)
	if cb.Query().Get("state") != pendingA {
		t.Fatalf("callback = %s, want state=%s: mcpauth finds the sign-in by it", cb, pendingA)
	}

	if !strings.HasPrefix(cb.String(), e.srv.URL+callbackPath) {
		t.Fatalf("callback = %s, want the configured callback URL", cb)
	}
}

func TestNew_CallbackURLValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw string
		ok  bool
	}{
		{"https://mcp.example.com/oauth/clever/callback", true},
		{"http://127.0.0.1:8080/oauth/clever/callback", true},
		{"http://localhost:8080/oauth/clever/callback", true},
		{"http://[::1]:8080/oauth/clever/callback", true},
		{"http://mcp.example.com/oauth/clever/callback", false},
		{"/oauth/clever/callback", false},
		{"", false},
		{"https://", false},
		{"ftp://mcp.example.com/cb", false},
		{"https://user:pw@mcp.example.com/cb", false},
	} {
		err := cleverauth.ValidateCallbackURL(tc.raw)
		if (err == nil) != tc.ok {
			t.Errorf("ValidateCallbackURL(%q) = %v, want ok=%v", tc.raw, err, tc.ok)
		}
	}

	defer func() {
		if recover() == nil {
			t.Error("New accepted a callback URL that is not absolute https")
		}
	}()

	cleverauth.New(cleverauth.Config{CallbackURL: "/relative"})
}

func TestFinish_RequestedRightsMatchConstraint(t *testing.T) {
	t.Parallel()

	want := []string{
		"access_personal_information", "access_organisations",
		"manage_organisations_applications", "manage_organisations_services",
		"access_organisations_credit_count", "access_organisations_bills", "access_organisations_consumption_statistics",
	}
	if !reflect.DeepEqual(cleverauth.RequiredRights, want) {
		t.Fatalf("RequiredRights = %v, want %v", cleverauth.RequiredRights, want)
	}
}

func TestFinish_StoresUserAndEncryptedToken(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, nil))

	u := e.user()
	tok := e.storedToken()

	self, err := e.client.Self(t.Context(), tok)
	if err != nil || self.ID != testUserID {
		t.Fatalf("the stored token does not sign in as the user: %+v, %v", self, err)
	}

	if got := e.tap.accessTokens(); len(got) != 1 || got[0] != tok.Token {
		t.Fatalf("stored token differs from the one the exchange returned")
	}

	var tokenCT, secretCT []byte
	if err := e.rawDB().QueryRowContext(t.Context(),
		`SELECT token_ct, secret_ct FROM clever_tokens WHERE user_id = ?`, u.ID).Scan(&tokenCT, &secretCT); err != nil {
		t.Fatalf("read the raw token row: %v", err)
	}

	if bytes.Contains(tokenCT, []byte(tok.Token)) || bytes.Contains(secretCT, []byte(tok.Secret)) {
		t.Fatal("the Clever Cloud token is stored in clear")
	}
}

func TestFinish_ReplacesTokenAndRevokesOld(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, nil))

	first := e.storedToken()

	if got := e.fake.RevokedTokens(); len(got) != 0 {
		t.Fatalf("revoked after the first sign-in = %q, want none", got)
	}

	wantCode(t, e.submitted(clientB, nil))

	second := e.storedToken()
	if second.Token == first.Token {
		t.Fatal("the second sign-in kept the first token")
	}

	if got := e.fake.RevokedTokens(); len(got) != 1 || got[0] != first.Token {
		t.Fatalf("revoked = %q, want exactly the old token", got)
	}

	if _, err := e.client.Self(t.Context(), second); err != nil {
		t.Fatalf("the new token was revoked: %v", err)
	}
}

func TestFinish_FailureAfterExchangeRevokesNewToken(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	if _, err := e.rawDB().ExecContext(t.Context(), triggerRefuseTokenSave); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	b := conformance.NewBrowser(t, e.srv.URL)
	page := b.Get(e.approveAtConsole(e.toConsole(b, clientA)).String())

	wantPage(t, page, http.StatusInternalServerError, titleInternal)
	wantNoCode(t, page)

	access := e.tap.accessTokens()
	if got := e.fake.RevokedTokens(); len(got) != 1 || len(access) != 1 || got[0] != access[0] {
		t.Fatalf("revoked = %q, exchanged = %q: want the new token revoked", got, access)
	}

	if _, err := e.st.CleverToken(t.Context(), e.user().ID); err == nil {
		t.Fatal("a Clever Cloud token is stored after the failure")
	}

	e.wantNoGrant(clientA)
}

func TestFinish_MissingClientIDRefused(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	// A hand-made pending sign-in has no authorization request, so no client id.
	p, loc := e.start(pendingA)
	cb := e.approveAtConsole(loc)

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, cb.String(), nil)

	res, err := e.up.Finish(rec, req, p)
	if err == nil || res.AppStep || res.UserID != "" {
		t.Fatalf("Finish = %+v, %v, want a refusal", res, err)
	}

	if e.sawOperation("oauth_access_token") {
		t.Error("the access token was exchanged for a sign-in without a client")
	}

	if !strings.Contains(rec.Body.String(), titleNotCompleted) {
		t.Errorf("no refusal page: %s", rec.Body.String())
	}
}

func TestFinish_TokenMismatchRefused(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	b := conformance.NewBrowser(t, e.srv.URL)
	cb := e.approveAtConsole(e.toConsole(b, clientA))

	q := cb.Query()
	q.Set("oauth_token", "another-request-token")
	cb.RawQuery = q.Encode()

	page := b.Get(cb.String())

	wantPage(t, page, http.StatusBadRequest, titleNotCompleted)
	wantNoCode(t, page)

	if e.sawOperation("oauth_access_token") {
		t.Error("the access token was exchanged for a callback with another request token")
	}

	if _, err := e.st.UserByCleverID(t.Context(), testUserID); err == nil {
		t.Error("a user was stored")
	}
}

func TestFinish_DeniedByUserStoresNothing(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	b := conformance.NewBrowser(t, e.srv.URL)
	cb := e.approveAtConsole(e.toConsole(b, clientA))

	q := cb.Query()
	q.Del("oauth_verifier")
	cb.RawQuery = q.Encode()

	page := b.Get(cb.String())

	wantPage(t, page, http.StatusForbidden, titleDenied)
	wantNoCode(t, page)

	if e.sawOperation("oauth_access_token") {
		t.Error("the access token was exchanged without a verifier")
	}

	if _, err := e.st.UserByCleverID(t.Context(), testUserID); err == nil {
		t.Error("a user was stored")
	}
}

func TestFinish_LogsHoldNoSecrets(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, nil))

	tok := e.storedToken()
	secrets := append(e.tap.requestSecrets(), tok.Token, tok.Secret)

	for _, rec := range e.logs.Records() {
		for _, s := range secrets {
			if rec.Contains(s) {
				t.Fatalf("a log record holds a secret: %q", rec.Message)
			}
		}

		for _, id := range []string{testUserID, orgAcme, appAPI, addonPG} {
			if rec.Contains(id) {
				t.Fatalf("a log record names a Clever Cloud resource or account id: %q", rec.Message)
			}
		}
	}
}

const (
	titleMissingRights = "Permissions missing on Clever Cloud"
	retryButtonLabel   = "Authorize on Clever Cloud again"
	cleverSelfPath     = "/v2/self"
)

// retryHref matches the retry button's link in an error page.
var retryHref = regexp.MustCompile(`<a class="button" href="([^"]+)">` + retryButtonLabel)

func TestFinish_MissingRightsOffersAuthorizeAgain(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs(), clevertest.WithStatus(cleverSelfPath, http.StatusForbidden))

	b := conformance.NewBrowser(t, e.srv.URL)
	page := b.Get(e.approveAtConsole(e.toConsole(b, clientA)).String())

	wantPage(t, page, http.StatusForbidden, titleMissingRights, retryButtonLabel)
	wantNoCode(t, page)

	// The permissions are bold and the markup reaches the browser unescaped.
	if !strings.Contains(page.Body, "<strong>read your profile</strong>") {
		t.Fatalf("permissions are not in bold: %s", page.Body)
	}

	m := retryHref.FindStringSubmatch(page.Body)
	if m == nil {
		t.Fatalf("page has no retry button: %s", page.Body)
	}

	// The button replays the client's request: following it reaches the consent page again.
	href := html.UnescapeString(m[1])
	if !strings.HasPrefix(href, e.srv.URL+"/oauth/authorize?") || !strings.Contains(href, "client_id="+clientA) {
		t.Fatalf("retry link = %q, want the authorization request of %s", href, clientA)
	}

	if again := b.Get(href); again.Status != http.StatusOK || !strings.Contains(again.Body, "consent") {
		t.Fatalf("retry link answered %d, want the consent page: %s", again.Status, again.Body)
	}

	// The refused sign-in revokes the token it created. No user is stored: the
	// account read comes first.
	access := e.tap.accessTokens()
	if got := e.fake.RevokedTokens(); len(got) != 1 || len(access) != 1 || got[0] != access[0] {
		t.Fatalf("revoked = %q, exchanged = %q: want the new token revoked", got, access)
	}
}

func TestFinish_OtherCleverFailureOffersNoRetry(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusInternalServerError, http.StatusUnauthorized} {
		e := newEnv(t, accountOrgs(), clevertest.WithStatus(cleverSelfPath, status))

		b := conformance.NewBrowser(t, e.srv.URL)
		page := b.Get(e.approveAtConsole(e.toConsole(b, clientA)).String())

		if strings.Contains(page.Body, retryButtonLabel) || strings.Contains(page.Body, titleMissingRights) {
			t.Errorf("status %d: page offers the missing-rights retry: %s", status, page.Body)
		}
	}
}
