package dbquery

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Environment variable names an add-on exposes. GUESS: built from Clever Cloud's
// documentation, to check on a real account (see CLAUDE.md, GUESS list).
const (
	envPostgresPrefix = "POSTGRESQL_ADDON_"
	envMySQLPrefix    = "MYSQL_ADDON_"

	envSuffixHost     = "HOST"
	envSuffixPort     = "PORT"
	envSuffixUser     = "USER"
	envSuffixPassword = "PASSWORD"
	envSuffixDB       = "DB"
	envSuffixURI      = "URI"

	envRedisHost     = "REDIS_HOST"
	envRedisPort     = "REDIS_PORT"
	envRedisPassword = "REDIS_PASSWORD"
	envRedisURL      = "REDIS_URL"

	// redisURLSchemeTLS is the scheme of a Redis URL that asks for TLS.
	redisURLSchemeTLS = "rediss"
	// redisDefaultPort and the other ports apply when the add-on gives a host only.
	redisDefaultPort    = "6379"
	postgresDefaultPort = "5432"
	mysqlDefaultPort    = "3306"
)

// Target builds the connection settings of an add-on from its environment values.
// Missing pieces fall back to the add-on's URI when it has one. The returned
// Conn carries the add-on owner's credentials: callers replace User and Password
// with a read-only user for a read.
//
// Errors never quote a value.
func Target(engine grants.Engine, env map[string]string) (Conn, error) {
	switch engine {
	case grants.EnginePostgreSQL:
		return sqlTarget(env, envPostgresPrefix, postgresDefaultPort)
	case grants.EngineMySQL:
		return sqlTarget(env, envMySQLPrefix, mysqlDefaultPort)
	case grants.EngineRedis:
		return redisTarget(env)
	default:
		return Conn{}, invalid("unknown database engine")
	}
}

func sqlTarget(env map[string]string, prefix, defaultPort string) (Conn, error) {
	c := Conn{
		Host:     env[prefix+envSuffixHost],
		Port:     env[prefix+envSuffixPort],
		User:     env[prefix+envSuffixUser],
		Password: env[prefix+envSuffixPassword],
		Database: env[prefix+envSuffixDB],
	}

	if uri := env[prefix+envSuffixURI]; uri != "" {
		fillFromURL(&c, uri)
	}

	if c.Port == "" {
		c.Port = defaultPort
	}

	if c.Host == "" || c.User == "" || c.Password == "" {
		return Conn{}, invalid("the add-on's connection settings are incomplete")
	}

	return c, nil
}

func redisTarget(env map[string]string) (Conn, error) {
	c := Conn{
		Host:     env[envRedisHost],
		Port:     env[envRedisPort],
		Password: env[envRedisPassword],
	}

	if u := env[envRedisURL]; u != "" {
		fillFromURL(&c, u)
	}

	c.TLSOffered = RedisURLWantsTLS(env)

	if c.Port == "" {
		c.Port = redisDefaultPort
	}

	if c.Host == "" {
		return Conn{}, invalid("the add-on's connection settings are incomplete")
	}

	return c, nil
}

// fillFromURL fills the empty fields of c from a connection URI. A URI that does
// not parse changes nothing.
func fillFromURL(c *Conn, raw string) {
	u, err := url.Parse(raw)
	if err != nil {
		return
	}

	if c.Host == "" {
		c.Host = u.Hostname()
	}

	if c.Port == "" {
		c.Port = u.Port()
	}

	if c.User == "" {
		c.User = u.User.Username()
	}

	if pw, ok := u.User.Password(); ok && c.Password == "" {
		c.Password = pw
	}

	if db := strings.TrimPrefix(u.Path, "/"); db != "" && c.Database == "" {
		if n, err := strconv.Atoi(db); err == nil && u.Scheme != "" && strings.HasPrefix(u.Scheme, "redis") {
			c.DB = n
		} else {
			c.Database = db
		}
	}
}

// WithUser returns c with the given user and password: the read-only user a
// read runs as.
func (c Conn) WithUser(user, password string) Conn {
	c.User, c.Password = user, password

	return c
}

// RedisURLWantsTLS reports whether the add-on's Redis URL asks for TLS.
func RedisURLWantsTLS(env map[string]string) bool {
	u, err := url.Parse(env[envRedisURL])

	return err == nil && u.Scheme == redisURLSchemeTLS
}
