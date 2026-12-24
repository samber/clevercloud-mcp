package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// argSiteURL is the required serve flag besides --base-url.
const argSiteURL = "--site-url=https://site.example.com"

// requiredArgs holds the minimum flags Load accepts; tests append to it.
var requiredArgs = []string{
	"--base-url=https://clevercloud-mcp.example.com",
	argSiteURL,
}

// testEncryptionKeys is a syntactically plausible keyring entry; Load only
// checks that the value is non-empty.
const testEncryptionKeys = "k1:AAAA"

// testConsumerKey and testConsumerSecret are the consumer values of requiredEnv.
const (
	// envCleverConsumerKey is the env var of --clever-consumer-key.
	envCleverConsumerKey = "CLEVER_CONSUMER_KEY"
	testConsumerKey      = "consumer-key"
	testConsumerSecret   = "consumer-secret"
)

const (
	// testFromEnv is a value that only an env var supplies, to tell it from flag values.
	testFromEnv = "from-env"
	// testEnvPort is the PaaS port variable name.
	testEnvPort = "PORT"
	// testListenFromEnv is a LISTEN env value distinct from every default.
	testListenFromEnv = "127.0.0.1:6000"
)

// requiredEnv holds the env-only secrets Load requires.
var requiredEnv = map[string]string{
	envCleverConsumerKey:    testConsumerKey,
	envCleverConsumerSecret: testConsumerSecret,
	envEncryptionKeys:       testEncryptionKeys,
}

// envFunc builds an injected env lookup from requiredEnv plus extra, so tests
// never touch the process environment and can run in parallel.
func envFunc(extra map[string]string) func(string) string {
	env := map[string]string{}
	maps.Copy(env, requiredEnv)

	maps.Copy(env, extra)

	return func(key string) string { return env[key] }
}

func withArgs(extra ...string) []string {
	return append(append([]string{}, requiredArgs...), extra...)
}

func TestLoad_Defaults(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Listen != "127.0.0.1:8080" {
		t.Errorf("Listen = %q", cfg.Listen)
	}

	if cfg.DBPath != "./data/clevercloud-mcp.db" {
		t.Errorf("DBPath = %q", cfg.DBPath)
	}

	if !cfg.EnableDCR {
		t.Error("EnableDCR = false, want true")
	}

	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v", cfg.LogLevel)
	}

	if cfg.Metrics {
		t.Error("Metrics = true, want false")
	}

	if cfg.MetricsPath != "/metrics" {
		t.Errorf("MetricsPath = %q", cfg.MetricsPath)
	}

	if cfg.RateLimitReads != 120 {
		t.Errorf("RateLimitReads = %d", cfg.RateLimitReads)
	}

	if cfg.RateLimitWrites != 30 {
		t.Errorf("RateLimitWrites = %d", cfg.RateLimitWrites)
	}

	if cfg.RateLimitGlobal != 1200 {
		t.Errorf("RateLimitGlobal = %d, want 1200", cfg.RateLimitGlobal)
	}

	if cfg.MaxInFlightRequests != 1000 {
		t.Errorf("MaxInFlightRequests = %d, want 1000", cfg.MaxInFlightRequests)
	}
}

func TestLoad_CleverDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.CleverAPIURL != "https://api.clever-cloud.com" {
		t.Errorf("CleverAPIURL = %q, want the public Clever Cloud API", cfg.CleverAPIURL)
	}

	if cfg.CleverConsumerKey != testConsumerKey || cfg.CleverConsumerSecret != testConsumerSecret {
		t.Errorf("consumer = %q / %q", cfg.CleverConsumerKey, cfg.CleverConsumerSecret)
	}
}

// TestLoad_ProvidedValues checks the values Load copies from the required
// flags and env-only secrets.
func TestLoad_ProvidedValues(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.BaseURL == nil || cfg.BaseURL.String() != "https://clevercloud-mcp.example.com" {
		t.Errorf("BaseURL = %v", cfg.BaseURL)
	}

	if cfg.CleverConsumerSecret != testConsumerSecret || cfg.EncryptionKeys != testEncryptionKeys {
		t.Errorf("secrets not read from env: %q %q", cfg.CleverConsumerSecret, cfg.EncryptionKeys)
	}

	if cfg.SiteURL == nil || cfg.SiteURL.String() != "https://site.example.com" {
		t.Errorf("SiteURL = %v, want the required --site-url", cfg.SiteURL)
	}
}

func TestLoad_SiteURL(t *testing.T) {
	t.Parallel()

	cases := map[string]bool{
		"https://example.com":        true,
		"https://example.com/":       true,
		"https://example.com/about":  true,
		"http://localhost:4321":      true,
		"http://example.com":         false,
		"ftp://example.com":          false,
		"https://":                   false,
		"not a url":                  false,
		"//example.com":              false,
		"http://localhost.evil.com/": false,
	}
	for raw, ok := range cases {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()

			cfg, err := Load(CmdServe, argsWithout("--site-url", "--site-url="+raw), envFunc(nil))
			if !ok {
				if err == nil || !strings.Contains(err.Error(), "site-url") {
					t.Errorf("err = %v, want error naming site-url", err)
				}

				return
			}

			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}

			if cfg.SiteURL == nil || cfg.SiteURL.String() != raw {
				t.Errorf("SiteURL = %v, want %q", cfg.SiteURL, raw)
			}
		})
	}
}

