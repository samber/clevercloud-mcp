package clever

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	testConsumerKey    = "consumer-key-AAA"
	testConsumerSecret = "consumer-secret-BBB"
	testToken          = "token-CCC"
	testTokenSecret    = "token-secret-DDD"
	testBodyMarker     = "SECRET-BODY-MARKER-EEE"
	testAppID          = "app_1"
	testOrgID          = "orga_1"
	testUserID         = "user_1"
	selfKeysPath       = "/v2/self/keys"
)

var testCred = Credentials{Token: testToken, Secret: testTokenSecret}

// opByName returns the table entry called name.
func opByName(t *testing.T, name string) Op {
	t.Helper()

	for _, op := range Operations {
		if op.Name == name {
			return op
		}
	}

	t.Fatalf("no operation %q", name)

	return Op{}
}

// recorder keeps the waits the client asked for instead of sleeping.
type recorder struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (r *recorder) sleep(_ context.Context, d time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.waits = append(r.waits, d)

	return nil
}

func (r *recorder) got() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]time.Duration(nil), r.waits...)
}

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *atomic.Int32, *recorder) {
	t.Helper()

	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)

	c := New(Config{
		BaseURL:  srv.URL,
		Consumer: Consumer{Key: testConsumerKey, Secret: testConsumerSecret},
		Log:      slog.New(slog.DiscardHandler),
	})

	rec := &recorder{}
	c.sleep = rec.sleep

	return c, &hits, rec
}

// callDo runs one call through the choke point and closes any body: tests that
// need the answer read it through the typed methods instead.
func callDo(t *testing.T, c *Client, op Op, a callArgs) error {
	t.Helper()

	resp, err := c.do(context.Background(), op, a)
	if resp != nil {
		closeBody(t, resp)
	}

	return err
}

func listOrgs(t *testing.T, c *Client) error {
	t.Helper()

	return callDo(t, c, opByName(t, "list_organisations"), callArgs{cred: testCred, grant: testGrant})
}

func asError(t *testing.T, err error) *Error {
	t.Helper()

	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}

	return ce
}

func TestDo_StatusMapping(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		status int
		kind   Kind
	}{
		{http.StatusUnauthorized, KindUnauthorized},
		{http.StatusForbidden, KindForbidden},
		{http.StatusNotFound, KindNotFound},
		{http.StatusBadRequest, KindUpstream},
		{http.StatusFound, KindUpstream},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			t.Parallel()

			c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, testBodyMarker)
			})

			err := listOrgs(t, c)
			ce := asError(t, err)

			if ce.Kind != tc.kind || ce.Status != tc.status {
				t.Fatalf("kind=%s status=%d", ce.Kind, ce.Status)
			}

			if hits.Load() != 1 {
				t.Errorf("hits = %d, want 1 (no retry)", hits.Load())
			}
		})
	}
}

func TestDo_RateLimitedHonorsRetryAfterThenSucceeds(t *testing.T) {
	t.Parallel()

	var n atomic.Int32

	c, hits, rec := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)

			return
		}

		_, _ = io.WriteString(w, "[]")
	})

	if err := listOrgs(t, c); err != nil {
		t.Fatal(err)
	}

	if hits.Load() != 2 {
		t.Fatalf("hits = %d", hits.Load())
	}

	if w := rec.got(); len(w) != 1 || w[0] != 2*time.Second {
		t.Fatalf("waits = %v, want [2s]", w)
	}
}

func TestDo_RateLimitedHTTPDate(t *testing.T) {
	t.Parallel()

	var n atomic.Int32

	c, _, rec := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", time.Now().Add(3*time.Second).UTC().Format(http.TimeFormat))
			w.WriteHeader(http.StatusTooManyRequests)

			return
		}

		_, _ = io.WriteString(w, "[]")
	})

	if err := listOrgs(t, c); err != nil {
		t.Fatal(err)
	}

	w := rec.got()
	if len(w) != 1 || w[0] <= 0 || w[0] > 3*time.Second {
		t.Fatalf("waits = %v, want one wait in (0, 3s]", w)
	}
}

func TestDo_RateLimitedBeyondCapIsNotRetried(t *testing.T) {
	t.Parallel()

	c, hits, rec := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	})

	err := listOrgs(t, c)
	ce := asError(t, err)

	if ce.Kind != KindRateLimited || ce.RetryAfter != time.Hour {
		t.Fatalf("kind=%s retryAfter=%v", ce.Kind, ce.RetryAfter)
	}

	if hits.Load() != 1 || len(rec.got()) != 0 {
		t.Fatalf("hits=%d waits=%v: a wait over the cap must not be taken", hits.Load(), rec.got())
	}
}

