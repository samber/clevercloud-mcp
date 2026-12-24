// Package config parses clevercloud-mcp settings from command-line flags and
// environment variables. Each flag reads the env var of the same name,
// uppercased with dashes as underscores; a flag always wins over its env var.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// envCleverConsumerSecret is env-only so the secret never shows in process listings.
	envCleverConsumerSecret = "CLEVER_CONSUMER_SECRET"
	// envEncryptionKeys is env-only so key material never shows in process listings.
	envEncryptionKeys = "ENCRYPTION_KEYS"
	// envPort is the de-facto PaaS convention (Heroku, Cloud Run, Fly) for the port to bind.
	envPort = "PORT"

	// defaultListen binds loopback only, so a bare run is never exposed by accident.
	defaultListen = "127.0.0.1:8080"
	// portListenHost binds every interface when a PaaS hands us PORT: its router must reach us.
	portListenHost = "0.0.0.0"
	// defaultDBPath keeps the SQLite file under ./data, which .gitignore excludes.
	defaultDBPath = "./data/clevercloud-mcp.db"
	// defaultCleverAPIURL is Clever Cloud's public API, the host every signed call goes to.
	defaultCleverAPIURL = "https://api.clever-cloud.com"
	// defaultCleverPromQLURL is Clever Cloud's Prometheus-compatible metrics proxy:
	// the c2 cluster answered on a real account, c1 answered 404.
	defaultCleverPromQLURL = "https://prometheus-c2-warp10-clevercloud-customers.services.clever-cloud.com/prometheus"
	// defaultCleverWarp10URL is the Warp 10 host of the same cluster, which runs
	// WarpScript (consumption).
	defaultCleverWarp10URL = "https://c2-warp10-clevercloud-customers.services.clever-cloud.com"
	// defaultLogLevel logs one line per tool call without personal data.
	defaultLogLevel = "info"
	// defaultMetricsPath is the Prometheus convention.
	defaultMetricsPath = "/metrics"
	// defaultRateLimitReads is per user per minute; generous for interactive agent use.
	defaultRateLimitReads = 120
	// defaultRateLimitWrites is per user per minute; lower than reads since writes cost more upstream quota.
	defaultRateLimitWrites = 30
	// defaultRateLimitGlobal is per minute across all users, so one instance stays under the upstream API's shared quota.
	defaultRateLimitGlobal = 1200
	// defaultMaxInFlightRequests bounds the requests the main listener serves at once, long-lived
	// subscriptions/listen streams included: each holds a goroutine and a connection, and the
	// stop waits for all of them. One instance serves a thousand connected assistants.
	defaultMaxInFlightRequests = 1000
	// defaultMaxInFlightStreams bounds the long-lived subscriptions/listen streams: they count in the request cap and never end on their own, so unbounded they could fill it.
	defaultMaxInFlightStreams = 100
	// defaultMaxStreamLifetime ends a listen stream after an hour so an abandoned one frees its slot; clients reconnect on their own.
	defaultMaxStreamLifetime = time.Hour
	// minStreamLifetime keeps a shorter lifetime from making every client reconnect in a loop.
	minStreamLifetime = time.Minute
	// defaultDBQueryTimeoutSeconds bounds one database call, connection included: the
	// whole tool call must end inside the MCP client's 60 s request timeout.
	defaultDBQueryTimeoutSeconds = 15
	// maxDBQueryTimeoutSeconds is the longest --db-query-timeout-seconds: the call also reads
	// the add-on's credentials from Clever Cloud first.
	maxDBQueryTimeoutSeconds = 45
	// defaultDBMaxRows is the most rows a call may ask for; the answer is held in memory twice.
	defaultDBMaxRows = 1000
	// defaultDBMaxResultBytes bounds the rows of one answer, which travel twice (text and structured content).
	defaultDBMaxResultBytes = 512 << 10
	// maxDBMaxResultBytes is the largest --db-max-result-bytes.
	maxDBMaxResultBytes = 2 << 20
	// defaultDBMaxConnections bounds the database connections open at once in the process:
	// small add-on plans allow few connections.
	defaultDBMaxConnections = 20
	// minMetricsPasswordLen resists online brute force on the basic-auth metrics endpoint.
	minMetricsPasswordLen = 16
	// minHealthPasswordLen resists online brute force on the basic-auth health endpoint.
	minHealthPasswordLen = 16

	// schemeHTTPS is required for the public base URL: it is also the OAuth issuer.
	schemeHTTPS = "https"
	// schemeHTTP is accepted only for loopback hosts, for local development.
	schemeHTTP = "http"
	// redacted replaces each secret wherever a Config is printed or logged.
	redacted = "[redacted]"
)

