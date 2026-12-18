package cellar

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The AWS documentation's worked examples for Signature Version 4 on S3
// (docs.aws.amazon.com, "Signature Calculations for the Authorization Header"
// and "Authenticating Requests: Using Query Parameters"). They pin the signer
// against the specification, not against itself.
const (
	awsExampleKeyID  = "AKIAIOSFODNN7EXAMPLE"                     //nolint:gosec // G101: the key AWS publishes in its documentation.
	awsExampleSecret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY" //nolint:gosec // G101: the secret AWS publishes in its documentation.
	awsExampleHost   = "examplebucket.s3.amazonaws.com"
)

var awsExampleTime = time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)

func awsExampleSigner() signer {
	return signer{keyID: awsExampleKeyID, secret: awsExampleSecret, region: "us-east-1"}
}

func TestSigner_AWSExamplePresignedGet(t *testing.T) {
	t.Parallel()

	query := awsExampleSigner().presign("GET", "/test.txt", awsExampleHost, "", awsExampleTime, 86400*time.Second)

	assert.Equal(t, "X-Amz-Algorithm=AWS4-HMAC-SHA256"+
		"&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request"+
		"&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400&X-Amz-SignedHeaders=host"+
		"&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404", query)
}

func TestSigner_AWSExampleHeaderRequestStringToSign(t *testing.T) {
	t.Parallel()

	// "GET Object": GET /test.txt, signed headers host, range, x-amz-content-sha256
	// and x-amz-date. The signer sends no Range header, so only the building blocks
	// are pinned here: the canonical request with a range header, and its signature.
	headers := map[string]string{
		"host":                 awsExampleHost,
		"range":                "bytes=0-9",
		"x-amz-content-sha256": emptyPayloadHash,
		"x-amz-date":           "20130524T000000Z",
	}

	canonical, signed := canonicalRequest("GET", "/test.txt", "", headers, emptyPayloadHash)
	assert.Equal(t, "host;range;x-amz-content-sha256;x-amz-date", signed)

	s := awsExampleSigner()
	assert.Equal(t, "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
		s.signature(awsExampleTime, s.stringToSign(awsExampleTime, canonical)))
}

func TestSigner_ScopeAndHeaders(t *testing.T) {
	t.Parallel()

	s := newSigner(Credentials{Host: "h.clever-cloud.com", KeyID: "KEY", Secret: "secret"})
	auth := s.authorization("GET", "/", "", testHost, awsExampleTime)

	assert.True(t, strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=KEY/20130524/default/s3/aws4_request, "), auth)
	assert.Contains(t, auth, "SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=")
	assert.NotContains(t, auth, "secret")
}

func TestPresign_SignsContentTypeWhenGiven(t *testing.T) {
	t.Parallel()

	s := awsExampleSigner()
	plain := s.presign("PUT", "/b/k", awsExampleHost, "", awsExampleTime, time.Minute)
	typed := s.presign("PUT", "/b/k", awsExampleHost, "image/png", awsExampleTime, time.Minute)

	assert.Contains(t, plain, "X-Amz-SignedHeaders=host&")
	assert.Contains(t, typed, "X-Amz-SignedHeaders=content-type%3Bhost&")
	assert.NotEqual(t, plain, typed)
}

func TestUriEncode(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "a%20b%2Bc/d~e-f_g.h", uriEncode("a b+c/d~e-f_g.h", false))
	assert.Equal(t, "a%2Fb", uriEncode("a/b", true))
	assert.Equal(t, "%C3%A9", uriEncode("é", false))
	assert.Equal(t, "%3D%26%3F", uriEncode("=&?", true))
}

func TestCanonicalQuery_SortsAndEncodes(t *testing.T) {
	t.Parallel()

	got := canonicalQuery(map[string][]string{"prefix": {"a b/"}, "list-type": {"2"}, "delimiter": {"/"}})
	assert.Equal(t, "delimiter=%2F&list-type=2&prefix=a%20b%2F", got)
	assert.Empty(t, canonicalQuery(nil))
}

func TestHostValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range [][2]string{
		{testHost, testHost},
		{"https://" + testHost, testHost},
		{" Cellar-C2.Services.Clever-Cloud.com/ ", testHost},
		{"cellar.example.clever.cloud", "cellar.example.clever.cloud"},
	} {
		c, err := NewCredentials(tc[0], "KEY", "secret")
		require.NoError(t, err, tc[0])
		assert.Equal(t, tc[1], c.Host)
	}

	for _, bad := range []string{
		"", "http://cellar-c2.services.clever-cloud.com", "cellar-c2.services.clever-cloud.com:8080",
		"cellar-c2.services.clever-cloud.com/path", "evil.example.com", "clever-cloud.com", "127.0.0.1",
		"evil.example.com#.clever-cloud.com", "user@cellar.clever-cloud.com", "evilclever-cloud.com",
		"cellar.clever-cloud.com.evil.com", "[::1]", "a..clever-cloud.com", "-a.clever-cloud.com",
	} {
		_, err := NewCredentials(bad, "KEY", "secret")
		assert.ErrorIs(t, err, ErrHostNotAllowed, bad)
	}
}

func TestCredentialsValidationAndRedaction(t *testing.T) {
	t.Parallel()

	for _, tc := range [][2]string{{"", "s"}, {"k", ""}, {"k k", "s"}, {"k", "s\n"}, {strings.Repeat("a", 300), "s"}, {"k", "é"}} {
		_, err := NewCredentials(testHost, tc[0], tc[1])
		require.ErrorIs(t, err, ErrBadCredentials, tc)
	}

	c := Credentials{Host: "h", KeyID: "SECRETKEYID", Secret: "SECRETVALUE"}
	for _, printed := range []string{c.String(), c.GoString()} {
		assert.Equal(t, "[redacted]", printed)
	}

	assert.Equal(t, "[redacted]", c.LogValue().String())
}