func TestDo_RateLimitedExhaustsRetries(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	})

	err := listOrgs(t, c)
	ce := asError(t, err)

	if ce.Kind != KindRateLimited || ce.RetryAfter != time.Second {
		t.Fatalf("kind=%s retryAfter=%v", ce.Kind, ce.RetryAfter)
	}

	if got := hits.Load(); got != maxRateLimitRetries+1 {
		t.Fatalf("hits = %d, want %d", got, maxRateLimitRetries+1)
	}
}

func TestDo_RateLimitedWithoutHeaderIsNotRetried(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})

	err := listOrgs(t, c)
	if ce := asError(t, err); ce.Kind != KindRateLimited || ce.RetryAfter != 0 {
		t.Fatalf("kind=%s retryAfter=%v", ce.Kind, ce.RetryAfter)
	}

	if hits.Load() != 1 {
		t.Fatalf("hits = %d", hits.Load())
	}
}

func TestDo_ServerErrorRetriedThenUpstream(t *testing.T) {
	t.Parallel()

	c, hits, rec := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, testBodyMarker)
	})

	err := listOrgs(t, c)
	ce := asError(t, err)

	if ce.Kind != KindUpstream || ce.Status != http.StatusBadGateway {
		t.Fatalf("kind=%s status=%d", ce.Kind, ce.Status)
	}

	if got := hits.Load(); got != maxServerRetries+1 {
		t.Fatalf("hits = %d, want %d", got, maxServerRetries+1)
	}

	waits := rec.got()
	if len(waits) != maxServerRetries {
		t.Fatalf("waits = %v", waits)
	}

	// Exponential: each wait is at least the previous base doubled, jitter on top.
	for i, w := range waits {
		base := serverRetryBase << i
		if w < base || w >= 2*base {
			t.Errorf("wait %d = %v, want in [%v, %v)", i, w, base, 2*base)
		}
	}
}

func TestDo_ServerErrorThenSuccess(t *testing.T) {
	t.Parallel()

	var n atomic.Int32

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		_, _ = io.WriteString(w, "[]")
	})

	if err := listOrgs(t, c); err != nil {
		t.Fatal(err)
	}

	if hits.Load() != 2 {
		t.Fatalf("hits = %d", hits.Load())
	}
}

func TestDo_PostIsNeverRetried(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusTooManyRequests} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()

			c, hits, rec := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(status)
			})

			err := callDo(t, c, opByName(t, "redeploy_application"), callArgs{
				cred:   testCred,
				grant:  testGrant,
				params: map[string]string{"id": testOrgID, paramApp: testAppID},
			})
			if err == nil {
				t.Fatal("expected an error")
			}

			if hits.Load() != 1 || len(rec.got()) != 0 {
				t.Fatalf("hits=%d waits=%v: a redeploy must not run twice", hits.Load(), rec.got())
			}
		})
	}
}

func TestDo_SlowResponsePastTimeoutIsUnreachable(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	c.timeout = 50 * time.Millisecond

	start := time.Now()
	err := listOrgs(t, c)

	ce := asError(t, err)
	if ce.Kind != KindUnreachable {
		t.Fatalf("kind = %s", ce.Kind)
	}

	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout not applied")
	}

	// A timeout leaves the outcome of a write unknown: the error says so via the cause.
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cause lost: %v", err)
	}
}

func TestDo_ConnectionRefusedIsUnreachable(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	srv := httptest.NewServer(http.NotFoundHandler())
	c.baseURL = srv.URL
	srv.Close()

	err := listOrgs(t, c)
	if ce := asError(t, err); ce.Kind != KindUnreachable {
		t.Fatalf("kind = %s", ce.Kind)
	}
}

func TestDo_RefusesUnlistedPath(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	for _, op := range []Op{
		{Name: "x", Method: http.MethodGet, PathTemplate: selfKeysPath},
		// Deleting an organisation, and an application's own sub-resources, are not listed.
		{Name: "x", Method: http.MethodDelete, PathTemplate: "/v2/organisations/{id}"},
		{Name: "x", Method: http.MethodDelete, PathTemplate: "/v2/organisations/{id}/applications/{appId}/env"},
		// A listed path with a method the table does not list for it.
		{Name: "x", Method: http.MethodPost, PathTemplate: orgListPath},
		{Name: "x", Method: http.MethodPut, PathTemplate: "/v2/organisations/{id}/applications/{appId}/env"},
		{Name: "x", Method: http.MethodGet, PathTemplate: ""},
	} {
		err := callDo(t, c, op, callArgs{
			cred:  testCred,
			grant: testGrant, params: map[string]string{"id": "o", paramApp: "a"},
		})

		ce := asError(t, err)
		if ce.Kind != KindNotAllowed {
			t.Errorf("%s %s: kind = %s, want not_allowed", op.Method, op.PathTemplate, ce.Kind)
		}
	}

	if n := hits.Load(); n != 0 {
		t.Fatalf("%d request(s) reached the server", n)
	}
}

