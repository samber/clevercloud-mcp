package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"syscall"
	"time"

	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/dbquery"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Tool error messages returned to the assistant. They never carry tool
// arguments, ids, URLs or Clever Cloud response bodies: tool errors are logged
// and shown to the user.
const (
	// msgReconnect answers a call whose connection has no usable grant or whose
	// Clever Cloud access token was refused. Only reconnecting fixes both.
	msgReconnect = "Clever Cloud access was revoked or expired; reconnect this connector"
	// msgNotAvailable answers a call to a tool this connection does not list,
	// and to a tool that does not exist: the answer must not tell them apart.
	msgNotAvailable = "this tool is not available for this connection; its access level or settings do not include it, and they can only be changed by reconnecting the connector"

	// The not-granted messages name the part of the selection that refused the
	// call, in words, and say how to change it.
	msgNotGrantedOrg      = "this organisation is not part of what this connection may access; the selection can only be changed by reconnecting the connector"
	msgNotGrantedResource = "this application or add-on is not part of what this connection may access; the selection can only be changed by reconnecting the connector"
	msgNotGrantedReadOnly = "this connection has read-only access, so this change is not allowed; the access level can only be changed by reconnecting the connector"
	msgNotGrantedMetrics  = "metrics are turned off for this connection; this can only be changed by reconnecting the connector"
	msgNotGrantedBilling  = "credits and billing are turned off for this connection; this can only be changed by reconnecting the connector"
	msgNotGrantedDelete   = "deleting applications and add-ons is turned off for this connection; this can only be changed by reconnecting the connector"
	// The database messages: reading is the engine's first switch, writing its second.
	msgNotGrantedDatabase      = "queries on this kind of database are turned off for this connection; this can only be changed by reconnecting the connector"
	msgNotGrantedDatabaseWrite = "writing to this kind of database is turned off for this connection (read mode still works); this can only be changed by reconnecting the connector"
	msgNotGrantedS3List        = "listing Cellar buckets and objects is turned off for this connection; this can only be changed by reconnecting the connector"
	msgNotGrantedS3Get         = "reading Cellar objects is turned off for this connection; this can only be changed by reconnecting the connector"
	msgNotGrantedS3Write       = "uploading and deleting Cellar objects is turned off for this connection; this can only be changed by reconnecting the connector"

	// The Cellar messages never carry a bucket, a key or a host: tool errors are
	// logged and shown to the user.
	msgCellarNotFound = "not found: check the bucket name and the object key with cellar_list_buckets and cellar_list_objects"
	// msgCellarForbidden is a 403: the add-on's own key may not do this, which
	// reconnecting does not change.
	msgCellarForbidden = "Cellar refused this request: the add-on's access key may not do this on that bucket or object"
	// msgCellarKeyRejected is Cellar refusing the access key itself. The key is
	// read from the add-on at each call, so a retry picks up a rotated one.
	msgCellarKeyRejected = "Cellar rejected the add-on's access key; retry once, and if it persists check the add-on in the Clever Cloud console"
	msgCellarUpstream    = "Cellar returned an error; retry later"
	// msgCellarBucketTaken is a 409 on a bucket creation: Cellar bucket names are
	// shared by every account of the cluster, so the name may be someone else's.
	msgCellarBucketTaken = "this bucket name is already taken, possibly by another Cellar account (names are shared by all accounts): choose another name, or check cellar_list_buckets in case it is already yours"
	// msgCellarBucketLimit is Cellar refusing one more bucket for this add-on's key.
	msgCellarBucketLimit = "this Cellar add-on already holds the most buckets its key may own: delete one in the Clever Cloud console or use another add-on"
	msgCellarUnreachable = "Cellar is unreachable, retry later"
	// msgCellarBadInput shows a correct call.
	msgCellarBadInput = `invalid input: give organisation_id from list_organisations, addon_id of a Cellar add-on from list_addons, a bucket name from cellar_list_buckets and an object key from cellar_list_objects; example: {"organisation_id":"orga_...","addon_id":"addon_...","items":[{"bucket":"my-bucket","key":"dir/file.txt"}]}`
	msgNotCellar      = "this add-on is not a Cellar object storage add-on: take addon_id from list_addons, one whose provider is cellar-addon"
	// msgCellarHost refuses an endpoint outside Clever Cloud's domains.
	msgCellarHost = "this add-on's endpoint is not a Clever Cloud host, so nothing was sent to it"

	// msgNotFound also covers an id that exists in another organisation: Clever
	// Cloud answers 404 for both.
	msgNotFound = "not found: check that the ids come from list_organisations and the list tools, and that the application or add-on belongs to that organisation"
	// msgForbidden is a 403: the Clever Cloud account lacks a right here, which
	// reconnecting does not change.
	msgForbidden = "Clever Cloud refused this request: the connected account lacks the right to see this"
	// msgUpstream is a 5xx or an unexpected answer; the body is never shown.
	msgUpstream = "Clever Cloud returned an error; retry later"
	// msgUnreachable covers timeouts, refused connections and DNS failures.
	msgUnreachable = "Clever Cloud is unreachable, retry later"
	// msgMaybeApplied ends msgUnreachable for a write: the change may have been
	// applied before the connection broke.
	msgMaybeApplied = "; the change may already have been applied, so check before repeating it"
	// msgCanceled answers a call the client canceled; it rarely reaches the
	// client, which stopped waiting.
	msgCanceled = "canceled"
	// msgInternal replaces any error whose text was not built to be shown; the
	// middleware logs the real cause.
	msgInternal = "internal error"
	msgNoUser   = "internal error: no authenticated user"
	// msgBadInput answers an argument this server refuses; it shows a correct
	// call with placeholder ids.
	msgBadInput = `invalid input: use ids from list_organisations and the list tools, a limit between 1 and 100, and response_format "concise" or "detailed"; example: {"organisation_id":"orga_...","application_id":"app_...","limit":10,"response_format":"concise"}`
	// msgInvalidInput is logged for a call the input schema refused; the client
	// got go-sdk's own validation message.
	msgInvalidInput = "invalid input"
	// msgInvalidSensitiveInput answers a call to a tool that takes secret values
	// when the input schema refuses it: the arguments are not quoted, as the text
	// of a schema error can repeat the offending value.
	msgInvalidSensitiveInput = "invalid input: the arguments do not match the tool's input schema (item count, and a string for every field); they are not quoted here because they can hold secret values"
	// msgRateLimitedNoDelay answers a rate limit with no usable Retry-After.
	msgRateLimitedNoDelay = "rate limited, retry later"
	// Prefix and suffix around the wait, in whole seconds.
	msgRateLimitedPrefix = "rate limited, retry after "
	msgRateLimitedSuffix = " s"
)

