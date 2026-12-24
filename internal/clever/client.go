package clever

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	// requestTimeout bounds one attempt of a non-streaming call: Clever Cloud
	// answers in well under a second normally, and an assistant waits on us.
	requestTimeout = 30 * time.Second
	// streamTimeout bounds a whole log stream, headers included: Clever Cloud
	// keeps a stream open until its until time when fewer lines exist, and an
	// MCP client gives up near a minute, so the lines read by then are returned
	// with more=true. 20 s leaves room for the env read, the scrub and the answer.
	streamTimeout = 20 * time.Second
	// streamCloseGrace is how long past streamTimeout the stream's context
	// lives: the deadline closes the body first, so the read ends with its
	// events; the context only stops a read the close did not unblock.
	streamCloseGrace = 5 * time.Second
	// maxResponseBytes caps a decoded response: the largest answer (the account
	// summary of a big organisation) stays far below it, and an upstream bug or
	// hostile server must not exhaust memory.
	maxResponseBytes = 8 << 20
	// maxRateLimitRetries bounds the retries after a 429. Two keeps a call under
	// roughly 2 * maxRetryAfterWait while still absorbing one short throttle.
	maxRateLimitRetries = 2
	// maxRetryAfterWait is the longest Retry-After the client waits for itself.
	// A longer wait is returned to the caller (KindRateLimited), who can tell the
	// assistant, instead of holding the tool call open past the MCP client timeout.
	maxRetryAfterWait = 10 * time.Second
	// maxServerRetries bounds the retries of a GET after a 5xx.
	maxServerRetries = 2
	// serverRetryBase is the first backoff after a 5xx; each retry doubles it and
	// adds up to the same amount of random jitter so retries do not synchronise.
	serverRetryBase = 200 * time.Millisecond
	// errorDrainBytes is how much of an error body is read (and dropped) so the
	// connection can be reused; the body itself is never kept.
	errorDrainBytes = 4096

	// defaultUserAgent names this program when the config names no version.
	defaultUserAgent = "clevercloud-mcp"
	acceptJSON       = "application/json"
	acceptEventStrm  = "text/event-stream"
	// contentTypeText is the content type of a WarpScript body.
	contentTypeText = "text/plain; charset=utf-8"
)

// Config configures a Client.
type Config struct {
	// BaseURL is the API root, e.g. https://api.clever-cloud.com (no trailing slash).
	BaseURL string
	// Consumer is the OAuth consumer that signs every request.
	Consumer Consumer
	// HTTP is the transport; nil uses a default client. Its redirect policy and
	// Timeout are overridden: redirects are never followed and timeouts are
	// applied per attempt (none for streams).
	HTTP *http.Client
	// PromQLURL is the root of Clever Cloud's Prometheus-compatible proxy, a path
	// allowed (https://prometheus-c2-warp10-clevercloud-customers.services.clever-cloud.com/prometheus).
	// Empty refuses every metrics query without a request.
	PromQLURL string
	// Warp10URL is the root of the Warp 10 host that runs WarpScript (consumption).
	// Empty refuses every consumption query without a request.
	Warp10URL string
	// UserAgent is the User-Agent of every call, "program/version"; empty selects
	// the program name alone.
	UserAgent string
	// Log receives debug lines (operation name, status, attempt); nil uses slog.Default().
	Log *slog.Logger
	// Now is the clock for request timestamps and the add-on id cache; nil uses
	// time.Now. Tests move it to expire cache entries.
	Now func() time.Time
	// Observer counts wall refusals, add-on lookups and stats token requests;
	// nil drops them.
	Observer Observer
}

// Client calls the allowlisted Clever Cloud operations. Every request goes
// through Client.do.
type Client struct {
	baseURL string
	// promQLURL and warp10URL are the roots of the two metrics hosts, without a
	// trailing slash; empty when not configured.
	promQLURL, warp10URL string
	consumer             Consumer
	userAgent            string
	http                 *http.Client
	log                  *slog.Logger
	observer             Observer
	// stats holds the metrics read tokens, in memory only.
	stats *statsTokenCache

	// Fields below exist so tests can shorten waits and caps.
	timeout          time.Duration
	streamTimeout    time.Duration
	maxResponseBytes int64
	sleep            func(ctx context.Context, d time.Duration) error
	now              func() time.Time
}

