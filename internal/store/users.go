package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// userIDBytes random bytes give a 32-hex-char user id, unguessable and stable across slug changes.
	userIDBytes = 16
)

// userColumns is the column list scanned by scanUser, in order.
const userColumns = `id, clever_id, created_at, last_seen_at, email`

// User is a person who connected their Clever Cloud account. ID is our own id;
// it keys every per-user row, while CleverID is Clever Cloud's user id. Email
// is the account's address, normalised; it only names the user in log lines
// and is empty until the next sign-in.
type User struct {
	ID, CleverID, Email   string
	CreatedAt, LastSeenAt time.Time
}

// CleverToken holds a user's Clever Cloud OAuth 1.0a token and secret in
// clear, in memory only.
type CleverToken struct {
	Token, Secret string
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanUser(row rowScanner) (User, error) {
	var (
		u                 User
		created, lastSeen int64
	)
	if err := row.Scan(&u.ID, &u.CleverID, &created, &lastSeen, &u.Email); err != nil {
		return User{}, err
	}

	u.CreatedAt = time.Unix(created, 0)
	u.LastSeenAt = time.Unix(lastSeen, 0)

	return u, nil
}

// NormalizeEmail trims and lowercases an e-mail address, the form stored and logged.
func NormalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func newUserID() (string, error) {
	b := make([]byte, userIDBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("store: read user id: %w", err)
	}

	return hex.EncodeToString(b), nil
}

// UpsertUser creates the user for a Clever Cloud user id, keeping our user id
// if it exists. Both cases mark the user as seen now and record the account
// e-mail address (trimmed and lowercased); an empty email keeps the stored one.
func (s *Store) UpsertUser(ctx context.Context, cleverID, email string) (User, error) {
	cleverID = strings.TrimSpace(cleverID)
	email = NormalizeEmail(email)

	if cleverID == "" {
		return User{}, errors.New("store: empty clever id")
	}

	id, err := newUserID()
	if err != nil {
		return User{}, err
	}

	now := s.now().Unix()

	u, err := scanUser(s.db.QueryRowContext(ctx, `
		INSERT INTO users (id, clever_id, created_at, last_seen_at, email)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (clever_id) DO UPDATE SET last_seen_at = excluded.last_seen_at,
			email = CASE WHEN excluded.email = '' THEN users.email ELSE excluded.email END
		RETURNING `+userColumns,
		id, cleverID, now, now, email))
	if err != nil {
		return User{}, fmt.Errorf("store: upsert user: %w", err)
	}

	s.rememberUser(u)

	return u, nil
}

// UserByCleverID finds a user by exact Clever Cloud user id, or returns ErrNotFound.
func (s *Store) UserByCleverID(ctx context.Context, cleverID string) (User, error) {
	cleverID = strings.TrimSpace(cleverID)
	if cleverID == "" {
		return User{}, ErrNotFound
	}

	u, err := scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE clever_id = ?`, cleverID))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}

	if err != nil {
		return User{}, fmt.Errorf("store: user by clever id: %w", err)
	}

	return u, nil
}

// TouchUser records that the user was active now. It only updates memory:
// FlushTouches writes the accumulated times to the database, so a tool call
// costs no database write. It never fails; the error result keeps the
// signature the tools package depends on.
func (s *Store) TouchUser(_ context.Context, id string) error {
	now := s.now()
	s.touchMu.Lock()
	defer s.touchMu.Unlock()

	if last, ok := s.pendingTouches[id]; !ok || now.After(last) {
		s.pendingTouches[id] = now
	}

	return nil
}

// FlushTouches writes the pending activity times to users.last_seen_at in one
// transaction, so any number of users costs one commit. It does nothing, and
// touches no database file, when nothing is pending. A user's last_seen_at
// never moves backwards. On failure the times stay pending for the next call.
// A crash loses at most the activity since the last successful flush, which
// the day-scale inactivity purge cannot notice.
func (s *Store) FlushTouches(ctx context.Context) (err error) {
	batch := s.takePendingTouches()
	if len(batch) == 0 {
		return nil
	}
	defer func() {
		if err != nil {
			s.restoreTouches(batch)
		}
	}()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: flush touches: begin: %w", err)
	}

	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	for id, seen := range batch {
		// max() keeps a newer value written meanwhile (UpsertUser on a reconnect).
		if _, err := tx.ExecContext(ctx,
			`UPDATE users SET last_seen_at = max(last_seen_at, ?) WHERE id = ?`, seen.Unix(), id); err != nil {
			return fmt.Errorf("store: flush touches: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: flush touches: commit: %w", err)
	}

	return nil
}

// takePendingTouches hands the pending times to the caller and starts a new
// empty set. It returns nil when nothing is pending.
func (s *Store) takePendingTouches() map[string]time.Time {
	s.touchMu.Lock()
	defer s.touchMu.Unlock()

	if len(s.pendingTouches) == 0 {
		return nil
	}

	batch := s.pendingTouches
	s.pendingTouches = make(map[string]time.Time)

	return batch
}

// restoreTouches puts back the times of a failed flush, keeping any newer one
// recorded since.
func (s *Store) restoreTouches(batch map[string]time.Time) {
	s.touchMu.Lock()
	defer s.touchMu.Unlock()

	for id, seen := range batch {
		if cur, ok := s.pendingTouches[id]; !ok || seen.After(cur) {
			s.pendingTouches[id] = seen
		}
	}
}

// forgetTouch drops the pending activity of a deleted user.
func (s *Store) forgetTouch(id string) {
	s.touchMu.Lock()
	delete(s.pendingTouches, id)
	s.touchMu.Unlock()
}

// SaveCleverToken stores both secrets encrypted under the active key, bound to
// userID through the AEAD additional data, replacing any previous row.
func (s *Store) SaveCleverToken(ctx context.Context, userID string, t CleverToken) error {
	_, _, err := s.SwapCleverToken(ctx, userID, t)

	return err
}

// SwapCleverToken stores t like SaveCleverToken and returns the token it
// replaced (zero when there was none), read in the same transaction: two
// concurrent sign-ins each get back a different replaced token, so the caller
// can revoke every token no row holds any more. prevErr reports a previous
// row that could not be decrypted (sealed under a retired key): it is
// replaced all the same, and left to expire at Clever Cloud.
func (s *Store) SwapCleverToken(ctx context.Context, userID string, t CleverToken) (previous CleverToken, prevErr, err error) {
	aad := []byte(userID)

	tokenCT, err := s.kr.Encrypt([]byte(t.Token), aad)
	if err != nil {
		return CleverToken{}, nil, fmt.Errorf("store: encrypt clever token: %w", err)
	}

	secretCT, err := s.kr.Encrypt([]byte(t.Secret), aad)
	if err != nil {
		return CleverToken{}, nil, fmt.Errorf("store: encrypt clever secret: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CleverToken{}, nil, fmt.Errorf("store: save clever token: begin: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	previous, prevErr, err = s.readCleverToken(ctx, tx, userID)
	if err != nil {
		return CleverToken{}, nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO clever_tokens (user_id, token_ct, secret_ct, key_id, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET
			token_ct = excluded.token_ct, secret_ct = excluded.secret_ct,
			key_id = excluded.key_id, updated_at = excluded.updated_at`,
		userID, tokenCT, secretCT, s.kr.ActiveID(), s.now().Unix()); err != nil {
		return CleverToken{}, nil, fmt.Errorf("store: save clever token: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return CleverToken{}, nil, fmt.Errorf("store: save clever token: commit: %w", err)
	}

	return previous, prevErr, nil
}

// readCleverToken returns the stored token of a user inside tx: zero when
// there is none, prevErr when the row cannot be decrypted, err on a read error.
func (s *Store) readCleverToken(ctx context.Context, tx *sql.Tx, userID string) (tok CleverToken, prevErr, err error) {
	var tokenCT, secretCT []byte

	err = tx.QueryRowContext(ctx,
		`SELECT token_ct, secret_ct FROM clever_tokens WHERE user_id = ?`, userID).Scan(&tokenCT, &secretCT)
	if errors.Is(err, sql.ErrNoRows) {
		return CleverToken{}, nil, nil
	}

	if err != nil {
		return CleverToken{}, nil, fmt.Errorf("store: load clever token: %w", err)
	}

	tok, prevErr = s.openCleverToken(userID, tokenCT, secretCT)

	return tok, prevErr, nil
}

// openCleverToken decrypts a stored token row of userID.
func (s *Store) openCleverToken(userID string, tokenCT, secretCT []byte) (CleverToken, error) {
	aad := []byte(userID)

	token, err := s.kr.Decrypt(tokenCT, aad)
	if err != nil {
		return CleverToken{}, fmt.Errorf("store: decrypt clever token: %w", err)
	}

	secret, err := s.kr.Decrypt(secretCT, aad)
	if err != nil {
		return CleverToken{}, fmt.Errorf("store: decrypt clever secret: %w", err)
	}

	return CleverToken{Token: string(token), Secret: string(secret)}, nil
}

// CleverToken returns the decrypted token and secret of a user, or ErrNotFound.
func (s *Store) CleverToken(ctx context.Context, userID string) (CleverToken, error) {
	var tokenCT, secretCT []byte

	err := s.db.QueryRowContext(ctx,
		`SELECT token_ct, secret_ct FROM clever_tokens WHERE user_id = ?`, userID).
		Scan(&tokenCT, &secretCT)
	if errors.Is(err, sql.ErrNoRows) {
		return CleverToken{}, ErrNotFound
	}

	if err != nil {
		return CleverToken{}, fmt.Errorf("store: load clever token: %w", err)
	}

	return s.openCleverToken(userID, tokenCT, secretCT)
}

// deleteUserChildren removes every row of the app's tables owned by a user,
// run before the user row itself so the foreign keys never see an orphan. The
// shared authorization server's rows go through its DeleteUserRows
// (deleteChildRows).
var deleteUserChildren = []string{
	// Items before their grants: the composite foreign key has no ON DELETE action.
	`DELETE FROM grant_items WHERE user_id = ?`,
	`DELETE FROM grants WHERE user_id = ?`,
	`DELETE FROM clever_tokens WHERE user_id = ?`,
}

// DeleteUser removes a user with their Clever Cloud token and every token the
// authorization server issued them, in one transaction. It returns
// ErrNotFound for an unknown id.
func (s *Store) DeleteUser(ctx context.Context, userID string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: delete user: begin: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	if err := s.deleteChildRows(ctx, tx, userID); err != nil {
		return err
	}

	res, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID)
	if err != nil {
		return fmt.Errorf("store: delete user: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete user: %w", err)
	}

	if n == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: delete user: commit: %w", err)
	}

	s.forgetTouch(userID)
	s.retireUser(userID)

	return nil
}

