package tools

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/mask"
)

const (
	// retiredEnvName is a variable of logsFixture whose name and value mask treats as secret.
	retiredEnvName = "DB_PASSWORD"

	// manySecrets is how many secret variables manySecretsFixture holds: more than
	// maxRetiredPerApp, to overflow the store by deleting them all.
	manySecrets = 40

	// retiredSample is a value the store tests keep and renew.
	retiredSample = "value-one"
)

func retiredLines() []string {
	return []string{"login with " + leakDBValue + " ok", "rotated to " + secretValue + " ok", linePlain}
}

func newRetiredHarness(t *testing.T, opts ...harnessOption) *harness {
	t.Helper()

	base := []harnessOption{
		withGrant(writeAll()), withLogLevel(slog.LevelDebug), withFixture(logsFixture(retiredLines(), nil)),
		withOnlyTools(toolSetEnvVars, toolDeleteEnvVars, toolGetLogs),
	}

	return newHarness(t, slices.Concat(base, opts)...)
}

func messagesOf(t *testing.T, out obj) []string {
	t.Helper()

	var msgs []string

	for _, l := range list(t, out, "lines") {
		msgs = append(msgs, asString(l["message"]))
	}

	return msgs
}

// readLogs runs get_logs on appOne and returns its line messages and the raw answer.
func readLogs(t *testing.T, h *harness) ([]string, string) {
	t.Helper()

	var out obj

	res := h.ok(toolGetLogs, logArgs(nil), &out)

	return messagesOf(t, out), dump(t, res)
}

func retiredKeyOf(app string) retiredKey { return retiredKey{user: testUserID, org: orgA, app: app} }

func retiredCount(h *harness) int {
	h.server.retired.mu.Lock()
	defer h.server.retired.mu.Unlock()

	return h.server.retired.count
}

// A secret replaced through set_env_vars is gone from the environment, but the
// lines written before the change still hold it: the log tools keep removing it.
func TestRetired_ReplacedValueStaysScrubbedInEarlierLogs(t *testing.T) {
	t.Parallel()

	h := newRetiredHarness(t)

	h.ok(toolSetEnvVars, items(setItem(orgA, appOne, retiredEnvName, secretValue)), nil)

	msgs, raw := readLogs(t, h)
	if want := []string{"login with " + maskedValue + " ok", "rotated to " + maskedValue + " ok", linePlain}; !slices.Equal(msgs, want) {
		t.Errorf("lines = %q, want %q", msgs, want)
	}

	requireNoLeak(t, h, []string{leakDBValue, secretValue}, raw)
}

func TestRetired_DeletedValueStaysScrubbedInEarlierLogs(t *testing.T) {
	t.Parallel()

	h := newRetiredHarness(t)

	h.ok(toolDeleteEnvVars, items(obj{argOrg: orgA, argApp: appOne, argName: retiredEnvName}), nil)

	msgs, raw := readLogs(t, h)
	if want := "login with " + maskedValue + " ok"; msgs[0] != want {
		t.Errorf("line 0 = %q, want %q", msgs[0], want)
	}

	requireNoLeak(t, h, []string{leakDBValue}, raw)
}

// search_logs and get_deployment_logs build their Scrubber the same way as get_logs.
func TestRetired_SearchAndDeploymentLogsScrubToo(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()), withLogLevel(slog.LevelDebug), withFixture(compositeFixture()),
		withOnlyTools(toolDeleteEnvVars, toolSearchLogs, toolGetDeploymentLogs, toolGetLogs))

	h.ok(toolDeleteEnvVars, items(obj{argOrg: orgA, argApp: appOne, argName: envDBPassword}), nil)

	var search obj

	res := h.ok(toolSearchLogs, searchArgs(obj{argAppIDs: []string{appOne}}), &search)
	raw := dump(t, res)

	if !strings.Contains(raw, "error: connecting with "+maskedValue) {
		t.Errorf("search_logs did not return the scrubbed line: %s", raw)
	}

	var deploy obj

	deployRes := h.ok(toolGetDeploymentLogs, deployLogArgs(nil), &deploy)

	var logs obj

	logsRes := h.ok(toolGetLogs, logArgs(nil), &logs)

	requireNoLeak(t, h, []string{leakDBValue}, raw, dump(t, deployRes), dump(t, logsRes))
}

