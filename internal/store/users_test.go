package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ory/fosite"

	"github.com/samber/clevercloud-mcp/internal/crypto"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
)

// Fixed test keys: 32 bytes each, base64-encoded.
const (
	testKeyA = "A:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	testKeyB = "B:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
)

func mustKeyring(t *testing.T, s string) *crypto.Keyring {
	t.Helper()

	kr, err := crypto.ParseKeyring(s)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	return kr
}

func openAt(t *testing.T, path, keys string) *Store {
	t.Helper()

	s, err := Open(context.Background(), path, mustKeyring(t, keys))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	return s
}

func openTemp(t *testing.T) *Store {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "nested", "dir", "db.sqlite"), testKeyA)
}

// grantAuthToken stores an access token the authorization server issued to userID.
func grantAuthToken(t *testing.T, s *Store, userID string) {
	t.Helper()

	req := fosite.NewRequest()
	req.ID = "req-" + userID
	req.Client = &mcpauth.Client{ID: "client-1"}
	req.Session = &fosite.DefaultSession{Subject: userID}

	if err := s.AuthStore(nil).CreateAccessTokenSession(context.Background(), "sig-"+userID, req); err != nil {
		t.Fatalf("CreateAccessTokenSession: %v", err)
	}
}

// authTokenCount counts the authorization server's tokens owned by userID.
func authTokenCount(t *testing.T, s *Store, userID string) int {
	t.Helper()

	var n int
	if err := s.db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM auth_tokens WHERE user_id = ?`, userID).Scan(&n); err != nil {
		t.Fatalf("count auth_tokens: %v", err)
	}

	return n
}

func TestOpen_MigratesTwiceIdempotent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sub", "db.sqlite")
	kr := mustKeyring(t, testKeyA)

	s1, err := Open(ctx, path, kr)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}

	if _, err := s1.UpsertUser(ctx, "user_1001", ""); err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if err := s1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2 := openAt(t, path, testKeyA)

	var n int
	if err := s2.db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("count migrations: %v", err)
	}

	// Reopening applies nothing twice: one row per embedded migration file,
	// the app's and the authorization server's.
	files, err := fs.ReadDir(migrationsFS, migrationsDir)
	if err != nil {
		t.Fatalf("list migrations: %v", err)
	}

	authFiles, err := fs.Glob(mcpauth.Migrations(), authMigrationGlob)
	if err != nil {
		t.Fatalf("list auth migrations: %v", err)
	}

	if want := len(files) + len(authFiles); n != want {
		t.Errorf("schema_migrations rows = %d, want %d", n, want)
	}

	if _, err := s2.UserByCleverID(ctx, "user_1001"); err != nil {
		t.Errorf("user lost after reopen: %v", err)
	}

	var fk int
	if err := s2.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatalf("pragma foreign_keys: %v", err)
	}

	if fk != 1 {
		t.Errorf("foreign_keys = %d, want 1", fk)
	}

	var mode string
	if err := s2.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("pragma journal_mode: %v", err)
	}
	// WAL needs shared memory, which network filesystems do not provide.
	if mode != "delete" {
		t.Errorf("journal_mode = %q, want delete", mode)
	}
}

func TestOpen_RejectsQueryInPath(t *testing.T) {
	t.Parallel()

	_, err := Open(context.Background(), filepath.Join(t.TempDir(), "db?x=1"), mustKeyring(t, testKeyA))
	if err == nil {
		t.Fatal("Open accepted a path with '?'")
	}
}

// TestOpen_RejectsUnknownMigration: a database that records a migration this
// binary lacks (a newer build wrote it) fails without telling the operator to
// delete it, and keeps what it recorded.
func TestOpen_RejectsUnknownMigration(t *testing.T) {
	t.Parallel()

	const newerMigration = "999_from_a_newer_build.sql"

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db.sqlite")

	s, err := Open(ctx, path, mustKeyring(t, testKeyA))
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}

	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (?, 1)`, newerMigration); err != nil {
		t.Fatalf("record migration: %v", err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	_, err = Open(ctx, path, mustKeyring(t, testKeyA))
	if !errors.Is(err, ErrUnknownMigration) {
		t.Fatalf("err = %v, want ErrUnknownMigration", err)
	}

	if msg := err.Error(); !strings.Contains(msg, path) || !strings.Contains(msg, newerMigration) || strings.Contains(msg, "delete") {
		t.Errorf("message %q must name %s and %s and never say delete", msg, path, newerMigration)
	}

	raw, err := sql.Open(driverName, path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}

	t.Cleanup(func() {
		if err := raw.Close(); err != nil {
			t.Errorf("close raw: %v", err)
		}
	})

	var n int
	if err := raw.QueryRowContext(ctx,
		`SELECT count(*) FROM schema_migrations WHERE version = ?`, newerMigration).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}

	if n != 1 {
		t.Errorf("refused database lost its record of %s", newerMigration)
	}
}

