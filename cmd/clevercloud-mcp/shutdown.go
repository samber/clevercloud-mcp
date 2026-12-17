package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/samber/clevercloud-mcp/internal/cleverauth"
	"github.com/samber/clevercloud-mcp/internal/jobs"
	"github.com/samber/clevercloud-mcp/internal/obs"
)

const (
	// shutdownTimeout bounds the whole stop after SIGINT or SIGTERM, so an
	// orchestrator's usual grace period before a forced kill covers it.
	shutdownTimeout = time.Minute
	// shutdownReserve is the end of shutdownTimeout kept after the drain: the
	// requests still running then are canceled and their handlers return,
	// background work ends and the store closes, never under a running
	// request. A detached Clever Cloud revoke (a failed sign-in's, a purge's)
	// started at the drain deadline must end inside it, so it is derived from
	// the longest revoke bound plus a margin.
	shutdownReserve = max(cleverauth.RevokeTimeout, jobs.RevokeTimeout) + shutdownReserveMargin
	// shutdownReserveMargin is the reserve left after the longest revoke: the
	// handler returning and the store closing take milliseconds; two seconds
	// absorb a slow disk.
	shutdownReserveMargin = 2 * time.Second
)

// What a stop does to a request in flight, for the two that write: a sign-in
// (the callback and the selection form) and a tool call.
//   - It runs to its end inside the drain, or its base context is canceled at
//     the drain deadline and the stop waits for its handler to return.
//   - Every write of a sign-in is one transaction, so a canceled sign-in leaves
//     whole rows or none. A sign-in that fails after the token exchange
//     revokes the token it created on a context detached from the request
//     (internal/cleverauth), inside the handler, which the stop awaits.
//   - The disconnect command runs in its own process, outside this stop.

// shutdownPlan bounds a stop and holds what it cancels.
type shutdownPlan struct {
	// timeout bounds the whole stop; reserve is its end, kept for what
	// follows the drain.
	timeout, reserve time.Duration
	// endStreams ends the long-lived MCP streams (subscriptions/listen) when
	// the stop starts: they never end on their own.
	endStreams func()
	// stopRequests cancels the base context of every request, at the drain
	// deadline.
	stopRequests context.CancelFunc
	// handlers counts the requests whose handler has not returned.
	handlers *inFlight
}

// newDraining returns the channel tools.Deps.Draining watches and the func
// that closes it, safe to call more than once.
func newDraining() (<-chan struct{}, func()) {
	draining := make(chan struct{})

	return draining, sync.OnceFunc(func() { close(draining) })
}

// inFlight counts running handlers. http.Server.Close does not wait for
// them, so the stop waits here for canceled requests to return.
type inFlight struct {
	mu sync.Mutex
	n  int
	// idle is closed while n is 0.
	idle chan struct{}
}

func newInFlight() *inFlight {
	idle := make(chan struct{})
	close(idle)

	return &inFlight{idle: idle}
}

// noLimit makes begin accept every request.
const noLimit = 0

// busyRetryAfter tells a refused client to retry in one second: a slot frees
// as soon as any request ends, and a stream that never ends is not the
// client's to wait for.
const busyRetryAfter = "1"

// track counts h's requests while their handler runs, with no limit.
func (f *inFlight) track(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.begin(noLimit)
		defer f.end()

		h.ServeHTTP(w, r)
	})
}

// capped counts h's requests like track and refuses, with a 503 and a
// Retry-After, the request that would make more than limit run at once. The
// check and the count are one step, so concurrent requests never pass the
// limit together. m (nullable) records the gauge and the refusals.
func (f *inFlight) capped(h http.Handler, limit int, m *obs.Metrics) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.begin(limit) {
			m.RequestRejected(obs.RejectInFlightLimit)
			w.Header().Set("Retry-After", busyRetryAfter)
			http.Error(w, "server busy, retry shortly", http.StatusServiceUnavailable)

			return
		}

		defer f.end()

		m.InFlightStart()
		defer m.InFlightEnd()

		h.ServeHTTP(w, r)
	})
}

