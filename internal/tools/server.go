// Package tools serves the MCP endpoint: the Clever Cloud tools, their per-call
// middleware (grant, registry gate, rate limits, write lock, error mapping,
// logging, metrics) and the bearer check in front of the stateless Streamable
// HTTP handler.
package tools

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/limits"
	"github.com/samber/clevercloud-mcp/internal/obs"
)

const (
	// serverName is the MCP implementation name advertised to clients.
	serverName = "clevercloud-mcp"
	// serverTitle is the display name: "Clever Cloud" alone does not tell an
	// assistant what the server can do.
	serverTitle = "Clever Cloud: apps and add-ons"
	// Protocol versions served. The two legacy ones keep clients that open with
	// initialize working (go-sdk PR #1345).
	protocolVersion20260728 = "2026-07-28"
	protocolVersion20251125 = "2025-11-25"
	protocolVersion20250618 = "2025-06-18"
)

// CleverClients returns a Clever Cloud client acting as one user and bound to
// one grant. It fails with clever.ErrUpstreamAuth when the user has no usable
// Clever Cloud token.
type CleverClients interface {
	Client(ctx context.Context, userID string, g grants.Grant) (*clever.UserClient, error)
}

// GrantReader loads the grant of one connection (user and client); *store.Store
// implements it, answering store.ErrNoGrant when there is none.
type GrantReader interface {
	GrantFor(ctx context.Context, userID, clientID string) (grants.Grant, error)
}

// GrantItemAdder adds one application or add-on id to a connection's grant;
// *store.Store implements it. A resource a connection creates under a selection
// of "Only these" joins the selection through it, so the connection can use what
// it made. Nil leaves the resource out of the selection.
type GrantItemAdder interface {
	AddGrantItem(ctx context.Context, userID, clientID string, kind grants.Kind, id string) error
}

// UserToucher records user activity; *store.Store implements it.
type UserToucher interface {
	TouchUser(ctx context.Context, id string) error
}

// Deps are the collaborators of the MCP endpoint.
type Deps struct {
	Clever CleverClients
	Grants GrantReader
	// GrantItems adds a created resource to the connection's selection; optional.
	GrantItems GrantItemAdder
	Store      UserToucher
	// Cellar sends the Cellar tools' S3 requests and signs their links; nil builds
	// a client with the default transport.
	Cellar  *cellar.Client
	Limiter *limits.Limiter
	// Verifier checks bearer tokens; (*mcpauth.Server).Verifier() in
	// production, whose user and client ids mcpauth.UserID and mcpauth.ClientID
	// read in each call.
	Verifier auth.TokenVerifier
	// ResourceMetadataURL goes into the WWW-Authenticate header of 401
	// answers; (*mcpauth.Server).ResourceMetadataURL() in production.
	ResourceMetadataURL string
	// Version is the server version advertised to clients.
	Version string
	// Logger defaults to slog.Default().
	Logger *slog.Logger
	// Metrics records tool calls and rate-limit refusals; nil disables them.
	Metrics *obs.Metrics
	// Draining closes when the server starts shutting down: every
	// subscriptions/listen stream then ends, so the HTTP drain does not wait
	// on it, while tool calls run on. Nil keeps a stream open until its client
	// leaves.
	Draining <-chan struct{}
	// MaxInFlightStreams caps the subscriptions/listen streams open at once
	// across all users. Zero (nullable) means no server-wide cap; the
	// per-account cap always applies.
	MaxInFlightStreams int
	// MaxStreamLifetime ends a subscriptions/listen stream this long after it
	// opened, so a client that never leaves cannot hold a slot for ever. Zero
	// (nullable) means no bound.
	MaxStreamLifetime time.Duration

	// Databases tunes the database tools; the zero value means the real runner
	// and the default limits.
	Databases DatabaseConfig

	// dbGate replaces the process-wide limit on database connections in flight;
	// tests set it to hold slots and to fake the wait. Nil builds the default gate.
	dbGate *slotGate

	// onlyTools, when non-nil, registers just the named tools. Tests that call
	// one tool set it: registering every tool remarshals every input schema,
	// which costs minutes per suite under the race detector.
	onlyTools map[string]struct{}
	// logGate replaces the process-wide limit on log calls in flight; tests set it
	// to hold slots and to fake the wait. Nil builds the default gate.
	logGate *logGate
	// now is the clock of the fan-out tools' time budget; nil means time.Now.
	now func() time.Time
	// scrubNow is the clock of the scrub cache and of the retired values; nil
	// means time.Now. Separate from now: reading it must not move a test's
	// fan-out budget.
	scrubNow func() time.Time
}