func TestDo_RefusesBadPathParams(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})
	op := opByName(t, "get_application")

	// wantWall is the wall's refusal for ids it checks itself (an empty or
	// missing organisation or application); every other bad value must reach
	// buildPath and come back KindNotAllowed.
	for name, tc := range map[string]struct {
		params   map[string]string
		wantWall error
	}{
		"missing": {params: map[string]string{"id": testOrgID}, wantWall: grants.ErrResourceNotGranted},
		"extra":   {params: map[string]string{"id": testOrgID, paramApp: testAppID, "other": "x"}},
		"empty":   {params: map[string]string{"id": testOrgID, paramApp: ""}, wantWall: grants.ErrResourceNotGranted},
		"dot":     {params: map[string]string{"id": testOrgID, paramApp: ".."}},
		"single":  {params: map[string]string{"id": ".", paramApp: testAppID}},
		"nil":     {params: nil, wantWall: grants.ErrOrgNotGranted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := callDo(t, c, op, callArgs{cred: testCred, grant: testGrant, params: tc.params})

			if tc.wantWall != nil {
				if !errors.Is(err, tc.wantWall) {
					t.Fatalf("err = %v, want the wall's %v", err, tc.wantWall)
				}

				return
			}

			if ce := asError(t, err); ce.Kind != KindNotAllowed {
				t.Fatalf("kind = %s", ce.Kind)
			}
		})
	}

	if n := hits.Load(); n != 0 {
		t.Fatalf("%d request(s) reached the server", n)
	}
}

// buildPath on its own: the wall checks only ids it knows, so buildPath must
// refuse every other bad parameter set by itself.
func TestBuildPath(t *testing.T) {
	t.Parallel()

	tmpl := "/v2/organisations/{id}/applications/{" + paramApp + "}"

	for name, tc := range map[string]struct {
		params  map[string]string
		want    string
		wantErr bool
	}{
		"ok":      {params: map[string]string{"id": "o", paramApp: "a"}, want: "/v2/organisations/o/applications/a"},
		"missing": {params: map[string]string{"id": "o"}, wantErr: true},
		"extra":   {params: map[string]string{"id": "o", paramApp: "a", "x": "y"}, wantErr: true},
		"empty":   {params: map[string]string{"id": "o", paramApp: ""}, wantErr: true},
		"dot":     {params: map[string]string{"id": ".", paramApp: "a"}, wantErr: true},
		"dotdot":  {params: map[string]string{"id": "o", paramApp: ".."}, wantErr: true},
		"nil":     {params: nil, wantErr: true},
		"slash":   {params: map[string]string{"id": "o", paramApp: "a/../../x"}, want: "/v2/organisations/o/applications/a%2F..%2F..%2Fx"},
		"percent": {params: map[string]string{"id": "o", paramApp: "a%2Fb"}, want: "/v2/organisations/o/applications/a%252Fb"},
		"query":   {params: map[string]string{"id": "o", paramApp: "a?x=1#f"}, want: "/v2/organisations/o/applications/a%3Fx=1%23f"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := buildPath(tmpl, tc.params)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("buildPath = %q, nil; want an error", got)
				}

				return
			}

			if err != nil || got != tc.want {
				t.Fatalf("buildPath = %q, %v; want %q", got, err, tc.want)
			}
		})
	}

	if got, err := buildPath("/v2/self", nil); err != nil || got != "/v2/self" {
		t.Fatalf("template without parameters = %q, %v", got, err)
	}

	if _, err := buildPath("/v2/self", map[string]string{"id": "o"}); err == nil {
		t.Fatal("a parameter for a template without placeholders was accepted")
	}
}

func TestDo_EscapesPathParams(t *testing.T) {
	t.Parallel()

	var gotPath string

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		_, _ = io.WriteString(w, "{}")
	})

	err := callDo(t, c, opByName(t, "get_application"), callArgs{
		cred:   testCred,
		grant:  testGrant,
		params: map[string]string{"id": testOrgID, paramApp: "../../v2/self"},
	})
	if err != nil {
		t.Fatal(err)
	}

	want := "/v2/organisations/orga_1/applications/..%2F..%2Fv2%2Fself"
	if gotPath != want {
		t.Fatalf("path = %q, want %q", gotPath, want)
	}
}

func TestDo_RefusesCrossHostRedirect(t *testing.T) {
	t.Parallel()

	var otherHits atomic.Int32

	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		otherHits.Add(1)
	}))
	t.Cleanup(other.Close)

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})

	err := listOrgs(t, c)
	if err == nil {
		t.Fatal("expected an error")
	}

	if otherHits.Load() != 0 {
		t.Fatal("the redirect was followed to another host")
	}

	if hits.Load() != 1 {
		t.Fatalf("hits = %d", hits.Load())
	}

	if ce := asError(t, err); ce.Kind != KindUpstream {
		t.Fatalf("kind = %s", ce.Kind)
	}
}

