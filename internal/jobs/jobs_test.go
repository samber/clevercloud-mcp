package jobs

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ory/fosite"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/crypto"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	testKey = "A:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	// testClientID names the one client the fixture registers.
	testClientID = "client-1"
	// waitTimeout bounds every poll and shutdown wait in these tests.
	waitTimeout = 5 * time.Second
	pollEvery   = 10 * time.Millisecond
	// settleDelay gives Run's synchronous first pass time to finish before a test stops it.
	settleDelay = 100 * time.Millisecond
	// cleverIDWith and cleverIDWithout are the Clever Cloud ids of the two users.
	cleverIDWith    = "user_with_token"
	cleverIDWithout = "user_without_token"
)

// orderRevoker wraps a Revoker and records, at the instant of each revoke call,
// whether the user's rows were already gone.
type orderRevoker struct {
	inner Revoker
	st    *store.Store
	user  store.User

	mu sync.Mutex
	// rowsGoneAtCall holds, per call, whether user and token rows were gone.
	rowsGoneAtCall []bool
}

func (o *orderRevoker) RevokeToken(ctx context.Context, cred clever.Credentials, token string) error {
	_, userErr := o.st.UserByCleverID(ctx, o.user.CleverID)
	_, tokenErr := o.st.CleverToken(ctx, o.user.ID)

	o.mu.Lock()
	o.rowsGoneAtCall = append(o.rowsGoneAtCall, errors.Is(userErr, store.ErrNotFound) && errors.Is(tokenErr, store.ErrNotFound))
	o.mu.Unlock()

	return o.inner.RevokeToken(ctx, cred, token)
}

func (o *orderRevoker) calls() []bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	return slices.Clone(o.rowsGoneAtCall)
}

// revokeTransport counts the requests that revoke a token and, when status is
// set, answers them itself with that status.
type revokeTransport struct {
	base   http.RoundTripper
	status int

	mu    sync.Mutex
	calls int
}

func (r *revokeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodDelete || !strings.Contains(req.URL.Path, "/v2/self/tokens/") {
		return r.base.RoundTrip(req)
	}

	r.mu.Lock()
	r.calls++
	r.mu.Unlock()

	if r.status == 0 {
		return r.base.RoundTrip(req)
	}

	return &http.Response{
		StatusCode: r.status, Status: http.StatusText(r.status), Header: http.Header{},
		Body: http.NoBody, Request: req,
	}, nil
}

func (r *revokeTransport) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.calls
}

type fixture struct {
	st   *store.Store
	auth *mcpauth.Store
	fake *clevertest.Server
	rv   *clever.Client
	// revokes counts the revoke calls the client sent.
	revokes *revokeTransport
	// withToken has a stored Clever Cloud token the fake knows, withoutToken has none.
	withToken, withoutToken store.User
	// cred is the access token stored for withToken.
	cred clever.Credentials
}

// newFixture opens a store and a fake Clever Cloud. A revokeStatus makes every
// revoke call answer that status without reaching the fake.
func newFixture(t *testing.T, revokeStatus ...int) *fixture {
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
	cred := fake.AddUser(cleverIDWith, nil)

	a, err := st.UpsertUser(ctx, cleverIDWith, "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if err := st.SaveCleverToken(ctx, a.ID, store.CleverToken{Token: cred.Token, Secret: cred.Secret}); err != nil {
		t.Fatalf("SaveCleverToken: %v", err)
	}

	b, err := st.UpsertUser(ctx, cleverIDWithout, "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	auth := st.AuthStore(nil)
	if err := auth.SaveClient(ctx, &mcpauth.Client{
		ID: testClientID, Source: mcpauth.ClientSourceDCR, Name: "Old", RedirectURIs: []string{"https://app.example.com/cb"},
	}); err != nil {
		t.Fatalf("SaveClient: %v", err)
	}

	counter := &revokeTransport{base: http.DefaultTransport}
	if len(revokeStatus) > 0 {
		counter.status = revokeStatus[0]
	}

	rv := clever.New(clever.Config{BaseURL: fake.URL(), Consumer: fake.Consumer(), HTTP: &http.Client{Transport: counter}})

	return &fixture{st: st, auth: auth, fake: fake, rv: rv, revokes: counter, withToken: a, withoutToken: b, cred: cred}
}

// inactiveClock is past the purge window for users and clients created now.
func inactiveClock() func() time.Time {
	at := time.Now().Add(inactivityWindow + 24*time.Hour)
	return func() time.Time { return at }
}

// startRun runs Run in the background and returns a stop function that
// cancels it and fails the test if Run does not return.
func startRun(t *testing.T, f *fixture, rv Revoker, now func() time.Time) (stop func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		defer close(done)

		Run(ctx, f.st, f.auth, rv, now)
	}()

	return func() {
		cancel()

		select {
		case <-done:
		case <-time.After(waitTimeout):
			t.Fatal("Run did not stop after cancel")
		}
	}
}

