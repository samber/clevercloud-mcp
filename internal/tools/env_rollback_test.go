package tools

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/limits"
)

const (
	// secretValue is the value every secrecy test writes: it must appear in the
	// request to Clever Cloud and nowhere else.
	secretValue = "s3cr3t-write-only-9f2"
	// secondSecret is a second value, for calls that write two variables.
	secondSecret = "an0ther-write-only-77c"

	argName   = "name"
	argValue  = "value"
	argCommit = "commit"

	// envSecretName is a name the masking treats as secret.
	envSecretName = "SERVICE_PASSWORD"
	// envPlainName is a name nothing treats as secret.
	envPlainName = "FEATURE_FLAG"

	commitShort = "0123abc"
	commitUpper = "0123ABCDEF0123ABCDEF0123ABCDEF0123ABCDEF"
)

var envVarNames = [2]string{envVarA, envVarB}

func setItem(org, app, name, value string) obj {
	return obj{argOrg: org, argApp: app, argName: name, argValue: value}
}

func envRoute(app, name string) string { return appRoute(app) + "/env/" + name }

func badSetItems() []obj {
	out := []obj{
		setItem("", appOne, envVarA, "v"),
		setItem(orgA, badSlashID, envVarA, "v"),
		setItem(orgA, strings.Repeat("a", 129), envVarA, "v"),
		setItem(orgA, appOne, strings.Repeat("A", maxEnvNameLen+1), "v"),
		setItem(orgA, appOne, envVarA, secretValue+strings.Repeat("a", maxEnvValueBytes)),
		setItem(orgA, appOne, envVarA, "a\x00"+secretValue),
		{argOrg: orgA, argApp: appOne, argValue: secretValue},
	}

	for _, name := range badEnvNames() {
		out = append(out, setItem(orgA, appOne, name, secretValue))
	}

	return out
}

func badEnvNames() []string {
	return []string{"", "1ABC", "A-B", "A B", "a.b", "A\n", "A/B", "../x", "ÉTÉ", "A=B", " A", "A "}
}

func badDeleteItems() []obj {
	out := []obj{
		{argOrg: "", argApp: appOne, argName: envVarA},
		{argOrg: orgA, argApp: badSlashID, argName: envVarA},
		{argOrg: orgA, argApp: appOne},
		{argOrg: orgA, argApp: appOne, argName: strings.Repeat("A", maxEnvNameLen+1)},
	}

	for _, name := range badEnvNames() {
		out = append(out, obj{argOrg: orgA, argApp: appOne, argName: name})
	}

	return out
}

func badRollbackItems() []obj {
	out := []obj{
		{argOrg: "", argApp: appOne, argCommit: batchCommitOK},
		{argOrg: orgA, argApp: badSlashID, argCommit: batchCommitOK},
		{argOrg: orgA, argApp: appOne},
	}

	for _, c := range []string{
		"", "abcdef", "g123456", strings.Repeat("a", maxCommitLen+1), "abc123 ", " abc1234", "../../x", "abcdef1\n", "abc1234;rm", "HEAD", "main",
		"abc1234&useCache=no", "abéc123",
	} {
		out = append(out, obj{argOrg: orgA, argApp: appOne, argCommit: c})
	}

	return out
}

// dump is everything a client receives of a result: the text blocks and the
// structured content.
func dump(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()

	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}

	return resultText(res) + "\n" + string(raw)
}

// metricsDump is every metric family of the harness, labels included.
func metricsDump(t *testing.T, h *harness) string {
	t.Helper()

	families, err := h.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}

	var b strings.Builder

	for _, f := range families {
		b.WriteString(f.String())
	}

	return b.String()
}

