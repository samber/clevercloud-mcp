package dbquery

import (
	"crypto/tls"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// allowLocalhostSuffix lets the tests treat localhost as a Clever Cloud add-on host,
// the only kind of host the self-signed switch ever applies to. Tests that call it
// must not run in parallel: it replaces a package variable.
// localhostName is the host of the fake servers.
const localhostName = "localhost"

func allowLocalhostSuffix(t *testing.T) {
	t.Helper()

	saved := selfSignedHostAllowed
	selfSignedHostAllowed = func(host string) bool { return host == localhostName }

	t.Cleanup(func() { selfSignedHostAllowed = saved })
}

func relaxCases() []struct {
	name   string
	engine grants.Engine
	shape  func(*testing.T) certShape
	server func(*testing.T, *tls.Config) string
} {
	return []struct {
		name   string
		engine grants.Engine
		shape  func(*testing.T) certShape
		server func(*testing.T, *tls.Config) string
	}{
		{"postgresql self-signed", grants.EnginePostgreSQL, func(t *testing.T) certShape {
			t.Helper()

			return selfSignedNoSAN(t, "other-addon-postgresql.example")
		}, postgresTLSServer},
		{"mysql private CA", grants.EngineMySQL, privateCAChainNoSAN, mysqlTLSServer},
	}
}

func relaxRequest(engine grants.Engine, port string, accept bool) Request {
	return Request{
		Engine: engine, Mode: ModeRead, Query: probeQuery, Limits: DefaultLimits(), AcceptSelfSigned: accept,
		Conn: Conn{Host: localhostName, Port: port, User: "u", Password: "pw", Database: "d"},
	}
}

// With the switch on and a Clever Cloud host, the TLS negotiation completes against
// the certificates the add-ons serve: the connection ends after it (the fake server
// stops talking), which is not a certificate refusal.
func TestRun_AcceptSelfSignedCompletesTheNegotiation(t *testing.T) { //nolint:paralleltest // replaces a package variable.
	allowLocalhostSuffix(t)

	for _, c := range relaxCases() { //nolint:paralleltest // replaces a package variable.
		t.Run(c.name, func(t *testing.T) {
			port := c.server(t, c.shape(t).tlsConfig())

			_, err := Default{}.Run(t.Context(), relaxRequest(c.engine, port, true))

			e := asError(t, err)
			refusals := []ErrorKind{ErrorKindTLSUnknownAuthority, ErrorKindTLSHostnameMismatch, ErrorKindTLSInvalidCertificate, ErrorKindTLSNotSupported}
			assert.False(t, slices.Contains(refusals, e.ErrorKind), "error_kind = %q (%v)", e.ErrorKind, e.Cause)
		})
	}
}

// The switch off, the same server is refused as before.
func TestRun_SelfSignedStaysRefusedWithoutTheSwitch(t *testing.T) { //nolint:paralleltest // replaces a package variable.
	allowLocalhostSuffix(t)

	for _, c := range relaxCases() { //nolint:paralleltest // replaces a package variable.
		t.Run(c.name, func(t *testing.T) {
			port := c.server(t, c.shape(t).tlsConfig())

			_, err := Default{}.Run(t.Context(), relaxRequest(c.engine, port, false))

			e := asError(t, err)
			assert.Equal(t, ErrorKindTLSHostnameMismatch, e.ErrorKind)
		})
	}
}

// The switch is for Clever Cloud hosts only: any other host is refused before a
// connection is made, whatever the switch says.
func TestRun_AcceptSelfSignedIsRefusedForOtherHosts(t *testing.T) {
	t.Parallel()

	for _, host := range []string{localhostName, "db.example.com", "evil.services.clever-cloud.com.example.com", "services.clever-cloud.com"} {
		for _, engine := range []grants.Engine{grants.EnginePostgreSQL, grants.EngineMySQL} {
			req := relaxRequest(engine, "5432", true)
			req.Conn.Host = host

			_, err := Default{}.Run(t.Context(), req)

			e := asError(t, err)
			assert.Equal(t, KindInvalid, e.Kind, "%s %s", engine, host)
		}
	}
}

func TestSelfSignedHost(t *testing.T) {
	t.Parallel()

	assert.True(t, SelfSignedHost("bdmk-postgresql.services.clever-cloud.com"))
	assert.True(t, SelfSignedHost("BIW1-mysql.Services.Clever-Cloud.com"))
	assert.False(t, SelfSignedHost("services.clever-cloud.com"))
	assert.False(t, SelfSignedHost("x.services.clever-cloud.com.evil.test"))
	assert.False(t, SelfSignedHost("xservices.clever-cloud.com"))
	assert.False(t, SelfSignedHost(""))
}

func TestValidate_AcceptSelfSignedIsSQLOnly(t *testing.T) {
	t.Parallel()

	err := Validate(Request{Engine: grants.EngineRedis, Mode: ModeRead, Args: []string{"PING"}, AcceptSelfSigned: true})
	require.Error(t, err)
	assert.Equal(t, KindInvalid, asError(t, err).Kind)
}
