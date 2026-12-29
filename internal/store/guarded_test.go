package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/mcpauth"
)

const (
	// guardedToken is the stored Clever Cloud token the guards compare.
	guardedToken = "token-1"
	// guardedWindow is the inactivity limit the tests apply.
	guardedWindow = 180 * 24 * time.Hour
	// guardedAgo is how long the inactive user has been away: past the window.
	guardedAgo = guardedWindow + time.Hour
)

// guardedFixture is a store whose clock the test moves, one user with a token.
type guardedFixture struct {
	*touchFixture
	user  User
	token string
}

func newGuardedFixture(t *testing.T) *guardedFixture {
	t.Helper()

	f := &guardedFixture{touchFixture: newTouchFixture(t), token: guardedToken}

	u, err := f.s.UpsertUser(context.Background(), "user_guarded", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	f.user = u

	if err := f.s.SaveCleverToken(context.Background(), u.ID, CleverToken{Token: f.token, Secret: "secret-1"}); err != nil {
		t.Fatalf("SaveCleverToken: %v", err)
	}

	return f
}

// cutoff is the inactivity cutoff at the current time of the fixture.
func (f *guardedFixture) cutoff() time.Time { return f.now.Add(-guardedWindow) }

// userExists reports whether the fixture's user row is still there.
func (f *guardedFixture) userExists(t *testing.T) bool {
	t.Helper()

	_, err := f.s.UserByCleverID(context.Background(), f.user.CleverID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		t.Fatalf("UserByCleverID: %v", err)
	}

	return err == nil
}

func TestInactiveUsers_ListsOnlyUsersBeforeTheCutoff(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newGuardedFixture(t)

	f.at(guardedAgo)

	fresh, err := f.s.UpsertUser(ctx, "user_fresh", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	got, err := f.s.InactiveUsers(ctx, f.cutoff())
	if err != nil {
		t.Fatalf("InactiveUsers: %v", err)
	}

	if len(got) != 1 || got[0].ID != f.user.ID {
		t.Fatalf("inactive = %+v, want only %s and not %s", got, f.user.ID, fresh.ID)
	}
}

func TestDeleteUserIfInactive_DeletesWithEveryRow(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newGuardedFixture(t)

	grantAuthToken(t, f.s, f.user.ID)

	if err := f.s.SaveGrant(ctx, sampleGrant(f.user.ID, "c1")); err != nil {
		t.Fatalf("SaveGrant: %v", err)
	}

	f.at(guardedAgo)

	deleted, err := f.s.DeleteUserIfInactive(ctx, f.user.ID, f.cutoff(), new(f.token))
	if err != nil || !deleted {
		t.Fatalf("DeleteUserIfInactive = %v, %v; want deleted", deleted, err)
	}

	if f.userExists(t) {
		t.Error("user row left")
	}

	if n := authTokenCount(t, f.s, f.user.ID); n != 0 {
		t.Errorf("auth_tokens left = %d", n)
	}

	if g, items := grantRowCounts(t, f.s); g != 0 || items != 0 {
		t.Errorf("grant rows left = %d / %d", g, items)
	}

	if _, err := f.s.CleverToken(ctx, f.user.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("token err = %v, want ErrNotFound", err)
	}
}

// TestDeleteUserIfInactive_KeepsWhoReturned covers the reconnect race: the
// purge listed the user as inactive, then they signed in again.
func TestDeleteUserIfInactive_KeepsWhoReturned(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newGuardedFixture(t)

	f.at(guardedAgo)

	// The sign-in marks the user seen now and stores a new token.
	if _, err := f.s.UpsertUser(ctx, f.user.CleverID, ""); err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	deleted, err := f.s.DeleteUserIfInactive(ctx, f.user.ID, f.cutoff(), new(f.token))
	if err != nil || deleted {
		t.Fatalf("returned user: deleted = %v, err = %v; want kept", deleted, err)
	}

	if !f.userExists(t) {
		t.Error("returned user was deleted")
	}
}

func TestDeleteUserIfInactive_KeepsUserWithPendingTouch(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newGuardedFixture(t)

	f.at(guardedAgo)

	// A tool call a few seconds ago: still in memory, not yet flushed.
	if err := f.s.TouchUser(ctx, f.user.ID); err != nil {
		t.Fatalf("TouchUser: %v", err)
	}

	deleted, err := f.s.DeleteUserIfInactive(ctx, f.user.ID, f.cutoff(), new(f.token))
	if err != nil || deleted {
		t.Fatalf("touched user: deleted = %v, err = %v; want kept", deleted, err)
	}
}

func TestDeleteUserIfInactive_TokenGuard(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		expected *string
		want     bool
	}{
		"same token deletes":              {new(guardedToken), true},
		"another token keeps":             {new("token-2"), false},
		"expecting no token keeps":        {new(""), false},
		"unreadable token skips the test": {nil, true},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newGuardedFixture(t)
			f.at(guardedAgo)

			deleted, err := f.s.DeleteUserIfInactive(context.Background(), f.user.ID, f.cutoff(), c.expected)
			if err != nil || deleted != c.want {
				t.Fatalf("deleted = %v, err = %v; want %v", deleted, err, c.want)
			}

			if f.userExists(t) == c.want {
				t.Errorf("user exists = %v after deleted = %v", !c.want, c.want)
			}
		})
	}
}