// The old value is kept for retiredTTL, then forgotten: a documented limit.
func TestRetired_ValueExpiresWithTheInjectedClock(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	var offset atomic.Int64

	h := newRetiredHarness(t, withScrubClock(func() time.Time { return start.Add(time.Duration(offset.Load())) }))

	h.ok(toolDeleteEnvVars, items(obj{argOrg: orgA, argApp: appOne, argName: retiredEnvName}), nil)

	// Just before the TTL ends: still scrubbed.
	offset.Store(int64(retiredTTL - time.Second))

	if msgs, _ := readLogs(t, h); msgs[0] != "login with "+maskedValue+" ok" {
		t.Errorf("before the TTL: line 0 = %q, want it scrubbed", msgs[0])
	}

	// At the TTL: forgotten (the Scrubber cached a moment ago is past its own TTL too).
	offset.Store(int64(retiredTTL + envScrubTTL))

	if msgs, _ := readLogs(t, h); msgs[0] != retiredLines()[0] {
		t.Errorf("after the TTL: line 0 = %q, want the value no longer scrubbed", msgs[0])
	}

	h.server.retired.sweep()

	if n := retiredCount(h); n != 0 {
		t.Errorf("%d values kept after the TTL and a sweep, want 0", n)
	}
}

func TestRetired_ForgetUserClearsTheValues(t *testing.T) {
	t.Parallel()

	h := newRetiredHarness(t)

	h.ok(toolDeleteEnvVars, items(obj{argOrg: orgA, argApp: appOne, argName: retiredEnvName}), nil)

	if retiredCount(h) != 1 {
		t.Fatalf("setup: %d values kept, want 1", retiredCount(h))
	}

	h.server.ForgetUser("someone_else")

	if retiredCount(h) != 1 {
		t.Errorf("another user's revoke cleared this user's value")
	}

	h.server.ForgetUser(testUserID)

	if retiredCount(h) != 0 {
		t.Errorf("%d values kept after ForgetUser, want 0", retiredCount(h))
	}

	if msgs, _ := readLogs(t, h); msgs[0] != retiredLines()[0] {
		t.Errorf("line 0 = %q: the cleared value must no longer be scrubbed", msgs[0])
	}
}

func TestRetired_RunClearsTheStoreWhenItStops(t *testing.T) {
	t.Parallel()

	s := newServer(offlineDeps(), nil)
	s.retired.record(retiredKeyOf(appOne), []string{"old-secret-value"})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		s.Run(ctx)
	}()

	cancel()
	<-done

	if vals, _ := s.retired.values(retiredKeyOf(appOne)); len(vals) != 0 {
		t.Errorf("%d values kept after Run returned, want 0", len(vals))
	}
}

// ---------------------------------------------------------------- what is not kept

func TestRetired_NothingIsKeptWhenTheWriteFails(t *testing.T) {
	t.Parallel()

	path := envRoute(appOne, retiredEnvName)

	cases := map[string]struct {
		tool   string
		method string
		args   obj
	}{
		"set":    {toolSetEnvVars, http.MethodPut, items(setItem(orgA, appOne, retiredEnvName, secretValue))},
		"delete": {toolDeleteEnvVars, http.MethodDelete, items(obj{argOrg: orgA, argApp: appOne, argName: retiredEnvName})},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newRetiredHarness(t, withFake(clevertest.WithMethodStatus(c.method, path, http.StatusInternalServerError)))

			var out obj

			h.ok(c.tool, c.args, &out)

			if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemError {
				t.Fatalf("result = %v, want the write to fail", r)
			}

			if n := retiredCount(h); n != 0 {
				t.Errorf("%d values kept for a failed write, want 0", n)
			}
		})
	}
}

func TestRetired_SettingTheSameValueKeepsNothing(t *testing.T) {
	t.Parallel()

	h := newRetiredHarness(t)

	h.ok(toolSetEnvVars, items(setItem(orgA, appOne, retiredEnvName, leakDBValue)), nil)

	if n := retiredCount(h); n != 0 {
		t.Errorf("%d values kept for a write of the same value, want 0", n)
	}
}

// A variable the scrubber would not remove today (plain name and shape) is not
// kept when it changes: the documented limit of best-effort scrubbing.
func TestRetired_PlainVariablesAreNotKept(t *testing.T) {
	t.Parallel()

	h := newRetiredHarness(t)

	h.ok(toolSetEnvVars, items(setItem(orgA, appOne, envPort, secondSecret)), nil)
	h.ok(toolDeleteEnvVars, items(obj{argOrg: orgA, argApp: appOne, argName: envPort}), nil)

	if n := retiredCount(h); n != 0 {
		t.Errorf("%d values kept for a plain variable, want 0", n)
	}
}