// Flag names, also used to derive env var names and error messages.
const (
	flagBaseURL             = "base-url"
	flagListen              = "listen"
	flagDBPath              = "db-path"
	flagCleverConsumerKey   = "clever-consumer-key"
	flagCleverAPIURL        = "clever-api-url"
	flagCleverPromQLURL     = "clever-promql-url"
	flagCleverWarp10URL     = "clever-warp10-url"
	flagEnableDCR           = "enable-dcr"
	flagLogLevel            = "log-level"
	flagMetrics             = "metrics"
	flagMetricsPath         = "metrics-path"
	flagMetricsListen       = "metrics-listen"
	flagMetricsUser         = "metrics-user"
	flagMetricsPassword     = "metrics-password"
	flagMetricsPasswordFile = "metrics-password-file"
	flagHealthUser          = "health-user"
	flagHealthPassword      = "health-password"
	flagRateLimitReads      = "rate-limit-reads"
	flagRateLimitWrites     = "rate-limit-writes"
	flagRateLimitGlobal     = "rate-limit-global"
	flagMaxInFlightRequests = "max-in-flight-requests"
	flagMaxInFlightStreams  = "max-in-flight-streams"
	flagMaxStreamLifetime   = "max-stream-lifetime"
	flagDBQueryTimeout      = "db-query-timeout-seconds"
	flagDBMaxRows           = "db-max-rows"
	flagDBMaxResultBytes    = "db-max-result-bytes"
	flagDBMaxConnections    = "db-max-connections"
	flagDBRequireTLS        = "db-require-tls"
	flagDBAcceptSelfSigned  = "db-accept-self-signed"
	flagSiteURL             = "site-url"
	flagOpenAIAppsChallenge = "openai-apps-challenge"
)

// loopbackHosts may use plain http in --base-url, for local development only.
var loopbackHosts = map[string]bool{"localhost": true, "127.0.0.1": true}

// logLevels lists the only accepted --log-level values; slog.Level.UnmarshalText
// would also accept offsets such as "info+2", which the spec does not allow.
var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// Config is the validated server configuration. Printing or logging it never
// shows a secret or a positional argument.
type Config struct {
	BaseURL *url.URL
	Listen  string
	DBPath  string
	// CleverConsumerKey and CleverConsumerSecret identify this instance's OAuth
	// consumer at Clever Cloud; serve and disconnect require both.
	CleverConsumerKey    string
	CleverConsumerSecret string
	// CleverAPIURL is the Clever Cloud API origin, without a trailing slash;
	// empty for the offline commands, which never parse it.
	CleverAPIURL string
	// CleverPromQLURL is the root of the PromQL proxy, a path allowed, without a
	// trailing slash; CleverWarp10URL the Warp 10 origin. Both empty for the
	// offline commands, which never parse them.
	CleverPromQLURL string
	CleverWarp10URL string
	EncryptionKeys  string
	EnableDCR       bool
	LogLevel        slog.Level
	Metrics         bool
	MetricsPath     string
	// MetricsListen is empty when metrics share the main listener.
	MetricsListen   string
	MetricsUser     string
	MetricsPassword string
	// HealthUser and HealthPassword protect GET /health with Basic auth; both
	// empty leave the route off (404).
	HealthUser      string
	HealthPassword  string
	RateLimitReads  int
	RateLimitWrites int
	// RateLimitGlobal caps requests per minute across all users.
	RateLimitGlobal int
	// MaxInFlightRequests caps the requests the main listener serves at once; the next
	// one is refused with a 503 until one ends.
	MaxInFlightRequests int
	// MaxInFlightStreams caps the subscriptions/listen streams open at once;
	// it stays below MaxInFlightRequests, which counts them too.
	MaxInFlightStreams int
	// MaxStreamLifetime ends a listen stream this long after it opened.
	MaxStreamLifetime time.Duration
	// DBQueryTimeoutSeconds bounds one database tool call, connection included.
	DBQueryTimeoutSeconds int
	// DBMaxRows is the most rows a database call may return.
	DBMaxRows int
	// DBMaxResultBytes bounds the rows of one database answer.
	DBMaxResultBytes int
	// DBMaxConnections caps the database connections open at once in the process.
	DBMaxConnections int
	// DBRequireTLS makes every database connection use TLS with a verified certificate.
	DBRequireTLS bool
	// DBAcceptSelfSigned keeps TLS on for PostgreSQL and MySQL add-ons on Clever Cloud hosts but does
	// not verify their certificate (Clever Cloud serves self-signed ones), and allows plain text for
	// Redis add-ons that offer no TLS. Off by default.
	DBAcceptSelfSigned bool
	// SiteURL is where GET / redirects; required by serve, nil for the offline commands.
	SiteURL *url.URL
	// OpenAIAppsChallenge is the domain-verification token served at
	// /.well-known/openai-apps-challenge; empty (nullable) serves nothing.
	OpenAIAppsChallenge string
	// Args holds the positional arguments left after the flags.
	Args []string
}

