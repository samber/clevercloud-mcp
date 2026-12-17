package clever

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Everything in this file that talks to Clever Cloud's metrics stack is a GUESS:
// the OpenAPI file describes neither the stats token route nor the PromQL proxy.
// Every guess lives in the "GUESS block" below, so the real-account smoke test
// has one place to fix:
//   - defaultMetricsPath, promQLQueryPath: where the PromQL proxy lives.
//   - metricsBasicUser: the basic-auth user (the stats token is the password).
//   - mintRequest: the body of the token request.
//   - metricQueries: the metric names behind each Metric.
//   - the answer shapes (mintAnswer, promAnswer).
//
// The fake (clevertest/metrics.go) models the same guesses.

// Metric is one entry of the fixed metric list query_metrics offers.
type Metric string

// The metrics, in the order tools list them.
const (
	MetricCPU        Metric = "cpu"
	MetricMemory     Metric = "memory"
	MetricDisk       Metric = "disk"
	MetricNetworkIn  Metric = "network_in"
	MetricNetworkOut Metric = "network_out"
)

// GUESS block.
const (
	// defaultMetricsPath is appended to the API base URL when no metrics URL is configured.
	defaultMetricsPath = "/promql"
	// promQLQueryPath is the instant-query route of the Prometheus-compatible proxy.
	promQLQueryPath = "/api/v1/query"
	// promQLRangePath is the range-query route of the same proxy.
	promQLRangePath = "/api/v1/query_range"
	// metricsBasicUser is the basic-auth user; the proxy reads the token from the password.
	metricsBasicUser = "clevercloud-mcp"
	// mintTTLSeconds is the lifetime requested for a stats token: a few times
	// statsTokenCacheTTL, so a cached token never lapses mid-call, while a token
	// outlives its last use at Clever Cloud by a quarter of an hour at most.
	mintTTLSeconds = 15 * 60
)

// metricQueries maps each Metric to its PromQL selector. The only placeholders
// are the owner and app ids; the server fills them from the grant-checked ids,
// never from tool arguments. Metric names are GUESSES.
var metricQueries = map[Metric]string{
	MetricCPU:        `cpu_usage_percent{owner_id="` + placeholderOwner + `",app_id="` + placeholderApp + `"}`,
	MetricMemory:     `mem_used_percent{owner_id="` + placeholderOwner + `",app_id="` + placeholderApp + `"}`,
	MetricDisk:       `disk_used_percent{owner_id="` + placeholderOwner + `",app_id="` + placeholderApp + `"}`,
	MetricNetworkIn:  `net_rx_bytes_rate{owner_id="` + placeholderOwner + `",app_id="` + placeholderApp + `"}`,
	MetricNetworkOut: `net_tx_bytes_rate{owner_id="` + placeholderOwner + `",app_id="` + placeholderApp + `"}`,
}