// Tool call statuses, in logs and in the tool_calls metric.
const (
	statusOK          = "ok"
	statusError       = "error"
	statusRateLimited = "rate_limited"
	statusCanceled    = "canceled"
	// statusInvalidInput marks a call the input schema refused before any
	// handler ran.
	statusInvalidInput = "invalid_input"
	// statusRefused marks a call the registry gate or the grant refused.
	statusRefused = "refused"
)

// keyErrorClass is the log key of a failed call's error class: one of the
// errorClass* labels, never the raw error text, which may quote data.
const keyErrorClass = "error_class"

// Error classes of failed calls, in logs only.
const (
	errorClassPanic     = "panic"
	errorClassInternal  = "internal"
	errorClassNoUser    = "no_user"
	errorClassNoGrant   = "no_grant"
	errorClassGrantRead = "grant_read"
	errorClassRejected  = "clever_rejected"
	errorClassKind      = "clever_unexpected_kind"
	// The classes below are expected outcomes, logged at info: the client got
	// a message telling it what to change, and nothing is wrong on the server.
	errorClassNotFound     = "not_found"
	errorClassForbidden    = "forbidden"
	errorClassUnauthorized = "unauthorized"
	errorClassRateLimited  = "rate_limited"
	errorClassGrantRefused = "grant_refused"
	errorClassBadInput     = "bad_input"
	errorClassCanceled     = "canceled"
	errorClassConflict     = "conflict"
	errorClassQuota        = "quota"
	// errorClassClient labels an error built with a message and nothing else.
	errorClassClient = "client_error"
	// errorClassScrubOverflow marks a log read refused because the values to hide
	// outnumbered what the scrubber holds.
	errorClassScrubOverflow = "scrub_overflow"
	// Database tool classes: the database refused the login, could not be reached,
	// ran out of time, or the provider gave no read-only user.
	errorClassDBAuth        = "db_auth"
	errorClassDBUnreachable = "db_unreachable"
	errorClassDBTimeout     = "db_timeout"
	errorClassDBReadOnly    = "db_no_read_only_user"
	// Unreachable classes, from the network cause.
	errorClassTimeout     = "timeout"
	errorClassDNS         = "dns"
	errorClassRefused     = "connection_refused"
	errorClassNetwork     = "network"
	errorClassUnreachable = "unreachable"
)

