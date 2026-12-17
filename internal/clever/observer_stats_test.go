package clever_test

import (
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
)

// statsObserver counts the stats token events by result.
type statsObserver struct {
	mu      sync.Mutex
	results map[string]int
}

func (o *statsObserver) WallRefused(string)         {}
func (o *statsObserver) AddonLookup(string)         {}
func (o *statsObserver) PromQLQuery(string, string) {}

func (o *statsObserver) StatsToken(result string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.results[result]++
}

func (o *statsObserver) count(result string) int {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.results[result]
}

func TestObserver_StatsTokenMintThenCacheHit(t *testing.T) {
	t.Parallel()

	srv := clevertest.New(t)
	cred := srv.AddUser(testUser, []clevertest.Org{{ID: orgA, Name: "A", Apps: []clevertest.App{{ID: appOne, Name: "observed"}}}})
	obs := &statsObserver{results: map[string]int{}}
	c := clever.New(clever.Config{
		BaseURL: srv.URL(), MetricsURL: srv.MetricsURL(), Consumer: srv.Consumer(),
		Log: slog.New(slog.DiscardHandler), Observer: obs,
	})
	u := c.For(cred, metricsGrant())

	for range 2 {
		if _, err := u.Metrics(t.Context(), orgA, appOne, clever.MetricCPU, time.Hour); err != nil {
			t.Fatal(err)
		}
	}

	for result, want := range map[string]int{
		clever.StatsTokenMinted: 1, clever.StatsTokenCacheHit: 1, clever.StatsTokenFailed: 0,
	} {
		if got := obs.count(result); got != want {
			t.Errorf("stats token %q = %d, want %d", result, got, want)
		}
	}
}

func TestObserver_StatsTokenMintFailure(t *testing.T) {
	t.Parallel()

	srv := clevertest.New(t, clevertest.WithMethodStatus(http.MethodPost, "/v4/stats/organisations/"+orgA+"/tokens/read", http.StatusInternalServerError))
	cred := srv.AddUser(testUser, []clevertest.Org{{ID: orgA, Name: "A", Apps: []clevertest.App{{ID: appOne, Name: "observed"}}}})
	obs := &statsObserver{results: map[string]int{}}
	c := clever.New(clever.Config{
		BaseURL: srv.URL(), MetricsURL: srv.MetricsURL(), Consumer: srv.Consumer(),
		Log: slog.New(slog.DiscardHandler), Observer: obs,
	})

	if _, err := c.For(cred, metricsGrant()).Metrics(t.Context(), orgA, appOne, clever.MetricCPU, time.Hour); err == nil {
		t.Fatal("Metrics succeeded although the mint failed")
	}

	if got := obs.count(clever.StatsTokenFailed); got != 1 {
		t.Errorf("failed mints = %d, want 1", got)
	}

	if got := obs.count(clever.StatsTokenMinted); got != 0 {
		t.Errorf("minted = %d, want 0", got)
	}
}