// String implements fmt.Stringer without the secrets, so %v and %+v of a
// Config are safe to log. It prints the LogValue fields.
func (c Config) String() string {
	var b strings.Builder

	b.WriteString("config.Config{")

	for i, a := range c.logAttrs() {
		if i > 0 {
			b.WriteByte(' ')
		}

		b.WriteString(a.String())
	}

	b.WriteByte('}')

	return b.String()
}

// GoString implements fmt.GoStringer without the secrets, for %#v.
func (c Config) GoString() string {
	return c.String()
}

// LogValue implements slog.LogValuer without the secrets.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(c.logAttrs()...)
}

// logAttrs lists the fields String and LogValue show. A field missing here
// is never printed, so a new secret stays hidden until listed as redacted.
func (c Config) logAttrs() []slog.Attr {
	return []slog.Attr{
		slog.String("base_url", printedURL(c.BaseURL)),
		slog.String("listen", c.Listen),
		slog.String("db_path", c.DBPath),
		slog.String("clever_consumer_key", c.CleverConsumerKey),
		slog.String("clever_consumer_secret", redacted),
		slog.String("clever_api_url", c.CleverAPIURL),
		slog.String("clever_promql_url", c.CleverPromQLURL),
		slog.String("clever_warp10_url", c.CleverWarp10URL),
		slog.String("encryption_keys", redacted),
		slog.Bool("enable_dcr", c.EnableDCR),
		slog.String("log_level", c.LogLevel.String()),
		slog.Bool("metrics", c.Metrics),
		slog.String("metrics_path", c.MetricsPath),
		slog.String("metrics_listen", c.MetricsListen),
		slog.String("metrics_user", c.MetricsUser),
		slog.String("metrics_password", redacted),
		slog.String("health_user", c.HealthUser),
		slog.String("health_password", redacted),
		slog.Int("rate_limit_reads", c.RateLimitReads),
		slog.Int("rate_limit_writes", c.RateLimitWrites),
		slog.Int("rate_limit_global", c.RateLimitGlobal),
		slog.Int("max_in_flight_requests", c.MaxInFlightRequests),
		slog.Int("max_in_flight_streams", c.MaxInFlightStreams),
		slog.Duration("max_stream_lifetime", c.MaxStreamLifetime),
		slog.Int("db_query_timeout_seconds", c.DBQueryTimeoutSeconds),
		slog.Int("db_max_rows", c.DBMaxRows),
		slog.Int("db_max_result_bytes", c.DBMaxResultBytes),
		slog.Int("db_max_connections", c.DBMaxConnections),
		slog.Bool("db_require_tls", c.DBRequireTLS),
		slog.Bool("db_accept_self_signed", c.DBAcceptSelfSigned),
		slog.String("site_url", printedURL(c.SiteURL)),
		slog.String("openai_apps_challenge", c.OpenAIAppsChallenge),
		// A count only: an argument names a user (disconnect).
		slog.Int("args", len(c.Args)),
	}
}

// printedURL renders u for String and LogValue: empty when nil, any
// userinfo password masked.
func printedURL(u *url.URL) string {
	if u == nil {
		return ""
	}

	return u.Redacted()
}

