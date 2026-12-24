package clever

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// The stats token contract follows Clever Cloud's own client (clever-client.js,
// warp-token command), checked on a real account: the body names a data family
// and an ISO 8601 lifetime, the answer is 201 with the token and its expiry. The
// PromQL proxy (Config.PromQLURL) takes the token as the basic-auth password.
// What the real account showed and the code relies on:
//   - the proxy rewrites the label values it answers with: '-' becomes '_' in
//     app_id and owner_id, '.' becomes '_' in __name__ (see sameID);
//   - the name listing refuses a match[] without a __name__ matcher: the token
//     alone scopes it (metrics_discovery.go);
//   - /api/v1/metadata answers 404 (the listing falls back to bare names).
// Still GUESSES: the basic-auth user (any value worked), the answer shapes
// beyond the fields read here. The fake (clevertest/metrics.go) models them.

const (
	// promQLQueryPath is the instant-query route of the Prometheus-compatible proxy.
	promQLQueryPath = "/api/v1/query"
	// promQLRangePath is the range-query route of the same proxy.
	promQLRangePath = "/api/v1/query_range"
	// metricsBasicUser is the basic-auth user; the proxy reads the token from the password.
	metricsBasicUser = "clevercloud-mcp"
	// mintTTL is the lifetime requested for a stats token, as the ISO 8601 duration
	// Clever Cloud takes (a number is refused): a few times statsTokenCacheTTL, so a
	// cached token never lapses mid-call, while a token outlives its last use at
	// Clever Cloud by a quarter of an hour at most.
	mintTTL = "PT15M"
	// mintDataFamily is the data family a token reads: the metrics series. Clever
	// Cloud's client calls the field "applications"; it names no application.
	mintDataFamily = "metrics"
	// expirySuffix is the zone name a Java-style timestamp may carry after its
	// offset ("2026-12-24T05:33:48Z[UTC]"): dropped before parsing.
	expirySuffix = "[UTC]"
)

const (
	labelApp   = "app_id"
	labelOwner = "owner_id"
	labelName  = "__name__"

	// statsTokenMargin is how long before its expiry a cached token stops being
	// reused: a call that starts with a token about to lapse would fail midway.
	statsTokenMargin = time.Minute
	// statsTokenCacheTTL caps how long a minted token is reused, whatever expiry
	// Clever Cloud announces: metrics are the one tool a cached token serves
	// without an OAuth-signed call, so after the user removes the consumer at
	// Clever Cloud they keep answering this long at most. A wrong or hostile
	// expiry (year 2100) cannot extend it either.
	statsTokenCacheTTL = 4 * time.Minute
	// maxStatsTokens bounds the token cache: one entry per (user, organisation,
	// resource) a process has queried recently.
	maxStatsTokens = 512
	// maxMetricSeries caps the series one query returns after filtering; the
	// answer is a summary per series, so more only floods the assistant's context.
	maxMetricSeries = 50
	// MaxMetricsRange is the longest range a metrics query may cover.
	MaxMetricsRange = 7 * 24 * time.Hour
)

// idPattern is what an organisation or resource id may contain before it is
// written into a PromQL selector: Clever Cloud ids are letters, digits and
// underscores, and anything else could close the quote and change the query.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Point is one sample of a series.
type Point struct {
	Time  time.Time
	Value float64
}

// Series is one answered series. Labels are every label but the name and the two
// ids the filter reads; their values are untrusted text.
type Series struct {
	Name   string
	AppID  string
	Labels map[string]string
	Points []Point
}

// MetricsResult is a filtered metrics answer.
type MetricsResult struct {
	Series []Series
	// Dropped counts the series removed because their labels were outside the
	// request or the grant.
	Dropped int
	// Truncated is true when more than maxMetricSeries series were left.
	Truncated bool
}

