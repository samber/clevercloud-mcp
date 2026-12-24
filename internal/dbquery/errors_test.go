package dbquery

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
)

func asError(t *testing.T, err error) *Error {
	t.Helper()

	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("%v is not an *Error", err)
	}

	return e
}

func TestClassifyPassesNilAndOwnErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	if classify(ctx, nil) != nil {
		t.Fatal("nil must stay nil")
	}

	in := invalid("x")
	if !errors.Is(classify(ctx, in), in) {
		t.Fatal("an *Error must pass through")
	}
}

func TestClassifyKinds(t *testing.T) {
	t.Parallel()

	netErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused"), Addr: &net.TCPAddr{IP: net.IPv4(10, 1, 2, 3), Port: 5432}}

	cases := []struct {
		name    string
		in      error
		kind    Kind
		code    string
		hidden  []string // texts the message must not hold
		visible string   // text the message must hold
	}{
		{"postgres login", &pgconn.PgError{Code: "28P01", Message: `password authentication failed for user "secret_user"`}, KindAuth, "28P01", []string{"secret_user"}, ""},
		{"postgres engine error drops detail", &pgconn.PgError{Code: "23505", Message: "duplicate key value violates unique constraint", Detail: "Key (email)=(a@b.c) already exists."}, KindEngine, "23505", []string{"a@b.c"}, "duplicate key"},
		{"mysql login", &mysql.MySQLError{Number: 1045, Message: "Access denied for user 'u'@'10.0.0.1'"}, KindAuth, "1045", []string{"10.0.0.1"}, ""},
		{"mysql engine error", &mysql.MySQLError{Number: 1146, Message: "Table 'd.t' doesn't exist"}, KindEngine, "1146", nil, "doesn't exist"},
		{"redis login", fmt.Errorf("wrapped: %w", redisServerError("WRONGPASS invalid username-password pair")), KindAuth, "", nil, ""},
		{"redis engine error", redisServerError("WRONGTYPE Operation against a key holding the wrong kind of value"), KindEngine, "", nil, "WRONGTYPE"},
		{"deadline", context.DeadlineExceeded, KindTimeout, "", nil, ""},
		{"network error hides the address", netErr, KindUnreachable, "", []string{"10.1.2.3", "5432"}, ""},
		{"eof", io.ErrUnexpectedEOF, KindUnreachable, "", nil, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			e := asError(t, classify(context.Background(), c.in))
			if e.Kind != c.kind || e.Code != c.code {
				t.Fatalf("got kind %q code %q, want %q %q", e.Kind, e.Code, c.kind, c.code)
			}

			for _, h := range c.hidden {
				if strings.Contains(e.Error(), h) {
					t.Fatalf("message %q holds %q", e.Error(), h)
				}
			}

			if !strings.Contains(e.Message, c.visible) {
				t.Fatalf("message %q lacks %q", e.Message, c.visible)
			}

			if e.Cause == nil {
				t.Fatal("the cause must be kept for logs by type")
			}
		})
	}
}

// redisServerError is a Redis server error the way the client library builds it.
type redisServerError string

func (e redisServerError) Error() string { return string(e) }

func (redisServerError) RedisError() {}

var _ redis.Error = redisServerError("")

// pastDeadline is a context whose deadline is over but whose Err is not set yet,
// the instant a driver's socket deadline fires first.
type pastDeadline struct{}

func (pastDeadline) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }
func (pastDeadline) Done() <-chan struct{}       { return nil }
func (pastDeadline) Err() error                  { return nil }
func (pastDeadline) Value(any) any               { return nil }

func TestClassify_ExpiredDeadlineIsATimeoutEvenBeforeTheContextSaysSo(t *testing.T) {
	t.Parallel()

	err := classify(pastDeadline{}, errors.New("read tcp: i/o timeout"))

	var e *Error
	if !errors.As(err, &e) || e.Kind != KindTimeout {
		t.Fatalf("err = %v, want a timeout", err)
	}
}

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "i/o timeout" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return true }

