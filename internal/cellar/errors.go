package cellar

import (
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Kind classifies a failed Cellar call. Callers branch on it, never on the
// error message.
type Kind string

const (
	// KindUnauthorized is Cellar refusing the access key (unknown key id, wrong
	// signature): the add-on's keys were changed, or this server signs wrongly.
	KindUnauthorized Kind = "unauthorized"
	// KindForbidden is an access denied: the key may not do this on this bucket or object.
	KindForbidden Kind = "forbidden"
	// KindNotFound is a missing bucket or object.
	KindNotFound Kind = "not_found"
	// KindRateLimited is a 429 or a SlowDown that was not retried (or kept failing).
	KindRateLimited Kind = "rate_limited"
	// KindUnreachable is a transport failure or a timeout.
	KindUnreachable Kind = "unreachable"
	// KindUpstream is a 5xx after the retries or any other unexpected status.
	KindUpstream Kind = "upstream"
	// KindMalformed is an answer that is too large or cannot be decoded.
	KindMalformed Kind = "malformed"
	// KindInvalid is a request refused before any network call: a bucket name, a
	// key, a prefix or a lifetime that cannot be sent.
	KindInvalid Kind = "invalid"
	// KindConflict is a bucket name that is already taken. Cellar bucket names
	// are shared by every account of the cluster, so the name may belong to
	// someone else.
	KindConflict Kind = "conflict"
	// KindQuota is the add-on holding as many buckets as its key may own.
	KindQuota Kind = "quota"

	errorPrefix = "cellar: "
	// maxErrorBodyBytes bounds how much of an error body is read to find its code.
	maxErrorBodyBytes = 16 << 10
)

// knownCodes are the S3 error codes the server recognises. Anything else is
// dropped: a code comes from the network and ends up in a result.
var knownCodes = map[string]Kind{
	"InvalidAccessKeyId":    KindUnauthorized,
	"SignatureDoesNotMatch": KindUnauthorized,
	"AccessDenied":          KindForbidden,
	"NoSuchBucket":          KindNotFound,
	"NoSuchKey":             KindNotFound,
	"SlowDown":              KindRateLimited,
	"RequestTimeout":        KindUpstream,
	"InvalidBucketName":     KindInvalid,
	"BucketAlreadyExists":   KindConflict,
	codeBucketOwned:         KindConflict,
	"TooManyBuckets":        KindQuota,
	"InvalidArgument":       KindInvalid,
}

// codeBucketOwned is what Cellar answers (409) when the key already owns the
// bucket it was asked to create. CreateBucket turns it into a success.
const codeBucketOwned = "BucketAlreadyOwnedByYou"

// Error is a failed Cellar call. Its text carries the kind, the HTTP status and a
// known S3 code only: never a body, a URL, a bucket or a key name, since the
// message ends up in tool results and logs.
type Error struct {
	Kind   Kind
	Status int
	// Code is the S3 error code, one of a fixed list, or empty.
	Code string
	// RetryAfter is the wait the server asked for with a 429 or a 503 (0 when none).
	RetryAfter time.Duration
	// Cause is the underlying error, stripped of the request URL. Not part of Error().
	Cause error
}

// Error implements error.
func (e *Error) Error() string {
	msg := errorPrefix + string(e.Kind)
	if e.Status != 0 {
		msg += " (HTTP " + strconv.Itoa(e.Status) + ")"
	}

	if e.Code != "" {
		msg += " " + e.Code
	}

	return msg
}

// Unwrap exposes the cause to errors.Is and errors.As.
func (e *Error) Unwrap() error { return e.Cause }

func invalid(cause error) *Error { return &Error{Kind: KindInvalid, Cause: cause} }

// stripURL drops the request URL net/http embeds in transport errors: it holds
// the bucket and the key.
func stripURL(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok && ue.Err != nil {
		return ue.Err
	}

	return err
}

// statusError builds the error of a non-2xx answer. code is the S3 code read from
// the body (may be empty); header carries Retry-After.
func statusError(status int, code string, header http.Header, now time.Time) *Error {
	e := &Error{Status: status}
	if _, ok := knownCodes[code]; ok {
		e.Code = code
	}

	switch {
	case e.Code != "" && status >= http.StatusBadRequest && status < http.StatusInternalServerError && knownCodes[e.Code] != KindInvalid:
		e.Kind = knownCodes[e.Code]
	case status == http.StatusUnauthorized:
		e.Kind = KindUnauthorized
	case status == http.StatusForbidden:
		e.Kind = KindForbidden
	case status == http.StatusNotFound:
		e.Kind = KindNotFound
	case status == http.StatusTooManyRequests || e.Code == "SlowDown":
		e.Kind = KindRateLimited
	default:
		e.Kind = KindUpstream
	}

	if e.Kind == KindRateLimited {
		e.RetryAfter = retryAfter(header, now)
	}

	return e
}

// retryAfter reads a Retry-After header, in seconds or as an HTTP date.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := h.Get("Retry-After")
	if v == "" {
		return 0
	}

	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}

	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}

	return 0
}

// errorCode reads the <Code> of an S3 error body; any failure gives "".
func errorCode(body []byte) string {
	var doc struct {
		Code string `xml:"Code"`
	}

	if err := xml.Unmarshal(body, &doc); err != nil {
		return ""
	}

	return doc.Code
}
