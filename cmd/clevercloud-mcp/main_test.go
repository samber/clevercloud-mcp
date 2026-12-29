package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/accounts"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/config"
	"github.com/samber/clevercloud-mcp/internal/crypto"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	// testCleverID is a Clever Cloud user id, as `disconnect` accepts.
	testCleverID = "user_1001"
)

func noEnv(string) string { return "" }

// slogDefaultMu serializes tests that replace or write through the process-wide
// slog default logger (runServe installs one), so parallel tests never read
// each other's log output.
var slogDefaultMu sync.Mutex

// lockSlogDefault holds slogDefaultMu until the test and its cleanups finish.
func lockSlogDefault(t *testing.T) {
	t.Helper()

	slogDefaultMu.Lock()
	t.Cleanup(slogDefaultMu.Unlock)
}

func TestRun_Version(t *testing.T) {
	t.Parallel()

	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, noEnv, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	if got, want := out.String(), appVersion()+"\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

// TestRun_FailsWithoutConfiguration: every command that reads configuration
// fails with a message, never a panic, when nothing is configured.
func TestRun_FailsWithoutConfiguration(t *testing.T) {
	t.Parallel()

	cases := map[string][]string{
		"default serve":      nil,
		"flags only":         {"--listen=:1"},
		config.CmdServe:      {config.CmdServe},
		config.CmdRekey:      {config.CmdRekey},
		config.CmdDisconnect: {config.CmdDisconnect, "alice"},
		"unknown":            {"bogus"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out, errOut bytes.Buffer
			if code := run(args, noEnv, &out, &errOut); code != exitFailure {
				t.Errorf("exit = %d, want %d", code, exitFailure)
			}

			if out.Len() != 0 {
				t.Errorf("stdout = %q, want empty", out.String())
			}

			if errOut.Len() == 0 || !strings.HasSuffix(errOut.String(), "\n") {
				t.Errorf("stderr = %q, want a message", errOut.String())
			}
		})
	}
}

// storeEnv returns a getenv with a real generated key and a database in a temp dir.
func storeEnv(t *testing.T) (getenv func(string) string, dbPath, keys string) {
	t.Helper()

	keys, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	dbPath = filepath.Join(t.TempDir(), "db.sqlite")
	vars := map[string]string{
		"ENCRYPTION_KEYS": keys,
		"DB_PATH":         dbPath,
	}

	return func(key string) string { return vars[key] }, dbPath, keys
}

func TestRun_Rekey(t *testing.T) {
	t.Parallel()

	env, _, _ := storeEnv(t)

	var out, errOut bytes.Buffer
	if code := run([]string{"rekey"}, env, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	if got := out.String(); got != "re-encrypted 0 rows\n" {
		t.Errorf("stdout = %q", got)
	}

	errOut.Reset()
	run([]string{"serve", "stray"}, env, &out, &errOut)

	if !strings.Contains(errOut.String(), "stray") {
		t.Errorf("stderr = %q, want config error naming stray", errOut.String())
	}
}

func TestRun_RekeyBadKeys(t *testing.T) {
	t.Parallel()

	env := func(key string) string {
		return map[string]string{"ENCRYPTION_KEYS": "k1:AAAA", "DB_PATH": filepath.Join(t.TempDir(), "db")}[key]
	}

	var out, errOut bytes.Buffer
	if code := run([]string{"rekey"}, env, &out, &errOut); code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}

	if !strings.Contains(errOut.String(), "k1") || out.Len() != 0 {
		t.Errorf("stdout = %q, stderr = %q; want key error naming k1", out.String(), errOut.String())
	}
}