// callArgs is everything a call needs beyond its operation.
type callArgs struct {
	// params fills the {placeholders} of the path template (exactly those).
	params map[string]string
	query  url.Values
	body   io.Reader
	// cred signs the request; only the request-token step may leave it empty.
	cred Credentials
	// extra are additional oauth_* parameters (oauth_callback, oauth_verifier).
	extra url.Values
	// header adds request headers (Last-Event-ID, Content-Type); Authorization is always ours.
	header http.Header
	// accept overrides the default Accept header.
	accept string

	// resource and resourceKind name the application or add-on of an operation
	// with Op.ResourceArg; the wall checks them. Ignored by every other operation.
	resource     string
	resourceKind grants.Kind
	// org names the organisation of an operation with Op.OrgArg; the wall checks
	// it. Ignored by every other operation.
	org string

	// grant is the selection the call is checked against. Only a grant-bound
	// UserClient (or its generated-client adapter) sets it; a call to an operation
	// that is not PreGrant and carries none is refused.
	grant *grants.Grant
	// addons resolves add-on ids for the wall; nil means no caching.
	addons *addonCache
	// resolving marks the wall's own add-on detail lookup, which is checked as an
	// organisation-level read instead of as a read of the add-on being resolved.
	resolving bool
}

// New builds a Client.
func New(cfg Config) *Client {
	hc := &http.Client{}

	if cfg.HTTP != nil {
		copied := *cfg.HTTP
		hc = &copied
	}

	// A redirect would resend a signed request to a place the allowlist never saw:
	// hand the 3xx back instead and let do report it.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	hc.Timeout = 0
	// The client is shared by every user: a cookie jar would carry one user's
	// cookies into another's calls.
	hc.Jar = nil

	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	observer := cfg.Observer
	if observer == nil {
		observer = noObserver{}
	}

	base := strings.TrimRight(cfg.BaseURL, "/")

	userAgent := cfg.UserAgent
	if userAgent == "" {
		userAgent = defaultUserAgent
	}

	return &Client{
		userAgent:        userAgent,
		baseURL:          base,
		promQLURL:        strings.TrimRight(cfg.PromQLURL, "/"),
		warp10URL:        strings.TrimRight(cfg.Warp10URL, "/"),
		stats:            newStatsTokenCache(),
		consumer:         cfg.Consumer,
		http:             hc,
		log:              log,
		observer:         observer,
		timeout:          requestTimeout,
		streamTimeout:    streamTimeout,
		maxResponseBytes: maxResponseBytes,
		sleep:            sleepContext,
		now:              now,
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait: %w", ctx.Err())
	}
}

// do is the only place a request to Clever Cloud is built, signed and sent.
// Nothing else may call the HTTP client.
//
// It refuses (KindNotAllowed, before any network call) a request whose method and
// path template match no entry of Operations; the table entry, not op, decides
// everything else. Next comes the wall: unless the operation is PreGrant, the call
// must carry a grant and the grant must allow the operation (see wall); a refusal
// is returned as is, before anything is built or sent. Retries: a 429 with a
// Retry-After that fits maxRetryAfterWait is retried for GET and DELETE (a
// rate-limited request was not processed); a 5xx is retried for GET only, with
// exponential backoff and jitter. A POST or PUT is never retried on a 429, and no
// write is retried on a 5xx, so a redeploy cannot run twice. Every attempt is
// signed afresh. On success the caller owns resp.Body.
func (c *Client) do(ctx context.Context, op Op, a callArgs) (*http.Response, error) {
	entry, ok := lookupOp(op.Method, op.PathTemplate)
	if !ok {
		return nil, &Error{Kind: KindNotAllowed}
	}

	op = entry

	if !op.PreGrant {
		resolved, err := c.wall(ctx, op, a)
		if err != nil {
			class := wallClass(err)
			c.observer.WallRefused(class)
			c.log.DebugContext(ctx, "clever call refused", slog.String("operation", op.Name), slog.String("class", class))

			return nil, err
		}

		a = resolved
	}

	resp, err := c.exchange(ctx, op, a)
	if err != nil {
		return nil, upstreamAuth(op, a, err)
	}

	return resp, nil
}

