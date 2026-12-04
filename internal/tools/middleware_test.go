package tools

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/limits"
)

func TestReadOnlyConnectionDoesNotListWriteTools(t *testing.T) {
	t.Parallel()

	var ran atomic.Bool

	h := newHarness(t, withOnlyTools(toolListOrganisations), withTools(testWriteTool(func(context.Context) { ran.Store(true) })))

	if names := toolNames(t, h.session); slices.Contains(names, toolTestWrite) {
		t.Fatalf("read-only connection lists the write tool: %v", names)
	}

	if got := h.failText(toolTestWrite, obj{}); got != msgNotAvailable {
		t.Fatalf("call = %q, want %q", got, msgNotAvailable)
	}

	if ran.Load() {
		t.Fatal("the write tool body ran for a read-only connection")
	}

	h.grants.set(testUserID, testClientID, writeAll())

	if names := toolNames(t, h.session); !slices.Contains(names, toolTestWrite) {
		t.Fatalf("write connection does not list the write tool: %v", names)
	}

	h.ok(toolTestWrite, obj{}, nil)

	if !ran.Load() {
		t.Fatal("the write tool body did not run for a write connection")
	}
}

func TestMetricsOffHidesMetricsTool(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withTools(testMetricsTool()))

	if names := toolNames(t, h.session); !slices.Contains(names, toolTestMetrics) {
		t.Fatalf("metrics-enabled connection lacks the metrics tool: %v", names)
	}

	g := readAll()
	g.MetricsEnabled = false
	h.grants.set(testUserID, testClientID, g)

	if names := toolNames(t, h.session); slices.Contains(names, toolTestMetrics) {
		t.Fatalf("metrics-off connection lists the metrics tool: %v", names)
	}

	if got := h.failText(toolTestMetrics, obj{}); got != msgNotAvailable {
		t.Fatalf("call = %q, want %q", got, msgNotAvailable)
	}
}

func TestToolsListIsPerConnection(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withTools(testWriteTool(nil), testMetricsTool()))

	g := readAll()
	g.MetricsEnabled = false

	h.grants.set(testUserID, otherClientID, writeAll())
	h.grants.set(testUserID, testClientID, g)

	other := h.connectAs(otherToken, "")

	first := toolNames(t, h.session)
	second := toolNames(t, other)

	if want := []string{toolListOrganisations}; !slices.Equal(first, want) {
		t.Errorf("read-only client sees %v, want %v", first, want)
	}

	if want := []string{toolListOrganisations, toolTestMetrics, toolTestWrite}; !slices.Equal(second, want) {
		t.Errorf("write client sees %v, want %v", second, want)
	}
}

func TestCallOutsideGrantIsRefusedWithReconnectHint(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListApplications, toolGetApplication, toolGetAddon),
		withGrant(onlyGrant([]string{appOne}, []string{addonOne})))

	cases := []struct {
		tool string
		args obj
		want string
	}{
		{toolListApplications, obj{argOrg: orgB}, msgNotGrantedOrg},
		{toolGetApplication, obj{argOrg: orgA, argApp: appTwo}, msgNotGrantedResource},
		{toolGetAddon, obj{argOrg: orgA, argAddon: addonTwo}, msgNotGrantedResource},
	}

	for _, c := range cases {
		got := h.failText(c.tool, c.args)
		if got != c.want {
			t.Errorf("%s = %q, want %q", c.tool, got, c.want)
		}

		if !strings.Contains(got, "reconnecting the connector") {
			t.Errorf("%s refusal lacks the reconnect hint: %q", c.tool, got)
		}
	}

	if !strings.Contains(msgNotGrantedOrg, "organisation") || !strings.Contains(msgNotGrantedResource, "application or add-on") {
		t.Errorf("refusals do not name the refused part: %q / %q", msgNotGrantedOrg, msgNotGrantedResource)
	}

	// The refused calls never reached the data routes. (Resolving an add-on id
	// reads the add-on's detail route inside the client, which the wall allows.)
	for _, r := range h.fake.Requests() {
		if r.Operation == "get_application" || r.Operation == "list_applications" {
			t.Errorf("refused call sent %s upstream", r.Operation)
		}
	}
}