// EnvName returns the env var read for a flag: the flag name in upper snake case, no prefix.
func EnvName(flagName string) string {
	return strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

// raw holds flag values before validation.
type raw struct {
	baseURL, listen, dbPath, cleverConsumerKey, cleverAPIURL, logLevel string
	cleverPromQLURL, cleverWarp10URL                                   string
	metricsPath, metricsListen, metricsUser                            string
	metricsPassword, metricsPasswordFile                               string
	healthUser, healthPassword                                         string
	siteURL, openAIAppsChallenge                                       string
	enableDCR, metrics, dbRequireTLS, dbAcceptSelfSigned               bool
	rateLimitReads, rateLimitWrites, rateLimitGlobal                   int
	maxInFlightRequests                                                int
	maxInFlightStreams                                                 int
	maxStreamLifetime                                                  time.Duration
	dbQueryTimeout, dbMaxRows, dbMaxResultBytes, dbMaxConnections      int
}

// newFlagSet registers every flag with its default taken from the env var when
// set, so flag.Parse lets an explicit flag override the env value.
func newFlagSet(getenv func(string) string, r *raw) (*flag.FlagSet, error) {
	fs := flag.NewFlagSet("clevercloud-mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	str := func(p *string, name, def, usage string) {
		if v := getenv(EnvName(name)); v != "" {
			def = v
		}

		fs.StringVar(p, name, def, usage)
	}

	var errs []error

	boolean := func(p *bool, name string, def bool, usage string) {
		if v := getenv(EnvName(name)); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: invalid boolean %q", EnvName(name), v))
			} else {
				def = b
			}
		}

		fs.BoolVar(p, name, def, usage)
	}
	integer := func(p *int, name string, def int, usage string) {
		if v := getenv(EnvName(name)); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: invalid integer %q", EnvName(name), v))
			} else {
				def = n
			}
		}

		fs.IntVar(p, name, def, usage)
	}

	duration := func(p *time.Duration, name string, def time.Duration, usage string) {
		if v := getenv(EnvName(name)); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: invalid duration %q", EnvName(name), v))
			} else {
				def = d
			}
		}

		fs.DurationVar(p, name, def, usage)
	}

	listenDefault := defaultListen
	if port := getenv(envPort); port != "" {
		listenDefault = net.JoinHostPort(portListenHost, port)
	}

	str(&r.baseURL, flagBaseURL, "", "public HTTPS URL without a path, also the OAuth issuer (required)")
	str(&r.listen, flagListen, listenDefault, "listen address")
	str(&r.dbPath, flagDBPath, defaultDBPath, "SQLite file")
	str(&r.cleverConsumerKey, flagCleverConsumerKey, "", "Clever Cloud OAuth consumer key (required by serve and disconnect)")
	str(&r.cleverAPIURL, flagCleverAPIURL, defaultCleverAPIURL, "Clever Cloud API URL")
	str(&r.cleverPromQLURL, flagCleverPromQLURL, defaultCleverPromQLURL, "Clever Cloud PromQL proxy URL (metrics)")
	str(&r.cleverWarp10URL, flagCleverWarp10URL, defaultCleverWarp10URL, "Clever Cloud Warp 10 URL (consumption)")
	boolean(&r.enableDCR, flagEnableDCR, true, "enable OAuth Dynamic Client Registration")
	str(&r.logLevel, flagLogLevel, defaultLogLevel, "debug, info, warn or error")
	boolean(&r.metrics, flagMetrics, false, "enable the Prometheus endpoint")
	str(&r.metricsPath, flagMetricsPath, defaultMetricsPath, "metrics endpoint path")
	str(&r.metricsListen, flagMetricsListen, "", "separate metrics listen address (default: main listener)")
	str(&r.metricsUser, flagMetricsUser, "", "metrics basic-auth user (required with --metrics)")
	str(&r.metricsPassword, flagMetricsPassword, "", "metrics basic-auth password, 16+ characters")
	str(&r.metricsPasswordFile, flagMetricsPasswordFile, "", "file holding the metrics basic-auth password")
	str(&r.healthUser, flagHealthUser, "", "health endpoint basic-auth user (empty: GET /health is off)")
	str(&r.healthPassword, flagHealthPassword, "", "health endpoint basic-auth password, 16+ characters")
	integer(&r.rateLimitReads, flagRateLimitReads, defaultRateLimitReads, "per-user reads per minute")
	integer(&r.rateLimitWrites, flagRateLimitWrites, defaultRateLimitWrites, "per-user writes per minute")
	integer(&r.rateLimitGlobal, flagRateLimitGlobal, defaultRateLimitGlobal, "requests per minute across all users")
	integer(&r.maxInFlightRequests, flagMaxInFlightRequests, defaultMaxInFlightRequests, "requests served at once by the main listener")
	integer(&r.maxInFlightStreams, flagMaxInFlightStreams, defaultMaxInFlightStreams, "subscriptions/listen streams open at once across all users; below --max-in-flight-requests")
	duration(&r.maxStreamLifetime, flagMaxStreamLifetime, defaultMaxStreamLifetime, "time after which a subscriptions/listen stream is ended, 1m or more (1h, 30m)")
	integer(&r.dbQueryTimeout, flagDBQueryTimeout, defaultDBQueryTimeoutSeconds, "seconds one database call may take, connection included")
	integer(&r.dbMaxRows, flagDBMaxRows, defaultDBMaxRows, "most rows a database call may return")
	integer(&r.dbMaxResultBytes, flagDBMaxResultBytes, defaultDBMaxResultBytes, "bytes of rows one database answer may hold")
	integer(&r.dbMaxConnections, flagDBMaxConnections, defaultDBMaxConnections, "database connections open at once in the process")
	boolean(&r.dbRequireTLS, flagDBRequireTLS, true, "require TLS with a verified certificate on every database connection")
	boolean(&r.dbAcceptSelfSigned, flagDBAcceptSelfSigned, false, "accept the self-signed certificates of PostgreSQL and MySQL add-ons and plain text for Redis add-ons without TLS, on hosts of Clever Cloud only")
	str(&r.siteURL, flagSiteURL, "", "website URL that GET / redirects to")
	str(&r.openAIAppsChallenge, flagOpenAIAppsChallenge, "", "OpenAI domain-verification token served at /.well-known/openai-apps-challenge (empty: 404)")

	return fs, errors.Join(errs...)
}

