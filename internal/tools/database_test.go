package tools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/dbquery"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	pgName     = "postgresql"
	myName     = "mysql"
	addonMySQL = "addon_my"
	addonRedis = "addon_rd"

	dbOwnerUser     = "owner_user"
	dbOwnerPassword = "owner-secret-pw"
	dbReadUser      = "ro_user"
	dbReadPassword  = "ro-secret-pw" //nolint:gosec // G101: a fake credential the tests assert is never shown
	dbHost          = "db.internal.example"

	labelEngineName = "engine"

	argSQL     = "sql"
	argMode    = "mode"
	argCommand = "command"

	selectOne = "SELECT 1"
)

// fakeRunner is the dbquery.Runner of the tests: it records the requests and
// answers a canned result or error.
type fakeRunner struct {
	mu       sync.Mutex
	requests []dbquery.Request
	result   dbquery.Result
	err      error
}

func (f *fakeRunner) Run(_ context.Context, req dbquery.Request) (dbquery.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.requests = append(f.requests, req)

	if f.err != nil {
		return dbquery.Result{}, f.err
	}

	res := f.result
	res.Engine, res.Mode = string(req.Engine), string(req.Mode)

	return res, nil
}

func (f *fakeRunner) calls() []dbquery.Request {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.requests)
}

func oneRowResult() dbquery.Result {
	return dbquery.Result{
		Columns:  []dbquery.Column{{Name: "n", Type: "int4"}},
		Rows:     [][]any{{1}},
		RowCount: 1,
		Summary:  "1 row",
		Notices:  []string{},
	}
}

// databaseFixture holds one add-on of each engine, with credentials.
func databaseFixture(roUsers ...clevertest.ReadOnlyUser) []clevertest.Org {
	return []clevertest.Org{
		{ID: testUserID, Name: "Me"},
		{
			ID: orgA, Name: moreOrgName,
			Addons: []clevertest.Addon{
				{
					ID: addonOne, RealID: "real_1", Name: "db", ReadOnlyUsers: roUsers,
					Env: map[string]string{
						"POSTGRESQL_ADDON_HOST": dbHost, "POSTGRESQL_ADDON_PORT": "5432", "POSTGRESQL_ADDON_USER": dbOwnerUser,
						"POSTGRESQL_ADDON_PASSWORD": dbOwnerPassword, "POSTGRESQL_ADDON_DB": "appdb",
					},
				},
				{
					ID: addonMySQL, RealID: "real_my", Name: "my", Provider: providerMySQL, ReadOnlyUsers: roUsers,
					Env: map[string]string{
						"MYSQL_ADDON_HOST": dbHost, "MYSQL_ADDON_PORT": "3306", "MYSQL_ADDON_USER": dbOwnerUser,
						"MYSQL_ADDON_PASSWORD": dbOwnerPassword, "MYSQL_ADDON_DB": "appdb",
					},
				},
				{
					ID: addonRedis, RealID: "real_rd", Name: "redis-cache", Provider: providerRedis,
					Env: map[string]string{"REDIS_HOST": dbHost, "REDIS_PORT": "6379", "REDIS_PASSWORD": dbOwnerPassword},
				},
			},
		},
		{ID: orgB, Name: compOrgOther, Addons: []clevertest.Addon{{ID: addonForgn, RealID: "real_x", Name: "foreign-db"}}},
	}
}

func readOnlyUsers() []clevertest.ReadOnlyUser {
	return []clevertest.ReadOnlyUser{{Username: dbReadUser, Password: dbReadPassword}}
}

// dbGrant is a read-write connection with the given engines' switches.
func dbGrant(read, write bool) grants.Grant {
	g := writeAll()
	for _, e := range grants.Engines {
		g.SetDatabase(e, read, write)
	}

	return g
}

func dbHarness(t *testing.T, g grants.Grant, runner *fakeRunner, opts ...harnessOption) *harness {
	t.Helper()

	opts = append([]harnessOption{
		withGrant(g),
		withFixture(databaseFixture(readOnlyUsers()...)),
		withOnlyTools(toolQueryPostgreSQL, toolQueryMySQL, toolQueryRedis),
		func(c *harnessConfig) { c.deps.Databases = DatabaseConfig{Runner: runner} },
	}, opts...)

	return newHarness(t, opts...)
}

