package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mcpauth/conformance"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	// toolRedeploy and toolMetrics are the tools a read-only connection must not
	// see (the first) and one with metrics on sees (the second).
	toolRedeploy      = "redeploy_applications"
	toolMetrics       = "query_metrics"
	toolListApps      = "list_applications"
	toolGetApp        = "get_application"
	argOrganisationID = "organisation_id"
	argApplicationID  = "application_id"
	// notGrantedText is the refusal of a resource outside the selection.
	notGrantedText = "not part of what this connection may access"
)

// TestEndToEnd_SignInSelectCallTool drives a real client through the server:
// authorization request, consent, the fake Clever Cloud console, the selection
// page (one organisation, one application, read-only, metrics on), the code,
// the token, then MCP initialize, tools/list and tools/call.
func TestEndToEnd_SignInSelectCallTool(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, appOptions{auth: servedAuthConfig(t, nil)})
	clientID := registerClient(t, a.srv.URL)
	token := connect(t, a, clientID, onlyAPI)

	cs := session(t, a.srv.URL+"/mcp", token)

	names := toolNames(t, cs)
	if !slices.Contains(names, toolListApps) || !slices.Contains(names, toolMetrics) {
		t.Errorf("tools = %v, want the read tools and the metrics tool", names)
	}

	if slices.Contains(names, toolRedeploy) {
		t.Errorf("tools = %v: a read-only connection lists %s", names, toolRedeploy)
	}

	res := call(t, cs, toolListApps, map[string]any{argOrganisationID: orgAcme})
	if res.IsError {
		t.Fatalf("%s: %s", toolListApps, toolText(res))
	}

	text := toolText(res)
	if !strings.Contains(text, nameAPI) || strings.Contains(text, nameWeb) || strings.Contains(text, appWeb) {
		t.Errorf("%s = %s, want only the selected application", toolListApps, text)
	}

	denied := call(t, cs, toolGetApp, map[string]any{argOrganisationID: orgAcme, argApplicationID: appWeb})
	if !denied.IsError || !strings.Contains(toolText(denied), notGrantedText) {
		t.Errorf("%s of a non-selected application = %q (error %t), want the not-granted refusal",
			toolGetApp, toolText(denied), denied.IsError)
	}

	// The organisation outside the selection is refused the same way.
	other := call(t, cs, toolListApps, map[string]any{argOrganisationID: orgPersonal})
	if !other.IsError {
		t.Errorf("%s of a non-selected organisation = %q, want a refusal", toolListApps, toolText(other))
	}
}

// TestEndToEnd_SecondClientGetsItsOwnSelection: the grant belongs to the pair of
// a user and a client, so a second client of the same user goes through the
// selection page again and reaches only what it was given.
func TestEndToEnd_SecondClientGetsItsOwnSelection(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, appOptions{auth: servedAuthConfig(t, nil)})

	clientA, clientB := registerClient(t, a.srv.URL), registerClient(t, a.srv.URL)
	tokenA := connect(t, a, clientA, onlyAPI)
	tokenB := connect(t, a, clientB, onlyWeb)

	user, err := a.st.UserByCleverID(context.Background(), testCleverUser)
	if err != nil {
		t.Fatalf("signed-in user not stored: %v", err)
	}

	for client, want := range map[string]string{clientA: appAPI, clientB: appWeb} {
		g, err := a.st.GrantFor(context.Background(), user.ID, client)
		if err != nil {
			t.Fatalf("GrantFor %s: %v", client, err)
		}

		if !slices.Equal(g.Apps, []string{want}) || g.Access != grants.AccessRead {
			t.Errorf("grant of %s = %+v, want read-only on %s", client, g, want)
		}
	}

	for token, want := range map[string][2]string{tokenA: {nameAPI, nameWeb}, tokenB: {nameWeb, nameAPI}} {
		res := call(t, session(t, a.srv.URL+"/mcp", token), toolListApps, map[string]any{argOrganisationID: orgAcme})
		text := toolText(res)

		if !strings.Contains(text, want[0]) || strings.Contains(text, want[1]) {
			t.Errorf("a client given %s sees %s", want[0], text)
		}
	}
}

// TestEndToEnd_SelectionRouteNeedsTheSignInBinding: the selection route exists,
// answers POST only, and refuses a form that does not carry the sign-in's
// browser binding, so a code is never issued to a request that did not
// start the sign-in.
func TestEndToEnd_SelectionRouteNeedsTheSignInBinding(t *testing.T) {
	t.Parallel()

	a := newTestApp(t, appOptions{auth: servedAuthConfig(t, nil)})

	get, err := http.NewRequestWithContext(t.Context(), http.MethodGet, a.srv.URL+selectPath, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	resp, err := http.DefaultClient.Do(get)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET %s = %d, want 405: the route exists for POST only", selectPath, resp.StatusCode)
	}

	post, err := http.NewRequestWithContext(t.Context(), http.MethodPost, a.srv.URL+selectPath, strings.NewReader("pending=x&session=y"))
	if err != nil {
		t.Fatalf("request: %v", err)
	}

	post.Header.Set("Content-Type", tokenForm)

	resp, err = plain.Do(post)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if loc := resp.Header.Get("Location"); strings.HasPrefix(loc, testClientRedirect) {
		t.Errorf("a form without a sign-in was sent back to the client: %s", loc)
	}

	if _, err := a.st.UserByCleverID(context.Background(), testCleverUser); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("user lookup after a stray form: err = %v, want ErrNotFound", err)
	}
}

// TestEndToEnd_NoCredentialInLogsOrMetrics: a whole sign-in and a tool call
// leave neither the OAuth consumer's secret, nor the user's Clever Cloud token
// or secret, nor the MCP access token, in any log record (debug included) or
// metric.
func TestEndToEnd_NoCredentialInLogsOrMetrics(t *testing.T) {
	t.Parallel()

	logs := conformance.NewLogRecorder()
	a := newTestApp(t, appOptions{auth: servedAuthConfig(t, logs.Logger())})
	token := connect(t, a, registerClient(t, a.srv.URL), onlyAPI)

	if res := call(t, session(t, a.srv.URL+"/mcp", token), toolListApps, map[string]any{argOrganisationID: orgAcme}); res.IsError {
		t.Fatalf("%s: %s", toolListApps, toolText(res))
	}

	user, err := a.st.UserByCleverID(context.Background(), testCleverUser)
	if err != nil {
		t.Fatalf("signed-in user not stored: %v", err)
	}

	stored, err := a.st.CleverToken(context.Background(), user.ID)
	if err != nil {
		t.Fatalf("CleverToken: %v", err)
	}

	secrets := map[string]string{
		"consumer secret": a.fake.Consumer().Secret, "clever token": stored.Token,
		"clever token secret": stored.Secret, "mcp access token": token,
	}

	records := logs.Records()
	if len(records) == 0 {
		t.Fatal("no log record captured: the check proves nothing")
	}

	for _, r := range records {
		for name, secret := range secrets {
			if r.Contains(secret) {
				t.Errorf("log record %q holds the %s: %v", r.Message, name, r.Attrs)
			}
		}
	}

	checkMetricLabels(t, a, secrets)
}

// checkMetricLabels fails for every metric label value of a that holds a secret.
func checkMetricLabels(t *testing.T, a *testApp, secrets map[string]string) {
	t.Helper()

	families, err := a.reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}

	for _, f := range families {
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				for name, secret := range secrets {
					if strings.Contains(l.GetValue(), secret) {
						t.Errorf("metric %s label %s holds the %s", f.GetName(), l.GetName(), name)
					}
				}
			}
		}
	}
}