// Rate-limit kinds of the rate_limited metric: the per-user read and write
// buckets, the application-wide bucket, and Clever Cloud's own 429.
const (
	rateKindRead     = "read"
	rateKindWrite    = "write"
	rateKindGlobal   = "global"
	rateKindUpstream = "upstream"
)

// toolError is an error whose message is final and safe for the assistant.
type toolError struct {
	msg string
	// class labels a failure worth logging above info (errorClass*); empty
	// for expected outcomes such as not found or a refusal.
	class string
	// errType is the Go type of the underlying error or panic value.
	errType string
	// stack is a panic's stack trace.
	stack string
	// rateKind is set when a rate limit refused the call.
	rateKind string
	// unreachable marks a call that got no answer from Clever Cloud.
	unreachable bool
	// canceled marks a call whose context the client canceled.
	canceled bool
	// invalidInput marks a call the input schema refused.
	invalidInput bool
	// refused marks a call the registry gate or the grant refused.
	refused bool
	// upstreamStatus is the HTTP status of a failed Clever Cloud call, for the log.
	upstreamStatus int
	// upstreamKind is the clever.Kind of a failed Clever Cloud call, for the log:
	// msgUpstream covers a 5xx, an unexpected status and an undecodable answer.
	upstreamKind clever.Kind
	// db is set for a failed database connection: what the log and the answer say
	// about it. Nil for every other failure.
	db *dbFailureInfo
}

// dbFailureInfo is what a failed database connection adds to the log line.
type dbFailureInfo struct {
	engine, addonID string
	// kind is the stable reason (dbquery.ErrorKind).
	kind dbquery.ErrorKind
	// text is the underlying error's text with the connection's secrets removed.
	text string
}

// expectedClasses are the classes of failures that need no action on the
// server: the client was told what to change. They log at info, any other class
// at error (warn when Clever Cloud is unreachable).
var expectedClasses = map[string]struct{}{
	errorClassNotFound: {}, errorClassForbidden: {}, errorClassUnauthorized: {},
	errorClassRateLimited: {}, errorClassGrantRefused: {}, errorClassBadInput: {},
	errorClassCanceled: {}, errorClassClient: {}, errorClassConflict: {}, errorClassQuota: {},
}

// logClass is the class a failure is logged under: the class set where the
// error was built, else one derived from its flags, so no failure goes to the
// log without one.
func (e *toolError) logClass() string {
	switch {
	case e.class != "":
		return e.class
	case e.rateKind != "":
		return errorClassRateLimited
	case e.canceled:
		return errorClassCanceled
	case e.invalidInput:
		return errorClassBadInput
	case e.refused:
		return errorClassGrantRefused
	}

	return errorClassClient
}

func (e *toolError) Error() string { return e.msg }

func newToolError(msg string) error { return &toolError{msg: msg} }

// refusal is a toolError for a call the grant or the gate refused.
func refusal(msg string) error {
	return &toolError{msg: msg, refused: true, class: errorClassGrantRefused}
}

