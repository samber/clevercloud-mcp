package clever

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// The consumption query is a GUESS in every part Clever Cloud does not document
// (see CLAUDE.md "GUESS / verify at smoke test"): the exec route (warpExecPath),
// the add-on macro name (macroAddonConsumption) and the answer shape. The
// application macro and its arguments (read token, organisation id, start, end;
// answer in seconds) come from Clever Cloud's metrics documentation.
const (
	// warpExecPath is appended to the metrics URL: the route that runs a WarpScript.
	warpExecPath = "/api/v0/exec"
	// macroAppConsumption returns the seconds each application of an organisation ran.
	macroAppConsumption = "@clevercloud/app_consumption"
	// macroAddonConsumption is the add-on counterpart; its name is a guess.
	macroAddonConsumption = "@clevercloud/addon_consumption"

	// MaxConsumptionRange is the longest window a consumption query may cover.
	MaxConsumptionRange = 93 * 24 * time.Hour
	// minConsumptionRange keeps a window from collapsing to nothing.
	minConsumptionRange = time.Minute
	// maxWarpAnswerDepth bounds how deep the parser looks into the answer stack.
	maxWarpAnswerDepth = 4
	// warpTimeLayout is the ISO 8601 form the macro takes for its bounds.
	warpTimeLayout = time.RFC3339
)

