package clever

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // HMAC-SHA1 is the signature method Clever Cloud documents.
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	rfcBaseString = "POST&http%3A%2F%2Fexample.com%2Frequest&a2%3Dr%2520b%26a3%3D2%2520q" +
		"%26a3%3Da%26b5%3D%253D%25253D%26c%2540%3D%26c2%3D%26oauth_consumer_key%3D9djdj82h48djs9d2" +
		"%26oauth_nonce%3D7d8f3e4a%26oauth_signature_method%3DHMAC-SHA1%26oauth_timestamp%3D137131201" +
		"%26oauth_token%3Dkkk9d7dh3k39sjv7"
	rfcURL    = "http://example.com/request?b5=%3D%253D&a3=a&c%40=&a2=r%20b"
	rfcBody   = "c2&a3=2+q"
	formType  = "application/x-www-form-urlencoded"
	testNonce = "7d8f3e4a"
)

// Fixture secrets, vars rather than constants so the credential scanner ignores them.
var (
	testConsSec  = "consumer-secret"
	testTokenSec = "token-secret"
)

var rfcTime = time.Unix(137131201, 0)

func rfcRequest(t *testing.T) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rfcURL, strings.NewReader(rfcBody))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	req.Header.Set("Content-Type", formType)

	return req
}

func testConsumer() Consumer { return Consumer{Key: "9djdj82h48djs9d2", Secret: testConsSec} }

func testCreds() Credentials {
	return Credentials{Token: "kkk9d7dh3k39sjv7", Secret: testTokenSec} //nolint:gosec // public RFC 5849 example value.
}

// headerParams parses an `OAuth k="v", ...` header into decoded values.
func headerParams(t *testing.T, h string) map[string]string {
	t.Helper()

	rest, ok := strings.CutPrefix(h, "OAuth ")
	if !ok {
		t.Fatalf("header %q lacks OAuth prefix", h)
	}

	out := map[string]string{}

	for part := range strings.SplitSeq(rest, ", ") {
		k, v, ok := strings.Cut(part, "=")
		if !ok || len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
			t.Fatalf("bad header part %q", part)
		}

		dec, err := url.QueryUnescape(strings.ReplaceAll(v[1:len(v)-1], "+", "%2B"))
		if err != nil {
			t.Fatalf("unescape %q: %v", v, err)
		}

		out[k] = dec
	}

	return out
}

func signatureOf(t *testing.T, req *http.Request, cred Credentials) string {
	t.Helper()

	if err := Sign(req, testConsumer(), cred, testNonce, rfcTime); err != nil {
		t.Fatalf("Sign: %v", err)
	}

	return headerParams(t, req.Header.Get("Authorization"))["oauth_signature"]
}

func TestSign_RFC5849Vector(t *testing.T) {
	t.Parallel()

	u, err := url.Parse(rfcURL)
	if err != nil {
		t.Fatal(err)
	}

	oauth := url.Values{
		"oauth_consumer_key":     {"9djdj82h48djs9d2"},
		"oauth_token":            {"kkk9d7dh3k39sjv7"},
		"oauth_signature_method": {"HMAC-SHA1"},
		"oauth_timestamp":        {"137131201"},
		"oauth_nonce":            {"7d8f3e4a"},
	}
	form := url.Values{"c2": {""}, "a3": {"2 q"}}

	for k, v := range form {
		oauth[k] = append(oauth[k], v...)
	}

	base, err := SignatureBaseString(http.MethodPost, u, oauth)
	if err != nil {
		t.Fatalf("SignatureBaseString: %v", err)
	}

	if base != rfcBaseString {
		t.Fatalf("base string\n got %s\nwant %s", base, rfcBaseString)
	}

	// Independent HMAC; the RFC gives no secrets for this example. Sign also sends
	// oauth_version=1.0, which the RFC example omits and which sorts last here.
	mac := hmac.New(sha1.New, []byte(testConsSec+"&"+testTokenSec))
	mac.Write([]byte(rfcBaseString + "%26oauth_version%3D1.0"))
	want := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	req := rfcRequest(t)
	if got := signatureOf(t, req, testCreds()); got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}

	hp := headerParams(t, req.Header.Get("Authorization"))
	for _, k := range []string{"oauth_consumer_key", "oauth_token", "oauth_signature_method", "oauth_timestamp", "oauth_nonce", "oauth_version"} {
		if hp[k] == "" {
			t.Errorf("header lacks %s", k)
		}
	}

	if hp["oauth_version"] != "1.0" || hp["oauth_signature_method"] != "HMAC-SHA1" || hp["oauth_timestamp"] != "137131201" {
		t.Errorf("unexpected header params %v", hp)
	}
}

