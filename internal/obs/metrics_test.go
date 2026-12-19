package obs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/samber/clevercloud-mcp/internal/mcpauth"
)

// metricPrefix is the required prefix of every metric name.
const metricPrefix = "clevercloud_mcp_"

func exercise(m *Metrics) {
	m.ToolCall("list_trending", "ok", 30*time.Millisecond)
	m.UpstreamCall("list_applications", 200, 20*time.Millisecond)
	m.RateLimited("write")
	m.Grant("authorization_code")
	m.BatchRefused()
	m.StreamStarted()
	m.StreamFinished()
	m.StreamRefused(StreamServerCap)
	m.StreamRefused(StreamUserCap)
	m.StreamExpired()
}

func TestMetrics_NoUserLabels(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	exercise(NewMetrics(reg))

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	if len(families) == 0 {
		t.Fatal("no metric gathered")
	}

	allowed := map[string]bool{labelTool: true, labelStatus: true, labelOperation: true, labelKind: true, labelReason: true}

	for _, f := range families {
		if !strings.HasPrefix(f.GetName(), metricPrefix) {
			t.Errorf("metric %q lacks prefix %q", f.GetName(), metricPrefix)
		}

		for _, metric := range f.GetMetric() {
			for _, l := range metric.GetLabel() {
				name := strings.ToLower(l.GetName())
				if strings.HasPrefix(name, "user") || strings.HasPrefix(name, "client") {
					t.Errorf("metric %q has identifying label %q", f.GetName(), l.GetName())
				}

				if !allowed[l.GetName()] {
					t.Errorf("metric %q has unexpected label %q", f.GetName(), l.GetName())
				}
			}
		}
	}
}

func TestMetrics_Values(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	exercise(m)
	m.UpstreamCall("list_applications", 0, time.Millisecond)

	if got := testutil.ToFloat64(m.toolCalls.WithLabelValues("list_trending", "ok")); got != 1 {
		t.Errorf("tool calls = %v, want 1", got)
	}

	if got := testutil.ToFloat64(m.upstreamCalls.WithLabelValues("list_applications", statusClass2xx)); got != 1 {
		t.Errorf("upstream calls 2xx = %v, want 1", got)
	}

	if got := testutil.ToFloat64(m.upstreamCalls.WithLabelValues("list_applications", "none")); got != 1 {
		t.Errorf("upstream calls none = %v, want 1", got)
	}

	if got := testutil.ToFloat64(m.rateLimited.WithLabelValues("write")); got != 1 {
		t.Errorf("rate limited = %v, want 1", got)
	}

	if got := testutil.ToFloat64(m.grants.WithLabelValues("authorization_code")); got != 1 {
		t.Errorf("grants = %v, want 1", got)
	}
}

func TestMetrics_NilIsNoop(t *testing.T) {
	t.Parallel()

	var m *Metrics
	exercise(m)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	ctx, status := WithCallRecorder(t.Context())
	doGet(ctx, t, &http.Client{Transport: m.Transport(nil)}, srv.URL+"/v2/organisations")

	if got := status(); got != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 recorded without metrics", got)
	}
}

func TestCallRecorder(t *testing.T) {
	t.Parallel()

	// Outside a tool call, recording must not panic.
	RecordUpstreamStatus(context.Background(), 500)

	ctx, status := WithCallRecorder(context.Background())
	if got := status(); got != 0 {
		t.Fatalf("status before any call = %d, want 0", got)
	}

	RecordUpstreamStatus(ctx, 200)
	RecordUpstreamStatus(ctx, 429)

	if got := status(); got != 429 {
		t.Fatalf("status = %d, want the last one, 429", got)
	}
}

