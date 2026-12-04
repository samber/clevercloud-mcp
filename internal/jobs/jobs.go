// Package jobs runs the background cleanup: hourly removal of the
// authorization server's expired rows (tokens, sign-ins in progress, client
// assertion ids) and a daily purge of inactive users (user rows deleted
// first, then the Clever Cloud token revoked) and unused clients. It also
// flushes the batched last_seen_at updates every minute.
package jobs

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	// cleanupInterval is the spec's hourly sweep of expired rows (§10).
	cleanupInterval = time.Hour
	// purgeInterval is the daily purge of inactive users and unused clients.
	purgeInterval = 24 * time.Hour
	// touchFlushInterval is how often accumulated last_seen_at updates reach the
	// database: one transaction a minute whatever the traffic. The inactivity
	// purge counts in days, and DeleteUserIfInactive also reads the updates not
	// yet flushed, so the lag never purges a user who is active now.
	touchFlushInterval = time.Minute
	// inactivityWindow is the 180-day limit after which an unused user or client
	// is purged; it matches the refresh token lifetime, so a purged user holds
	// no live grant.
	inactivityWindow = 180 * 24 * time.Hour
	// neverUsedClientWindow purges clients that never obtained a token after a
	// day: anyone can create them without authenticating (DCR, CIMD lookups),
	// and a real client finishes its first sign-in within minutes.
	neverUsedClientWindow = 24 * time.Hour
	// RevokeTimeout bounds the revoke of a purged user's token. It runs on a
	// context cut from the caller's cancellation, so a purge that is running when
	// the stop begins still revokes what it deleted; the bound keeps it inside
	// the stop's reserve (cmd/clevercloud-mcp shutdownReserve, 5 s).
	RevokeTimeout = 5 * time.Second
	// reasonInactive is the "user disconnected" log reason of the inactivity purge.
	reasonInactive = "inactive"
)

// Revoker revokes a Clever Cloud access token with the credentials that sign
// the call; *clever.Client implements it.
type Revoker interface {
	RevokeToken(ctx context.Context, cred clever.Credentials, token string) error
}

// AuthRows is the cleanup of the shared authorization server's tables;
// *mcpauth.Store implements it.
type AuthRows interface {
	DeleteExpired(ctx context.Context, now time.Time) (int, error)
	PurgeUnusedClients(ctx context.Context, usedBefore, neverUsedBefore time.Time) (int, error)
}

// Run performs the cleanup and the purge once, then every job on its
// interval, until ctx is done. The first pass runs at start so frequent
// restarts never skip the daily purge. The last_seen_at flush has no first
// pass: nothing is pending at start. It shares this goroutine with the purge,
// so a flush and a purge never overlap. now is the clock; time.Now in
// production.
func Run(ctx context.Context, st *store.Store, auth AuthRows, rv Revoker, now func() time.Time) {
	cleanup(ctx, auth, now)
	purge(ctx, st, auth, rv, now)

	flush := time.NewTicker(touchFlushInterval)
	defer flush.Stop()

	hourly := time.NewTicker(cleanupInterval)
	defer hourly.Stop()

	daily := time.NewTicker(purgeInterval)
	defer daily.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-flush.C:
			flushTouches(ctx, st)
		case <-hourly.C:
			cleanup(ctx, auth, now)
		case <-daily.C:
			purge(ctx, st, auth, rv, now)
		}
	}
}

// flushTouches writes the pending last_seen_at updates. A failure keeps them
// pending for the next tick and for the flush in Store.Close.
func flushTouches(ctx context.Context, st *store.Store) {
	if err := st.FlushTouches(ctx); err != nil {
		logError(ctx, "jobs: flush last seen", err)
	}
}

// cleanup deletes the authorization server's expired tokens, sign-ins in
// progress and client assertion ids.
func cleanup(ctx context.Context, auth AuthRows, now func() time.Time) {
	n, err := auth.DeleteExpired(ctx, now())
	if err != nil {
		logError(ctx, "jobs: delete expired rows", err)
		return
	}

	slog.DebugContext(ctx, "jobs: deleted expired rows", slog.Int("count", n))
}

// purge deletes users and clients unused for inactivityWindow.
func purge(ctx context.Context, st *store.Store, auth AuthRows, rv Revoker, now func() time.Time) {
	cutoff := now().Add(-inactivityWindow)

	users, err := st.InactiveUsers(ctx, cutoff)
	if err != nil {
		logError(ctx, "jobs: list inactive users", err)
	}

	for _, u := range users {
		if ctx.Err() != nil {
			return
		}

		purgeUser(ctx, st, rv, u.ID, cutoff)
	}

	n, err := auth.PurgeUnusedClients(ctx, cutoff, now().Add(-neverUsedClientWindow))
	if err != nil {
		logError(ctx, "jobs: purge unused clients", err)
	}

	if n > 0 {
		slog.InfoContext(ctx, "jobs: purged unused clients", slog.Int("count", n))
	}

	// The client purge is the authorization server's own transaction, which the
	// app's store cannot join: the grants of the clients it deleted go in a
	// sweep that follows at once. It also removes what an earlier failed pass left.
	swept, err := st.DeleteOrphanGrants(ctx)
	if err != nil {
		logError(ctx, "jobs: delete grants of purged clients", err)
		return
	}

	if swept > 0 {
		slog.InfoContext(ctx, "jobs: deleted grants of purged clients", slog.Int("count", swept))
	}
}

// purgeUser deletes an inactive user, then revokes the Clever Cloud token read
// just before. The delete is guarded: a user who signed in again since
// InactiveUsers ran (newer last_seen_at, or a new token) is kept, and their
// token is not revoked. Revoking after the delete means the token revoked is
// exactly the one deleted, and a refusal or a crash at Clever Cloud never
// leaves a user the purge skipped. A token that cannot be read (sealed under a
// retired key) is not revoked and does not block the purge: the local data
// must go regardless. A failed revoke only warns, for the same reason; the
// user can still revoke the application in the Clever Cloud console.
func purgeUser(ctx context.Context, st *store.Store, rv Revoker, userID string, cutoff time.Time) {
	stored := ""
	// expected is nullable: nil deletes without comparing the stored token.
	expected := &stored

	tok, err := st.CleverToken(ctx, userID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		slog.WarnContext(ctx, "jobs: read clever token, deleting user without revoking",
			slog.String("user_id", userID), slog.Any("error", err))

		expected = nil
	default:
		stored = tok.Token
	}

	deleted, err := st.DeleteUserIfInactive(ctx, userID, cutoff, expected)
	if err != nil {
		logError(ctx, "jobs: delete inactive user", err, slog.String("user_id", userID))
		return
	}

	if !deleted {
		slog.InfoContext(ctx, "jobs: user active again, not purged", slog.String("user_id", userID))
		return
	}

	slog.InfoContext(ctx, "user disconnected", slog.String("user_id", userID), slog.String("reason", reasonInactive))

	if stored == "" {
		return
	}

	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RevokeTimeout)
	defer cancel()

	if err := rv.RevokeToken(revokeCtx, clever.Credentials{Token: tok.Token, Secret: tok.Secret}, tok.Token); err != nil {
		slog.WarnContext(ctx, "jobs: clever cloud revoke failed after deleting the user",
			slog.String("user_id", userID), clever.ErrorAttr(err))
	}
}

// logError logs a job failure, except the expected one when shutdown
// cancels a job mid-flight.
func logError(ctx context.Context, msg string, err error, attrs ...any) {
	if ctx.Err() != nil {
		return
	}

	slog.ErrorContext(ctx, msg, append(attrs, slog.Any("error", err))...)
}
