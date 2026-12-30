package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/samber/clevercloud-mcp/internal/accounts"
	"github.com/samber/clevercloud-mcp/internal/brand"
	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/cleverauth"
	"github.com/samber/clevercloud-mcp/internal/config"
	"github.com/samber/clevercloud-mcp/internal/crypto"
	"github.com/samber/clevercloud-mcp/internal/jobs"
	"github.com/samber/clevercloud-mcp/internal/limits"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/obs"
	"github.com/samber/clevercloud-mcp/internal/store"
	"github.com/samber/clevercloud-mcp/internal/tools"
	"github.com/samber/clevercloud-mcp/internal/web"
)

const (
	// cleverCallbackPath is the callback URL path the OAuth consumer is
	// registered with in the Clever Cloud console; the authorization server serves
	// it as its upstream callback, under /oauth/ where the sign-in cookie is sent.
	cleverCallbackPath = "/oauth/clever/callback"
	// selectPath is where the selection form posts. It sits under /oauth/ for the
	// same reason: the form must carry the sign-in's binding cookie (web.New
	// refuses a route outside it).
	selectPath = "/oauth/clever/select"
	// authScope is the only scope the authorization server grants.
	authScope = "clever"
	// authScopeSentence completes the consent page's "It will be able to ...".
	authScopeSentence = "see the Clever Cloud applications and add-ons you choose next, and act on them within the limits you set"
	// authNextStep tells the user, under the consent buttons, what follows Allow.
	authNextStep = "Next, Clever Cloud asks you to sign in, then you choose what this connection can reach."
	// refreshTokenTTL is how long an unused refresh token lives; the 180-day
	// inactivity purge of internal/jobs matches it.
	refreshTokenTTL = 180 * 24 * time.Hour
	// authSecretLabel is the HKDF label deriving the authorization server's
	// secrets (token signatures) from the encryption keys.
	authSecretLabel = "mcpauth-secret" //nolint:gosec // G101: an HKDF label, not a credential
	// readHeaderTimeout bounds slow-header (Slowloris) clients.
	readHeaderTimeout = 10 * time.Second
	// readTimeout bounds reading a whole request, body included, so a client
	// trickling a body cannot hold a connection; every request body here
	// (MCP JSON-RPC, OAuth forms) is a few KiB and arrives in well under a second.
	readTimeout = 30 * time.Second
	// idleTimeout closes idle keep-alive connections that PaaS routers leave open.
	idleTimeout = 120 * time.Second
)