// requireNoLeak fails when a secret appears in the logs of the harness (debug
// level, every line), in its metrics, or in any of the texts a client received.
func requireNoLeak(t *testing.T, h *harness, secrets []string, received ...string) {
	t.Helper()

	places := map[string]string{"logs": h.logs.String(), "metrics": metricsDump(t, h)}
	for i, r := range received {
		places["received["+string(rune('0'+i))+"]"] = r
	}

	for _, secret := range secrets {
		for name, text := range places {
			if strings.Contains(text, secret) {
				t.Errorf("%q leaks into %s: %s", secret, name, text)
			}
		}
	}
}

func newSecretHarness(t *testing.T, opts ...harnessOption) *harness {
	t.Helper()

	return newBatchHarness(t, toolSetEnvVars, slices.Concat([]harnessOption{withLogLevel(slog.LevelDebug)}, opts)...)
}

// putBodies are the bodies of the PUT requests to the variable routes.
func putBodies(h *harness) []string {
	var out []string

	for _, r := range h.fake.Requests() {
		if r.Method == http.MethodPut && strings.Contains(r.Path, "/env/") {
			out = append(out, string(r.Body))
		}
	}

	return out
}

func TestSetEnv_WritesTheExactValueAndReturnsNothingOfIt(t *testing.T) {
	t.Parallel()

	h := newSecretHarness(t)

	var out obj

	res := h.ok(toolSetEnvVars, items(setItem(orgA, appOne, envSecretName, secretValue), setItem(orgA, appOne, envPlainName, secondSecret)), &out)

	// The fake receives each exact value: the tool really writes it.
	bodies := putBodies(h)
	if len(bodies) != 2 {
		t.Fatalf("%d PUT requests, want 2", len(bodies))
	}

	for i, want := range []string{secretValue, secondSecret} {
		var body struct {
			Value string `json:"value"`
		}

		if err := json.Unmarshal([]byte(bodies[i]), &body); err != nil || body.Value != want {
			t.Errorf("PUT %d body = %q, want the value %q", i, bodies[i], want)
		}
	}

	// A result names the variable and nothing of its value.
	for i, r := range resultsOf(t, out) {
		requireNameOnlyResult(t, i, r)
	}

	if out["summary"] != "2 set" {
		t.Errorf("summary = %v", out["summary"])
	}

	text := dump(t, res)
	if strings.Contains(text, `"value"`) {
		t.Errorf("the answer has a value key: %s", text)
	}

	requireNoLeak(t, h, []string{secretValue, secondSecret}, text)

	// At debug the call line says the arguments were left out on purpose.
	line := toolLine(t, h.logs, toolSetEnvVars)
	if _, has := line["args"]; has || line["args_redacted"] != true {
		t.Errorf("tool call line = %v, want args_redacted and no args", line)
	}
}

// requireNameOnlyResult checks that result i of set_env_vars holds exactly the ids,
// the status and the variable name.
func requireNameOnlyResult(t *testing.T, i int, r obj) {
	t.Helper()

	keys := make([]string, 0, len(r))
	for k := range r {
		keys = append(keys, k)
	}

	slices.Sort(keys)

	if want := []string{argApp, "index", argName, argOrg, keyStatus}; !slices.Equal(keys, want) {
		t.Errorf("result %d keys = %v, want %v", i, keys, want)
	}

	if r[argName] != []string{envSecretName, envPlainName}[i] || r[keyStatus] != statusItemOK {
		t.Errorf("result %d = %v", i, r)
	}
}

