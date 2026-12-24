package dbquery

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// certShape names a certificate the way a Clever Cloud database presents it, built
// locally: the live servers are out of reach of the tests.
type certShape struct {
	name string
	// serve is the certificate chain the server sends, leaf first, and its key.
	chain [][]byte
	key   *ecdsa.PrivateKey
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()

	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	return k
}

func mustSign(t *testing.T, tmpl, parent *x509.Certificate, pub *ecdsa.PublicKey, signer *ecdsa.PrivateKey) []byte {
	t.Helper()

	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, pub, signer)
	if err != nil {
		t.Fatal(err)
	}

	return der
}

func template(cn string, ca bool, notBefore, notAfter time.Time, dns ...string) *x509.Certificate {
	t := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: notBefore, NotAfter: notAfter, DNSNames: dns,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ca {
		t.IsCA, t.BasicConstraintsValid, t.KeyUsage = true, true, x509.KeyUsageCertSign|x509.KeyUsageDigitalSignature
	}

	return t
}

// selfSignedNoSAN is the PostgreSQL shape observed on a DEV add-on: one self-signed
// certificate, subject equal to issuer, a common name and no subject alternative name.
func selfSignedNoSAN(t *testing.T, cn string) certShape {
	t.Helper()

	k := newKey(t)
	tmpl := template(cn, false, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))

	return certShape{name: "self-signed, no SAN", chain: [][]byte{mustSign(t, tmpl, tmpl, &k.PublicKey, k)}, key: k}
}

// privateCAChainNoSAN is the MySQL shape observed: a leaf from the server's own
// auto-generated CA, which is sent in the chain, and no SAN.
func privateCAChainNoSAN(t *testing.T) certShape {
	t.Helper()

	caKey, leafKey := newKey(t), newKey(t)
	caTmpl := template("MySQL_Server_Auto_Generated_CA_Certificate", true, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	caDER := mustSign(t, caTmpl, caTmpl, &caKey.PublicKey, caKey)

	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	leafTmpl := template("MySQL_Server_Auto_Generated_Server_Certificate", false, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))

	return certShape{name: "private CA chain, no SAN", chain: [][]byte{mustSign(t, leafTmpl, caCert, &leafKey.PublicKey, caKey), caDER}, key: leafKey}
}

func (c certShape) tlsConfig() *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: c.chain, PrivateKey: c.key}}, MinVersion: tls.VersionTLS12}
}

// serveOnce runs handler on every connection of a local listener and returns the
// port; the listener ends with the test.
func serveOnce(t *testing.T, handler func(net.Conn)) string {
	t.Helper()

	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = l.Close() })

	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = c.Close() }()

				handler(c)
			}()
		}
	}()

	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	return port
}

// postgresTLSServer answers the SSL request with "S" and negotiates TLS, as a
// PostgreSQL server does, then ends the connection.
func postgresTLSServer(t *testing.T, cfg *tls.Config) string {
	t.Helper()

	return serveOnce(t, func(c net.Conn) {
		var req [8]byte
		if _, err := io.ReadFull(c, req[:]); err != nil {
			return
		}

		if _, err := c.Write([]byte{'S'}); err != nil {
			return
		}

		_ = tls.Server(c, cfg).HandshakeContext(t.Context())
	})
}

// mysqlTLSServer sends a protocol 10 greeting that offers SSL, reads the SSL
// request and negotiates TLS, then ends the connection.
func mysqlTLSServer(t *testing.T, cfg *tls.Config) string {
	t.Helper()

	const (
		capProtocol41 = 0x0200
		capSSL        = 0x0800
		capSecureConn = 0x8000
		capPluginAuth = 0x00080000
	)

	greeting := func() []byte {
		p := []byte{10}
		p = append(p, "8.0.22\x00"...)
		p = append(p, 1, 0, 0, 0)
		p = append(p, "12345678"...)
		p = append(p, 0)
		caps := make([]byte, 4)
		binary.LittleEndian.PutUint32(caps, capProtocol41|capSSL|capSecureConn|capPluginAuth)

		// Capabilities come in two halves, around the character set and the status.
		p = append(p, caps[:2]...)
		p = append(p, 45, 2, 0)
		p = append(p, caps[2:]...)
		p = append(p, 21)
		p = append(p, make([]byte, 10)...)
		p = append(p, "123456789012\x00"...)
		p = append(p, "mysql_native_password\x00"...)

		size := len(p)

		return append([]byte{byte(size & 0xff), byte(size >> 8 & 0xff), byte(size >> 16 & 0xff), 0}, p...)
	}()

	return serveOnce(t, func(c net.Conn) {
		if _, err := c.Write(greeting); err != nil {
			return
		}

		var hdr [4]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return
		}

		body := make([]byte, int(hdr[0])|int(hdr[1])<<8|int(hdr[2])<<16)
		if _, err := io.ReadFull(c, body); err != nil {
			return
		}

		_ = tls.Server(c, cfg).HandshakeContext(t.Context())
	})
}

// What this server's own TLS settings (system roots, ServerName = the add-on host,
// verification on) make of the certificates the Clever Cloud PostgreSQL and MySQL
// servers present. The connection must be refused, with a TLS error kind and not
// the generic one, and nothing may be trusted because the server sent it.
func TestRun_RefusesTheCertificatesCleverCloudServes(t *testing.T) {
	t.Parallel()

	cases := []struct {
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

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			port := c.server(t, c.shape(t).tlsConfig())

			req := Request{
				Engine: c.engine, Mode: ModeRead, Query: probeQuery, Limits: DefaultLimits(),
				Conn: Conn{Host: localhostName, Port: port, User: "u", Password: "pw", Database: "d"},
			}

			_, err := Default{}.Run(t.Context(), req)

			e := asError(t, err)
			t.Logf("kind=%s error_kind=%s cause=%T", e.Kind, e.ErrorKind, e.Cause)

			refusals := []ErrorKind{ErrorKindTLSUnknownAuthority, ErrorKindTLSHostnameMismatch, ErrorKindTLSInvalidCertificate}
			if !slices.Contains(refusals, e.ErrorKind) {
				t.Fatalf("error_kind = %q (%v), want a certificate refusal", e.ErrorKind, e.Cause)
			}
		})
	}
}