// runServe runs the HTTP server until ctx is done, then stops within
// shutdownTimeout: the background jobs stop taking new work, requests drain
// (serveUntilDone), the jobs end and the store closes last. Logs go to stdout
// as JSON.
func runServe(ctx context.Context, cfg config.Config, stdout io.Writer) (err error) {
	// Every line that names a user by id also carries a human-readable label,
	// once the store is open (labeler.SetLookup below).
	labeler := obs.NewUserLabeler()
	log := slog.New(labeler.Wrap(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: cfg.LogLevel})))
	slog.SetDefault(log)

	if cfg.LogLevel <= slog.LevelDebug {
		log.WarnContext(ctx, "debug log level writes personal data (tool arguments and results) to logs")
	}

	kr, err := crypto.ParseKeyring(cfg.EncryptionKeys)
	if err != nil {
		return err
	}

	st, err := store.Open(ctx, cfg.DBPath, kr)
	if err != nil {
		return err
	}
	// Deferred first, so it runs last: after the servers and jobs stopped.
	defer func() { err = errors.Join(err, st.Close()) }()

	labeler.SetLookup(st.UserLabel)

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	metrics := obs.NewMetrics(reg)

	var metricsHandler http.Handler
	if cfg.Metrics {
		metricsHandler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	}

	authStore := st.AuthStore(time.Now)

	// draining closes when the stop starts: long-lived MCP streams end then,
	// while tool calls run on.
	draining, endStreams := newDraining()
	defer endStreams()

	a, err := newApp(appDeps{
		cfg:            cfg,
		auth:           authConfig(cfg, kr, log, metrics),
		st:             st,
		authStore:      authStore,
		keyring:        kr,
		log:            log,
		metrics:        metrics,
		metricsHandler: metricsHandler,
		draining:       draining,
	})
	if err != nil {
		return err
	}

	// Request contexts outlive ctx: the stop lets requests in flight finish,
	// and cancels the ones still running at the drain deadline, which then
	// return before the store closes.
	reqCtx, stopRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer stopRequests()

	handlers := newInFlight()

	// Only the main listener is capped: a saturated server must still answer
	// the Prometheus scrape that shows it.
	metrics.SetMaxInFlight(cfg.MaxInFlightRequests)
	obs.RegisterConfig(reg, configSettings(cfg))

	servers := []*http.Server{newHTTPServer(reqCtx, cfg.Listen, handlers.capped(a.handler, cfg.MaxInFlightRequests, metrics), log)}
	if cfg.Metrics && cfg.MetricsListen != "" {
		servers = append(servers, newHTTPServer(reqCtx, cfg.MetricsListen, handlers.track(web.NewMetricsHandler(cfg, metricsHandler)), log))
	}

	listeners, err := listenAll(ctx, servers)
	if err != nil {
		return err
	}

	// The jobs stop taking new work at the signal; after a serve failure,
	// once the drain is over.
	bgCtx, stopBackground := context.WithCancel(ctx)
	defer stopBackground()

	var bg sync.WaitGroup
	bg.Go(func() { a.limiter.Run(bgCtx) })
	bg.Go(func() { a.tools.Run(bgCtx) })
	bg.Go(func() { jobs.Run(bgCtx, st, authStore, a.clever, time.Now, jobs.WithObserver(metrics)) })

	deadline, runErr := serveUntilDone(ctx, log, servers, listeners, shutdownPlan{
		timeout: shutdownTimeout, reserve: shutdownReserve,
		endStreams: endStreams, stopRequests: stopRequests, handlers: handlers,
	})

	stopBackground()

	// The jobs get what is left of the stop's bound; the store closes after.
	if !waitUntil(&bg, deadline) {
		log.ErrorContext(ctx, "shutdown: background jobs still running at the deadline")
	}

	return runErr
}

// authConfig is the authorization server's configuration for cfg: this
// server's scope, consent lines, refresh lifetime and branding, and its Clever
// Cloud callback.
func authConfig(cfg config.Config, kr *crypto.Keyring, log *slog.Logger, metrics *obs.Metrics) mcpauth.Config {
	siteURL := ""
	if cfg.SiteURL != nil {
		siteURL = cfg.SiteURL.String()
	}

	// The active key signs; the older keys, in keyring order, still verify the
	// tokens they signed, so a key rotation signs nobody out while the old
	// key stays listed (docs/self-hosting.md).
	secret, rotated := kr.HMACSecrets(authSecretLabel)

	return mcpauth.Config{
		Issuer:         strings.TrimSuffix(cfg.BaseURL.String(), "/"),
		Scope:          authScope,
		ScopeSentence:  authScopeSentence,
		NextStep:       authNextStep,
		RefreshTTL:     refreshTokenTTL,
		EnableDCR:      cfg.EnableDCR,
		CallbackPath:   cleverCallbackPath,
		Branding:       brand.Branding(siteURL),
		Secret:         secret,
		RotatedSecrets: rotated,
		Logger:         log,
		Metrics:        metrics.Auth(),
	}
}