func TestSetEnv_ValueNeverAppearsForAnyFailureClass(t *testing.T) {
	t.Parallel()

	path := envRoute(appOne, envSecretName)
	itemErr := func(code int) []harnessOption {
		return []harnessOption{withFake(clevertest.WithMethodStatus(http.MethodPut, path, code))}
	}

	cases := []struct {
		name string
		opts []harnessOption
		want string
	}{
		{"404", itemErr(http.StatusNotFound), msgNotFound},
		{"403", itemErr(http.StatusForbidden), msgForbidden},
		{"401", itemErr(http.StatusUnauthorized), msgReconnect},
		{"500", itemErr(http.StatusInternalServerError), msgUpstream},
		{"502", itemErr(http.StatusBadGateway), msgUpstream},
		{"409", itemErr(http.StatusConflict), msgEnvRefused},
		// The upstream repeats the request body in its error message.
		{"upstream echoes the body in a 400", []harnessOption{withFake(clevertest.WithEchoedBody(http.MethodPut, path, http.StatusBadRequest))}, msgEnvRefused},
		{"upstream echoes the body in a 500", []harnessOption{withFake(clevertest.WithEchoedBody(http.MethodPut, path, http.StatusInternalServerError))}, msgUpstream},
		{"upstream echoes the body in a 404", []harnessOption{withFake(clevertest.WithEchoedBody(http.MethodPut, path, http.StatusNotFound))}, msgNotFound},
		{"malformed answer", []harnessOption{withFake(clevertest.WithBody(path, "{nope"))}, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			h := newSecretHarness(t, c.opts...)

			var out obj

			res := h.ok(toolSetEnvVars, items(setItem(orgA, appOne, envSecretName, secretValue)), &out)

			r := resultsOf(t, out)[0]
			if c.want == "" {
				if r[keyStatus] != statusItemOK {
					t.Errorf("result = %v", r)
				}
			} else if r[keyStatus] != statusItemError || r[keyError] != c.want {
				t.Errorf("result = %v, want error %q", r, c.want)
			}

			// A write is never retried, whatever the answer.
			if n := requestsTo(h, http.MethodPut, path); n != 1 {
				t.Errorf("%d PUT requests, want exactly 1", n)
			}

			requireNoLeak(t, h, []string{secretValue}, dump(t, res))
		})
	}
}

func TestSetEnv_RefusedCallsNeverQuoteTheirArguments(t *testing.T) {
	t.Parallel()

	item0 := setItem(orgA, appOne, envSecretName, secretValue)
	many := slices.Repeat([]obj{item0}, maxSetEnvItems+1)

	cases := []struct {
		name string
		args any
		// wantText is the exact refusal; "" accepts the fixed schema text.
		wantText string
	}{
		{"value is a number", items(obj{argOrg: orgA, argApp: appOne, argName: secretValue, argValue: 12345}), msgInvalidSensitiveInput},
		{"value is an object holding the secret", items(obj{argOrg: orgA, argApp: appOne, argName: envSecretName, argValue: obj{"x": secretValue}}), msgInvalidSensitiveInput},
		{"value missing, secret in the name", items(obj{argOrg: orgA, argApp: appOne, argName: secretValue}), msgInvalidSensitiveInput},
		{"unknown field holding the secret", items(obj{argOrg: orgA, argApp: appOne, argName: envSecretName, argValue: secretValue, secretValue: secretValue}), msgInvalidSensitiveInput},
		{"items is a string holding the secret", obj{argItems: secretValue}, msgInvalidSensitiveInput},
		{"over the item limit", obj{argItems: many}, msgInvalidSensitiveInput},
		{"no items", obj{argItems: []obj{}}, msgInvalidSensitiveInput},
		{"invalid name", items(setItem(orgA, appOne, "1"+secretValue, secretValue)), setEnvBatch.badInput},
		{"name with a dash", items(setItem(orgA, appOne, "A-"+envVarA, secretValue)), setEnvBatch.badInput},
		{"value over the limit", items(setItem(orgA, appOne, envVarA, secretValue+strings.Repeat("a", maxEnvValueBytes))), setEnvBatch.badInput},
		{"value with a NUL", items(setItem(orgA, appOne, envVarA, secretValue+"\x00")), setEnvBatch.badInput},
		{"invalid id", items(setItem(orgA, badSlashID, envVarA, secretValue)), setEnvBatch.badInput},
		{"a good item next to a bad one", items(item0, setItem(orgA, appOne, "0bad", secretValue)), setEnvBatch.badInput},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			h := newSecretHarness(t)

			res := h.call(toolSetEnvVars, c.args)
			if !res.IsError {
				t.Fatalf("the call was accepted: %s", dump(t, res))
			}

			if got := resultText(res); got != c.wantText {
				t.Errorf("refusal = %q, want %q", got, c.wantText)
			}

			// Refused before any request.
			if n := len(h.fake.Requests()); n != 0 {
				t.Errorf("%d requests for a refused call", n)
			}

			requireNoLeak(t, h, []string{secretValue}, dump(t, res))
		})
	}
}

