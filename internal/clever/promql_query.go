package clever

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// MaxRangePoints caps the samples of one series in a range query: more only
// floods the assistant's context. A range query is refused when its range divided
// by its step reaches this number.
const MaxRangePoints = 60

// PromQuery is a free-form PromQL query for one resource.
type PromQuery struct {
	// Query is the PromQL text. The server pins every selector to the resource.
	Query string
	// Range and Step make it a range query over the last Range at resolution
	// Step. Both zero: an instant query at the current time. One without the
	// other is invalid.
	Range time.Duration
	Step  time.Duration
}

// IsRange reports whether q is a range query.
func (q PromQuery) IsRange() bool { return q.Step > 0 }

// validate checks the shape of the time arguments; no request is involved.
func (q PromQuery) validate() error {
	if q.Range < 0 || q.Step < 0 || (q.Range > 0) != (q.Step > 0) {
		return fmt.Errorf("%w: give range and step together, or neither for an instant query", ErrInvalidQuery)
	}

	if !q.IsRange() {
		return nil
	}

	if q.Range > MaxMetricsRange {
		return fmt.Errorf("%w: range is longer than %s", ErrInvalidQuery, MaxMetricsRange)
	}

	if q.Step > q.Range || int(q.Range/q.Step) >= MaxRangePoints {
		return fmt.Errorf("%w: step %s gives too many points over %s (at most %d); use a larger step", ErrInvalidQuery, q.Step, q.Range, MaxRangePoints-1)
	}

	return nil
}

// QueryPromQL runs a free-form PromQL query against one application or add-on.
// Order of checks, none after a request except the add-on lookup: the shape of
// the query and of its time arguments, the metrics class and the organisation,
// the ids, the resource against the grant, the query rewritten so every selector
// names the resource, then the token and the request. The rewrite is what keeps
// the query inside the grant; the filter on the answer is a second layer.
func (u *UserClient) QueryPromQL(ctx context.Context, org string, kind grants.Kind, resourceID string, q PromQuery) (MetricsResult, error) {
	res, err := u.queryPromQL(ctx, org, kind, resourceID, q)

	mode := PromQLInstant
	if q.IsRange() {
		mode = PromQLRange
	}

	u.c.observer.PromQLQuery(mode, promQLResult(err))

	return res, err
}

// promQLResult sorts an outcome into the metric's result: a refusal is an
// error this server raised before any request (its own query check or the
// grant), a failure is anything else.
func promQLResult(err error) string {
	switch {
	case err == nil:
		return PromQLOk
	case errors.Is(err, ErrInvalidQuery), isGrantRefusal(err):
		return PromQLRefused
	}

	return PromQLFailed
}

func isGrantRefusal(err error) bool {
	for _, target := range []error{
		grants.ErrReadOnly, grants.ErrMetricsDisabled, grants.ErrOrgNotGranted,
		grants.ErrResourceNotGranted, grants.ErrInvalidRequest, ErrNoGrant,
	} {
		if errors.Is(err, target) {
			return true
		}
	}

	return false
}

func (u *UserClient) queryPromQL(ctx context.Context, org string, kind grants.Kind, resourceID string, q PromQuery) (MetricsResult, error) {
	if err := q.validate(); err != nil {
		return MetricsResult{}, err
	}

	// Refuse a bad query before the add-on lookup (a request) in checkMetricsTarget.
	if _, err := ScopeQuery(q.Query, org, resourceID); err != nil {
		return MetricsResult{}, err
	}

	id, err := u.checkMetricsTarget(ctx, org, kind, resourceID)
	if err != nil {
		return MetricsResult{}, err
	}

	scoped, err := ScopeQuery(q.Query, org, id)
	if err != nil {
		return MetricsResult{}, err
	}

	token, err := u.statsToken(ctx, org, kind, id)
	if err != nil {
		return MetricsResult{}, err
	}

	path, params := promQLQueryPath, url.Values{"query": {scoped}}
	now := u.c.now()

	if q.IsRange() {
		path = promQLRangePath

		params.Set("start", strconv.FormatInt(now.Add(-q.Range).Unix(), 10))
		params.Set("end", strconv.FormatInt(now.Unix(), 10))
		params.Set("step", strconv.FormatInt(int64(q.Step/time.Second), 10))
	} else {
		params.Set("time", strconv.FormatInt(now.Unix(), 10))
	}

	raw, err := u.c.sendMetrics(ctx, token, path, params)
	if err != nil {
		return MetricsResult{}, err
	}

	series, err := parseSeries(raw)
	if err != nil {
		return MetricsResult{}, err
	}

	res := u.filterScopedSeries(ctx, series, org, id)

	if len(res.Series) > maxMetricSeries {
		res.Series, res.Truncated = res.Series[:maxMetricSeries], true
	}

	return res, nil
}

// filterScopedSeries keeps the series whose ids, when present, are the requested
// organisation and resource. It accepts a series with no id label: the query was
// rewritten so every selector names the resource, and an aggregation (sum, avg)
// legitimately drops those labels. A series that carries another id (a
// relabelled one) is dropped. A kept series reports the requested id, not the
// proxy's rewritten one. It logs the count of drops, never their labels.
func (u *UserClient) filterScopedSeries(ctx context.Context, series []parsedSeries, org, id string) MetricsResult {
	res := MetricsResult{}

	for _, s := range series {
		if (s.owner != "" && !sameID(s.owner, org)) || (s.AppID != "" && !sameID(s.AppID, id)) {
			res.Dropped++

			continue
		}

		if s.AppID != "" {
			s.AppID = id
		}

		res.Series = append(res.Series, s.Series)
	}

	if res.Dropped > 0 {
		u.c.log.WarnContext(ctx, "clever metrics series dropped", slog.Int("dropped_series", res.Dropped))
	}

	return res
}

// sameID reports whether a label value of an answered series names the id asked
// for. Clever Cloud's proxy answers with every '-' of an id turned into '_'
// (app_7c6d5e4f-3a2b-... comes back app_7c6d5e4f_3a2b_...), so both sides are compared with '-'
// read as '_'. Two ids that differ only there would pass for each other: Clever
// Cloud ids are a prefix and a UUID, whose only separator is '-', so no two real
// ids do; the pinned selector (ScopeQuery) stays the guard that decides which
// series the proxy reads.
func sameID(label, id string) bool {
	return label == id || strings.ReplaceAll(label, "-", "_") == strings.ReplaceAll(id, "-", "_")
}
