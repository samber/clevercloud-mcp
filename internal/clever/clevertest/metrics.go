package clevertest

import (
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Both the stats-token route and the PromQL endpoint are GUESSES: Clever Cloud's
// OpenAPI file describes neither. They are modelled on the documented behaviour
// (a read token valid for days, a Prometheus-compatible query API authenticated
// with that token) and must be confirmed at the real-account smoke test.

const (
	// metricsTokenValidity is how long a stats token lives: the plan fixes five days.
	metricsTokenValidity = 5 * 24 * time.Hour

	// ForeignAppID is the application of the extra series WithForeignSeries adds.
	ForeignAppID = "app_foreign"
	// foreignOwnerID is the organisation of that series.
	foreignOwnerID = "orga_foreign"

	labelApp   = "app_id"
	labelOwner = "owner_id"

	// defaultMetricName names the series when the query has no metric name.
	defaultMetricName = "metric"
)

// selectorPattern matches a label matcher such as app_id="a" or app_id=~"a|b".
var selectorPattern = regexp.MustCompile(`\b(app_id|owner_id)\s*(=~|=)\s*"([^"]*)"`)

// metricNamePattern matches the metric a query starts with.
var metricNamePattern = regexp.MustCompile(`^\s*([a-zA-Z_:][a-zA-Z0-9_:]*)`)

type metricsTokenState struct {
	org     string
	expires time.Time
}

// handleStatsToken is POST /v4/stats/organisations/{orgId}/tokens/read.
func (c *call) handleStatsToken() {
	c.s.mu.Lock()
	o := c.s.org(c.userID, c.params[c.op.OrgParam])

	var orgID string
	if o != nil {
		orgID = o.id
	}

	c.s.mu.Unlock()

	if o == nil {
		writeError(c.w, http.StatusNotFound, "organisation not found")

		return
	}

	token, err := randomHex(tokenBytes)
	if err != nil {
		writeError(c.w, http.StatusInternalServerError, "cannot mint a token")

		return
	}

	expires := time.Now().Add(metricsTokenValidity).UTC()

	c.s.mu.Lock()
	c.s.metricsTokens[token] = metricsTokenState{org: orgID, expires: expires}
	c.s.mu.Unlock()

	writeJSON(c.w, http.StatusOK, map[string]any{"token": token, "expiresAt": expires.Format(time.RFC3339)})
}

// IssuedMetricsTokens returns every stats token the fake minted, so a test can
// assert none of them reaches an output or a log.
func (s *Server) IssuedMetricsTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	tokens := make([]string, 0, len(s.metricsTokens))
	for token := range s.metricsTokens {
		tokens = append(tokens, token)
	}

	slices.Sort(tokens)

	return tokens
}

// handlePromQL is GET /promql/api/v1/query. The stats token is the basic-auth
// password. It answers one series per application the selectors name, labelled
// app_id and owner_id, and records the exact query string in the request log.
func (s *Server) handlePromQL(w http.ResponseWriter, r *http.Request) {
	_, token, ok := r.BasicAuth()

	s.mu.Lock()
	state, known := s.metricsTokens[token]
	s.mu.Unlock()

	if !ok || !known || time.Now().After(state.expires) {
		writeError(w, http.StatusUnauthorized, "invalid or expired metrics token")

		return
	}

	query := r.URL.Query().Get("query")
	if query == "" {
		writeError(w, http.StatusBadRequest, "missing query")

		return
	}

	at := time.Now()
	isRange := r.URL.Path == promQLRange

	if v := r.URL.Query().Get("time"); v != "" && !isRange {
		secs, err := strconv.ParseFloat(v, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad time")

			return
		}

		at = time.Unix(int64(secs), 0)
	}

	apps, owner := selectedLabels(query, state.org)
	name := defaultMetricName

	if m := metricNamePattern.FindStringSubmatch(query); m != nil {
		name = m[1]
	}

	build := func(app, ownerID string) map[string]any { return series(name, app, ownerID, at) }
	resultType := "vector"

	if isRange {
		times, ok := rangeTimes(r)
		if !ok {
			writeError(w, http.StatusBadRequest, "bad start, end or step")

			return
		}

		build = func(app, ownerID string) map[string]any { return rangeSeries(name, app, ownerID, times) }
		resultType = "matrix"
	}

	result := make([]any, 0, len(apps)+1)
	for _, app := range apps {
		result = append(result, build(app, owner))
	}

	if s.cfg.foreignSeries {
		result = append(result, build(ForeignAppID, foreignOwnerID))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		keyStatus: "success",
		"data":    map[string]any{"resultType": resultType, "result": result},
	})
}

// DefaultMetricNames are the names the fake proxy lists unless WithMetricNames
// says otherwise.
func DefaultMetricNames() []string {
	return []string{"cpu_usage_percent", "disk_used_percent", "mem_used_percent", "net_rx_bytes_rate", "net_tx_bytes_rate"}
}

// UnlistedMetricName is a name the metadata route knows and the name listing
// does not: a client must never show it.
const UnlistedMetricName = "unlisted_metric"

// metricsToken checks the stats token of a proxy request, answering 401 itself
// when it is missing, unknown or expired.
func (s *Server) metricsToken(w http.ResponseWriter, r *http.Request) bool {
	_, token, ok := r.BasicAuth()

	s.mu.Lock()
	state, known := s.metricsTokens[token]
	s.mu.Unlock()

	if !ok || !known || time.Now().After(state.expires) {
		writeError(w, http.StatusUnauthorized, "invalid or expired metrics token")

		return false
	}

	return true
}

