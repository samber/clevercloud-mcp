// Package clevertest is a fake Clever Cloud API for tests. It runs on httptest,
// verifies every OAuth 1.0a signature with the signer's own algorithm, serves the
// operations of clever.Operations from in-memory data, and records every request
// so a test can assert what a caller sent and what it was told.
//
// Some shapes are guesses because Clever Cloud's OpenAPI file does not describe
// them: the stats token answer, the PromQL answer and the log event's JSON data.
// They are marked "GUESS" where they are built and listed in the task report, to
// be confirmed at the real-account smoke test.
package clevertest

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
)

const (
	// consumerKey and consumerSecret are the fake's registered OAuth consumer.
	consumerKey    = "clevertest-consumer-key"
	consumerSecret = "clevertest-consumer-secret"

	// maxRequestBody caps what the fake reads of a request body: the real calls
	// carry no body, so anything larger is a bug in the caller.
	maxRequestBody = 1 << 20
	// maxRecordedBody caps the body bytes kept in a Recorded: enough to assert a
	// small form or JSON body without keeping a large upload.
	maxRecordedBody = 4096

	// operationUnmatched is the Recorded operation of a request no route matched.
	operationUnmatched = ""
	// operationAuthorize and operationPromQL name the two routes that are not in
	// clever.Operations: the console's authorize page and the metrics endpoint.
	operationAuthorize = "oauth_authorize"
	operationPromQL    = "promql_query"
	// operationPromQLNames and operationPromQLMetadata name the metric name
	// listing and metadata routes of the same proxy.
	operationPromQLNames    = "promql_names"
	operationPromQLMetadata = "promql_metadata"
	// operationWarp names the WarpScript route of the metrics stack.
	operationWarp = "warp_exec"

	authorizePath = "/v2/oauth/authorize"
	promQLPrefix  = "/promql"
	// warp10Prefix is the root of the fake Warp 10 host: another host than the
	// PromQL proxy on Clever Cloud, another prefix here.
	warp10Prefix  = "/warp10"
	promQLQuery   = promQLPrefix + "/api/v1/query"
	promQLRange   = promQLPrefix + "/api/v1/query_range"
	promQLNames   = promQLPrefix + "/api/v1/label/__name__/values"
	promQLMeta    = promQLPrefix + "/api/v1/metadata"
	warpExecRoute = warp10Prefix + "/api/v0/exec"

	jsonType = "application/json"

	// JSON keys shared by several answers.
	keyName    = "name"
	keyMessage = "message"
	keyType    = "type"
	keyValue   = "value"
	// keyState, keyPrice and keyCreationDate repeat across the views.
	keyState        = "state"
	keyStatus       = "status"
	keyPrice        = "price"
	keyCreationDate = "creationDate"
	// statusClientGone is nginx's convention for a request the client abandoned;
	// it only labels the record, nothing is sent.
	statusClientGone = 499
)

// Recorded is one request the fake received.
type Recorded struct {
	Method   string
	Path     string
	RawQuery string
	// Operation is the clever.Operations name, "oauth_authorize" for the console
	// authorize step, "promql_query" for a metrics query, empty for no route.
	Operation string
	// User is the id of the user the request authenticated as, empty when none.
	User string
	// Status is the answer's status; zero while the request is still running.
	Status int
	// SignatureOK is true when the request carried a valid OAuth signature from a
	// known consumer and token, with a fresh nonce and timestamp. It is false for
	// the authorize and metrics routes, which are not OAuth-signed.
	SignatureOK bool
	// Body is the request body, capped. The Authorization header is never kept.
	Body []byte
}

// Server is the fake Clever Cloud API.
type Server struct {
	t   testing.TB
	cfg config
	ts  *httptest.Server

	// done is closed at cleanup so long-lived handlers return before the test
	// server waits for them.
	done chan struct{}

	// openStreams counts log handlers still running.
	openStreams atomic.Int64

	mu            sync.Mutex
	users         map[string]*user
	userOrder     []string
	orgs          map[string]*orgState
	tokens        map[string]*tokenState
	nonces        map[string]struct{}
	revoked       []string
	metricsTokens map[string]metricsTokenState
	requests      []Recorded
	deploySeq     int
	// createSeq numbers the applications and add-ons created through the API.
	createSeq int
}

// New starts a fake server, closed when the test ends.
func New(tb testing.TB, opts ...Option) *Server {
	tb.Helper()

	s := &Server{
		t:             tb,
		cfg:           newConfig(opts),
		done:          make(chan struct{}),
		users:         map[string]*user{},
		orgs:          map[string]*orgState{},
		tokens:        map[string]*tokenState{},
		nonces:        map[string]struct{}{},
		metricsTokens: map[string]metricsTokenState{},
	}

	s.ts = httptest.NewServer(s)

	var once sync.Once

	tb.Cleanup(func() {
		once.Do(func() { close(s.done) })
		s.ts.Close()
	})

	return s
}