// What the store keeps is what the Scrubber removes, by the same predicate.
func TestScrubbable_MatchesWhatTheScrubberRemoves(t *testing.T) {
	t.Parallel()

	cases := []struct{ name, value string }{
		{retiredEnvName, "abc"},
		{retiredEnvName, "abcd"},
		{retiredEnvName, "   "},
		{retiredEnvName, ""},
		{envPort, "8080"},
		{envPort, "postgres://u:p4ss@h/db"},
		{"FEATURE_FLAG", "enabled"},
		{"API_TOKEN", "tok-1234"},
		{"SERVICE_PASSWORD", strings.Repeat("a", 64<<10)},
		{"X", "-----BEGIN PRIVATE KEY-----"},
	}

	for _, c := range cases {
		hidden := scrubbable(c.name, c.value, mask.EnvValue)

		sc := mask.NewScrubber()
		if hidden {
			sc.Note(c.value)
		}

		// A value the predicate keeps is one the Scrubber removes from a line.
		line := "x " + c.value + " y"
		if got := sc.Scrub(line) != line; got != hidden {
			t.Errorf("(%q, %.10q): scrubbable = %v but the scrubber removes it = %v", c.name, c.value, hidden, got)
		}
	}
}

// ---------------------------------------------------------------- caps

func manySecretsFixture() []clevertest.Org {
	env := make(map[string]string, manySecrets)
	for i := range manySecrets {
		env[fmt.Sprintf("DB_PASSWORD_%02d", i)] = fmt.Sprintf("pw-%02d-value", i)
	}

	return []clevertest.Org{
		{ID: testUserID, Name: "Me"},
		{ID: orgA, Name: moreOrgName, Apps: []clevertest.App{{ID: appOne, Name: moreAppName, Env: env, Logs: []string{"boot pw-39-value done", linePlain}}}},
	}
}

// Past the per-application cap a value is not dropped silently: the log read
// fails closed, as it does when the scrubber itself overflows.
func TestRetired_PerApplicationCapFailsTheLogReadClosed(t *testing.T) {
	t.Parallel()

	h := newRetiredHarness(t, withFixture(manySecretsFixture()))

	for start := 0; start < manySecrets; start += maxDeleteEnvItems {
		its := make([]obj, 0, maxDeleteEnvItems)
		for i := start; i < min(start+maxDeleteEnvItems, manySecrets); i++ {
			its = append(its, obj{argOrg: orgA, argApp: appOne, argName: fmt.Sprintf("DB_PASSWORD_%02d", i)})
		}

		h.ok(toolDeleteEnvVars, obj{argItems: its}, nil)
	}

	if vals, overflowed := h.server.retired.values(retiredKeyOf(appOne)); len(vals) != maxRetiredPerApp || !overflowed {
		t.Fatalf("store holds %d values, overflowed = %v; want %d and true", len(vals), overflowed, maxRetiredPerApp)
	}

	text := h.failText(toolGetLogs, logArgs(nil))
	if text != msgLogsScrubOverflow {
		t.Errorf("get_logs = %q, want %q", text, msgLogsScrubOverflow)
	}

	requireNoLeak(t, h, []string{"pw-39-value"}, text)
}

func TestRetiredStore_GlobalCapMarksTheApplicationOverflowed(t *testing.T) {
	t.Parallel()

	r := newRetiredStore()

	for i := range maxRetiredTotal {
		r.record(retiredKey{user: fmt.Sprintf("u%d", i), org: orgA, app: appOne}, []string{fmt.Sprintf("value-%04d", i)})
	}

	last := retiredKey{user: "late", org: orgA, app: appOne}
	r.record(last, []string{"value-late"})

	if vals, overflowed := r.values(last); len(vals) != 0 || !overflowed {
		t.Errorf("late application: %d values, overflowed = %v; want none kept and the overflow flagged", len(vals), overflowed)
	}

	if r.count != maxRetiredTotal {
		t.Errorf("count = %d, want %d", r.count, maxRetiredTotal)
	}
}

func TestRetiredStore_ExpiryRenewalAndSweep(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start
	r := newRetiredStore()
	r.now = func() time.Time { return now }

	key := retiredKeyOf(appOne)
	r.record(key, []string{retiredSample})

	now = start.Add(retiredTTL / 2)

	// The same value again renews its expiry and is kept once.
	r.record(key, []string{retiredSample})

	if vals, _ := r.values(key); len(vals) != 1 || r.count != 1 {
		t.Fatalf("values = %v, count = %d, want one value", vals, r.count)
	}

	now = start.Add(retiredTTL + time.Second)

	if vals, _ := r.values(key); len(vals) != 1 {
		t.Errorf("a renewed value expired with the first deadline: %v", vals)
	}

	now = start.Add(retiredTTL/2 + retiredTTL)

	r.sweep()

	if vals, _ := r.values(key); len(vals) != 0 || r.count != 0 || len(r.apps) != 0 {
		t.Errorf("after the sweep: values = %v, count = %d, apps = %d", vals, r.count, len(r.apps))
	}
}

