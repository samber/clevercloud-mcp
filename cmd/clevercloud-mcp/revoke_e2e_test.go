package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/store"
)

// revoke posts one token to /oauth/revoke as its public client.
func revoke(t *testing.T, a *testApp, clientID, token string) {
	t.Helper()

	form := url.Values{"token": {token}, "client_id": {clientID}}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, a.srv.URL+"/oauth/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke = %d, want 200", resp.StatusCode)
	}
}

// Disconnecting a connector in the assistant revokes its token: the
// connection's grant goes, and with the user's last grant the stored Clever
// Cloud token is revoked there and the user deleted. Another connection keeps
// the user and the token.
func TestEndToEnd_RevokeEndsTheConnection(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	a := newTestApp(t, appOptions{auth: servedAuthConfig(t, nil)})

	clientA, clientB := registerClient(t, a.srv.URL), registerClient(t, a.srv.URL)
	tokenA := connect(t, a, clientA, onlyAPI)
	tokenB := connect(t, a, clientB, onlyWeb)

	user, err := a.st.UserByCleverID(ctx, testCleverUser)
	if err != nil {
		t.Fatal(err)
	}

	stored, err := a.st.CleverToken(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}

	revoke(t, a, clientA, tokenA)

	if _, err := a.st.GrantFor(ctx, user.ID, clientA); !errors.Is(err, store.ErrNoGrant) {
		t.Fatalf("grant of the revoked connection: err = %v, want ErrNoGrant", err)
	}

	if _, err := a.st.GrantFor(ctx, user.ID, clientB); err != nil {
		t.Fatalf("the other connection lost its grant: %v", err)
	}

	if _, err := a.st.CleverToken(ctx, user.ID); err != nil {
		t.Fatalf("the Clever Cloud token went while a connection remains: %v", err)
	}

	for _, tok := range a.fake.RevokedTokens() {
		if tok == stored.Token {
			t.Fatal("the Clever Cloud token was revoked while a connection remains")
		}
	}

	revoke(t, a, clientB, tokenB)

	if _, err := a.st.UserByCleverID(ctx, testCleverUser); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("user kept after the last connection was revoked: err = %v", err)
	}

	revoked := false

	for _, tok := range a.fake.RevokedTokens() {
		revoked = revoked || tok == stored.Token
	}

	if !revoked {
		t.Fatal("the stored Clever Cloud token was not revoked at Clever Cloud")
	}
}

const (
	// toolGetLogs reads log lines after reading the environment to scrub;
	// opAppEnv is the fake's name for that environment read.
	toolGetLogs = "get_logs"
	opAppEnv    = "application_env"
)

// envReads counts the application environment reads the fake served.
func envReads(a *testApp) int {
	n := 0

	for _, r := range a.fake.Requests() {
		if r.Operation == opAppEnv {
			n++
		}
	}

	return n
}

// Revoking one of a user's connections drops the values hidden from that
// user's log lines: the next log read of a remaining connection reads the
// environment again instead of reusing the cached values.
func TestEndToEnd_RevokeForgetsTheScrubValues(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, appOptions{auth: servedAuthConfig(t, nil)})

	clientA, clientB := registerClient(t, a.srv.URL), registerClient(t, a.srv.URL)
	tokenA := connect(t, a, clientA, onlyAPI)
	cs := session(t, a.srv.URL+"/mcp", connect(t, a, clientB, onlyWeb))

	args := map[string]any{argOrganisationID: orgAcme, argApplicationID: appWeb}

	readLogs := func() {
		t.Helper()

		if res := call(t, cs, toolGetLogs, args); res.IsError {
			t.Fatalf("%s: %s", toolGetLogs, toolText(res))
		}
	}

	readLogs()
	readLogs()

	// Positive control: within the TTL the second read reuses the values.
	if n := envReads(a); n != 1 {
		t.Fatalf("%d environment reads for 2 log reads before the revocation, want 1", n)
	}

	revoke(t, a, clientA, tokenA)
	readLogs()

	if n := envReads(a); n != 2 {
		t.Fatalf("%d environment reads after the revocation, want 2: the scrub values outlived it", n)
	}
}