func TestUpstream401IsReconnectMessage(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations),
		withFake(clevertest.WithStatus("/v2/organisations", http.StatusUnauthorized)))

	if got := h.failText(toolListOrganisations, obj{}); got != msgReconnect {
		t.Fatalf("error = %q, want %q", got, msgReconnect)
	}

	if msgReconnect != "Clever Cloud access was revoked or expired; reconnect this connector" {
		t.Errorf("msgReconnect = %q", msgReconnect)
	}
}

func TestClientFactoryAuthErrorIsReconnectMessage(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations))
	h.clients.setErr(clever.ErrUpstreamAuth)

	if got := h.failText(toolListOrganisations, obj{}); got != msgReconnect {
		t.Fatalf("error = %q, want %q", got, msgReconnect)
	}
}

func TestNoGrantRowFailsClosed(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withoutGrantRow())

	if got := h.failText(toolListOrganisations, obj{}); got != msgReconnect {
		t.Fatalf("call = %q, want %q", got, msgReconnect)
	}

	if got := h.failText("no_such_tool", obj{}); got != msgReconnect {
		t.Fatalf("unknown tool without grant = %q, want %q", got, msgReconnect)
	}

	if _, err := h.session.ListTools(context.Background(), nil); err == nil || !strings.Contains(err.Error(), msgReconnect) {
		t.Fatalf("tools/list without a grant: err = %v, want a protocol error carrying %q", err, msgReconnect)
	}

	for _, r := range h.fake.Requests() {
		if r.Operation == "list_organisations" {
			t.Fatal("a call without a grant reached Clever Cloud")
		}
	}
}

func TestGrantStoreErrorFailsClosed(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations))
	h.grants.setErr(errBoom)

	if got := h.failText(toolListOrganisations, obj{}); got != msgReconnect {
		t.Fatalf("call = %q, want %q", got, msgReconnect)
	}

	if strings.Contains(h.failText(toolListOrganisations, obj{}), errBoom.Error()) {
		t.Fatal("the store error text reached the assistant")
	}
}

func TestInvalidGrantListsNothing(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withTools(testWriteTool(nil)), withGrant(grants.Grant{}))

	if names := toolNames(t, h.session); len(names) != 0 {
		t.Fatalf("the zero grant lists %v", names)
	}

	if got := h.failText(toolListOrganisations, obj{}); got != msgNotAvailable {
		t.Fatalf("call = %q, want %q", got, msgNotAvailable)
	}
}

func TestHiddenToolAndUnknownToolGiveSameError(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withTools(testWriteTool(nil)))

	hidden := h.failText(toolTestWrite, obj{})
	unknown := h.failText("does_not_exist", obj{})

	if hidden != unknown || hidden != msgNotAvailable {
		t.Fatalf("hidden = %q, unknown = %q, want both %q", hidden, unknown, msgNotAvailable)
	}
}

func TestErrorsNeverContainArguments(t *testing.T) {
	t.Parallel()

	const (
		marker  = "MARKER-ARG-12345"
		orgMark = "orga_" + marker
	)

	h := newHarness(t, withOnlyTools(toolListApplications, toolGetApplication, toolGetAddon, toolListEnv, toolListDeployments),
		withGrant(onlyGrant([]string{appOne}, nil)))

	calls := []struct {
		tool string
		args obj
	}{
		{toolListApplications, obj{argOrg: orgMark}},
		{toolGetApplication, obj{argOrg: orgA, argApp: "app_" + marker}},
		{toolGetApplication, obj{argOrg: orgMark, argApp: appOne}},
		{toolGetAddon, obj{argOrg: orgA, argAddon: "addon_" + marker}},
		{toolListEnv, obj{argOrg: orgA, argApp: "app_" + marker}},
		{toolListDeployments, obj{argOrg: orgA, argApp: appOne, "limit": -5, argFormat: marker}},
		{toolListDeployments, obj{argOrg: orgA, argApp: "../" + marker}},
	}

	for _, c := range calls {
		res := h.call(c.tool, c.args)
		if !res.IsError {
			t.Errorf("%s(%v) succeeded", c.tool, c.args)

			continue
		}

		if text := resultText(res); strings.Contains(text, marker) || strings.Contains(text, "http") {
			t.Errorf("%s error echoes input or a URL: %q", c.tool, text)
		}
	}

	if logs := h.logs.String(); strings.Contains(logs, marker) {
		t.Errorf("logs echo tool arguments at info level:\n%s", logs)
	}
}