func TestDo_RefusesRedirectWithUserSuppliedHTTPClient(t *testing.T) {
	t.Parallel()

	var otherHits atomic.Int32

	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		otherHits.Add(1)
	}))
	t.Cleanup(other.Close)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	// A caller-supplied client that follows redirects must still be locked down.
	c := New(Config{BaseURL: srv.URL, HTTP: &http.Client{}})

	if err := listOrgs(t, c); err == nil {
		t.Fatal("expected an error")
	}

	if otherHits.Load() != 0 {
		t.Fatal("redirect followed")
	}
}

func TestDo_NoSignatureLeavesNoRequest(t *testing.T) {
	t.Parallel()

	// A non-pre-grant operation without a token is refused before any request.
	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	err := callDo(t, c, opByName(t, "list_organisations"), callArgs{grant: testGrant})
	if ce := asError(t, err); ce.Kind != KindUnauthorized {
		t.Fatalf("kind = %s", ce.Kind)
	}

	if hits.Load() != 0 {
		t.Fatal("request sent without a token")
	}
}

// parseAuthorization decodes an `OAuth k="v", ...` header.
func parseAuthorization(t *testing.T, h string) url.Values {
	t.Helper()

	rest, ok := strings.CutPrefix(h, "OAuth ")
	if !ok {
		t.Fatalf("Authorization = %q", h)
	}

	out := url.Values{}

	for part := range strings.SplitSeq(rest, ", ") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			t.Fatalf("bad part %q", part)
		}

		dec, err := url.PathUnescape(strings.Trim(v, `"`))
		if err != nil {
			t.Fatal(err)
		}

		out.Add(k, dec)
	}

	return out
}

// verifySignature recomputes the signature of r the way a Clever Cloud server would.
// A server-side r.URL has no scheme or host, so the URL is rebuilt from r.Host.
func verifySignature(t *testing.T, r *http.Request, tokenSecret string) url.Values {
	t.Helper()

	params := parseAuthorization(t, r.Header.Get("Authorization"))

	got := params.Get("oauth_signature")
	if got == "" {
		t.Error("no oauth_signature")
	}

	params.Del("oauth_signature")

	u := &url.URL{Scheme: "http", Host: r.Host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}

	base, err := SignatureBaseString(r.Method, u, params)
	if err != nil {
		t.Error(err)
	}

	if want := HMACSignature(base, testConsumerSecret, tokenSecret); !SignaturesEqual(got, want) {
		t.Errorf("signature mismatch for %s %s", r.Method, r.URL.Path)
	}

	if params.Get("oauth_consumer_key") != testConsumerKey {
		t.Error("consumer key not sent")
	}

	return params
}

func TestDo_SignsEveryRequest(t *testing.T) {
	t.Parallel()

	var (
		mu     sync.Mutex
		nonces []string
		n      atomic.Int32
	)

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		params := verifySignature(t, r, testTokenSecret)
		if params.Get("oauth_token") != testToken {
			t.Error("token not sent")
		}

		mu.Lock()

		nonces = append(nonces, params.Get("oauth_nonce"))

		mu.Unlock()

		// Fail once so the retry has to sign again.
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		_, _ = io.WriteString(w, "{}")
	})

	err := callDo(t, c, opByName(t, "list_applications"), callArgs{
		cred:   testCred,
		grant:  testGrant,
		params: map[string]string{"id": "orga_a b"},
		query:  url.Values{"q": {"x y&z=1"}, "a": {"é"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if hits.Load() != 2 {
		t.Fatalf("hits = %d", hits.Load())
	}

	mu.Lock()
	defer mu.Unlock()

	if len(nonces) != 2 || nonces[0] == nonces[1] || nonces[0] == "" {
		t.Fatalf("nonces = %v: every attempt needs a fresh nonce", nonces)
	}
}

func TestRequestToken_ParsesFormAnswerAndAuthorizeURL(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v2/oauth/request_token" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}

		params := verifySignature(t, r, "")
		if params.Get("oauth_callback") != "https://mcp.example/cb?x=1" {
			t.Errorf("oauth_callback = %q", params.Get("oauth_callback"))
		}

		if params.Has("oauth_token") {
			t.Error("request-token step must not carry oauth_token")
		}

		if !strings.Contains(r.Header.Get("Accept"), "application/x-www-form-urlencoded") {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}

		w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
		_, _ = io.WriteString(w, "oauth_token=req%2Btok&oauth_token_secret=req-secret&oauth_callback_confirmed=true")
	})

	cred, authorize, err := c.RequestToken(context.Background(), "https://mcp.example/cb?x=1")
	if err != nil {
		t.Fatal(err)
	}

	if cred.Token != "req+tok" || cred.Secret != "req-secret" {
		t.Fatalf("cred = %q/%q", cred.Token, cred.Secret)
	}

	if want := c.baseURL + "/v2/oauth/authorize?oauth_token=req%2Btok"; authorize != want {
		t.Fatalf("authorize = %q, want %q", authorize, want)
	}
}

func TestRequestToken_MalformedAnswer(t *testing.T) {
	t.Parallel()

	for _, body := range []string{"", "oauth_token=a", "oauth_token_secret=b", "%zz"} {
		c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		})

		_, _, err := c.RequestToken(context.Background(), "oob")
		if ce := asError(t, err); ce.Kind != KindMalformed {
			t.Errorf("body %q: kind = %s", body, ce.Kind)
		}
	}
}