func TestLoad_SiteURLFromEnv(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, argsWithout("--site-url"), envFunc(map[string]string{"SITE_URL": "https://env-site.example.com"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.SiteURL == nil || cfg.SiteURL.String() != "https://env-site.example.com" {
		t.Errorf("SiteURL = %v", cfg.SiteURL)
	}
}

func TestLoad_OpenAIAppsChallenge(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		arg  string
		want string
		ok   bool
	}{
		"unset":                {arg: "", want: "", ok: true},
		"token":                {arg: "abc123", want: "abc123", ok: true},
		"outer whitespace cut": {arg: "  abc123\n", want: "abc123", ok: true},
		"inner space":          {arg: "abc 123", ok: false},
		"inner newline":        {arg: "abc\n123", ok: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := Load(CmdServe, withArgs("--openai-apps-challenge="+tc.arg), envFunc(nil))
			if !tc.ok {
				if err == nil || !strings.Contains(err.Error(), "openai-apps-challenge") {
					t.Errorf("err = %v, want error naming openai-apps-challenge", err)
				}

				return
			}

			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}

			if cfg.OpenAIAppsChallenge != tc.want {
				t.Errorf("OpenAIAppsChallenge = %q, want %q", cfg.OpenAIAppsChallenge, tc.want)
			}
		})
	}
}

func TestLoad_OpenAIAppsChallengeFromEnv(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(map[string]string{"OPENAI_APPS_CHALLENGE": testFromEnv}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.OpenAIAppsChallenge != testFromEnv {
		t.Errorf("OpenAIAppsChallenge = %q", cfg.OpenAIAppsChallenge)
	}
}

// TestRemovedFlagsRejected pins the removal of flags the product no longer has:
// passing one is an unknown-flag error.
func TestRemovedFlagsRejected(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"--operator-name=Jane Doe", "--operator-email=jane@example.com", "--allowed-domains=acme.com"} {
		if _, err := Load(CmdServe, withArgs(flag), envFunc(nil)); err == nil {
			t.Errorf("%s: err = nil, want unknown-flag error", flag)
		}
	}
}