const (
	placeholderOwner = "{{owner_id}}"
	placeholderApp   = "{{app_id}}"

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

// MetricNames lists the valid metrics, in a fixed order.
func MetricNames() []Metric {
	names := make([]Metric, 0, len(metricQueries))
	for m := range metricQueries {
		names = append(names, m)
	}

	slices.Sort(names)

	return names
}

// MetricSeriesName is the PromQL metric name behind m, with no matcher: the name
// a free-form query uses to read it.
func MetricSeriesName(m Metric) string {
	name, _, _ := strings.Cut(metricQueries[m], "{")

	return name
}

// ParseMetric returns the metric named s.
func ParseMetric(s string) (Metric, bool) {
	m := Metric(s)
	_, ok := metricQueries[m]

	return m, ok
}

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

// Metrics returns the series of metric m for an application over the last rng.
func (u *UserClient) Metrics(ctx context.Context, org, resourceID string, m Metric, rng time.Duration) ([]Series, error) {
	res, err := u.ResourceMetrics(ctx, org, grants.KindApp, resourceID, m, rng)
	if err != nil {
		return nil, err
	}

	return res.Series, nil
}

// ResourceMetrics returns the series of metric m for an application or add-on over
// the last rng, average per series. Order of checks, none after a request: the
// metrics class and the organisation (so a switched-off grant costs no request),
// the id's shape, the resource against the grant, then the token and the query.
// Series whose labels are not exactly the granted organisation and resource are
// dropped (fail closed on a missing label): the token may see the whole
// organisation, so the server is the filter.
func (u *UserClient) ResourceMetrics(ctx context.Context, org string, kind grants.Kind, resourceID string, m Metric, rng time.Duration) (MetricsResult, error) {
	template, ok := metricQueries[m]
	if !ok || rng <= 0 || rng > MaxMetricsRange {
		return MetricsResult{}, grants.ErrInvalidRequest
	}

	id, err := u.checkMetricsTarget(ctx, org, kind, resourceID)
	if err != nil {
		return MetricsResult{}, err
	}

	token, err := u.statsToken(ctx, org, kind, id)
	if err != nil {
		return MetricsResult{}, err
	}

	selector := strings.NewReplacer(placeholderOwner, org, placeholderApp, id).Replace(template)
	query := fmt.Sprintf("avg_over_time(%s[%ds])", selector, int64(rng/time.Second))

	raw, err := u.c.sendMetrics(ctx, token, promQLQueryPath, url.Values{"query": {query}, "time": {strconv.FormatInt(u.c.now().Unix(), 10)}})
	if err != nil {
		return MetricsResult{}, err
	}

	series, err := parseSeries(raw)
	if err != nil {
		return MetricsResult{}, err
	}

	res := u.filterSeries(ctx, series, org, kind, id)

	if len(res.Series) > maxMetricSeries {
		res.Series, res.Truncated = res.Series[:maxMetricSeries], true
	}

	return res, nil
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

// filterSeries keeps the series whose labels are exactly the requested
// organisation and resource and are allowed by the grant; a missing label drops
// the series (fail closed). It logs the count of drops, never their labels.
func (u *UserClient) filterSeries(ctx context.Context, series []parsedSeries, org string, kind grants.Kind, id string) MetricsResult {
	res := MetricsResult{}

	for _, s := range series {
		if s.AppID == "" || s.owner == "" || s.owner != org || s.AppID != id ||
			u.grant.Allows(grants.ClassMetrics, grants.Ref{Org: s.owner, Kind: kind, ID: s.AppID}) != nil {
			res.Dropped++

			continue
		}

		res.Series = append(res.Series, s.Series)
	}

	if res.Dropped > 0 {
		// Counts only: label values name other organisations' resources.
		u.c.log.WarnContext(ctx, "clever metrics series dropped", slog.Int("dropped_series", res.Dropped))
	}

	return res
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

var opStatsToken = mustOp("stats_token")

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

// mintAnswer is the stats token answer (GUESS: the route's shape).
type mintAnswer struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt"`
}

// mintRequest is the request body (GUESS: the real API may want other fields).
type mintRequest struct {
	Applications []string `json:"applications"`
	TTLSeconds   int      `json:"ttl"`
}

// statsToken returns a read token for (org, resource), minting one when none is
// cached. The grant is checked first, cached token or not: a token minted for
// one connection of the user must never serve another whose grant omits the
// resource or switches metrics off. The wall checks the mint again as a
// metrics read of the resource, so an ungranted resource costs no request.
func (u *UserClient) statsToken(ctx context.Context, org string, kind grants.Kind, resource string) (string, error) {
	return u.mintToken(ctx, opStatsToken, grants.ClassMetrics, purposeMetrics, org, kind, resource)
}

// mintToken is statsToken for any purpose: op is the mint route as the purpose's
// class checks it, and class is the grant check made before the cache is read.
func (u *UserClient) mintToken(ctx context.Context, op Op, class grants.Class, purpose, org string, kind grants.Kind, resource string) (string, error) {
	if u.grant == nil {
		return "", ErrNoGrant
	}

	if err := u.grant.Allows(class, grants.Ref{Org: org, Kind: kind, ID: resource}); err != nil {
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

// mintRemote asks Clever Cloud for a stats token and caches it under key.
func (u *UserClient) mintRemote(ctx context.Context, op Op, key statsTokenKey, org string, kind grants.Kind, resource string) (string, error) {
	body, err := json.Marshal(mintRequest{Applications: []string{resource}, TTLSeconds: mintTTLSeconds})
	if err != nil {
		return "", &Error{Kind: KindNotAllowed, Cause: err}
	}

	a := u.args(map[string]string{orgParamV4: org}, nil)
	a.resource, a.resourceKind = resource, kind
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

	expires, perr := time.Parse(time.RFC3339, ans.ExpiresAt)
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