// waitFor polls cond until it holds, failing the test after waitTimeout.
// Run purges users first, then revokes their tokens, then purges clients:
// stopping the run loop before the last step of interest lets its cancelled
// context abort that step.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(waitTimeout)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(pollEvery)
	}
}

// userGone reports whether no user row exists for cleverID.
func userGone(t *testing.T, st *store.Store, cleverID string) bool {
	t.Helper()

	_, err := st.UserByCleverID(context.Background(), cleverID)

	switch {
	case errors.Is(err, store.ErrNotFound):
		return true
	case err != nil:
		t.Fatalf("UserByCleverID: %v", err)
	}

	return false
}

// waitDeleted polls until every user is gone.
func waitDeleted(t *testing.T, st *store.Store, users ...store.User) {
	t.Helper()

	waitFor(t, "the purge of the inactive users", func() bool {
		for _, u := range users {
			if !userGone(t, st, u.CleverID) {
				return false
			}
		}

		return true
	})
}

// waitClientGone polls until the client no longer exists.
func waitClientGone(t *testing.T, auth *mcpauth.Store, clientID string) {
	t.Helper()

	waitFor(t, "client "+clientID+" to be purged", func() bool {
		_, err := auth.ClientByID(context.Background(), clientID)

		switch {
		case errors.Is(err, mcpauth.ErrNotFound):
			return true
		case err != nil:
			t.Fatalf("ClientByID: %v", err)
		}

		return false
	})
}

func TestJobs_PurgesInactiveAndRevokes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	stop := startRun(t, f, f.rv, inactiveClock())
	waitDeleted(t, f.st, f.withToken, f.withoutToken)
	waitClientGone(t, f.auth, testClientID)
	waitFor(t, "the revoke call", func() bool { return len(f.fake.RevokedTokens()) >= 1 })
	stop()

	if got := f.fake.RevokedTokens(); !slices.Equal(got, []string{f.cred.Token}) {
		t.Errorf("revoked %d token(s), want exactly the stored one", len(got))
	}

	if _, err := f.st.CleverToken(context.Background(), f.withToken.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("CleverToken after purge: err = %v, want ErrNotFound", err)
	}

	if _, err := f.auth.ClientByID(context.Background(), testClientID); !errors.Is(err, mcpauth.ErrNotFound) {
		t.Errorf("ClientByID after purge: err = %v, want ErrNotFound", err)
	}
}

// TestPurge_DeletesThenRevokes pins the order the spec requires: the user's
// rows are gone before the revoke call leaves, so a crash or a refusal at
// Clever Cloud never leaves a user without a purge, and the token revoked is
// exactly the one deleted.
func TestPurge_DeletesThenRevokes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	rv := &orderRevoker{inner: f.rv, st: f.st, user: f.withToken}

	purgeUser(context.Background(), f.st, rv, f.withToken.ID, time.Now().Add(time.Hour))

	got := rv.calls()
	if len(got) != 1 || !got[0] {
		t.Fatalf("rows gone at the revoke call = %v, want [true]: the revoke ran before the delete", got)
	}

	if revoked := f.fake.RevokedTokens(); !slices.Equal(revoked, []string{f.cred.Token}) {
		t.Errorf("revoked %d token(s), want the deleted one", len(revoked))
	}
}