func TestPortEnvDefaultsListen(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(map[string]string{testEnvPort: "9000"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Listen != "0.0.0.0:9000" {
		t.Errorf("Listen = %q, want 0.0.0.0:9000", cfg.Listen)
	}

	cfg, err = Load(CmdServe, withArgs("--listen=127.0.0.1:7000"), envFunc(map[string]string{testEnvPort: "9000"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Listen != "127.0.0.1:7000" {
		t.Errorf("Listen = %q, want flag value", cfg.Listen)
	}

	cfg, err = Load(CmdServe, withArgs(), envFunc(map[string]string{testEnvPort: "9000", "LISTEN": testListenFromEnv}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.Listen != testListenFromEnv {
		t.Errorf("Listen = %q, want LISTEN value", cfg.Listen)
	}
}

func TestLoad_EnvAndFlagPrecedence(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs("--db-path=/b"), envFunc(map[string]string{"DB_PATH": "/a"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.DBPath != "/b" {
		t.Errorf("DBPath = %q, want /b", cfg.DBPath)
	}

	cfg, err = Load(CmdServe, withArgs(), envFunc(map[string]string{
		"DB_PATH":           "/a",
		"ENABLE_DCR":        "false",
		"RATE_LIMIT_READS":  "10",
		"LOG_LEVEL":         "debug",
		"METRICS_PATH":      "/m",
		"RATE_LIMIT_WRITES": "5",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.DBPath != "/a" || cfg.EnableDCR || cfg.RateLimitReads != 10 || cfg.RateLimitWrites != 5 ||
		cfg.LogLevel != slog.LevelDebug || cfg.MetricsPath != "/m" {
		t.Errorf("env not applied: %+v", cfg)
	}
}

func TestLoad_InvalidEnv(t *testing.T) {
	t.Parallel()

	if _, err := Load(CmdServe, withArgs(), envFunc(map[string]string{"RATE_LIMIT_READS": "abc"})); err == nil ||
		!strings.Contains(err.Error(), "RATE_LIMIT_READS") {
		t.Errorf("bad int env: err = %v, want error naming RATE_LIMIT_READS", err)
	}

	if _, err := Load(CmdServe, withArgs(), envFunc(map[string]string{"ENABLE_DCR": "maybe"})); err == nil ||
		!strings.Contains(err.Error(), "ENABLE_DCR") {
		t.Errorf("bad bool env: err = %v, want error naming ENABLE_DCR", err)
	}
}

func TestLoad_SecretsEnvOnly(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"--clever-consumer-secret=x", "--encryption-keys=x", "--no-such-flag=x"} {
		if _, err := Load(CmdServe, withArgs(flag), envFunc(nil)); err == nil {
			t.Errorf("%s: err = nil, want unknown-flag error", flag)
		}
	}
}

func TestLoad_Required(t *testing.T) {
	t.Parallel()

	flagCases := map[string]string{
		"base-url": "--base-url",
		"site-url": "--site-url",
	}
	for name, prefix := range flagCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var args []string

			for _, a := range requiredArgs {
				if !strings.HasPrefix(a, prefix+"=") {
					args = append(args, a)
				}
			}

			_, err := Load(CmdServe, args, envFunc(nil))
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("err = %v, want error naming %s", err, name)
			}
		})
	}

	_, err := Load(CmdServe, withArgs(), envFunc(map[string]string{envEncryptionKeys: ""}))
	if err == nil || !strings.Contains(err.Error(), envEncryptionKeys) {
		t.Errorf("err = %v, want error naming %s", err, envEncryptionKeys)
	}
}

func TestLoad_BaseURLMustBeHTTPS(t *testing.T) {
	t.Parallel()

	cases := map[string]bool{
		"http://x":                  false,
		"http://example.com":        false,
		"ftp://example.com":         false,
		"https://":                  false,
		"not a url":                 false,
		"https://example.com":       true,
		"http://localhost":          true,
		"http://localhost:8080":     true,
		"http://127.0.0.1":          true,
		"http://127.0.0.1:8080":     true,
		"http://localhost.evil.com": false,
	}
	for raw, ok := range cases {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()

			args := []string{
				"--base-url=" + raw,
				argSiteURL,
			}

			_, err := Load(CmdServe, args, envFunc(nil))
			if ok && err != nil {
				t.Errorf("err = %v, want nil", err)
			}

			if !ok && err == nil {
				t.Error("err = nil, want error")
			}
		})
	}
}

// TestConfig_BaseURLMustBeOrigin: the base URL is the OAuth issuer, to which
// every endpoint path is appended, so it is an origin alone; a trailing slash
// is the only path allowed.
func TestConfig_BaseURLMustBeOrigin(t *testing.T) {
	t.Parallel()

	cases := map[string]bool{
		"https://example.com":         true,
		"https://example.com/":        true,
		"http://localhost:8080/":      true,
		"https://example.com/mcp":     false,
		"https://example.com/mcp/":    false,
		"https://example.com?x=1":     false,
		"https://example.com/?x=1":    false,
		"https://example.com?":        false,
		"https://example.com#x":       false,
		"https://example.com#":        false,
		"https://u@example.com":       false,
		"https://u:p@example.com":     false,
		"http://localhost:8080/oauth": false,
	}
	for raw, ok := range cases {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()

			args := []string{
				"--base-url=" + raw,
				argSiteURL,
			}

			_, err := Load(CmdServe, args, envFunc(nil))
			if ok && err != nil {
				t.Errorf("err = %v, want nil", err)
			}

			if !ok && (err == nil || !strings.Contains(err.Error(), "must be an origin")) {
				t.Errorf("err = %v, want an origin error", err)
			}
		})
	}
}

func TestLoad_Health(t *testing.T) {
	t.Parallel()

	const (
		pw15 = "123456789012345"
		pw16 = "1234567890123456"
	)

	cfg, err := Load(CmdServe, withArgs(), envFunc(nil))
	if err != nil {
		t.Fatalf("no health flags: %v", err)
	}

	if cfg.HealthUser != "" || cfg.HealthPassword != "" {
		t.Errorf("default health credentials = %q, %q, want none", cfg.HealthUser, cfg.HealthPassword)
	}

	for name, args := range map[string][]string{
		"password without user": withArgs("--health-password=" + pw16),
		"user without password": withArgs("--health-user=u"),
		"short password":        withArgs("--health-user=u", "--health-password="+pw15),
	} {
		if _, err := Load(CmdServe, args, envFunc(nil)); err == nil || !strings.Contains(err.Error(), "health-") {
			t.Errorf("%s: err = %v, want a health-* error", name, err)
		}
	}

	cfg, err = Load(CmdServe, withArgs("--health-user=u", "--health-password="+pw16), envFunc(nil))
	if err != nil {
		t.Fatalf("flags: %v", err)
	}

	if cfg.HealthUser != "u" || cfg.HealthPassword != pw16 {
		t.Errorf("flags: health credentials = %q, %q", cfg.HealthUser, cfg.HealthPassword)
	}

	cfg, err = Load(CmdServe, withArgs(), envFunc(map[string]string{"HEALTH_USER": "env-user", "HEALTH_PASSWORD": pw16}))
	if err != nil {
		t.Fatalf("env: %v", err)
	}

	if cfg.HealthUser != "env-user" || cfg.HealthPassword != pw16 {
		t.Errorf("env: health credentials = %q, %q", cfg.HealthUser, cfg.HealthPassword)
	}
}

func TestLoad_Metrics(t *testing.T) {
	t.Parallel()

	const (
		pw15 = "123456789012345"
		pw16 = "1234567890123456"
	)

	if _, err := Load(CmdServe, withArgs("--metrics", "--metrics-password="+pw16), envFunc(nil)); err == nil ||
		!strings.Contains(err.Error(), "metrics-user") {
		t.Errorf("missing user: err = %v", err)
	}

	if _, err := Load(CmdServe, withArgs("--metrics", "--metrics-user=u"), envFunc(nil)); err == nil ||
		!strings.Contains(err.Error(), "metrics-password") {
		t.Errorf("missing password: err = %v", err)
	}

	if _, err := Load(CmdServe, withArgs("--metrics", "--metrics-user=u", "--metrics-password="+pw15), envFunc(nil)); err == nil {
		t.Error("15-char password: err = nil, want error")
	}

	cfg, err := Load(CmdServe, withArgs("--metrics", "--metrics-user=u", "--metrics-password="+pw16), envFunc(nil))
	if err != nil {
		t.Fatalf("16-char password: %v", err)
	}

	if !cfg.Metrics || cfg.MetricsUser != "u" || cfg.MetricsPassword != pw16 {
		t.Errorf("cfg = %+v", cfg)
	}

	cfg, err = Load(CmdServe, withArgs("--metrics", "--metrics-user=u"), envFunc(map[string]string{"METRICS_PASSWORD": pw16}))
	if err != nil {
		t.Fatalf("env password: %v", err)
	}

	if cfg.MetricsPassword != pw16 {
		t.Errorf("MetricsPassword = %q", cfg.MetricsPassword)
	}
}

func TestLoad_MetricsPasswordFile(t *testing.T) {
	t.Parallel()

	const (
		pw15 = "123456789012345"
		pw16 = "1234567890123456"
	)

	path := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(path, []byte("  "+pw16+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(CmdServe, withArgs("--metrics", "--metrics-user=u", "--metrics-password-file="+path), envFunc(nil))
	if err != nil {
		t.Fatalf("password file: %v", err)
	}

	if cfg.MetricsPassword != pw16 {
		t.Errorf("MetricsPassword = %q, want trimmed file content", cfg.MetricsPassword)
	}

	shortPath := filepath.Join(t.TempDir(), "short")
	if err := os.WriteFile(shortPath, []byte(pw15+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(CmdServe, withArgs("--metrics", "--metrics-user=u", "--metrics-password-file="+shortPath), envFunc(nil)); err == nil {
		t.Error("15-char password file: err = nil, want error")
	}

	if _, err := Load(CmdServe, withArgs("--metrics", "--metrics-user=u", "--metrics-password-file="+filepath.Join(t.TempDir(), "missing")), envFunc(nil)); err == nil {
		t.Error("missing password file: err = nil, want error")
	}

	if _, err := Load(CmdServe, withArgs("--metrics", "--metrics-user=u", "--metrics-password="+pw16, "--metrics-password-file="+path), envFunc(nil)); err == nil {
		t.Error("password and password file: err = nil, want error")
	}
}

func TestLoad_InvalidValues(t *testing.T) {
	t.Parallel()

	cases := map[string][]string{
		"log level":          withArgs("--log-level=verbose"),
		"zero reads":         withArgs("--rate-limit-reads=0"),
		"negative writes":    withArgs("--rate-limit-writes=-1"),
		"zero global":        withArgs("--rate-limit-global=0"),
		"zero in flight":     withArgs("--max-in-flight-requests=0"),
		"negative in flight": withArgs("--max-in-flight-requests=-1"),
		"metrics path slash": withArgs("--metrics-path=metrics"),
		"zero streams":       withArgs("--max-in-flight-streams=0"),
		"negative streams":   withArgs("--max-in-flight-streams=-1"),
		// Streams count in the request cap: they must stay strictly below it.
		"streams equal requests":               withArgs("--max-in-flight-requests=50", "--max-in-flight-streams=50"),
		"streams above requests":               withArgs("--max-in-flight-requests=50", "--max-in-flight-streams=51"),
		"default streams above small requests": withArgs("--max-in-flight-requests=100"),
		"lifetime under a minute":              withArgs("--max-stream-lifetime=59s"),
		"zero lifetime":                        withArgs("--max-stream-lifetime=0"),
		"negative lifetime":                    withArgs("--max-stream-lifetime=-1h"),
		"lifetime not a duration":              withArgs("--max-stream-lifetime=forever"),
		"db timeout zero":                      withArgs("--db-query-timeout-seconds=0"),
		"db timeout too big":                   withArgs("--db-query-timeout-seconds=46"),
		"db rows zero":                         withArgs("--db-max-rows=0"),
		"db rows too big":                      withArgs("--db-max-rows=1001"),
		"db bytes zero":                        withArgs("--db-max-result-bytes=0"),
		"db bytes too big":                     withArgs("--db-max-result-bytes=2097153"),
		"db connections 0":                     withArgs("--db-max-connections=0"),
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := Load(CmdServe, args, envFunc(nil)); err == nil {
				t.Error("err = nil, want error")
			}
		})
	}
}

func TestLoad_ServeRejectsPositional(t *testing.T) {
	t.Parallel()

	_, err := Load(CmdServe, withArgs("stray", "--enable-dcr=false"), envFunc(nil))
	if err == nil || !strings.Contains(err.Error(), `"stray"`) {
		t.Errorf("err = %v, want error naming the stray argument", err)
	}
}

func TestLoad_RekeyMinimalRequirements(t *testing.T) {
	t.Parallel()

	env := func(key string) string {
		if key == envEncryptionKeys {
			return testEncryptionKeys
		}

		return ""
	}

	cfg, err := Load(CmdRekey, nil, env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.DBPath != "./data/clevercloud-mcp.db" || cfg.EncryptionKeys != testEncryptionKeys {
		t.Errorf("cfg = %+v", cfg)
	}

	if _, err := Load(CmdRekey, nil, func(string) string { return "" }); err == nil ||
		!strings.Contains(err.Error(), envEncryptionKeys) {
		t.Errorf("missing keys: err = %v", err)
	}

	if _, err := Load(CmdRekey, []string{"--db-path="}, env); err == nil || !strings.Contains(err.Error(), "db-path") {
		t.Errorf("empty db path: err = %v", err)
	}

	if _, err := Load(CmdRekey, []string{"extra"}, env); err == nil || !strings.Contains(err.Error(), `"extra"`) {
		t.Errorf("positional: err = %v", err)
	}
}

func TestLoad_DisconnectRequiresOneArg(t *testing.T) {
	t.Parallel()

	env := func(key string) string {
		return map[string]string{
			envEncryptionKeys:       testEncryptionKeys,
			envCleverConsumerSecret: "secret",
			envCleverConsumerKey:    testConsumerKey,
		}[key]
	}
	flags := []string{"--db-path=/tmp/x.db"}

	if _, err := Load(CmdDisconnect, flags, env); err == nil ||
		!strings.Contains(err.Error(), "<clever-user-id>") {
		t.Errorf("0 args: err = %v, want error naming <clever-user-id>", err)
	}

	cfg, err := Load(CmdDisconnect, append(append([]string{}, flags...), "a@b.c"), env)
	if err != nil {
		t.Fatalf("1 arg: %v", err)
	}

	if len(cfg.Args) != 1 || cfg.Args[0] != "a@b.c" || cfg.DBPath != "/tmp/x.db" {
		t.Errorf("cfg = %+v", cfg)
	}

	if _, err := Load(CmdDisconnect, append(append([]string{}, flags...), "a@b.c", "d@e.f"), env); err == nil {
		t.Error("2 args: err = nil, want error")
	}

	noKeys := func(string) string { return "" }
	if _, err := Load(CmdDisconnect, append(append([]string{}, flags...), "a@b.c"), noKeys); err == nil ||
		!strings.Contains(err.Error(), envEncryptionKeys) {
		t.Errorf("missing encryption keys: err = %v", err)
	}
}

func TestLoad_UnknownCommand(t *testing.T) {
	t.Parallel()

	for _, cmd := range []string{"", "genkey", "version", "bogus"} {
		if _, err := Load(cmd, withArgs(), envFunc(nil)); err == nil {
			t.Errorf("%q: err = nil, want error", cmd)
		}
	}
}

func TestEnvName(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"db-path":             "DB_PATH",
		"base-url":            "BASE_URL",
		"clever-consumer-key": "CLEVER_CONSUMER_KEY",
		"rate-limit-reads":    "RATE_LIMIT_READS",
		"listen":              "LISTEN",
		"":                    "",
	}
	for flagName, want := range cases {
		if got := EnvName(flagName); got != want {
			t.Errorf("EnvName(%q) = %q, want %q", flagName, got, want)
		}
	}
}

func TestFlagBeatsEnv(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs("--clever-consumer-key=from-flag"), envFunc(map[string]string{"CLEVER_CONSUMER_KEY": testFromEnv}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.CleverConsumerKey != "from-flag" {
		t.Errorf("CleverConsumerKey = %q, want from-flag", cfg.CleverConsumerKey)
	}

	cfg, err = Load(CmdServe, withArgs(), envFunc(map[string]string{"CLEVER_CONSUMER_KEY": testFromEnv}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.CleverConsumerKey != testFromEnv {
		t.Errorf("CleverConsumerKey = %q, want from-env", cfg.CleverConsumerKey)
	}
}

// TestCleverSecretOnlyFromEnv checks the secret is read from
// CLEVER_CONSUMER_SECRET and cannot be passed as a flag, so it never shows in
// process listings.
func TestCleverSecretOnlyFromEnv(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.CleverConsumerSecret != testConsumerSecret {
		t.Errorf("CleverConsumerSecret = %q", cfg.CleverConsumerSecret)
	}

	if _, err := Load(CmdServe, withArgs("--clever-consumer-secret=x"), envFunc(nil)); err == nil {
		t.Error("--clever-consumer-secret: err = nil, want unknown-flag error")
	}
}

// TestLoad_CleverConsumerRequired checks that serve and disconnect, which call
// Clever Cloud, refuse to load without the consumer key and secret, and that
// rekey, which is offline, does not need them.
func TestLoad_CleverConsumerRequired(t *testing.T) {
	t.Parallel()

	dbFlag := "--db-path=/tmp/x.db"
	cases := map[string]struct {
		cmd  string
		args []string
	}{
		"serve":      {CmdServe, requiredArgs},
		"disconnect": {CmdDisconnect, []string{dbFlag, "user_1"}},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := Load(c.cmd, c.args, envFunc(nil)); err != nil {
				t.Fatalf("with the consumer: %v", err)
			}

			_, err := Load(c.cmd, c.args, envFunc(map[string]string{envCleverConsumerKey: ""}))
			if err == nil || !strings.Contains(err.Error(), "--clever-consumer-key") {
				t.Errorf("no key: err = %v, want error naming --clever-consumer-key", err)
			}

			_, err = Load(c.cmd, c.args, envFunc(map[string]string{envCleverConsumerSecret: ""}))
			if err == nil || !strings.Contains(err.Error(), envCleverConsumerSecret) {
				t.Errorf("no secret: err = %v, want error naming %s", err, envCleverConsumerSecret)
			}
		})
	}

	noConsumer := func(key string) string {
		if key == envEncryptionKeys {
			return testEncryptionKeys
		}

		return ""
	}
	if _, err := Load(CmdRekey, nil, noConsumer); err != nil {
		t.Errorf("rekey without consumer: %v", err)
	}
}

// TestLoad_RekeyIgnoresCleverAPIURL checks that a malformed CLEVER_API_URL in
// the environment does not stop the offline command, while the commands that
// call Clever Cloud still refuse it.
func TestLoad_RekeyIgnoresCleverAPIURL(t *testing.T) {
	t.Parallel()

	const bad = "not a url"

	env := envFunc(map[string]string{"CLEVER_API_URL": bad})

	if _, err := Load(CmdRekey, nil, env); err != nil {
		t.Errorf("rekey with a malformed CLEVER_API_URL: %v", err)
	}

	if _, err := Load(CmdDisconnect, []string{"--db-path=/tmp/x.db", "user_1"}, env); err == nil ||
		!strings.Contains(err.Error(), "clever-api-url") {
		t.Errorf("disconnect with a malformed CLEVER_API_URL: err = %v, want error naming clever-api-url", err)
	}

	if _, err := Load(CmdServe, requiredArgs, env); err == nil || !strings.Contains(err.Error(), "clever-api-url") {
		t.Errorf("serve with a malformed CLEVER_API_URL: err = %v, want error naming clever-api-url", err)
	}
}

func TestLoad_CleverAPIURL(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs("--clever-api-url=https://api.example.com/"), envFunc(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.CleverAPIURL != "https://api.example.com" {
		t.Errorf("CleverAPIURL = %q, want the origin without a trailing slash", cfg.CleverAPIURL)
	}

	cfg, err = Load(CmdServe, withArgs(), envFunc(map[string]string{"CLEVER_API_URL": "http://localhost:9000"}))
	if err != nil || cfg.CleverAPIURL != "http://localhost:9000" {
		t.Errorf("env loopback URL: %q, %v", cfg.CleverAPIURL, err)
	}

	for _, bad := range []string{"http://api.example.com", "https://api.example.com/v2", "api.example.com", "https://api.example.com?x=1", ""} {
		if _, err := Load(CmdServe, withArgs("--clever-api-url="+bad), envFunc(nil)); err == nil {
			t.Errorf("--clever-api-url=%q: err = nil, want error", bad)
		}
	}
}

func TestLoad_CleverMetricsURLs(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.CleverPromQLURL != "https://prometheus-c2-warp10-clevercloud-customers.services.clever-cloud.com/prometheus" ||
		cfg.CleverWarp10URL != "https://c2-warp10-clevercloud-customers.services.clever-cloud.com" {
		t.Errorf("defaults = %q, %q, want the c2 cluster", cfg.CleverPromQLURL, cfg.CleverWarp10URL)
	}

	cfg, err = Load(CmdServe, withArgs("--clever-promql-url=https://metrics.example.com/prom/"),
		envFunc(map[string]string{"CLEVER_WARP10_URL": "http://localhost:9001/"}))
	if err != nil || cfg.CleverPromQLURL != "https://metrics.example.com/prom" || cfg.CleverWarp10URL != "http://localhost:9001" {
		t.Errorf("overrides = %q, %q, %v", cfg.CleverPromQLURL, cfg.CleverWarp10URL, err)
	}

	for _, bad := range []string{"http://metrics.example.com", "metrics.example.com", "https://metrics.example.com/p?x=1", "https://u:p@metrics.example.com", ""} {
		if _, err := Load(CmdServe, withArgs("--clever-promql-url="+bad), envFunc(nil)); err == nil || !strings.Contains(err.Error(), "clever-promql-url") {
			t.Errorf("--clever-promql-url=%q: err = %v, want an error naming the flag", bad, err)
		}
	}

	for _, bad := range []string{"http://warp.example.com", "https://warp.example.com/api", "https://warp.example.com#x", ""} {
		if _, err := Load(CmdServe, withArgs("--clever-warp10-url="+bad), envFunc(nil)); err == nil || !strings.Contains(err.Error(), "clever-warp10-url") {
			t.Errorf("--clever-warp10-url=%q: err = %v, want an error naming the flag", bad, err)
		}
	}
}

func TestLoad_RateLimitGlobal(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs("--rate-limit-global=5"), envFunc(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.RateLimitGlobal != 5 {
		t.Errorf("RateLimitGlobal = %d, want 5", cfg.RateLimitGlobal)
	}

	cfg, err = Load(CmdServe, withArgs(), envFunc(map[string]string{"RATE_LIMIT_GLOBAL": "7"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.RateLimitGlobal != 7 {
		t.Errorf("RateLimitGlobal = %d, want 7", cfg.RateLimitGlobal)
	}
}

func TestLoad_DatabaseSettings(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.DBQueryTimeoutSeconds != 15 || cfg.DBMaxRows != 1000 || cfg.DBMaxResultBytes != 512<<10 ||
		cfg.DBMaxConnections != 20 || !cfg.DBRequireTLS {
		t.Errorf("defaults = %d %d %d %d %v", cfg.DBQueryTimeoutSeconds, cfg.DBMaxRows, cfg.DBMaxResultBytes, cfg.DBMaxConnections, cfg.DBRequireTLS)
	}

	if cfg.DBAcceptSelfSigned {
		t.Error("DBAcceptSelfSigned is on by default")
	}

	cfg, err = Load(CmdServe, withArgs("--db-max-rows=50"), envFunc(map[string]string{"DB_REQUIRE_TLS": "false", "DB_MAX_CONNECTIONS": "3", "DB_ACCEPT_SELF_SIGNED": "true"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if !cfg.DBAcceptSelfSigned {
		t.Error("DB_ACCEPT_SELF_SIGNED=true is not read")
	}

	if cfg.DBMaxRows != 50 || cfg.DBRequireTLS || cfg.DBMaxConnections != 3 {
		t.Errorf("overrides = %d %v %d", cfg.DBMaxRows, cfg.DBRequireTLS, cfg.DBMaxConnections)
	}
}

// argsWithout returns requiredArgs minus the flag named drop (for example
// "--site-url"), plus extra.
func argsWithout(drop string, extra ...string) []string {
	var args []string

	for _, a := range requiredArgs {
		if !strings.HasPrefix(a, drop+"=") {
			args = append(args, a)
		}
	}

	return append(args, extra...)
}

// TestLoad_CleverCredentialsTrimmed checks that whitespace around the consumer
// key and secret is dropped: a value read from a file often ends with a
// newline, and Clever Cloud then refuses every signature.
func TestLoad_CleverCredentialsTrimmed(t *testing.T) {
	t.Parallel()

	secret := requiredEnv[envCleverConsumerSecret]

	cfg, err := Load(CmdServe, requiredArgs, envFunc(map[string]string{
		EnvName(flagCleverConsumerKey): " consumer-key\n",
		envCleverConsumerSecret:        "\t" + secret + "\n",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.CleverConsumerKey != "consumer-key" {
		t.Errorf("CleverConsumerKey = %q, want trimmed", cfg.CleverConsumerKey)
	}

	if cfg.CleverConsumerSecret != secret {
		t.Errorf("CleverConsumerSecret = %q, want trimmed", cfg.CleverConsumerSecret)
	}

	// A whitespace-only secret counts as missing, so serve refuses it at load.
	_, err = Load(CmdServe, withArgs(), envFunc(map[string]string{envCleverConsumerSecret: " \n"}))
	if err == nil || !strings.Contains(err.Error(), envCleverConsumerSecret) {
		t.Errorf("whitespace-only secret: err = %v, want error naming %s", err, envCleverConsumerSecret)
	}
}

// TestLoad_EncryptionKeysTrimmed checks that whitespace around ENCRYPTION_KEYS
// is dropped at load, so a whitespace-only value fails as missing instead of
// passing the required check and failing later at keyring parse.
func TestLoad_EncryptionKeysTrimmed(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(map[string]string{envEncryptionKeys: " " + testEncryptionKeys + "\n"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.EncryptionKeys != testEncryptionKeys {
		t.Errorf("EncryptionKeys = %q, want trimmed", cfg.EncryptionKeys)
	}

	want := reqEncryptionKeys + " is required"
	if _, err := Load(CmdServe, withArgs(), envFunc(map[string]string{envEncryptionKeys: " \n"})); err == nil ||
		!strings.Contains(err.Error(), want) {
		t.Errorf("whitespace-only keys: err = %v, want %q", err, want)
	}
}

// TestUsageListsCommands checks that Usage names every subcommand, with the
// positional argument disconnect takes.
func TestUsageListsCommands(t *testing.T) {
	t.Parallel()

	var sb strings.Builder

	Usage(&sb)

	for _, want := range []string{"serve (default)", "genkey", CmdRekey, CmdDisconnect + " <clever-user-id>", "version"} {
		if !strings.Contains(sb.String(), want) {
			t.Errorf("Usage lacks %q", want)
		}
	}
}

// TestUsageEnvSentence pins the sentence on env var names.
func TestUsageEnvSentence(t *testing.T) {
	t.Parallel()

	var sb strings.Builder

	Usage(&sb)

	const want = "Every flag also reads an env var named after it in upper snake case (--db-path: DB_PATH); the flag wins.\n"
	if !strings.Contains(sb.String(), want) {
		t.Errorf("Usage = %q, want it to hold %q", sb.String(), want)
	}
}

// TestConfigPrintingRedactsSecrets: printing or logging a Config never shows
// a secret or a positional argument, and still shows every other field.
func TestConfigPrintingRedactsSecrets(t *testing.T) {
	t.Parallel()

	parse := func(raw string) *url.URL {
		t.Helper()

		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", raw, err)
		}

		return u
	}

	// hidden are the secrets and the positional argument, which can be a
	// user's slug (disconnect).
	hidden := []string{
		"printed-clever-consumer-secret-0123",
		"printed-encryption-keys-0123456789",
		"printed-metrics-password-0123456",
		"printed-user-slug-0123",
		"printed-health-password-0123456",
	}
	cfg := Config{
		BaseURL:              parse("https://printed-base.example.com"),
		Listen:               "127.0.0.1:18080",
		DBPath:               "/var/lib/printed-db.sqlite",
		CleverConsumerKey:    "printed-consumer-key",
		CleverConsumerSecret: hidden[0],
		CleverAPIURL:         "https://printed-api.example.com",
		EncryptionKeys:       hidden[1],
		LogLevel:             slog.LevelWarn,
		MetricsPath:          "/printed-metrics",
		MetricsListen:        "127.0.0.1:19090",
		MetricsUser:          "printed-metrics-user",
		MetricsPassword:      hidden[2],
		HealthUser:           "printed-health-user",
		HealthPassword:       hidden[4],
		RateLimitReads:       4242,
		RateLimitWrites:      2424,
		RateLimitGlobal:      4343,
		SiteURL:              parse("https://printed-site.example.com"),
		OpenAIAppsChallenge:  "printed-challenge",
		Args:                 []string{hidden[3]},
	}
	visible := []string{
		"https://printed-base.example.com", cfg.Listen, cfg.DBPath, cfg.CleverConsumerKey, cfg.CleverAPIURL,
		"WARN", cfg.MetricsPath, cfg.MetricsListen, cfg.MetricsUser, cfg.HealthUser,
		"4242", "2424", "4343", "https://printed-site.example.com", cfg.OpenAIAppsChallenge,
	}

	var logs bytes.Buffer

	slog.New(slog.NewJSONHandler(&logs, nil)).Info("config", slog.Any("cfg", cfg))

	outputs := map[string]string{
		"%v":   fmt.Sprintf("%v", cfg),
		"%+v":  fmt.Sprintf("%+v", cfg),
		"%#v":  fmt.Sprintf("%#v", cfg),
		"&%+v": fmt.Sprintf("%+v", &cfg),
		"&%#v": fmt.Sprintf("%#v", &cfg),
		"slog": logs.String(),
	}
	for name, out := range outputs {
		for _, secret := range hidden {
			if strings.Contains(out, secret) {
				t.Errorf("%s leaks %q: %s", name, secret, out)
			}
		}

		for _, want := range visible {
			if !strings.Contains(out, want) {
				t.Errorf("%s lacks %q: %s", name, want, out)
			}
		}
	}

	// The positional arguments print as a count.
	if out := fmt.Sprintf("%v", cfg); !strings.Contains(out, "args=1") {
		t.Errorf("%%v lacks the argument count args=1: %s", out)
	}

	// A zero Config, nil URLs included, prints without a panic.
	if out := fmt.Sprintf("%v", Config{}); strings.Contains(out, "PANIC") {
		t.Errorf("zero Config prints %s", out)
	}
}

func TestLoad_MaxInFlight(t *testing.T) {
	t.Parallel()

	// The default stream cap (100) must stay below the request cap, so each case lowers it.
	cfg, err := Load(CmdServe, withArgs("--max-in-flight-requests=5", "--max-in-flight-streams=1"), envFunc(nil))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.MaxInFlightRequests != 5 {
		t.Errorf("flag: MaxInFlightRequests = %d, want 5", cfg.MaxInFlightRequests)
	}

	cfg, err = Load(CmdServe, withArgs("--max-in-flight-streams=1"), envFunc(map[string]string{"MAX_IN_FLIGHT_REQUESTS": "7"}))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.MaxInFlightRequests != 7 {
		t.Errorf("env: MaxInFlightRequests = %d, want 7", cfg.MaxInFlightRequests)
	}
}

func TestLoad_StreamDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := Load(CmdServe, withArgs(), envFunc(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if cfg.MaxInFlightStreams != 100 {
		t.Errorf("MaxInFlightStreams = %d, want 100", cfg.MaxInFlightStreams)
	}

	if cfg.MaxStreamLifetime != time.Hour {
		t.Errorf("MaxStreamLifetime = %v, want 1h", cfg.MaxStreamLifetime)
	}
}

func TestLoad_StreamSettings(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		args         []string
		env          map[string]string
		wantStreams  int
		wantLifetime time.Duration
	}{
		"flags":              {args: withArgs("--max-in-flight-streams=7", "--max-stream-lifetime=30m"), wantStreams: 7, wantLifetime: 30 * time.Minute},
		"env":                {args: withArgs(), env: map[string]string{"MAX_IN_FLIGHT_STREAMS": "8", "MAX_STREAM_LIFETIME": "2h"}, wantStreams: 8, wantLifetime: 2 * time.Hour},
		"flag beats env":     {args: withArgs("--max-in-flight-streams=7", "--max-stream-lifetime=90s"), env: map[string]string{"MAX_IN_FLIGHT_STREAMS": "8", "MAX_STREAM_LIFETIME": "2h"}, wantStreams: 7, wantLifetime: 90 * time.Second},
		"one below requests": {args: withArgs("--max-in-flight-requests=10", "--max-in-flight-streams=9"), wantStreams: 9, wantLifetime: time.Hour},
		"exactly a minute":   {args: withArgs("--max-stream-lifetime=1m"), wantStreams: 100, wantLifetime: time.Minute},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := Load(CmdServe, c.args, envFunc(c.env))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if cfg.MaxInFlightStreams != c.wantStreams || cfg.MaxStreamLifetime != c.wantLifetime {
				t.Errorf("streams %d lifetime %v, want %d and %v", cfg.MaxInFlightStreams, cfg.MaxStreamLifetime, c.wantStreams, c.wantLifetime)
			}
		})
	}
}

func TestLoad_InvalidStreamEnv(t *testing.T) {
	t.Parallel()

	for name, env := range map[string]map[string]string{
		"streams":  {"MAX_IN_FLIGHT_STREAMS": "many"},
		"lifetime": {"MAX_STREAM_LIFETIME": "soon"},
	} {
		if _, err := Load(CmdServe, withArgs(), envFunc(env)); err == nil {
			t.Errorf("%s: err = nil, want error", name)
		}
	}
}
