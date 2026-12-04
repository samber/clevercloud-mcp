package clever_test

import (
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// statsFixture is one shared Client (one token cache) and one user, so two
// connections of that user with different grants share the cache.
func statsFixture(t *testing.T, now func() time.Time) (*clever.Client, clever.Credentials, *clevertest.Server) {
	t.Helper()

	srv := clevertest.New(t)
	cred := srv.AddUser(testUser, []clevertest.Org{
		{ID: orgA, Name: "A", Apps: []clevertest.App{{ID: appOne, Name: "site"}, {ID: appTwo, Name: "api"}}},
	})
	c := clever.New(clever.Config{BaseURL: srv.URL(), MetricsURL: srv.MetricsURL(), Consumer: srv.Consumer(), Log: slog.New(slog.DiscardHandler), Now: now})

	return c, cred, srv
}

// A token minted for one connection never serves another connection of the
// same user whose grant omits the resource or switches metrics off: the
// grant is checked before the cache, even when the token step is reached
// directly.
func TestStatsToken_CacheHitStillChecksTheGrant(t *testing.T) {
	t.Parallel()

	c, cred, srv := statsFixture(t, nil)

	wide := metricsGrant()
	if _, err := c.For(cred, wide).Metrics(t.Context(), orgA, appOne, clever.MetricCPU, time.Hour); err != nil {
		t.Fatal(err)
	}

	narrow := metricsGrant()
	narrow.ClientID = "client_2"
	narrow.ResourceMode, narrow.Apps = grants.ModeOnly, []string{appTwo}

	off := metricsGrant()
	off.ClientID = "client_3"
	off.MetricsEnabled = false

	for name, tc := range map[string]struct {
		g    grants.Grant
		want error
	}{
		"selection without the app": {narrow, grants.ErrResourceNotGranted},
		"metrics off":               {off, grants.ErrMetricsDisabled},
	} {
		before := len(srv.Requests())
		u := c.For(cred, tc.g)

		if _, err := u.Metrics(t.Context(), orgA, appOne, clever.MetricCPU, time.Hour); !errors.Is(err, tc.want) {
			t.Errorf("%s: Metrics err = %v, want %v", name, err, tc.want)
		}

		if _, err := u.StatsToken(t.Context(), orgA, grants.KindApp, appOne); !errors.Is(err, tc.want) {
			t.Errorf("%s: StatsToken err = %v, want %v", name, err, tc.want)
		}

		if n := len(srv.Requests()) - before; n != 0 {
			t.Errorf("%s: %d request(s) sent (mint or PromQL)", name, n)
		}
	}
}

// A cached token lives minutes, not until its upstream expiry: a user who
// removed the consumer at Clever Cloud stops getting metrics soon.
func TestStatsToken_CacheLifetimeIsMinutes(t *testing.T) {
	t.Parallel()

	var now atomicTime

	now.set(time.Now())

	c, cred, srv := statsFixture(t, now.get)
	u := c.For(cred, metricsGrant())

	if _, err := u.Metrics(t.Context(), orgA, appOne, clever.MetricCPU, time.Hour); err != nil {
		t.Fatal(err)
	}

	now.set(now.get().Add(clever.StatsTokenCacheTTL - time.Second))

	if _, err := u.Metrics(t.Context(), orgA, appOne, clever.MetricCPU, time.Hour); err != nil {
		t.Fatal(err)
	}

	if n := countOps(srv, "stats_token"); n != 1 {
		t.Fatalf("%d mints within the cache lifetime, want 1", n)
	}

	now.set(now.get().Add(2 * time.Second))

	if _, err := u.Metrics(t.Context(), orgA, appOne, clever.MetricCPU, time.Hour); err != nil {
		t.Fatal(err)
	}

	if n := countOps(srv, "stats_token"); n != 2 {
		t.Fatalf("%d mints after the cache lifetime, want 2", n)
	}
}

// atomicTime is a test clock safe for the client's concurrent reads.
type atomicTime struct {
	mu sync.Mutex
	t  time.Time
}

func (a *atomicTime) get() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.t
}

func (a *atomicTime) set(t time.Time) {
	a.mu.Lock()
	a.t = t
	a.mu.Unlock()
}