// Without the redaction go-sdk words its schema refusal from the arguments, and
// quotes the name of an unknown field: this documents what the redaction hides, on
// a tool that does not take secrets.
func TestSetEnv_TheSDKRefusalWouldQuoteTheValue(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolStop)

	text := h.failText(toolStop, items(obj{argOrg: orgA, argApp: appOne, secretValue: 1}))
	if !strings.Contains(text, secretValue) {
		t.Errorf("go-sdk no longer quotes the arguments in its refusal (%q): the premise of the redaction (msgInvalidSensitiveInput) changed, so review it before relaxing this test", text)
	}
}

func TestSetEnv_DuplicateWritesOnceAndPaysOnce(t *testing.T) {
	t.Parallel()

	h := newSecretHarness(t)

	var out obj

	// Same application and name, two values: the first wins, the second is not sent.
	res := h.ok(toolSetEnvVars, items(
		setItem(orgA, appOne, envSecretName, secretValue),
		setItem(orgA, appOne, envSecretName, secondSecret),
	), &out)

	results := resultsOf(t, out)
	if results[1][keyError] != msgItemDuplicatePrefix+"0" || results[0][keyStatus] != statusItemOK {
		t.Errorf("results = %v", results)
	}

	if bodies := putBodies(h); len(bodies) != 1 || !strings.Contains(bodies[0], secretValue) {
		t.Errorf("PUT bodies = %v, want only the first value", bodies)
	}

	requireNoLeak(t, h, []string{secretValue, secondSecret}, dump(t, res))
}

func TestSetEnv_RemainingCarriesNamesOnly(t *testing.T) {
	t.Parallel()

	// 20 s per clock read: item 0 starts, item 1 does not.
	h := newSecretHarness(t, withClock(newSteppingClock(20*time.Second).now))

	var out obj

	res := h.ok(toolSetEnvVars, items(
		setItem(orgA, appOne, envSecretName, secretValue),
		setItem(orgA, appOne, envPlainName, secondSecret),
	), &out)

	remaining := remainingOf(t, out)
	if len(remaining) != 1 {
		t.Fatalf("remaining = %v", remaining)
	}

	got, _ := json.Marshal(remaining[0])
	if want := `{"application_id":"app_1","name":"FEATURE_FLAG","organisation_id":"orga_1"}`; string(got) != want {
		t.Errorf("remaining item = %s, want names only: %s", got, want)
	}

	if note := asString(out["note"]); !strings.HasSuffix(note, msgSetEnvResend) || !strings.Contains(note, "not atomic") {
		t.Errorf("note = %q, must tell to send the values again", note)
	}

	requireNoLeak(t, h, []string{secretValue, secondSecret}, dump(t, res))
}

func TestSetEnv_RecoveredPanicLogsNoValue(t *testing.T) {
	t.Parallel()

	h := newSecretHarness(t)

	h.clients.mu.Lock()
	h.clients.panics = true
	h.clients.mu.Unlock()

	res := h.call(toolSetEnvVars, items(setItem(orgA, appOne, envSecretName, secretValue)))
	if !res.IsError || resultText(res) != msgInternal {
		t.Fatalf("result = %s, want %q", dump(t, res), msgInternal)
	}

	if len(h.logs.lines(t, msgToolCallLog)) == 0 || !strings.Contains(h.logs.String(), errorClassPanic) {
		t.Errorf("the panic was not logged: %s", h.logs.String())
	}

	requireNoLeak(t, h, []string{secretValue}, dump(t, res))
}