// URL is the base URL of the fake, without a trailing slash.
func (s *Server) URL() string { return s.ts.URL }

// PromQLURL is the base URL of the PromQL-style endpoint; a query goes to
// PromQLURL() + "/api/v1/query".
func (s *Server) PromQLURL() string { return s.ts.URL + promQLPrefix }

// Warp10URL is the base URL of the Warp 10 endpoint; a script goes to
// Warp10URL() + "/api/v0/exec".
func (s *Server) Warp10URL() string { return s.ts.URL + warp10Prefix }

// Consumer is the OAuth consumer the fake accepts.
func (*Server) Consumer() clever.Consumer {
	return clever.Consumer{Key: consumerKey, Secret: consumerSecret}
}

// Requests returns a copy of every request received so far, oldest first.
func (s *Server) Requests() []Recorded {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]Recorded, len(s.requests))
	for i, r := range s.requests {
		r.Body = bytes.Clone(r.Body)
		out[i] = r
	}

	return out
}

// RevokedTokens returns a copy of the access tokens revoked through
// DELETE /v2/self/tokens/{token}, in order.
func (s *Server) RevokedTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.revoked...)
}

// OpenStreams is the number of log streams whose handler is still running; a
// test uses it to see that a client disconnect released the handler.
func (s *Server) OpenStreams() int { return int(s.openStreams.Load()) }

// call is one request being served, after authentication.
type call struct {
	s      *Server
	w      http.ResponseWriter
	r      *http.Request
	op     clever.Op
	params map[string]string
	userID string
	auth   authResult
	// body is the request body, capped at maxRequestBody.
	body []byte
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody))
	if err != nil {
		http.Error(w, "unreadable body", http.StatusBadRequest)

		return
	}

	idx := s.record(Recorded{
		Method:   r.Method,
		Path:     r.URL.Path,
		RawQuery: r.URL.RawQuery,
		Body:     bytes.Clone(body[:min(len(body), maxRecordedBody)]),
	})

	sw := &statusWriter{ResponseWriter: w, onStatus: func(code int) {
		s.update(idx, func(rec *Recorded) { rec.Status = code })
	}}

	if !s.wait(r, s.cfg.delay[r.URL.Path]) {
		s.update(idx, func(rec *Recorded) { rec.Status = statusClientGone })

		return
	}

	s.route(sw, r, body, idx)
}

// route authenticates the request, applies the fault options and dispatches it.
func (s *Server) route(w *statusWriter, r *http.Request, body []byte, idx int) {
	// The authorize page and the metrics endpoints are not OAuth-signed.
	if s.routeUnsigned(w, r, body, idx) {
		return
	}

	op, params, matched := matchOperation(r.Method, r.URL.EscapedPath())
	if matched {
		op, params = statsResourceOp(op, params)
	}

	name := operationUnmatched

	if matched {
		name = op.Name
	}

	auth := s.authenticate(r, body, name)

	s.update(idx, func(rec *Recorded) {
		rec.Operation, rec.SignatureOK, rec.User = name, auth.ok, auth.userID
	})

	if s.fault(w, r, body) {
		return
	}

	switch {
	case !auth.ok:
		writeError(w, http.StatusUnauthorized, "invalid OAuth signature or token")
	case !matched:
		writeError(w, http.StatusNotFound, "no such route")
	default:
		if code, lost := s.cfg.appliedFailure[r.Method+" "+r.URL.Path]; lost {
			// The change is applied, the answer is lost: what a timeout after the
			// request reached Clever Cloud looks like to the caller.
			s.dispatch(&call{s: s, w: httptest.NewRecorder(), r: r, op: op, params: params, userID: auth.userID, auth: auth, body: body})
			writeError(w, code, "injected failure after the change was applied")

			return
		}

		s.dispatch(&call{s: s, w: w, r: r, op: op, params: params, userID: auth.userID, auth: auth, body: body})
	}
}

// fault answers a request the options say to fail; it reports whether it did.
func (s *Server) fault(w http.ResponseWriter, r *http.Request, body []byte) bool {
	if code, echo := s.cfg.echoStatus[r.Method+" "+r.URL.Path]; echo {
		writeError(w, code, string(body))

		return true
	}

	if answer, has := s.cfg.body[r.URL.Path]; has {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		_, _ = io.WriteString(w, answer) // a failed write to a test client surfaces as its own error.

		return true
	}

	code, ok := s.cfg.methodStatus[r.Method+" "+r.URL.Path]
	if !ok {
		code, ok = s.cfg.status[r.URL.Path]
	}

	if !ok {
		return false
	}

	if secs, has := s.cfg.retryAfter[r.URL.Path]; has {
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}

	writeError(w, code, "injected failure")

	return true
}

