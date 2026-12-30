package accounts_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ory/fosite"

	"github.com/samber/clevercloud-mcp/internal/accounts"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/crypto"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	testKey = "A:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	// cleverID is the Clever Cloud user id of the fixture's user.
	cleverID = "user_accounts"
	// clientOne and clientTwo are the two connections of the user.
	clientOne = "client-one"
	clientTwo = "client-two"
	// otherCleverID is a user the operations must never touch.
	otherCleverID = "user_bystander"
)

// recordingRevoker records, at each call, whether the user's rows were gone,
// then revokes at the fake (or fails with status).
type recordingRevoker struct {
	inner  accounts.Revoker
	st     *store.Store
	user   store.User
	status int

	mu    sync.Mutex
	gone  []bool
	token []string
}

func (r *recordingRevoker) RevokeToken(ctx context.Context, cred clever.Credentials, token string) error {
	_, userErr := r.st.UserByCleverID(ctx, r.user.CleverID)
	_, tokenErr := r.st.CleverToken(ctx, r.user.ID)

	r.mu.Lock()
	r.gone = append(r.gone, errors.Is(userErr, store.ErrNotFound) && errors.Is(tokenErr, store.ErrNotFound))
	r.token = append(r.token, token)
	r.mu.Unlock()

	if r.status != 0 {
		return &clever.Error{Kind: clever.KindUpstream, Status: r.status}
	}

	return r.inner.RevokeToken(ctx, cred, token)
}

type fixture struct {
	st    *store.Store
	auth  *mcpauth.Store
	fake  *clevertest.Server
	svc   *accounts.Service
	rv    *recordingRevoker
	user  store.User
	other store.User
	cred  clever.Credentials
}

func newFixture(t *testing.T, revokeStatus int) *fixture {
	t.Helper()

	ctx := context.Background()

	kr, err := crypto.ParseKeyring(testKey)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db.sqlite"), kr)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	fake := clevertest.New(t)
	cred := fake.AddUser(cleverID, nil)
	otherCred := fake.AddUser(otherCleverID, nil)

	f := &fixture{st: st, auth: st.AuthStore(nil), fake: fake, cred: cred}

	// fosite loads a token's client when it reads the token back.
	for _, c := range []string{clientOne, clientTwo} {
		if err := f.auth.SaveClient(ctx, &mcpauth.Client{
			ID: c, Source: mcpauth.ClientSourceDCR, Name: c, RedirectURIs: []string{"https://app.example.com/cb"},
		}); err != nil {
			t.Fatalf("SaveClient: %v", err)
		}
	}

	f.user = f.addUser(t, cleverID, cred, clientOne, clientTwo)
	f.other = f.addUser(t, otherCleverID, otherCred, clientOne)

	client := clever.New(clever.Config{BaseURL: fake.URL(), Consumer: fake.Consumer(), HTTP: http.DefaultClient})
	f.rv = &recordingRevoker{inner: client, st: st, user: f.user, status: revokeStatus}
	f.svc = accounts.New(st, f.auth, f.rv, slog.New(slog.DiscardHandler))

	return f
}

// addUser stores a user with a Clever Cloud token, then a grant and an
// authorization server token for each client.
func (f *fixture) addUser(t *testing.T, id string, cred clever.Credentials, clients ...string) store.User {
	t.Helper()

	ctx := context.Background()

	u, err := f.st.UpsertUser(ctx, id, "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if err := f.st.SaveCleverToken(ctx, u.ID, store.CleverToken{Token: cred.Token, Secret: cred.Secret}); err != nil {
		t.Fatalf("SaveCleverToken: %v", err)
	}

	for _, c := range clients {
		g := grants.Grant{UserID: u.ID, ClientID: c, Access: grants.AccessRead, OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll}
		if err := f.st.SaveGrant(ctx, g); err != nil {
			t.Fatalf("SaveGrant: %v", err)
		}

		req := fosite.NewRequest()
		req.ID = "req-" + u.ID + "-" + c
		req.Client = &mcpauth.Client{ID: c}
		req.Session = &fosite.DefaultSession{Subject: u.ID}

		if err := f.auth.CreateAccessTokenSession(ctx, "sig-"+u.ID+"-"+c, req); err != nil {
			t.Fatalf("CreateAccessTokenSession: %v", err)
		}
	}

	return u
}

func (f *fixture) hasGrant(t *testing.T, u store.User, client string) bool {
	t.Helper()

	_, err := f.st.GrantFor(context.Background(), u.ID, client)
	if err != nil && !errors.Is(err, store.ErrNoGrant) {
		t.Fatalf("GrantFor: %v", err)
	}

	return err == nil
}