func TestAccessToken_SendsVerifier(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		params := verifySignature(t, r, "req-secret")

		if r.URL.Path != "/v2/oauth/access_token" || params.Get("oauth_verifier") != "ver ifier" || params.Get("oauth_token") != "req-tok" {
			t.Errorf("path=%s params=%v", r.URL.Path, params)
		}

		_, _ = io.WriteString(w, "oauth_token=acc&oauth_token_secret=accsec&expiration_date=2027-01-01T00%3A00%3A00Z")
	})

	cred, err := c.AccessToken(context.Background(), Credentials{Token: "req-tok", Secret: "req-secret"}, "ver ifier")
	if err != nil {
		t.Fatal(err)
	}

	if cred.Token != "acc" || cred.Secret != "accsec" {
		t.Fatalf("cred = %q/%q", cred.Token, cred.Secret)
	}
}

func TestSelf_ReadsIDNameAndEmail(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		verifySignature(t, r, testTokenSecret)

		_, _ = io.WriteString(w, `{"id":"user_1","name":null,"email":"someone@example.com","admin":false}`)
	})

	self, err := c.Self(context.Background(), testCred)
	if err != nil {
		t.Fatal(err)
	}

	if self.ID != testUserID || self.Name != "" {
		t.Fatalf("self = %+v", self)
	}

	if self.Email != "someone@example.com" {
		t.Fatalf("email = %q, want the address Clever Cloud returned", self.Email)
	}
}

func TestSummary_ParsesOrganisationsAndResources(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		verifySignature(t, r, testTokenSecret)

		_, _ = io.WriteString(w, `{
		  "user": {"id":"user_1","name":"Me","email":"me@example.com","applications":[{"id":"app_p","name":"personal","zone":"par"}],"addons":null},
		  "organisations": [
		    {"id":"orga_1","name":"Acme","role":"ADMIN","applications":[{"id":"app_1","name":"web"}],
		     "addons":[{"id":"addon_1","name":"db","realId":"postgresql_x"}]},
		    {"id":"orga_2","name":null,"applications":null,"addons":[]}
		  ]}`)
	})

	s, err := c.Summary(context.Background(), testCred)
	if err != nil {
		t.Fatal(err)
	}

	if s.User.ID != testUserID || len(s.User.Applications) != 1 || s.User.Applications[0].ID != "app_p" || len(s.User.Addons) != 0 {
		t.Fatalf("user = %+v", s.User)
	}

	if len(s.Organisations) != 2 || s.Organisations[0].ID != "orga_1" || s.Organisations[0].Name != "Acme" ||
		s.Organisations[0].Applications[0] != (Resource{ID: "app_1", Name: "web"}) ||
		s.Organisations[0].Addons[0] != (Resource{ID: "addon_1", Name: "db"}) || s.Organisations[1].Name != "" {
		t.Fatalf("orgs = %+v", s.Organisations)
	}

	if strings.Contains(fmt.Sprintf("%+v", s), "example.com") {
		t.Fatal("email stored in Summary")
	}
}

func TestRevokeToken_SendsDELETE(t *testing.T) {
	t.Parallel()

	var gotPath string

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		verifySignature(t, r, testTokenSecret)

		if r.Method != http.MethodDelete {
			t.Errorf("method = %s", r.Method)
		}

		gotPath = r.URL.EscapedPath()

		_, _ = io.WriteString(w, `{"id":1,"message":"ok"}`)
	})

	if err := c.RevokeToken(context.Background(), testCred, "tok/en"); err != nil {
		t.Fatal(err)
	}

	if gotPath != "/v2/self/tokens/tok%2Fen" {
		t.Fatalf("path = %q", gotPath)
	}
}

