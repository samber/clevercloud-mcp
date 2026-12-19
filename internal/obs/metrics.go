// Package obs holds the Prometheus metrics of the server and the per-call
// recorder that carries the last Clever Cloud HTTP status of a tool call to its
// log line. Metric labels never carry user or client identifiers (spec §12).
package obs

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
)

const (
	// namespace prefixes every metric name, so they group under one prefix
	// in a shared Prometheus.
	namespace = "clevercloud_mcp"

	// Label names; spec §12 forbids any user or client label.
	labelTool      = "tool"
	labelStatus    = "status"
	labelOperation = "operation"
	labelKind      = "kind"
	labelResult    = "result"
	labelMode      = "mode"
	labelMethod    = "method"
	labelScope     = "scope"
	labelReason    = "reason"

	// operationOther groups every request outside clever.Operations (the
	// metrics proxy, a path an upstream bug invents), so an unexpected path can
	// never add a label value per id.
	operationOther = "other"

	// StreamServerCap is the reason of a listen stream refused because the
	// server-wide cap was reached.
	StreamServerCap = "server_cap"
	// StreamUserCap is the reason of a listen stream refused because the
	// account already holds its maximum.
	StreamUserCap = "user_cap"

	// Status classes of upstream_calls_total: the HTTP status in hundreds, so
	// the label set stays at six values. 1xx and anything above 5xx are folded
	// into statusClassOther.
	statusClass2xx   = "2xx"
	statusClass3xx   = "3xx"
	statusClass4xx   = "4xx"
	statusClass5xx   = "5xx"
	statusClassNone  = "none"
	statusClassOther = "other"
	// httpClassDivisor turns a status code into its hundreds digit.
	httpClassDivisor = 100
)

// ToolStatuses are the values of the status label of tool_calls_total. The
// tools package owns the strings; its tests keep them equal to this list, and
// docs/self-hosting.md lists them.
var ToolStatuses = []string{"ok", "error", "rate_limited", "canceled", "invalid_input", "refused"}

// RateKinds are the values of the kind label of rate_limited_total: a user's
// read or write budget, the instance's global budget, or an upstream 429.
var RateKinds = []string{"read", "write", "global", "upstream"}

// StreamRefusals are the values of the reason label of streams_refused_total.
var StreamRefusals = []string{StreamServerCap, StreamUserCap}

// Metrics records tool calls, Clever Cloud API calls, rate-limit rejections and
// OAuth grants. Every method is a no-op on a nil *Metrics, so metrics stay
// optional for callers.
type Metrics struct {
	toolCalls     *prometheus.CounterVec
	toolDuration  *prometheus.HistogramVec
	upstreamCalls *prometheus.CounterVec
	upstreamTime  *prometheus.HistogramVec
	rateLimited   *prometheus.CounterVec
	grants        *prometheus.CounterVec

	inFlight            prometheus.Gauge
	maxInFlightRequests prometheus.Gauge
	refused             prometheus.Counter

	batchRefused   prometheus.Counter
	streams        prometheus.Gauge
	streamsRefused *prometheus.CounterVec
	streamsExpired prometheus.Counter

	clientAuth       *prometheus.CounterVec
	keySetFetches    *prometheus.CounterVec
	documentsRefused *prometheus.CounterVec

	// f holds the metrics of the features behind the tools (features.go).
	f featureMetrics
	d databaseMetrics
}

