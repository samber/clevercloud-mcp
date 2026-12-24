package dbquery

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// plaintextRequest is a PING on a plain-text Redis with TLS required, as in
// production: only AllowPlaintext and the add-on's own TLS offer decide.
func plaintextRequest(t *testing.T, allow, tlsOffered bool) Request {
	t.Helper()

	req := redisRequest(t, seededRedis(t), ModeRead, "PING")
	req.Limits = DefaultLimits()
	req.Limits.TLSHandshakeTimeout = 300 * time.Millisecond // 300 ms: a plain-text server fails the handshake at once.
	req.AllowPlaintext = allow
	req.Conn.TLSOffered = tlsOffered

	return req
}

// allowAnyHost lets the tests reach the fake server, which is not a Clever Cloud add-on
// host. Tests that call it must not run in parallel: it replaces a package variable.
func allowAnyHost(t *testing.T) {
	t.Helper()

	saved := selfSignedHostAllowed
	selfSignedHostAllowed = func(string) bool { return true }

	t.Cleanup(func() { selfSignedHostAllowed = saved })
}

func TestRedisPlaintext_AllowedOnlyWhenAskedAndTLSNotOffered(t *testing.T) { //nolint:paralleltest // replaces a package variable.
	allowAnyHost(t)

	res, err := Default{}.Run(context.Background(), plaintextRequest(t, true, false))
	require.NoError(t, err)
	require.Len(t, res.Notices, 1)
	assert.Contains(t, res.Notices[0], "plain text")
	assert.Equal(t, [][]any{{"PONG"}}, res.Rows)
}

func TestRedisPlaintext_RefusedByDefault(t *testing.T) {
	t.Parallel()

	_, err := Default{}.Run(context.Background(), plaintextRequest(t, false, false))
	require.Error(t, err)

	var dbErr *Error

	require.ErrorAs(t, err, &dbErr)
	assert.Equal(t, KindUnreachable, dbErr.Kind)
}

func TestRedisPlaintext_NeverWhenTheAddonOffersTLS(t *testing.T) { //nolint:paralleltest // replaces a package variable.
	allowAnyHost(t)

	// The switch is on, but the add-on's URL asks for TLS: TLS is verified, so the
	// plain-text server is refused instead of being talked to.
	_, err := Default{}.Run(context.Background(), plaintextRequest(t, true, true))
	require.Error(t, err)
}

func TestValidate_PlaintextIsRedisOnly(t *testing.T) {
	t.Parallel()

	for _, e := range []grants.Engine{grants.EnginePostgreSQL, grants.EngineMySQL} {
		req := Request{Engine: e, Mode: ModeRead, Query: "SELECT 1", AllowPlaintext: true}
		err := Validate(req)

		var dbErr *Error

		require.ErrorAs(t, err, &dbErr, e)
		assert.Equal(t, KindInvalid, dbErr.Kind, e)
	}
}

func TestRedisPlaintext_IsRefusedForOtherHosts(t *testing.T) {
	t.Parallel()

	// 127.0.0.1 is not a Clever Cloud add-on host, and the host check is the
	// production one here: the call is refused before any connection.
	_, err := Default{}.Run(context.Background(), plaintextRequest(t, true, false))
	require.Error(t, err)

	var dbErr *Error

	require.ErrorAs(t, err, &dbErr)
	assert.Equal(t, KindInvalid, dbErr.Kind)
}