func TestRateLimit_ReadBucketRefuses(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withLimiter(limits.New(2, 2)))

	h.ok(toolListOrganisations, obj{}, nil)
	h.ok(toolListOrganisations, obj{}, nil)

	got := h.failText(toolListOrganisations, obj{})
	if !strings.HasPrefix(got, msgRateLimitedPrefix) || !strings.HasSuffix(got, msgRateLimitedSuffix) {
		t.Fatalf("third call = %q, want a rate-limit message with the delay", got)
	}

	if v := metricValue(t, h.reg, "clevercloud_mcp_rate_limited_total", map[string]string{"kind": rateKindRead}); v != 1 {
		t.Errorf("rate_limited{read} = %v, want 1", v)
	}
}

func TestRateLimit_UpstreamRetryAfterIsReported(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations),
		withFake(clevertest.WithStatus("/v2/organisations", http.StatusTooManyRequests), clevertest.WithRetryAfter("/v2/organisations", 60)))

	got := h.failText(toolListOrganisations, obj{})
	if got != msgRateLimitedPrefix+"60"+msgRateLimitedSuffix {
		t.Fatalf("error = %q, want a 60 s retry message", got)
	}
}

func TestWriteLock_SerializesWritesOfOneUser(t *testing.T) {
	t.Parallel()

	var running, peak atomic.Int64

	body := func(context.Context) {
		n := running.Add(1)

		for {
			old := peak.Load()
			if n <= old || peak.CompareAndSwap(old, n) {
				break
			}
		}

		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
	}

	h := newHarness(t, withOnlyTools(toolListOrganisations), withTools(testWriteTool(body)), withGrant(writeAll()))

	var wg sync.WaitGroup

	for range 5 {
		wg.Go(func() { h.ok(toolTestWrite, obj{}, nil) })
	}

	wg.Wait()

	if got := peak.Load(); got != 1 {
		t.Fatalf("%d writes of one user ran at once, want 1", got)
	}
}

func TestWriteRateLimit_UsesWriteBucket(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withTools(testWriteTool(nil)), withGrant(writeAll()), withLimiter(limits.New(1000, 1)))

	h.ok(toolTestWrite, obj{}, nil)

	if got := h.failText(toolTestWrite, obj{}); !strings.HasPrefix(got, msgRateLimitedPrefix) {
		t.Fatalf("second write = %q, want a rate-limit message", got)
	}

	// Reads have their own bucket.
	h.ok(toolListOrganisations, obj{}, nil)
}

func TestToolCallIsLoggedAndCountedWithoutArguments(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListApplications))

	h.ok(toolListApplications, obj{argOrg: orgA}, nil)

	line := toolLine(t, h.logs, toolListApplications)
	if line[keyStatus] != "ok" || line["user_id"] != testUserID {
		t.Errorf("line = %v", line)
	}

	for _, key := range []string{"args", "result"} {
		if _, has := line[key]; has {
			t.Errorf("info-level line carries %q", key)
		}
	}

	if v := metricValue(t, h.reg, "clevercloud_mcp_tool_calls_total", map[string]string{"tool": toolListApplications, "status": "ok"}); v != 1 {
		t.Errorf("tool_calls{ok} = %v, want 1", v)
	}

	if ids := h.toucher.ids(); !slices.Equal(ids, []string{testUserID}) {
		t.Errorf("touched = %v", ids)
	}
}

func TestToolCallLogsDebugOnlyAtDebug(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListApplications), withLogLevel(-4))

	h.ok(toolListApplications, obj{argOrg: orgA}, nil)

	line := toolLine(t, h.logs, toolListApplications)
	if _, has := line["args"]; !has {
		t.Errorf("debug line lacks args: %v", line)
	}
}