func (f *fixture) hasAuthToken(t *testing.T, u store.User, client string) bool {
	t.Helper()

	_, err := f.auth.GetAccessTokenSession(context.Background(), "sig-"+u.ID+"-"+client, new(fosite.DefaultSession))
	if err != nil && !errors.Is(err, fosite.ErrNotFound) {
		t.Fatalf("GetAccessTokenSession: %v", err)
	}

	return err == nil
}

func (f *fixture) hasUser(t *testing.T, u store.User) bool {
	t.Helper()

	_, err := f.st.UserByCleverID(context.Background(), u.CleverID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UserByCleverID: %v", err)
	}

	return err == nil
}

func TestRevokeClient_KeepsUserWhileAnotherGrantRemains(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 0)

	deleted, err := f.svc.RevokeClient(context.Background(), f.user.ID, clientOne)
	if err != nil || deleted {
		t.Fatalf("RevokeClient = %v, %v; want the user kept", deleted, err)
	}

	if f.hasGrant(t, f.user, clientOne) || f.hasAuthToken(t, f.user, clientOne) {
		t.Error("the revoked client keeps a grant or a token")
	}

	if !f.hasGrant(t, f.user, clientTwo) || !f.hasAuthToken(t, f.user, clientTwo) {
		t.Error("the other client lost its grant or token")
	}

	if _, err := f.st.CleverToken(context.Background(), f.user.ID); err != nil {
		t.Errorf("stored Clever Cloud token: %v, want kept", err)
	}

	if got := f.fake.RevokedTokens(); len(got) != 0 {
		t.Errorf("revoked %d token(s) at Clever Cloud while a grant remains", len(got))
	}
}

// TestRevokeLastClient_RevokesTokenAtClever: revoking the last connection of a
// user deletes the user and revokes their stored token at Clever Cloud, after
// the rows are gone.
func TestRevokeLastClient_RevokesTokenAtClever(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 0)
	ctx := context.Background()

	if _, err := f.svc.RevokeClient(ctx, f.user.ID, clientOne); err != nil {
		t.Fatalf("RevokeClient one: %v", err)
	}

	deleted, err := f.svc.RevokeClient(ctx, f.user.ID, clientTwo)
	if err != nil || !deleted {
		t.Fatalf("RevokeClient two = %v, %v; want the user deleted", deleted, err)
	}

	if f.hasUser(t, f.user) {
		t.Error("user kept after their last connection was revoked")
	}

	if got := f.fake.RevokedTokens(); !slices.Equal(got, []string{f.cred.Token}) {
		t.Errorf("revoked %d token(s), want exactly the stored one", len(got))
	}

	if len(f.rv.gone) != 1 || !f.rv.gone[0] {
		t.Errorf("rows gone at the revoke call = %v, want [true]", f.rv.gone)
	}

	if !f.hasUser(t, f.other) || !f.hasGrant(t, f.other, clientOne) || !f.hasAuthToken(t, f.other, clientOne) {
		t.Error("another user lost rows")
	}
}

func TestRevokeLastClient_RefusedRevokeStillDeletes(t *testing.T) {
	t.Parallel()

	f := newFixture(t, http.StatusServiceUnavailable)
	ctx := context.Background()

	for _, c := range []string{clientOne, clientTwo} {
		if _, err := f.svc.RevokeClient(ctx, f.user.ID, c); err != nil {
			t.Fatalf("RevokeClient %s: %v, want the local revocation to succeed", c, err)
		}
	}

	if f.hasUser(t, f.user) {
		t.Error("user kept after a refused revoke at Clever Cloud")
	}

	if len(f.rv.token) != 1 {
		t.Errorf("revoke attempts = %d, want 1", len(f.rv.token))
	}
}

func TestRevokeClient_UnknownClientIsIdempotent(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 0)

	deleted, err := f.svc.RevokeClient(context.Background(), f.user.ID, "never-connected")
	if err != nil || deleted {
		t.Fatalf("RevokeClient = %v, %v; want nothing deleted, no error", deleted, err)
	}

	if !f.hasUser(t, f.user) || !f.hasGrant(t, f.user, clientOne) || !f.hasGrant(t, f.user, clientTwo) {
		t.Error("an unknown client revocation touched the user")
	}
}

func TestDisconnect_RevokesAndDeletesEveryRow(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 0)

	out, err := f.svc.Disconnect(context.Background(), cleverID)
	if err != nil {
		t.Fatalf("Disconnect: %v", err)
	}

	if out.User.ID != f.user.ID || !out.TokenRevoked {
		t.Errorf("outcome = %+v, want user %s and a revoked token", out, f.user.ID)
	}

	if f.hasUser(t, f.user) || f.hasGrant(t, f.user, clientOne) || f.hasAuthToken(t, f.user, clientTwo) {
		t.Error("rows left after disconnect")
	}

	if got := f.fake.RevokedTokens(); !slices.Equal(got, []string{f.cred.Token}) {
		t.Errorf("revoked %d token(s), want exactly the stored one", len(got))
	}

	if len(f.rv.gone) != 1 || !f.rv.gone[0] {
		t.Errorf("rows gone at the revoke call = %v, want [true]", f.rv.gone)
	}

	if !f.hasUser(t, f.other) {
		t.Error("another user was disconnected")
	}
}

