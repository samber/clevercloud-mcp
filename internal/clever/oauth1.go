// Package clever talks to the Clever Cloud API. This file holds the OAuth 1.0a
// (RFC 5849) request signer Clever Cloud requires on every call.
package clever

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // HMAC-SHA1 is the only signature method Clever Cloud documents; the protocol requires it.
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	redacted = "[redacted]"

	// signatureMethod is the only method Clever Cloud documents.
	signatureMethod = "HMAC-SHA1"
	// oauthVersion is fixed by RFC 5849 section 3.1.
	oauthVersion = "1.0"
	// oauthPrefix marks protocol parameters; extra parameters must carry it so they cannot shadow API parameters.
	oauthPrefix = "oauth_"
	// formContentType is the only body type RFC 5849 section 3.4.1.3.1 folds into the signature.
	formContentType = "application/x-www-form-urlencoded"
	// nonceBytes gives 128 bits of entropy, enough that a random nonce never repeats in practice.
	nonceBytes = 16

	paramConsumerKey = "oauth_consumer_key"
	paramAccess      = "oauth_token"
	paramMethod      = "oauth_signature_method"
	paramTimestamp   = "oauth_timestamp"
	paramNonce       = "oauth_nonce"
	paramVersion     = "oauth_version"
	paramSignature   = "oauth_signature"

	httpDefaultPort  = "80"
	httpsDefaultPort = "443"
	hexDigits        = "0123456789ABCDEF" // RFC 5849 section 3.6 requires uppercase hex.
)

// nonceReader is the entropy source of NewNonce; tests replace it to force a failure.
var nonceReader io.Reader = rand.Reader

// Consumer is the OAuth consumer (the registered application) key and secret.
type Consumer struct{ Key, Secret string }

// Credentials is an OAuth token and its secret. Both are empty for the request-token step.
type Credentials struct{ Token, Secret string }

// String hides the consumer key and secret.
func (Consumer) String() string { return redacted }

// GoString hides the consumer key and secret from %#v.
func (Consumer) GoString() string { return redacted }

// LogValue hides the consumer key and secret from slog.
func (Consumer) LogValue() slog.Value { return slog.StringValue(redacted) }

// String hides the token and its secret.
func (Credentials) String() string { return redacted }

// GoString hides the token and its secret from %#v.
func (Credentials) GoString() string { return redacted }

// LogValue hides the token and its secret from slog.
func (Credentials) LogValue() slog.Value { return slog.StringValue(redacted) }

// NewNonce returns 128 random bits as unpadded URL-safe base64.
func NewNonce() (string, error) {
	b := make([]byte, nonceBytes)
	if _, err := io.ReadFull(nonceReader, b); err != nil {
		return "", fmt.Errorf("read nonce entropy: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(b), nil
}

// percentEncode encodes s per RFC 5849 section 3.6: only A-Z a-z 0-9 - . _ ~ stay
// literal, every other byte becomes %XX with uppercase hex (a space is %20, never +).
func percentEncode(s string) string {
	var b strings.Builder

	b.Grow(len(s))

	for i := range len(s) {
		c := s[i]
		if isUnreserved(c) {
			b.WriteByte(c)
			continue
		}

		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0F])
	}

	return b.String()
}

func isUnreserved(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

type pair struct{ name, value string }

// parsePairs decodes a query string or form body, keeping duplicates and empty values
// (url.ParseQuery would silently drop malformed pairs, which would change the signature).
func parsePairs(raw string) ([]pair, error) {
	var out []pair

	for seg := range strings.SplitSeq(raw, "&") {
		if seg == "" {
			continue
		}

		n, v, _ := strings.Cut(seg, "=")

		name, err := url.QueryUnescape(n)
		if err != nil {
			return nil, errors.New("malformed percent-encoding in parameters")
		}

		value, err := url.QueryUnescape(v)
		if err != nil {
			return nil, errors.New("malformed percent-encoding in parameters")
		}

		out = append(out, pair{name, value})
	}

	return out, nil
}

// baseStringURI is RFC 5849 section 3.4.1.2: lowercase scheme and host, default port
// dropped, no query, no fragment.
func baseStringURI(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())

	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}

	port := u.Port()
	isDefault := scheme == "http" && port == httpDefaultPort || scheme == "https" && port == httpsDefaultPort

	if port != "" && !isDefault {
		host += ":" + port
	}

	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}

	return scheme + "://" + host + path
}

