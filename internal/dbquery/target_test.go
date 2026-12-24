package dbquery

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

func TestTargetPostgreSQLFromParts(t *testing.T) {
	t.Parallel()

	c, err := Target(grants.EnginePostgreSQL, map[string]string{
		"POSTGRESQL_ADDON_HOST": "h", "POSTGRESQL_ADDON_PORT": "5433", "POSTGRESQL_ADDON_USER": "u",
		"POSTGRESQL_ADDON_PASSWORD": "p", "POSTGRESQL_ADDON_DB": "d",
	})

	require.NoError(t, err)
	assert.Equal(t, "h", c.Host)
	assert.Equal(t, "5433", c.Port)
	assert.Equal(t, "u", c.User)
	assert.Equal(t, "p", c.Password)
	assert.Equal(t, "d", c.Database)
}

func TestTargetMySQLFromTheURI(t *testing.T) {
	t.Parallel()

	uri := (&url.URL{Scheme: "mysql", User: url.UserPassword("u", "p@ss"), Host: "db.example:3307", Path: "/app"}).String()

	c, err := Target(grants.EngineMySQL, map[string]string{"MYSQL_ADDON_URI": uri})

	require.NoError(t, err)
	assert.Equal(t, "db.example", c.Host)
	assert.Equal(t, "3307", c.Port)
	assert.Equal(t, "u", c.User)
	assert.Equal(t, "p@ss", c.Password)
	assert.Equal(t, "app", c.Database)
}

func TestTargetDefaultPort(t *testing.T) {
	t.Parallel()

	c, err := Target(grants.EngineMySQL, map[string]string{"MYSQL_ADDON_HOST": "h", "MYSQL_ADDON_USER": "u", "MYSQL_ADDON_PASSWORD": "p"})

	require.NoError(t, err)
	assert.Equal(t, "3306", c.Port)
}

func TestTargetRedisFromTheURLWithADatabaseIndex(t *testing.T) {
	t.Parallel()

	c, err := Target(grants.EngineRedis, map[string]string{"REDIS_URL": (&url.URL{Scheme: "rediss", User: url.UserPassword("", "pw"), Host: "r.example:6380", Path: "/3"}).String()})

	require.NoError(t, err)
	assert.Equal(t, "r.example", c.Host)
	assert.Equal(t, "6380", c.Port)
	assert.Equal(t, "pw", c.Password)
	assert.Equal(t, 3, c.DB)
}

func TestTargetIncompleteSettingsAreRefusedWithoutQuotingAValue(t *testing.T) {
	t.Parallel()

	_, err := Target(grants.EnginePostgreSQL, map[string]string{"POSTGRESQL_ADDON_HOST": "secret-host"})

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret-host")
}

func TestConnPrintsRedacted(t *testing.T) {
	t.Parallel()

	c := Conn{Host: "secret-host", User: "secret-user", Password: "secret-pass"}

	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		if out := fmt.Sprintf(f, c); strings.Contains(out, "secret") {
			t.Errorf("%s printed %q", f, out)
		}
	}
}

func TestWithUserKeepsTheTarget(t *testing.T) {
	t.Parallel()

	c := Conn{Host: "h", Port: "1", User: "owner", Password: "o", Database: "d"}.WithUser("ro", "r")
	if c.User != "ro" || c.Password != "r" || c.Host != "h" || c.Database != "d" {
		t.Fatalf("c = %+v", c)
	}
}

func TestRedisURLWantsTLS(t *testing.T) {
	t.Parallel()

	if !RedisURLWantsTLS(map[string]string{envRedisURL: "rediss://h:1"}) {
		t.Fatal("rediss must want TLS")
	}

	if RedisURLWantsTLS(map[string]string{envRedisURL: "redis://h:1"}) {
		t.Fatal("redis must not")
	}
}

func TestTargetRedisRemembersWhetherTheAddonAsksForTLS(t *testing.T) {
	t.Parallel()

	plain, err := Target(grants.EngineRedis, map[string]string{"REDIS_HOST": "h", "REDIS_PORT": "1", "REDIS_URL": "redis://:pw@h:1"})
	require.NoError(t, err)
	assert.False(t, plain.TLSOffered)

	noURL, err := Target(grants.EngineRedis, map[string]string{"REDIS_HOST": "h", "REDIS_PORT": "1"})
	require.NoError(t, err)
	assert.False(t, noURL.TLSOffered)

	secure, err := Target(grants.EngineRedis, map[string]string{"REDIS_HOST": "h", "REDIS_PORT": "1", "REDIS_URL": "rediss://:pw@h:1"})
	require.NoError(t, err)
	assert.True(t, secure.TLSOffered)
}
