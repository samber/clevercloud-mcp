package dbquery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Mode says what a call may do.
type Mode string

const (
	// ModeRead runs on a read-only database user, with the engine's read-only
	// guardrails on top.
	ModeRead Mode = "read"
	// ModeWrite runs the statement as the add-on's owner.
	ModeWrite Mode = "write"
)

// Valid reports whether m is a known mode.
func (m Mode) Valid() bool { return m == ModeRead || m == ModeWrite }

// Limits bound one call. The zero value is not usable: see DefaultLimits.
type Limits struct {
	// MaxRows is the number of rows (or Redis elements) a result keeps.
	MaxRows int
	// MaxBytes is the size of a result, counted on the cell text before JSON.
	MaxBytes int
	// MaxCellBytes cuts one text cell.
	MaxCellBytes int
	// Timeout ends the statement, connection included.
	Timeout time.Duration
	// ConnectTimeout ends the connection attempt.
	ConnectTimeout time.Duration
	// TLSHandshakeTimeout ends the connection once the TCP connection is up and the
	// server has not completed the TLS negotiation; zero means DefaultTLSHandshakeTimeout.
	TLSHandshakeTimeout time.Duration
	// RequireTLS refuses a connection that is not encrypted and verified. Off, the
	// connection is encrypted when the server offers it, without verification.
	RequireTLS bool
}

const (
	// DefaultMaxRows is the number of rows a call returns unless it asks for fewer.
	DefaultMaxRows = 100
	// HardMaxRows is the most rows a call may ask for: an answer this size is
	// already larger than a model reads well.
	HardMaxRows = 1000
	// DefaultMaxBytes caps a result: about 128 thousand tokens of text is far
	// more than a model should be handed from one query.
	DefaultMaxBytes = 512 << 10
	// DefaultMaxCellBytes cuts one cell: a text column of megabytes would drown
	// the other values of the row.
	DefaultMaxCellBytes = 4 << 10
	// DefaultTimeout ends a statement well under the 60 s request timeout of the
	// MCP clients, leaving room for the connection and the answer.
	DefaultTimeout = 15 * time.Second
	// DefaultConnectTimeout bounds the connection attempt: a database that does
	// not answer in 5 s will not answer.
	DefaultConnectTimeout = 5 * time.Second
	// DefaultTLSHandshakeTimeout bounds what follows the TCP connection: a server
	// that has not completed the TLS negotiation in 5 s is not going to.
	DefaultTLSHandshakeTimeout = 5 * time.Second
	// maxQueryBytes caps the statement or command text a call may send.
	maxQueryBytes = 64 << 10
	// maxParams caps the parameters of one statement.
	maxParams = 100
	// maxCommandArgs caps the arguments of one Redis command.
	maxCommandArgs = 1000
	// cutMarker ends a cell that was cut.
	cutMarkerFormat = "...[cut %d bytes]"
)

// DefaultLimits are the limits a server starts with.
func DefaultLimits() Limits {
	return Limits{
		MaxRows: HardMaxRows, MaxBytes: DefaultMaxBytes, MaxCellBytes: DefaultMaxCellBytes,
		Timeout: DefaultTimeout, ConnectTimeout: DefaultConnectTimeout, RequireTLS: true,
	}
}

// Conn is where to connect and who as. It holds a secret: it prints redacted.
type Conn struct {
	Host     string
	Port     string
	User     string
	Password string
	// Database is the database name (PostgreSQL, MySQL). Redis uses DB.
	Database string
	// DB is the Redis logical database index.
	DB int
	// TLSOffered is true when the add-on's own settings ask for TLS (a rediss URL).
	// Redis plain text is never used for such an add-on.
	TLSOffered bool
}

// String implements fmt.Stringer.
func (Conn) String() string { return "[redacted]" }

// GoString implements fmt.GoStringer.
func (Conn) GoString() string { return "[redacted]" }

// Request is one call.
type Request struct {
	Engine grants.Engine
	Mode   Mode
	Conn   Conn
	// Query is the SQL statement of PostgreSQL and MySQL.
	Query string
	// Params are the positional parameters of Query ($1 for PostgreSQL, ? for MySQL).
	Params []any
	// Args is the Redis command and its arguments, name first.
	Args []string
	// Rows is how many rows the caller wants, at most Limits.MaxRows; zero means DefaultMaxRows.
	Rows   int
	Limits Limits
	// AllowPlaintext lets a Redis add-on that offers no TLS be reached in plain
	// text. It is the connection's opt-in (grant switch), refused for any other engine.
	AllowPlaintext bool
	// AcceptSelfSigned keeps TLS on for PostgreSQL and MySQL but does not verify the
	// certificate chain or the host name. It is the connection's opt-in (grant
	// switch), refused for Redis and for any host outside the Clever Cloud add-on domain.
	AcceptSelfSigned bool
}

// Column describes one column of a result.
type Column struct {
	Name string `json:"name" jsonschema:"column name"`
	Type string `json:"type,omitempty" jsonschema:"the engine's type name, for example int4 or varchar"`
}

