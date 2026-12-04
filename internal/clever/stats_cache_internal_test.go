package clever

import (
	"testing"
	"time"
)

// A stats token read at or after its expiry is dropped from memory by that
// read, not only by the next put.
func TestStatsTokenCache_ExpiredGetDeletes(t *testing.T) {
	t.Parallel()

	c := newStatsTokenCache()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	k := statsTokenKey{user: "u1", org: "orga_1", resource: "app_1"}

	c.put(k, statsTokenEntry{token: "stats-token-1", expires: now.Add(time.Minute)}, now)

	if tok, ok := c.get(k, now.Add(time.Minute-time.Nanosecond)); !ok || tok != "stats-token-1" {
		t.Fatalf("live token = %q, %t; want it served", tok, ok)
	}

	if _, ok := c.get(k, now.Add(time.Minute)); ok {
		t.Fatal("token served at its expiry")
	}

	c.mu.Lock()
	n := len(c.entries)
	c.mu.Unlock()

	if n != 0 {
		t.Fatalf("%d entries after reading an expired token, want 0", n)
	}
}
