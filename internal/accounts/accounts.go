// Package accounts ends a user's connection to the server: it deletes their
// rows, then revokes their Clever Cloud token. The inactivity purge of
// internal/jobs does the same; the operator's disconnect command and a
// dashboard revoking a user's last connected client go through this package.
//
// Deleting before revoking means a refusal or a crash at Clever Cloud never
// leaves the user's data behind, and the token revoked is exactly the one
// deleted.
package accounts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	// reasonLastClient and reasonCLI are the "user disconnected" log reasons.
	reasonLastClient = "last_client_revoked"
	reasonCLI        = "cli"

	// disconnectAttempts bounds Disconnect's read-then-delete: one retry covers
	// a sign-in landing in between; a user signing in continuously is told so.
	disconnectAttempts = 2
)

// errTokenChanged reports that the user's token changed under every attempt
// of Disconnect, or the user was deleted meanwhile.
var errTokenChanged = errors.New("the user's Clever Cloud token changed during the disconnect, or the user is gone; run it again")

// Revoker revokes a Clever Cloud access token with the credentials that sign
// the call; *clever.Client implements it.
type Revoker interface {
	RevokeToken(ctx context.Context, cred clever.Credentials, token string) error
}

// Service deletes users and revokes their tokens.
type Service struct {
	st   *store.Store
	auth *mcpauth.Store
	rv   Revoker
	log  *slog.Logger

	// afterReadToken runs between Disconnect's token read and its guarded
	// delete (nullable: nil outside tests, which use it to land a sign-in there).
	afterReadToken func()
}

// New returns a Service. auth is the authorization server's store on the same
// database as st. A nil log selects slog.Default.
func New(st *store.Store, auth *mcpauth.Store, rv Revoker, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}

	return &Service{st: st, auth: auth, rv: rv, log: log}
}

// Outcome is what Disconnect did.
type Outcome struct {
	// User is the user that was deleted.
	User store.User
	// HadToken is false when the user had no stored Clever Cloud token, so
	// nothing was revoked.
	HadToken bool
	// TokenUnreadable reports a stored token that could not be decrypted (sealed
	// under a key the keyring no longer holds): it was deleted unrevoked.
	TokenUnreadable bool
	// TokenRevoked reports that Clever Cloud accepted the revoke.
	TokenRevoked bool
	// RevokeErr is why the revoke failed (nullable: nil when it succeeded or
	// had nothing to revoke). Its text holds no credential: clever.Error
	// carries a kind and a status only.
	RevokeErr error
}

// RevokeClient revokes one connection of a user: the tokens the authorization
// server issued to the client, then the grant. When that was the user's last
// grant, it deletes the user too and revokes their Clever Cloud token, and
// reports true. A sign-in that stored a new grant or token meanwhile keeps the
// user. Revoking a client the user never connected deletes nothing and is no
// error. A refusal by Clever Cloud is logged, not returned: the connection is
// revoked on this server either way.
//
// The tokens and the grant go in two steps, not one transaction: mcpauth's
// RevokeUserClient takes no caller transaction, and an app transaction never
// spans a call into it. The order makes the gap harmless: tokens go first, so
// a crash between the steps leaves a grant no token can reach, and a client
// that returns always selects again, which replaces the grant. Such a grant
// is removed with its client by the orphan sweep (Store.DeleteOrphanGrants)
// when the client is purged, or with the user.
func (s *Service) RevokeClient(ctx context.Context, userID, clientID string) (userDeleted bool, err error) {
	if err := s.auth.RevokeUserClient(ctx, userID, clientID); err != nil {
		return false, fmt.Errorf("accounts: revoke client tokens: %w", err)
	}

	remaining, err := s.st.DeleteGrant(ctx, userID, clientID)
	if err != nil {
		return false, fmt.Errorf("accounts: revoke client grant: %w", err)
	}

	if remaining > 0 {
		return false, nil
	}

	tok, expected, err := s.readToken(ctx, userID)
	if err != nil {
		return false, err
	}

	deleted, err := s.st.DeleteUserIfNoGrants(ctx, userID, expected)
	if err != nil {
		return false, fmt.Errorf("accounts: delete user: %w", err)
	}

	if !deleted {
		return false, nil
	}

	s.log.InfoContext(ctx, "user disconnected", slog.String("user_id", userID), slog.String("reason", reasonLastClient))

	if revokeErr := s.revoke(ctx, tok); revokeErr != nil {
		s.log.WarnContext(ctx, "accounts: clever cloud revoke failed after deleting the user",
			slog.String("user_id", userID), clever.ErrorAttr(revokeErr))
	}

	return true, nil
}

// Disconnect deletes the user with the given Clever Cloud user id, with every
// row about them, then revokes their stored token at Clever Cloud. It returns
// store.ErrNotFound, wrapped with the id, for an unknown user. A refused
// revoke does not undo the delete: Outcome.RevokeErr carries it.
func (s *Service) Disconnect(ctx context.Context, cleverID string) (Outcome, error) {
	u, err := s.st.UserByCleverID(ctx, cleverID)
	if err != nil {
		return Outcome{}, fmt.Errorf("accounts: no user with Clever Cloud id %q: %w", cleverID, err)
	}

	var (
		tok      store.CleverToken
		expected *string
		deleted  bool
	)

	// The delete is guarded by the token read: a sign-in storing a new token in
	// between would otherwise see it deleted here and left live at Clever
	// Cloud. On a mismatch the token is read again, once.
	for range disconnectAttempts {
		tok, expected, err = s.readToken(ctx, u.ID)
		if err != nil {
			return Outcome{}, err
		}

		if s.afterReadToken != nil {
			s.afterReadToken()
		}

		deleted, err = s.st.DeleteUserIfToken(ctx, u.ID, expected)
		if err != nil {
			return Outcome{}, fmt.Errorf("accounts: delete user %q: %w", cleverID, err)
		}

		if deleted {
			break
		}
	}

	if !deleted {
		return Outcome{}, fmt.Errorf("accounts: delete user %q: %w", cleverID, errTokenChanged)
	}

	s.log.InfoContext(ctx, "user disconnected", slog.String("user_id", u.ID), slog.String("reason", reasonCLI))

	out := Outcome{User: u, HadToken: expected != nil && *expected != "", TokenUnreadable: expected == nil}
	if !out.HadToken {
		return out, nil
	}

	if out.RevokeErr = s.revoke(ctx, tok); out.RevokeErr == nil {
		out.TokenRevoked = true
	}

	return out, nil
}

// readToken loads the user's stored token. expected is the guard value for the
// delete that follows: the token read, "" for a user with none, nil for a token
// that cannot be decrypted (sealed under a retired key), which the delete then
// removes without revoking.
func (s *Service) readToken(ctx context.Context, userID string) (tok store.CleverToken, expected *string, err error) {
	none := ""

	tok, err = s.st.CleverToken(ctx, userID)

	switch {
	case errors.Is(err, store.ErrNotFound):
		return store.CleverToken{}, &none, nil
	case err != nil:
		s.log.WarnContext(ctx, "accounts: read clever token, deleting user without revoking",
			slog.String("user_id", userID), slog.Any("error", err))

		return store.CleverToken{}, nil, nil
	default:
		return tok, &tok.Token, nil
	}
}

// revoke revokes tok at Clever Cloud; a zero token is nothing to revoke.
func (s *Service) revoke(ctx context.Context, tok store.CleverToken) error {
	if tok.Token == "" {
		return nil
	}

	return s.rv.RevokeToken(ctx, clever.Credentials{Token: tok.Token, Secret: tok.Secret}, tok.Token)
}