// TestPurge_RevokeFailureDoesNotResurrectRows: Clever Cloud refusing the revoke
// leaves the user deleted; the user can revoke the app from the console.
func TestPurge_RevokeFailureDoesNotResurrectRows(t *testing.T) {
	t.Parallel()

	f := newFixture(t, http.StatusInternalServerError)

	purgeUser(context.Background(), f.st, f.rv, f.withToken.ID, time.Now().Add(time.Hour))

	if !userGone(t, f.st, f.withToken.CleverID) {
		t.Error("user kept after a failed revoke")
	}

	if _, err := f.st.CleverToken(context.Background(), f.withToken.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("token after a failed revoke: err = %v, want ErrNotFound", err)
	}

	if revokes := f.revokes.count(); revokes != 1 {
		t.Errorf("revoke requests = %d, want exactly 1 attempt", revokes)
	}
}

func TestPurge_UserWithoutTokenIsDeletedWithoutRevoke(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	purgeUser(context.Background(), f.st, f.rv, f.withoutToken.ID, time.Now().Add(time.Hour))

	if !userGone(t, f.st, f.withoutToken.CleverID) {
		t.Error("user without a token kept")
	}

	if n := f.revokes.count(); n != 0 {
		t.Errorf("revoke requests = %d, want none", n)
	}
}

func TestJobs_ActiveUsersKept(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	stop := startRun(t, f, f.rv, time.Now)
	// Run's first pass is synchronous before its loop; give it time, then
	// stop and check nothing was touched.
	time.Sleep(settleDelay)
	stop()

	for _, u := range []store.User{f.withToken, f.withoutToken} {
		if userGone(t, f.st, u.CleverID) {
			t.Errorf("active user %s deleted", u.ID)
		}
	}

	if got := f.fake.RevokedTokens(); len(got) != 0 {
		t.Errorf("revoked %d token(s), want none", len(got))
	}

	if _, err := f.auth.ClientByID(context.Background(), testClientID); err != nil {
		t.Errorf("recent client purged: %v", err)
	}
}

func TestJobs_StopsOnCancel(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	stop := startRun(t, f, f.rv, time.Now)
	stop()
}

// TestPurgeUser_ReconnectedMeanwhileKept covers a user listed as inactive who
// signs in again before purgeUser runs: their last_seen_at is now past the cutoff.
func TestPurgeUser_ReconnectedMeanwhileKept(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	cutoff := time.Now().Add(-time.Hour)
	for _, u := range []store.User{f.withToken, f.withoutToken} {
		purgeUser(context.Background(), f.st, f.rv, u.ID, cutoff)

		if userGone(t, f.st, u.CleverID) {
			t.Errorf("reconnected user %s deleted", u.ID)
		}
	}

	if got := f.fake.RevokedTokens(); len(got) != 0 {
		t.Errorf("revoked %d token(s), want none for a reconnected user", len(got))
	}

	tok, err := f.st.CleverToken(context.Background(), f.withToken.ID)
	if err != nil || tok.Token != f.cred.Token {
		t.Errorf("CleverToken err = %v; want the token kept", err)
	}
}

// grantAuthToken stores an access token the authorization server issued to
// userID, as a signed-in assistant holds.
func grantAuthToken(t *testing.T, auth *mcpauth.Store, userID string) {
	t.Helper()

	req := fosite.NewRequest()
	req.ID = "req-" + userID
	req.Client = &mcpauth.Client{ID: testClientID}
	req.Session = &fosite.DefaultSession{Subject: userID}

	if err := auth.CreateAccessTokenSession(context.Background(), "sig-"+userID, req); err != nil {
		t.Fatalf("CreateAccessTokenSession: %v", err)
	}
}

// hasAuthToken reports whether the access token grantAuthToken stored for
// userID still exists.
func hasAuthToken(t *testing.T, auth *mcpauth.Store, userID string) bool {
	t.Helper()

	_, err := auth.GetAccessTokenSession(context.Background(), "sig-"+userID, new(fosite.DefaultSession))
	switch {
	case err == nil:
		return true
	case errors.Is(err, fosite.ErrNotFound):
		return false
	default:
		t.Fatalf("GetAccessTokenSession: %v", err)
		return false
	}
}

