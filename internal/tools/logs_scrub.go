package tools

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mask"
)

// errNoCallState is the cause logged when a handler runs without the gate's state.
var errNoCallState = errors.New("tools: no call state in the context")

const (
	// envScrubTTL is how long the values to hide in one resource's log lines are
	// remembered: shorter than any rotation window the owner would care about, yet
	// long enough that an assistant paging through logs does not re-read the
	// environment on every page. Plus scrubSweepInterval it makes the 30 seconds
	// the privacy policy and docs promise as the longest stay in memory
	// (TestScrubCache_StayFitsTheDocumentedBound).
	envScrubTTL = 29 * time.Second
	// maxScrubCacheEntries bounds the cache: one entry per (user, resource) read in
	// the last envScrubTTL; the cap keeps a client that walks many ids from growing
	// memory.
	maxScrubCacheEntries = 256
	// scrubSweepInterval is how often Run drops expired entries nobody reads
	// again: an entry then holds raw values at most envScrubTTL plus this. A
	// sweep walks at most maxScrubCacheEntries entries, so every second is cheap.
	scrubSweepInterval = time.Second
	// addonEnvReads and appEnvReads are the upstream calls a scrub read makes: an
	// add-on's own environment and the wall's id lookup, or an application's
	// environment plus its linked add-ons'.
	addonEnvReads = 2
	appEnvReads   = 2
	// addonLookupCalls is the wall's add-on id lookup: one upstream call before
	// every add-on route (its cache lives one tool call).
	addonLookupCalls = 1
)

// scrubKey identifies the resource whose environment was read. The user is part
// of it so no two users ever share an entry.
type scrubKey struct {
	user, org string
	kind      grants.Kind
	id        string
}

// scrubEntry holds the built Scrubber, not the value list: building it is the
// costly part of a log call, and the Scrubber never prints its values.
type scrubEntry struct {
	scrubber *mask.Scrubber
	expires  time.Time
}

// scrubCache remembers, for envScrubTTL, the raw values to remove from log lines.
// It holds secrets, so it is never logged or returned: only scrubValues reads it.
// An expired entry is dropped when read, by every put and by sweep, so values
// leave memory within envScrubTTL plus scrubSweepInterval. It is safe for
// concurrent use.
type scrubCache struct {
	now     func() time.Time
	mu      sync.Mutex
	entries map[scrubKey]scrubEntry
	// epoch counts the drops: a Scrubber built from an environment read that began
	// before a drop is returned to its caller but never cached (see putAt).
	epoch uint64
}

func newScrubCache() *scrubCache {
	return &scrubCache{now: time.Now, entries: map[scrubKey]scrubEntry{}}
}

func (c *scrubCache) get(k scrubKey) (*mask.Scrubber, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	e, ok := c.entries[k]
	if !ok {
		return nil, false
	}

	if !c.now().Before(e.expires) {
		delete(c.entries, k)

		return nil, false
	}

	return e.scrubber, true
}

// put builds the Scrubber of values, remembers it under k and returns it.
func (c *scrubCache) put(k scrubKey, values []string) *mask.Scrubber {
	return c.putAt(k, values, c.generation())
}

// generation is the value to pass to putAt: take it before reading the environment.
func (c *scrubCache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.epoch
}

// drop forgets the entry of k, after a write changed the environment it was built
// from: the next read builds a new one.
func (c *scrubCache) drop(k scrubKey) {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.entries, k)

	c.epoch++
}

// putAt is put for a Scrubber whose environment read began at generation gen: when
// a drop happened since, the environment may already be stale, so the Scrubber
// serves this call only and is not remembered.
func (c *scrubCache) putAt(k scrubKey, values []string, gen uint64) *mask.Scrubber {
	scrubber := mask.NewScrubber()
	scrubber.NoteAll(values)

	c.mu.Lock()
	defer c.mu.Unlock()

	if gen != c.epoch {
		return scrubber
	}

	c.sweepLocked()

	// Still full: every entry is live, so drop an arbitrary one rather than
	// refuse to remember the newest.
	for key := range c.entries {
		if len(c.entries) < maxScrubCacheEntries {
			break
		}

		delete(c.entries, key)
	}

	c.entries[k] = scrubEntry{scrubber: scrubber, expires: c.now().Add(envScrubTTL)}

	return scrubber
}

// sweep drops every expired entry.
func (c *scrubCache) sweep() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.sweepLocked()
}

func (c *scrubCache) sweepLocked() {
	now := c.now()

	for key, e := range c.entries {
		if !now.Before(e.expires) {
			delete(c.entries, key)
		}
	}
}

// dropApp forgets the entries of every user for one application, after a write
// changed its environment.
func (c *scrubCache) dropApp(org, app string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for key := range c.entries {
		if key.org == org && key.kind == grants.KindApp && key.id == app {
			delete(c.entries, key)
		}
	}

	c.epoch++
}

// dropUser forgets every entry of a user.
func (c *scrubCache) dropUser(userID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.epoch++

	for key := range c.entries {
		if key.user == userID {
			delete(c.entries, key)
		}
	}
}

// Run sweeps the scrub cache every scrubSweepInterval until ctx is done, so
// raw values nobody reads again do not stay in memory.
func (s *Server) Run(ctx context.Context) {
	t := time.NewTicker(scrubSweepInterval)
	defer t.Stop()

	// Whatever the way out, no replaced or removed value outlives the sweeper.
	defer s.retired.clear()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.scrub.sweep()
			s.retired.sweep()
		}
	}
}