// Usage writes the subcommands, the flag list and the env-only secrets to w.
func Usage(w io.Writer) {
	fs, err := newFlagSet(func(string) string { return "" }, &raw{})
	if err != nil {
		_, _ = fmt.Fprintln(w, err)
		return
	}

	_, _ = fmt.Fprintf(w, "Commands: %s\n\n", commandsUsage)

	fs.SetOutput(w)
	fs.PrintDefaults()

	_, _ = fmt.Fprint(w, "\nEvery flag also reads an env var named after it in upper snake case (--db-path: DB_PATH); the flag wins.\n")
	_, _ = fmt.Fprintf(w, "Env only (required): %s\n", envEncryptionKeys)
	_, _ = fmt.Fprintf(w, "Env only (required by serve and disconnect): %s\n", envCleverConsumerSecret)
}

// commandsUsage lists every subcommand with its arguments, for Usage.
const commandsUsage = "serve (default), genkey, rekey, disconnect <clever-user-id>, version"

// Subcommands that read configuration. genkey and version need none.
const (
	CmdServe      = "serve"
	CmdRekey      = "rekey"
	CmdDisconnect = "disconnect"
)

// Keys of the values a command may require; flags carry a "--" prefix in errors.
const (
	reqBaseURL        = "--" + flagBaseURL
	reqSiteURL        = "--" + flagSiteURL
	reqDBPath         = "--" + flagDBPath
	reqEncryptionKeys = envEncryptionKeys
	// reqCleverKey and reqCleverSecret name the consumer's two values in errors.
	reqCleverKey    = "--" + flagCleverConsumerKey
	reqCleverSecret = envCleverConsumerSecret
)

// commandSpec lists what each command needs, so offline maintenance commands
// do not demand server-only settings such as --base-url.
type commandSpec struct {
	required []string
	// callsClever marks a command that calls Clever Cloud: it needs the OAuth
	// consumer and a valid API URL. The offline commands ignore both, so a
	// malformed CLEVER_API_URL in the environment never blocks them.
	callsClever bool
	// nargs is the exact number of positional arguments accepted.
	nargs int
	// argsUsage names the positional arguments in error messages.
	argsUsage string
}

var commandSpecs = map[string]commandSpec{
	CmdServe: {
		required: []string{
			reqBaseURL, reqSiteURL, reqDBPath, reqEncryptionKeys, reqCleverKey, reqCleverSecret,
		},
		callsClever: true,
	},
	CmdRekey: {required: []string{reqDBPath, reqEncryptionKeys}},
	CmdDisconnect: {
		// The consumer signs the revoke of the user's token at Clever Cloud.
		required:    []string{reqDBPath, reqEncryptionKeys, reqCleverKey, reqCleverSecret},
		callsClever: true,
		nargs:       1,
		argsUsage:   "<clever-user-id>",
	},
}

// validateOpenAIAppsChallenge rejects a token with inner whitespace. OpenAI
// compares the served body to the token byte for byte, so such a token could
// never match and is a configuration mistake.
func validateOpenAIAppsChallenge(cfg Config) []error {
	if strings.ContainsAny(cfg.OpenAIAppsChallenge, " \t\r\n") {
		return []error{fmt.Errorf("--%s must not contain whitespace", flagOpenAIAppsChallenge)}
	}

	return nil
}