func sqlArgs(addon, query string, extra obj) obj {
	args := obj{argOrg: orgA, argAddon: addon, argSQL: query}
	maps.Copy(args, extra)

	return args
}

func TestQueryPostgreSQL_ReadRunsAsTheReadOnlyUser(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, false), runner)

	var out dbquery.Result

	h.ok(toolQueryPostgreSQL, sqlArgs(addonOne, selectOne, nil), &out)

	require.Len(t, runner.calls(), 1)
	req := runner.calls()[0]

	assert.Equal(t, grants.EnginePostgreSQL, req.Engine)
	assert.Equal(t, dbquery.ModeRead, req.Mode)
	assert.Equal(t, dbReadUser, req.Conn.User)
	assert.Equal(t, dbReadPassword, req.Conn.Password)
	assert.Equal(t, dbHost, req.Conn.Host)
	assert.Equal(t, "appdb", req.Conn.Database)
	assert.Equal(t, selectOne, req.Query)
	assert.Equal(t, "postgresql", out.Engine)
	assert.Equal(t, 1, out.RowCount)
}

func TestQueryPostgreSQL_WriteRunsAsTheOwner(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, true), runner)

	h.ok(toolQueryPostgreSQL, sqlArgs(addonOne, "DELETE FROM t", obj{argMode: modeWrite}), nil)

	require.Len(t, runner.calls(), 1)
	req := runner.calls()[0]

	assert.Equal(t, dbquery.ModeWrite, req.Mode)
	assert.Equal(t, dbOwnerUser, req.Conn.User)
	assert.Equal(t, dbOwnerPassword, req.Conn.Password)

	for _, r := range h.fake.Requests() {
		assert.NotContains(t, r.Operation, "readonly", "write mode asks for no read-only user")
	}
}

func TestQueryPostgreSQL_WriteIsRefusedWithoutTheWriteSwitch(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, false), runner)

	text := h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, "DELETE FROM t", obj{argMode: modeWrite}))

	assert.Equal(t, msgNotGrantedDatabaseWrite, text)
	assert.Empty(t, runner.calls())
}

func TestQueryPostgreSQL_WriteIsRefusedOnAReadOnlyConnection(t *testing.T) {
	t.Parallel()

	g := readAll()
	g.SetDatabase(grants.EnginePostgreSQL, true, true)

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, g, runner)

	text := h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, "DELETE FROM t", obj{argMode: modeWrite}))

	assert.Equal(t, msgNotGrantedReadOnly, text)
	assert.Empty(t, runner.calls())

	// Read mode still works on a read-only connection.
	h.ok(toolQueryPostgreSQL, sqlArgs(addonOne, selectOne, nil), nil)
	assert.Len(t, runner.calls(), 1)
}

func TestQueryDatabases_AnEngineSwitchedOffIsHidden(t *testing.T) {
	t.Parallel()

	g := writeAll()
	g.SetDatabase(grants.EngineMySQL, true, false)

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, g, runner)

	listed := h.listedTools()
	assert.Equal(t, []string{toolQueryMySQL}, listed)

	assert.Equal(t, msgNotAvailable, h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, selectOne, nil)))
	assert.Equal(t, msgNotAvailable, h.failText(toolQueryRedis, obj{argOrg: orgA, argAddon: addonRedis, argCommand: []string{"PING"}}))
	assert.Empty(t, runner.calls())
}

func TestQueryDatabases_AnAddonOfAnotherEngineIsRefused(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, false), runner)

	text := h.failText(toolQueryPostgreSQL, sqlArgs(addonRedis, selectOne, nil))

	assert.Contains(t, text, "not a PostgreSQL add-on")
	assert.Empty(t, runner.calls())
	assert.InDelta(t, 1, metricValue(t, h.reg, "clevercloud_mcp_db_refused_total", map[string]string{labelEngineName: "postgresql", "reason": "wrong_provider"}), 0)
}

func TestQueryDatabases_AnAddonOutsideTheSelectionIsRefused(t *testing.T) {
	t.Parallel()

	g := dbGrant(true, true)
	g.ResourceMode, g.Addons = grants.ModeOnly, []string{addonMySQL}

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, g, runner)

	assert.Equal(t, msgNotGrantedResource, h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, selectOne, nil)))
	assert.Empty(t, runner.calls())

	h.ok(toolQueryMySQL, sqlArgs(addonMySQL, selectOne, nil), nil)
	assert.Len(t, runner.calls(), 1)
}