// wait sleeps d, ending early when the client or the server goes away; it
// reports whether the request should still be answered.
func (s *Server) wait(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return true
	}

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-r.Context().Done():
		return false
	case <-s.done:
		return false
	}
}

func (s *Server) record(rec Recorded) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.requests = append(s.requests, rec)

	return len(s.requests) - 1
}

func (s *Server) update(idx int, fn func(*Recorded)) {
	s.mu.Lock()
	defer s.mu.Unlock()

	fn(&s.requests[idx])
}

// statusWriter reports the status of an answer and passes flushes through, which
// the log streams need.
type statusWriter struct {
	http.ResponseWriter
	onStatus func(int)
	wrote    bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.wrote = true
		w.onStatus(code)
	}

	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}

	return w.ResponseWriter.Write(p) //nolint:wrapcheck // a transparent wrapper must return the inner error unchanged.
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// writeJSON answers status with v as JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "cannot encode the answer", http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", jsonType)
	w.WriteHeader(status)

	// A failed write means the client is gone; there is no one to tell.
	_, _ = w.Write(data)
}

// errorAnswer is Clever Cloud's error message shape: id, type, message.
func errorAnswer(status int, message string) (int, any) {
	return status, map[string]any{"id": status, keyType: "error", keyMessage: message}
}

func writeError(w http.ResponseWriter, status int, message string) {
	code, body := errorAnswer(status, message)
	writeJSON(w, code, body)
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err //nolint:wrapcheck // the caller reports it as an internal error.
	}

	return hex.EncodeToString(b), nil
}

// routeUnsigned serves the routes that are not in clever.Operations and carry no
// OAuth signature: the console's authorize page and the two metrics endpoints. It
// reports whether it handled the request.
func (s *Server) routeUnsigned(w *statusWriter, r *http.Request, body []byte, idx int) bool {
	var (
		operation string
		serve     func()
	)

	switch {
	case r.URL.Path == authorizePath && r.Method == http.MethodGet:
		operation, serve = operationAuthorize, func() { s.handleAuthorize(w, r) }
	case r.URL.Path == warpExecRoute && r.Method == http.MethodPost:
		operation, serve = operationWarp, func() { s.handleWarpExec(w, body) }
	case (r.URL.Path == promQLQuery || r.URL.Path == promQLRange) && r.Method == http.MethodGet:
		operation, serve = operationPromQL, func() { s.handlePromQL(w, r) }
	case r.URL.Path == promQLNames && r.Method == http.MethodGet:
		operation, serve = operationPromQLNames, func() { s.handleMetricNames(w, r) }
	case r.URL.Path == promQLMeta && r.Method == http.MethodGet:
		operation, serve = operationPromQLMetadata, func() { s.handleMetricMetadata(w, r) }
	default:
		return false
	}

	s.update(idx, func(rec *Recorded) { rec.Operation = operation })

	if !s.fault(w, r, nil) {
		serve()
	}

	return true
}

// matchOperation finds the clever.Operations entry for a request, with the
// decoded path parameters. clever's own matcher is unexported; this one follows
// the same rule: equal segment count, equal literals, non-empty values.
func matchOperation(method, escapedPath string) (clever.Op, map[string]string, bool) {
	segs := strings.Split(strings.Trim(escapedPath, "/"), "/")

	for _, op := range clever.Operations {
		if op.Method != method {
			continue
		}

		if params, ok := matchTemplate(op.PathTemplate, segs); ok {
			return op, params, true
		}
	}

	return clever.Op{}, nil, false
}

// statsResourceOp tells the two stats-token resource routes apart. They are one
// Clever Cloud route, /resources/{id}/tokens/read, so matchOperation returns the
// application one for both: an id without the application prefix is an add-on.
func statsResourceOp(op clever.Op, params map[string]string) (clever.Op, map[string]string) {
	const appPrefix = "app_"

	id, isApp := params["appId"]
	if op.Name != "stats_token_app" || !isApp || strings.HasPrefix(id, appPrefix) {
		return op, params
	}

	for _, o := range clever.Operations {
		if o.Name == "stats_token_addon" {
			return o, map[string]string{o.OrgParam: params[o.OrgParam], o.ResourceParam: id}
		}
	}

	return op, params
}

func matchTemplate(template string, segs []string) (map[string]string, bool) {
	tsegs := strings.Split(strings.Trim(template, "/"), "/")
	if len(tsegs) != len(segs) {
		return nil, false
	}

	params := map[string]string{}

	for i, ts := range tsegs {
		if name, isParam := strings.CutPrefix(ts, "{"); isParam {
			value, err := url.PathUnescape(segs[i])
			if err != nil || value == "" {
				return nil, false
			}

			params[strings.TrimSuffix(name, "}")] = value

			continue
		}

		if ts != segs[i] {
			return nil, false
		}
	}

	return params, true
}
