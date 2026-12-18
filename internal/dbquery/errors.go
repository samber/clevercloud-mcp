package dbquery

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
)

// Fixed messages. They never name a host, a user or a credential: drivers quote
// those in their own texts, which is why no driver text is passed through for the
// failures that involve a connection.
const (
	msgAuth        = "the database refused the login for this add-on; reconnect the connector or ask the owner to check the add-on credentials"
	msgUnreachable = "the database could not be reached from this server"
	msgTimeout     = "the call ran out of time"
	msgTLS         = "the database's TLS certificate could not be verified"
	msgBroken      = "the connection to the database broke during the call"
)

// SQLSTATE and MySQL numbers that mean a refused login. Their text quotes the
// user and host, so it is replaced by msgAuth.
const (
	sqlstateInvalidAuth     = "28000"
	sqlstateInvalidPassword = "28P01"
	mysqlAccessDenied       = 1045
	mysqlDBAccessDenied     = 1044
)

// Redis error prefixes that mean a refused login.
var redisAuthPrefixes = []string{"NOAUTH", "WRONGPASS", "ERR invalid password", "ERR AUTH"}

// classify turns a driver failure into an *Error whose message is safe to show.
// Cause keeps the original for logs by type; it may hold a host.
func classify(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}

	if own, ok := errors.AsType[*Error](err); ok {
		return own
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) || deadlinePassed(ctx) {
		return &Error{Kind: KindTimeout, Message: msgTimeout, Cause: err}
	}

	if errors.Is(err, context.Canceled) {
		return &Error{Kind: KindTimeout, Message: "the call was canceled", Cause: err}
	}

	if pg, ok := errors.AsType[*pgconn.PgError](err); ok {
		return classifyPostgres(pg, err)
	}

	if my, ok := errors.AsType[*mysql.MySQLError](err); ok {
		return classifyMySQL(my, err)
	}

	if rerr, ok := errors.AsType[redis.Error](err); ok {
		return classifyRedis(rerr, err)
	}

	return classifyTransport(err)
}

// deadlinePassed reports a context whose deadline is over even though ctx.Err
// is not set yet: a driver's socket deadline is the context's deadline and can fire
// a few microseconds before the context does, which would read as a broken link.
func deadlinePassed(ctx context.Context) bool {
	dl, ok := ctx.Deadline()

	return ok && !time.Now().Before(dl)
}

func classifyPostgres(pg *pgconn.PgError, cause error) error {
	if pg.Code == sqlstateInvalidAuth || pg.Code == sqlstateInvalidPassword {
		return &Error{Kind: KindAuth, Message: msgAuth, Code: pg.Code, Cause: cause}
	}

	// Message only: Detail and Where can quote row values.
	return &Error{Kind: KindEngine, Message: pg.Message, Code: pg.Code, Cause: cause}
}

func classifyMySQL(my *mysql.MySQLError, cause error) error {
	code := strconv.Itoa(int(my.Number))

	if my.Number == mysqlAccessDenied || my.Number == mysqlDBAccessDenied {
		return &Error{Kind: KindAuth, Message: msgAuth, Code: code, Cause: cause}
	}

	return &Error{Kind: KindEngine, Message: my.Message, Code: code, Cause: cause}
}

func classifyRedis(rerr redis.Error, cause error) error {
	text := rerr.Error()

	for _, p := range redisAuthPrefixes {
		if strings.HasPrefix(text, p) {
			return &Error{Kind: KindAuth, Message: msgAuth, Cause: cause}
		}
	}

	return &Error{Kind: KindEngine, Message: text, Cause: cause}
}

// classifyTransport maps what is left: network and TLS failures. Their text
// carries addresses, so only a fixed message is shown.
func classifyTransport(err error) error {
	var (
		unknownAuth x509.UnknownAuthorityError
		hostErr     x509.HostnameError
		certErr     x509.CertificateInvalidError
		recordErr   tls.RecordHeaderError
	)

	switch {
	case errors.As(err, &unknownAuth), errors.As(err, &hostErr), errors.As(err, &certErr), errors.As(err, &recordErr):
		return &Error{Kind: KindUnreachable, Message: msgTLS, Cause: err}
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return &Error{Kind: KindUnreachable, Message: msgBroken, Cause: err}
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &Error{Kind: KindTimeout, Message: msgTimeout, Cause: err}
	}

	return &Error{Kind: KindUnreachable, Message: msgUnreachable, Cause: err}
}
