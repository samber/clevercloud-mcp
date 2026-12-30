package jitter_test

import (
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/jitter"
)

func TestUnder_StaysInRange(t *testing.T) {
	t.Parallel()

	const limit = 50 * time.Millisecond

	for range 1000 {
		if got := jitter.Under(limit); got < 0 || got >= limit {
			t.Fatalf("Under(%v) = %v, want [0, %v)", limit, got, limit)
		}
	}
}

func TestUnder_SpreadsValues(t *testing.T) {
	t.Parallel()

	seen := map[time.Duration]bool{}
	for range 200 {
		seen[jitter.Under(time.Second)] = true
	}

	if len(seen) < 100 {
		t.Errorf("only %d distinct values out of 200 draws", len(seen))
	}
}

func TestUnder_NoRange(t *testing.T) {
	t.Parallel()

	for _, limit := range []time.Duration{0, -time.Second} {
		if got := jitter.Under(limit); got != 0 {
			t.Errorf("Under(%v) = %v, want 0", limit, got)
		}
	}
}