// seedUser stores the test user with cred as their Clever Cloud token, in the
// database at dbPath, and closes it again: the command under test opens it.
func seedUser(ctx context.Context, t *testing.T, dbPath, keys string, cred clever.Credentials) store.User {
	t.Helper()

	kr, err := crypto.ParseKeyring(keys)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	st, err := store.Open(ctx, dbPath, kr)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	u, err := st.UpsertUser(ctx, testCleverID, "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if err := st.SaveCleverToken(ctx, u.ID, store.CleverToken{Token: cred.Token, Secret: cred.Secret}); err != nil {
		t.Fatalf("SaveCleverToken: %v", err)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	return u
}

func TestRun_Disconnect(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env, dbPath, keys := storeEnv(t)
	fake := clevertest.New(t)
	cred := fake.AddUser(testCleverID, nil)

	// The command reads the Clever Cloud consumer and API from its configuration.
	cleverEnv := func(key string) string {
		return map[string]string{
			"CLEVER_CONSUMER_KEY":    fake.Consumer().Key,
			"CLEVER_CONSUMER_SECRET": fake.Consumer().Secret,
			"CLEVER_API_URL":         fake.URL(),
		}[key] + env(key)
	}

	u := seedUser(ctx, t, dbPath, keys, cred)

	var out, errOut bytes.Buffer
	if code := run([]string{"disconnect", testCleverID}, cleverEnv, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	if got, want := out.String(), disconnectedLine(u, revokedSuffix); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}

	if got := fake.RevokedTokens(); !slices.Equal(got, []string{cred.Token}) {
		t.Errorf("revoked %d token(s) at Clever Cloud, want exactly the stored one", len(got))
	}

	if strings.Contains(out.String()+errOut.String(), cred.Token) || strings.Contains(out.String()+errOut.String(), cred.Secret) {
		t.Error("the command printed a credential")
	}

	out.Reset()

	if code := run([]string{"disconnect", testCleverID}, cleverEnv, &out, &errOut); code != exitFailure {
		t.Errorf("second disconnect exit = %d, want %d", code, exitFailure)
	}

	if !strings.Contains(errOut.String(), "not found") || !strings.Contains(errOut.String(), testCleverID) || out.Len() != 0 {
		t.Errorf("stdout = %q, stderr = %q; want not found naming the id", out.String(), errOut.String())
	}
}

func TestRun_Help(t *testing.T) {
	t.Parallel()

	var out, errOut bytes.Buffer
	if code := run([]string{"serve", "-h"}, noEnv, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	if !strings.Contains(out.String(), "-base-url") {
		t.Errorf("stdout = %q, want usage", out.String())
	}
}

func TestRun_Genkey(t *testing.T) {
	t.Parallel()

	// genkey must not need any configuration: it runs before keys exist.
	var out, errOut bytes.Buffer
	if code := run([]string{"genkey"}, noEnv, &out, &errOut); code != 0 {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}

	if errOut.Len() != 0 {
		t.Errorf("stderr = %q, want empty", errOut.String())
	}

	line := out.String()
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("stdout = %q, want one line", line)
	}

	if _, err := crypto.ParseKeyring(strings.TrimSuffix(line, "\n")); err != nil {
		t.Errorf("genkey output does not parse: %v", err)
	}

	errOut.Reset()

	if code := run([]string{"genkey", "extra"}, noEnv, &out, &errOut); code != exitFailure {
		t.Errorf("genkey with args: exit = %d, want %d", code, exitFailure)
	}
}

// revokedSuffix and notRevokedSuffix end the success line of a disconnect: what
// became of the token at Clever Cloud.
const (
	revokedSuffix    = ", token revoked at Clever Cloud"
	noTokenSuffix    = ""
	notRevokedPrefix = ", token NOT revoked at Clever Cloud ("
)

func TestDisconnectByCleverID(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		token  bool
		suffix string
	}{
		{name: "deletes user and token", token: true, suffix: revokedSuffix},
		{name: "deletes user without token", token: false, suffix: noTokenSuffix},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()

			var out, logs bytes.Buffer

			f := newDisconnectFixture(ctx, t, tc.token, 0, slog.New(slog.NewJSONHandler(&logs, nil)))

			if err := disconnectUser(ctx, f.svc, testCleverID, &out); err != nil {
				t.Fatalf("disconnectUser: %v", err)
			}

			wantLog := `"level":"INFO","msg":"user disconnected","user_id":"` + f.user.ID + `","reason":"cli"`
			if !strings.Contains(logs.String(), wantLog) {
				t.Errorf("logs = %s, want %s", logs.String(), wantLog)
			}

			if strings.Contains(logs.String(), testCleverID) || strings.Contains(logs.String(), f.cred.Token) {
				t.Errorf("logs name the Clever Cloud id or token: %s", logs.String())
			}

			if _, err := f.st.UserByCleverID(ctx, testCleverID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("user still present: %v", err)
			}

			if _, err := f.st.CleverToken(ctx, f.user.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("token still present: %v", err)
			}

			if got, want := out.String(), disconnectedLine(f.user, tc.suffix); got != want {
				t.Errorf("stdout = %q, want %q", got, want)
			}

			if revoked := f.fake.RevokedTokens(); tc.token != (len(revoked) == 1) {
				t.Errorf("revoked %d token(s) at Clever Cloud, with a stored token = %v", len(revoked), tc.token)
			}
		})
	}
}

// TestDisconnect_RefusedRevokeIsReportedWithoutCredentials: Clever Cloud
// refusing the revoke leaves the user deleted; the operator is told to revoke
// the application in the console, and the line holds the kind and status only.
func TestDisconnect_RefusedRevokeIsReportedWithoutCredentials(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newDisconnectFixture(ctx, t, true, http.StatusServiceUnavailable, slog.New(slog.DiscardHandler))

	var out bytes.Buffer
	if err := disconnectUser(ctx, f.svc, testCleverID, &out); err != nil {
		t.Fatalf("disconnectUser: %v", err)
	}

	line := out.String()
	if !strings.Contains(line, notRevokedPrefix) || !strings.Contains(line, "503") || !strings.Contains(line, "console") {
		t.Errorf("stdout = %q, want the failed revoke reported with its status and the console", line)
	}

	if strings.Contains(line, f.cred.Token) || strings.Contains(line, f.cred.Secret) {
		t.Errorf("stdout = %q holds a credential", line)
	}

	if _, err := f.st.UserByCleverID(ctx, testCleverID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("user still present after a refused revoke: %v", err)
	}
}