func TestQueryDatabases_ReadFailsClosedWithoutAReadOnlyUser(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, true), runner,
		withFixture(databaseFixtureWithoutReadOnlyUsers()),
	)

	text := h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, selectOne, nil))

	assert.Equal(t, msgNoReadOnlyUser, text)
	assert.Empty(t, runner.calls(), "read mode must never run on the owner's credentials")
	assert.InDelta(t, 1, metricValue(t, h.reg, "clevercloud_mcp_db_refused_total", map[string]string{labelEngineName: "postgresql", "reason": "no_read_only_user"}), 0)
}

func databaseFixtureWithoutReadOnlyUsers() []clevertest.Org {
	orgs := databaseFixture()
	for i := range orgs[1].Addons {
		orgs[1].Addons[i].NoReadOnlyUsers = true
	}

	return orgs
}

func TestQueryRedis_RunsTheCommandWithoutAReadOnlyUser(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, false), runner)

	h.ok(toolQueryRedis, obj{argOrg: orgA, argAddon: addonRedis, argCommand: []string{"GET", "k"}}, nil)

	require.Len(t, runner.calls(), 1)
	req := runner.calls()[0]

	assert.Equal(t, []string{"GET", "k"}, req.Args)
	assert.Equal(t, dbOwnerPassword, req.Conn.Password)

	for _, r := range h.fake.Requests() {
		assert.NotContains(t, r.Operation, "readonly")
	}
}

func TestQueryRedis_AWriteCommandIsRefusedInReadModeBeforeAnyCredential(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, true), runner)

	before := len(h.fake.Requests())
	text := h.failText(toolQueryRedis, obj{argOrg: orgA, argAddon: addonRedis, argCommand: []string{"SET", "k", "v"}})

	assert.Contains(t, text, "not a read command")
	assert.Empty(t, runner.calls())

	for _, r := range h.fake.Requests()[before:] {
		assert.NotEqual(t, "addon_env", r.Operation, "no credential is fetched for a refused command")
	}
}

func TestQueryDatabases_ABadStatementIsRefusedBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, true), runner)

	before := len(h.fake.Requests())

	text := h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, "SELECT 1; DROP TABLE t", nil))
	assert.Contains(t, text, "one statement")

	text = h.failText(toolQueryMySQL, sqlArgs(addonMySQL, "DELETE FROM t", nil))
	assert.Contains(t, text, "read mode")

	assert.Empty(t, runner.calls())
	assert.Len(t, h.fake.Requests(), before, "nothing is sent to Clever Cloud for a refused statement")
}

func TestQueryDatabases_InputIsChecked(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, true), runner)

	for name, args := range map[string]obj{
		"bad mode":      sqlArgs(addonOne, selectOne, obj{argMode: "drop"}),
		"too many rows": sqlArgs(addonOne, selectOne, obj{"max_rows": 5000}),
		"bad addon id":  sqlArgs("../x", selectOne, nil),
		"bad org id":    {argOrg: "x y", argAddon: addonOne, argSQL: selectOne},
		"bad param":     sqlArgs(addonOne, selectOne, obj{"params": []any{[]any{1}}}),
	} {
		res := h.call(toolQueryPostgreSQL, args)
		assert.True(t, res.IsError, name)
	}

	assert.Empty(t, runner.calls())
}

func TestQueryDatabases_ParamsReachTheRunnerAsIntegers(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, false), runner)

	h.ok(toolQueryPostgreSQL, sqlArgs(addonOne, "SELECT $1, $2, $3, $4", obj{"params": []any{1, "a", true, nil}, "max_rows": 7}), nil)

	require.Len(t, runner.calls(), 1)
	assert.Equal(t, []any{int64(1), "a", true, nil}, runner.calls()[0].Params)
	assert.Equal(t, 7, runner.calls()[0].Rows)
}