// checkMetricsTarget runs every check that needs no request or only the add-on
// lookup, in this order: the metrics class and the organisation (so a switched-off
// grant costs no request), the shape of both ids (they are written into a PromQL
// selector), then the resource against the grant. It returns the id to query: an
// add-on's public id.
func (u *UserClient) checkMetricsTarget(ctx context.Context, org string, kind grants.Kind, resourceID string) (string, error) {
	if kind != grants.KindApp && kind != grants.KindAddon {
		return "", grants.ErrInvalidRequest
	}

	// An organisation-level metrics ref is refused under a resource selection, which
	// is the resource check's job below: here only the switch and the organisation
	// matter, so a switched-off grant still costs no request.
	if err := u.grant.Allows(grants.ClassMetrics, grants.Ref{Kind: grants.KindOrg, ID: org}); err != nil && !errors.Is(err, grants.ErrResourceNotGranted) {
		return "", err //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	if !idPattern.MatchString(org) || !idPattern.MatchString(resourceID) {
		return "", grants.ErrInvalidRequest
	}

	id := resourceID

	if kind == grants.KindAddon {
		public, err := u.c.resolveAddon(ctx, u.args(nil, nil), org, resourceID)
		if err != nil {
			return "", err
		}

		id = public
	}

	if err := u.grant.Allows(grants.ClassMetrics, grants.Ref{Org: org, Kind: kind, ID: id}); err != nil {
		return "", err //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	return id, nil
}

type parsedSeries struct {
	Series
	owner string
}

// promAnswer is the Prometheus instant-query answer (GUESS: the proxy's shape).
type promAnswer struct {
	Status string `json:"status"`
	Data   struct {
		Result []struct {
			Metric map[string]string   `json:"metric"`
			Value  []json.RawMessage   `json:"value"`
			Values [][]json.RawMessage `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func parseSeries(raw []byte) ([]parsedSeries, error) {
	var ans promAnswer
	if err := json.Unmarshal(raw, &ans); err != nil || ans.Status != "success" {
		return nil, &Error{Kind: KindMalformed}
	}

	out := make([]parsedSeries, 0, len(ans.Data.Result))

	for _, r := range ans.Data.Result {
		s := parsedSeries{Series: Series{Name: r.Metric[labelName], AppID: r.Metric[labelApp], Labels: map[string]string{}}, owner: r.Metric[labelOwner]}

		for k, v := range r.Metric {
			if k != labelName && k != labelApp && k != labelOwner {
				s.Labels[k] = v
			}
		}

		samples := r.Values
		if len(r.Value) > 0 {
			samples = append(samples, r.Value)
		}

		for _, sample := range samples {
			if p, ok := parsePoint(sample); ok {
				s.Points = append(s.Points, p)
			}
		}

		out = append(out, s)
	}

	return out, nil
}

// parsePoint reads [unix seconds, "value"]; NaN and infinite samples are skipped
// since JSON cannot carry them.
func parsePoint(sample []json.RawMessage) (Point, bool) {
	const pairLen = 2
	if len(sample) != pairLen {
		return Point{}, false
	}

	var ts float64
	if err := json.Unmarshal(sample[0], &ts); err != nil {
		return Point{}, false
	}

	var text string
	if err := json.Unmarshal(sample[1], &text); err != nil {
		return Point{}, false
	}

	v, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return Point{}, false
	}

	return Point{Time: time.Unix(int64(ts), 0).UTC(), Value: v}, true
}

var (
	opStatsToken      = mustOp("stats_token")
	opStatsTokenApp   = mustOp("stats_token_app")
	opStatsTokenAddon = mustOp("stats_token_addon")
)

// statsTokenKey is what a token is cached under. Organisation and resource are
// part of it, so a token never serves another organisation; the user is our
// user id, so no OAuth token sits in the map as a key.
//
// purpose tells the query a token was minted for: a metrics token never serves a
// consumption query, whose grant check differs.
type statsTokenKey struct{ user, org, resource, purpose string }

const (
	purposeMetrics     = "metrics"
	purposeConsumption = "consumption"
)

type statsTokenEntry struct {
	token   string
	expires time.Time
}

// statsTokenCache holds stats tokens in memory only: never logged, returned or
// stored. It is safe for concurrent use.
type statsTokenCache struct {
	mu      sync.Mutex
	entries map[statsTokenKey]statsTokenEntry
}

func newStatsTokenCache() *statsTokenCache {
	return &statsTokenCache{entries: map[statsTokenKey]statsTokenEntry{}}
}

func (c *statsTokenCache) get(k statsTokenKey, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	e, ok := c.entries[k]
	if !ok {
		return "", false
	}

	if !now.Before(e.expires) {
		// An expired token is dropped at once: it must not sit in memory.
		delete(c.entries, k)

		return "", false
	}

	return e.token, true
}

func (c *statsTokenCache) put(k statsTokenKey, e statsTokenEntry, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Every put sweeps expired tokens, so none outlives its lifetime by more
	// than the time to the next mint.
	for key, old := range c.entries {
		if !now.Before(old.expires) {
			delete(c.entries, key)
		}
	}

	for key := range c.entries {
		if len(c.entries) < maxStatsTokens {
			break
		}

		delete(c.entries, key)
	}

	c.entries[k] = e
}

// mintAnswer is the stats token answer; createdAt, scope and applications are
// not read.
type mintAnswer struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt"`
}

// mintRequest is the request body: the data family read and the lifetime.
type mintRequest struct {
	Applications []string `json:"applications"`
	TTL          string   `json:"ttl"`
}

// parseExpiry reads the expiresAt of a mint answer: RFC 3339, fractional seconds
// allowed, with or without a trailing "[UTC]".
func parseExpiry(s string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, strings.TrimSuffix(s, expirySuffix)) //nolint:wrapcheck // the caller maps any failure to KindMalformed.
}

// statsToken returns a read token for (org, resource), minting one when none is
// cached. The grant is checked first, cached token or not: a token minted for
// one connection of the user must never serve another whose grant omits the
// resource or switches metrics off. The wall checks the mint again as a
// metrics read of the resource, so an ungranted resource costs no request.
func (u *UserClient) statsToken(ctx context.Context, org string, kind grants.Kind, resource string) (string, error) {
	return u.mintToken(ctx, opStatsToken, grants.ClassMetrics, purposeMetrics, org, kind, resource)
}

// tokenRef is the grant reference a token request is checked as: the resource
// when it names one, the organisation itself for an organisation-level token
// (kind grants.KindOrg, no resource), which a resource selection refuses.
func tokenRef(org string, kind grants.Kind, resource string) grants.Ref {
	if kind == grants.KindOrg {
		return grants.Ref{Kind: grants.KindOrg, ID: org}
	}

	return grants.Ref{Org: org, Kind: kind, ID: resource}
}

// orgStatsToken returns a read token for the whole organisation, minting one when
// none is cached. It is checked as an organisation-level metrics read, so a
// selection of listed applications and add-ons refuses it.
func (u *UserClient) orgStatsToken(ctx context.Context, org string) (string, error) {
	return u.mintToken(ctx, opStatsToken, grants.ClassMetrics, purposeMetrics, org, grants.KindOrg, "")
}

// mintToken is statsToken for any purpose: op is the mint route as the purpose's
// class checks it, and class is the grant check made before the cache is read.
func (u *UserClient) mintToken(ctx context.Context, op Op, class grants.Class, purpose, org string, kind grants.Kind, resource string) (string, error) {
	if u.grant == nil {
		return "", ErrNoGrant
	}

	if err := u.grant.Allows(class, tokenRef(org, kind, resource)); err != nil {
		return "", err //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	key := statsTokenKey{user: u.grant.UserID, org: org, resource: resource, purpose: purpose}
	if key.user != "" {
		if cached, ok := u.c.stats.get(key, u.c.now()); ok {
			u.c.observer.StatsToken(StatsTokenCacheHit)

			return cached, nil
		}
	}

	// The cache missed: the request counts as a mint, failed or not.
	token, err := u.mintRemote(ctx, op, key, org, kind, resource)
	if err != nil {
		u.c.observer.StatsToken(StatsTokenFailed)

		return "", err
	}

	u.c.observer.StatsToken(StatsTokenMinted)

	return token, nil
}

// mintRemote asks Clever Cloud for a stats token and caches it under key. A
// token for one application or add-on comes from the resource route, scoped to
// it; an organisation-level token from the organisation route (op).
func (u *UserClient) mintRemote(ctx context.Context, op Op, key statsTokenKey, org string, kind grants.Kind, resource string) (string, error) {
	body, err := json.Marshal(mintRequest{Applications: []string{mintDataFamily}, TTL: mintTTL})
	if err != nil {
		return "", &Error{Kind: KindNotAllowed, Cause: err}
	}

	a := u.args(map[string]string{orgParamV4: org}, nil)

	switch kind {
	case grants.KindApp:
		op = opStatsTokenApp
		a.params[paramApp] = resource
	case grants.KindAddon:
		op = opStatsTokenAddon
		a.params[paramAddon] = resource
	case grants.KindOrg:
		fallthrough
	default:
		// The organisation route, with the kind as named: the wall checks an
		// organisation-level call and refuses any other kind.
		a.resource, a.resourceKind = resource, kind
	}

	a.body = bytes.NewReader(body)
	a.header = http.Header{"Content-Type": {acceptJSON}}

	resp, err := u.c.do(ctx, op, a) //nolint:bodyclose // decodeJSON reads and closes the body.
	if err != nil {
		return "", err
	}

	var ans mintAnswer
	if err := u.c.decodeJSON(resp, &ans); err != nil {
		return "", err
	}

	expires, perr := parseExpiry(ans.ExpiresAt)
	if ans.Token == "" || perr != nil {
		return "", &Error{Kind: KindMalformed}
	}

	now := u.c.now()

	usable := expires.Add(-statsTokenMargin)
	if capped := now.Add(statsTokenCacheTTL); usable.After(capped) {
		usable = capped
	}

	// A grant without a user id (never built by the server) caches nothing.
	if key.user != "" && usable.After(now) {
		u.c.stats.put(key, statsTokenEntry{token: ans.Token, expires: usable}, now)
	}

	return ans.Token, nil
}
