package main

import (
	"net/http/httptest"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/mcpauth/conformance"
)

// TestConformanceWiring runs the shared authorization suite against the server
// as serve wires it: the same mux, authorization server, MCP endpoint and
// selection route, with the fake Clever Cloud behind the app's client. The
// suite brings its own upstream, which signs every browser in at once: the
// Clever Cloud sign-in ends on a selection page the suite's browser has no
// form for, and TestEndToEnd_SignInSelectCallTool drives that part.
func TestConformanceWiring(t *testing.T) {
	t.Parallel()

	conformance.Run(t, func(t *testing.T, up mcpauth.Upstream, opts mcpauth.Config) *httptest.Server {
		t.Helper()

		return newTestApp(t, appOptions{auth: opts, upstream: up}).srv
	})
}
