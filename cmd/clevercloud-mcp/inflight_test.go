package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/samber/clevercloud-mcp/internal/obs"
)

// blockingHandler holds every request until release is closed, and reports each
// start on started.
type blockingHandler struct {
	started chan struct{}
	release chan struct{}
}

func newBlockingHandler() *blockingHandler {
	return &blockingHandler{started: make(chan struct{}, 16), release: make(chan struct{})}
}

func (b *blockingHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	b.started <- struct{}{}

	<-b.release
	w.WriteHeader(http.StatusOK)
}

// fetchAsync sends GET url and delivers the response status.
func fetchAsync(t *testing.T, url string) <-chan int {
	t.Helper()

	status := make(chan int, 1)

	go func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if err != nil {
			t.Error(err)

			status <- 0

			return
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)

			status <- 0

			return
		}

		_ = resp.Body.Close()
		status <- resp.StatusCode
	}()

	return status
}

// get sends GET url and returns the status and the Retry-After header; it
// closes the body itself.
func get(t *testing.T, url string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	return resp.StatusCode, resp.Header.Get("Retry-After")
}

// metricValue returns the value of the gauge or counter name in reg whose
// label set holds label=value (any series when label is empty); it fails the
// test when the metric is absent.
func metricValue(t *testing.T, reg *prometheus.Registry, name, label, value string) float64 {
	t.Helper()

	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range families {
		if f.GetName() != name {
			continue
		}

		for _, m := range f.GetMetric() {
			if label != "" {
				matched := false

				for _, l := range m.GetLabel() {
					matched = matched || (l.GetName() == label && l.GetValue() == value)
				}

				if !matched {
					continue
				}
			}

			if g := m.GetGauge(); g != nil {
				return g.GetValue()
			}

			return m.GetCounter().GetValue()
		}
	}

	t.Fatalf("metric %s{%s=%q} not found", name, label, value)

	return 0
}

func TestInFlightCapped_RefusesAboveLimit(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	metrics := obs.NewMetrics(reg)
	inner := newBlockingHandler()
	f := newInFlight()
	srv := httptest.NewServer(f.capped(inner, 2, metrics))
	t.Cleanup(srv.Close)

	// Limit - 1, then limit: both are served.
	first := fetchAsync(t, srv.URL)

	<-inner.started

	second := fetchAsync(t, srv.URL)

	<-inner.started

	if got := metricValue(t, reg, "clevercloud_mcp_in_flight_requests", "", ""); got != 2 {
		t.Errorf("in_flight_requests = %v, want 2", got)
	}

	// Limit + 1: refused with a retry hint, handler never reached.
	status, retryAfter := get(t, srv.URL)
	if status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", status)
	}

	if retryAfter != busyRetryAfter {
		t.Errorf("Retry-After = %q, want %q", retryAfter, busyRetryAfter)
	}

	if n := f.count(); n != 2 {
		t.Errorf("count = %d after a refusal, want 2 (a refusal must not leak a slot)", n)
	}

	if got := metricValue(t, reg, "clevercloud_mcp_requests_rejected_total", "reason", obs.RejectInFlightLimit); got != 1 {
		t.Errorf("requests_rejected_total = %v, want 1", got)
	}

	close(inner.release)

	if s := <-first; s != http.StatusOK {
		t.Errorf("first status = %d", s)
	}

	if s := <-second; s != http.StatusOK {
		t.Errorf("second status = %d", s)
	}

	// A slot is free again.
	if status, _ := get(t, srv.URL); status != http.StatusOK {
		t.Errorf("after release status = %d, want 200", status)
	}

	if got := metricValue(t, reg, "clevercloud_mcp_in_flight_requests", "", ""); got != 0 {
		t.Errorf("in_flight_requests = %v after all ended, want 0", got)
	}
}

func TestInFlightCapped_NilMetrics(t *testing.T) {
	t.Parallel()

	f := newInFlight()
	srv := httptest.NewServer(f.capped(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), 1, nil))
	t.Cleanup(srv.Close)

	if status, _ := get(t, srv.URL); status != http.StatusOK {
		t.Errorf("status = %d, want 200", status)
	}
}

func TestInFlightBegin_NoLimit(t *testing.T) {
	t.Parallel()

	f := newInFlight()

	for range 5 {
		if !f.begin(noLimit) {
			t.Fatal("begin(noLimit) refused a request")
		}
	}

	if n := f.count(); n != 5 {
		t.Errorf("count = %d, want 5", n)
	}
}
