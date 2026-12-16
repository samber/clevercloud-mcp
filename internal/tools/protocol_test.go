package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// methodRecorder wraps the handler and records the JSON-RPC method of every
// POST body it sees.
type methodRecorder struct {
	next    http.Handler
	mu      sync.Mutex
	methods []string
}

func (m *methodRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		r.Body = io.NopCloser(bytes.NewReader(body))

		var msg struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(body, &msg) == nil && msg.Method != "" {
			m.mu.Lock()
			m.methods = append(m.methods, msg.Method)
			m.mu.Unlock()
		}
	}

	m.next.ServeHTTP(w, r)
}

func (m *methodRecorder) seen() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.methods)
}

func TestLegacyInitializeBothVersions(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		version string
		// initialize is whether the client opens with initialize: legacy
		// versions do, the native stateless version does not.
		initialize bool
	}{
		{"2025-06-18", true},
		{"2025-11-25", true},
		{"2026-07-28", false},
	} {
		t.Run(c.version, func(t *testing.T) {
			t.Parallel()

			rec := &methodRecorder{}
			h := newHarness(t, withOnlyTools(toolListOrganisations), withWrap(func(next http.Handler) http.Handler {
				rec.next = next
				return rec
			}))

			h.session = h.connectAs(testToken, c.version)
			if got := h.session.InitializeResult().ProtocolVersion; got != c.version {
				t.Fatalf("negotiated %q, want %q", got, c.version)
			}

			var out obj

			h.ok(toolListOrganisations, obj{}, &out)

			if len(list(t, out, "organisations")) != 3 {
				t.Errorf("organisations = %v", out)
			}

			seen := rec.seen()
			if slices.Contains(seen, "initialize") != c.initialize || !slices.Contains(seen, "tools/call") {
				t.Errorf("methods = %v, want initialize %v and tools/call", seen, c.initialize)
			}
		})
	}
}

func TestNoBearer_401WithResourceMetadata(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations))

	// RFC 6750 section 3.1: a request without credentials gets a bare challenge;
	// one that presents a token the verifier refuses also carries error="invalid_token",
	// which tells clients to refresh or restart the sign-in.
	for _, c := range []struct{ authz, want string }{
		{"", `Bearer resource_metadata="` + testMetadataURL + `"`},
		{"Bearer wrong", `Bearer error="invalid_token", resource_metadata="` + testMetadataURL + `"`},
	} {
		authz, want := c.authz, c.want

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("Content-Type", "application/json")

		if authz != "" {
			req.Header.Set("Authorization", authz)
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}

		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%q: status = %d, want 401", authz, resp.StatusCode)
		}

		if got := resp.Header.Get("WWW-Authenticate"); got != want {
			t.Errorf("%q: WWW-Authenticate = %q, want %q", authz, got, want)
		}
	}
}

func TestStatelessGetAnswers405(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", resp.StatusCode)
	}
}

// drainBound bounds each wait of the draining test, so a hang fails fast.
const drainBound = 10 * time.Second

// TestDrainingEndsListenStreams: a subscriptions/listen stream never ends on
// its own; closing Deps.Draining ends it, so the HTTP drain does not wait.
func TestDrainingEndsListenStreams(t *testing.T) {
	t.Parallel()

	var active atomic.Int64

	draining := make(chan struct{})

	h := newHarness(t, withOnlyTools(toolListOrganisations), withDraining(draining), withWrap(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			active.Add(1)
			defer active.Add(-1)

			next.ServeHTTP(w, r)
		})
	}))

	// A handler for tools/list_changed makes the client open a listen stream.
	client := mcp.NewClient(&mcp.Implementation{Name: "listen-client", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {},
	})

	cs, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: h.srv.URL, HTTPClient: &http.Client{Transport: bearerTransport{token: testToken}}, MaxRetries: -1,
	}, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() { _ = cs.Close() })

	waitFor(t, "the listen stream to open", func() bool { return active.Load() >= 1 })

	close(draining)

	waitFor(t, "the listen stream to end", func() bool { return active.Load() == 0 })
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(drainBound)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(10 * time.Millisecond)
	}
}