// exchange builds, signs and sends the request of an operation the wall let
// through, with the retries do documents.
func (c *Client) exchange(ctx context.Context, op Op, a callArgs) (*http.Response, error) {
	// Only the request-token step runs before the user has an access token.
	if a.cred.Token == "" && op.Name != opNameFirstLeg {
		return nil, &Error{Kind: KindUnauthorized}
	}

	path, err := buildPath(op.PathTemplate, a.params)
	if err != nil {
		return nil, &Error{Kind: KindNotAllowed, Cause: err}
	}

	rawURL := c.baseURL + path
	if len(a.query) > 0 {
		rawURL += "?" + a.query.Encode()
	}

	var body []byte

	if a.body != nil {
		if body, err = io.ReadAll(a.body); err != nil {
			return nil, &Error{Kind: KindNotAllowed, Cause: fmt.Errorf("read request body: %w", err)}
		}
	}

	var retries retryCounts

	for attempt := 1; ; attempt++ {
		resp, cancel, err := c.send(ctx, op, rawURL, body, a)
		if err != nil {
			return nil, err
		}

		status := resp.StatusCode
		c.log.DebugContext(ctx, "clever call", slog.String("operation", op.Name), slog.Int("status", status), slog.Int("attempt", attempt))

		if status >= http.StatusOK && status < http.StatusMultipleChoices {
			resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}

			return resp, nil
		}

		retryAfter, hasRetryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), c.now())

		discard(resp.Body)
		cancel()

		// A nil error means: the wait is over, send the request again.
		if err := c.failure(ctx, op.Method, status, retryAfter, hasRetryAfter, &retries); err != nil {
			return nil, err
		}
	}
}

// retryCounts tracks the retries already spent on one call.
type retryCounts struct{ rateLimit, server int }

// failure decides what a non-2xx answer means: it returns nil after waiting
// when the call may be tried again, or the typed error that ends the call.
func (c *Client) failure(ctx context.Context, method string, status int, retryAfter time.Duration, hasRetryAfter bool, n *retryCounts) error {
	idempotent := method == http.MethodGet || method == http.MethodDelete

	switch {
	case status == http.StatusTooManyRequests:
		if idempotent && hasRetryAfter && retryAfter <= maxRetryAfterWait && n.rateLimit < maxRateLimitRetries {
			n.rateLimit++

			return c.wait(ctx, status, retryAfter)
		}

		return &Error{Kind: KindRateLimited, Status: status, RetryAfter: retryAfter}
	case status >= http.StatusInternalServerError:
		if method == http.MethodGet && n.server < maxServerRetries {
			wait := backoff(n.server)
			n.server++

			return c.wait(ctx, status, wait)
		}

		return &Error{Kind: KindUpstream, Status: status}
	case status == http.StatusUnauthorized:
		return &Error{Kind: KindUnauthorized, Status: status}
	case status == http.StatusForbidden:
		return &Error{Kind: KindForbidden, Status: status}
	case status == http.StatusNotFound:
		return &Error{Kind: KindNotFound, Status: status}
	default:
		return &Error{Kind: KindUpstream, Status: status}
	}
}

// wait sleeps before a retry; a cancelled context ends the call.
func (c *Client) wait(ctx context.Context, status int, d time.Duration) error {
	if err := c.sleep(ctx, d); err != nil {
		return &Error{Kind: KindUnreachable, Status: status, Cause: err}
	}

	return nil
}

// send performs one signed attempt. The returned cancel releases the attempt's
// timeout and must be called once the response body is done with.
func (c *Client) send(ctx context.Context, op Op, rawURL string, body []byte, a callArgs) (*http.Response, context.CancelFunc, error) {
	reqCtx, cancel := ctx, context.CancelFunc(func() {})
	if !op.Stream {
		reqCtx, cancel = context.WithTimeout(ctx, c.timeout)
	}

	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(reqCtx, op.Method, rawURL, reader)
	if err != nil {
		cancel()

		return nil, nil, &Error{Kind: KindNotAllowed, Cause: stripURL(err)}
	}

	for name, values := range a.header {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}

	req.Header.Del("Authorization")
	req.Header.Set("User-Agent", c.userAgent)

	switch {
	case a.accept != "":
		req.Header.Set("Accept", a.accept)
	case op.Stream:
		req.Header.Set("Accept", acceptEventStrm)
	case req.Header.Get("Accept") == "":
		req.Header.Set("Accept", acceptJSON)
	}

	nonce, err := NewNonce()
	if err != nil {
		cancel()

		return nil, nil, &Error{Kind: KindUnreachable, Cause: err}
	}

	if err := SignWith(req, c.consumer, a.cred, nonce, c.now(), a.extra); err != nil {
		cancel()

		return nil, nil, &Error{Kind: KindNotAllowed, Cause: err}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		cancel()

		// A timeout here does not prove the request was not applied: a write may
		// have reached Clever Cloud before the answer was lost.
		return nil, nil, &Error{Kind: KindUnreachable, Cause: stripURL(err)}
	}

	return resp, cancel, nil
}

// cancelBody releases the attempt's timeout context when the body is closed.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()

	return err
}