func TestSetEnv_GrantAndRoutingFailuresLeakNothing(t *testing.T) {
	t.Parallel()

	t.Run("no grant", func(t *testing.T) {
		t.Parallel()

		h := newSecretHarness(t, withoutGrantRow())

		res := h.call(toolSetEnvVars, items(setItem(orgA, appOne, envSecretName, secretValue)))
		if resultText(res) != msgReconnect || len(h.fake.Requests()) != 0 {
			t.Errorf("result = %q, requests = %d", resultText(res), len(h.fake.Requests()))
		}

		requireNoLeak(t, h, []string{secretValue}, dump(t, res))
	})

	t.Run("read-only grant", func(t *testing.T) {
		t.Parallel()

		h := newSecretHarness(t, withGrant(readAll()))

		res := h.call(toolSetEnvVars, items(setItem(orgA, appOne, envSecretName, secretValue)))
		if resultText(res) != msgNotAvailable || len(h.fake.Requests()) != 0 {
			t.Errorf("result = %q, requests = %d", resultText(res), len(h.fake.Requests()))
		}

		requireNoLeak(t, h, []string{secretValue}, dump(t, res))
	})

	t.Run("ungranted application", func(t *testing.T) {
		t.Parallel()

		g := onlyGrant([]string{appOne}, nil)
		g.Access = writeAll().Access

		h := newSecretHarness(t, withGrant(g))

		res := h.call(toolSetEnvVars, items(setItem(orgA, ungranted, envSecretName, secretValue)))
		if !res.IsError || len(h.fake.Requests()) != 0 {
			t.Errorf("result = %q, requests = %d", resultText(res), len(h.fake.Requests()))
		}

		requireWholeRefusal(t, resultText(res), "item 0", msgNotGrantedResource)
		requireNoLeak(t, h, []string{secretValue}, dump(t, res))
	})

	t.Run("wrong organisation", func(t *testing.T) {
		t.Parallel()

		h := newSecretHarness(t)

		var out obj

		res := h.ok(toolSetEnvVars, items(setItem(orgB, appOne, envSecretName, secretValue)), &out)
		if r := resultsOf(t, out)[0]; r[keyError] != msgNotFound {
			t.Errorf("result = %v", r)
		}

		requireNoLeak(t, h, []string{secretValue}, dump(t, res))
	})

	t.Run("rate limited", func(t *testing.T) {
		t.Parallel()

		// The budget holds one call: the environment read and the write.
		h := newSecretHarness(t, withLimiter(limits.New(testRateBudget, 2)))
		h.ok(toolSetEnvVars, items(setItem(orgA, appOne, envSecretName, secretValue)), nil)

		res := h.call(toolSetEnvVars, items(setItem(orgA, appOne, envSecretName, secretValue)))
		if !strings.HasPrefix(resultText(res), msgRateLimitedPrefix) {
			t.Errorf("second call = %q", resultText(res))
		}

		requireNoLeak(t, h, []string{secretValue}, dump(t, res))
	})
}

func TestSetEnv_OnlyTheSecretToolsHideTheirArguments(t *testing.T) {
	t.Parallel()

	for _, spec := range NewServer(offlineDeps()).Specs() {
		// set_env_vars takes secret values; the database tools take statements that can hold some.
		if want := slices.Contains([]string{toolSetEnvVars, toolQueryPostgreSQL, toolQueryMySQL, toolQueryRedis}, spec.Name); spec.SensitiveInput != want {
			t.Errorf("%s: SensitiveInput = %v, want %v", spec.Name, spec.SensitiveInput, want)
		}
	}

	// Tools without the flag keep logging their arguments at debug.
	h := newBatchHarness(t, toolRollback, withLogLevel(slog.LevelDebug))
	h.ok(toolRollback, items(obj{argOrg: orgA, argApp: appOne, argCommit: batchCommitOK}), nil)

	if line := toolLine(t, h.logs, toolRollback); line["args"] == nil {
		t.Errorf("rollback line = %v, want its arguments at debug", line)
	}
}