// appDeps is what newApp wires together. auth is complete (issuer, callback,
// secret...).
type appDeps struct {
	cfg       config.Config
	auth      mcpauth.Config
	st        *store.Store
	authStore *mcpauth.Store
	keyring   *crypto.Keyring
	log       *slog.Logger
	metrics   *obs.Metrics
	// metricsHandler serves Prometheus on the main listener; nil (nullable)
	// when metrics are off.
	metricsHandler http.Handler
	// draining closes when the stop starts: it ends the MCP endpoint's
	// long-lived streams; nil (nullable) never does.
	draining <-chan struct{}
	// upstream replaces the Clever Cloud sign-in (nullable: nil builds it). The
	// conformance suite brings its own, which signs every browser in at once, to
	// reach the rest of the wiring without the selection step.
	upstream mcpauth.Upstream
}

// app is the main listener's handler and the parts runServe drives beside it.
type app struct {
	handler  http.Handler
	clever   *clever.Client
	limiter  *limits.Limiter
	accounts *accounts.Service
	// tools sweeps its scrub cache in the background (Run).
	tools *tools.Server
}

// newApp builds the HTTP surface: the authorization server with its Clever
// Cloud sign-in and selection page, and the MCP endpoint behind its bearer
// check.
// revokeHookTimeout bounds the work a revoked connection triggers (its grant,
// and for the last one the user and the Clever Cloud revoke): the same bound
// as every other detached revoke, so it fits the shutdown reserve.
const revokeHookTimeout = jobs.RevokeTimeout

// revokeConnection ends a connection that lost its last live token (revoked,
// refresh token reused, or expired): its grant goes, and with the user's last
// grant the user and their Clever Cloud token. It runs detached from the
// request, so a client hanging up mid-way does not leave half of it done.
func revokeConnection(ctx context.Context, acct *accounts.Service, ts *tools.Server, userID, clientID string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeHookTimeout)
	defer cancel()

	// The values hidden from the user's log lines are dropped with any of
	// their connections: the next read of a remaining one rebuilds them.
	if ts != nil {
		ts.ForgetUser(userID)
	}

	userDeleted, err := acct.RevokeClient(ctx, userID, clientID)

	// The old values of secrets the user replaced cannot be rebuilt from the
	// environment and serve their other connections: they go only with the user.
	if userDeleted && ts != nil {
		ts.UserDeleted(userID)
	}

	if err != nil {
		return fmt.Errorf("revoke connection: %w", err)
	}

	return nil
}

// cleverHeaderTimeout bounds the wait for a Clever Cloud answer's headers:
// they come in well under a second normally, and a stalled upstream must not
// hold a tool call (or a log stream, whose body has no other timeout) open.
const cleverHeaderTimeout = 15 * time.Second

// cleverTransport is the default transport with a bound on the header wait.
func cleverTransport() *http.Transport {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		// Another package replaced the default: start from a plain transport.
		base = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}

	tr := base.Clone()
	tr.ResponseHeaderTimeout = cleverHeaderTimeout

	return tr
}