// handleMetricNames is GET /promql/api/v1/label/__name__/values. It lists the
// configured names whatever match[] says, like a proxy that ignores the
// selector, so a test sees what the client does about it.
func (s *Server) handleMetricNames(w http.ResponseWriter, r *http.Request) {
	if !s.metricsToken(w, r) {
		return
	}

	names := s.cfg.metricNames
	if names == nil {
		names = DefaultMetricNames()
	}

	writeJSON(w, http.StatusOK, map[string]any{keyStatus: "success", "data": names})
}

// handleMetricMetadata is GET /promql/api/v1/metadata: a gauge entry with a help
// text for every configured name and for UnlistedMetricName.
func (s *Server) handleMetricMetadata(w http.ResponseWriter, r *http.Request) {
	if !s.metricsToken(w, r) {
		return
	}

	names := s.cfg.metricNames
	if names == nil {
		names = DefaultMetricNames()
	}

	data := map[string]any{}

	for _, n := range append([]string{UnlistedMetricName}, names...) {
		data[n] = []any{map[string]any{keyType: "gauge", "help": "help of " + n, "unit": ""}}
	}

	writeJSON(w, http.StatusOK, map[string]any{keyStatus: "success", "data": data})
}

// selectedLabels reads the app_id and owner_id selectors of a query. An owner
// selector wins over the token's organisation; a regex selector with
// alternatives ("a|b") names several applications.
func selectedLabels(query, tokenOrg string) (apps []string, owner string) {
	owner = tokenOrg

	for _, m := range selectorPattern.FindAllStringSubmatch(query, -1) {
		label, op, value := m[1], m[2], m[3]

		values := []string{value}
		if op == "=~" {
			values = strings.Split(value, "|")
		}

		switch label {
		case labelApp:
			apps = append(apps, values...)
		case labelOwner:
			owner = values[0]
		}
	}

	slices.Sort(apps)

	return slices.Compact(apps), owner
}

// maxFakeRangePoints bounds the samples the fake makes up for a range query.
const maxFakeRangePoints = 500

// rangeTimes lists the sample times of a range query: start, start+step, ... end.
func rangeTimes(r *http.Request) ([]time.Time, bool) {
	q := r.URL.Query()

	start, errStart := strconv.ParseInt(q.Get("start"), 10, 64)
	end, errEnd := strconv.ParseInt(q.Get("end"), 10, 64)
	step, errStep := strconv.ParseInt(q.Get("step"), 10, 64)

	if errStart != nil || errEnd != nil || errStep != nil || step <= 0 || end < start {
		return nil, false
	}

	var times []time.Time

	for ts := start; ts <= end && len(times) < maxFakeRangePoints; ts += step {
		times = append(times, time.Unix(ts, 0))
	}

	return times, true
}

func rangeSeries(name, app, owner string, times []time.Time) map[string]any {
	values := make([]any, 0, len(times))
	for _, at := range times {
		values = append(values, []any{at.Unix(), "1"})
	}

	return map[string]any{
		"metric": map[string]any{"__name__": name, labelApp: app, labelOwner: owner},
		"values": values,
	}
}

func series(name, app, owner string, at time.Time) map[string]any {
	return map[string]any{
		"metric": map[string]any{"__name__": name, labelApp: app, labelOwner: owner},
		keyValue: []any{at.Unix(), "1"},
	}
}

// warpScriptPattern matches the fixed script the client sends: a read token, an
// organisation id, a start, an end and one macro call. Anything else is a bad
// request, so a test notices a script that grew a statement.
var warpScriptPattern = regexp.MustCompile(`^'([A-Za-z0-9._~+/=-]+)' '([A-Za-z0-9_-]+)' '([^' ]+)' '([^' ]+)' (@clevercloud/(?:app|addon)_consumption)$`)

const (
	macroApp   = "@clevercloud/app_consumption"
	macroAddon = "@clevercloud/addon_consumption"
)

// handleWarpExec is POST /promql/api/v0/exec (GUESS, like the PromQL route). The
// stats token travels in the script. It answers one entry per resource of the
// token's organisation that has usage, keyed by resource id, and adds the
// foreign series of WithForeignSeries so a test can check the client's filter.
func (s *Server) handleWarpExec(w http.ResponseWriter, body []byte) {
	m := warpScriptPattern.FindStringSubmatch(strings.TrimSpace(string(body)))
	if m == nil {
		writeError(w, http.StatusBadRequest, "unsupported script")

		return
	}

	token, org, macro := m[1], m[2], m[5]

	s.mu.Lock()
	state, known := s.metricsTokens[token]
	o := s.orgs[org]
	s.mu.Unlock()

	if !known || time.Now().After(state.expires) || state.org != org {
		writeError(w, http.StatusUnauthorized, "invalid or expired metrics token")

		return
	}

	entries := map[string]any{}

	s.mu.Lock()
	if o != nil {
		switch macro {
		case macroApp:
			for _, a := range o.apps {
				if a.UsageSeconds > 0 {
					entries[a.ID] = a.UsageSeconds
				}
			}
		case macroAddon:
			for _, a := range o.addons {
				if a.UsageSeconds > 0 {
					entries[a.ID] = a.UsageSeconds
				}
			}
		}
	}
	s.mu.Unlock()

	if s.cfg.foreignSeries {
		entries[ForeignAppID] = 1.0
	}

	writeJSON(w, http.StatusOK, []any{[]any{entries}})
}
