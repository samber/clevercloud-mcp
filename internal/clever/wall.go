package clever

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	// addonCacheTTL is how long a resolved add-on id is remembered. The mapping
	// from a provider id to a public id never changes for a live add-on, so the
	// TTL only bounds how long a deleted add-on's mapping lingers and how often a
	// burst of calls repeats the lookup. Two minutes absorbs the calls of one
	// conversation turn and stays under the five minutes of clock skew an OAuth 1.0a
	// server accepts, so tests can move a clock past it.
	addonCacheTTL = 2 * time.Minute
	// publicAddonPrefix starts every public add-on id (addon_...); provider ids
	// (postgresql_..., real ids) never do.
	publicAddonPrefix = "addon_"
	// maxAddonCacheEntries bounds the cache of one grant-bound client: a
	// conversation touches a handful of add-ons, and the cap keeps an assistant
	// that enumerates ids from growing memory.
	maxAddonCacheEntries = 256

	// Values of the "class" log attribute: which part of the grant refused a call.
	classNoGrant         = "no_grant"
	classReadOnly        = "read_only"
	classMetricsDisabled = "metrics_disabled"
	classBillingDisabled = "billing_disabled"
	classDeleteDisabled  = "delete_disabled"
	// classDatabaseDisabled is a database engine's read switch off; the write
	// switch off is classDatabaseWriteDisabled.
	classDatabaseDisabled      = "database_disabled"
	classDatabaseWriteDisabled = "database_write_disabled"
	classS3ListDisabled        = "s3_list_disabled"
	classS3GetDisabled         = "s3_get_disabled"
	classS3WriteDisabled       = "s3_write_disabled"
	classOrganisation          = "organisation"
	classResource              = "resource"
	classInvalid               = "invalid_request"
	classAddonLookup           = "addon_lookup"
	classUpstreamAuth          = "upstream_auth"
	classOther                 = "other"
)

var opGetAddon = mustOp("get_addon")