// Load parses args (without the subcommand) and env into a validated Config
// for cmd. Flags must come before positional arguments, which land in
// Config.Args. It returns flag.ErrHelp when -h or --help is given.
func Load(cmd string, args []string, getenv func(string) string) (Config, error) {
	spec, ok := commandSpecs[cmd]
	if !ok {
		return Config{}, fmt.Errorf("unknown command %q", cmd)
	}

	var r raw

	fs, err := newFlagSet(getenv, &r)
	if err != nil {
		return Config{}, err
	}

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}

	cfg := Config{
		Listen:                r.listen,
		DBPath:                r.dbPath,
		CleverConsumerKey:     strings.TrimSpace(r.cleverConsumerKey),
		CleverConsumerSecret:  strings.TrimSpace(getenv(envCleverConsumerSecret)),
		EncryptionKeys:        strings.TrimSpace(getenv(envEncryptionKeys)),
		EnableDCR:             r.enableDCR,
		Metrics:               r.metrics,
		MetricsPath:           r.metricsPath,
		MetricsListen:         r.metricsListen,
		MetricsUser:           r.metricsUser,
		HealthUser:            r.healthUser,
		HealthPassword:        r.healthPassword,
		RateLimitReads:        r.rateLimitReads,
		RateLimitWrites:       r.rateLimitWrites,
		RateLimitGlobal:       r.rateLimitGlobal,
		MaxInFlightRequests:   r.maxInFlightRequests,
		MaxInFlightStreams:    r.maxInFlightStreams,
		MaxStreamLifetime:     r.maxStreamLifetime,
		DBQueryTimeoutSeconds: r.dbQueryTimeout,
		DBMaxRows:             r.dbMaxRows,
		DBMaxResultBytes:      r.dbMaxResultBytes,
		DBMaxConnections:      r.dbMaxConnections,
		DBRequireTLS:          r.dbRequireTLS,
		DBAcceptSelfSigned:    r.dbAcceptSelfSigned,
		// Surrounding whitespace, such as a newline from a secret file, is cut.
		OpenAIAppsChallenge: strings.TrimSpace(r.openAIAppsChallenge),
		Args:                fs.Args(),
	}

	errs := validateArgs(cmd, spec, cfg.Args)
	errs = append(errs, validateRequired(spec, &r, cfg)...)

	if r.baseURL != "" {
		u, err := parseBaseURL(r.baseURL)
		if err != nil {
			errs = append(errs, err)
		}

		cfg.BaseURL = u
	}

	errs = append(errs, parseOutboundURLs(&cfg, spec, &r)...)

	errs = append(errs, validateOpenAIAppsChallenge(cfg)...)

	level, ok := logLevels[strings.ToLower(r.logLevel)]
	if !ok {
		errs = append(errs, fmt.Errorf("--%s: invalid value %q (want debug, info, warn or error)", flagLogLevel, r.logLevel))
	}

	cfg.LogLevel = level

	errs = append(errs, validateRates(cfg)...)
	errs = append(errs, validateDatabases(cfg)...)
	errs = append(errs, validateStreams(cfg)...)

	if cfg.MaxInFlightRequests <= 0 {
		errs = append(errs, fmt.Errorf("--%s must be positive, got %d", flagMaxInFlightRequests, cfg.MaxInFlightRequests))
	}

	if !strings.HasPrefix(cfg.MetricsPath, "/") {
		errs = append(errs, fmt.Errorf("--%s must start with /, got %q", flagMetricsPath, cfg.MetricsPath))
	}

	password, err := metricsPassword(r.metricsPassword, r.metricsPasswordFile)
	if err != nil {
		errs = append(errs, err)
	}

	cfg.MetricsPassword = password
	if cfg.Metrics {
		errs = append(errs, validateMetricsAuth(cfg.MetricsUser, cfg.MetricsPassword)...)
	}

	errs = append(errs, validateHealthAuth(cfg.HealthUser, cfg.HealthPassword)...)

	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// parseOutboundURLs parses the website URL and, for the commands that call
// Clever Cloud, its API URL, into cfg.
func parseOutboundURLs(cfg *Config, spec commandSpec, r *raw) []error {
	var errs []error

	if spec.callsClever {
		errs = append(errs, parseCleverAPIURL(cfg, r.cleverAPIURL)...)
		errs = append(errs, parseCleverPromQLURL(cfg, r.cleverPromQLURL)...)
		errs = append(errs, parseCleverWarp10URL(cfg, r.cleverWarp10URL)...)
	}

	if siteURL := strings.TrimSpace(r.siteURL); siteURL != "" {
		u, err := parseHTTPSURL(flagSiteURL, siteURL)
		if err != nil {
			errs = append(errs, err)
		}

		cfg.SiteURL = u
	}

	return errs
}

// parseCleverAPIURL validates the Clever Cloud API URL as an origin and stores
// it in cfg without a trailing slash, so paths append with one slash.
func parseCleverAPIURL(cfg *Config, raw string) []error {
	u, err := parseOutboundURL(flagCleverAPIURL, raw, false)
	if err != nil {
		return []error{err}
	}

	cfg.CleverAPIURL = u

	return nil
}

