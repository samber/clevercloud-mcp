package clever

import (
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"time"
)

// Kind classifies a failed Clever Cloud call. Callers branch on it, never on
// the error message.
type Kind string

const (
	// KindUnauthorized is a 401, or a call made without a token: the token is
	// unknown, expired or revoked.
	KindUnauthorized Kind = "unauthorized"
	// KindForbidden is a 403: the token lacks a right or the user's role does.
	KindForbidden Kind = "forbidden"
	// KindNotFound is a 404. Clever Cloud also answers it for an id that does
	// not belong to the organisation in the path.
	KindNotFound Kind = "not_found"
	// KindRateLimited is a 429 that was not retried; Error.RetryAfter carries the wait.
	KindRateLimited Kind = "rate_limited"
	// KindUnreachable is a transport failure or a timeout. After a timeout the
	// server may still have applied a write: a redeploy can be running.
	KindUnreachable Kind = "unreachable"
	// KindUpstream is a 5xx after the retries, or any other unexpected status
	// (400, 3xx...): Error.Status holds the code.
	KindUpstream Kind = "upstream"
	// KindMalformed is an answer that is too large or cannot be decoded.
	KindMalformed Kind = "malformed"
	// KindNotAllowed is a request refused before any network call because it
	// matches no entry of Operations, or its path parameters are unusable.
	KindNotAllowed Kind = "not_allowed"

	// errorPrefix starts every Error message.
	errorPrefix = "clever cloud api: "
	// unknownKind names a non-*Error error in logs, without its text.
	unknownKind = "unknown"
)

// Error is a failed Clever Cloud call. Its text carries the kind and the HTTP
// status only: never a response body, a URL, a query string or a credential,
// since the message ends up in tool results and logs.
type Error struct {
	Kind   Kind
	Status int // 0 when no response was received.
	// RetryAfter is the wait the server asked for with a 429 (0 when none).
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

	return msg
}

// Unwrap exposes the cause to errors.Is and errors.As.
func (e *Error) Unwrap() error { return e.Cause }

// ErrorAttr returns the slog attribute for err: status and kind only, since
// the cause can quote what Clever Cloud answered.
func ErrorAttr(err error) slog.Attr {
	var ce *Error
	if !errors.As(err, &ce) {
		return slog.Group("clever", slog.String("kind", unknownKind))
	}

	return slog.Group("clever", slog.Int("status", ce.Status), slog.String("kind", string(ce.Kind)))
}

// stripURL drops the request URL net/http embeds in transport errors (it holds
// the query string), keeping the underlying cause.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}

	return err
}

var (
	// ErrUpstreamAuth is a 401 on a grant-bound call: Clever Cloud no longer
	// accepts the stored access token (revoked or expired). The *Error that
	// caused it stays reachable with errors.As.
	ErrUpstreamAuth = errors.New("clever cloud rejected the stored credentials")
	// ErrNoGrant is a call to a grant-checked operation that carries no grant. The
	// wall fails closed: it never treats a missing grant as permission.
	ErrNoGrant = errors.New("clever: grant-checked operation called without a grant")
	// ErrAddonLookup means an add-on id could not be resolved to its public id, so
	// the call it guards was refused (fail closed). It wraps the cause.
	ErrAddonLookup = errors.New("clever: add-on id could not be resolved")
)
