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

// Retired values: when set_env_vars replaces a secret variable or delete_env_vars
// removes one, the old value is gone from the application's environment, so the
// Scrubber built from that environment no longer knows it, while the logs written
// before the change still hold it. The store below keeps those old values, in
// memory only, so get_logs, search_logs and get_deployment_logs keep removing them.
//
// Invariants: a value is never written to disk, logged, returned, put in a metric
// or quoted in an error; it only feeds a mask.Scrubber (see scrubValuesPaid).

const (
	// retiredTTL is how long a replaced or removed value stays scrubbed: the
	// longest span one log read covers (maxLogWindow), so a read of the window that
	// ends at the change still hides it. Older lines are not covered; docs/security.md
	// says so.
	retiredTTL = maxLogWindow
	// maxRetiredPerApp bounds the values kept for one application: far above the
	// secret variables a real application replaces within a day, small enough that
	// the Scrubber keeps well under its own variant cap.
	maxRetiredPerApp = 32
	// maxRetiredTotal bounds the whole store (values of every user and application),
	// so a client that rewrites secrets in a loop cannot grow memory without limit;
	// at 64 KiB per value (the largest an environment write takes) it is 32 MiB.
	maxRetiredTotal = 512
)

// msgEnvPreRead answers an item whose application's environment could not be
// read before the change. Nothing was written: the old value could not be noted
// for scrubbing, so a write would leave it unprotected in the logs.
const msgEnvPreRead = "not changed: the application's environment could not be read first (it is needed to keep the old value out of the logs); nothing was written, retry later"

// retiredKey identifies the application whose old values are kept. The user is
// part of it so no two users ever share an entry.
type retiredKey struct{ user, org, app string }

type retiredValue struct {
	value   string
	expires time.Time
}

type retiredApp struct {
	values []retiredValue
	// overflowUntil is set when a value had to be dropped because a cap was reached:
	// until then the Scrubber of the application reports overflow, so the log tools
	// refuse the read (fail closed) instead of printing a value nobody scrubs.
	overflowUntil time.Time
}

// retiredStore remembers, for retiredTTL, the old values of changed secret
// variables. It is safe for concurrent use.
type retiredStore struct {
	now   func() time.Time
	mu    sync.Mutex
	apps  map[retiredKey]*retiredApp
	count int
}

func newRetiredStore() *retiredStore {
	return &retiredStore{now: time.Now, apps: map[retiredKey]*retiredApp{}}
}

// record keeps values for key. A value already kept only has its expiry renewed.
// A value that does not fit a cap is not kept silently: the application is marked
// overflowed, which makes its log reads fail closed.
func (r *retiredStore) record(key retiredKey, values []string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	r.sweepLocked(now)

	app := r.apps[key]
	if app == nil {
		app = &retiredApp{}
		r.apps[key] = app
	}

	expires := now.Add(retiredTTL)

	for _, v := range values {
		if i := indexRetired(app.values, v); i >= 0 {
			app.values[i].expires = expires

			continue
		}

		if len(app.values) >= maxRetiredPerApp || r.count >= maxRetiredTotal {
			app.overflowUntil = expires

			continue
		}

		app.values = append(app.values, retiredValue{value: v, expires: expires})
		r.count++
	}
}

func indexRetired(list []retiredValue, value string) int {
	for i, e := range list {
		if e.value == value {
			return i
		}
	}

	return -1
}

// values returns the unexpired values of key and whether a value was dropped.
func (r *retiredStore) values(key retiredKey) (values []string, overflowed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	app := r.apps[key]
	if app == nil {
		return nil, false
	}

	now := r.now()

	for _, e := range app.values {
		if now.Before(e.expires) {
			values = append(values, e.value)
		}
	}

	return values, now.Before(app.overflowUntil)
}

// sweep drops every expired value.
func (r *retiredStore) sweep() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.sweepLocked(r.now())
}