// internalError hides err behind msgInternal, keeping only its type for the
// log: its text may quote data.
func internalError(err error) error {
	return &toolError{msg: msgInternal, class: errorClassInternal, errType: fmt.Sprintf("%T", err)}
}

// badInput is msgBadInput, for an argument this server refuses.
func badInput() error { return newToolError(msgBadInput) }

// publicError is err as the assistant sees it: a toolError without its log
// details, or err itself.
func publicError(err error) error {
	if te, ok := errors.AsType[*toolError](err); ok {
		return newToolError(te.msg)
	}

	return err
}

// rateLimitedMessage tells the assistant how long to wait, in whole seconds
// rounded up so it never retries too early.
func rateLimitedMessage(retry time.Duration) string {
	if retry <= 0 {
		return msgRateLimitedNoDelay
	}

	secs := int64(math.Ceil(retry.Seconds()))

	return msgRateLimitedPrefix + strconv.FormatInt(secs, 10) + msgRateLimitedSuffix
}

// grantRefusals maps each part of the grant that can refuse a call to the text
// the assistant sees.
var grantRefusals = []struct {
	err error
	msg string
}{
	{grants.ErrReadOnly, msgNotGrantedReadOnly},
	{grants.ErrMetricsDisabled, msgNotGrantedMetrics},
	{grants.ErrBillingDisabled, msgNotGrantedBilling},
	{grants.ErrDeleteDisabled, msgNotGrantedDelete},
	{grants.ErrDatabaseDisabled, msgNotGrantedDatabase},
	{grants.ErrDatabaseWriteDisabled, msgNotGrantedDatabaseWrite},
	{grants.ErrS3ListDisabled, msgNotGrantedS3List},
	{grants.ErrS3GetDisabled, msgNotGrantedS3Get},
	{grants.ErrS3WriteDisabled, msgNotGrantedS3Write},
	{grants.ErrOrgNotGranted, msgNotGrantedOrg},
	{grants.ErrResourceNotGranted, msgNotGrantedResource},
}

// mapError turns any error of a tool call into the message the assistant sees.
// Clever Cloud failures are mapped by Kind only, never by their message. Errors
// whose text was not built for the assistant become msgInternal. writes is true
// for a tool that changes something: only then does an unreachable Clever Cloud
// warn that the change may have been applied.
func mapError(err error, writes bool) error {
	if te, ok := errors.AsType[*toolError](err); ok {
		return te
	}

	if ce, ok := errors.AsType[*clever.Error](err); ok {
		return fromCleverError(ce, writes)
	}

	if ce, ok := errors.AsType[*cellar.Error](err); ok {
		return fromCellarError(ce, writes)
	}

	if errors.Is(err, clever.ErrUpstreamAuth) {
		return &toolError{msg: msgReconnect, class: errorClassUnauthorized}
	}

	for _, r := range grantRefusals {
		if errors.Is(err, r.err) {
			return refusal(r.msg)
		}
	}

	switch {
	case errors.Is(err, cellar.ErrNotCellar):
		return &toolError{msg: msgNotCellar, class: errorClassBadInput}
	case errors.Is(err, cellar.ErrHostNotAllowed), errors.Is(err, cellar.ErrBadCredentials):
		return &toolError{msg: msgCellarHost, class: errorClassBadInput}
	case errors.Is(err, grants.ErrInvalidRequest):
		// A request the client refuses to build (an id with odd characters, a
		// kind or size it does not serve).
		return &toolError{msg: msgBadInput, class: errorClassBadInput}
	case errors.Is(err, context.Canceled):
		return &toolError{msg: msgCanceled, canceled: true, class: errorClassCanceled}
	case errors.Is(err, context.DeadlineExceeded):
		return &toolError{msg: unreachableMessage(writes), class: errorClassTimeout, unreachable: true}
	}

	return internalError(err)
}

func unreachableMessage(writes bool) string {
	if writes {
		return msgUnreachable + msgMaybeApplied
	}

	return msgUnreachable
}

