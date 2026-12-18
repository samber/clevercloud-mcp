package cellar

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"sort"
	"strings"
	"time"
)

// AWS Signature Version 4 for S3: the header form signs the requests this server
// sends, the query form (presigning) signs the links it hands out.

const (
	// signingRegion is the region name Clever Cloud's documentation uses for
	// Cellar in its SDK examples; Cellar has one region and ignores the value, but
	// it is part of what is signed. GUESS: confirm on a real account.
	signingRegion = "default"
	// signingService is the service name of every S3-compatible signature.
	signingService = "s3"

	algorithm   = "AWS4-HMAC-SHA256"
	termination = "aws4_request"

	timeLayout = "20060102T150405Z"
	dateLayout = "20060102"

	// unsignedPayload is the payload hash of a presigned link: the body of the
	// request that uses it is not known when the link is made.
	unsignedPayload = "UNSIGNED-PAYLOAD"
	// emptyPayloadHash is the SHA-256 of an empty body, the payload of every
	// request this server sends.
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	headerHost        = "host"
	headerContentType = "content-type"
	headerAmzDate     = "x-amz-date"
	headerAmzSha256   = "x-amz-content-sha256"
)

// signer holds what a signature depends on besides the request.
type signer struct {
	keyID, secret, region string
}

func newSigner(c Credentials) signer {
	return signer{keyID: c.KeyID, secret: c.Secret, region: signingRegion}
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))

	return m.Sum(nil)
}

func hexSHA256(data string) string {
	sum := sha256.Sum256([]byte(data))

	return hex.EncodeToString(sum[:])
}

func (s signer) scope(t time.Time) string {
	return strings.Join([]string{t.UTC().Format(dateLayout), s.region, signingService, termination}, "/")
}

// signature is the final HMAC of a string to sign.
func (s signer) signature(t time.Time, stringToSign string) string {
	key := hmacSHA256([]byte("AWS4"+s.secret), t.UTC().Format(dateLayout))
	key = hmacSHA256(key, s.region)
	key = hmacSHA256(key, signingService)
	key = hmacSHA256(key, termination)

	return hex.EncodeToString(hmacSHA256(key, stringToSign))
}

// stringToSign builds the string every signature signs.
func (s signer) stringToSign(t time.Time, canonicalRequest string) string {
	return strings.Join([]string{algorithm, t.UTC().Format(timeLayout), s.scope(t), hexSHA256(canonicalRequest)}, "\n")
}

// canonicalRequest assembles the canonical request. path is already encoded,
// query is the canonical query string, headers maps lowercase names to values.
func canonicalRequest(method, path, query string, headers map[string]string, payloadHash string) (canonical, signedHeaders string) {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}

	sort.Strings(names)

	var block strings.Builder

	for _, name := range names {
		block.WriteString(name + ":" + trimHeaderValue(headers[name]) + "\n")
	}

	signedHeaders = strings.Join(names, ";")

	return strings.Join([]string{method, path, query, block.String(), signedHeaders, payloadHash}, "\n"), signedHeaders
}

// trimHeaderValue trims a header value and folds runs of spaces, as the
// canonical form requires.
func trimHeaderValue(v string) string { return strings.Join(strings.Fields(v), " ") }

// authorization signs a request sent with headers (Authorization form). The
// signed headers are host, x-amz-content-sha256 and x-amz-date.
func (s signer) authorization(method, path, query, host string, t time.Time) string {
	headers := map[string]string{
		headerHost:      host,
		headerAmzSha256: emptyPayloadHash,
		headerAmzDate:   t.UTC().Format(timeLayout),
	}

	canonical, signed := canonicalRequest(method, path, query, headers, emptyPayloadHash)

	return algorithm + " Credential=" + s.keyID + "/" + s.scope(t) +
		", SignedHeaders=" + signed + ", Signature=" + s.signature(t, s.stringToSign(t, canonical))
}

// presign returns the query string (canonical, signature last) of a presigned
// link. contentType, when not empty, is signed as a header the user of the link
// must send unchanged.
func (s signer) presign(method, path, host, contentType string, t time.Time, expires time.Duration) string {
	headers := map[string]string{headerHost: host}
	if contentType != "" {
		headers[headerContentType] = contentType
	}

	_, signed := canonicalRequest(method, path, "", headers, unsignedPayload)

	q := url.Values{
		"X-Amz-Algorithm":     {algorithm},
		"X-Amz-Credential":    {s.keyID + "/" + s.scope(t)},
		"X-Amz-Date":          {t.UTC().Format(timeLayout)},
		"X-Amz-Expires":       {itoa(int64(expires / time.Second))},
		"X-Amz-SignedHeaders": {signed},
	}
	query := canonicalQuery(q)

	canonical, _ := canonicalRequest(method, path, query, headers, unsignedPayload)

	return query + "&X-Amz-Signature=" + s.signature(t, s.stringToSign(t, canonical))
}

// canonicalQuery encodes and sorts query parameters as SigV4 requires: names and
// values percent-encoded (the slash too), sorted by encoded name.
func canonicalQuery(q url.Values) string {
	type pair struct{ k, v string }

	pairs := make([]pair, 0, len(q))

	for k, vs := range q {
		for _, v := range vs {
			pairs = append(pairs, pair{uriEncode(k, true), uriEncode(v, true)})
		}
	}

	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}

		return pairs[i].v < pairs[j].v
	})

	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		parts = append(parts, p.k+"="+p.v)
	}

	return strings.Join(parts, "&")
}

const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.~"

// uriEncode percent-encodes s as SigV4 requires: every byte but the unreserved
// ones (and the slash, unless encodeSlash) becomes %XX in upper case.
func uriEncode(s string, encodeSlash bool) string {
	const hexDigits = "0123456789ABCDEF"

	var b strings.Builder

	for i := range len(s) {
		c := s[i]

		switch {
		case strings.IndexByte(unreserved, c) >= 0, c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}

	return b.String()
}