// ForgetUser drops the cached Scrubbers of a user (the values hidden from their log
// lines); the app calls it on every revoked connection, and the next read of a
// remaining one rebuilds them. It keeps the old values of replaced and removed
// secrets: they cannot be rebuilt, and the user's other connections need them.
func (s *Server) ForgetUser(userID string) {
	s.scrub.dropUser(userID)
}

// UserDeleted drops the old values of replaced and removed secrets that a user's
// changes kept; the app calls it once their last connection ended and the user was
// deleted. Their application's other readers lose that scrubbing early, which the
// 24 h TTL would have ended anyway.
func (s *Server) UserDeleted(userID string) {
	s.scrub.dropUser(userID)
	s.retired.dropWriter(userID)
}

// hiddenValues returns the values mask would hide from the answers of list_env:
// the same predicate (the value changes when masked), not a copy of its rules.
func hiddenValues(env clever.EnvSet, maskFn func(name, value string) string) []string {
	var out []string

	for _, v := range env {
		if scrubbable(v.Name, v.Value, maskFn) {
			out = append(out, v.Value)
		}
	}

	return out
}

// scrubbable is the one predicate for "the Scrubber removes this variable's
// value": mask changes the value (name or shape looks secret) and the Scrubber
// records values of that length. The values kept after a variable is replaced or
// removed use it too, so they never hold more or less than the current ones.
func scrubbable(name, value string, maskFn func(name, value string) string) bool {
	return value != "" && maskFn(name, value) != value && mask.Scrubbable(value)
}

// scrubValues returns the Scrubber of every value to remove from the log lines of one resource:
// an application's masked variables and its linked add-ons' values, or an add-on's
// own values. A cache miss reads the environment through the user's client and
// costs one rate-limit token per read, charged before the reads. Any failure is
// returned and the caller must not read the logs: unscrubbed lines never leave.
//
// Linked add-ons the grant withholds are scrubbed too: their values are read
// through the scrub-only client method and never leave this file.
func (s *Server) scrubValues(ctx context.Context, c *clever.UserClient, org string, kind grants.Kind, id string) (*mask.Scrubber, error) {
	return s.scrubValuesPaid(ctx, c, org, kind, id, false)
}

// scrubKeyFor is the cache key of a resource read in the call in ctx.
func scrubKeyFor(ctx context.Context, org string, kind grants.Kind, id string) (scrubKey, bool) {
	st, ok := stateFrom(ctx)
	if !ok || st.userID == "" {
		return scrubKey{}, false
	}

	return scrubKey{user: st.userID, org: org, kind: kind, id: id}, true
}

// scrubCached reports whether the scrubber of a resource is in the cache: a read
// of its environment would then cost nothing. A fan-out tool uses it to plan
// what it must charge before it starts.
func (s *Server) scrubCached(ctx context.Context, org string, kind grants.Kind, id string) bool {
	key, ok := scrubKeyFor(ctx, org, kind, id)
	if !ok {
		return false
	}

	_, hit := s.scrub.get(key)

	return hit
}

// scrubValuesPaid is scrubValues for a caller that already charged the
// environment reads (prepaid): on a cache miss it reads without charging again.
// A hit that expired between the caller's plan and this read is charged here, so
// the call never reads more than it paid for.
func (s *Server) scrubValuesPaid(ctx context.Context, c *clever.UserClient, org string, kind grants.Kind, id string, prepaid bool) (*mask.Scrubber, error) {
	st, ok := stateFrom(ctx)
	if !ok || st.userID == "" {
		// Without the call's user the cache key would be shared by every such caller.
		return nil, internalError(errNoCallState)
	}

	key := scrubKey{user: st.userID, org: org, kind: kind, id: id}

	if scrubber, ok := s.scrub.get(key); ok {
		return scrubber, nil
	}

	// Taken before the reads: a write that lands meanwhile makes the result
	// uncacheable (see scrubCache.putAt).
	gen := s.scrub.generation()

	reads := addonEnvReads
	if kind == grants.KindApp {
		reads = appEnvReads
	}

	if !prepaid {
		if err := chargeExtra(ctx, reads); err != nil {
			return nil, err
		}
	}

	values, err := readScrubValues(ctx, c, org, kind, id)
	if err != nil {
		return nil, err
	}

	// Values this server removed or replaced in the application's environment are
	// gone from what was just read, but the lines written before the change hold them.
	var retiredOverflow bool

	if kind == grants.KindApp {
		var retired []string

		retired, retiredOverflow = s.retired.values(retiredKey{org: org, app: id})
		values = append(values, retired...)
	}

	scrubber := s.scrub.putAt(key, values, gen)
	if retiredOverflow {
		// A retired value was dropped for lack of room: fail closed.
		scrubber.MarkOverflowed()
	}

	return scrubber, nil
}

// readScrubValues reads the environment behind a scrub list.
func readScrubValues(ctx context.Context, c *clever.UserClient, org string, kind grants.Kind, id string) ([]string, error) {
	if kind == grants.KindAddon {
		env, err := c.AddonEnv(ctx, org, id)
		if err != nil {
			return nil, err
		}

		return hiddenValues(env, mask.AddonValue), nil
	}

	env, err := c.Env(ctx, org, id)
	if err != nil {
		return nil, err
	}

	values := hiddenValues(env, mask.EnvValue)

	// Every linked add-on's values, including add-ons the grant withholds: they
	// feed the Scrubber only (see LinkedAddonEnvForScrub).
	linked, err := c.LinkedAddonEnvForScrub(ctx, org, id)
	if err != nil {
		return nil, err
	}

	for _, v := range linked {
		if v != "" && mask.AddonValue("", v) != v {
			values = append(values, v)
		}
	}

	return values, nil
}