func TestTransportCountsByOperation(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/applications/") {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	client := &http.Client{Transport: m.Transport(http.DefaultTransport)}

	ctx, status := WithCallRecorder(t.Context())
	doGet(ctx, t, client, srv.URL+"/v2/organisations")
	doGet(ctx, t, client, srv.URL+"/v2/organisations/orga_1/applications/app_1")
	doGet(ctx, t, client, srv.URL+"/secret-path/abc")

	// The last request answered 200.
	if got := status(); got != http.StatusOK {
		t.Errorf("recorded status = %d, want the last one, 200", got)
	}

	checks := map[[2]string]float64{
		{"list_organisations", statusClass2xx}: 1,
		{"get_application", statusClass4xx}:    1,
		{operationOther, statusClass2xx}:       1,
	}
	for labels, want := range checks {
		if got := testutil.ToFloat64(m.upstreamCalls.WithLabelValues(labels[0], labels[1])); got != want {
			t.Errorf("upstream calls %v = %v, want %v", labels, got, want)
		}
	}
}

func TestTransportRecordsZeroOnFailure(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	client := &http.Client{Transport: m.Transport(failingTransport{})}

	ctx, status := WithCallRecorder(t.Context())
	RecordUpstreamStatus(ctx, http.StatusOK)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://clever.invalid/v2/organisations", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err == nil {
		closeBody(t, resp)
		t.Fatal("want a transport error")
	}

	if got := status(); got != 0 {
		t.Errorf("status = %d, want 0 without a response", got)
	}

	if got := testutil.ToFloat64(m.upstreamCalls.WithLabelValues("list_organisations", "none")); got != 1 {
		t.Errorf("upstream calls list_organisations/none = %v, want 1", got)
	}
}

func TestOperationLabel(t *testing.T) {
	t.Parallel()

	cases := []struct{ method, path, want string }{
		{http.MethodGet, "/v2/organisations", "list_organisations"},
		{http.MethodGet, "/v2/organisations/orga_1/addons", "list_addons"},
		{http.MethodGet, "/", operationOther},
		{http.MethodGet, "", operationOther},
		{http.MethodPatch, "/v2/organisations", operationOther},
	}
	for _, c := range cases {
		if got := operationLabel(c.method, c.path); got != c.want {
			t.Errorf("operationLabel(%s %q) = %q, want %q", c.method, c.path, got, c.want)
		}
	}
}

func TestStatusClass(t *testing.T) {
	t.Parallel()

	cases := map[int]string{0: statusClassNone, 100: statusClassOther, 200: statusClass2xx, 204: statusClass2xx, 302: statusClass3xx, 404: statusClass4xx, 429: statusClass4xx, 503: statusClass5xx, 600: statusClassOther, -1: statusClassOther}
	for code, want := range cases {
		if got := statusClass(code); got != want {
			t.Errorf("statusClass(%d) = %q, want %q", code, got, want)
		}
	}
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("dial tcp: connection refused")
}

func doGet(ctx context.Context, t *testing.T, client *http.Client, url string) {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	closeBody(t, resp)
}

func closeBody(t *testing.T, resp *http.Response) {
	t.Helper()

	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMetrics_AuthCounts(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	auth := m.Auth()
	auth.ClientAuth("ok")
	auth.KeySetFetch("stale")
	auth.DocumentRefused("status_404")
	auth.Grant(mcpauth.GrantRefreshToken)

	checks := map[string]*prometheus.CounterVec{
		"client auth":       m.clientAuth,
		"key set fetches":   m.keySetFetches,
		"documents refused": m.documentsRefused,
		"grants":            m.grants,
	}
	labels := map[string]string{
		"client auth":       "ok",
		"key set fetches":   "stale",
		"documents refused": "status_404",
		"grants":            mcpauth.GrantRefreshToken,
	}

	for name, vec := range checks {
		if got := testutil.ToFloat64(vec.WithLabelValues(labels[name])); got != 1 {
			t.Errorf("%s = %v, want 1", name, got)
		}
	}

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}

	names := map[string]bool{}
	for _, f := range families {
		names[f.GetName()] = true
	}

	for _, want := range []string{
		"clevercloud_mcp_oauth_client_auth_total",
		"clevercloud_mcp_oauth_key_set_fetches_total",
		"clevercloud_mcp_oauth_documents_refused_total",
		"clevercloud_mcp_oauth_grants_total",
	} {
		if !names[want] {
			t.Errorf("metric %s not exposed", want)
		}
	}
}

