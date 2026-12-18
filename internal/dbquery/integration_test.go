package dbquery

import (
	"net"
	"os"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// integrationServer describes a database server the integration tests use: the
// environment variable naming it (host:port), the engine and the SQL that builds
// its fixture. Both servers hold database appdb with table t (read by the tests),
// table w (written by the write tests), owner_u (password ownerpw, may write)
// and ro_u (password ropw, SELECT only).
type integrationServer struct {
	addrVar string
	engine  grants.Engine
	fixture string
}

// integrationRequest builds a Request against the server, or skips the test when
// the server is not named.
func integrationRequest(t *testing.T, srv integrationServer, mode Mode, user, password, query string, params ...any) Request {
	t.Helper()

	addr := os.Getenv(srv.addrVar)
	if addr == "" {
		t.Skipf("%s is not set (fixture: %s)", srv.addrVar, strings.TrimSpace(srv.fixture))
	}

	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}

	lim := DefaultLimits()
	lim.RequireTLS = false

	return Request{
		Engine: srv.engine,
		Mode:   mode,
		Conn:   Conn{Host: host, Port: port, User: user, Password: password, Database: "appdb"},
		Query:  query,
		Params: params,
		Limits: lim,
	}
}