// deleteChildRows removes every row owned by userID inside tx: the app's
// (deleteUserChildren) and the authorization server's (DeleteUserRows).
func (s *Store) deleteChildRows(ctx context.Context, tx *sql.Tx, userID string) error {
	for _, query := range deleteUserChildren {
		if _, err := tx.ExecContext(ctx, query, userID); err != nil {
			return fmt.Errorf("store: delete user rows: %w", err)
		}
	}

	if err := s.auth.DeleteUserRows(ctx, tx, userID); err != nil {
		return fmt.Errorf("store: %w", err)
	}

	return nil
}

type sealedToken struct {
	userID            string
	tokenCT, secretCT []byte
}

// Rekey re-encrypts under the active key every Clever Cloud token row holding a
// ciphertext sealed by another key, and returns how many rows it rewrote.
// It runs in one transaction: a row sealed by a key missing from the keyring
// aborts the whole run.
func (s *Store) Rekey(ctx context.Context) (n int, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: rekey: begin: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	rows, err := tx.QueryContext(ctx, `SELECT user_id, token_ct, secret_ct FROM clever_tokens`)
	if err != nil {
		return 0, fmt.Errorf("store: rekey: list: %w", err)
	}
	// Rows are read fully before writing: the transaction holds the only connection.
	stale, err := s.collectStale(rows)
	if err != nil {
		return 0, err
	}

	active := s.kr.ActiveID()

	for _, row := range stale {
		aad := []byte(row.userID)

		tokenCT, err := s.reseal(row.tokenCT, aad)
		if err != nil {
			return 0, fmt.Errorf("store: rekey user %s: token: %w", row.userID, err)
		}

		secretCT, err := s.reseal(row.secretCT, aad)
		if err != nil {
			return 0, fmt.Errorf("store: rekey user %s: secret: %w", row.userID, err)
		}

		if _, err := tx.ExecContext(ctx,
			`UPDATE clever_tokens SET token_ct = ?, secret_ct = ?, key_id = ? WHERE user_id = ?`,
			tokenCT, secretCT, active, row.userID); err != nil {
			return 0, fmt.Errorf("store: rekey user %s: %w", row.userID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: rekey: commit: %w", err)
	}

	return len(stale), nil
}

func (s *Store) collectStale(rows *sql.Rows) (stale []sealedToken, err error) {
	defer func() { err = errors.Join(err, rows.Close()) }()

	active := s.kr.ActiveID()

	for rows.Next() {
		var t sealedToken
		if err := rows.Scan(&t.userID, &t.tokenCT, &t.secretCT); err != nil {
			return nil, fmt.Errorf("store: rekey: scan: %w", err)
		}

		for _, ct := range [][]byte{t.tokenCT, t.secretCT} {
			id, err := s.kr.KeyID(ct)
			if err != nil {
				return nil, fmt.Errorf("store: rekey user %s: %w", t.userID, err)
			}

			if id != active {
				stale = append(stale, t)
				break
			}
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: rekey: list: %w", err)
	}

	return stale, nil
}

// reseal decrypts ct with whichever key sealed it and encrypts it again under the active key.
func (s *Store) reseal(ct, aad []byte) ([]byte, error) {
	plaintext, err := s.kr.Decrypt(ct, aad)
	if err != nil {
		return nil, err
	}

	return s.kr.Encrypt(plaintext, aad)
}