// parseCleverPromQLURL validates the PromQL proxy URL like the API URL, except
// that a path is allowed (the proxy lives under /prometheus).
func parseCleverPromQLURL(cfg *Config, raw string) []error {
	u, err := parseOutboundURL(flagCleverPromQLURL, raw, true)
	if err != nil {
		return []error{err}
	}

	cfg.CleverPromQLURL = u

	return nil
}

// parseCleverWarp10URL validates the Warp 10 URL as an origin, like the API URL.
func parseCleverWarp10URL(cfg *Config, raw string) []error {
	u, err := parseOutboundURL(flagCleverWarp10URL, raw, false)
	if err != nil {
		return []error{err}
	}

	cfg.CleverWarp10URL = u

	return nil
}

// parseOutboundURL validates a Clever Cloud URL: https (or http on a loopback
// host), no query, fragment or user, and no path unless allowPath. It returns the
// URL without a trailing slash, so routes append with one slash.
func parseOutboundURL(flagName, raw string, allowPath bool) (string, error) {
	raw = strings.TrimSpace(raw)

	u, err := parseHTTPSURL(flagName, raw)
	if err != nil {
		return "", err
	}

	hasPath := u.Path != "" && u.Path != "/"
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil || strings.ContainsAny(raw, "?#") {
		return "", fmt.Errorf("--%s: %q must not carry a query, fragment or user", flagName, raw)
	}

	if hasPath && !allowPath {
		return "", fmt.Errorf("--%s: %q must be an origin, without a path, query, fragment or user", flagName, raw)
	}

	return strings.TrimSuffix(u.String(), "/"), nil
}

// validateArgs checks the positional argument count against the command spec.
func validateArgs(cmd string, spec commandSpec, args []string) []error {
	switch {
	case len(args) == spec.nargs:
		return nil
	case spec.nargs == 0:
		return []error{fmt.Errorf("%s: unexpected argument %q (flags must come first)", cmd, args[0])}
	default:
		return []error{fmt.Errorf("%s: want exactly %d argument %s, got %d", cmd, spec.nargs, spec.argsUsage, len(args))}
	}
}

// validateRequired reports every value the command requires but finds empty.
func validateRequired(spec commandSpec, r *raw, cfg Config) []error {
	values := map[string]string{
		reqBaseURL:        r.baseURL,
		reqSiteURL:        strings.TrimSpace(r.siteURL),
		reqDBPath:         cfg.DBPath,
		reqEncryptionKeys: cfg.EncryptionKeys,
		reqCleverKey:      cfg.CleverConsumerKey,
		reqCleverSecret:   cfg.CleverConsumerSecret,
	}

	var errs []error

	for _, name := range spec.required {
		if values[name] == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}

	return errs
}

// validateDatabases keeps the database limits inside what a tool call and the process can hold.
func validateDatabases(cfg Config) []error {
	var errs []error

	if cfg.DBQueryTimeoutSeconds < 1 || cfg.DBQueryTimeoutSeconds > maxDBQueryTimeoutSeconds {
		errs = append(errs, fmt.Errorf("--%s must be between 1 and %d, got %d", flagDBQueryTimeout, maxDBQueryTimeoutSeconds, cfg.DBQueryTimeoutSeconds))
	}

	if cfg.DBMaxRows < 1 || cfg.DBMaxRows > defaultDBMaxRows {
		errs = append(errs, fmt.Errorf("--%s must be between 1 and %d, got %d", flagDBMaxRows, defaultDBMaxRows, cfg.DBMaxRows))
	}

	if cfg.DBMaxResultBytes < 1 || cfg.DBMaxResultBytes > maxDBMaxResultBytes {
		errs = append(errs, fmt.Errorf("--%s must be between 1 and %d, got %d", flagDBMaxResultBytes, maxDBMaxResultBytes, cfg.DBMaxResultBytes))
	}

	if cfg.DBMaxConnections <= 0 {
		errs = append(errs, fmt.Errorf("--%s must be positive, got %d", flagDBMaxConnections, cfg.DBMaxConnections))
	}

	return errs
}