// A Scrubber built from an environment read that began before a write is not cached.
func TestScrubCache_PutAtRefusesAStaleGeneration(t *testing.T) {
	t.Parallel()

	c := newScrubCache()
	key := scrubKey{user: "u1", org: orgA, id: appOne}

	gen := c.generation()

	c.drop(scrubKey{user: "u1", org: orgA, id: appTwo})

	scrubber := c.putAt(key, []string{retiredSample}, gen)
	if scrubber.Scrub("x value-one") == "x value-one" {
		t.Error("the returned Scrubber must still serve its own call")
	}

	if _, ok := c.get(key); ok {
		t.Error("a Scrubber built before a drop was cached")
	}

	c.putAt(key, []string{retiredSample}, c.generation())

	if _, ok := c.get(key); !ok {
		t.Error("a current Scrubber was not cached")
	}
}

// ---------------------------------------------------------------- the read before the write

func TestEnvWrites_ReadFailureRefusesTheItemBeforeAnyWrite(t *testing.T) {
	t.Parallel()

	envPath := appRoute(appOne) + "/env"

	cases := map[string]struct {
		opt  clevertest.Option
		want string
	}{
		"malformed answer": {clevertest.WithBody(envPath, "{nope"), msgEnvPreRead},
		"403":              {clevertest.WithStatus(envPath, http.StatusForbidden), msgForbidden},
		"401":              {clevertest.WithStatus(envPath, http.StatusUnauthorized), msgReconnect},
	}

	for name, c := range cases {
		for _, tool := range []string{toolSetEnvVars, toolDeleteEnvVars} {
			t.Run(name+"/"+tool, func(t *testing.T) {
				t.Parallel()

				h := newRetiredHarness(t, withFake(c.opt))

				args := items(obj{argOrg: orgA, argApp: appOne, argName: retiredEnvName})
				if tool == toolSetEnvVars {
					args = items(setItem(orgA, appOne, retiredEnvName, secretValue))
				}

				var out obj

				res := h.ok(tool, args, &out)

				if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemError || r[keyError] != c.want {
					t.Errorf("result = %v, want error %q", r, c.want)
				}

				if n := len(mutations(h)); n != 0 {
					t.Errorf("%d writes after a failed read, want 0", n)
				}

				if n := retiredCount(h); n != 0 {
					t.Errorf("%d values kept, want 0", n)
				}

				requireNoLeak(t, h, []string{leakDBValue, secretValue}, dump(t, res))
			})
		}
	}
}

// The environment of an application is read once per call, whatever its number of
// variables; the call's charge is that read plus one request per variable.
func TestEnvWrites_ChargeIsOneReadPerApplicationPlusOnePerWrite(t *testing.T) {
	t.Parallel()

	byTool := map[string]obj{
		toolSetEnvVars: items(
			setItem(orgA, appOne, envVarA, secretValue), setItem(orgA, appOne, envVarB, secondSecret),
			setItem(orgA, appThree, envVarA, secretValue),
		),
		toolDeleteEnvVars: items(
			obj{argOrg: orgA, argApp: appOne, argName: envVarA}, obj{argOrg: orgA, argApp: appOne, argName: envVarB},
			obj{argOrg: orgA, argApp: appThree, argName: envVarA},
		),
	}

	for _, tc := range batchCases() {
		args, ok := byTool[tc.tool]
		if !ok {
			continue
		}

		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			// Two applications, three variables: 2 reads + 3 writes.
			const want = 5

			tokens, requests := batchCost(t, tc, args)
			if tokens != want || requests != want {
				t.Errorf("tokens = %d, requests = %d, want %d for both", tokens, requests, want)
			}

			h := newBatchHarness(t, tc.tool)
			h.ok(tc.tool, args, nil)

			if n := requestsTo(h, http.MethodGet, appRoute(appOne)+"/env"); n != 1 {
				t.Errorf("%d reads of the environment of the first application, want 1", n)
			}
		})
	}
}

// The values of a replaced variable never reach a log, a metric, a result or an
// error, whatever the log level.
func TestRetired_ValuesNeverLeak(t *testing.T) {
	t.Parallel()

	h := newRetiredHarness(t)

	var received []string

	for _, args := range []obj{
		items(setItem(orgA, appOne, retiredEnvName, secretValue)),
		items(setItem(orgA, appOne, retiredEnvName, secondSecret)),
	} {
		res := h.ok(toolSetEnvVars, args, nil)
		received = append(received, dump(t, res))
	}

	res := h.ok(toolDeleteEnvVars, items(obj{argOrg: orgA, argApp: appOne, argName: retiredEnvName}), nil)
	received = append(received, dump(t, res))

	_, raw := readLogs(t, h)
	received = append(received, raw)

	requireNoLeak(t, h, []string{leakDBValue, secretValue, secondSecret}, received...)
}
