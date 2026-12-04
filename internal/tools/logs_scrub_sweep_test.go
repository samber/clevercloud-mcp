package tools

import (
	"sync/atomic"
	"testing"
	"time"
)

// documentedScrubStay is the longest stay of a scrub value in memory that the
// privacy policy, docs/security.md and docs/self-hosting.md promise.
const documentedScrubStay = 30 * time.Second

// An unread entry expires after envScrubTTL and the sweeper drops it within
// scrubSweepInterval: together they must fit the documented bound.
func TestScrubCache_StayFitsTheDocumentedBound(t *testing.T) {
	t.Parallel()

	if stay := envScrubTTL + scrubSweepInterval; stay > documentedScrubStay {
		t.Fatalf("an unread entry can stay %v, the docs promise %v at most", stay, documentedScrubStay)
	}
}

// The server's sweeper alone drops an expired entry nobody reads again: no
// get or put runs after the clock passes the TTL.
func TestServerRun_SweepsExpiredEntries(t *testing.T) {
	t.Parallel()

	s := newServer(offlineDeps(), nil)

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	var offset atomic.Int64

	s.scrub.now = func() time.Time { return start.Add(time.Duration(offset.Load())) }
	s.scrub.put(scrubKey{user: "u1", org: orgA, id: appOne}, []string{"s3cr3t-unread"})

	offset.Store(int64(envScrubTTL))

	go s.Run(t.Context())

	// A few ticks of margin: the check fails only if no tick ever sweeps.
	deadline := time.Now().Add(5 * scrubSweepInterval)

	for time.Now().Before(deadline) {
		s.scrub.mu.Lock()
		n := len(s.scrub.entries)
		s.scrub.mu.Unlock()

		if n == 0 {
			return
		}

		time.Sleep(scrubSweepInterval / 10)
	}

	t.Fatalf("the sweeper left an expired entry after %v", 5*scrubSweepInterval)
}