// TestDisconnectUnknownUser pins the not-found error and that nothing is
// deleted or printed.
func TestDisconnectUnknownUser(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	f := newDisconnectFixture(ctx, t, true, 0, slog.New(slog.DiscardHandler))

	var out bytes.Buffer

	if err := disconnectUser(ctx, f.svc, "nobody", &out); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}

	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty", out.String())
	}

	if _, err := f.st.UserByCleverID(ctx, testCleverID); err != nil {
		t.Errorf("user deleted by a failed disconnect: %v", err)
	}

	if got := f.fake.RevokedTokens(); len(got) != 0 {
		t.Errorf("revoked %d token(s) for an unknown user", len(got))
	}
}

// disconnectedLine is the success line: it names the Clever Cloud id and the
// internal id so the operator can confirm which person was matched.
func disconnectedLine(u store.User, suffix string) string {
	return "disconnected clever id " + u.CleverID + " (user " + u.ID + ")" + suffix + "\n"
}

// disconnectFixture is a temp store holding the test user, a fake Clever Cloud
// that knows their token, and the service that disconnects them.
type disconnectFixture struct {
	st   *store.Store
	svc  *accounts.Service
	fake *clevertest.Server
	user store.User
	cred clever.Credentials
}

// newDisconnectFixture stores the test user with a Clever Cloud token when
// withToken is set. A revokeStatus other than 0 makes every revoke answer it;
// logger receives the service's logs.
func newDisconnectFixture(ctx context.Context, t *testing.T, withToken bool, revokeStatus int, logger *slog.Logger) *disconnectFixture {
	t.Helper()

	keys, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	kr, err := crypto.ParseKeyring(keys)
	if err != nil {
		t.Fatalf("ParseKeyring: %v", err)
	}

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db.sqlite"), kr)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	fake := clevertest.New(t)
	cred := fake.AddUser(testCleverID, nil)

	u, err := st.UpsertUser(ctx, testCleverID, "")
	if err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	if withToken {
		if err := st.SaveCleverToken(ctx, u.ID, store.CleverToken{Token: cred.Token, Secret: cred.Secret}); err != nil {
			t.Fatalf("SaveCleverToken: %v", err)
		}
	}

	transport := http.DefaultTransport
	if revokeStatus != 0 {
		transport = statusTransport{status: revokeStatus}
	}

	cc := clever.New(clever.Config{BaseURL: fake.URL(), Consumer: fake.Consumer(), HTTP: &http.Client{Transport: transport}})

	return &disconnectFixture{
		st: st, svc: accounts.New(st, st.AuthStore(nil), cc, logger), fake: fake, user: u, cred: cred,
	}
}

// statusTransport answers every request with status and no body, so the revoke
// is refused without reaching the fake.
type statusTransport struct{ status int }

func (s statusTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: s.status, Status: http.StatusText(s.status), Header: http.Header{}, Body: http.NoBody, Request: req,
	}, nil
}

func TestRun_UnknownCommandListsAll(t *testing.T) {
	t.Parallel()

	var out, errOut bytes.Buffer
	if code := run([]string{"bogus"}, noEnv, &out, &errOut); code != exitFailure {
		t.Fatalf("exit = %d", code)
	}

	for _, cmd := range allCommands {
		if !strings.Contains(errOut.String(), cmd) {
			t.Errorf("stderr %q does not list %q", errOut.String(), cmd)
		}
	}
}

func TestDisconnectTail(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		out  accounts.Outcome
		want string
	}{
		"no token":   {accounts.Outcome{}, ""},
		"revoked":    {accounts.Outcome{HadToken: true, TokenRevoked: true}, revokedSuffix},
		"unreadable": {accounts.Outcome{TokenUnreadable: true}, ", token NOT revoked at Clever Cloud (the stored token could not be read): remove the application in the Clever Cloud console"},
		"refused":    {accounts.Outcome{HadToken: true, RevokeErr: &clever.Error{Kind: clever.KindUpstream, Status: 503}}, notRevokedPrefix + "clever cloud api: upstream (HTTP 503)): remove the application in the Clever Cloud console"},
	}

	for name, c := range cases {
		if got := disconnectTail(c.out); got != c.want {
			t.Errorf("%s: tail = %q, want %q", name, got, c.want)
		}
	}
}