func TestMetrics_AuthNilSafe(t *testing.T) {
	t.Parallel()

	auth := (*Metrics)(nil).Auth()
	auth.ClientAuth("ok")
	auth.KeySetFetch("stale")
	auth.DocumentRefused("status_404")
	auth.Grant(mcpauth.GrantAuthorizationCode)
}

// TestMetrics_HelpAndLabels pins the help text and label names that
// Prometheus shows for the tool call counter and the three oauth_ counters
// fed by the shared authorization server. docs/self-hosting.md lists the
// same label values.
func TestMetrics_HelpAndLabels(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	m.ToolCall("list_trending", "ok", time.Millisecond)

	auth := m.Auth()
	auth.ClientAuth("ok")
	auth.KeySetFetch("ok")
	auth.DocumentRefused("status_404")

	want := map[string]struct {
		help   string
		labels []string
	}{
		"clevercloud_mcp_tool_calls_total": {
			help:   "MCP tool calls by tool and status (ok, error, rate_limited, canceled, invalid_input, refused).",
			labels: []string{"status", "tool"},
		},
		"clevercloud_mcp_oauth_client_auth_total": {
			help:   "Client authentications at the token and revocation endpoints, by result.",
			labels: []string{"result"},
		},
		"clevercloud_mcp_oauth_key_set_fetches_total": {
			help:   "Fetches of private_key_jwt clients' key sets (jwks_uri), by result.",
			labels: []string{"result"},
		},
		"clevercloud_mcp_oauth_documents_refused_total": {
			help:   "Client ID Metadata Documents refused, by reason.",
			labels: []string{"reason"},
		},
	}

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	seen := map[string]bool{}

	for _, f := range families {
		w, ok := want[f.GetName()]
		if !ok {
			continue
		}

		seen[f.GetName()] = true

		if f.GetHelp() != w.help {
			t.Errorf("%s help = %q, want %q", f.GetName(), f.GetHelp(), w.help)
		}

		for _, metric := range f.GetMetric() {
			var names []string
			for _, l := range metric.GetLabel() {
				names = append(names, l.GetName())
			}

			// Gather sorts label pairs by name.
			if !slices.Equal(names, w.labels) {
				t.Errorf("%s labels = %v, want %v", f.GetName(), names, w.labels)
			}
		}
	}

	for name := range want {
		if !seen[name] {
			t.Errorf("metric %s not gathered", name)
		}
	}
}

func TestMetrics_StreamsAndBatches(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)

	m.StreamStarted()
	m.StreamStarted()
	m.StreamFinished()
	m.StreamRefused(StreamServerCap)
	m.StreamRefused(StreamUserCap)
	m.StreamRefused(StreamUserCap)
	m.StreamExpired()
	m.BatchRefused()

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	got := map[string]float64{}

	for _, f := range families {
		for _, metric := range f.GetMetric() {
			var key strings.Builder

			key.WriteString(f.GetName())

			for _, l := range metric.GetLabel() {
				fmt.Fprintf(&key, "{%s=%s}", l.GetName(), l.GetValue())
			}

			if g := metric.GetGauge(); g != nil {
				got[key.String()] = g.GetValue()
			} else if c := metric.GetCounter(); c != nil {
				got[key.String()] = c.GetValue()
			}
		}
	}

	want := map[string]float64{
		metricPrefix + "streams_in_flight":                        1,
		metricPrefix + "streams_refused_total{reason=server_cap}": 1,
		metricPrefix + "streams_refused_total{reason=user_cap}":   2,
		metricPrefix + "streams_expired_total":                    1,
		metricPrefix + "batch_requests_refused_total":             1,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}

	// A nil Metrics (tests that skip metrics) must not panic.
	var none *Metrics
	none.BatchRefused()
	none.StreamStarted()
	none.StreamFinished()
	none.StreamRefused(StreamUserCap)
	none.StreamExpired()
}