// NewMetrics creates the metrics and registers them on reg. It panics when a
// metric is already registered on reg, which only a wiring bug can cause.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		toolCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "tool_calls_total",
			Help:      "MCP tool calls by tool and status (ok, error, rate_limited, canceled, invalid_input, refused).",
		}, []string{labelTool, labelStatus}),
		toolDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace,
			Name:      "tool_call_duration_seconds",
			Help:      "MCP tool call latency by tool.",
			// Default buckets (5 ms to 10 s) cover one to a few Clever Cloud round
			// trips, auto-paginated lists included.
			Buckets: prometheus.DefBuckets,
		}, []string{labelTool}),
		upstreamCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "upstream_calls_total",
			Help:      "Clever Cloud API requests by operation and HTTP status class (none without a response).",
		}, []string{labelOperation, labelStatus}),
		upstreamTime: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace,
			Name:      "upstream_call_duration_seconds",
			Help:      "Clever Cloud API request latency by operation.",
			// Default buckets (5 ms to 10 s) match single Clever Cloud round trips.
			Buckets: prometheus.DefBuckets,
		}, []string{labelOperation}),
		rateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "rate_limited_total",
			Help:      "Tool calls refused by a rate limit, by kind (read, write, global, upstream).",
		}, []string{labelKind}),
		grants: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "oauth_grants_total",
			Help:      "Access tokens issued to MCP clients, by grant type.",
		}, []string{labelKind}),
		clientAuth: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "oauth_client_auth_total",
			Help:      "Client authentications at the token and revocation endpoints, by result.",
		}, []string{labelResult}),
		keySetFetches: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "oauth_key_set_fetches_total",
			Help:      "Fetches of private_key_jwt clients' key sets (jwks_uri), by result.",
		}, []string{labelResult}),
		documentsRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "oauth_documents_refused_total",
			Help:      "Client ID Metadata Documents refused, by reason.",
		}, []string{labelReason}),
	}
	m.inFlight = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "requests_in_flight",
		Help:      "Requests the main listener is serving now, long-lived streams included.",
	})
	m.maxInFlightRequests = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "requests_in_flight_max",
		Help:      "Most requests the main listener serves at once (--max-in-flight-requests).",
	})
	m.refused = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "requests_refused_total",
		Help:      "HTTP requests refused with 503 because --max-in-flight-requests were already running.",
	})

	m.batchRefused = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "batch_requests_refused_total",
		Help:      "MCP requests answered 400 because their body was a JSON-RPC batch.",
	})
	m.streams = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "streams_in_flight",
		Help:      "subscriptions/listen streams open now, capped by --max-in-flight-streams.",
	})
	m.streamsRefused = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "streams_refused_total",
		Help:      "subscriptions/listen streams refused, by reason (server_cap, user_cap).",
	}, []string{labelReason})
	m.streamsExpired = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "streams_expired_total",
		Help:      "subscriptions/listen streams ended by --max-stream-lifetime.",
	})

	reg.MustRegister(m.toolCalls, m.toolDuration, m.upstreamCalls, m.upstreamTime, m.rateLimited,
		m.grants, m.inFlight, m.maxInFlightRequests, m.refused, m.clientAuth, m.keySetFetches, m.documentsRefused,
		m.batchRefused, m.streams, m.streamsRefused, m.streamsExpired)
	m.f = newFeatureMetrics(reg)
	m.d = newDatabaseMetrics(reg)

	return m
}

// ToolCall records one finished tool call.
func (m *Metrics) ToolCall(tool, status string, d time.Duration) {
	if m == nil {
		return
	}

	m.toolCalls.WithLabelValues(tool, status).Inc()
	m.toolDuration.WithLabelValues(tool).Observe(d.Seconds())
}

// UpstreamCall records one Clever Cloud API request; operation is a
// clever.Operations name or operationOther, code is 0 without a response.
func (m *Metrics) UpstreamCall(operation string, code int, d time.Duration) {
	if m == nil {
		return
	}

	m.upstreamCalls.WithLabelValues(operation, statusClass(code)).Inc()
	m.upstreamTime.WithLabelValues(operation).Observe(d.Seconds())
}

// statusClass is the label of an HTTP status: its hundreds ("2xx"), "none"
// for 0 (no response), "other" for anything outside 2xx to 5xx.
func statusClass(code int) string {
	if code == 0 {
		return statusClassNone
	}

	if class, ok := hundredsClass[code/httpClassDivisor]; ok {
		return class
	}

	return statusClassOther
}

// hundredsClass maps the hundreds digit of a status code to its class label.
var hundredsClass = map[int]string{
	2: statusClass2xx, 3: statusClass3xx, 4: statusClass4xx, 5: statusClass5xx,
}

// RateLimited records one rate-limit refusal.
func (m *Metrics) RateLimited(kind string) {
	if m == nil {
		return
	}

	m.rateLimited.WithLabelValues(kind).Inc()
}

// Grant records one access token issued with the given grant type.
func (m *Metrics) Grant(kind string) {
	if m == nil {
		return
	}

	m.grants.WithLabelValues(kind).Inc()
}

// RequestStarted counts one more request being served.
func (m *Metrics) RequestStarted() {
	if m == nil {
		return
	}

	m.inFlight.Inc()
}

// RequestFinished counts one request less being served.
func (m *Metrics) RequestFinished() {
	if m == nil {
		return
	}

	m.inFlight.Dec()
}

// SetMaxInFlight records the configured in-flight limit, so a dashboard can
// show saturation as requests_in_flight / requests_in_flight_max.
func (m *Metrics) SetMaxInFlight(limit int) {
	if m == nil {
		return
	}

	m.maxInFlightRequests.Set(float64(limit))
}

// RequestRefused records one HTTP request refused by the in-flight cap.
func (m *Metrics) RequestRefused() {
	if m == nil {
		return
	}

	m.refused.Inc()
}