// fromCleverError maps a Clever Cloud failure by its Kind.
func fromCleverError(e *clever.Error, writes bool) error {
	switch e.Kind {
	case clever.KindRateLimited:
		return &toolError{msg: rateLimitedMessage(e.RetryAfter), rateKind: rateKindUpstream, class: errorClassRateLimited, upstreamStatus: e.Status, upstreamKind: e.Kind}
	case clever.KindNotFound:
		return &toolError{msg: msgNotFound, class: errorClassNotFound, upstreamStatus: e.Status, upstreamKind: e.Kind}
	case clever.KindUnauthorized:
		return &toolError{msg: msgReconnect, class: errorClassUnauthorized, upstreamStatus: e.Status, upstreamKind: e.Kind}
	case clever.KindForbidden:
		return &toolError{msg: msgForbidden, class: errorClassForbidden, upstreamStatus: e.Status, upstreamKind: e.Kind}
	case clever.KindUpstream, clever.KindMalformed:
		return &toolError{msg: msgUpstream, class: errorClassRejected, upstreamStatus: e.Status, upstreamKind: e.Kind}
	case clever.KindUnreachable:
		return &toolError{msg: unreachableMessage(writes), class: networkClass(e.Unwrap()), unreachable: true, upstreamKind: e.Kind}
	case clever.KindNotAllowed:
		// An id with characters the client refuses to put in a path.
		return &toolError{msg: msgBadInput, class: errorClassBadInput, upstreamKind: e.Kind}
	}

	return &toolError{msg: msgInternal, class: errorClassKind, upstreamStatus: e.Status, upstreamKind: e.Kind}
}

// fromCellarError maps a Cellar failure by its Kind, as fromCleverError does for
// Clever Cloud's.
func fromCellarError(e *cellar.Error, writes bool) error {
	// A call the client canceled reaches here as an unreachable Cellar.
	if errors.Is(e, context.Canceled) {
		return &toolError{msg: msgCanceled, canceled: true, class: errorClassCanceled}
	}

	switch e.Kind {
	case cellar.KindRateLimited:
		return &toolError{msg: rateLimitedMessage(e.RetryAfter), rateKind: rateKindUpstream, class: errorClassRateLimited, upstreamStatus: e.Status}
	case cellar.KindNotFound:
		return &toolError{msg: msgCellarNotFound, class: errorClassNotFound, upstreamStatus: e.Status}
	case cellar.KindConflict:
		return &toolError{msg: msgCellarBucketTaken, class: errorClassConflict, upstreamStatus: e.Status}
	case cellar.KindQuota:
		return &toolError{msg: msgCellarBucketLimit, class: errorClassQuota, upstreamStatus: e.Status}
	case cellar.KindUnauthorized:
		return &toolError{msg: msgCellarKeyRejected, class: errorClassRejected, upstreamStatus: e.Status}
	case cellar.KindForbidden:
		return &toolError{msg: msgCellarForbidden, class: errorClassForbidden, upstreamStatus: e.Status}
	case cellar.KindUpstream, cellar.KindMalformed:
		return &toolError{msg: msgCellarUpstream, class: errorClassRejected, upstreamStatus: e.Status}
	case cellar.KindUnreachable:
		msg := msgCellarUnreachable
		if writes {
			msg += msgMaybeApplied
		}

		return &toolError{msg: msg, class: networkClass(e.Unwrap()), unreachable: true}
	case cellar.KindInvalid:
		return &toolError{msg: msgCellarBadInput, class: errorClassBadInput}
	}

	return &toolError{msg: msgInternal, class: errorClassKind, upstreamStatus: e.Status}
}

// networkClass labels the network cause of an unreachable Clever Cloud without
// its text, which names hosts and addresses.
func networkClass(cause error) string {
	var (
		netErr net.Error
		dnsErr *net.DNSError
	)

	switch {
	case cause == nil:
		return errorClassUnreachable
	case errors.As(cause, &dnsErr):
		return errorClassDNS
	case errors.Is(cause, context.DeadlineExceeded), errors.As(cause, &netErr) && netErr.Timeout():
		return errorClassTimeout
	case errors.Is(cause, syscall.ECONNREFUSED):
		return errorClassRefused
	}

	return errorClassNetwork
}
