package store

import (
	"context"
	"testing"
	"time"
)

func TestCensus(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s := openTemp(t)
	now := time.Unix(1_800_000_000, 0)

	empty, err := s.Census(ctx, now)
	if err != nil {
		t.Fatalf("Census: %v", err)
	}

	if empty != (Census{}) {
		t.Errorf("empty database: %+v, want zero", empty)
	}

	// Users seen exactly at each window's edge and one second beyond it.
	seen := map[string]time.Time{
		"u-hour":     now.Add(-activeHourWindow),
		"u-day":      now.Add(-activeHourWindow - time.Second),
		"u-day-edge": now.Add(-activeDayWindow),
		"u-old":      now.Add(-activeDayWindow - time.Second),
	}

	for clever, at := range seen {
		u, err := s.UpsertUser(ctx, clever, "")
		if err != nil {
			t.Fatalf("UpsertUser: %v", err)
		}

		if _, err := s.db.ExecContext(ctx, `UPDATE users SET last_seen_at = ? WHERE id = ?`, at.Unix(), u.ID); err != nil {
			t.Fatal(err)
		}
	}

	for id, source := range map[string]string{"c-cimd-1": "cimd", "c-cimd-2": "cimd", "c-dcr": "dcr"} {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO auth_clients (id, source, name, redirect_uris, token_endpoint_auth_method, signing_alg, jwks_uri, created_at)
			 VALUES (?, ?, 'c', '[]', 'none', '', '', ?)`, id, source, now.Unix()); err != nil {
			t.Fatalf("insert client: %v", err)
		}
	}

	uid := newGrantUser(t, s, "u-grants")

	for _, client := range []string{"c1", "c2"} {
		if err := s.SaveGrant(ctx, sampleGrant(uid, client)); err != nil {
			t.Fatal(err)
		}
	}

	// newGrantUser's own user was seen at the real clock, far from now: it is
	// counted in Users only.
	got, err := s.Census(ctx, now)
	if err != nil {
		t.Fatalf("Census: %v", err)
	}

	want := Census{Users: 5, ClientsCIMD: 2, ClientsDCR: 1, Connections: 2, ActiveHour: 1, ActiveDay: 3}
	if got != want {
		t.Errorf("Census = %+v, want %+v", got, want)
	}
}