// TestPurge_DeletesAuthRowsOfPurgedUser: the inactivity purge removes the
// tokens the authorization server issued to the purged user with the user,
// and leaves an active user's tokens alone.
func TestPurge_DeletesAuthRowsOfPurgedUser(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newFixture(t)

	grantAuthToken(t, f.auth, f.withToken.ID)
	grantAuthToken(t, f.auth, f.withoutToken.ID)

	purgeUser(ctx, f.st, f.rv, f.withToken.ID, time.Now().Add(inactivityWindow))

	if !userGone(t, f.st, f.withToken.CleverID) {
		t.Fatal("inactive user kept")
	}

	if hasAuthToken(t, f.auth, f.withToken.ID) {
		t.Error("purged user's auth token kept")
	}

	if !hasAuthToken(t, f.auth, f.withoutToken.ID) {
		t.Error("other user's auth token deleted")
	}
}

// TestCleanup_DeletesExpiredAuthRows: the hourly pass removes the
// authorization server's sign-ins in progress once they expire.
func TestCleanup_DeletesExpiredAuthRows(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newFixture(t)

	if err := f.auth.SavePending(ctx, "pending-1", mcpauth.PendingRecord{Kind: mcpauth.KindMCP, Data: []byte("{}")},
		time.Minute); err != nil {
		t.Fatalf("SavePending: %v", err)
	}

	cleanup(ctx, f.auth, time.Now)

	if _, err := f.auth.TakePending(ctx, "pending-1"); err != nil {
		t.Fatalf("live sign-in deleted: %v", err)
	}

	if err := f.auth.SavePending(ctx, "pending-2", mcpauth.PendingRecord{Kind: mcpauth.KindMCP, Data: []byte("{}")},
		time.Minute); err != nil {
		t.Fatalf("SavePending: %v", err)
	}

	later := func() time.Time { return time.Now().Add(time.Hour) }
	cleanup(ctx, f.auth, later)

	if n, err := f.auth.DeleteExpired(ctx, later()); err != nil || n != 0 {
		t.Errorf("rows left after cleanup = %d, err %v; want 0", n, err)
	}
}

// logBuffer is a bytes.Buffer safe for concurrent writes: the default logger
// is shared with the package's other tests.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// TestPurgeUser_RevokeFailureLogsStatusAndKind: a revoke Clever Cloud refuses
// after the purge is logged with the status and the error's kind as
// attributes, never with the token.
// Not parallel: it swaps the process-wide slog default, which a parallel
// test swapping it too would steal from under it.
//
//nolint:paralleltest // see above
func TestPurgeUser_RevokeFailureLogsStatusAndKind(t *testing.T) {
	f := newFixture(t, http.StatusServiceUnavailable)

	// purgeUser logs through the default logger. Other tests of the package
	// may write to the buffer meanwhile; the checks below look for this
	// user's line only.
	var logs logBuffer

	prev, prevOutput, prevFlags := slog.Default(), log.Writer(), log.Flags()

	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	// SetDefault also redirects the log package (output and flags), which
	// restoring the default slog logger leaves as it is.
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(prevOutput)
		log.SetFlags(prevFlags)
	})

	purgeUser(context.Background(), f.st, f.rv, f.withToken.ID, time.Now().Add(time.Hour))

	var line string

	for l := range strings.Lines(logs.String()) {
		if strings.Contains(l, "jobs: clever cloud revoke failed after deleting the user") && strings.Contains(l, f.withToken.ID) {
			line = l
		}
	}

	if !strings.Contains(line, `"clever":{"status":503,"kind":"upstream"}`) || strings.Contains(line, f.cred.Token) || strings.Contains(line, f.cred.Secret) {
		t.Errorf("revoke warning = %q, want status 503 and kind upstream, without the token", line)
	}
}

// grantAuthTokenFor stores an access token of clientID for userID: the client
// then counts as used, and the purge keeps it.
func grantAuthTokenFor(t *testing.T, auth *mcpauth.Store, userID, clientID string) {
	t.Helper()

	req := fosite.NewRequest()
	req.ID = "req-" + userID + "-" + clientID
	req.Client = &mcpauth.Client{ID: clientID}
	req.Session = &fosite.DefaultSession{Subject: userID}

	if err := auth.CreateAccessTokenSession(context.Background(), "sig-"+userID+"-"+clientID, req); err != nil {
		t.Fatalf("CreateAccessTokenSession: %v", err)
	}
}