// validateRates requires every rate limit to be positive.
// validateStreams checks the listen stream bounds against each other and the request cap.
func validateStreams(cfg Config) []error {
	var errs []error

	if cfg.MaxInFlightStreams <= 0 {
		errs = append(errs, fmt.Errorf("--%s must be positive, got %d", flagMaxInFlightStreams, cfg.MaxInFlightStreams))
	} else if cfg.MaxInFlightRequests > 0 && cfg.MaxInFlightStreams >= cfg.MaxInFlightRequests {
		// Streams count in the request cap: equal values let streams take every slot.
		errs = append(errs, fmt.Errorf("--%s (%d) must be lower than --%s (%d)", flagMaxInFlightStreams, cfg.MaxInFlightStreams, flagMaxInFlightRequests, cfg.MaxInFlightRequests))
	}

	if cfg.MaxStreamLifetime < minStreamLifetime {
		errs = append(errs, fmt.Errorf("--%s must be at least %s, got %s", flagMaxStreamLifetime, minStreamLifetime, cfg.MaxStreamLifetime))
	}

	return errs
}

func validateRates(cfg Config) []error {
	var errs []error

	if cfg.RateLimitReads <= 0 {
		errs = append(errs, fmt.Errorf("--%s must be positive, got %d", flagRateLimitReads, cfg.RateLimitReads))
	}

	if cfg.RateLimitWrites <= 0 {
		errs = append(errs, fmt.Errorf("--%s must be positive, got %d", flagRateLimitWrites, cfg.RateLimitWrites))
	}

	if cfg.RateLimitGlobal <= 0 {
		errs = append(errs, fmt.Errorf("--%s must be positive, got %d", flagRateLimitGlobal, cfg.RateLimitGlobal))
	}

	return errs
}

// parseBaseURL accepts what parseHTTPSURL accepts, as an origin alone with at
// most a trailing slash: the base URL is the OAuth issuer, to which every
// endpoint path is appended, and the authorization server refuses an issuer
// with a path, query or fragment.
func parseBaseURL(raw string) (*url.URL, error) {
	u, err := parseHTTPSURL(flagBaseURL, raw)
	if err != nil {
		return nil, err
	}

	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil ||
		strings.ContainsAny(raw, "?#") {
		return nil, fmt.Errorf("--%s: %q must be an origin, without a path, query, fragment or user", flagBaseURL, raw)
	}

	return u, nil
}

// parseHTTPSURL requires an absolute https URL, or http on a loopback host.
// flagName names the offending flag in errors.
func parseHTTPSURL(flagName, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("--%s: %w", flagName, err)
	}

	if u.Host == "" {
		return nil, fmt.Errorf("--%s: %q has no host", flagName, raw)
	}

	switch u.Scheme {
	case schemeHTTPS:
	case schemeHTTP:
		if !loopbackHosts[u.Hostname()] {
			return nil, fmt.Errorf("--%s: %q must use https (http allowed only for localhost and 127.0.0.1)", flagName, raw)
		}
	default:
		return nil, fmt.Errorf("--%s: %q must use https", flagName, raw)
	}

	return u, nil
}

// metricsPassword resolves the password from the flag or the file, never both.
func metricsPassword(value, path string) (string, error) {
	if value != "" && path != "" {
		return "", fmt.Errorf("--%s and --%s are mutually exclusive", flagMetricsPassword, flagMetricsPasswordFile)
	}

	if path == "" {
		return value, nil
	}
	// The path comes from the operator's own configuration, not from a request.
	b, err := os.ReadFile(path) //nolint:gosec // G304: operator-supplied path
	if err != nil {
		return "", fmt.Errorf("--%s: %w", flagMetricsPasswordFile, err)
	}

	return strings.TrimSpace(string(b)), nil
}

func validateMetricsAuth(user, password string) []error {
	var errs []error
	if user == "" {
		errs = append(errs, fmt.Errorf("--%s is required with --%s", flagMetricsUser, flagMetrics))
	}

	switch {
	case password == "":
		errs = append(errs, fmt.Errorf("--%s or --%s is required with --%s", flagMetricsPassword, flagMetricsPasswordFile, flagMetrics))
	case utf8.RuneCountInString(password) < minMetricsPasswordLen:
		errs = append(errs, fmt.Errorf("--%s must be at least %d characters", flagMetricsPassword, minMetricsPasswordLen))
	}

	return errs
}

// validateHealthAuth checks the pair guarding GET /health: both empty (route
// off) or both set, with a password long enough to resist online guessing.
func validateHealthAuth(user, password string) []error {
	if user == "" && password == "" {
		return nil
	}

	var errs []error
	if user == "" {
		errs = append(errs, fmt.Errorf("--%s is required with --%s", flagHealthUser, flagHealthPassword))
	}

	switch {
	case password == "":
		errs = append(errs, fmt.Errorf("--%s is required with --%s", flagHealthPassword, flagHealthUser))
	case utf8.RuneCountInString(password) < minHealthPasswordLen:
		errs = append(errs, fmt.Errorf("--%s must be at least %d characters", flagHealthPassword, minHealthPasswordLen))
	}

	return errs
}