func newApp(d appDeps) (*app, error) {
	callbackURL := d.auth.Issuer + d.auth.CallbackPath
	// cleverauth.New panics on a bad callback URL; refuse it as an error first.
	if err := cleverauth.ValidateCallbackURL(callbackURL); err != nil {
		return nil, fmt.Errorf("callback URL: %w", err)
	}

	cc := clever.New(clever.Config{
		BaseURL:   d.cfg.CleverAPIURL,
		PromQLURL: d.cfg.CleverPromQLURL,
		Warp10URL: d.cfg.CleverWarp10URL,
		Consumer:  clever.Consumer{Key: d.cfg.CleverConsumerKey, Secret: d.cfg.CleverConsumerSecret},
		// Always wired, metrics or not: the transport also records the status that
		// tool-call log lines report.
		HTTP:      &http.Client{Transport: d.metrics.Transport(cleverTransport())},
		UserAgent: userAgent(),
		Log:       d.log,
		Observer:  d.metrics,
	})

	// Cellar (S3) is another host than the Clever Cloud API, with its own
	// signature: its own client and metrics, and the same header-wait bound.
	cellarClient := cellar.New(cellar.Config{
		HTTP:      &http.Client{Transport: cleverTransport()},
		UserAgent: userAgent(),
		Observer:  d.metrics,
	})

	lim := limits.New(d.cfg.RateLimitReads, d.cfg.RateLimitWrites, limits.WithGlobal(d.cfg.RateLimitGlobal))

	signIn := cleverauth.New(cleverauth.Config{
		Client: cc, Store: d.st, Keyring: d.keyring, CallbackURL: callbackURL, SelectURL: selectPath, Log: d.log,
		Limiter: lim, Observer: d.metrics,
	})

	var upstream mcpauth.Upstream = signIn
	if d.upstream != nil {
		upstream = d.upstream
	}

	acfg := d.auth
	if acfg.PageTemplates == nil {
		acfg.PageTemplates = cleverauth.PageTemplates()
	}

	acct := accounts.New(d.st, d.authStore, cc, d.log)

	// toolServer is built after the authorization server, whose verifier it
	// takes; the hook runs only once both serve.
	var toolServer *tools.Server

	if acfg.OnGrantEnded == nil {
		acfg.OnGrantEnded = func(ctx context.Context, userID, clientID string) {
			if err := revokeConnection(ctx, acct, toolServer, userID, clientID); err != nil {
				// Only the error's type: Clever Cloud error text can quote a response.
				d.log.WarnContext(ctx, "connection end failed", slog.String("error_type", fmt.Sprintf("%T", errors.Unwrap(err))))
			}
		}
	}

	authSrv, err := mcpauth.New(acfg, d.authStore, upstream)
	if err != nil {
		return nil, err
	}

	signIn.UsePages(authSrv)
	signIn.UseResumer(authSrv)

	toolServer = tools.NewServer(tools.Deps{
		Clever:              cleverClients{st: d.st, client: cc},
		Cellar:              cellarClient,
		Grants:              d.st,
		GrantItems:          d.st,
		Store:               d.st,
		Limiter:             lim,
		Verifier:            authSrv.Verifier(),
		ResourceMetadataURL: authSrv.ResourceMetadataURL(),
		Version:             appVersion(),
		Logger:              d.log,
		Metrics:             d.metrics,
		Draining:            d.draining,
		MaxInFlightStreams:  d.cfg.MaxInFlightStreams,
		MaxStreamLifetime:   d.cfg.MaxStreamLifetime,
		Databases:           databaseConfig(d.cfg),
	})

	selection := web.Route{Pattern: "POST " + selectPath, Handler: http.HandlerFunc(signIn.HandleSelection)}

	return &app{
		handler: web.WithHealth(d.cfg, healthCheck(d.st), d.metrics.HealthCheck,
			web.New(d.cfg, authSrv, toolServer.Handler(), d.metricsHandler, selection)),
		clever:   cc,
		limiter:  lim,
		tools:    toolServer,
		accounts: acct,
	}, nil
}

// listenAll binds every server's address before anything starts serving, so a
// taken port fails the command at once. On failure it closes the listeners
// already bound.
func listenAll(ctx context.Context, servers []*http.Server) ([]net.Listener, error) {
	listeners := make([]net.Listener, 0, len(servers))

	for _, srv := range servers {
		ln, err := new(net.ListenConfig).Listen(ctx, "tcp", srv.Addr)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("listen %s: %w", srv.Addr, err), closeAll(listeners))
		}

		listeners = append(listeners, ln)
	}

	return listeners, nil
}

// newHTTPServer returns a server whose request contexts derive from base.
func newHTTPServer(base context.Context, addr string, h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Addr: addr,
		// LogFailures is outermost: it also sees the answers of the in-flight cap.
		Handler:           web.LogFailures(log, h),
		BaseContext:       func(net.Listener) context.Context { return base },
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

func closeAll(listeners []net.Listener) error {
	var errs []error
	for _, ln := range listeners {
		errs = append(errs, ln.Close())
	}

	return errors.Join(errs...)
}