// BatchRefused records one request refused because its body was a JSON-RPC batch.
func (m *Metrics) BatchRefused() {
	if m == nil {
		return
	}

	m.batchRefused.Inc()
}

// StreamStarted records one subscriptions/listen stream admitted.
func (m *Metrics) StreamStarted() {
	if m == nil {
		return
	}

	m.streams.Inc()
}

// StreamFinished records one admitted stream ending, whatever the cause.
func (m *Metrics) StreamFinished() {
	if m == nil {
		return
	}

	m.streams.Dec()
}

// StreamRefused records one stream refused; reason is StreamServerCap or StreamUserCap.
func (m *Metrics) StreamRefused(reason string) {
	if m == nil {
		return
	}

	m.streamsRefused.WithLabelValues(reason).Inc()
}

// StreamExpired records one stream ended by the maximum stream lifetime.
func (m *Metrics) StreamExpired() {
	if m == nil {
		return
	}

	m.streamsExpired.Inc()
}

// Auth returns the recorder the authorization server reports to,
// mapped onto these metrics. On a nil *Metrics it records nothing.
func (m *Metrics) Auth() mcpauth.Metrics { return authMetrics{m: m} }

// authMetrics is the mcpauth.Metrics view of Metrics. The label values are
// the package's own fixed sets.
type authMetrics struct{ m *Metrics }

var _ mcpauth.Metrics = authMetrics{}

// ClientAuth implements mcpauth.Metrics.
func (a authMetrics) ClientAuth(result string) {
	if a.m == nil {
		return
	}

	a.m.clientAuth.WithLabelValues(result).Inc()
}

// KeySetFetch implements mcpauth.Metrics.
func (a authMetrics) KeySetFetch(result string) {
	if a.m == nil {
		return
	}

	a.m.keySetFetches.WithLabelValues(result).Inc()
}

// DocumentRefused implements mcpauth.Metrics.
func (a authMetrics) DocumentRefused(reason string) {
	if a.m == nil {
		return
	}

	a.m.documentsRefused.WithLabelValues(reason).Inc()
}

// Grant implements mcpauth.Metrics; kind is mcpauth.GrantAuthorizationCode
// or mcpauth.GrantRefreshToken. It counts on the same series as Metrics.Grant.
func (a authMetrics) Grant(kind string) { a.m.Grant(kind) }

// Transport wraps base (http.DefaultTransport when nil) so every Clever Cloud
// round trip is counted by operation and status class, and its status is
// recorded for the enclosing tool call's log line. It works on a nil *Metrics
// too, so the log line keeps its Clever Cloud status without metrics. Retries
// made by the Clever Cloud client are separate round trips: the last one's
// status wins.
func (m *Metrics) Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}

	return &recordingTransport{base: base, metrics: m}
}

type recordingTransport struct {
	base    http.RoundTripper
	metrics *Metrics
}

// RoundTrip implements http.RoundTripper.
func (t *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := t.base.RoundTrip(req)

	code := 0
	if err == nil {
		code = resp.StatusCode
	}

	t.metrics.UpstreamCall(operationLabel(req.Method, req.URL.EscapedPath()), code, time.Since(start))
	RecordUpstreamStatus(req.Context(), code)

	return resp, err //nolint:wrapcheck // a RoundTripper must return the base error unchanged
}

// operationLabel is the metric label of a request: its clever.Operations name,
// operationOther when it matches none. Ids live in path parameters the match
// drops, so the label set stays bounded.
func operationLabel(method, escapedPath string) string {
	if name, ok := clever.OperationName(method, escapedPath); ok {
		return name
	}

	return operationOther
}

// callRecorderKey keys the per-call recorder in a context.
type callRecorderKey struct{}

// callRecorder holds the HTTP status of the last Clever Cloud request of one tool
// call. Atomic because a tool may call Clever Cloud from several goroutines.
type callRecorder struct{ status atomic.Int64 }

// WithCallRecorder returns a context that records Clever Cloud statuses, and a
// function reading the last recorded one (0 when Clever Cloud was not called).
func WithCallRecorder(ctx context.Context) (context.Context, func() int) {
	rec := &callRecorder{}
	return context.WithValue(ctx, callRecorderKey{}, rec), func() int { return int(rec.status.Load()) }
}

// RecordUpstreamStatus stores code as the last Clever Cloud status of the tool call
// in ctx; it does nothing outside a tool call.
func RecordUpstreamStatus(ctx context.Context, code int) {
	if rec, ok := ctx.Value(callRecorderKey{}).(*callRecorder); ok {
		rec.status.Store(int64(code))
	}
}
