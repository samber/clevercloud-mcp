package clever_test

import (
	"log/slog"
	"net/http"
	"sync"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
)

// statsObserver counts the stats token events by result.
type statsObserver struct {
	mu      sync.Mutex
	results map[string]int
}

func (o *statsObserver) WallRefused(string)              {}
func (o *statsObserver) AddonLookup(string)              {}
func (o *statsObserver) PromQLQuery(string, string)      {}
func (o *statsObserver) MetricsDiscovery(string, string) {}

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

// discoveryObserver counts the metric listings by scope and result.
type discoveryObserver struct {
	mu      sync.Mutex
	results map[string]int
}

func newDiscoveryObserver() *discoveryObserver {
	return &discoveryObserver{results: map[string]int{}}
}

func (o *discoveryObserver) WallRefused(string)         {}
func (o *discoveryObserver) AddonLookup(string)         {}
func (o *discoveryObserver) StatsToken(string)          {}
func (o *discoveryObserver) PromQLQuery(string, string) {}

func (o *discoveryObserver) MetricsDiscovery(scope, result string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.results[scope+"/"+result]++
}

func (o *discoveryObserver) count(key string) int {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.results[key]
}

func TestObserver_StatsTokenMintThenCacheHit(t *testing.T) {
	t.Parallel()

	srv := clevertest.New(t)
	cred := srv.AddUser(testUser, []clevertest.Org{{ID: orgA, Name: "A", Apps: []clevertest.App{{ID: appOne, Name: "observed"}}}})
	obs := &statsObserver{results: map[string]int{}}
	c := clever.New(clever.Config{
		BaseURL: srv.URL(), PromQLURL: srv.PromQLURL(), Warp10URL: srv.Warp10URL(), Consumer: srv.Consumer(),
		Log: slog.New(slog.DiscardHandler), Observer: obs,
	})
	u := c.For(cred, metricsGrant())

	for range 2 {
		if _, err := queryCPU(t.Context(), u, orgA, appOne); err != nil {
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

	srv := clevertest.New(t, clevertest.WithMethodStatus(http.MethodPost, "/v4/stats/organisations/"+orgA+"/resources/"+appOne+"/tokens/read", http.StatusInternalServerError))
	cred := srv.AddUser(testUser, []clevertest.Org{{ID: orgA, Name: "A", Apps: []clevertest.App{{ID: appOne, Name: "observed"}}}})
	obs := &statsObserver{results: map[string]int{}}
	c := clever.New(clever.Config{
		BaseURL: srv.URL(), PromQLURL: srv.PromQLURL(), Warp10URL: srv.Warp10URL(), Consumer: srv.Consumer(),
		Log: slog.New(slog.DiscardHandler), Observer: obs,
	})

	if _, err := queryCPU(t.Context(), c.For(cred, metricsGrant()), orgA, appOne); err == nil {
		t.Fatal("the query succeeded although the mint failed")
	}

	if got := obs.count(clever.StatsTokenFailed); got != 1 {
		t.Errorf("failed mints = %d, want 1", got)
	}

	if got := obs.count(clever.StatsTokenMinted); got != 0 {
		t.Errorf("minted = %d, want 0", got)
	}
}