// After set_env_vars writes a secret-looking variable, later log reads hide that
// value: the scrubber works from the application's current environment.
func TestSetEnv_LaterLogReadsHideTheWrittenValue(t *testing.T) {
	t.Parallel()

	lines := []string{"auth with " + secretValue + " accepted", "flag " + secondSecret, linePlain}
	h := newHarness(t, withGrant(writeAll()), withLogLevel(slog.LevelDebug), withFixture(logsFixture(lines, nil)), withOnlyTools(toolSetEnvVars, toolGetLogs))

	h.ok(toolSetEnvVars, items(
		setItem(orgA, appOne, envSecretName, secretValue),
		setItem(orgA, appOne, envPlainName, secondSecret),
	), nil)

	var out obj

	res := h.ok(toolGetLogs, logArgs(nil), &out)

	got := list(t, out, "lines")
	if len(got) != len(lines) {
		t.Fatalf("lines = %v", got)
	}

	if want := "auth with " + maskedValue + " accepted"; asString(got[0]["message"]) != want {
		t.Errorf("line 0 = %q, want %q: the written secret must be scrubbed", got[0]["message"], want)
	}

	// A name that does not look secret is not masked by name or by shape: the
	// scrubber keeps only what masking notes, which is a best-effort guarantee
	// documented in docs/security.md. A test that fails when this changes is the
	// reminder to update that documentation with it.
	if got[1]["message"] != lines[1] {
		t.Errorf("line 1 = %q, want %q: a variable with a plain name is scrubbed now, so docs/security.md must say so", got[1]["message"], lines[1])
	}

	if strings.Contains(dump(t, res), secretValue) {
		t.Errorf("the secret value is in the log answer: %s", dump(t, res))
	}
}

// A get_logs call caches the Scrubber built from the environment for a few
// seconds. A later write must not leave that Scrubber in place: the value just
// written is not in it, so the next read within the TTL would print the value.
func TestSetEnv_ScrubCacheIsDroppedAfterAWrite(t *testing.T) {
	t.Parallel()

	lines := []string{"auth with " + secretValue + " accepted", linePlain}
	h := newHarness(t, withGrant(writeAll()), withFixture(logsFixture(lines, nil)), withOnlyTools(toolSetEnvVars, toolGetLogs))

	// Fills the cache: the value is not in the environment yet, so it shows.
	var before obj

	h.ok(toolGetLogs, logArgs(nil), &before)

	if got := asString(list(t, before, "lines")[0]["message"]); got != lines[0] {
		t.Fatalf("setup: line 0 = %q, want %q (nothing to scrub yet)", got, lines[0])
	}

	h.ok(toolSetEnvVars, items(setItem(orgA, appOne, envSecretName, secretValue)), nil)

	var after obj

	res := h.ok(toolGetLogs, logArgs(nil), &after)

	if want := "auth with " + maskedValue + " accepted"; asString(list(t, after, "lines")[0]["message"]) != want {
		t.Errorf("line 0 after the write = %q, want %q", list(t, after, "lines")[0]["message"], want)
	}

	if strings.Contains(dump(t, res), secretValue) {
		t.Errorf("the value written a moment ago is in the log answer: %s", dump(t, res))
	}
}

// ---------------------------------------------------------------- delete