// skipsTool reports whether register must leave the tool out.
func (d Deps) skipsTool(name string) bool {
	if d.onlyTools == nil {
		return false
	}

	_, keep := d.onlyTools[name]

	return !keep
}

func (d Deps) logger() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}

	return d.Logger
}

// Server is the MCP server with the registry of the tools it serves.
type Server struct {
	mcp   *mcp.Server
	deps  Deps
	specs []Spec
	// scrub holds the values to hide from log lines, per user and resource.
	scrub *scrubCache
	// retired holds, per user and application, the values env writes replaced or
	// removed, which log lines written before the change still hold.
	retired *retiredStore
	// logs bounds the log calls running at once; nil admits every call.
	logs *logGate
	// dbs bounds the database connections open at once; nil admits every call.
	dbs *slotGate
}

// NewServer builds the MCP server with every catalog tool registered.
func NewServer(deps Deps) *Server {
	return newServer(deps, catalog)
}

// schemaCache shares inferred and resolved tool schemas across every Server in
// the process. The tools use a fixed set of Go types, and resolving their
// schemas dominates the cost of newServer: production builds one server, but
// each test builds its own, and without the cache the race-enabled suite peaks
// at gigabytes. Cached schemas are read-only after creation.
var schemaCache = mcp.NewSchemaCache()

// serverCapabilities advertises tools/listChanged explicitly: the SDK infers it
// only once a tool is registered. A non-nil Capabilities replaces the SDK
// default, so logging is restated here to keep it advertised.
func serverCapabilities() *mcp.ServerCapabilities {
	return &mcp.ServerCapabilities{
		Logging: &mcp.LoggingCapabilities{}, //nolint:staticcheck // SA1019: deprecated since protocol 2026-07-28 but still served to clients on older versions
		Tools:   &mcp.ToolCapabilities{ListChanged: true},
	}
}

// newServer builds the MCP server with the given tool groups registered in
// order; tests add their own groups.
func newServer(deps Deps, groups []func(*Server)) *Server {
	if deps.Cellar == nil {
		deps.Cellar = cellar.New(cellar.Config{})
	}

	s := &Server{
		deps:    deps,
		scrub:   newScrubCache(),
		retired: newRetiredStore(),
		logs:    cmp.Or(deps.logGate, newLogGate(maxConcurrentLogReads, time.After)),
		dbs:     cmp.Or(deps.dbGate, newSlotGate(deps.Databases.maxConnections(), dbSlotWait, msgDBBusy, time.After)),
		mcp: mcp.NewServer(&mcp.Implementation{Name: serverName, Title: serverTitle, Version: deps.Version, Icons: serverIcons()}, &mcp.ServerOptions{
			Instructions: serverInstructions,
			Logger:       deps.logger(),
			SchemaCache:  schemaCache,
			Capabilities: serverCapabilities(),
			SupportedProtocolVersions: []string{
				protocolVersion20260728,
				protocolVersion20251125,
				protocolVersion20250618,
			},
		}),
	}
	if deps.scrubNow != nil {
		s.scrub.now, s.retired.now = deps.scrubNow, deps.scrubNow
	}

	s.mcp.AddReceivingMiddleware(s.boundWrites, limitStreams(deps), endListenWhenDraining(deps.Draining), s.listToolsFiltered, s.gateCalls)

	for _, register := range groups {
		register(s)
	}

	return s
}