// wall checks a call against its grant before anything is built or sent, and
// returns the call to send: for an add-on route the add-on id is replaced by its
// public id, so the id that was checked is the id that is sent. It refuses with
// the grants errors unchanged, ErrNoGrant when the call carries no grant, and
// ErrAddonLookup when an add-on id cannot be resolved (fail closed).
//
// How the reference is derived: the organisation comes from the route (Op.OrgParam;
// listed ids are matched without their organisation), the resource id and kind
// from Op.ResourceParam and Op.ResourceKind, the class from Op.Class. An operation
// with an organisation parameter and no resource is an organisation-level
// reference; one with no organisation parameter at all (the account list) is
// account-level: it only reads, and its typed caller filters the answer.
func (c *Client) wall(ctx context.Context, op Op, a callArgs) (callArgs, error) {
	g := a.grant
	if g == nil {
		return a, ErrNoGrant
	}

	if a.resolving {
		return a, checkLookup(op, a)
	}

	if op.OrgParam == "" && !op.OrgArg {
		return a, checkAccountLevel(op, g)
	}

	org := orgOf(op, a)
	orgRef := grants.Ref{Kind: grants.KindOrg, ID: org}

	if op.ResourceParam == "" && !op.ResourceArg {
		return a, g.Allows(op.Class, orgRef) //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	// An organisation-level call of a ResourceArg operation names no resource: it is
	// the organisation-level reference, checked as such. A resource id with the
	// organisation kind stays refused by resourceOf below.
	if orgLevelCall(op, a) {
		return a, g.Allows(op.Class, orgRef) //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	// The class and the organisation are checked before any lookup: a refusal there
	// costs no request. An organisation-level write is refused by a resource
	// selection (ErrResourceNotGranted), which is the resource check's job below.
	if err := allowedBeforeLookup(g, op, orgRef); err != nil {
		return a, err
	}

	kind, id, err := resourceOf(op, a)
	if err != nil {
		return a, err
	}

	if kind == grants.KindAddon && id != "" {
		resolved, public, err := c.bindAddon(ctx, op, a, g, org, id)
		if err != nil {
			return a, err
		}

		a, id = resolved, public
	}

	return a, g.Allows(op.Class, grants.Ref{Org: org, Kind: kind, ID: id}) //nolint:wrapcheck // callers match the grants errors with errors.Is.
}

// allowedBeforeLookup checks the class and the organisation of a call before any
// lookup: a refusal there costs no request. A resource selection's refusal of an
// organisation-level reference is left to the resource check.
func allowedBeforeLookup(g *grants.Grant, op Op, orgRef grants.Ref) error {
	if err := g.Allows(op.Class, orgRef); err != nil && !errors.Is(err, grants.ErrResourceNotGranted) {
		return err //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	return nil
}

// orgOf returns the organisation a call names: from the route, or from the call's
// organisation argument for an Op.OrgArg operation.
func orgOf(op Op, a callArgs) string {
	if op.OrgArg {
		return a.org
	}

	return a.params[op.OrgParam]
}

// orgLevelCall reports whether a call of an OrgLevelArg operation names the
// organisation kind and no resource.
func orgLevelCall(op Op, a callArgs) bool {
	return op.ResourceArg && op.OrgLevelArg && a.resourceKind == grants.KindOrg && a.resource == ""
}

// resourceOf returns the resource a call names: from the route, or from the
// call's resource argument for an Op.ResourceArg operation. A resource
// argument names an application or an add-on, never an organisation: an
// organisation-wide reference would pass a check meant for one resource.
func resourceOf(op Op, a callArgs) (grants.Kind, string, error) {
	if !op.ResourceArg {
		return op.ResourceKind, a.params[op.ResourceParam], nil
	}

	if a.resourceKind != grants.KindApp && a.resourceKind != grants.KindAddon && a.resourceKind != "" {
		return "", "", grants.ErrInvalidRequest
	}

	// An operation that fixes its kind (the add-on provider routes) takes no other:
	// the id checked must be an id of the kind the route acts on.
	if op.ResourceKind != "" && a.resourceKind != op.ResourceKind {
		return "", "", grants.ErrInvalidRequest
	}

	return a.resourceKind, a.resource, nil
}

// bindAddon resolves an add-on id of a call to its public id and returns the
// call rewritten to send that id, so the id checked is the id sent.
func (c *Client) bindAddon(ctx context.Context, op Op, a callArgs, g *grants.Grant, org, id string) (callArgs, string, error) {
	// Under a resource selection a public id outside the grant is refused
	// before the lookup: no upstream call for a resource the user withheld,
	// and the same answer whether it exists or not. A provider id (which the
	// grant cannot name) still needs the lookup to learn its public id.
	if g.ResourceMode == grants.ModeOnly && strings.HasPrefix(id, publicAddonPrefix) && !slices.Contains(g.Addons, id) {
		return a, "", grants.ErrResourceNotGranted
	}

	public, err := c.resolveAddon(ctx, a, org, id)
	if err != nil {
		return a, "", err
	}

	if op.ResourceArg {
		a.resource = public
	} else {
		a.params = maps.Clone(a.params)
		a.params[op.ResourceParam] = public
	}

	return a, public, nil
}

// checkAccountLevel allows the account-wide read (the organisation list) for a
// usable grant. Everything else without an organisation parameter is refused.
func checkAccountLevel(op Op, g *grants.Grant) error {
	if op.Class != grants.ClassRead {
		return grants.ErrInvalidRequest
	}

	if !usable(g) {
		return grants.ErrOrgNotGranted
	}

	return nil
}

// checkLookup checks the wall's own add-on detail lookup: only that operation,
// and only as an organisation-level read, which a resource selection allows.
func checkLookup(op Op, a callArgs) error {
	if op.Method != opGetAddon.Method || op.PathTemplate != opGetAddon.PathTemplate {
		return grants.ErrInvalidRequest
	}

	return a.grant.Allows(grants.ClassRead, grants.Ref{Kind: grants.KindOrg, ID: a.params[op.OrgParam]}) //nolint:wrapcheck // callers match the grants errors with errors.Is.
}

// usable reports whether g names a valid access level and valid modes. The grants
// package refuses an unusable grant on its own; the account-level check has no
// reference to give it, so it asks here.
func usable(g *grants.Grant) bool {
	validAccess := g.Access == grants.AccessRead || g.Access == grants.AccessWrite
	validMode := func(m grants.Mode) bool { return m == grants.ModeAll || m == grants.ModeOnly }

	return validAccess && validMode(g.OrgMode) && validMode(g.ResourceMode)
}

// resolveAddon returns the public id of the add-on that id names (a public id or
// the provider's real id) in org. It asks Clever Cloud through do with an
// organisation-level read reference, so the lookup works under a resource
// selection, and remembers the answer. Any failure refuses the call (ErrAddonLookup);
// a 401 stays ErrUpstreamAuth. The result is only a name: the caller still checks
// it against the grant, cached or not.
func (c *Client) resolveAddon(ctx context.Context, a callArgs, org, id string) (string, error) {
	if public, ok := a.addons.get(org, id); ok {
		c.observer.AddonLookup(AddonCacheHit)

		return public, nil
	}

	resp, err := c.do(ctx, opGetAddon, callArgs{ //nolint:bodyclose // decodeJSON reads and closes the body.
		cred:      a.cred,
		grant:     a.grant,
		resolving: true,
		params:    map[string]string{orgParamV2: org, paramAddon: id},
	})
	if err != nil {
		c.observer.AddonLookup(AddonLookupFailed)

		return "", lookupError(err)
	}

	var view struct {
		ID     string `json:"id"`
		RealID string `json:"realId"`
	}

	if err := c.decodeJSON(resp, &view); err != nil {
		c.observer.AddonLookup(AddonLookupFailed)

		return "", lookupError(err)
	}

	// The answer must be the add-on that was asked for, by either of its ids.
	if view.ID == "" || (view.ID != id && view.RealID != id) {
		c.observer.AddonLookup(AddonLookupFailed)

		return "", lookupError(&Error{Kind: KindMalformed})
	}

	a.addons.put(org, id, view.ID)
	c.observer.AddonLookup(AddonResolved)

	return view.ID, nil
}

// lookupError turns a failed lookup into the typed refusal. A 401 stays an
// authentication failure so the caller can ask for a reconnection.
func lookupError(err error) error {
	if errors.Is(err, ErrUpstreamAuth) {
		return err
	}

	return fmt.Errorf("%w: %w", ErrAddonLookup, err)
}

// upstreamAuth maps a 401 on a grant-bound call to ErrUpstreamAuth, keeping the
// *Error reachable with errors.As.
func upstreamAuth(op Op, a callArgs, err error) error {
	if op.PreGrant || a.grant == nil {
		return err
	}

	if ce, ok := errors.AsType[*Error](err); ok && ce.Kind == KindUnauthorized {
		return fmt.Errorf("%w: %w", ErrUpstreamAuth, err)
	}

	return err
}

// wallClassByError maps each refusal to its name for logs and metrics, in the
// order wallClass tries them.
var wallClassByError = []struct {
	err   error
	class string
}{
	{ErrNoGrant, classNoGrant},
	{grants.ErrReadOnly, classReadOnly},
	{grants.ErrMetricsDisabled, classMetricsDisabled},
	{grants.ErrBillingDisabled, classBillingDisabled},
	{grants.ErrDeleteDisabled, classDeleteDisabled},
	{grants.ErrDatabaseDisabled, classDatabaseDisabled},
	{grants.ErrDatabaseWriteDisabled, classDatabaseWriteDisabled},
	{grants.ErrS3ListDisabled, classS3ListDisabled},
	{grants.ErrS3GetDisabled, classS3GetDisabled},
	{grants.ErrS3WriteDisabled, classS3WriteDisabled},
	{grants.ErrOrgNotGranted, classOrganisation},
	{grants.ErrResourceNotGranted, classResource},
	{grants.ErrInvalidRequest, classInvalid},
	{ErrAddonLookup, classAddonLookup},
	{ErrUpstreamAuth, classUpstreamAuth},
}

// wallClass names the part of the grant (or the failure) behind err for a log
// line. It never includes an id.
func wallClass(err error) string {
	for _, c := range wallClassByError {
		if errors.Is(err, c.err) {
			return c.class
		}
	}

	return classOther
}

// addonKey identifies a cached lookup: the organisation is part of it because the
// same provider id could be asked for in two organisations.
type addonKey struct{ org, id string }

type addonEntry struct {
	public  string
	expires time.Time
}

// addonCache remembers add-on id resolutions. One cache belongs to one
// grant-bound client (one user's credentials), never to the shared Client, so one
// user's lookups cannot answer another's. It is safe for concurrent use; a nil
// cache stores nothing.
type addonCache struct {
	now func() time.Time

	mu      sync.Mutex
	entries map[addonKey]addonEntry
}

func newAddonCache(now func() time.Time) *addonCache {
	return &addonCache{now: now, entries: map[addonKey]addonEntry{}}
}

func (c *addonCache) get(org, id string) (string, bool) {
	if c == nil {
		return "", false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	e, ok := c.entries[addonKey{org, id}]
	if !ok || !c.now().Before(e.expires) {
		return "", false
	}

	return e.public, true
}

// put stores a successful resolution; failures are never stored.
func (c *addonCache) put(org, id, public string) {
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()

	if len(c.entries) >= maxAddonCacheEntries {
		for k, e := range c.entries {
			if !now.Before(e.expires) {
				delete(c.entries, k)
			}
		}
	}

	// Still full: every entry is live, so drop an arbitrary one (map order) rather
	// than refuse to remember the newest.
	for k := range c.entries {
		if len(c.entries) < maxAddonCacheEntries {
			break
		}

		delete(c.entries, k)
	}

	c.entries[addonKey{org, id}] = addonEntry{public: public, expires: now.Add(addonCacheTTL)}
}

func (c *addonCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.entries)
}