func TestUpsertUser_IsIdempotent(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newTouchFixture(t)

	first, err := f.s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if first.ID == "" || first.CleverID != "user_1001" || !first.CreatedAt.Equal(f.base) || !first.LastSeenAt.Equal(f.base) {
		t.Fatalf("created user = %+v", first)
	}

	f.at(time.Hour)

	again, err := f.s.UpsertUser(ctx, " user_1001 ", "")
	if err != nil {
		t.Fatalf("UpsertUser again: %v", err)
	}

	if again.ID != first.ID || again.CleverID != "user_1001" {
		t.Errorf("second upsert = %+v, want same id as %+v", again, first)
	}

	if !again.CreatedAt.Equal(f.base) || !again.LastSeenAt.Equal(f.base.Add(time.Hour)) {
		t.Errorf("second upsert dates = %v, %v; want created kept, last seen moved", again.CreatedAt, again.LastSeenAt)
	}
}

func TestUpsertUser_DistinctCleverIDsGetDistinctUsers(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)

	first, err := s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	other, err := s.UpsertUser(ctx, "user_1002", "")
	if err != nil || other.ID == first.ID {
		t.Errorf("other user = %+v, %v; want a distinct id", other, err)
	}

	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil || n != 2 {
		t.Errorf("users rows = %d, %v; want 2", n, err)
	}
}

func TestUpsertUser_RejectsEmptyCleverID(t *testing.T) {
	t.Parallel()

	for _, id := range []string{"", "   ", "\t\n"} {
		if _, err := openTemp(t).UpsertUser(context.Background(), id, ""); err == nil {
			t.Errorf("UpsertUser(%q) succeeded", id)
		}
	}
}

func TestUserByCleverID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)

	u, err := s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	got, err := s.UserByCleverID(ctx, " user_1001 ")
	if err != nil || got.ID != u.ID {
		t.Errorf("UserByCleverID = %+v, %v; want %q", got, err, u.ID)
	}

	for _, q := range []string{"user_9999", "", "  ", "USER_1001"} {
		if _, err := s.UserByCleverID(ctx, q); !errors.Is(err, ErrNotFound) {
			t.Errorf("UserByCleverID(%q) err = %v, want ErrNotFound", q, err)
		}
	}
}

func TestSaveCleverToken_RoundTripsEncrypted(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)

	u, err := s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if _, err := s.CleverToken(ctx, u.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("CleverToken before save err = %v, want ErrNotFound", err)
	}

	want := CleverToken{Token: "token-plaintext-value", Secret: "secret-plaintext-value"}
	if err := s.SaveCleverToken(ctx, u.ID, want); err != nil {
		t.Fatalf("SaveCleverToken: %v", err)
	}

	got, err := s.CleverToken(ctx, u.ID)
	if err != nil || got != want {
		t.Fatalf("CleverToken = %+v, %v; want %+v", got, err, want)
	}

	var (
		tokenCT, secretCT []byte
		keyID             string
		updatedAt         int64
	)

	if err := s.db.QueryRowContext(ctx,
		`SELECT token_ct, secret_ct, key_id, updated_at FROM clever_tokens WHERE user_id = ?`, u.ID).
		Scan(&tokenCT, &secretCT, &keyID, &updatedAt); err != nil {
		t.Fatalf("raw select: %v", err)
	}

	if bytes.Contains(tokenCT, []byte(want.Token)) || bytes.Contains(secretCT, []byte(want.Secret)) {
		t.Error("a ciphertext column contains the plaintext")
	}

	if keyID != "A" || updatedAt == 0 {
		t.Errorf("key_id = %q, updated_at = %d; want A and a time", keyID, updatedAt)
	}

	assertCiphertextBoundToUser(t, s, u, want, tokenCT, secretCT)
}