// begin counts one more running handler. It returns false, counting nothing,
// when limit is above noLimit and that many handlers already run.
func (f *inFlight) begin(limit int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	if limit > noLimit && f.n >= limit {
		return false
	}

	if f.n == 0 {
		f.idle = make(chan struct{})
	}

	f.n++

	return true
}

func (f *inFlight) end() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.n--
	if f.n == 0 {
		close(f.idle)
	}
}

// count returns the number of running handlers.
func (f *inFlight) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.n
}

// wait returns true once no handler runs, false when ctx ends first.
func (f *inFlight) wait(ctx context.Context) bool {
	f.mu.Lock()
	idle := f.idle
	f.mu.Unlock()

	select {
	case <-idle:
		return true
	case <-ctx.Done():
		return false
	}
}

// serveUntilDone serves every listener until ctx is done or one server
// fails, then stops within plan.timeout:
//  1. It ends the long-lived streams and shuts the servers down: no new
//     connection, requests in flight run to their end.
//  2. At the drain deadline (timeout minus reserve), it cancels the requests
//     still running, drops their connections and waits, until the stop's
//     deadline, for their handlers to return.
//
// It returns the stop's deadline, for the work that follows (background
// jobs, store), with the serve failure and the shutdown errors. A drain cut
// short by its deadline is one: the process then exits with a failure.
func serveUntilDone(ctx context.Context, log *slog.Logger, servers []*http.Server, listeners []net.Listener, plan shutdownPlan) (time.Time, error) {
	serveErr := make(chan error, len(servers))

	for i, srv := range servers {
		log.InfoContext(ctx, "listening", slog.String("addr", listeners[i].Addr().String()))
		go func() {
			if err := srv.Serve(listeners[i]); !errors.Is(err, http.ErrServerClosed) {
				serveErr <- fmt.Errorf("serve %s: %w", srv.Addr, err)
			}
		}()
	}

	var runErr error

	select {
	case <-ctx.Done():
		log.InfoContext(ctx, "shutting down")
	case runErr = <-serveErr:
	}

	// ctx may be done already; the stop needs its own deadlines.
	stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), plan.timeout)
	defer cancelStop()

	deadline, _ := stopCtx.Deadline()

	plan.endStreams()

	drainErr := drain(stopCtx, servers, plan.timeout-plan.reserve)
	if errors.Is(drainErr, context.DeadlineExceeded) {
		log.WarnContext(ctx, "shutdown: canceling the requests still running at the drain deadline",
			slog.Int("requests", plan.handlers.count()))
		plan.stopRequests()

		for _, srv := range servers {
			// Shutdown already closed the listeners: closing one again is
			// no failure.
			if err := srv.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				drainErr = errors.Join(drainErr, fmt.Errorf("close %s: %w", srv.Addr, err))
			}
		}

		if !plan.handlers.wait(stopCtx) {
			log.ErrorContext(ctx, "shutdown: requests still running at the deadline",
				slog.Int("requests", plan.handlers.count()))
		}
	}

	return deadline, errors.Join(runErr, drainErr)
}

// drain shuts every server down at once, waiting at most bound for their
// requests to end. Its error wraps context.DeadlineExceeded when the bound
// cut a server's drain short.
func drain(ctx context.Context, servers []*http.Server, bound time.Duration) error {
	drainCtx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()

	errs := make([]error, len(servers))

	var wg sync.WaitGroup

	for i, srv := range servers {
		wg.Go(func() {
			if err := srv.Shutdown(drainCtx); err != nil {
				errs[i] = fmt.Errorf("shutdown %s: %w", srv.Addr, err)
			}
		})
	}

	wg.Wait()

	return errors.Join(errs...)
}

// waitUntil waits for wg until deadline and reports whether wg finished.
func waitUntil(wg *sync.WaitGroup, deadline time.Time) bool {
	done := make(chan struct{})

	go func() {
		wg.Wait()
		close(done)
	}()

	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// signalContext returns a context canceled at the first SIGINT or SIGTERM.
// That first signal also restores the default handling, so a second one
// during the stop ends the process at once.
func signalContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)

	return ctx, stop
}