// discard reads a little of an error body so the connection can be reused,
// then closes it. The content is never kept.
func discard(body io.ReadCloser) {
	_, _ = io.CopyN(io.Discard, body, errorDrainBytes) // best effort: the body is dropped either way.
	_ = body.Close()                                   // a close error on a dropped body changes nothing.
}

// backoff returns the wait before server retry number n (0-based): the base
// doubled n times plus the same amount of jitter at most.
func backoff(n int) time.Duration {
	base := serverRetryBase << n

	return base + rand.N(base) //nolint:gosec // G404: jitter only spreads retries, it is not security sensitive.
}

// parseRetryAfter reads a Retry-After header: delay in seconds or an HTTP date.
func parseRetryAfter(h string, now time.Time) (time.Duration, bool) {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0, false
	}

	if secs, err := strconv.ParseInt(h, 10, 64); err == nil {
		if secs < 0 {
			return 0, false
		}

		// Clamp before multiplying so a huge value cannot overflow Duration.
		const maxSeconds = int64(1<<62) / int64(time.Second)
		if secs > maxSeconds {
			secs = maxSeconds
		}

		return time.Duration(secs) * time.Second, true
	}

	if t, err := http.ParseTime(h); err == nil {
		return max(t.Sub(now), 0), true
	}

	return 0, false
}

// buildPath fills template with params. The parameters must be exactly the
// template's placeholders; values are escaped as one path segment, and "." and
// ".." are refused since a client or proxy could resolve them.
func buildPath(template string, params map[string]string) (string, error) {
	segs := strings.Split(template, "/")
	used := 0

	for i, s := range segs {
		name, isParam := strings.CutPrefix(s, "{")
		if !isParam {
			continue
		}

		name = strings.TrimSuffix(name, "}")

		v, ok := params[name]
		if !ok {
			return "", fmt.Errorf("missing path parameter %q", name)
		}

		if v == "" || v == "." || v == ".." {
			return "", fmt.Errorf("unusable value for path parameter %q", name)
		}

		segs[i] = url.PathEscape(v)
		used++
	}

	if used != len(params) {
		return "", errors.New("unexpected path parameters")
	}

	return strings.Join(segs, "/"), nil
}

// readBody reads at most c.maxResponseBytes of resp and closes it.
func (c *Client) readBody(resp *http.Response) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.maxResponseBytes+1))
	closeErr := resp.Body.Close()

	switch {
	case err != nil:
		return nil, &Error{Kind: KindUnreachable, Status: resp.StatusCode, Cause: stripURL(err)}
	case closeErr != nil:
		return nil, &Error{Kind: KindUnreachable, Status: resp.StatusCode, Cause: stripURL(closeErr)}
	case int64(len(data)) > c.maxResponseBytes:
		return nil, &Error{Kind: KindMalformed, Status: resp.StatusCode}
	}

	return data, nil
}

// decodeJSON reads resp (size-capped) into v. The decoder's message is dropped:
// it can quote the body.
func (c *Client) decodeJSON(resp *http.Response, v any) error {
	data, err := c.readBody(resp)
	if err != nil {
		return err
	}

	if err := json.Unmarshal(data, v); err != nil {
		return &Error{Kind: KindMalformed, Status: resp.StatusCode}
	}

	return nil
}

// StreamSSE opens a stream operation through do and reads it with ReadSSE. The
// per-attempt request timeout does not apply; the whole stream, headers
// included, is bounded by c.streamTimeout: at that deadline the body is closed
// and the complete events read so far are returned with more=true (no events
// and an error if the headers had not arrived). The caps are clamped to
// maxLogEvents and maxLogBytes. The body is always closed.
func (c *Client) StreamSSE(ctx context.Context, op Op, a callArgs, maxEvents, maxBytes int) (events []SSEEvent, more bool, lastID string, err error) {
	events, more, lastID, _, err = c.streamSSEStats(ctx, op, a, maxEvents, maxBytes)

	return events, more, lastID, err
}