func TestQueryDatabases_RunnerErrorsAreMappedWithoutLeaks(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		err  *dbquery.Error
		want string
		not  string
		// notShown is text the assistant must not see; the log may hold it (host names
		// are not secrets).
		notShown string
	}{
		"engine error": {&dbquery.Error{Kind: dbquery.KindEngine, Message: `relation "t" does not exist`, Code: "42P01"}, `PostgreSQL answered an error (code 42P01): relation "t" does not exist`, "", ""},
		"auth":         {&dbquery.Error{Kind: dbquery.KindAuth, Message: "the database refused the login", Cause: errors.New(dbOwnerPassword)}, "refused the login", dbOwnerPassword, ""},
		"unreachable":  {&dbquery.Error{Kind: dbquery.KindUnreachable, Message: "could not be reached", Cause: errors.New(dbHost)}, "could not be reached", "", dbHost},
		"timeout":      {&dbquery.Error{Kind: dbquery.KindTimeout, Message: "ran out of time"}, "ran out of time", "", ""},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			runner := &fakeRunner{err: c.err}
			h := dbHarness(t, dbGrant(true, false), runner)

			text := h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, selectOne, nil))

			assert.Contains(t, text, c.want)

			if c.not != "" {
				assert.NotContains(t, text, c.not)
				assert.NotContains(t, h.logs.String(), c.not)
			}

			if c.notShown != "" {
				assert.NotContains(t, text, c.notShown)
			}
		})
	}
}

// A failed connection is logged at ERROR with the tool, the engine, the add-on,
// a stable error_kind and the error text without any secret, and the answer
// carries the error_kind without host or credential.
func TestQueryDatabases_ConnectionFailuresLogTheirKindAndRedactedText(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		tool     string
		addon    string
		engine   string
		kind     dbquery.ErrorKind
		failKind dbquery.Kind
	}{
		{"unknown authority", toolQueryPostgreSQL, addonOne, pgName, dbquery.ErrorKindTLSUnknownAuthority, dbquery.KindUnreachable},
		{"hostname mismatch", toolQueryMySQL, addonMySQL, myName, dbquery.ErrorKindTLSHostnameMismatch, dbquery.KindUnreachable},
		{"invalid certificate", toolQueryPostgreSQL, addonOne, pgName, dbquery.ErrorKindTLSInvalidCertificate, dbquery.KindUnreachable},
		{"tls not supported", toolQueryPostgreSQL, addonOne, pgName, dbquery.ErrorKindTLSNotSupported, dbquery.KindUnreachable},
		{"dns", toolQueryMySQL, addonMySQL, myName, dbquery.ErrorKindDNS, dbquery.KindUnreachable},
		{"timeout", toolQueryPostgreSQL, addonOne, pgName, dbquery.ErrorKindTimeout, dbquery.KindTimeout},
		{"auth", toolQueryMySQL, addonMySQL, myName, dbquery.ErrorKindAuth, dbquery.KindAuth},
		{"other", toolQueryPostgreSQL, addonOne, pgName, dbquery.ErrorKindOther, dbquery.KindUnreachable},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			cause := fmt.Errorf("failed to connect to host=%s user=u password=%s: boom postgres://u:%s@%s/appdb", dbHost, dbOwnerPassword, dbOwnerPassword, dbHost)
			runner := &fakeRunner{err: &dbquery.Error{Kind: c.failKind, Message: "fixed message", ErrorKind: c.kind, Cause: cause}}
			h := dbHarness(t, dbGrant(true, true), runner)

			text := h.failText(c.tool, obj{argOrg: orgA, argAddon: c.addon, argSQL: selectOne, "mode": "write"})

			assert.Contains(t, text, "error_kind: "+string(c.kind))
			assert.NotContains(t, text, dbOwnerPassword)
			assert.NotContains(t, text, dbHost)

			lines := h.logs.lines(t, msgToolCallLog)
			require.Len(t, lines, 1, h.logs.String())

			line := lines[0]
			assert.Equal(t, "ERROR", line["level"])
			assert.Equal(t, c.tool, line["tool"])
			assert.Equal(t, c.engine, line["engine"])
			assert.Equal(t, c.addon, line["addon_id"])
			assert.Equal(t, string(c.kind), line["error_kind"])

			logged, _ := line["error_text"].(string)
			assert.Contains(t, logged, dbHost, "host names are allowed in the log")
			assert.NotContains(t, h.logs.String(), dbOwnerPassword, "a password never reaches the log")
			assert.NotContains(t, h.logs.String(), "postgres://", "a connection URI never reaches the log")
		})
	}
}

