package store

import (
	"context"
	"testing"
	"time"
)

// testEmail is the normalised address the label tests expect.
const testEmail = "ada@example.com"

func TestUserLabel_FollowsSignInAndDeletion(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)

	if _, ok := s.UserLabel("nobody"); ok {
		t.Fatal("unknown id has a label")
	}

	u, err := s.UpsertUser(ctx, "sub-1", " Ada@Example.COM ")
	if err != nil {
		t.Fatal(err)
	}

	if got, ok := s.UserLabel(u.ID); !ok || got != testEmail {
		t.Fatalf("label = %q, %v", got, ok)
	}

	now := time.Now()
	s.now = func() time.Time { return now }

	if err := s.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}

	if _, ok := s.UserLabel(u.ID); !ok {
		t.Fatal("label gone at once: the disconnect log line would lose it")
	}

	now = now.Add(labelGrace + time.Second)

	if _, err := s.UpsertUser(ctx, "sub-2", "b@example.com"); err != nil {
		t.Fatal(err)
	}

	if _, ok := s.UserLabel(u.ID); ok {
		t.Fatal("label of a deleted user kept past the grace period")
	}
}

func TestUserLabel_LoadedAtOpen(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)

	u, err := s.UpsertUser(ctx, "sub-1", testEmail)
	if err != nil {
		t.Fatal(err)
	}

	s.labels = userLabels{m: map[string]labelEntry{}}

	if err := s.loadLabels(ctx); err != nil {
		t.Fatal(err)
	}

	if got, _ := s.UserLabel(u.ID); got != testEmail {
		t.Fatalf("label = %q", got)
	}
}

func TestUserLabel_FallsBackToCleverID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)

	u, err := s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatal(err)
	}

	if got, ok := s.UserLabel(u.ID); !ok || got != "user_1001" {
		t.Fatalf("label = %q, %v; want the Clever Cloud id while no e-mail is known", got, ok)
	}

	if _, err := s.UpsertUser(ctx, "user_1001", "Ada@Example.com"); err != nil {
		t.Fatal(err)
	}

	if got, _ := s.UserLabel(u.ID); got != testEmail {
		t.Fatalf("label = %q after the e-mail is known", got)
	}

	// A later sign-in that brings no address keeps the one stored.
	again, err := s.UpsertUser(ctx, "user_1001", "")
	if err != nil {
		t.Fatal(err)
	}

	if again.Email != testEmail {
		t.Fatalf("e-mail = %q, want it kept", again.Email)
	}
}
