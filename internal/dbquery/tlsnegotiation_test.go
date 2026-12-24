package dbquery

import (
	"net"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// silentListener accepts TCP connections and never writes or reads: a database
// port that does not take part in a TLS negotiation. It returns its host and port.
func silentListener(t *testing.T) (host, port string) {
	t.Helper()

	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			go func() {
				<-done

				_ = c.Close()
			}()
		}
	}()

	t.Cleanup(func() {
		close(done)

		_ = l.Close()
	})

	host, port, err = net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	return host, port
}

func silentRequest(t *testing.T, engine grants.Engine, lim Limits) Request {
	t.Helper()

	host, port := silentListener(t)

	req := Request{Engine: engine, Mode: ModeRead, Conn: Conn{Host: host, Port: port, User: "u", Password: "pw", Database: "d"}, Limits: lim}

	if engine == grants.EngineRedis {
		req.Args = []string{"PING"}
	} else {
		req.Query = probeQuery
	}

	return req
}

// probeQuery is the statement the connection tests send; none is ever run.
const probeQuery = "select 1"

var allEngines = []grants.Engine{grants.EnginePostgreSQL, grants.EngineMySQL, grants.EngineRedis}

// A port that accepts the connection and never answers the TLS negotiation ends
// the call with tls_not_supported inside the handshake bound, not after the whole
// statement timeout and not as a generic timeout.
func TestRun_ServerThatNeverAnswersTLSIsTLSNotSupported(t *testing.T) {
	t.Parallel()

	for _, engine := range allEngines {
		t.Run(string(engine), func(t *testing.T) {
			t.Parallel()

			req := silentRequest(t, engine, DefaultLimits())

			start := time.Now()
			_, err := Default{}.Run(t.Context(), req)
			took := time.Since(start)

			e := asError(t, err)
			if e.ErrorKind != ErrorKindTLSNotSupported || e.Kind != KindUnreachable {
				t.Fatalf("got kind %q error_kind %q (%v), want unreachable tls_not_supported", e.Kind, e.ErrorKind, e.Cause)
			}

			if took >= 6*time.Second {
				t.Fatalf("took %s, want under 6 s", took)
			}

			if took < DefaultTLSHandshakeTimeout-time.Second {
				t.Fatalf("took %s: failed before the handshake bound", took)
			}
		})
	}
}

// The bound is a limit, not a constant, and it only means "the server does not
// speak TLS" when TLS is required.
func TestRun_HandshakeBoundIsALimit(t *testing.T) {
	t.Parallel()

	for _, engine := range allEngines {
		for _, requireTLS := range []bool{true, false} {
			name := string(engine) + "/requireTLS=" + map[bool]string{true: "true", false: "false"}[requireTLS]

			t.Run(name, func(t *testing.T) {
				t.Parallel()

				lim := DefaultLimits()
				// With TLS not required there is no negotiation to bound: the connection
				// attempt and the statement have their own limits.
				lim.TLSHandshakeTimeout, lim.RequireTLS = 300*time.Millisecond, requireTLS
				if !requireTLS {
					lim.ConnectTimeout, lim.Timeout = 300*time.Millisecond, 300*time.Millisecond
				}

				start := time.Now()
				_, err := Default{}.Run(t.Context(), silentRequest(t, engine, lim))
				took := time.Since(start)

				e := asError(t, err)

				want := ErrorKindTLSNotSupported
				if !requireTLS {
					want = ErrorKindTimeout
				}

				if e.ErrorKind != want {
					t.Fatalf("error_kind = %q (kind %q, %v), want %q", e.ErrorKind, e.Kind, e.Cause, want)
				}

				if took >= 2*time.Second {
					t.Fatalf("took %s, want about 300 ms", took)
				}
			})
		}
	}
}