// What the database engine answers to a statement is not a connection failure:
// it stays out of the error_kind log fields.
func TestQueryDatabases_EngineAnswersAreNotLoggedAsConnectionFailures(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{err: &dbquery.Error{Kind: dbquery.KindEngine, Message: "syntax error", ErrorKind: dbquery.ErrorKindOther}}
	h := dbHarness(t, dbGrant(true, false), runner)

	_ = h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, selectOne, nil))

	for _, line := range h.logs.lines(t, msgToolCallLog) {
		assert.NotContains(t, line, "error_kind")
		assert.NotContains(t, line, "error_text")
	}
}

func TestQueryDatabases_CredentialsAndRowsNeverReachTheLogsOrTheOutput(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: dbquery.Result{
		Columns: []dbquery.Column{{Name: "secret"}}, Rows: [][]any{{"row-value-xyz"}}, RowCount: 1, Notices: []string{},
	}}
	h := dbHarness(t, dbGrant(true, true), runner, withLogLevel(slog.LevelDebug))

	res := h.call(toolQueryPostgreSQL, sqlArgs(addonOne, "SELECT 'sql-literal-abc'", nil))
	require.False(t, res.IsError)

	for _, secret := range []string{dbOwnerPassword, dbReadPassword, dbHost} {
		assert.NotContains(t, resultText(res), secret)
		assert.NotContains(t, h.logs.String(), secret)
	}

	assert.NotContains(t, h.logs.String(), "row-value-xyz", "rows are never logged, even at debug")
	assert.NotContains(t, h.logs.String(), "sql-literal-abc", "statements are never logged, even at debug")
}

func TestQueryDatabases_BusyWhenNoSlotFrees(t *testing.T) {
	t.Parallel()

	wait := &fakeWait{expire: true}
	gate := newSlotGate(1, dbSlotWait, msgDBBusy, wait.after)

	release, err := gate.acquire(context.Background())
	require.NoError(t, err)

	defer release()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, false), runner, func(c *harnessConfig) { c.deps.dbGate = gate })

	assert.Equal(t, msgDBBusy, h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, selectOne, nil)))
	assert.Empty(t, runner.calls())
	assert.Equal(t, []string{dbSlotWait.String()}, durations(wait.waits()))
	assert.InDelta(t, 1, metricValue(t, h.reg, "clevercloud_mcp_db_refused_total", map[string]string{labelEngineName: "postgresql", "reason": "busy"}), 0)
}

func durations[T interface{ String() string }](in []T) []string {
	out := make([]string, len(in))
	for i, d := range in {
		out[i] = d.String()
	}

	return out
}

func TestQueryDatabases_MetricsCountTheCall(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{result: oneRowResult()}
	h := dbHarness(t, dbGrant(true, true), runner)

	h.ok(toolQueryMySQL, sqlArgs(addonMySQL, selectOne, nil), nil)

	assert.InDelta(t, 1, metricValue(t, h.reg, "clevercloud_mcp_db_queries_total", map[string]string{labelEngineName: "mysql", "mode": "read", "result": "ok"}), 0)
}

func TestQueryDatabases_ToolsAreMarkedSensitive(t *testing.T) {
	t.Parallel()

	for _, spec := range NewServer(offlineDeps()).Specs() {
		if !strings.HasPrefix(spec.Name, "query_") || spec.Name == toolQueryMetrics {
			continue
		}

		assert.True(t, spec.SensitiveInput, spec.Name)
		assert.True(t, spec.SensitiveOutput, spec.Name)
		assert.Equal(t, Destroy, spec.Access, spec.Name)
	}
}

// listedTools returns the sorted names of the database tools the connection lists.
func (h *harness) listedTools() []string {
	h.t.Helper()

	res, err := h.session.ListTools(context.Background(), nil)
	require.NoError(h.t, err)

	var names []string

	for _, tool := range res.Tools {
		if strings.HasPrefix(tool.Name, "query_") && tool.Name != toolQueryMetrics {
			names = append(names, tool.Name)
		}
	}

	slices.Sort(names)

	return names
}

// ccHost is an add-on host of Clever Cloud, the only kind the self-signed switch applies to.
const ccHost = "abc123-postgresql.services.clever-cloud.com"

