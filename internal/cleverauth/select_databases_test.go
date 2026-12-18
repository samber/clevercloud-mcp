package cleverauth_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mcpauth/conformance"
)

const (
	dbPostgres = "db_postgresql"
	dbMySQL    = "db_mysql"
	dbRedis    = "db_redis"
	levelRead  = "read"
	levelWrite = "write"
)

// withDatabases adds the database radios to a form after the access choice.
func withDatabases(access string, levels map[string]string) func(url.Values) {
	return func(form url.Values) {
		choice{access: access, orgMode: modeAll, resourceMode: modeAll, metrics: true}.apply(form)

		for field, lvl := range levels {
			form.Set(field, lvl)
		}
	}
}

func TestSelectionPage_DatabasesDefaultToNone(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	body := e.selectionPage(b, clientA).Body

	for _, field := range []string{dbPostgres, dbMySQL, dbRedis} {
		assert.True(t, isChecked(body, field, "none"), "%s none is checked by default", field)
		assert.False(t, isChecked(body, field, levelRead), "%s read is not checked by default", field)
		assert.False(t, isChecked(body, field, levelWrite), "%s write is not checked by default", field)
	}

	assert.Contains(t, strings.ToLower(body), "databases")
	assert.Contains(t, body, "cannot be undone")
}

func TestSelection_DatabaseLevelsAreSaved(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, withDatabases(accessWrite, map[string]string{
		dbPostgres: levelWrite, dbMySQL: levelRead, dbRedis: "none",
	})))

	g := e.grant(clientA)
	assert.True(t, g.PostgresRead)
	assert.True(t, g.PostgresWrite)
	assert.True(t, g.MySQLRead)
	assert.False(t, g.MySQLWrite)
	assert.False(t, g.RedisRead)
	assert.False(t, g.RedisWrite)

	assert.InDelta(t, 1, switchCount(t, e, "postgresql_write"), 0)
	assert.InDelta(t, 1, switchCount(t, e, "postgresql_read"), 0)
	assert.InDelta(t, 1, switchCount(t, e, "mysql_read"), 0)
	assert.InDelta(t, 0, switchCount(t, e, "redis_read"), 0)
}

func TestSelection_DatabaseWriteIsLoweredOnReadOnlyAccess(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, withDatabases(accessRead, map[string]string{dbRedis: levelWrite})))

	g := e.grant(clientA)
	assert.True(t, g.RedisRead, "the write level falls back to read")
	assert.False(t, g.RedisWrite, "a read-only connection never stores a database write switch")
}

func TestSelection_DatabasesOffByDefault(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, choice{access: accessWrite, orgMode: modeAll, resourceMode: modeAll}.mutate()))

	g := e.grant(clientA)

	for _, eng := range grants.Engines {
		read, write := g.DatabaseSwitches(eng)
		assert.False(t, read, eng)
		assert.False(t, write, eng)
	}
}

func TestSelection_UnknownDatabaseLevelIsRefused(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	a := e.submitted(clientA, withDatabases(accessWrite, map[string]string{dbMySQL: "admin"}))

	require.NotNil(t, a)
	assert.Nil(t, a.Location(), "no redirect with a code")

	_, err := e.st.GrantFor(t.Context(), e.user().ID, clientA)
	assert.Error(t, err, "nothing is saved")
}

func TestSelection_DatabaseChoiceSurvivesARefusedSelection(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)

	a := e.submit(b, e.selectionPage(b, clientA), func(form url.Values) {
		choice{access: accessWrite, orgMode: modeOnly, resourceMode: modeAll}.apply(form)
		form.Set(dbPostgres, levelWrite)
		form.Set(dbRedis, levelRead)
	})

	assert.True(t, isChecked(a.Body, dbPostgres, levelWrite))
	assert.True(t, isChecked(a.Body, dbRedis, levelRead))
	assert.True(t, isChecked(a.Body, dbMySQL, "none"))
}

// switchCount reads grant_switches_total for one switch value.
func switchCount(t *testing.T, e *env, name string) float64 {
	t.Helper()

	return counterValue(t, e.reg, "grant_switches_total", map[string]string{"switch": name})
}
