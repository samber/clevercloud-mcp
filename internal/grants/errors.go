package grants

import "errors"

// reconnectHint ends every refusal so the end user knows the only way to
// change the selection. Ids are never put in these messages.
const reconnectHint = "the selection can only be changed by reconnecting the connector"

var (
	// ErrReadOnly refuses a write on a read-only connection.
	ErrReadOnly = errors.New("this connection is read-only, so this change is not allowed; " + reconnectHint)
	// ErrMetricsDisabled refuses a metrics query when the metrics switch is off.
	ErrMetricsDisabled = errors.New("metrics are turned off for this connection; " + reconnectHint)
	// ErrOrgNotGranted refuses an organisation outside the selection.
	ErrOrgNotGranted = errors.New("this organisation is not part of what this connection may access; " + reconnectHint)
	// ErrResourceNotGranted refuses an application or add-on outside the selection.
	ErrResourceNotGranted = errors.New("this application or add-on is not part of what this connection may access; " + reconnectHint)
	// ErrInvalidRequest refuses a call whose class or reference kind is unknown,
	// which only a programming error can produce.
	ErrInvalidRequest = errors.New("this request cannot be checked against the connection's selection, so it is refused")
)
