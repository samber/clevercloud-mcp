package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
)

// getAppPath is the Clever Cloud route get_application calls for appAPI. The
// sign-in never reads it, so a delay on it holds the tool call and nothing else.
const getAppPath = "/v2/organisations/" + orgAcme + "/applications/" + appAPI

// TestShutdownEndsListenStreamAtStart: a subscriptions/listen stream never
// ends on its own; the shutdown ends it at once instead of holding the drain
// until its deadline, and ends without an error. waitServed's bound, far
// below the drain deadline, catches a stream that held it. It also proves
// Deps.Draining is wired: without it the stream outlives the stop.
func TestShutdownEndsListenStreamAtStart(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, appOptions{auth: servedAuthConfig(t, slog.New(slog.DiscardHandler))})
	token := connect(t, a, registerClient(t, a.srv.URL), onlyAPI)

	s := startShutdownServer(t, shutdownTimeout, shutdownReserve, a.handler, a.endStreams)

	// A handler for tools/list_changed makes the client open a listen stream.
	client := mcp.NewClient(&mcp.Implementation{Name: "listen-client", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {},
	})

	cs, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: "http://" + s.addr + "/mcp", HTTPClient: &http.Client{Transport: bearer{token: token}}, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect the listening client: %v", err)
	}

	t.Cleanup(func() { _ = cs.Close() })

	s.waitHandlers(t, 1)

	start := time.Now()

	s.stop()

	if _, err := s.waitServed(t, start, serveWait); err != nil {
		t.Errorf("serveUntilDone = %v, want nil: the listen stream held the drain", err)
	}

	if n := s.handlers.count(); n != 0 {
		t.Errorf("%d handlers still running after the shutdown", n)
	}
}

// TestShutdownCancelsInFlightToolCall: a tool call blocked on Clever Cloud when
// the server stops keeps running until the drain deadline, is canceled then
// (its Clever Cloud request too), and returns before the shutdown ends, so the
// store never closes under it.
func TestShutdownCancelsInFlightToolCall(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, appOptions{
		auth: servedAuthConfig(t, slog.New(slog.DiscardHandler)),
		fake: []clevertest.Option{clevertest.WithDelay(getAppPath, time.Hour)},
	})
	token := connect(t, a, registerClient(t, a.srv.URL), onlyAPI)

	s := startShutdownServer(t, testStopTimeout, testStopReserve, a.handler, a.endStreams)

	go func() {
		cs := session(t, "http://"+s.addr+"/mcp", token)
		_, _ = cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name: toolGetApp, Arguments: map[string]any{argOrganisationID: orgAcme, argApplicationID: appAPI},
		})
	}()

	waitCleverRequest(t, a, 0)

	start := time.Now()

	s.stop()

	took, err := s.waitServed(t, start, serveWait)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("serveUntilDone = %v, want context.DeadlineExceeded", err)
	}

	if bound := testStopTimeout - testStopReserve; took < bound {
		t.Errorf("shutdown took %v: the tool call was canceled before the drain deadline %v", took, bound)
	}

	if took >= testStopTimeout {
		t.Errorf("shutdown took %v: the canceled tool call never returned", took)
	}

	if n := s.handlers.count(); n != 0 {
		t.Errorf("%d handlers still running after the shutdown", n)
	}

	// The fake labels a request its client abandoned with 499.
	waitCleverRequest(t, a, statusClientGone)
}

// statusClientGone is the status clevertest records for a request its client abandoned.
const statusClientGone = 499

// waitCleverRequest waits until the fake saw a request to the application route that
// is still running (status 0) or ended with status.
func waitCleverRequest(t *testing.T, a *testApp, status int) {
	t.Helper()

	deadline := time.Now().Add(serveWait)

	for time.Now().Before(deadline) {
		for _, r := range a.fake.Requests() {
			if r.Path == getAppPath && r.Status == status {
				return
			}
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("the fake never saw a %s request with status %d", getAppPath, status)
}
