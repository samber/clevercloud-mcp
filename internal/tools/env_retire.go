package tools

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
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
	// maxRetiredPerUser bounds the values one user's changes keep, across all their
	// applications: a user who rewrites secrets in a loop reaches it, and then only
	// the applications they write to refuse log reads (fail closed). Other tenants
	// are untouched. Four times the per-application cap: a real user changes a few
	// secrets of a few applications within a day.
	maxRetiredPerUser = 128
	// maxRetiredTotal is a memory backstop for the whole store, not a per-tenant
	// limit: at 64 KiB per value (the largest an environment write takes) it is
	// 32 MiB. When it is reached the oldest value of the user holding the most is
	// evicted, never one of a user who holds few.
	maxRetiredTotal = 512
)

// msgEnvPreRead answers an item whose application's environment could not be
// read before the change. Nothing was written: the old value could not be noted
// for scrubbing, so a write would leave it unprotected in the logs.
const msgEnvPreRead = "not changed: the application's environment could not be read first (it is needed to keep the old value out of the logs); nothing was written, retry later"

// retiredKey identifies the application whose old values are kept. It holds no
// user: anyone who may read an application's logs may read its environment, so
// scrubbing a value another member of the organisation replaced shows nothing new.
type retiredKey struct{ org, app string }

type retiredValue struct {
	value string
	// writer is the user whose change retired the value: it is what the per-user cap
	// counts, and what goes when that user is deleted.
	writer  string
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
	now func() time.Time
	mu  sync.Mutex
	// apps holds the values by application.
	apps map[retiredKey]*retiredApp
	// perWriter counts the values each user's changes retired.
	perWriter map[string]int
	count     int
}

func newRetiredStore() *retiredStore {
	return &retiredStore{now: time.Now, apps: map[retiredKey]*retiredApp{}, perWriter: map[string]int{}}
}

// record keeps values, retired by writer's change to the application key. A value
// already kept only has its expiry renewed. A value that does not fit the per-user
// or the per-application cap is not kept silently: the application being written is
// marked overflowed, which makes its log reads fail closed. Only the writer's own
// caps can do that. When the whole store is full, the oldest values of the user
// holding the most are evicted instead (see evictLocked).
func (r *retiredStore) record(key retiredKey, writer string, values []string) {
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

		if len(app.values) >= maxRetiredPerApp || r.perWriter[writer] >= maxRetiredPerUser {
			app.overflowUntil = expires

			continue
		}

		if r.count >= maxRetiredTotal {
			r.evictLocked(expires)
		}

		app.values = append(app.values, retiredValue{value: v, writer: writer, expires: expires})
		r.perWriter[writer]++
		r.count++
	}
}

// evictLocked makes room in a full store: it drops the oldest value of the user
// holding the most. Another tenant's writes can therefore never overflow an
// application of a user who holds few values. The application that lost a value
// is marked overflowed (until overflowUntil), so its log reads fail closed rather
// than print the value.
func (r *retiredStore) evictLocked(overflowUntil time.Time) {
	var heaviest string

	for w, n := range r.perWriter {
		if n > r.perWriter[heaviest] || (n == r.perWriter[heaviest] && w < heaviest) {
			heaviest = w
		}
	}

	var (
		victimApp *retiredApp
		victimAt  = -1
	)

	for _, app := range r.apps {
		for i, e := range app.values {
			if e.writer != heaviest {
				continue
			}

			if victimAt < 0 || e.expires.Before(victimApp.values[victimAt].expires) {
				victimApp, victimAt = app, i
			}
		}
	}

	if victimApp == nil {
		return
	}

	r.removeLocked(victimApp, victimAt)
	victimApp.overflowUntil = overflowUntil
}

// removeLocked drops value i of app and keeps the counts right.
func (r *retiredStore) removeLocked(app *retiredApp, i int) {
	w := app.values[i].writer

	app.values = slices.Delete(app.values, i, i+1)

	r.count--

	if r.perWriter[w]--; r.perWriter[w] <= 0 {
		delete(r.perWriter, w)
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

// len counts the values held, expired ones not yet swept included.
func (r *retiredStore) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.count
}

// sweep drops every expired value.
func (r *retiredStore) sweep() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.sweepLocked(r.now())
}

func (r *retiredStore) sweepLocked(now time.Time) {
	for key, app := range r.apps {
		// Backward: removing value i only shifts the values after it.
		for i, e := range slices.Backward(app.values) {
			if !now.Before(e.expires) {
				r.removeLocked(app, i)
			}
		}

		if len(app.values) == 0 && !now.Before(app.overflowUntil) {
			delete(r.apps, key)
		}
	}
}

// dropWriter forgets the values a user's changes retired; the server calls it when
// the user is deleted (their last connection ended), not on every revoke.
func (r *retiredStore) dropWriter(userID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, app := range r.apps {
		for i, e := range slices.Backward(app.values) {
			if e.writer == userID {
				r.removeLocked(app, i)
			}
		}
	}
}

// clear forgets everything; the server calls it when it stops.
func (r *retiredStore) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.apps = map[retiredKey]*retiredApp{}
	r.perWriter = map[string]int{}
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

// beforeEnvWrite runs before the write of one variable is sent. It keeps the
// value the write will replace or remove, when there is one (previous is empty
// otherwise), so logs written before the change stay scrubbed, then drops the
// cached Scrubbers of the application so the next log read rebuilds them with that
// value. The value is kept even when the write then fails: it is still the live
// value, scrubbed anyway, and a write of unknown outcome (timeout) may have been
// applied.
func (s *Server) beforeEnvWrite(ctx context.Context, org, app, previous string) {
	st, ok := stateFrom(ctx)
	if !ok || st.userID == "" {
		return
	}

	// Record first: a log read that rebuilds the Scrubber after the drop must find it.
	if previous != "" {
		s.retired.record(retiredKey{org: org, app: app}, st.userID, []string{previous})
	}

	s.scrub.dropApp(org, app)
}

// afterEnvWrite runs once the write of one variable succeeded: a Scrubber built
// by a log read while the write was in flight may lack the new value, so the
// cached ones of the application are dropped again.
func (s *Server) afterEnvWrite(org, app string) {
	s.scrub.dropApp(org, app)
}