func TestDeleteUserIfInactive_UserWithoutTokenNeedsEmptyExpectation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := newTouchFixture(t)

	u, err := s.s.UpsertUser(ctx, "user_no_token", "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	s.at(guardedAgo)

	cutoff := s.now.Add(-guardedWindow)

	if deleted, err := s.s.DeleteUserIfInactive(ctx, u.ID, cutoff, new("token-2")); err != nil || deleted {
		t.Fatalf("with a token expected: deleted = %v, err = %v; want kept", deleted, err)
	}

	if deleted, err := s.s.DeleteUserIfInactive(ctx, u.ID, cutoff, new("")); err != nil || !deleted {
		t.Fatalf("with no token expected: deleted = %v, err = %v; want deleted", deleted, err)
	}
}

func TestDeleteUserIfInactive_UnknownUserIsNotAnError(t *testing.T) {
	t.Parallel()

	f := newGuardedFixture(t)

	deleted, err := f.s.DeleteUserIfInactive(context.Background(), "missing", f.cutoff(), nil)
	if err != nil || deleted {
		t.Fatalf("deleted = %v, err = %v; want false, nil", deleted, err)
	}
}

func TestDeleteUserIfNoGrants(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("deletes a user with no grant, with every row", func(t *testing.T) {
		t.Parallel()

		f := newGuardedFixture(t)
		grantAuthToken(t, f.s, f.user.ID)

		deleted, err := f.s.DeleteUserIfNoGrants(ctx, f.user.ID, new(f.token))
		if err != nil || !deleted {
			t.Fatalf("deleted = %v, err = %v; want deleted", deleted, err)
		}

		if f.userExists(t) || authTokenCount(t, f.s, f.user.ID) != 0 {
			t.Error("rows left after the delete")
		}
	})

	t.Run("keeps a user who holds another grant", func(t *testing.T) {
		t.Parallel()

		f := newGuardedFixture(t)

		if err := f.s.SaveGrant(ctx, sampleGrant(f.user.ID, "c2")); err != nil {
			t.Fatalf("SaveGrant: %v", err)
		}

		deleted, err := f.s.DeleteUserIfNoGrants(ctx, f.user.ID, new(f.token))
		if err != nil || deleted {
			t.Fatalf("deleted = %v, err = %v; want kept", deleted, err)
		}

		if _, err := f.s.CleverToken(ctx, f.user.ID); err != nil {
			t.Errorf("token of the kept user: %v", err)
		}
	})

	t.Run("keeps a user whose token was replaced by a new sign-in", func(t *testing.T) {
		t.Parallel()

		f := newGuardedFixture(t)

		if err := f.s.SaveCleverToken(ctx, f.user.ID, CleverToken{Token: "token-2", Secret: "secret-2"}); err != nil {
			t.Fatalf("SaveCleverToken: %v", err)
		}

		deleted, err := f.s.DeleteUserIfNoGrants(ctx, f.user.ID, new(f.token))
		if err != nil || deleted {
			t.Fatalf("deleted = %v, err = %v; want kept", deleted, err)
		}
	})
}

// TestDeleteOrphanGrants: the grants of a client that no longer exists go, with
// their items; the grants of a live client stay, and so do those of a client
// re-created under the same id before the sweep (its next sign-in replaces them).
func TestDeleteOrphanGrants(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newGuardedFixture(t)
	auth := f.s.AuthStore(nil)

	for _, id := range []string{"c-live", "c-recreated"} {
		if err := auth.SaveClient(ctx, &mcpauth.Client{
			ID: id, Source: mcpauth.ClientSourceDCR, Name: id, RedirectURIs: []string{"https://app.example.com/cb"},
		}); err != nil {
			t.Fatalf("SaveClient: %v", err)
		}
	}

	for _, c := range []string{"c-live", "c-recreated", "c-gone"} {
		if err := f.s.SaveGrant(ctx, sampleGrant(f.user.ID, c)); err != nil {
			t.Fatalf("SaveGrant: %v", err)
		}
	}

	n, err := f.s.DeleteOrphanGrants(ctx)
	if err != nil || n != 1 {
		t.Fatalf("DeleteOrphanGrants = %d, %v; want 1 (only c-gone)", n, err)
	}

	for c, want := range map[string]bool{"c-live": true, "c-recreated": true, "c-gone": false} {
		if _, err := f.s.GrantFor(ctx, f.user.ID, c); (err == nil) != want {
			t.Errorf("grant of %s present = %v, want %v (err %v)", c, err == nil, want, err)
		}
	}

	// Items go with their grant: the composite foreign key would refuse an orphan.
	if g, items := grantRowCounts(t, f.s); g != 2 || items != 2*len(sampleGrant("", "").Orgs)+2*len(sampleGrant("", "").Apps)+2*len(sampleGrant("", "").Addons) {
		t.Errorf("rows left = %d grants, %d items", g, items)
	}

	if n, err := f.s.DeleteOrphanGrants(ctx); err != nil || n != 0 {
		t.Errorf("second sweep = %d, %v; want 0", n, err)
	}
}