// endListenWhenDraining returns a middleware ending every subscriptions/listen
// call once draining is closed: go-sdk then answers it with its graceful end
// result and the HTTP request completes. Other methods pass through untouched.
func endListenWhenDraining(draining <-chan struct{}) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != methodSubscriptionsListen || draining == nil {
				return next(ctx, method, req)
			}

			ctx, cancel := context.WithCancel(ctx)
			defer cancel()

			go func() {
				select {
				case <-draining:
					cancel()
				case <-ctx.Done():
				}
			}()

			return next(ctx, method, req)
		}
	}
}

// spec returns the registered tool named name.
func (s *Server) spec(name string) (Spec, bool) {
	i := slices.IndexFunc(s.specs, func(spec Spec) bool { return spec.Name == name })
	if i < 0 {
		return Spec{}, false
	}

	return s.specs[i], true
}

// registered reports whether a tool named name is registered.
func (s *Server) registered(name string) bool {
	_, ok := s.spec(name)

	return ok
}

// MCP returns the underlying go-sdk server.
func (s *Server) MCP() *mcp.Server { return s.mcp }

// Specs returns the registered tools in registration order.
func (s *Server) Specs() []Spec {
	return append([]Spec(nil), s.specs...)
}

// NewHandler returns the /mcp handler: bearer check, then a stateless Streamable
// HTTP handler sharing one server across requests, which serves POST only.
func NewHandler(deps Deps) http.Handler {
	return newHandler(deps, catalog)
}

func newHandler(deps Deps, groups []func(*Server)) http.Handler {
	return newServer(deps, groups).Handler()
}

// Handler returns the server's HTTP handler: the stateless Streamable HTTP
// transport behind the bearer check.
func (s *Server) Handler() http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.mcp }, &mcp.StreamableHTTPOptions{
		Stateless: true,
		Logger:    s.deps.logger(),
		// Far below go-sdk's 4 MiB default: see maxRequestBodyBytes.
		MaxRequestBodyBytes: maxRequestBodyBytes,
	})

	return auth.RequireBearerToken(s.deps.Verifier, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: s.deps.ResourceMetadataURL,
	})(refuseBatches(s.deps.Metrics, withRequestContext(h)))
}

// requestCtxKey is the context key holding the HTTP request context of a call.
type requestCtxKey struct{}

// withRequestContext stores the HTTP request context in the request's own
// values. go-sdk detaches tool handler contexts from the request's cancellation
// (it only keeps the values), so without this a tool call would keep running
// after the server started shutting down or the client hung up.
func withRequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), requestCtxKey{}, r.Context())
		ctx = context.WithValue(ctx, writeDeadlineKey{}, http.NewResponseController(w).SetWriteDeadline)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// writeDeadlineKey is the context key holding the request's SetWriteDeadline.
type writeDeadlineKey struct{}

// mcpWriteTimeout bounds the answer of every MCP request but
// subscriptions/listen, counted from the moment it is received: longer than
// the slowest tool call (ten redeploy POSTs at the client's 30 s attempt
// timeout), so it only ends a client that stopped reading, which would
// otherwise hold the handler (and a write lock) until shutdown.
const mcpWriteTimeout = 6 * time.Minute

// boundWrites sets the write deadline of every request but
// subscriptions/listen, whose stream legitimately stays open; a server-wide
// WriteTimeout would cut it.
func (s *Server) boundWrites(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if set, ok := ctx.Value(writeDeadlineKey{}).(func(time.Time) error); ok && method != methodSubscriptionsListen {
			if err := set(time.Now().Add(mcpWriteTimeout)); err != nil {
				// A writer without deadlines (a test recorder) keeps the
				// server-wide bounds only.
				s.deps.logger().DebugContext(ctx, "tools: no write deadline", slog.Any("error", err))
			}
		}

		return next(ctx, method, req)
	}
}

// callContext returns ctx, also canceled when the HTTP request carrying the
// call ends: the server shuts down (its base context is canceled) or the client
// disconnects. The call then ends as canceled. The returned cancel must be
// called.
func callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)

	httpCtx, ok := ctx.Value(requestCtxKey{}).(context.Context)
	if !ok {
		return ctx, cancel
	}

	stop := context.AfterFunc(httpCtx, cancel)

	return ctx, func() {
		stop()
		cancel()
	}
}
