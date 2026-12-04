package mcpauth_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/mcpauth"
)

const (
	// hookUser is the user the flow signs in; fieldToken is the revocation
	// form's token field.
	hookUser   = "user-hook"
	fieldToken = "token"

	// rowRefresh is the kind of a refresh token row.
	rowRefresh = "refresh"
)

// revokeCalls records the OnClientRevoked calls.
type revokeCalls struct {
	mu    sync.Mutex
	calls [][2]string
	err   error
}

func (r *revokeCalls) hook(_ context.Context, userID, clientID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.calls = append(r.calls, [2]string{userID, clientID})

	return r.err
}

func (r *revokeCalls) got() [][2]string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([][2]string(nil), r.calls...)
}

// A revocation the client asked for, of its own token, tells the app which
// connection ended, with either token of the grant; the answer stays the RFC
// 7009 200, even when the app's hook fails.
func TestRevoke_CallsOnClientRevoked(t *testing.T) {
	t.Parallel()

	for name, which := range map[string]int{"access token": 0, "refresh token": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rc := &revokeCalls{err: errors.New("app hook failed")}
			env := newFlowEnv(t, finishAs(hookUser), func(c *mcpauth.Config) { c.OnClientRevoked = rc.hook })

			access, refresh := env.signIn(t)
			token := []string{access, refresh}[which]

			if a := env.post(t, revokePath, url.Values{fieldToken: {token}, fieldClientID: {flowClientID}}); a.status != http.StatusOK {
				t.Fatalf("revoke = %d %s, want 200", a.status, a.raw)
			}

			if got := rc.got(); len(got) != 1 || got[0] != [2]string{hookUser, flowClientID} {
				t.Fatalf("hook calls = %v, want one for (%s, %s)", got, hookUser, flowClientID)
			}
		})
	}
}

// Client B posting client A's live token is refused by fosite: the answer is
// the 200 an unknown token gets (RFC 7009 section 2.2), the hook is not
// called, and A's grant keeps working. Calling the hook on that refusal would
// let any client end another's connection and delete its user.
func TestRevoke_OtherClientsTokenCallsNoHook(t *testing.T) {
	t.Parallel()

	for name, which := range map[string]int{"access token": 0, "refresh token": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rc := &revokeCalls{}
			env := newFlowEnv(t, finishAs(hookUser), func(c *mcpauth.Config) { c.OnClientRevoked = rc.hook })
			registerClient(t, env, clientC2)

			access, refresh := env.signIn(t)
			token := []string{access, refresh}[which]

			if a := env.post(t, revokePath, url.Values{fieldToken: {token}, fieldClientID: {clientC2}}); a.status != http.StatusOK {
				t.Fatalf("revoke by another client = %d %s, want 200", a.status, a.raw)
			}

			if got := rc.got(); len(got) != 0 {
				t.Fatalf("hook calls = %v, want none", got)
			}

			if a := env.callMCP(t, access); a.status != http.StatusOK {
				t.Fatalf("client A's access token after B's revocation = %d, want 200", a.status)
			}

			if n := env.countTokens(t, rowRefresh, hookUser); n != 1 {
				t.Fatalf("client A's refresh tokens after B's revocation = %d, want 1", n)
			}
		})
	}
}

// An unknown token, or a refused revocation, ends no connection: no hook.
func TestRevoke_UnknownTokenCallsNoHook(t *testing.T) {
	t.Parallel()

	rc := &revokeCalls{}
	env := newFlowEnv(t, finishAs(hookUser), func(c *mcpauth.Config) { c.OnClientRevoked = rc.hook })

	env.signIn(t)

	if a := env.post(t, revokePath, url.Values{fieldToken: {"not-a-token"}, fieldClientID: {flowClientID}}); a.status != http.StatusOK {
		t.Fatalf("revoke = %d, want 200", a.status)
	}

	if got := rc.got(); len(got) != 0 {
		t.Fatalf("hook calls = %v, want none", got)
	}
}