func (r *retiredStore) sweepLocked(now time.Time) {
	for key, app := range r.apps {
		kept := app.values[:0]

		for _, e := range app.values {
			if now.Before(e.expires) {
				kept = append(kept, e)
			}
		}

		// Clear the tail so dropped values do not stay reachable in the array.
		clear(app.values[len(kept):])

		r.count -= len(app.values) - len(kept)
		app.values = kept

		if len(app.values) == 0 && !now.Before(app.overflowUntil) {
			delete(r.apps, key)
		}
	}
}

// dropUser forgets every value of a user.
func (r *retiredStore) dropUser(userID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for key, app := range r.apps {
		if key.user == userID {
			r.count -= len(app.values)
			delete(r.apps, key)
		}
	}
}

// clear forgets everything; the server calls it when it stops.
func (r *retiredStore) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.apps = map[retiredKey]*retiredApp{}
	r.count = 0
}

// envPreRead reads the environment of each application of a call once, before
// the call's first write to it. It keeps only the values the Scrubber would
// remove (the predicate of hiddenValues, plus the Scrubber's minimum length), by
// name: nothing else is worth remembering, and fewer raw values stay in memory.
type envPreRead struct {
	c    *clever.UserClient
	apps map[string]envSnapshot
}

type envSnapshot struct {
	hidden map[string]string
	err    error
}

func newEnvPreRead(c *clever.UserClient) *envPreRead {
	return &envPreRead{c: c, apps: map[string]envSnapshot{}}
}

// hiddenOf returns the scrubbable values of the application by variable name. A
// read that failed fails again for every item of that application (no second read).
func (p *envPreRead) hiddenOf(ctx context.Context, org, app string) (map[string]string, error) {
	id := itemIDs(org, app)
	if snap, ok := p.apps[id]; ok {
		return snap.hidden, snap.err
	}

	env, err := p.c.Env(ctx, org, app)
	snap := envSnapshot{err: err}

	if err == nil {
		snap.hidden = make(map[string]string)

		for _, v := range env {
			if scrubbable(v.Name, v.Value, mask.EnvValue) {
				snap.hidden[v.Name] = v.Value
			}
		}
	}

	p.apps[id] = snap

	return snap.hidden, snap.err
}

// preReadFailure words the failure of the read made before a write. Refusals and
// not-found answers keep the item's own hints; a failure on Clever Cloud's side
// says that nothing was written.
func preReadFailure(err error) error {
	if ce, ok := errors.AsType[*clever.Error](err); ok && (ce.Kind == clever.KindUpstream || ce.Kind == clever.KindMalformed || ce.Kind == clever.KindUnreachable) {
		return newToolError(msgEnvPreRead)
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return newToolError(msgEnvPreRead)
	}

	return err
}

// envPreReads is the shared cost of an env write call: one read per distinct
// application, whatever the number of its variables.
func envPreReads[I any](target func(I) (org, app string)) func([]I) int {
	return func(items []I) int {
		seen := make(map[string]struct{}, len(items))

		for _, it := range items {
			org, app := target(it)
			seen[itemIDs(org, app)] = struct{}{}
		}

		return len(seen)
	}
}

// afterEnvWrite runs once a write of one variable succeeded. It drops the cached
// Scrubber of the application, built from the environment before the write (the
// next log read rebuilds it, with the new value), then keeps the replaced or
// removed value, when there is one, so logs written before the change stay
// scrubbed. previous is empty when there is nothing to keep.
func (s *Server) afterEnvWrite(ctx context.Context, org, app, previous string) {
	st, ok := stateFrom(ctx)
	if !ok || st.userID == "" {
		return
	}

	// Record first: a log read that rebuilds the Scrubber after the drop must find it.
	if previous != "" {
		s.retired.record(retiredKey{user: st.userID, org: org, app: app}, []string{previous})
	}

	s.scrub.drop(scrubKey{user: st.userID, org: org, kind: grants.KindApp, id: app})
}