func tlsRelaxHarness(t *testing.T, mutate func(*grants.Grant), selfSigned bool, host string) (*harness, *fakeRunner) {
	t.Helper()

	runner := &fakeRunner{result: oneRowResult()}
	g := dbGrant(true, false)
	mutate(&g)

	fixture := databaseFixture(readOnlyUsers()...)
	for i := range fixture {
		for j := range fixture[i].Addons {
			env := fixture[i].Addons[j].Env
			for k := range env {
				if strings.HasSuffix(k, "_HOST") {
					env[k] = host
				}
			}
		}
	}

	return dbHarness(t, g, runner, withFixture(fixture), func(c *harnessConfig) { c.deps.Databases.AcceptSelfSigned = selfSigned }), runner
}

func TestQueryDatabases_TheSelfSignedSettingReachesTheRunnerOnlyForCleverCloudHosts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		on     bool
		host   string
		wanted bool
	}{
		{"off", false, ccHost, false},
		{"on, Clever Cloud host", true, ccHost, true},
		{"on, other host", true, dbHost, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h, runner := tlsRelaxHarness(t, func(*grants.Grant) {}, tc.on, tc.host)

			h.ok(toolQueryPostgreSQL, sqlArgs(addonOne, "SELECT 1", nil), nil)
			h.ok(toolQueryMySQL, sqlArgs(addonMySQL, "SELECT 1", nil), nil)

			require.Len(t, runner.calls(), 2)

			for _, req := range runner.calls() {
				assert.Equal(t, tc.wanted, req.AcceptSelfSigned, req.Engine)
				assert.False(t, req.AllowPlaintext, req.Engine)
			}
		})
	}
}

func TestQueryRedis_PlaintextReachesTheRunnerOnlyWithTheSettingOnACleverCloudHost(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		on     bool
		host   string
		wanted bool
	}{
		{"off", false, ccHost, false},
		{"on, Clever Cloud host", true, ccHost, true},
		{"on, other host", true, dbHost, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h, runner := tlsRelaxHarness(t, func(*grants.Grant) {}, tc.on, tc.host)

			h.ok(toolQueryRedis, obj{argOrg: orgA, argAddon: addonRedis, argCommand: []string{"PING"}}, nil)

			require.Len(t, runner.calls(), 1)
			assert.Equal(t, tc.wanted, runner.calls()[0].AllowPlaintext)
			assert.False(t, runner.calls()[0].AcceptSelfSigned)
		})
	}
}

func TestQueryDatabases_TLSRefusalsNameTheSwitchThatAllowsThem(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		tool    string
		args    obj
		kind    dbquery.ErrorKind
		want    string
		notWant string
	}{
		{toolQueryPostgreSQL, sqlArgs(addonOne, "SELECT 1", nil), dbquery.ErrorKindTLSHostnameMismatch, "DB_ACCEPT_SELF_SIGNED", "Allow plain text"},
		{toolQueryMySQL, sqlArgs(addonMySQL, "SELECT 1", nil), dbquery.ErrorKindTLSUnknownAuthority, "DB_ACCEPT_SELF_SIGNED", "Allow plain text"},
		{toolQueryRedis, obj{argOrg: orgA, argAddon: addonRedis, argCommand: []string{"PING"}}, dbquery.ErrorKindTLSNotSupported, "DB_ACCEPT_SELF_SIGNED", "Allow plain text"},
	} {
		runner := &fakeRunner{err: &dbquery.Error{Kind: dbquery.KindUnreachable, Message: "tls", ErrorKind: tc.kind}}
		h := dbHarness(t, dbGrant(true, false), runner)

		text := h.failText(tc.tool, tc.args)

		assert.Contains(t, text, tc.want, tc.tool)
		assert.NotContains(t, text, tc.notWant, tc.tool)
		assert.Contains(t, text, "error_kind: "+string(tc.kind), tc.tool)
	}
}

func TestQueryDatabases_OtherFailuresGetNoTLSHint(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{err: &dbquery.Error{Kind: dbquery.KindUnreachable, Message: "down", ErrorKind: dbquery.ErrorKindDNS}}
	h := dbHarness(t, dbGrant(true, false), runner)

	text := h.failText(toolQueryPostgreSQL, sqlArgs(addonOne, "SELECT 1", nil))

	assert.NotContains(t, text, "self-signed")
}