// Result is the one shape every engine answers with.
type Result struct {
	Engine  string   `json:"engine" jsonschema:"postgresql, mysql or redis"`
	Mode    string   `json:"mode" jsonschema:"read or write"`
	Columns []Column `json:"columns" jsonschema:"the columns; rows are arrays in this order"`
	// Rows are arrays aligned with Columns. Cells are null, true or false, a number,
	// a string or nested JSON; bytes are {"base64":"...","bytes":N}.
	Rows         [][]any  `json:"rows" jsonschema:"one array per row, aligned with columns"`
	RowCount     int      `json:"row_count" jsonschema:"number of rows returned"`
	RowsAffected *int64   `json:"rows_affected" jsonschema:"rows changed by a write, null otherwise"`
	Command      string   `json:"command,omitempty" jsonschema:"the engine's own completion tag, for example INSERT 0 1"`
	Truncated    bool     `json:"truncated" jsonschema:"true when more rows exist than the call returned"`
	TruncatedBy  string   `json:"truncated_by,omitempty" jsonschema:"rows or bytes: the limit that ended the result"`
	NextCursor   string   `json:"next_cursor,omitempty" jsonschema:"Redis SCAN cursor to pass back for the next page, empty when done"`
	DurationMS   int64    `json:"duration_ms"`
	Summary      string   `json:"summary" jsonschema:"one line: what ran and what came back"`
	Notices      []string `json:"notices" jsonschema:"warnings, for example that long values were cut"`
}

// Kind classifies a failure.
type Kind string

const (
	// KindInvalid is a call this package refuses before it connects: a statement
	// that is not allowed in this mode, a bad argument.
	KindInvalid Kind = "invalid"
	// KindEngine is an error the database answered: a syntax error, a permission
	// refusal.
	KindEngine Kind = "engine"
	// KindAuth is a refused login.
	KindAuth Kind = "auth"
	// KindUnreachable is a connection that could not be made or broke.
	KindUnreachable Kind = "unreachable"
	// KindTimeout is a statement or connection that ran out of time.
	KindTimeout Kind = "timeout"
)

// ErrorKind is the stable reason of a failure, for logs and tool answers. It
// never carries a host, a user or a credential.
type ErrorKind string

const (
	// ErrorKindTLSUnknownAuthority is a certificate chain that does not end in a root this server trusts.
	ErrorKindTLSUnknownAuthority ErrorKind = "tls_unknown_authority"
	// ErrorKindTLSHostnameMismatch is a certificate that is not valid for the name the server dialed.
	ErrorKindTLSHostnameMismatch ErrorKind = "tls_hostname_mismatch"
	// ErrorKindTLSInvalidCertificate is a certificate that is expired, not yet valid or otherwise unusable.
	ErrorKindTLSInvalidCertificate ErrorKind = "tls_invalid_certificate"
	// ErrorKindTLSNotSupported is a server that does not take part in a TLS negotiation
	// (it answers in plain text, refuses TLS, or never answers the handshake).
	ErrorKindTLSNotSupported ErrorKind = "tls_not_supported"
	// ErrorKindDNS is a host name that did not resolve.
	ErrorKindDNS ErrorKind = "dns"
	// ErrorKindTimeout is a connection or a statement that ran out of time.
	ErrorKindTimeout ErrorKind = "timeout"
	// ErrorKindAuth is a login the database refused.
	ErrorKindAuth ErrorKind = "auth"
	// ErrorKindOther is any other failure.
	ErrorKindOther ErrorKind = "other"
)

// ErrorKinds lists every ErrorKind, in the order the documentation gives them.
var ErrorKinds = []ErrorKind{
	ErrorKindTLSUnknownAuthority, ErrorKindTLSHostnameMismatch, ErrorKindTLSInvalidCertificate, ErrorKindTLSNotSupported,
	ErrorKindDNS, ErrorKindTimeout, ErrorKindAuth, ErrorKindOther,
}

// Error is a failure whose Message is safe to show: it never carries a
// credential, a host name or a row value. Cause is the underlying error for logs
// by type only; it may hold a host and must never be printed.
type Error struct {
	Kind    Kind
	Message string
	// Code is the engine's error code when it has one (SQLSTATE, MySQL number).
	Code string
	// ErrorKind is the stable reason; empty reads as ErrorKindOther.
	ErrorKind ErrorKind
	Cause     error
}

// Reason returns ErrorKind, or ErrorKindOther when none was set.
func (e *Error) Reason() ErrorKind {
	if e.ErrorKind == "" {
		return ErrorKindOther
	}

	return e.ErrorKind
}

// Error implements error.
func (e *Error) Error() string { return e.Message }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Cause }

func invalid(format string, args ...any) error {
	return &Error{Kind: KindInvalid, Message: fmt.Sprintf(format, args...)}
}

// Runner runs a Request. Run is the production Runner; tests fake it.
type Runner interface {
	Run(ctx context.Context, req Request) (Result, error)
}

// ErrNoRunner is returned by a nil-safe helper when no Runner is configured.
var ErrNoRunner = errors.New("dbquery: no runner")
