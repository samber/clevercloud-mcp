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
	// ErrBillingDisabled refuses a credits, consumption or invoice read when the billing switch is off.
	ErrBillingDisabled = errors.New("credits and billing are turned off for this connection; " + reconnectHint)
	// ErrDeleteDisabled refuses a deletion when the delete switch is off.
	ErrDeleteDisabled = errors.New("deleting applications and add-ons is turned off for this connection; " + reconnectHint)
	// ErrDatabaseDisabled refuses a query of an engine whose read switch is off.
	ErrDatabaseDisabled = errors.New("querying this kind of database is turned off for this connection; " + reconnectHint)
	// ErrDatabaseWriteDisabled refuses a change of an engine whose write switch is off.
	ErrDatabaseWriteDisabled = errors.New("changing data in this kind of database is turned off for this connection; " + reconnectHint)
	// ErrS3ListDisabled refuses listing buckets or objects when the S3 list switch is off.
	ErrS3ListDisabled = errors.New("listing Cellar buckets and objects is turned off for this connection; " + reconnectHint)
	// ErrS3GetDisabled refuses reading an object when the S3 get switch is off.
	ErrS3GetDisabled = errors.New("reading Cellar objects is turned off for this connection; " + reconnectHint)
	// ErrS3WriteDisabled refuses an upload link or an object deletion when the S3 put and delete switch is off.
	ErrS3WriteDisabled = errors.New("uploading and deleting Cellar objects is turned off for this connection; " + reconnectHint)
	// ErrOrgNotGranted refuses an organisation outside the selection.
	ErrOrgNotGranted = errors.New("this organisation is not part of what this connection may access; " + reconnectHint)
	// ErrResourceNotGranted refuses an application or add-on outside the selection.
	ErrResourceNotGranted = errors.New("this application or add-on is not part of what this connection may access; " + reconnectHint)
	// ErrInvalidRequest refuses a call whose class or reference kind is unknown,
	// which only a programming error can produce.
	ErrInvalidRequest = errors.New("this request cannot be checked against the connection's selection, so it is refused")
)