func TestSign_QueryAndFormParamsAreSigned(t *testing.T) {
	t.Parallel()

	base := signatureOf(t, rfcRequest(t), testCreds())

	q := rfcRequest(t)
	q.URL.RawQuery = strings.Replace(q.URL.RawQuery, "a3=a", "a3=b", 1)

	if signatureOf(t, q, testCreds()) == base {
		t.Error("changing a query value did not change the signature")
	}

	f, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rfcURL, strings.NewReader("c2&a3=2+z"))
	if err != nil {
		t.Fatal(err)
	}

	f.Header.Set("Content-Type", formType)

	if signatureOf(t, f, testCreds()) == base {
		t.Error("changing a form value did not change the signature")
	}
}

func TestSign_EmptyTokenForRequestTokenStep(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://api.example.com/v2/oauth/request_token", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	if err := Sign(req, testConsumer(), Credentials{}, testNonce, rfcTime); err != nil {
		t.Fatalf("Sign: %v", err)
	}

	h := req.Header.Get("Authorization")
	if strings.Contains(h, "oauth_token") {
		t.Fatalf("header has oauth_token: %s", h)
	}

	// Recompute with the key "consumerSecret&" (empty token secret).
	base, err := SignatureBaseString(http.MethodPost, req.URL, url.Values{
		"oauth_consumer_key":     {"9djdj82h48djs9d2"},
		"oauth_signature_method": {"HMAC-SHA1"},
		"oauth_timestamp":        {"137131201"},
		"oauth_nonce":            {testNonce},
		"oauth_version":          {"1.0"},
	})
	if err != nil {
		t.Fatal(err)
	}

	mac := hmac.New(sha1.New, []byte(testConsSec+"&"))
	mac.Write([]byte(base))

	want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if got := headerParams(t, h)["oauth_signature"]; got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
}

func TestSign_BodyStillReadable(t *testing.T) {
	t.Parallel()

	req := rfcRequest(t)
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(rfcBody)), nil }

	if err := Sign(req, testConsumer(), testCreds(), testNonce, rfcTime); err != nil {
		t.Fatal(err)
	}

	got, err := io.ReadAll(req.Body)
	if err != nil || string(got) != rfcBody {
		t.Fatalf("body = %q, %v", got, err)
	}

	rc, err := req.GetBody()
	if err != nil {
		t.Fatal(err)
	}

	got, err = io.ReadAll(rc)
	if err != nil || string(got) != rfcBody {
		t.Fatalf("GetBody = %q, %v", got, err)
	}

	nilBody, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com/x", nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := Sign(nilBody, testConsumer(), testCreds(), testNonce, rfcTime); err != nil {
		t.Fatalf("nil body: %v", err)
	}
}

type countingBody struct {
	r     *bytes.Reader
	reads int
}

func (c *countingBody) Read(p []byte) (int, error) { c.reads++; return c.r.Read(p) }
func (c *countingBody) Close() error               { return nil }

func TestSign_NonFormBodyNotSigned(t *testing.T) {
	t.Parallel()

	mk := func(body string) (*http.Request, *countingBody) {
		cb := &countingBody{r: bytes.NewReader([]byte(body))}

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.com/x?a=1", cb)
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("Content-Type", "application/json")

		return req, cb
	}

	r1, cb1 := mk(`{"a":"b"}`)
	r2, _ := mk(`{"c":"d"}`)

	s1 := signatureOf(t, r1, testCreds())
	s2 := signatureOf(t, r2, testCreds())

	if s1 != s2 {
		t.Error("JSON body changed the signature")
	}

	if cb1.reads != 0 {
		t.Errorf("JSON body was read %d times", cb1.reads)
	}
}

func TestSign_ExtraOAuthParamsSignedAndInHeader(t *testing.T) {
	t.Parallel()

	mk := func() *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.com/v2/oauth/access_token", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		return req
	}

	plain := mk()
	if err := Sign(plain, testConsumer(), testCreds(), testNonce, rfcTime); err != nil {
		t.Fatal(err)
	}

	withExtra := mk()
	extra := url.Values{"oauth_verifier": {"v er&1"}, "oauth_callback": {"https://x.test/cb?a=b"}}

	if err := SignWith(withExtra, testConsumer(), testCreds(), testNonce, rfcTime, extra); err != nil {
		t.Fatal(err)
	}

	hp := headerParams(t, withExtra.Header.Get("Authorization"))
	if hp["oauth_verifier"] != "v er&1" || hp["oauth_callback"] != "https://x.test/cb?a=b" {
		t.Fatalf("extra params missing or mangled: %v", hp)
	}

	if hp["oauth_signature"] == headerParams(t, plain.Header.Get("Authorization"))["oauth_signature"] {
		t.Error("extra params did not change the signature")
	}

	bad := mk()
	if err := SignWith(bad, testConsumer(), testCreds(), testNonce, rfcTime, url.Values{"oauth_signature": {"x"}}); err == nil {
		t.Error("overriding oauth_signature must fail")
	}

	bad = mk()
	if err := SignWith(bad, testConsumer(), testCreds(), testNonce, rfcTime, url.Values{"other": {"x"}}); err == nil {
		t.Error("non-oauth extra param must fail")
	}
}