func TestPreGrantMethods_MalformedJSON(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id": `+testBodyMarker)
	})

	_, err := c.Self(context.Background(), testCred)
	ce := asError(t, err)

	if ce.Kind != KindMalformed {
		t.Fatalf("kind = %s", ce.Kind)
	}

	if strings.Contains(err.Error(), testBodyMarker) {
		t.Fatalf("response body in error: %v", err)
	}
}

func TestDecode_RefusesOversizedBody(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"`+strings.Repeat("a", 2*1024)+`"}`)
	})
	c.maxResponseBytes = 1024

	_, err := c.Self(context.Background(), testCred)
	if ce := asError(t, err); ce.Kind != KindMalformed {
		t.Fatalf("kind = %s", ce.Kind)
	}
}

func TestError_NeverContainsCredentials(t *testing.T) {
	t.Parallel()

	secrets := []string{testConsumerKey, testConsumerSecret, testToken, testTokenSecret, testBodyMarker, "sensitive-query-value"}

	check := func(label string, err error) {
		t.Helper()

		ce := asError(t, err)

		outs := []string{
			err.Error(),
			fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err),
			fmt.Sprintf("%v", ErrorAttr(err)), fmt.Sprintf("%+v", ce),
		}

		for _, out := range outs {
			for _, s := range secrets {
				if strings.Contains(out, s) {
					t.Errorf("%s: %q leaked in %q", label, s, out)
				}
			}
		}
	}

	for _, status := range []int{401, 403, 404, 429, 500, 400} {
		c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, testBodyMarker+" "+testTokenSecret+" "+testConsumerKey+" "+testConsumerSecret)
		})

		err := callDo(t, c, opByName(t, "list_applications"), callArgs{
			cred:  testCred,
			grant: testGrant, params: map[string]string{"id": testOrgID}, query: url.Values{"q": {"sensitive-query-value"}},
		})
		check(strconv.Itoa(status), err)
	}

	// Transport failure: net/url errors embed the full URL, query included.
	c, _, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	srv := httptest.NewServer(http.NotFoundHandler())
	c.baseURL = srv.URL
	srv.Close()

	err := callDo(t, c, opByName(t, "list_applications"), callArgs{
		cred:  testCred,
		grant: testGrant, params: map[string]string{"id": testOrgID}, query: url.Values{"q": {"sensitive-query-value"}},
	})
	check("transport", err)

	// A malformed answer.
	c, _, _ = newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, testBodyMarker)
	})

	_, err = c.Self(context.Background(), testCred)
	check("malformed", err)
}

func TestErrorAttr_StatusAndKindOnly(t *testing.T) {
	t.Parallel()

	err := &Error{Kind: KindForbidden, Status: 403, Cause: errors.New("detail with " + testBodyMarker)}

	got := fmt.Sprintf("%v", ErrorAttr(err))
	if !strings.Contains(got, "403") || !strings.Contains(got, string(KindForbidden)) || strings.Contains(got, testBodyMarker) {
		t.Fatalf("attr = %s", got)
	}

	// An error of another type yields no detail at all.
	if got := fmt.Sprintf("%v", ErrorAttr(errors.New("plain "+testBodyMarker))); strings.Contains(got, testBodyMarker) {
		t.Fatalf("attr leaks a foreign error: %s", got)
	}
}

func TestError_UnwrapAndIs(t *testing.T) {
	t.Parallel()

	cause := errors.New("root")
	err := error(&Error{Kind: KindUnreachable, Cause: cause})

	if !errors.Is(err, cause) {
		t.Fatal("cause not reachable")
	}
}

func TestStreamSSE_ReadsAndCaps(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		verifySignature(t, r, testTokenSecret)

		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}

		if r.Header.Get("Last-Event-ID") != "7" {
			t.Errorf("Last-Event-ID = %q", r.Header.Get("Last-Event-ID"))
		}

		if r.URL.Query().Get("limit") != "5" {
			t.Errorf("query = %q", r.URL.RawQuery)
		}

		w.Header().Set("Content-Type", "text/event-stream")

		for i := 8; i < 20; i++ {
			_, _ = fmt.Fprintf(w, "id: %d\nevent: APPLICATION_LOG\ndata: line %d\n\n", i, i)
		}
	})

	events, more, lastID, err := c.StreamSSE(context.Background(), opByName(t, "application_logs"), callArgs{
		cred:   testCred,
		grant:  testGrant,
		params: map[string]string{orgParamV4: "orga_1", paramApp: testAppID},
		query:  url.Values{"limit": {"5"}},
		header: http.Header{"Last-Event-ID": {"7"}},
	}, 3, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 3 || !more || lastID != "10" {
		t.Fatalf("events=%d more=%v lastID=%q", len(events), more, lastID)
	}
}

func TestStreamSSE_RefusesNonStreamOp(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	_, _, _, err := c.StreamSSE(context.Background(), opByName(t, "list_organisations"), callArgs{cred: testCred, grant: testGrant}, 3, 100)
	if ce := asError(t, err); ce.Kind != KindNotAllowed {
		t.Fatalf("kind = %s", ce.Kind)
	}

	if hits.Load() != 0 {
		t.Fatal("request sent")
	}
}

func TestStreamSSE_ClampsToHardCaps(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		for i := range maxLogEvents + 50 {
			_, _ = fmt.Fprintf(w, "id: %d\ndata: x\n\n", i)
		}
	})

	events, more, _, err := c.StreamSSE(context.Background(), opByName(t, "application_logs"), callArgs{
		cred:  testCred,
		grant: testGrant, params: map[string]string{orgParamV4: "o", paramApp: "a"},
	}, 1<<30, 1<<30)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != maxLogEvents || !more {
		t.Fatalf("events=%d more=%v", len(events), more)
	}
}

// The per-attempt request timeout never cuts a stream: only the stream's own
// deadline (streamTimeout) does.
func TestStreamSSE_NotCutByRequestTimeout(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "id: 1\ndata: a\n\n")

		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}

		time.Sleep(150 * time.Millisecond)

		_, _ = io.WriteString(w, "id: 2\ndata: b\n\n")
	})
	// Shorter than the stream: a per-request timeout would cut it.
	c.timeout = 50 * time.Millisecond

	events, _, _, err := c.StreamSSE(context.Background(), opByName(t, "application_logs"), callArgs{
		cred:  testCred,
		grant: testGrant, params: map[string]string{orgParamV4: "o", paramApp: "a"},
	}, 10, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 2 {
		t.Fatalf("events = %d", len(events))
	}
}

// A stream that stays open (fewer lines than the limit, or a stalled
// upstream) ends at the stream deadline with the events read so far and
// more=true, instead of holding the tool call until the MCP client gives up.
func TestStreamSSE_DeadlineReturnsEventsSoFar(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "id: 1\ndata: a\n\nid: 2\ndata: partial")

		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}

		<-r.Context().Done()
	})
	c.streamTimeout = 100 * time.Millisecond

	start := time.Now()

	events, more, lastID, err := c.StreamSSE(context.Background(), opByName(t, "application_logs"), callArgs{
		cred:  testCred,
		grant: testGrant, params: map[string]string{orgParamV4: "o", paramApp: "a"},
	}, 10, 1<<20)
	if err != nil {
		t.Fatalf("StreamSSE: %v", err)
	}

	if len(events) != 1 || !more || lastID != "1" {
		t.Fatalf("events = %v, more = %v, lastID = %q; want the one complete event, more, id 1", events, more, lastID)
	}

	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stream took %v past its deadline", elapsed)
	}
}

// Headers that never come end the stream at its deadline too, as an error:
// nothing was read.
func TestStreamSSE_DeadlineBoundsTheHeaderWait(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	c.streamTimeout = 100 * time.Millisecond

	start := time.Now()

	_, _, _, err := c.StreamSSE(context.Background(), opByName(t, "application_logs"), callArgs{
		cred:  testCred,
		grant: testGrant, params: map[string]string{orgParamV4: "o", paramApp: "a"},
	}, 10, 1<<20)
	if err == nil {
		t.Fatal("StreamSSE succeeded without an answer")
	}

	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stream took %v past its deadline", elapsed)
	}
}

func TestAPIDoer_RoutesThroughDo(t *testing.T) {
	t.Parallel()

	var n atomic.Int32

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		verifySignature(t, r, testTokenSecret)

		if r.URL.Path != "/v2/organisations/orga_1/applications/app_1" {
			t.Errorf("path = %q", r.URL.Path)
		}

		_, _ = io.WriteString(w, `{"id":"app_1"}`)
	})

	cli, err := c.apiClient(testCred, testGrant)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := cli.GetApplicationWithResponse(context.Background(), testOrgID, testAppID)
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode() != http.StatusOK || n.Load() != 1 {
		t.Fatalf("status = %d", resp.StatusCode())
	}

	// A route outside the table is refused by the choke point, whatever the generated code asks.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, c.baseURL+selfKeysPath, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	before := hits.Load()

	//nolint:bodyclose // the call must fail, so there is no body to close.
	if _, err := c.apiDoer(testCred, testGrant).Do(req); err == nil {
		t.Fatal("unlisted route accepted")
	}

	if hits.Load() != before {
		t.Fatal("unlisted route reached the server")
	}
}

func closeBody(t *testing.T, resp *http.Response) {
	t.Helper()

	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Errorf("drain: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
}

func doerRequest(t *testing.T, c *Client, method, path string) error {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), method, c.baseURL+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := c.apiDoer(testCred, testGrant).Do(req)
	if resp != nil {
		closeBody(t, resp)
	}

	return err
}

func TestAPIDoer_RefusesPreGrantAndNotInSpecOps(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	for _, op := range Operations {
		if !op.PreGrant && !op.NotInSpec {
			continue
		}

		path := strings.NewReplacer("{token}", "tok", "{orgId}", "o").Replace(op.PathTemplate)
		if ce := asError(t, doerRequest(t, c, op.Method, path)); ce.Kind != KindNotAllowed {
			t.Errorf("%s: kind = %s", op.Name, ce.Kind)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}

func TestAPIDoer_RefusesStreamOps(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	for _, path := range []string{"/v4/logs/organisations/o/applications/a/logs", "/v4/logs/organisations/o/resources/r/logs"} {
		if ce := asError(t, doerRequest(t, c, http.MethodGet, path)); ce.Kind != KindNotAllowed {
			t.Errorf("%s: kind = %s", path, ce.Kind)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}

func TestAPIDoer_CapsResponseBody(t *testing.T) {
	t.Parallel()

	const limit = 1024

	var size atomic.Int64

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(append([]byte(`[`), strings.Repeat(" ", int(size.Load())-2)...))
		_, _ = io.WriteString(w, "]")
	})
	c.maxResponseBytes = limit

	cli, err := c.apiClient(testCred, testGrant)
	if err != nil {
		t.Fatal(err)
	}

	size.Store(limit)

	if _, err := cli.ListOrganisationsWithResponse(context.Background()); err != nil {
		t.Fatalf("a body of exactly the cap must succeed: %v", err)
	}

	size.Store(limit + 1)

	_, err = cli.ListOrganisationsWithResponse(context.Background())
	if err == nil {
		t.Fatal("oversized body accepted")
	}

	if ce := asError(t, err); ce.Kind != KindMalformed {
		t.Fatalf("kind = %s", ce.Kind)
	}
}

func TestCappedBody_BoundsMemoryAndCloses(t *testing.T) {
	t.Parallel()

	closed := false
	body := &cappedBody{ReadCloser: closeSpy{Reader: &endlessReader{chunk: []byte("x")}, closed: &closed}, remaining: 100}

	data, err := io.ReadAll(body)
	if len(data) > 100 || err == nil {
		t.Fatalf("read %d bytes, err=%v", len(data), err)
	}

	if err := body.Close(); err != nil || !closed {
		t.Fatalf("close err=%v closed=%v", err, closed)
	}
}

type closeSpy struct {
	io.Reader
	closed *bool
}

func (c closeSpy) Close() error { *c.closed = true; return nil }

// importsAPI reports whether the Go file at path imports the generated client.
func importsAPI(t *testing.T, path string) bool {
	t.Helper()

	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}

	for _, imp := range f.Imports {
		if strings.Trim(imp.Path.Value, `"`) == "github.com/samber/clevercloud-mcp/internal/clever/api" {
			return true
		}
	}

	return false
}