// TestPurge_RemovesGrantsOfPurgedClients: purging an unused client also removes
// its grants and their items, for users who stay; the grants of a client that
// is still used are kept.
func TestPurge_RemovesGrantsOfPurgedClients(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newFixture(t)

	const liveClient = "client-live"

	if err := f.auth.SaveClient(ctx, &mcpauth.Client{
		ID: liveClient, Source: mcpauth.ClientSourceDCR, Name: "Live", RedirectURIs: []string{"https://app.example.com/cb"},
	}); err != nil {
		t.Fatalf("SaveClient: %v", err)
	}

	grantAuthTokenFor(t, f.auth, f.withToken.ID, liveClient)

	for _, c := range []string{testClientID, liveClient} {
		if err := f.st.SaveGrant(ctx, grants.Grant{
			UserID: f.withToken.ID, ClientID: c, Access: grants.AccessRead,
			OrgMode: grants.ModeOnly, Orgs: []string{"orga_1"}, ResourceMode: grants.ModeOnly, Apps: []string{"app_1"},
		}); err != nil {
			t.Fatalf("SaveGrant %s: %v", c, err)
		}
	}

	// Users stay active (their last_seen is now); the client created now is
	// older than 24 h at this clock and never got a token, so it is purged.
	later := func() time.Time { return time.Now().Add(2 * neverUsedClientWindow) }

	purge(ctx, f.st, f.auth, f.rv, later)

	if _, err := f.auth.ClientByID(ctx, testClientID); !errors.Is(err, mcpauth.ErrNotFound) {
		t.Fatalf("unused client kept: %v", err)
	}

	if _, err := f.st.GrantFor(ctx, f.withToken.ID, testClientID); !errors.Is(err, store.ErrNoGrant) {
		t.Errorf("grant of the purged client: err = %v, want ErrNoGrant", err)
	}

	if _, err := f.st.GrantFor(ctx, f.withToken.ID, liveClient); err != nil {
		t.Errorf("grant of the live client: %v", err)
	}
}

// TestPurgeUser_RevokesAfterShutdownStarted: the revoke runs on a context cut
// from the caller's cancellation, so a purge running when the stop begins still
// revokes the token it just deleted.
// Not parallel: it swaps the process-wide slog default, which a parallel
// test swapping it too would steal from under it.
//
//nolint:paralleltest // see above
func TestPurgeUser_RevokesAfterShutdownStarted(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())

	t.Cleanup(cancel)

	// The signal arrives between the delete and the revoke: cancel the context
	// when the "user disconnected" line is logged.
	prev := slog.Default()

	slog.SetDefault(slog.New(cancelOnMessage{msg: "user disconnected", userID: f.withToken.ID, cancel: cancel}))
	t.Cleanup(func() { slog.SetDefault(prev) })

	purgeUser(ctx, f.st, f.rv, f.withToken.ID, time.Now().Add(time.Hour))

	if ctx.Err() == nil {
		t.Fatal("the test never canceled the context: it proves nothing")
	}

	if got := f.fake.RevokedTokens(); !slices.Equal(got, []string{f.cred.Token}) {
		t.Errorf("revoked %d token(s) after the stop began, want the deleted one", len(got))
	}
}

// cancelOnMessage is a slog handler that cancels a context when msg is logged.
type cancelOnMessage struct {
	msg string
	// userID restricts it to this user's line: tests of the package run in parallel.
	userID string
	cancel context.CancelFunc
}

func (cancelOnMessage) Enabled(context.Context, slog.Level) bool { return true }

func (h cancelOnMessage) Handle(_ context.Context, r slog.Record) error {
	if r.Message != h.msg {
		return nil
	}

	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "user_id" && a.Value.String() == h.userID {
			h.cancel()
		}

		return true
	})

	return nil
}

func (h cancelOnMessage) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h cancelOnMessage) WithGroup(string) slog.Handler      { return h }
