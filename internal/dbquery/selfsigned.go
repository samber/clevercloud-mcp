package dbquery

import (
	"strings"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// selfSignedHostSuffix is the domain of the Clever Cloud add-on hosts. The
// self-signed switch applies to a host under it and to no other host.
const selfSignedHostSuffix = ".services.clever-cloud.com"

// SelfSignedHost reports whether host is an add-on host of Clever Cloud, the only
// kind of host whose certificate the self-signed switch stops verifying. The suffix
// is matched on a label boundary and the bare domain does not count.
func SelfSignedHost(host string) bool {
	h := strings.ToLower(host)

	return len(h) > len(selfSignedHostSuffix) && strings.HasSuffix(h, selfSignedHostSuffix)
}

// selfSignedHostAllowed is SelfSignedHost; tests replace it to reach a local server.
var selfSignedHostAllowed = SelfSignedHost

const (
	msgPlaintextRedisOnly = "plain text is only available for Redis add-ons"
	msgSelfSignedSQLOnly  = "accepting a self-signed certificate only applies to PostgreSQL and MySQL add-ons"
	msgSelfSignedHost     = "accepting a self-signed certificate only applies to Clever Cloud add-on hosts"
	msgPlaintextHost      = "plain text only applies to Clever Cloud add-on hosts"

	// noticePlaintext warns, in every answer, that the traffic of the call was not encrypted.
	noticePlaintext = "This Redis add-on does not offer TLS: the command, the password and the answer crossed the network in plain text."
	// noticeSelfSigned warns, in every answer, that the server's identity was not checked.
	noticeSelfSigned = "The TLS connection is encrypted but the add-on's certificate was not verified (self-signed certificates are accepted for this connection): the server's identity is not checked."
)

// plaintextRedis reports whether the call reaches Redis without TLS: the connection
// opted in and the add-on's own settings do not ask for TLS.
func plaintextRedis(req Request) bool {
	return req.Engine == grants.EngineRedis && req.AllowPlaintext && !req.Conn.TLSOffered
}

// relaxNotices lists the warnings of a call that ran with a relaxed TLS rule.
func relaxNotices(req Request) []string {
	switch {
	case plaintextRedis(req):
		return []string{noticePlaintext}
	case req.AcceptSelfSigned:
		return []string{noticeSelfSigned}
	default:
		return nil
	}
}