func TestClassify_ErrorKind(t *testing.T) {
	t.Parallel()

	cert := &x509.Certificate{DNSNames: []string{"other.example"}}
	verify := func(err error) error {
		return fmt.Errorf("failed to connect: %w", &tls.CertificateVerificationError{Err: err})
	}

	cases := []struct {
		name       string
		in         error
		kind       Kind
		want       ErrorKind
		certInText bool
	}{
		{"unknown authority", verify(x509.UnknownAuthorityError{Cert: cert}), KindUnreachable, ErrorKindTLSUnknownAuthority, true},
		{"hostname mismatch", verify(x509.HostnameError{Certificate: cert, Host: "db.example"}), KindUnreachable, ErrorKindTLSHostnameMismatch, true},
		{"expired certificate", verify(x509.CertificateInvalidError{Cert: cert, Reason: x509.Expired}), KindUnreachable, ErrorKindTLSInvalidCertificate, true},
		{"another verification failure", verify(x509.InsecureAlgorithmError(x509.MD5WithRSA)), KindUnreachable, ErrorKindTLSInvalidCertificate, true},
		{"dns", fmt.Errorf("hostname resolving error: %w", &net.DNSError{Err: "no such host", Name: "db.example", IsNotFound: true}), KindUnreachable, ErrorKindDNS, false},
		{"socket timeout", &net.OpError{Op: "read", Err: timeoutNetError{}}, KindTimeout, ErrorKindTimeout, false},
		{"deadline", context.DeadlineExceeded, KindTimeout, ErrorKindTimeout, false},
		{"postgres login", &pgconn.PgError{Code: "28P01", Message: "password authentication failed"}, KindAuth, ErrorKindAuth, false},
		{"mysql login", &mysql.MySQLError{Number: 1045, Message: "Access denied"}, KindAuth, ErrorKindAuth, false},
		{"redis login", redisServerError("WRONGPASS invalid"), KindAuth, ErrorKindAuth, false},
		{"plaintext server answering a TLS hello", fmt.Errorf("tls: %w", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}), KindUnreachable, ErrorKindTLSNotSupported, false},
		{"mysql server without TLS", fmt.Errorf("connect: %w", mysql.ErrNoTLS), KindUnreachable, ErrorKindTLSNotSupported, false},
		{"postgres server refusing TLS", errors.New("failed to connect to `host=db.example`: tls error: server refused TLS connection"), KindUnreachable, ErrorKindTLSNotSupported, false},
		{"eof", io.ErrUnexpectedEOF, KindUnreachable, ErrorKindOther, false},
		{"refused", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, KindUnreachable, ErrorKindOther, false},
		{"engine error", &mysql.MySQLError{Number: 1146, Message: "Table 'd.t' doesn't exist"}, KindEngine, ErrorKindOther, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			e := asError(t, classify(context.Background(), c.in))
			if e.Kind != c.kind || e.ErrorKind != c.want {
				t.Fatalf("got kind %q error_kind %q, want %q %q", e.Kind, e.ErrorKind, c.kind, c.want)
			}

			if got := strings.Contains(e.Message, "certificate"); got != c.certInText {
				t.Fatalf("message %q: mentions a certificate = %v, want %v", e.Message, got, c.certInText)
			}
		})
	}
}

func TestErrorKinds_AreTheDocumentedSet(t *testing.T) {
	t.Parallel()

	want := []ErrorKind{"tls_unknown_authority", "tls_hostname_mismatch", "tls_invalid_certificate", "tls_not_supported", "dns", "timeout", "auth", "other"}
	if !slices.Equal(ErrorKinds, want) {
		t.Fatalf("ErrorKinds = %v, want %v", ErrorKinds, want)
	}
}

func TestRedact(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		in      string
		secrets []string
		want    string
	}{
		{"password", "login failed with s3cr3t-pw for user", []string{"s3cr3t-pw"}, "login failed with [redacted] for user"},
		{"every occurrence", "a pw b pw", []string{"pw"}, "a [redacted] b [redacted]"},
		{"empty secret is ignored", "nothing to hide", []string{""}, "nothing to hide"},
		{"connection uri", "dial postgresql://u:p4ss@db.example:5432/app failed", nil, "dial [redacted] failed"},
		{"uri of another scheme", "bad url mysql://root:x@h/db and rediss://:tok@h:6379", nil, "bad url [redacted] and [redacted]"},
		{"keyword password", "invalid dsn password=hunter2 host=db.example", nil, "invalid dsn password=[redacted] host=db.example"},
		{"host stays", "lookup db.example: no such host", []string{"pw"}, "lookup db.example: no such host"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			if got := Redact(c.in, c.secrets...); got != c.want {
				t.Fatalf("Redact = %q, want %q", got, c.want)
			}
		})
	}
}