// A sign-in landing between Disconnect's token read and its delete must not
// leave its new token deleted locally and live at Clever Cloud: the delete is
// guarded, the token read again, and the new token is the one revoked.
func TestDisconnect_SignInInBetweenRevokesTheNewToken(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 0)
	ctx := context.Background()

	const newToken = "tok-signed-in-meanwhile"

	calls := 0

	f.svc.SetAfterReadToken(func() {
		calls++
		if calls == 1 {
			if err := f.st.SaveCleverToken(ctx, f.user.ID, store.CleverToken{Token: newToken, Secret: "s"}); err != nil {
				t.Errorf("SaveCleverToken: %v", err)
			}
		}
	})

	if _, err := f.svc.Disconnect(ctx, cleverID); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}

	if f.hasUser(t, f.user) {
		t.Error("user kept")
	}

	if !slices.Equal(f.rv.token, []string{newToken}) {
		t.Errorf("revoked %v, want only the token stored meanwhile", f.rv.token)
	}
}

func TestDisconnect_RefusedRevokeReportsItAndStillDeletes(t *testing.T) {
	t.Parallel()

	f := newFixture(t, http.StatusServiceUnavailable)

	out, err := f.svc.Disconnect(context.Background(), cleverID)
	if err != nil {
		t.Fatalf("Disconnect: %v", err)
	}

	if out.TokenRevoked || out.RevokeErr == nil {
		t.Errorf("outcome = %+v, want the failed revoke reported", out)
	}

	if f.hasUser(t, f.user) {
		t.Error("user kept after a refused revoke")
	}

	if strings.Contains(out.RevokeErr.Error(), f.cred.Token) || strings.Contains(out.RevokeErr.Error(), f.cred.Secret) {
		t.Errorf("revoke error %q holds a credential", out.RevokeErr)
	}
}

func TestDisconnect_UnknownUserIsAClearError(t *testing.T) {
	t.Parallel()

	f := newFixture(t, 0)

	_, err := f.svc.Disconnect(context.Background(), "user_nobody")
	if !errors.Is(err, store.ErrNotFound) || !strings.Contains(err.Error(), "user_nobody") {
		t.Fatalf("err = %v, want store.ErrNotFound naming the id", err)
	}

	if got := f.fake.RevokedTokens(); len(got) != 0 {
		t.Errorf("revoked %d token(s) for an unknown user", len(got))
	}
}

// TestDisconnect_UnreadableTokenIsReported: a token sealed under a key the
// keyring no longer holds cannot be revoked; the user is still deleted and the
// outcome says the token was left.
func TestDisconnect_UnreadableTokenIsReported(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db.sqlite")
	fake := clevertest.New(t)
	cred := fake.AddUser(cleverID, nil)

	open := func(keys string) *store.Store {
		kr, err := crypto.ParseKeyring(keys)
		if err != nil {
			t.Fatalf("ParseKeyring: %v", err)
		}

		st, err := store.Open(ctx, path, kr)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}

		return st
	}

	old := open(testKey)

	u, err := old.UpsertUser(ctx, cleverID, "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if err := old.SaveCleverToken(ctx, u.ID, store.CleverToken{Token: cred.Token, Secret: cred.Secret}); err != nil {
		t.Fatalf("SaveCleverToken: %v", err)
	}

	if err := old.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	st := open(retiredKeyReplacement)

	t.Cleanup(func() { _ = st.Close() })

	client := clever.New(clever.Config{BaseURL: fake.URL(), Consumer: fake.Consumer()})
	svc := accounts.New(st, st.AuthStore(nil), client, slog.New(slog.DiscardHandler))

	out, err := svc.Disconnect(ctx, cleverID)
	if err != nil {
		t.Fatalf("Disconnect: %v", err)
	}

	if !out.TokenUnreadable || out.TokenRevoked || out.HadToken {
		t.Errorf("outcome = %+v, want an unreadable token, not revoked", out)
	}

	if got := fake.RevokedTokens(); len(got) != 0 {
		t.Errorf("revoked %d token(s), want none", len(got))
	}

	if _, err := st.UserByCleverID(ctx, cleverID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("user kept: %v", err)
	}
}

// retiredKeyReplacement is a keyring that does not hold testKey.
const retiredKeyReplacement = "B:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