// SignatureBaseString builds the RFC 5849 section 3.4.1 base string:
// METHOD & encoded base URI & encoded normalized parameters.
//
// The parameters are the query of u plus params, which must hold the oauth_*
// protocol parameters (without oauth_signature) and, for a form-encoded request,
// the body parameters. Names and values are percent-encoded, then sorted by name
// and value. A verifier (such as a fake server) calls this with the parameters it
// received.
func SignatureBaseString(method string, u *url.URL, params url.Values) (string, error) {
	query, err := parsePairs(u.RawQuery)
	if err != nil {
		return "", err
	}

	all := make([]pair, 0, len(query)+len(params))

	for _, p := range query {
		all = append(all, pair{percentEncode(p.name), percentEncode(p.value)})
	}

	for name, values := range params {
		for _, v := range values {
			all = append(all, pair{percentEncode(name), percentEncode(v)})
		}
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].name != all[j].name {
			return all[i].name < all[j].name
		}

		return all[i].value < all[j].value
	})

	parts := make([]string, len(all))
	for i, p := range all {
		parts[i] = p.name + "=" + p.value
	}

	return strings.ToUpper(method) + "&" + percentEncode(baseStringURI(u)) + "&" + percentEncode(strings.Join(parts, "&")), nil
}

// HMACSignature returns the base64 HMAC-SHA1 of base, keyed by
// percentEncode(consumerSecret) "&" percentEncode(tokenSecret) (RFC 5849 section 3.4.2).
func HMACSignature(base, consumerSecret, tokenSecret string) string {
	mac := hmac.New(sha1.New, []byte(percentEncode(consumerSecret)+"&"+percentEncode(tokenSecret)))
	mac.Write([]byte(base)) // hash.Hash.Write never returns an error.

	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// SignaturesEqual compares two signatures in constant time.
func SignaturesEqual(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }

// Sign sets the Authorization header of req with an OAuth 1.0a HMAC-SHA1 signature.
func Sign(req *http.Request, c Consumer, cred Credentials, nonce string, at time.Time) error {
	return SignWith(req, c, cred, nonce, at, nil)
}

// SignWith is Sign with extra oauth_* parameters (oauth_callback for the
// request-token step, oauth_verifier for the access-token step). Extra
// parameters are signed and sent in the header. An empty cred.Token omits
// oauth_token, as the request-token step requires.
func SignWith(req *http.Request, c Consumer, cred Credentials, nonce string, at time.Time, extra url.Values) error {
	oauth := url.Values{
		paramConsumerKey: {c.Key},
		paramMethod:      {signatureMethod},
		paramTimestamp:   {strconv.FormatInt(at.Unix(), 10)},
		paramNonce:       {nonce},
		paramVersion:     {oauthVersion},
	}

	if cred.Token != "" {
		oauth.Set(paramAccess, cred.Token)
	}

	for name, values := range extra {
		if !strings.HasPrefix(name, oauthPrefix) || name == paramSignature {
			return fmt.Errorf("extra parameter %q is not allowed", name)
		}

		if _, taken := oauth[name]; taken {
			return fmt.Errorf("extra parameter %q is already set", name)
		}

		oauth[name] = append([]string(nil), values...)
	}

	signed := make(url.Values, len(oauth))
	maps.Copy(signed, oauth)

	body, err := formBodyParams(req)
	if err != nil {
		return err
	}

	for _, p := range body {
		signed.Add(p.name, p.value)
	}

	base, err := SignatureBaseString(req.Method, req.URL, signed)
	if err != nil {
		return err
	}

	oauth.Set(paramSignature, HMACSignature(base, c.Secret, cred.Secret))
	req.Header.Set("Authorization", authorizationHeader(oauth))

	return nil
}

// formBodyParams returns the body parameters when, and only when, the body is
// form-encoded. It restores req.Body so the request can still be sent.
func formBodyParams(req *http.Request) ([]pair, error) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, nil
	}

	mt, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || mt != formContentType {
		return nil, nil //nolint:nilerr // a missing or odd content type just means the body is not signed.
	}

	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}

	if err := req.Body.Close(); err != nil {
		return nil, fmt.Errorf("close request body: %w", err)
	}

	req.Body = io.NopCloser(strings.NewReader(string(raw)))

	return parsePairs(string(raw))
}

// authorizationHeader renders the parameters as `OAuth name="value", ...`, sorted
// by name so the output is deterministic.
func authorizationHeader(oauth url.Values) string {
	names := make([]string, 0, len(oauth))
	for name := range oauth {
		names = append(names, name)
	}

	sort.Strings(names)

	parts := make([]string, 0, len(names))

	for _, name := range names {
		for _, v := range oauth[name] {
			parts = append(parts, percentEncode(name)+`="`+percentEncode(v)+`"`)
		}
	}

	return "OAuth " + strings.Join(parts, ", ")
}
