package dbquery

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"
)

// errHandshakeTimeout is the cause a connectGuard gives its context when the TCP
// connection is up and the server has not completed the TLS negotiation in time.
var errHandshakeTimeout = errors.New("dbquery: TLS negotiation did not complete in time")

// connectGuard bounds the connection attempt of the drivers that negotiate TLS
// themselves (pgx, the MySQL driver). A server that accepts the TCP connection and
// then never answers the TLS negotiation would otherwise hold the call until the
// statement timeout and surface as a generic timeout. The guard starts a timer
// when the TCP connection is up and stops it when TLS is up; if it fires, the
// attempt ends with ErrorKindTLSNotSupported.
type connectGuard struct {
	ctx    context.Context //nolint:containedctx // the context of one connection attempt.
	cancel context.CancelCauseFunc

	requireTLS bool
	handshake  time.Duration
	dialTimout time.Duration

	mu    sync.Mutex
	timer *time.Timer
}

func handshakeTimeout(lim Limits) time.Duration {
	if lim.TLSHandshakeTimeout > 0 {
		return lim.TLSHandshakeTimeout
	}

	return DefaultTLSHandshakeTimeout
}

// newConnectGuard bounds the whole attempt by ConnectTimeout, plus the handshake
// bound when TLS is required, so that the handshake bound is the one that fires
// first when the server stalls in the negotiation.
func newConnectGuard(parent context.Context, lim Limits) *connectGuard {
	g := &connectGuard{requireTLS: lim.RequireTLS, handshake: handshakeTimeout(lim), dialTimout: lim.ConnectTimeout}

	total := lim.ConnectTimeout
	if g.requireTLS {
		total += g.handshake
	}

	timed, cancelTimed := context.WithTimeout(parent, total)
	g.ctx, g.cancel = context.WithCancelCause(timed)

	prev := g.cancel
	g.cancel = func(cause error) {
		prev(cause)
		cancelTimed()
	}

	return g
}

// dial opens the TCP connection and, once it is up, starts the handshake timer.
func (g *connectGuard) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: g.dialTimout}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err //nolint:wrapcheck // classify maps it.
	}

	if g.requireTLS {
		g.mu.Lock()
		g.timer = time.AfterFunc(g.handshake, func() { g.cancel(errHandshakeTimeout) })
		g.mu.Unlock()
	}

	return conn, nil
}

// tlsUp stops the handshake timer. It is the VerifyConnection hook of the TLS
// configuration, which crypto/tls calls after it verified the certificate; it
// verifies nothing itself.
func (g *connectGuard) tlsUp(tls.ConnectionState) error {
	g.stop()

	return nil
}

func (g *connectGuard) stop() {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.timer != nil {
		g.timer.Stop()
	}
}

// close releases the guard once the attempt is over, whatever its outcome.
func (g *connectGuard) close() {
	g.stop()
	g.cancel(nil)
}

// fail turns the error of a failed attempt into ErrorKindTLSNotSupported when the
// handshake timer ended it, and returns err unchanged otherwise. Call it before close.
func (g *connectGuard) fail(err error) error {
	if errors.Is(context.Cause(g.ctx), errHandshakeTimeout) {
		return tlsNotSupported(err)
	}

	return err
}

// tlsNotSupported is the failure of a server that does not take part in the TLS
// negotiation this server requires.
func tlsNotSupported(cause error) error {
	return &Error{Kind: KindUnreachable, Message: msgNotTLS, ErrorKind: ErrorKindTLSNotSupported, Cause: cause}
}

// redisDialer returns the dialer of the Redis client: TCP, then a TLS handshake
// that ends at the handshake bound with ErrorKindTLSNotSupported. The client's
// own dialer would hold a silent server for the whole statement timeout.
func redisDialer(cfg *tls.Config, lim Limits) func(context.Context, string, string) (net.Conn, error) {
	bound := handshakeTimeout(lim)

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		raw, err := (&net.Dialer{Timeout: lim.ConnectTimeout}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err //nolint:wrapcheck // classify maps it.
		}

		hctx, cancel := context.WithTimeoutCause(ctx, bound, errHandshakeTimeout)
		defer cancel()

		conn := tls.Client(raw, cfg)
		if err := conn.HandshakeContext(hctx); err != nil {
			_ = raw.Close()

			if errors.Is(context.Cause(hctx), errHandshakeTimeout) {
				return nil, tlsNotSupported(err)
			}

			return nil, err //nolint:wrapcheck // classify maps it.
		}

		return conn, nil
	}
}