// streamSSEStats is StreamSSE with the read's stats (bytes consumed, events
// skipped for their size).
func (c *Client) streamSSEStats(ctx context.Context, op Op, a callArgs, maxEvents, maxBytes int) (events []SSEEvent, more bool, lastID string, stats SSEStats, err error) {
	entry, ok := lookupOp(op.Method, op.PathTemplate)
	if !ok || !entry.Stream {
		return nil, false, "", SSEStats{}, &Error{Kind: KindNotAllowed}
	}

	maxEvents = min(maxEvents, maxLogEvents)
	maxBytes = min(maxBytes, maxLogBytes)

	start := time.Now()

	ctx, cancel := context.WithTimeout(ctx, c.streamTimeout+streamCloseGrace)
	defer cancel()

	// The header wait ends at the deadline itself; the grace is for the body.
	// Headers that have not come by the deadline cancel the request; once they
	// have, the timer is stopped, so the body is ended by the close below, which
	// keeps the events read, and not by a cancelled context, which drops them.
	reqCtx, reqCancel := context.WithCancel(ctx)
	defer reqCancel()

	headerTimer := time.AfterFunc(c.streamTimeout, reqCancel)

	resp, err := c.do(reqCtx, entry, a)

	headerTimer.Stop()

	if err != nil {
		return nil, false, "", SSEStats{}, err
	}

	var timedOut atomic.Bool

	deadline := time.AfterFunc(c.streamTimeout-time.Since(start), func() {
		timedOut.Store(true)
		// Unblocks the read: it ends with the complete events read so far.
		_ = resp.Body.Close() // the deferred close reports close errors.
	})

	// Closing after the read unblocks the reading goroutine if ReadSSE returned early.
	defer func() {
		deadline.Stop()
		cancel()

		if cerr := resp.Body.Close(); cerr != nil && err == nil && !timedOut.Load() {
			err = &Error{Kind: KindUnreachable, Cause: stripURL(cerr)}
		}
	}()

	events, more, lastID, stats, err = ReadSSEStats(ctx, resp.Body, maxEvents, maxBytes, maxLogEventBytes)
	if err != nil && timedOut.Load() {
		return events, true, lastID, stats, nil
	}

	if err != nil {
		if _, ok := errors.AsType[*Error](err); !ok {
			err = &Error{Kind: KindUnreachable, Cause: err}
		}

		return events, more, lastID, stats, err
	}

	return events, more, lastID, stats, nil
}

// sendMetrics performs one GET on the PromQL proxy with a stats token as the
// basic-auth password and returns the body of a 2xx answer, size-capped. It is
// the second place a request leaves this package, next to send: the proxy is not
// a Clever Cloud API operation (no OAuth signature, no organisation in its
// path), so the caller (UserClient.ResourceMetrics) checks the grant first. A GET
// is never retried here: the caller asks again on the next tool call.
func (c *Client) sendMetrics(ctx context.Context, token, path string, query url.Values) ([]byte, error) {
	return c.metricsCall(ctx, c.promQLURL, http.MethodGet, path+"?"+query.Encode(), token, "", nil)
}

// sendWarp performs one POST of a fixed WarpScript on the metrics stack and
// returns the body of a 2xx answer, size-capped. The stats token travels inside
// the script, so the script is never logged, never part of an error and never
// retried; the caller (UserClient.Consumption) checks the grant first and builds
// the script from validated parts only.
func (c *Client) sendWarp(ctx context.Context, script string) ([]byte, error) {
	return c.metricsCall(ctx, c.warp10URL, http.MethodPost, warpExecPath, "", contentTypeText, strings.NewReader(script))
}

// metricsCall is the request both metrics hosts share: path is appended to base,
// token (when not empty) is the basic-auth password, and a non-2xx answer becomes
// the typed error with its retries already spent. An unconfigured host (empty
// base) is refused without a request.
func (c *Client) metricsCall(ctx context.Context, base, method, path, token, contentType string, body io.Reader) ([]byte, error) {
	if base == "" {
		return nil, &Error{Kind: KindNotAllowed}
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	if body == nil {
		body = http.NoBody
	}

	req, err := http.NewRequestWithContext(reqCtx, method, base+path, body)
	if err != nil {
		return nil, &Error{Kind: KindNotAllowed, Cause: stripURL(err)}
	}

	if token != "" {
		req.SetBasicAuth(metricsBasicUser, token)
	}

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", acceptJSON)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &Error{Kind: KindUnreachable, Cause: stripURL(err)}
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		retryAfter, has := parseRetryAfter(resp.Header.Get("Retry-After"), c.now())
		status := resp.StatusCode

		discard(resp.Body)

		// Retries exhausted up front: failure answers with the typed error.
		spent := retryCounts{rateLimit: maxRateLimitRetries, server: maxServerRetries}
		ferr := c.failure(ctx, method, status, retryAfter, has, &spent)

		// A 401 here means the stats token is bad, not the user's OAuth token:
		// reconnecting would not help, so it is an upstream failure.
		if ce, ok := errors.AsType[*Error](ferr); ok && ce.Kind == KindUnauthorized {
			return nil, &Error{Kind: KindUpstream, Status: status}
		}

		return nil, ferr
	}

	data, err := c.readBody(resp)
	if err != nil {
		return nil, err
	}

	return data, nil
}