func TestDeleteEnv_RemovesTheVariableAndReturnsNames(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolDeleteEnvVars, withLogLevel(slog.LevelDebug))

	var out obj

	h.ok(toolDeleteEnvVars, items(
		obj{argOrg: orgA, argApp: appOne, argName: envVarA},
		obj{argOrg: orgA, argApp: appOne, argName: "NOT_THERE"},
	), &out)

	results := resultsOf(t, out)
	if results[0][keyStatus] != statusItemOK || results[0][argName] != envVarA {
		t.Errorf("result 0 = %v", results[0])
	}

	if results[1][keyStatus] != statusItemError || results[1][keyError] != msgEnvMissing {
		t.Errorf("result 1 = %v, want %q", results[1], msgEnvMissing)
	}

	if out["summary"] != "1 removed, 1 failed: item 1" {
		t.Errorf("summary = %v", out["summary"])
	}
}

// ---------------------------------------------------------------- rollback

func TestRollback_SendsTheCommitWithTheBuildCache(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolRollback)

	var out obj

	h.ok(toolRollback, items(
		obj{argOrg: orgA, argApp: appOne, argCommit: commitShort},
		obj{argOrg: orgA, argApp: appThree, argCommit: commitUpper},
	), &out)

	results := resultsOf(t, out)
	if results[0][argCommit] != commitShort || results[1][argCommit] != commitUpper || asString(results[0]["deployment_id"]) == "" {
		t.Errorf("results = %v", results)
	}

	if out["summary"] != "2 rolled back" {
		t.Errorf("summary = %v", out["summary"])
	}

	posts := fakeOps(h, opRedeploy)
	if len(posts) != 2 {
		t.Fatalf("%d redeploy requests", len(posts))
	}

	q0, _ := url.ParseQuery(posts[0].RawQuery)
	q1, _ := url.ParseQuery(posts[1].RawQuery)

	if q0.Get("commit") != commitShort || q0.Get("useCache") != "" || q1.Get("commit") != commitUpper || q1.Get("useCache") != "" {
		t.Errorf("queries = %q and %q", posts[0].RawQuery, posts[1].RawQuery)
	}
}

func TestRollback_AnApplicationRollsBackToOneCommitPerCall(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolRollback)

	var out obj

	h.ok(toolRollback, items(
		obj{argOrg: orgA, argApp: appOne, argCommit: batchCommitOK},
		obj{argOrg: orgA, argApp: appOne, argCommit: batchCommitWIP},
	), &out)

	results := resultsOf(t, out)
	if results[1][keyError] != msgItemDuplicatePrefix+"0" || len(fakeOps(h, opRedeploy)) != 1 {
		t.Errorf("results = %v", results)
	}
}

func TestRollback_AnInvalidCommitRefusesTheWholeCallOnItsOwn(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolRollback)

	for _, bad := range badRollbackItems() {
		// The tool's own check must answer, not the client's per-item refusal behind it.
		text := h.failText(toolRollback, items(obj{argOrg: orgA, argApp: appThree, argCommit: batchCommitOK}, bad))

		// An item without a commit field never reaches the tool: the schema refuses it.
		if _, has := bad[argCommit]; has && text != rollbackBatch.badInput {
			t.Errorf("commit item %v: refusal = %q, want the input refusal", bad, text)
		}
	}

	if n := len(h.fake.Requests()); n != 0 {
		t.Errorf("%d requests for refused calls", n)
	}
}

func TestRollback_OnlyThisToolHasACommitArgument(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()))

	tools, err := h.session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	var withCommit []string

	for _, tool := range tools.Tools {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}

		var schema any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}

		if hasKey(schema, argCommit) {
			withCommit = append(withCommit, tool.Name)
		}

		if hasKey(schema, "dry_run") {
			t.Errorf("%s offers dry_run", tool.Name)
		}
	}

	if !slices.Equal(withCommit, []string{toolRollback}) {
		t.Errorf("tools with a commit property = %v, want only %s", withCommit, toolRollback)
	}
}

// hasKey reports whether a JSON value holds an object key named key anywhere.
func hasKey(v any, key string) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if k == key || hasKey(child, key) {
				return true
			}
		}
	case []any:
		for _, child := range x {
			if hasKey(child, key) {
				return true
			}
		}
	}

	return false
}
