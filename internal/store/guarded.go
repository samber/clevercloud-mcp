package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// InactiveUsers lists users last seen strictly before the cutoff, oldest first.
func (s *Store) InactiveUsers(ctx context.Context, before time.Time) ([]User, error) {
	rows, err := s.db.QueryContext(ctx,
		// Literal column list (same order as userColumns): no string concatenation in SQL.
		`SELECT id, clever_id, created_at, last_seen_at, email FROM users WHERE last_seen_at < ? ORDER BY last_seen_at`, before.Unix())
	if err != nil {
		return nil, fmt.Errorf("store: inactive users: %w", err)
	}

	users, err := collectUsers(rows)
	if err != nil {
		return nil, fmt.Errorf("store: inactive users: %w", err)
	}

	return users, nil
}

func collectUsers(rows *sql.Rows) (users []User, err error) {
	defer func() { err = errors.Join(err, rows.Close()) }()

	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}

		users = append(users, u)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}

	return users, nil
}

// touchedSince reports whether the user has activity, not yet flushed, at or
// after cutoff.
func (s *Store) touchedSince(id string, cutoff time.Time) bool {
	s.touchMu.Lock()
	defer s.touchMu.Unlock()

	seen, ok := s.pendingTouches[id]

	return ok && !seen.Before(cutoff)
}

// DeleteUserIfInactive deletes the user like DeleteUser, but only while they
// are still last seen strictly before cutoff and their stored Clever Cloud
// token still equals *expectedToken ("" meaning no stored token), and reports
// whether it did. expectedToken is nullable: nil skips the token check, for a
// token that cannot be read (sealed under a retired key).
//
// The inactivity purge reads the user's token, then deletes: a user who signed
// in again in between (new last_seen_at, new token) must keep their account,
// and the token the caller revokes afterwards must be the one deleted here.
// The checks and the delete run in one transaction.
func (s *Store) DeleteUserIfInactive(ctx context.Context, userID string, cutoff time.Time, expectedToken *string) (deleted bool, err error) {
	return s.deleteUserIf(ctx, userID, expectedToken, func(tx *sql.Tx) (bool, error) {
		var lastSeen int64

		err := tx.QueryRowContext(ctx, `SELECT last_seen_at FROM users WHERE id = ?`, userID).Scan(&lastSeen)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("store: delete inactive user: %w", err)
		}
		// Activity still waiting in memory for FlushTouches counts as seen: the
		// purge must not delete a user who called a tool in the last minute.
		return lastSeen < cutoff.Unix() && !s.touchedSince(userID, cutoff), nil
	})
}

// DeleteUserIfNoGrants deletes the user like DeleteUser, but only while they
// hold no grant and their stored Clever Cloud token still equals *expectedToken
// (same meaning as for DeleteUserIfInactive), and reports whether it did.
// Revoking a connection deletes its grant first; a sign-in that stored a new
// grant or token in between must keep the account.
func (s *Store) DeleteUserIfNoGrants(ctx context.Context, userID string, expectedToken *string) (deleted bool, err error) {
	return s.deleteUserIf(ctx, userID, expectedToken, func(tx *sql.Tx) (bool, error) {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM grants WHERE user_id = ?`, userID).Scan(&n); err != nil {
			return false, fmt.Errorf("store: delete user without grants: count: %w", err)
		}

		return n == 0, nil
	})
}

// DeleteUserIfToken deletes the user like DeleteUser, but only while their
// stored Clever Cloud token still equals *expectedToken (same meaning as for
// DeleteUserIfInactive), and reports whether it did. An unknown user is not
// deleted and is no error. The operator's disconnect reads the token, then
// deletes: a sign-in in between must not leave its new token deleted here and
// still live at Clever Cloud.
func (s *Store) DeleteUserIfToken(ctx context.Context, userID string, expectedToken *string) (deleted bool, err error) {
	return s.deleteUserIf(ctx, userID, expectedToken, func(tx *sql.Tx) (bool, error) {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE id = ?`, userID).Scan(&n); err != nil {
			return false, fmt.Errorf("store: delete user if token: %w", err)
		}

		return n == 1, nil
	})
}

// deleteUserIf runs the guard, then the token check, then the delete of every
// row of the user, in one transaction that is rolled back unless it deleted.
func (s *Store) deleteUserIf(ctx context.Context, userID string, expectedToken *string, guard func(tx *sql.Tx) (bool, error)) (deleted bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: delete user if: begin: %w", err)
	}
	defer func() {
		if err != nil || !deleted {
			err = errors.Join(err, tx.Rollback())
		}
	}()

	ok, err := guard(tx)
	if err != nil || !ok {
		return false, err
	}

	match, err := s.tokenGuardMatches(ctx, tx, userID, expectedToken)
	if err != nil || !match {
		return false, err
	}

	if err := s.deleteChildRows(ctx, tx, userID); err != nil {
		return false, err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID); err != nil {
		return false, fmt.Errorf("store: delete user if: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: delete user if: commit: %w", err)
	}

	s.forgetTouch(userID)
	s.retireUser(userID)

	return true, nil
}

// tokenGuardMatches reports whether the stored Clever Cloud token still matches
// expectedToken: nil skips the check, "" requires no stored token, any other
// value must equal the stored access token.
func (s *Store) tokenGuardMatches(ctx context.Context, tx *sql.Tx, userID string, expectedToken *string) (bool, error) {
	if expectedToken == nil {
		return true, nil
	}

	var tokenCT []byte

	err := tx.QueryRowContext(ctx, `SELECT token_ct FROM clever_tokens WHERE user_id = ?`, userID).Scan(&tokenCT)
	if errors.Is(err, sql.ErrNoRows) {
		return *expectedToken == "", nil
	}

	if err != nil {
		return false, fmt.Errorf("store: load clever token: %w", err)
	}

	current, err := s.kr.Decrypt(tokenCT, []byte(userID))
	if err != nil {
		return false, fmt.Errorf("store: decrypt clever token: %w", err)
	}

	return subtle.ConstantTimeCompare(current, []byte(*expectedToken)) == 1, nil
}