// TestAPIPackageOnlyImportedByClever keeps every generated-client call behind Client.do:
// nothing outside package clever (and the api package itself) may import
// internal/clever/api and build its own client.
func TestAPIPackageOnlyImportedByClever(t *testing.T) {
	t.Parallel()

	root := filepath.Join("..", "..")
	cleverDir := filepath.Join("internal", "clever")

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			if n := d.Name(); n == "node_modules" || n == ".git" || n == ".claude" {
				return filepath.SkipDir
			}

			return nil
		}

		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}

		// Files of package clever itself (directly in internal/clever) may import it.
		if !strings.HasSuffix(path, ".go") || filepath.Dir(rel) == cleverDir {
			return nil
		}

		if importsAPI(t, path) {
			t.Errorf("%s imports the generated client", rel)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestClient_UserAgent: every call names the program, and the version when the
// config carries one; without a configured agent it names the program alone.
func TestClient_UserAgent(t *testing.T) {
	t.Parallel()

	const stamped = "clevercloud-mcp/v9.9.9"

	for name, c := range map[string]struct{ configured, want string }{
		"default":    {"", "clevercloud-mcp"},
		"configured": {stamped, stamped},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var got atomic.Value

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got.Store(r.Header.Get("User-Agent"))

				_, _ = io.WriteString(w, "[]")
			}))
			t.Cleanup(srv.Close)

			cl := New(Config{
				BaseURL: srv.URL, Consumer: Consumer{Key: testConsumerKey, Secret: testConsumerSecret},
				UserAgent: c.configured, Log: slog.New(slog.DiscardHandler),
			})

			if err := listOrgs(t, cl); err != nil {
				t.Fatalf("call: %v", err)
			}

			if ua, _ := got.Load().(string); ua != c.want {
				t.Errorf("User-Agent = %q, want %q", ua, c.want)
			}
		})
	}
}