// assertCiphertextBoundToUser checks that ciphertext copied to another user
// fails to decrypt and that saving again replaces the row.
func assertCiphertextBoundToUser(t *testing.T, s *Store, u User, want CleverToken, tokenCT, secretCT []byte) {
	t.Helper()

	ctx := context.Background()

	other, err := s.UpsertUser(ctx, "user_1002", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO clever_tokens (user_id, token_ct, secret_ct, key_id, updated_at) VALUES (?, ?, ?, 'A', 0)`,
		other.ID, tokenCT, secretCT); err != nil {
		t.Fatalf("copy row: %v", err)
	}

	if _, err := s.CleverToken(ctx, other.ID); err == nil {
		t.Error("CleverToken decrypted a ciphertext copied from another user")
	}

	want.Secret = "secret-second"
	if err := s.SaveCleverToken(ctx, u.ID, want); err != nil {
		t.Fatalf("SaveCleverToken again: %v", err)
	}

	if got, err := s.CleverToken(ctx, u.ID); err != nil || got != want {
		t.Errorf("after resave: %+v, %v", got, err)
	}
}

func TestSaveCleverToken_UnknownUser(t *testing.T) {
	t.Parallel()

	if err := openTemp(t).SaveCleverToken(context.Background(), "no-such-user", CleverToken{Token: "t", Secret: "s"}); err == nil {
		t.Fatal("SaveCleverToken accepted an unknown user")
	}
}

func TestDeleteUser_RemovesToken(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)

	u, err := s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	keep, err := s.UpsertUser(ctx, "user_1002", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	for _, id := range []string{u.ID, keep.ID} {
		if err := s.SaveCleverToken(ctx, id, CleverToken{Token: "t", Secret: "s"}); err != nil {
			t.Fatalf("SaveCleverToken: %v", err)
		}

		grantAuthToken(t, s, id)
	}

	if err := s.DeleteUser(ctx, u.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}

	if _, err := s.CleverToken(ctx, u.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted user's token err = %v, want ErrNotFound", err)
	}

	if _, err := s.CleverToken(ctx, keep.ID); err != nil {
		t.Errorf("other user's token: %v", err)
	}

	if n := authTokenCount(t, s, u.ID); n != 0 {
		t.Errorf("auth_tokens rows left = %d", n)
	}

	if n := authTokenCount(t, s, keep.ID); n != 1 {
		t.Errorf("other user's auth_tokens rows = %d, want 1", n)
	}

	if _, err := s.UserByCleverID(ctx, "user_1001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("user still found: %v", err)
	}

	if err := s.DeleteUser(ctx, u.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second DeleteUser err = %v, want ErrNotFound", err)
	}
}

func TestRekey_ReSealsCleverTokens(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db.sqlite")
	want := CleverToken{Token: "token", Secret: "secret"}

	sA, err := Open(ctx, path, mustKeyring(t, testKeyA))
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}

	u, err := sA.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if err := sA.SaveCleverToken(ctx, u.ID, want); err != nil {
		t.Fatalf("SaveCleverToken: %v", err)
	}

	if err := sA.Close(); err != nil {
		t.Fatalf("Close A: %v", err)
	}

	sBA, err := Open(ctx, path, mustKeyring(t, testKeyB+","+testKeyA))
	if err != nil {
		t.Fatalf("Open B,A: %v", err)
	}

	if n, err := sBA.Rekey(ctx); err != nil || n != 1 {
		t.Fatalf("Rekey = %d, %v; want 1, nil", n, err)
	}

	if n, err := sBA.Rekey(ctx); err != nil || n != 0 {
		t.Errorf("second Rekey = %d, %v; want 0, nil", n, err)
	}

	if err := sBA.Close(); err != nil {
		t.Fatalf("Close B,A: %v", err)
	}

	assertRekeyedUnderB(t, path, u.ID, want)
}

// assertRekeyedUnderB reopens the database with key B only and checks the
// token for userID decrypts to want under key id B.
func assertRekeyedUnderB(t *testing.T, path, userID string, want CleverToken) {
	t.Helper()

	sB := openAt(t, path, testKeyB)

	got, err := sB.CleverToken(context.Background(), userID)
	if err != nil || got != want {
		t.Fatalf("CleverToken under B only = %+v, %v; want %+v", got, err, want)
	}

	var keyID string
	if err := sB.db.QueryRowContext(context.Background(), `SELECT key_id FROM clever_tokens`).Scan(&keyID); err != nil || keyID != "B" {
		t.Errorf("key_id = %q, %v; want B", keyID, err)
	}
}

func TestRekey_MissingOldKeyFails(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db.sqlite")

	sA, err := Open(ctx, path, mustKeyring(t, testKeyA))
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}

	u, err := sA.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if err := sA.SaveCleverToken(ctx, u.ID, CleverToken{Token: "t", Secret: "s"}); err != nil {
		t.Fatalf("SaveCleverToken: %v", err)
	}

	if err := sA.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := openAt(t, path, testKeyB).Rekey(ctx); err == nil {
		t.Fatal("Rekey succeeded without the key that sealed the row")
	}
}

// touchFixture opens a store whose clock the test moves with at.
type touchFixture struct {
	s    *Store
	base time.Time
	now  time.Time
}

func newTouchFixture(t *testing.T) *touchFixture {
	t.Helper()
	f := &touchFixture{s: openTemp(t), base: time.Unix(1_800_000_000, 0)}
	f.at(0)

	return f
}

// at moves the store clock to base+d.
func (f *touchFixture) at(d time.Duration) {
	f.now = f.base.Add(d)
	f.s.now = func() time.Time { return f.now }
}

func (f *touchFixture) lastSeen(t *testing.T, cleverID string) time.Time {
	t.Helper()

	got, err := f.s.UserByCleverID(context.Background(), cleverID)
	if err != nil {
		t.Fatalf("UserByCleverID: %v", err)
	}

	return got.LastSeenAt
}

func TestTouchUser_WritesOnlyOnFlush(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newTouchFixture(t)

	u, err := f.s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	// Touches arrive out of order: the latest time wins, none reaches the database.
	for _, d := range []time.Duration{10 * time.Second, 70 * time.Second, 30 * time.Second} {
		f.at(d)

		if err := f.s.TouchUser(ctx, u.ID); err != nil {
			t.Fatalf("TouchUser: %v", err)
		}
	}

	if got := f.lastSeen(t, "user_1001"); !got.Equal(f.base) {
		t.Errorf("before flush: last_seen_at = %v, want unchanged %v", got, f.base)
	}

	if err := f.s.FlushTouches(ctx); err != nil {
		t.Fatalf("FlushTouches: %v", err)
	}

	if got := f.lastSeen(t, "user_1001"); !got.Equal(f.base.Add(70 * time.Second)) {
		t.Errorf("after flush: last_seen_at = %v, want base+70s", got)
	}

	// A flushed time is not written again: overwrite the row, flush with
	// nothing pending, and the overwrite must survive.
	if _, err := f.s.db.ExecContext(ctx, `UPDATE users SET last_seen_at = ? WHERE id = ?`,
		f.base.Add(5*time.Second).Unix(), u.ID); err != nil {
		t.Fatalf("overwrite last_seen_at: %v", err)
	}

	if err := f.s.FlushTouches(ctx); err != nil {
		t.Fatalf("second FlushTouches: %v", err)
	}

	if got := f.lastSeen(t, "user_1001"); !got.Equal(f.base.Add(5 * time.Second)) {
		t.Errorf("empty flush wrote: last_seen_at = %v, want base+5s", got)
	}
}

func TestFlushTouches_NeverMovesLastSeenBackwards(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newTouchFixture(t)
	f.at(10 * time.Second)

	u, err := f.s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}
	// The touch is older than the row: a reconnect rewrote last_seen_at after it.
	f.at(5 * time.Second)

	if err := f.s.TouchUser(ctx, u.ID); err != nil {
		t.Fatalf("TouchUser: %v", err)
	}

	if err := f.s.FlushTouches(ctx); err != nil {
		t.Fatalf("FlushTouches: %v", err)
	}

	if got := f.lastSeen(t, "user_1001"); !got.Equal(f.base.Add(10 * time.Second)) {
		t.Errorf("last_seen_at = %v, want base+10s", got)
	}
}

func TestFlushTouches_FailureKeepsTouchesPending(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newTouchFixture(t)

	u, err := f.s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	f.at(10 * time.Second)

	if err := f.s.TouchUser(ctx, u.ID); err != nil {
		t.Fatalf("TouchUser: %v", err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	if err := f.s.FlushTouches(cancelled); err == nil {
		t.Fatal("FlushTouches with a cancelled context succeeded")
	}

	if got := f.lastSeen(t, "user_1001"); !got.Equal(f.base) {
		t.Fatalf("failed flush wrote: last_seen_at = %v", got)
	}

	// No new touch since: the retry alone must write the time the failed flush took.
	if err := f.s.FlushTouches(ctx); err != nil {
		t.Fatalf("retry FlushTouches: %v", err)
	}

	if got := f.lastSeen(t, "user_1001"); !got.Equal(f.base.Add(10 * time.Second)) {
		t.Errorf("after retry: last_seen_at = %v, want base+10s", got)
	}
}

func TestFlushTouches_RestoreKeepsNewerTouch(t *testing.T) {
	t.Parallel()

	f := newTouchFixture(t)
	id := "user-1"
	f.s.pendingTouches[id] = f.base.Add(20 * time.Second)

	f.s.restoreTouches(map[string]time.Time{id: f.base.Add(10 * time.Second)})

	if got := f.s.pendingTouches[id]; !got.Equal(f.base.Add(20 * time.Second)) {
		t.Errorf("older restored touch replaced a newer one: %v", got)
	}

	f.s.restoreTouches(map[string]time.Time{id: f.base.Add(30 * time.Second)})

	if got := f.s.pendingTouches[id]; !got.Equal(f.base.Add(30 * time.Second)) {
		t.Errorf("newer restored touch was dropped: %v", got)
	}
}

func TestDeleteUser_DropsPendingTouch(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newTouchFixture(t)

	u, err := f.s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if err := f.s.TouchUser(ctx, u.ID); err != nil {
		t.Fatalf("TouchUser: %v", err)
	}

	if err := f.s.DeleteUser(ctx, u.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}

	if n := len(f.s.pendingTouches); n != 0 {
		t.Errorf("%d pending touches after DeleteUser, want 0", n)
	}

	if err := f.s.FlushTouches(ctx); err != nil {
		t.Errorf("FlushTouches: %v", err)
	}
}

func TestClose_FlushesPendingTouches(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db.sqlite")

	s, err := Open(ctx, path, mustKeyring(t, testKeyA))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	base := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return base }

	u, err := s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	s.now = func() time.Time { return base.Add(10 * time.Second) }
	if err := s.TouchUser(ctx, u.ID); err != nil {
		t.Fatalf("TouchUser: %v", err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	got, err := openAt(t, path, testKeyA).UserByCleverID(ctx, "user_1001")
	if err != nil {
		t.Fatalf("UserByCleverID: %v", err)
	}

	if !got.LastSeenAt.Equal(base.Add(10 * time.Second)) {
		t.Errorf("last_seen_at after Close = %v, want base+10s", got.LastSeenAt)
	}
}

// TestTouchUser_ConcurrentWithFlush is meant for -race: touches race a flusher
// and every touched user must end up written.
func TestTouchUser_ConcurrentWithFlush(t *testing.T) {
	t.Parallel()

	const (
		touchers      = 8
		touchesEach   = 200
		flushes       = 20
		distinctUsers = 4
		// firstUserNumber offsets the fake Clever Cloud user ids away from 0 so none is empty-looking.
		firstUserNumber = 4000
	)

	ctx := context.Background()
	s := openTemp(t)
	start := time.Now()

	ids := make([]string, distinctUsers)
	for i := range ids {
		u, err := s.UpsertUser(ctx, "user_"+strconv.Itoa(firstUserNumber+i), "")
		if err != nil {
			t.Fatalf("UpsertUser: %v", err)
		}

		ids[i] = u.ID
		// Reset to the past so only a flushed touch can move the row forward.
		if _, err := s.db.ExecContext(ctx, `UPDATE users SET last_seen_at = 0 WHERE id = ?`, u.ID); err != nil {
			t.Fatalf("reset last_seen_at: %v", err)
		}
	}

	var wg sync.WaitGroup
	for g := range touchers {
		wg.Go(func() {
			for i := range touchesEach {
				if err := s.TouchUser(ctx, ids[(g+i)%distinctUsers]); err != nil {
					t.Errorf("TouchUser: %v", err)
					return
				}
			}
		})
	}

	wg.Go(func() {
		for range flushes {
			if err := s.FlushTouches(ctx); err != nil {
				t.Errorf("FlushTouches: %v", err)
				return
			}
		}
	})
	wg.Wait()

	if err := s.FlushTouches(ctx); err != nil {
		t.Fatalf("final FlushTouches: %v", err)
	}

	for i := range ids {
		got, err := s.UserByCleverID(ctx, "user_"+strconv.Itoa(firstUserNumber+i))
		if err != nil {
			t.Fatalf("UserByCleverID: %v", err)
		}

		if got.LastSeenAt.Unix() < start.Unix() {
			t.Errorf("user %d: last_seen_at = %v, want at or after %v", i, got.LastSeenAt, start)
		}
	}
}