func TestHandlerPanicBecomesInternalError(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations), withGrant(writeAll()),
		withTools(testWriteTool(func(context.Context) { panic("secret-panic-value") })))

	got := h.failText(toolTestWrite, obj{})
	if got != msgInternal || strings.Contains(h.logs.String(), "secret-panic-value") {
		t.Fatalf("error = %q; panic value logged = %v", got, strings.Contains(h.logs.String(), "secret-panic-value"))
	}
}

func TestUnreachableWarnsAboutWritesOnly(t *testing.T) {
	t.Parallel()

	read := mapError(&clever.Error{Kind: clever.KindUnreachable}, false)
	write := mapError(&clever.Error{Kind: clever.KindUnreachable}, true)

	if read.Error() != msgUnreachable || write.Error() != msgUnreachable+msgMaybeApplied {
		t.Fatalf("read = %q, write = %q", read, write)
	}
}

func TestMapError_Table(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want string
	}{
		{"not found", &clever.Error{Kind: clever.KindNotFound, Status: 404}, msgNotFound},
		{"unauthorized kind", &clever.Error{Kind: clever.KindUnauthorized, Status: 401}, msgReconnect},
		{"forbidden", &clever.Error{Kind: clever.KindForbidden, Status: 403}, msgForbidden},
		{"upstream", &clever.Error{Kind: clever.KindUpstream, Status: 500}, msgUpstream},
		{"malformed", &clever.Error{Kind: clever.KindMalformed}, msgUpstream},
		{"not allowed", &clever.Error{Kind: clever.KindNotAllowed}, msgBadInput},
		{"upstream auth", clever.ErrUpstreamAuth, msgReconnect},
		{"no grant", clever.ErrNoGrant, msgInternal},
		{"addon lookup", clever.ErrAddonLookup, msgInternal},
		{"read only", grants.ErrReadOnly, msgNotGrantedReadOnly},
		{"metrics off", grants.ErrMetricsDisabled, msgNotGrantedMetrics},
		{"org", grants.ErrOrgNotGranted, msgNotGrantedOrg},
		{"resource", grants.ErrResourceNotGranted, msgNotGrantedResource},
		{"canceled", context.Canceled, msgCanceled},
		{"deadline", context.DeadlineExceeded, msgUnreachable},
		{"other", errors.New("db password is hunter2"), msgInternal},
	}

	for _, c := range cases {
		if got := mapError(c.err, false).Error(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDebugLogNeverHoldsEnvValues(t *testing.T) {
	t.Parallel()

	const plainSecret = "hunter2-plain-name"

	orgs := []clevertest.Org{{
		ID: orgA, Name: "Acme",
		Apps: []clevertest.App{{ID: appOne, Name: "svc", Env: map[string]string{"NOTE": plainSecret}}},
	}}

	h := newHarness(t, withFixture(orgs), withOnlyTools(toolListEnv), withLogLevel(slog.LevelDebug))

	var out obj

	h.ok(toolListEnv, obj{argOrg: orgA, argApp: appOne}, &out)

	if !strings.Contains(resultText(h.call(toolListEnv, obj{argOrg: orgA, argApp: appOne})), plainSecret) {
		t.Fatal("fixture: the plain value should be shown to the assistant")
	}

	if logs := h.logs.String(); strings.Contains(logs, plainSecret) {
		t.Fatalf("debug logs hold an environment value:\n%s", logs)
	}

	if _, has := toolLine(t, h.logs, toolListEnv)["args"]; !has {
		t.Error("debug line lost its args")
	}
}

func TestUnknownToolNameIsNeverRecordedWithoutGrant(t *testing.T) {
	t.Parallel()

	const made = "made_up_tool_name_xyz"

	h := newHarness(t, withOnlyTools(toolListOrganisations), withoutGrantRow(), withLogLevel(slog.LevelDebug))

	if got := h.failText(made, obj{}); got != msgReconnect {
		t.Fatalf("call = %q, want %q", got, msgReconnect)
	}

	if strings.Contains(h.logs.String(), made) {
		t.Errorf("logs carry the made-up name:\n%s", h.logs.String())
	}

	families, err := h.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range families {
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetValue() == made {
					t.Errorf("metric %s carries the made-up name", f.GetName())
				}
			}
		}
	}
}