// A consumption query reads usage through the metrics stack, so it needs the
// connection's billing switch and its metrics switch: the token is minted by the
// same route as a metrics token (stats_token, checked as a metrics read).
var (
	// tokenPattern is what a stats token may contain before it is written inside a
	// WarpScript string: no quote, backslash, whitespace or control character, so a
	// token can never close the string or add a statement.
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{8,1000}$`)
)

// ResourceConsumption is the usage of one application or add-on over a window.
type ResourceConsumption struct {
	Kind grants.Kind
	ID   string
	// Seconds is how long the resource ran in the window; zero when the answer
	// names no usage for it.
	Seconds  float64
	From, To time.Time
	// Dropped counts the entries of the answer that named another resource: the
	// token may see more than it was asked for, so the server is the filter.
	Dropped int
}

// Consumption returns the usage of an application or add-on over [from, to]. Order
// of checks, none after a request: the billing class and the organisation (so a
// switched-off grant costs no request), the shape of the ids and the window, the
// resource against the grant, then the token and the query. Only the entry whose
// key is the requested resource is kept; any other is dropped (fail closed).
func (u *UserClient) Consumption(ctx context.Context, org string, kind grants.Kind, resourceID string, from, to time.Time) (ResourceConsumption, error) {
	macro, ok := consumptionMacro(kind)
	if !ok || !validWindow(from, to) {
		return ResourceConsumption{}, grants.ErrInvalidRequest
	}

	id, err := u.checkBillingTarget(ctx, org, kind, resourceID)
	if err != nil {
		return ResourceConsumption{}, err
	}

	token, err := u.billingToken(ctx, org, kind, id)
	if err != nil {
		return ResourceConsumption{}, err
	}

	script, err := consumptionScript(token, org, from, to, macro)
	if err != nil {
		return ResourceConsumption{}, err
	}

	raw, err := u.c.sendWarp(ctx, script)
	if err != nil {
		return ResourceConsumption{}, err
	}

	entries, err := parseConsumption(raw)
	if err != nil {
		return ResourceConsumption{}, err
	}

	res := ResourceConsumption{Kind: kind, ID: id, From: from.UTC(), To: to.UTC()}

	for key, seconds := range entries {
		if key != id {
			res.Dropped++

			continue
		}

		res.Seconds = seconds
	}

	if res.Dropped > 0 {
		// Counts only: keys name other resources.
		u.c.log.WarnContext(ctx, "clever consumption entries dropped", slog.Int("dropped_entries", res.Dropped))
	}

	return res, nil
}

func consumptionMacro(kind grants.Kind) (string, bool) {
	switch kind {
	case grants.KindApp:
		return macroAppConsumption, true
	case grants.KindAddon:
		return macroAddonConsumption, true
	case grants.KindOrg:
		return "", false
	}

	return "", false
}

func validWindow(from, to time.Time) bool {
	d := to.Sub(from)

	return d >= minConsumptionRange && d <= MaxConsumptionRange
}

// consumptionScript is the whole WarpScript sent: four quoted strings and a
// macro call. Every part is validated or formatted here, never taken as free
// text; the macro name is one of the fixed constants.
func consumptionScript(token, org string, from, to time.Time, macro string) (string, error) {
	if !tokenPattern.MatchString(token) || !idPattern.MatchString(org) {
		return "", grants.ErrInvalidRequest
	}

	return fmt.Sprintf("'%s' '%s' '%s' '%s' %s",
		token, org, from.UTC().Format(warpTimeLayout), to.UTC().Format(warpTimeLayout), macro), nil
}

// checkBillingTarget is checkMetricsTarget for the billing class: the class and
// the organisation first, then the shape of the ids, then the resource against
// the grant. It returns the id to query: an add-on's public id.
func (u *UserClient) checkBillingTarget(ctx context.Context, org string, kind grants.Kind, resourceID string) (string, error) {
	if kind != grants.KindApp && kind != grants.KindAddon {
		return "", grants.ErrInvalidRequest
	}

	if err := u.checkConsumptionSwitches(org); err != nil {
		return "", err
	}

	if !idPattern.MatchString(org) || !idPattern.MatchString(resourceID) {
		return "", grants.ErrInvalidRequest
	}

	id := resourceID

	if kind == grants.KindAddon {
		public, err := u.publicAddonID(ctx, org, resourceID)
		if err != nil {
			return "", err
		}

		id = public
	}

	for _, class := range []grants.Class{grants.ClassBilling, grants.ClassMetrics} {
		if err := u.grant.Allows(class, grants.Ref{Org: org, Kind: kind, ID: id}); err != nil {
			return "", err //nolint:wrapcheck // callers match the grants errors with errors.Is.
		}
	}

	return id, nil
}

// checkConsumptionSwitches checks the organisation-level part of the grant: the
// billing switch and the metrics switch, so a connection without either costs no
// request. Billing is organisation-wide, so a resource selection does not refuse
// it; a metrics ref on the organisation is refused by a resource selection, which
// the resource check of the caller handles.
func (u *UserClient) checkConsumptionSwitches(org string) error {
	if err := u.grant.Allows(grants.ClassBilling, grants.Ref{Kind: grants.KindOrg, ID: org}); err != nil {
		return err //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	if err := u.grant.Allows(grants.ClassMetrics, grants.Ref{Kind: grants.KindOrg, ID: org}); err != nil && !errors.Is(err, grants.ErrResourceNotGranted) {
		return err //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	return nil
}

// publicAddonID resolves an add-on id of a call to its public id. Under a
// resource selection a public id outside the grant is refused before the lookup,
// like the wall does: no request for a resource the user withheld.
func (u *UserClient) publicAddonID(ctx context.Context, org, id string) (string, error) {
	if u.grant.ResourceMode == grants.ModeOnly && strings.HasPrefix(id, publicAddonPrefix) && !slices.Contains(u.grant.Addons, id) {
		return "", grants.ErrResourceNotGranted
	}

	return u.c.resolveAddon(ctx, u.args(nil, nil), org, id)
}

// billingToken mints, or reuses, a read token scoped to one resource for a
// consumption query. It is cached apart from the metrics tokens (purpose is part
// of the key), and the metrics grant is checked first, cached token or not.
func (u *UserClient) billingToken(ctx context.Context, org string, kind grants.Kind, resource string) (string, error) {
	return u.mintToken(ctx, opStatsToken, grants.ClassMetrics, purposeConsumption, org, kind, resource)
}

// parseConsumption reads the answer of the macro: a stack whose items are
// objects mapping a resource id to seconds, possibly wrapped in arrays. Anything
// else is malformed. A non-finite or negative figure is refused.
func parseConsumption(raw []byte) (map[string]float64, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, &Error{Kind: KindMalformed}
	}

	out := map[string]float64{}
	if err := collectConsumption(doc, 0, out); err != nil {
		return nil, err
	}

	return out, nil
}

func collectConsumption(node any, depth int, out map[string]float64) error {
	if depth > maxWarpAnswerDepth {
		return &Error{Kind: KindMalformed}
	}

	switch v := node.(type) {
	case []any:
		for _, item := range v {
			if err := collectConsumption(item, depth+1, out); err != nil {
				return err
			}
		}
	case map[string]any:
		for key, val := range v {
			num, ok := val.(json.Number)
			if !ok {
				return &Error{Kind: KindMalformed}
			}

			seconds, err := num.Float64()
			if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
				return &Error{Kind: KindMalformed}
			}

			out[key] += seconds
		}
	case nil:
	default:
		return &Error{Kind: KindMalformed}
	}

	return nil
}