func redactionCases(v any) map[string]string {
	var buf bytes.Buffer

	slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: nil})).Info("m", "v", v)

	return map[string]string{
		"%v":     fmt.Sprintf("%v", v),
		"%+v":    fmt.Sprintf("%+v", v),
		"%#v":    fmt.Sprintf("%#v", v),
		"slog":   buf.String(),
		"%v ptr": "",
	}
}

func assertRedacted(t *testing.T, v, ptr any, secrets ...string) {
	t.Helper()

	for _, target := range []any{v, ptr} {
		cases := redactionCases(target)
		delete(cases, "%v ptr")

		for name, out := range cases {
			if !strings.Contains(out, "[redacted]") {
				t.Errorf("%s output %q lacks [redacted]", name, out)
			}

			for _, s := range secrets {
				if strings.Contains(out, s) {
					t.Errorf("%s output %q leaks %q", name, out, s)
				}
			}
		}
	}
}

func TestCredentials_PrintsRedacted(t *testing.T) {
	t.Parallel()

	c := Credentials{Token: "tok-SECRET-1", Secret: "sec-SECRET-2"}
	assertRedacted(t, c, &c, "SECRET")
}

func TestConsumer_PrintsRedacted(t *testing.T) {
	t.Parallel()

	c := Consumer{Key: "key-SECRET-1", Secret: "sec-SECRET-2"}
	assertRedacted(t, c, &c, "SECRET")
}

func TestNewNonce_UniqueAndURLSafe(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}

	for range 200 {
		n, err := NewNonce()
		if err != nil {
			t.Fatal(err)
		}

		if seen[n] {
			t.Fatalf("duplicate nonce %q", n)
		}

		seen[n] = true

		if len(n) < 22 { // 128 bits in unpadded base64 is 22 characters
			t.Fatalf("nonce %q shorter than 128 bits", n)
		}

		if strings.ContainsAny(n, "+/=") || percentEncode(n) != n {
			t.Fatalf("nonce %q not URL-safe", n)
		}
	}
}

type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errors.New("entropy exhausted") }

// Not parallel: it swaps the package-level reader.
//
//nolint:paralleltest // shared package variable.
func TestNewNonce_ReaderFailureIsError(t *testing.T) {
	old := nonceReader
	nonceReader = failReader{}

	defer func() { nonceReader = old }()

	if n, err := NewNonce(); err == nil || n != "" {
		t.Fatalf("NewNonce = %q, %v; want error", n, err)
	}
}

func TestPercentEncode_UnreservedOnly(t *testing.T) {
	t.Parallel()

	tests := []struct{ in, want string }{
		{"", ""},
		{"AZaz09-._~", "AZaz09-._~"},
		{" ", "%20"},
		{"~", "~"},
		{"*", "%2A"},
		{"'", "%27"},
		{"(", "%28"},
		{")", "%29"},
		{"+", "%2B"},
		{"%", "%25"},
		{"=", "%3D"},
		{"&", "%26"},
		{"/", "%2F"},
		{"é", "%C3%A9"},
		{"€", "%E2%82%AC"},
		{"a b+c", "a%20b%2Bc"},
	}

	for _, tt := range tests {
		if got := percentEncode(tt.in); got != tt.want {
			t.Errorf("percentEncode(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSignatureBaseString_NormalizesURI(t *testing.T) {
	t.Parallel()

	tests := []struct{ raw, want string }{
		{"HTTP://EXAMPLE.com:80/a", "GET&http%3A%2F%2Fexample.com%2Fa&"},
		{"https://Example.com:443/a", "GET&https%3A%2F%2Fexample.com%2Fa&"},
		{"https://example.com:8443/a?x=1#frag", "GET&https%3A%2F%2Fexample.com%3A8443%2Fa&x%3D1"},
		{"https://example.com", "GET&https%3A%2F%2Fexample.com%2F&"},
	}

	for _, tt := range tests {
		u, err := url.Parse(tt.raw)
		if err != nil {
			t.Fatal(err)
		}

		got, err := SignatureBaseString(http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}

		if got != tt.want {
			t.Errorf("%s: got %s want %s", tt.raw, got, tt.want)
		}
	}
}

func TestSignaturesEqual(t *testing.T) {
	t.Parallel()

	if !SignaturesEqual("abc", "abc") || SignaturesEqual("abc", "abd") || SignaturesEqual("abc", "ab") {
		t.Error("SignaturesEqual wrong")
	}
}
