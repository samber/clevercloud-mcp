package clever

import (
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// countingObserver counts the events of each kind by value.
type countingObserver struct {
	mu                                            sync.Mutex
	wall, addons, statsRecords, promQL, discovery map[string]int
}

func newCountingObserver() *countingObserver {
	return &countingObserver{wall: map[string]int{}, addons: map[string]int{}, statsRecords: map[string]int{}, promQL: map[string]int{}, discovery: map[string]int{}}
}

func (o *countingObserver) WallRefused(class string)        { o.add(o.wall, class) }
func (o *countingObserver) AddonLookup(result string)       { o.add(o.addons, result) }
func (o *countingObserver) StatsToken(result string)        { o.add(o.statsRecords, result) }
func (o *countingObserver) PromQLQuery(mode, result string) { o.add(o.promQL, mode+"/"+result) }
func (o *countingObserver) MetricsDiscovery(scope, result string) {
	o.add(o.discovery, scope+"/"+result)
}

func (o *countingObserver) add(m map[string]int, k string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	m[k]++
}

func (o *countingObserver) count(m map[string]int, k string) int {
	o.mu.Lock()
	defer o.mu.Unlock()

	return m[k]
}

func TestObserver_WallRefusalsAreCountedByClass(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})
	obs := newCountingObserver()
	c.observer = obs

	params := map[string]string{orgParamV2: testOrgID, paramApp: testAppID}
	stop := opByName(t, "stop_application")

	// A read-only grant refuses a write; no grant refuses everything.
	_ = callDo(t, c, stop, callArgs{cred: testCred, grant: grantOf(grants.AccessRead, false, grants.ModeAll), params: params})
	_ = callDo(t, c, stop, callArgs{cred: testCred, grant: grantOf(grants.AccessRead, false, grants.ModeAll), params: params})
	_ = callDo(t, c, stop, callArgs{cred: testCred, params: params})

	// An application outside the selection.
	g := grantOf(grants.AccessWrite, false, grants.ModeOnly)
	_ = callDo(t, c, stop, callArgs{cred: testCred, grant: g, params: map[string]string{orgParamV2: testOrgID, paramApp: "app_other"}})

	for class, want := range map[string]int{classReadOnly: 2, classNoGrant: 1, classResource: 1, classOrganisation: 0} {
		if got := obs.count(obs.wall, class); got != want {
			t.Errorf("wall refusals of class %q = %d, want %d", class, got, want)
		}
	}

	if hits.Load() != 0 {
		t.Errorf("%d request(s) reached the server", hits.Load())
	}
}

func TestObserver_AddonLookupsAreCounted(t *testing.T) {
	t.Parallel()

	lookups := 0

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/organisations/"+testOrgID+"/addons/postgresql_1" {
			lookups++

			_, _ = io.WriteString(w, `{"id":"addon_1","realId":"postgresql_1"}`)

			return
		}

		if r.URL.Path == "/v2/organisations/"+testOrgID+"/addons/postgresql_gone" {
			http.NotFound(w, r)
			return
		}

		_, _ = io.WriteString(w, `{}`)
	})
	obs := newCountingObserver()
	c.observer = obs

	g := grantOf(grants.AccessRead, false, grants.ModeAll)
	cache := newAddonCache(c.now)
	args := func(id string) callArgs {
		return callArgs{cred: testCred, grant: g, addons: cache, params: map[string]string{orgParamV2: testOrgID, paramAddon: id}}
	}

	// First call resolves, second is served by the cache, a missing add-on fails closed.
	_ = callDo(t, c, opByName(t, "get_addon"), args("postgresql_1"))
	_ = callDo(t, c, opByName(t, "get_addon"), args("postgresql_1"))
	_ = callDo(t, c, opByName(t, "get_addon"), args("postgresql_gone"))

	for result, want := range map[string]int{AddonResolved: 1, AddonCacheHit: 1, AddonLookupFailed: 1} {
		if got := obs.count(obs.addons, result); got != want {
			t.Errorf("add-on lookups %q = %d, want %d (server saw %d lookups)", result, got, want, lookups)
		}
	}
}

func TestObserver_NilObserverIsNoop(t *testing.T) {
	t.Parallel()

	c := New(Config{BaseURL: "https://api.example.com"})
	if c.observer == nil {
		t.Fatal("New left a nil observer")
	}

	c.observer.WallRefused(classOther)
	c.observer.AddonLookup(AddonCacheHit)
	c.observer.StatsToken(StatsTokenMinted)
}
