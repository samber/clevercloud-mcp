package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/limits"
)

const (
	appThree   = "app_3"
	appFour    = "app_4"
	depWIP     = "dep_wip"
	depDone    = "dep_1"
	ungranted  = "app_ungranted"
	flavorsURL = "/v2/products/flavors"

	argDeploymentID = "deployment_id"
	argDomain       = "domain"
	argMinInst      = "min_instances"
	argMaxInst      = "max_instances"
	argMinFlavor    = "min_flavor"
	argMaxFlavor    = "max_flavor"

	keyResults = "results"
	keyError   = "error"

	domOld   = "old.example.com"
	domNew   = "new.example.org"
	domOther = "www.example.org"
	domBase  = "web.cleverapps.io"

	// A catalog with three sizes, one of them unavailable.
	flavorsBody = `[{"name":"XS","cpus":1,"mem":1024,"price":0.1,"available":true},{"name":"S","cpus":2,"mem":2048,"price":0.2,"available":true},{"name":"XL","cpus":8,"mem":8192,"price":1,"available":false}]`

	probeBudget = 64

	batchCommitOK  = "0123456789abcdef0123456789abcdef01234567"
	batchCommitWIP = "fedcba9876543210fedcba9876543210fedcba98"
	badSlashID     = "app/../x"
	envVarA        = "VAR_A"
	envVarB        = "VAR_B"
	goAhead        = "go-ahead"
)

// batchFixture is orgA with a running application carrying a deployment in
// progress and two domains, a second running one, two stopped ones; orgB with a
// foreign application.
func batchFixture() []clevertest.Org {
	return []clevertest.Org{
		{ID: testUserID, Name: "Me"},
		{
			ID: orgA, Name: moreOrgName,
			Apps: []clevertest.App{
				{
					ID: appOne, Name: moreAppName, Domains: []string{domBase, domOld},
					Env: map[string]string{envVarA: "a", envVarB: "b"},
					Deployments: []clevertest.Deployment{
						{UUID: depDone, State: "OK", Commit: batchCommitOK, Date: time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)},
						{UUID: depWIP, State: "WIP", Commit: batchCommitWIP, Date: time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)},
					},
				},
				{ID: appTwo, Name: compAppWorker, Stopped: true},
				{ID: appThree, Name: "api"},
				{ID: appFour, Name: "cron", Stopped: true},
			},
		},
		{ID: orgB, Name: compOrgOther, Apps: []clevertest.App{{ID: appForgn, Name: compAppForeign}}},
	}
}

// stoppedFixture is orgA with n stopped applications app_s00...
func stoppedFixture(n int) []clevertest.Org {
	apps := make([]clevertest.App, 0, n)
	for i := range n {
		apps = append(apps, clevertest.App{ID: fmt.Sprintf("app_s%02d", i), Name: fmt.Sprintf("s%02d", i), Stopped: true})
	}

	return []clevertest.Org{{ID: testUserID, Name: "Me"}, {ID: orgA, Name: moreOrgName, Apps: apps}}
}

func appRoute(app string) string { return "/v2/organisations/" + orgA + "/applications/" + app }

func instRoute(app string) string { return appRoute(app) + "/instances" }

// directFn runs a tool body directly, below the schema check.
type directFn func(ctx context.Context, s *Server, uc *clever.UserClient, raw []byte) ([]batchResult, int, error)

func direct[In, I any](f func(*Server, context.Context, *clever.UserClient, In) (batchOutput[I], error)) directFn {
	return func(ctx context.Context, s *Server, uc *clever.UserClient, raw []byte) ([]batchResult, int, error) {
		var in In
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, 0, err
		}

		out, err := f(s, ctx, uc, in)

		return out.Results, len(out.Remaining), err
	}
}

// batchCase is one batch tool with valid items and the route its write goes to.
type batchCase struct {
	tool string
	verb string
	// apps are two different applications the tool's items name (the second item
	// may share the first's application for tools keyed by more than that).
	mk func(org, app string, n int) obj
	// apps holds the application of item 0 and of item 1.
	apps [2]string
	// method and op are the write request; failPath its path for item 0.
	method, op string
	failPath   string
	perItem    int
	// fixed is what the standard two-item call costs once, besides perItem per
	// item: the env tools read the environment of the one application first.
	fixed    int
	maxItems int
	bad      string
	// want404 and want409 are the item errors for those answers of the write route.
	want404, want409 string
	run              directFn
	// badItems are single items the tool must refuse before any request.
	badItems func() []obj
	// sensitive marks a tool whose arguments carry secret values: the schema
	// refusals are a fixed text, and remaining holds what wantRemaining says.
	sensitive bool
	// wantRemaining is item n as `remaining` must return it; nil means as sent.
	wantRemaining func(n int) obj
}

func (tc batchCase) remainingItem(n int) obj {
	if tc.wantRemaining != nil {
		return tc.wantRemaining(n)
	}

	return tc.item(n)
}

func (tc batchCase) item(n int) obj { return tc.mk(orgA, tc.apps[n], n) }

func (tc batchCase) missing() obj { return tc.mk(orgA, missingApp, 0) }

func badAppIDs() []obj {
	return []obj{
		{argOrg: orgA, argApp: badSlashID},
		{argOrg: "", argApp: appOne},
		{argOrg: orgA},
		{argOrg: orgA, argApp: strings.Repeat("a", 129)},
	}
}

func batchCases() []batchCase {
	plain := func(org, app string, _ int) obj { return item(org, app) }

	return []batchCase{
		{
			tool: toolRestart, verb: "restarted", mk: plain, apps: [2]string{appOne, appThree}, method: http.MethodPost, op: opRedeploy,
			failPath: instRoute(appOne), perItem: 1, maxItems: maxRestartItems, bad: badAppItems(maxRestartItems),
			want404: msgNotFound, want409: msgUpstream, run: direct((*Server).restartApplications), badItems: badAppIDs,
		},
		{
			tool: toolStop, verb: "stopped", mk: plain, apps: [2]string{appOne, appThree}, method: http.MethodDelete, op: "stop_application",
			failPath: instRoute(appOne), perItem: 1, maxItems: maxStopItems, bad: badAppItems(maxStopItems),
			want404: msgNotFound, want409: msgUpstream, run: direct((*Server).stopApplications), badItems: badAppIDs,
		},
		{
			tool: toolStart, verb: "started", mk: plain, apps: [2]string{appTwo, appFour}, method: http.MethodPost, op: opRedeploy,
			failPath: instRoute(appTwo), perItem: startCallsPerItem, maxItems: maxStartItems, bad: badAppItems(maxStartItems),
			want404: msgNotFound, want409: msgUpstream, run: direct((*Server).startApplications), badItems: badAppIDs,
		},
		{
			tool: toolCancel, verb: "cancelled", apps: [2]string{appOne, appOne}, method: http.MethodDelete, op: "cancel_deployment",
			mk: func(org, app string, n int) obj {
				return obj{argOrg: org, argApp: app, argDeploymentID: []string{depWIP, depDone}[n]}
			},
			failPath: appRoute(appOne) + "/deployments/" + depWIP + "/instances", perItem: 1, maxItems: maxCancelItems, bad: cancelBatch.badInput,
			want404: msgCancelNotFound, want409: msgCancelRefused, run: direct((*Server).cancelDeployments),
			badItems: func() []obj {
				return []obj{
					{argOrg: orgA, argApp: appOne},
					{argOrg: orgA, argApp: appOne, argDeploymentID: "dep/../x"},
					{argOrg: orgA, argApp: appOne, argDeploymentID: ""},
				}
			},
		},
		{
			tool: toolScale, verb: "scaled", apps: [2]string{appOne, appThree}, method: http.MethodPut, op: "update_application",
			mk: func(org, app string, n int) obj {
				return obj{argOrg: org, argApp: app, argMaxInst: 2 + n}
			},
			failPath: appRoute(appOne), perItem: scaleCallsPerItem, fixed: scaleSharedCalls, maxItems: maxScaleItems, bad: msgBadScaleInput,
			want404: msgNotFound, want409: msgScaleRefused, run: direct((*Server).scaleApplications),
			badItems: func() []obj {
				return []obj{
					{argOrg: orgA, argApp: appOne},
					{argOrg: orgA, argApp: appOne, argMinInst: 0},
					{argOrg: orgA, argApp: appOne, argMaxInst: maxScaleInstances + 1},
					{argOrg: orgA, argApp: appOne, argMinInst: 3, argMaxInst: 2},
					{argOrg: orgA, argApp: appOne, argMaxFlavor: "x y"},
					{argOrg: orgA, argApp: appOne, argMaxFlavor: strings.Repeat("A", maxFlavorNameLen+1)},
					{argOrg: orgA, argApp: badSlashID, argMaxInst: 2},
				}
			},
		},
		{
			tool: toolAddDomains, verb: "added", apps: [2]string{appOne, appOne}, method: http.MethodPut, op: "put_vhost",
			mk: func(org, app string, n int) obj {
				return obj{argOrg: org, argApp: app, argDomain: []string{domNew, domOther}[n]}
			},
			failPath: appRoute(appOne) + "/vhosts/" + domNew, perItem: 1, maxItems: maxAddDomainItems, bad: badDomainItems(maxAddDomainItems),
			want404: msgNotFound, want409: msgDomainRefused, run: direct((*Server).addDomains), badItems: badDomains,
		},
		{
			tool: toolRemoveDomains, verb: "removed", apps: [2]string{appOne, appOne}, method: http.MethodDelete, op: "delete_vhost",
			mk: func(org, app string, n int) obj {
				return obj{argOrg: org, argApp: app, argDomain: []string{domOld, domBase}[n]}
			},
			failPath: appRoute(appOne) + "/vhosts/" + domOld, perItem: 1, maxItems: maxRemoveDomainItems, bad: badDomainItems(maxRemoveDomainItems),
			want404: msgDomainMissing, want409: msgDomainRefused, run: direct((*Server).removeDomains), badItems: badDomains,
		},
		{
			tool: toolSetEnvVars, verb: "set", apps: [2]string{appOne, appOne}, method: http.MethodPut, op: "put_env_var", sensitive: true,
			mk: func(org, app string, n int) obj { return setItem(org, app, envVarNames[n], secretValue) },
			wantRemaining: func(n int) obj {
				return obj{argOrg: orgA, argApp: appOne, argName: envVarNames[n]}
			},
			failPath: envRoute(appOne, envVarA), perItem: 1, fixed: 1, maxItems: maxSetEnvItems, bad: setEnvBatch.badInput,
			want404: msgNotFound, want409: msgEnvRefused, run: direct((*Server).setEnvVars), badItems: badSetItems,
		},
		{
			tool: toolDeleteEnvVars, verb: "removed", apps: [2]string{appOne, appOne}, method: http.MethodDelete, op: "delete_env_var",
			mk:       func(org, app string, n int) obj { return obj{argOrg: org, argApp: app, argName: envVarNames[n]} },
			failPath: envRoute(appOne, envVarA), perItem: 1, fixed: 1, maxItems: maxDeleteEnvItems, bad: deleteEnvBatch.badInput,
			want404: msgEnvMissing, want409: msgEnvRefused, run: direct((*Server).deleteEnvVars), badItems: badDeleteItems,
		},
		{
			tool: toolRollback, verb: "rolled back", apps: [2]string{appOne, appThree}, method: http.MethodPost, op: opRedeploy,
			mk:       func(org, app string, _ int) obj { return obj{argOrg: org, argApp: app, argCommit: batchCommitOK} },
			failPath: instRoute(appOne), perItem: 1, maxItems: maxRollbackItems, bad: rollbackBatch.badInput,
			want404: msgRollbackNotFound, want409: msgRollbackRefused, run: direct((*Server).rollbackApplications), badItems: badRollbackItems,
		},
	}
}

func badDomains() []obj {
	out := []obj{{argOrg: orgA, argApp: appOne}, {argOrg: orgA, argApp: badSlashID, argDomain: domNew}}

	for _, d := range badDomainNames() {
		out = append(out, obj{argOrg: orgA, argApp: appOne, argDomain: d})
	}

	return out
}

func badDomainNames() []string {
	return []string{
		"", " " + domNew, domNew + " ", "https://" + domNew, "http://" + domNew + "/", domNew + ":8080", domNew + "/path/", "*." + domNew,
		"WWW.Example.org", "localhost", "1.2.3.4", "-a.example.org", "a-.example.org", "a..example.org", ".example.org", "example.org.",
		"a_b.example.org", "bücher.example.org", strings.Repeat("a", maxDomainLabelLen+1) + ".org",
		strings.Repeat("a.", maxDomainLen/2) + "org", "a b.example.org", "x.example.org//",
	}
}

func newBatchHarness(t *testing.T, tool string, opts ...harnessOption) *harness {
	t.Helper()

	return newHarness(t, slices.Concat([]harnessOption{withGrant(writeAll()), withOnlyTools(tool), withFixture(batchFixture())}, opts)...)
}

// mutations are the requests that are not reads.
func mutations(h *harness) []clevertest.Recorded {
	var out []clevertest.Recorded

	for _, r := range h.fake.Requests() {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}

	return out
}

func requestsTo(h *harness, method, path string) int {
	n := 0

	for _, r := range h.fake.Requests() {
		if r.Method == method && r.Path == path {
			n++
		}
	}

	return n
}

func requestsOn(h *harness, app string) int {
	n := 0

	for _, r := range h.fake.Requests() {
		if strings.Contains(r.Path, "/applications/"+app) {
			n++
		}
	}

	return n
}

func resultsOf(t *testing.T, out obj) []obj {
	t.Helper()

	return list(t, out, keyResults)
}

func remainingOf(t *testing.T, out obj) []any {
	t.Helper()

	r, ok := out["remaining"].([]any)
	if !ok {
		t.Fatalf("remaining is %T in %v, want a list", out["remaining"], out)
	}

	return r
}

func TestBatch_HappyPath(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			h := newBatchHarness(t, tc.tool)

			var out obj

			h.ok(tc.tool, items(tc.item(0), tc.item(1)), &out)

			requireTwoOK(t, tc, out)

			n := 0

			for _, r := range fakeOps(h, tc.op) {
				if r.Method == tc.method && r.Status == http.StatusOK {
					n++
				}
			}

			if n != 2 {
				t.Errorf("%d %s %s requests, want 2", n, tc.method, tc.op)
			}
		})
	}
}

// requireTwoOK checks the answer of a call whose two items succeeded.
func requireTwoOK(t *testing.T, tc batchCase, out obj) {
	t.Helper()

	results := resultsOf(t, out)
	if len(results) != 2 || out["summary"] != "2 "+tc.verb || asFloat(t, out["succeeded"]) != 2 || asFloat(t, out["failed"]) != 0 || len(remainingOf(t, out)) != 0 {
		t.Fatalf("output = %v", out)
	}

	for i, r := range results {
		if r[keyStatus] != statusItemOK || asFloat(t, r["index"]) != float64(i) || asString(r[argApp]) == "" || asString(r[keyError]) != "" {
			t.Errorf("result %d = %v", i, r)
		}
	}

	if note := asString(out["note"]); !strings.Contains(note, "not atomic") {
		t.Errorf("note = %q, must not claim atomicity", note)
	}
}

func TestBatch_PartialFailureReportsPerItem(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			h := newBatchHarness(t, tc.tool)

			var out obj

			res := h.ok(tc.tool, items(tc.item(0), tc.missing(), tc.item(1)), &out)
			if res.IsError {
				t.Fatal("a failed item must not fail the call")
			}

			results := resultsOf(t, out)
			if len(results) != 3 || results[0][keyStatus] != statusItemOK || results[2][keyStatus] != statusItemOK {
				t.Fatalf("results = %v", results)
			}

			if results[1][keyStatus] != statusItemError || results[1][keyError] != tc.want404 || asString(results[1]["deployment_id"]) != "" {
				t.Errorf("failed item = %v, want error %q", results[1], tc.want404)
			}

			if want := "2 " + tc.verb + ", 1 failed: item 1"; out["summary"] != want {
				t.Errorf("summary = %v, want %q", out["summary"], want)
			}

			requireNoWriteTo(t, h, missingApp, tc.perItem+tc.fixed)
		})
	}
}

// requireNoWriteTo fails when a write to app succeeded or more than limit requests named it.
func requireNoWriteTo(t *testing.T, h *harness, app string, limit int) {
	t.Helper()

	if n := requestsOn(h, app); n > limit {
		t.Errorf("%d requests for the failing item, want at most %d", n, limit)
	}

	for _, m := range mutations(h) {
		if strings.Contains(m.Path, app) && m.Status == http.StatusOK {
			t.Errorf("a write to the missing application succeeded: %+v", m)
		}
	}
}

func TestBatch_OutOfTimeReturnsRemainingItems(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			// 20 s per clock read: item 0 starts (20 + 30 <= 50), item 1 does not.
			h := newBatchHarness(t, tc.tool, withClock(newSteppingClock(20*time.Second).now))

			var out obj

			h.ok(tc.tool, items(tc.item(0), tc.item(1)), &out)

			results, remaining := resultsOf(t, out), remainingOf(t, out)
			if len(results) != 1 || len(remaining) != 1 || results[0][keyStatus] != statusItemOK {
				t.Fatalf("results = %v, remaining = %v", results, remaining)
			}

			// Remaining holds the item as it was sent, so it can be sent again unchanged.
			got, _ := json.Marshal(remaining[0])
			want, _ := json.Marshal(tc.remainingItem(1))

			if string(got) != string(want) {
				t.Errorf("remaining item = %s, want %s", got, want)
			}

			if want := "1 " + tc.verb + ", 1 not attempted (out of time): see remaining"; out["summary"] != want {
				t.Errorf("summary = %v, want %q", out["summary"], want)
			}

			if n := len(h.fake.Requests()); n != tc.perItem+tc.fixed {
				t.Errorf("%d requests, want %d (item 0 only)", n, tc.perItem+tc.fixed)
			}
		})
	}
}

func TestBatch_NoGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			h := newBatchHarness(t, tc.tool, withoutGrantRow())

			if got := h.failText(tc.tool, items(tc.item(0))); got != msgReconnect {
				t.Errorf("call = %q, want %q", got, msgReconnect)
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Errorf("%d requests without a grant", n)
			}
		})
	}
}

func TestBatch_UngrantedItemRefusesTheWholeCall(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			g := onlyGrant([]string{tc.apps[0]}, nil)
			g.Access = grants.AccessWrite

			h := newBatchHarness(t, tc.tool, withGrant(g), withTools(testWriteTool(nil)), withLimiter(limits.New(testRateBudget, probeBudget)))

			// Item 0 is granted: it must not run while items 1 and 2 are refused.
			text := h.failText(tc.tool, items(tc.item(0), tc.mk(orgA, ungranted, 1), tc.mk(orgB, appForgn, 0)))

			requireWholeRefusal(t, text, "item 1", msgNotGrantedResource)
			requireWholeRefusal(t, text, "item 2", msgNotGrantedOrg)

			if strings.Contains(text, "item 0") {
				t.Errorf("the granted item 0 is named in the refusal: %q", text)
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Errorf("%d request(s) reached Clever Cloud for a refused call", n)
			}

			// The only token the call took is the admission token every call pays.
			left := 0

			for range probeBudget {
				if h.call(toolTestWrite, obj{}).IsError {
					break
				}

				left++
			}

			if spent := probeBudget - left; spent != 1 {
				t.Errorf("the refused call took %d write tokens, want only the admission token", spent)
			}
		})
	}
}

func TestBatch_WrongOrganisation(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			h := newBatchHarness(t, tc.tool)

			// The application exists, in another organisation: Clever Cloud answers 404.
			var out obj

			h.ok(tc.tool, items(tc.mk(orgB, tc.apps[0], 0)), &out)

			if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemError || r[keyError] != tc.want404 {
				t.Errorf("result = %v, want %q", r, tc.want404)
			}

			// A request may reach Clever Cloud (it answers 404); none may succeed.
			for _, m := range mutations(h) {
				if m.Status == http.StatusOK {
					t.Errorf("a write succeeded for a wrong organisation: %+v", m)
				}
			}
		})
	}
}

func TestBatch_ReadOnlyGrantNeverSeesOrReachesWriteTools(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			h := newBatchHarness(t, tc.tool, withGrant(readAll()), withTools(testWriteTool(nil)))

			if slices.Contains(toolNames(t, h.session), tc.tool) {
				t.Errorf("%s is listed to a read-only connection", tc.tool)
			}

			hidden := h.failText(tc.tool, items(tc.item(0)))
			unknown := h.failText("no_such_tool", obj{})

			if hidden != msgNotAvailable || unknown != msgNotAvailable {
				t.Errorf("hidden = %q, unknown = %q, want both %q", hidden, unknown, msgNotAvailable)
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Errorf("the fake saw %d requests, want 0", n)
			}

			// Below the registry gate the client's wall refuses each item too.
			uc, err := h.clients.Client(context.Background(), testUserID, readAll())
			if err != nil {
				t.Fatal(err)
			}

			raw, _ := json.Marshal(items(tc.item(0), tc.item(1)))

			results, _, err := tc.run(context.Background(), newServer(offlineDeps(), nil), uc, raw)
			if err != nil {
				t.Fatal(err)
			}

			for _, r := range results {
				if r.Status != statusItemError || r.Error != msgNotGrantedReadOnly {
					t.Errorf("result = %+v, want %q", r, msgNotGrantedReadOnly)
				}
			}

			if n := len(mutations(h)); n != 0 {
				t.Errorf("%d write requests under a read-only grant", n)
			}
		})
	}
}

func TestBatch_InvalidItemsAreRefusedBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			h := newBatchHarness(t, tc.tool)

			uc, err := h.clients.Client(context.Background(), testUserID, writeAll())
			if err != nil {
				t.Fatal(err)
			}

			for i, bad := range tc.badItems() {
				// A good item next to the bad one must not run either.
				h.failText(tc.tool, items(tc.item(0), bad))

				raw, _ := json.Marshal(items(tc.item(0), bad))

				_, _, err := tc.run(context.Background(), newServer(offlineDeps(), nil), uc, raw)
				if err == nil || err.Error() != tc.bad {
					t.Errorf("bad item %d %v: err = %v, want the input refusal", i, bad, err)
				}
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Errorf("%d requests for refused calls", n)
			}

			var example struct {
				Items []json.RawMessage `json:"items"`
			}

			raw := tc.bad[strings.Index(tc.bad, "example: ")+len("example: "):]
			if err := json.Unmarshal([]byte(raw), &example); err != nil || len(example.Items) != 1 {
				t.Errorf("the example %q is not a valid input: %v", raw, err)
			}
		})
	}
}

func TestBatch_ItemCountBounds(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			h := newBatchHarness(t, tc.tool)

			many := slices.Repeat([]obj{tc.item(0)}, tc.maxItems+1)

			// Through MCP the schema's maxItems refuses it first, with go-sdk's text.
			text := h.failText(tc.tool, obj{argItems: many})

			switch {
			case tc.sensitive:
				// The refusal of a tool that takes secret values is a fixed text.
				if text != msgInvalidSensitiveInput {
					t.Errorf("the schema refusal %q, want the fixed text", text)
				}
			case !strings.Contains(text, strconv.Itoa(tc.maxItems)):
				t.Errorf("the schema refusal %q does not name the limit %d", text, tc.maxItems)
			}

			h.failText(tc.tool, obj{argItems: []obj{}})

			uc, err := h.clients.Client(context.Background(), testUserID, writeAll())
			if err != nil {
				t.Fatal(err)
			}

			// The body keeps its own check for any caller that skips the schema.
			for name, its := range map[string][]obj{"over the max": many, "no items": {}} {
				raw, _ := json.Marshal(obj{argItems: its})

				if _, _, err := tc.run(context.Background(), newServer(offlineDeps(), nil), uc, raw); err == nil || err.Error() != tc.bad {
					t.Errorf("%s: err = %v", name, err)
				}
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Errorf("%d requests for refused calls", n)
			}
		})
	}
}

func TestBatch_SchemaStatesBoundsAndOffersNoDryRunOrCommit(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()))

	tools, err := h.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	byName := map[string]*mcp.Tool{}
	for _, tool := range tools.Tools {
		byName[tool.Name] = tool
	}

	for _, tc := range batchCases() {
		tool, found := byName[tc.tool]
		if !found {
			t.Errorf("%s is not listed to a write connection", tc.tool)

			continue
		}

		requireSchema(t, tc, tool)

		if !strings.Contains(tool.Description, writeWarning) {
			t.Errorf("%s: the description lacks the write warning", tc.tool)
		}
	}
}

func requireSchema(t *testing.T, tc batchCase, tool *mcp.Tool) {
	t.Helper()

	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}

	s := strings.ToLower(string(raw))
	if strings.Contains(s, "dry_run") || (strings.Contains(s, "commit") && tc.tool != toolRollback) {
		t.Errorf("%s: the input schema offers dry_run or commit: %s", tc.tool, raw)
	}

	var schema struct {
		Properties struct {
			Items struct {
				MinItems *int `json:"minItems"`
				MaxItems *int `json:"maxItems"`
			} `json:"items"`
		} `json:"properties"`
	}

	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}

	if got := schema.Properties.Items; got.MinItems == nil || *got.MinItems != minBatchItems || got.MaxItems == nil || *got.MaxItems != tc.maxItems {
		t.Errorf("%s: items bounds = %+v, want %d to %d", tc.tool, got, minBatchItems, tc.maxItems)
	}
}

func TestBatch_UpstreamAnswersAreMappedPerItemAndWritesNeverRetried(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		answers := []struct {
			code int
			want string
		}{
			{http.StatusNotFound, tc.want404},
			{http.StatusForbidden, msgForbidden},
			{http.StatusUnauthorized, msgReconnect},
			{http.StatusInternalServerError, msgUpstream},
			{http.StatusBadGateway, msgUpstream},
			{http.StatusConflict, tc.want409},
		}

		for _, a := range answers {
			t.Run(tc.tool+"/"+strconv.Itoa(a.code), func(t *testing.T) {
				t.Parallel()

				h := newBatchHarness(t, tc.tool, withFake(clevertest.WithMethodStatus(tc.method, tc.failPath, a.code)))

				var out obj

				h.ok(tc.tool, items(tc.item(0), tc.item(1)), &out)

				results := resultsOf(t, out)
				if results[0][keyStatus] != statusItemError || results[0][keyError] != a.want {
					t.Errorf("item 0 = %v, want error %q", results[0], a.want)
				}

				// A failed item never ends the call, whatever the cause.
				if results[1][keyStatus] != statusItemOK {
					t.Errorf("item 1 = %v, want ok", results[1])
				}

				// A write is never retried: one request, even after a 5xx.
				if n := requestsTo(h, tc.method, tc.failPath); n != 1 {
					t.Errorf("%d %s requests to the failing route, want exactly 1", n, tc.method)
				}
			})
		}
	}
}

func TestBatch_MalformedAnswers(t *testing.T) {
	t.Parallel()

	// The answer of a restart and a start carries the new deployment id.
	for _, tc := range batchCases()[:3:3] {
		if tc.tool == toolStop {
			continue
		}

		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			h := newBatchHarness(t, tc.tool, withFake(clevertest.WithBody(tc.failPath, "{nope")))

			var out obj

			h.ok(tc.tool, items(tc.item(0)), &out)

			if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemError || r[keyError] != msgUpstream {
				t.Errorf("result = %v, want %q", r, msgUpstream)
			}
		})
	}

	t.Run("scale: the settings read", func(t *testing.T) {
		t.Parallel()

		h := newBatchHarness(t, toolScale, withFake(clevertest.WithBody(appRoute(appOne), "{nope")))

		var out obj

		h.ok(toolScale, items(obj{argOrg: orgA, argApp: appOne, argMaxInst: 2}), &out)

		if r := resultsOf(t, out)[0]; r[keyError] != msgUpstream || len(mutations(h)) != 0 {
			t.Errorf("result = %v, writes = %d", r, len(mutations(h)))
		}
	})

	t.Run("stop: the answer is discarded", func(t *testing.T) {
		t.Parallel()

		h := newBatchHarness(t, toolStop, withFake(clevertest.WithBody(instRoute(appOne), "{nope")))

		var out obj

		h.ok(toolStop, items(item(orgA, appOne)), &out)

		if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemOK {
			t.Errorf("result = %v", r)
		}
	})
}

func TestBatch_DuplicatesAreRefusedAndPayNothing(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			args := items(tc.item(0), tc.item(0))

			tokens, requests := batchCost(t, tc, args)
			if want := tc.perItem + tc.fixed; tokens != want || requests != want {
				t.Errorf("tokens = %d, requests = %d, want %d for both: the duplicate sends and pays nothing", tokens, requests, want)
			}

			h := newBatchHarness(t, tc.tool)

			var out obj

			h.ok(tc.tool, args, &out)

			results := resultsOf(t, out)
			if results[0][keyStatus] != statusItemOK || results[1][keyStatus] != statusItemError || results[1][keyError] != msgItemDuplicatePrefix+"0" {
				t.Errorf("results = %v", results)
			}

			if want := "1 " + tc.verb + ", 1 failed: item 1"; out["summary"] != want {
				t.Errorf("summary = %v, want %q", out["summary"], want)
			}
		})
	}
}

// batchCost runs one call and returns the write tokens it spent and the requests
// that reached the fake. A test-only write tool takes one token per probe.
func batchCost(t *testing.T, tc batchCase, args obj, opts ...harnessOption) (tokens, requests int) {
	t.Helper()

	h := newBatchHarness(t, tc.tool, slices.Concat([]harnessOption{
		withTools(testWriteTool(nil)), withLimiter(limits.New(testRateBudget, probeBudget)),
	}, opts)...)
	h.ok(tc.tool, args, nil)

	requests = len(h.fake.Requests())
	left := 0

	for range probeBudget {
		if h.call(toolTestWrite, obj{}).IsError {
			break
		}

		left++
	}

	return probeBudget - left, requests
}

func TestBatch_ChargeEqualsPlannedEqualsRequests(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			tokens, requests := batchCost(t, tc, items(tc.item(0), tc.item(1)))
			if want := 2*tc.perItem + tc.fixed; tokens != want || requests != want {
				t.Errorf("tokens = %d, requests = %d, want %d for both", tokens, requests, want)
			}
		})
	}
}

func TestBatch_RateLimitedCallSendsNothing(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			// The budget holds exactly one two-item call.
			budget := 2*tc.perItem + tc.fixed
			h := newBatchHarness(t, tc.tool, withLimiter(limits.New(testRateBudget, budget)))
			h.ok(tc.tool, items(tc.item(0), tc.item(1)), nil)

			before := len(h.fake.Requests())

			if text := h.failText(tc.tool, items(tc.item(0), tc.item(1))); !strings.HasPrefix(text, msgRateLimitedPrefix) {
				t.Errorf("second call = %q, want a rate limit", text)
			}

			if n := len(h.fake.Requests()) - before; n != 0 {
				t.Errorf("%d requests after a refused charge", n)
			}
		})
	}
}

func TestBatch_CallBiggerThanTheBudgetIsRefusedNotUndercharged(t *testing.T) {
	t.Parallel()

	for _, tc := range batchCases() {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			// One request fewer than the two items need.
			budget := 2*tc.perItem + tc.fixed - 1
			h := newBatchHarness(t, tc.tool, withLimiter(limits.New(testRateBudget, budget)))

			text := h.failText(tc.tool, items(tc.item(0), tc.item(1)))
			if !strings.Contains(text, strconv.Itoa(budget)) || !strings.Contains(text, "items") {
				t.Errorf("refusal = %q, want an actionable text naming the budget %d", text, budget)
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Errorf("%d requests for a refused call", n)
			}
		})
	}
}

// The largest call a tool accepts fits the write budget with the pipeline's token.
func TestBatch_LargestCallFitsTheBudget(t *testing.T) {
	t.Parallel()

	cases := []struct {
		tool string
		fx   []clevertest.Org
		max  int
	}{
		{toolRestart, manyAppsFixture(maxRestartItems), maxRestartItems},
		{toolStop, manyAppsFixture(maxStopItems), maxStopItems},
		{toolStart, stoppedFixture(maxStartItems), maxStartItems},
	}

	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()

			// A bucket of exactly maxBatchTokens: the call must fit it whole.
			h := newHarness(t, withGrant(writeAll()), withOnlyTools(tc.tool), withFixture(tc.fx), withLimiter(limits.New(testRateBudget, maxBatchTokens)))

			its := make([]obj, 0, tc.max)

			for _, app := range tc.fx[1].Apps {
				its = append(its, item(orgA, app.ID))
			}

			var out obj

			h.ok(tc.tool, obj{argItems: its}, &out)

			if asFloat(t, out["succeeded"]) != float64(tc.max) {
				t.Errorf("output = %v", out)
			}

			if n := len(h.fake.Requests()); n > maxBatchTokens {
				t.Errorf("%d requests, more than the %d tokens a call may take", n, maxBatchTokens)
			}
		})
	}
}

func TestBatch_DescriptionsRouteBlindAssistants(t *testing.T) {
	t.Parallel()

	srv := NewServer(offlineDeps())
	want := map[string][]string{
		toolRestart:       {toolRedeploy, toolStart, goAhead, toolListOrganisations},
		toolStop:          {toolStart, toolCancel, goAhead, toolListOrganisations},
		toolStart:         {toolRestart, toolRedeploy, "SHOULD_BE_DOWN", toolListOrganisations},
		toolCancel:        {toolStop, toolRedeploy, toolListDeployments, goAhead, toolListOrganisations},
		toolScale:         {toolListScalers, "costs money", goAhead, toolListOrganisations},
		toolAddDomains:    {toolListDomains, toolRemoveDomains, "DNS", toolListOrganisations},
		toolRemoveDomains: {toolListDomains, toolAddDomains, goAhead, toolListOrganisations},
		toolSetEnvVars:    {toolListEnv, toolRedeploy, toolRestart, toolDeleteEnvVars, "write-only", "next deployment", goAhead, toolListOrganisations},
		toolDeleteEnvVars: {toolListEnv, toolSetEnvVars, toolRedeploy, goAhead, toolListOrganisations},
		toolRollback:      {toolListDeployments, toolGetDeployment, toolRedeploy, toolRestart, "commit", goAhead, toolListOrganisations},
	}

	for _, spec := range srv.Specs() {
		for _, s := range want[spec.Name] {
			if !strings.Contains(spec.Description, s) {
				t.Errorf("%s: the description lacks %q", spec.Name, s)
			}
		}

		delete(want, spec.Name)
	}

	if len(want) != 0 {
		t.Errorf("tools not registered: %v", want)
	}
}

// ---------------------------------------------------------------- restart

func TestRestart_SendsTheCurrentCommitWithTheCacheAndOnlyThat(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolRestart)

	var out obj

	h.ok(toolRestart, items(item(orgA, appOne)), &out)

	reqs := fakeOps(h, opRedeploy)
	if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].RawQuery != "" {
		t.Fatalf("requests = %+v, want one POST with no query (cache on, no commit)", reqs)
	}

	if asString(resultsOf(t, out)[0]["deployment_id"]) == "" {
		t.Errorf("output = %v, want the new deployment id", out)
	}
}

// ------------------------------------------------------------------ stop

func TestStop_UndeploysAndThenStartBringsItBack(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolStop, toolStart, toolListInstances), withFixture(batchFixture()))

	h.ok(toolStop, items(item(orgA, appOne)), nil)

	var inst obj

	h.ok(toolListInstances, appArgs(nil), &inst)

	if n := len(list(t, inst, "instances")); n != 0 {
		t.Errorf("%d instances after a stop", n)
	}

	var out obj

	h.ok(toolStart, items(item(orgA, appOne)), &out)

	if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemOK || asString(r["deployment_id"]) == "" {
		t.Errorf("start after stop = %v", r)
	}
}

// ----------------------------------------------------------------- start

func TestStart_RefusesAnApplicationThatIsNotStopped(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolStart)

	var out obj

	h.ok(toolStart, items(item(orgA, appOne), item(orgA, appTwo)), &out)

	results := resultsOf(t, out)
	if results[0][keyStatus] != statusItemError || results[0][keyError] != msgNotStopped {
		t.Errorf("running application = %v, want %q", results[0], msgNotStopped)
	}

	for _, name := range []string{toolRestart, toolRedeploy} {
		if !strings.Contains(msgNotStopped, name) {
			t.Errorf("the refusal does not name %s", name)
		}
	}

	if results[1][keyStatus] != statusItemOK {
		t.Errorf("stopped application = %v", results[1])
	}

	// The running application only cost its read: no POST reached it.
	if n := requestsTo(h, http.MethodPost, instRoute(appOne)); n != 0 {
		t.Errorf("%d POSTs to the running application", n)
	}

	if n := requestsTo(h, http.MethodPost, instRoute(appTwo)); n != 1 {
		t.Errorf("%d POSTs to the stopped application, want 1", n)
	}
}

func TestStart_UnknownStateIsRefused(t *testing.T) {
	t.Parallel()

	// An answer with no state: starting could restart a running application.
	body := `{"id":"` + appTwo + `","name":"worker","state":"","instance":{"type":"node","variant":{"slug":"node"},"minInstances":1,"maxInstances":1},"vhosts":[],"deployment":{"type":"GIT"}}`
	h := newBatchHarness(t, toolStart, withFake(clevertest.WithBody(appRoute(appTwo), body)))

	var out obj

	h.ok(toolStart, items(item(orgA, appTwo)), &out)

	if r := resultsOf(t, out)[0]; r[keyError] != msgStateUnknown {
		t.Errorf("result = %v, want %q", r, msgStateUnknown)
	}

	if n := len(mutations(h)); n != 0 {
		t.Errorf("%d writes for an unknown state", n)
	}
}

// ---------------------------------------------------------------- cancel

func TestCancel_ReportsUnknownAndFinishedDeployments(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolCancel)

	var out obj

	h.ok(toolCancel, items(
		obj{argOrg: orgA, argApp: appOne, argDeploymentID: depWIP},
		obj{argOrg: orgA, argApp: appOne, argDeploymentID: "dep_unknown"},
	), &out)

	results := resultsOf(t, out)
	if results[0][keyStatus] != statusItemOK || results[0]["deployment_id"] != depWIP {
		t.Errorf("result 0 = %v", results[0])
	}

	if results[1][keyError] != msgCancelNotFound {
		t.Errorf("result 1 = %v, want %q", results[1], msgCancelNotFound)
	}

	// The same deployment twice is a duplicate; another deployment of the same
	// application is not.
	h2 := newBatchHarness(t, toolCancel)

	h2.ok(toolCancel, items(
		obj{argOrg: orgA, argApp: appOne, argDeploymentID: depWIP},
		obj{argOrg: orgA, argApp: appOne, argDeploymentID: depDone},
		obj{argOrg: orgA, argApp: appOne, argDeploymentID: depWIP},
	), &out)

	results = resultsOf(t, out)
	if results[1][keyStatus] != statusItemOK || results[2][keyError] != msgItemDuplicatePrefix+"0" {
		t.Errorf("results = %v", results)
	}
}

// ----------------------------------------------------------------- scale

func scaleOne(extra obj) obj {
	it := obj{argOrg: orgA, argApp: appOne}
	maps.Copy(it, extra)

	return it
}

func TestScale_EchoesTheFinalLimits(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolScale, withFake(clevertest.WithBody(flavorsURL, flavorsBody)))

	var out obj

	h.ok(toolScale, items(
		// 3 instances of S: 438.01 EUR a month, above the guard's threshold, accepted.
		scaleOne(obj{argMinInst: 1, argMaxInst: 3, argMaxFlavor: "s", argAccept: 438.01}),
		obj{argOrg: orgA, argApp: appThree, argMinFlavor: "XS"},
	), &out)

	results := resultsOf(t, out)
	if results[0][keyStatus] != statusItemOK || results[1][keyStatus] != statusItemOK {
		t.Fatalf("results = %v", results)
	}

	first := sub(t, results[0], "scaling")
	// The flavor is echoed with the catalog's spelling; the unchanged minimum
	// flavor keeps its configured value.
	if asFloat(t, first["min_instances"]) != 1 || asFloat(t, first["max_instances"]) != 3 || first[argMaxFlavor] != "S" || first[argMinFlavor] != "XS" {
		t.Errorf("scaling 0 = %v", first)
	}

	// The second item changes only the minimum flavor: the instance bounds stay.
	second := sub(t, results[1], "scaling")
	if asFloat(t, second["min_instances"]) != 1 || asFloat(t, second["max_instances"]) != 1 || second[argMinFlavor] != "XS" {
		t.Errorf("scaling 1 = %v", second)
	}

	// The catalog is read once for the whole call.
	if n := requestsTo(h, http.MethodGet, flavorsURL); n != 1 {
		t.Errorf("%d catalog reads, want 1", n)
	}

	requireFirstPut(t, fakeOps(h, "update_application"))
}

// requireFirstPut checks the body of the first scale: the name, the new maximum and
// maximum flavor, and the minimum flavor it was not asked to change, sent back as read.
func requireFirstPut(t *testing.T, puts []clevertest.Recorded) {
	t.Helper()

	var body struct {
		Name         string  `json:"name"`
		MinInstances *int    `json:"minInstances"`
		MaxInstances *int    `json:"maxInstances"`
		MaxFlavor    *string `json:"maxFlavor"`
		MinFlavor    *string `json:"minFlavor"`
	}

	if len(puts) != 2 {
		t.Fatalf("%d PUTs, want 2", len(puts))
	}

	if err := json.Unmarshal(puts[0].Body, &body); err != nil || body.Name != moreAppName ||
		body.MaxInstances == nil || *body.MaxInstances != 3 || body.MinInstances == nil || *body.MinInstances != 1 ||
		body.MaxFlavor == nil || *body.MaxFlavor != "S" || body.MinFlavor == nil || *body.MinFlavor != "XS" {
		t.Errorf("PUT body = %s (%v), want the name, the new limits and the unchanged minimum flavor as read", puts[0].Body, err)
	}
}

// A scale changes the limits it names; every other setting of the application goes
// back unchanged in the PUT, and the fake resets any setting the body leaves out.
func TestScale_SendsBackEverySettingItWasNotAskedToChange(t *testing.T) {
	t.Parallel()

	fx := batchFixture()
	fx[1].Apps[0].Settings = clevertest.Settings{Description: "the shop", ForceHTTPS: "ENABLED", StickySessions: true, CancelOnPush: true, Branch: "release"}

	h := newBatchHarness(t, toolScale, withFixture(fx))

	h.ok(toolScale, items(scaleOne(obj{argMaxInst: 3})), nil)
	h.ok(toolScale, items(scaleOne(obj{argMaxInst: 4})), nil)

	puts := fakeOps(h, "update_application")
	if len(puts) != 2 {
		t.Fatalf("%d PUTs, want 2", len(puts))
	}

	for i, put := range puts {
		var body map[string]any
		if err := json.Unmarshal(put.Body, &body); err != nil {
			t.Fatalf("PUT %d body %s: %v", i, put.Body, err)
		}

		want := map[string]any{
			"name": moreAppName, "description": "the shop", "forceHttps": "ENABLED", "stickySessions": true,
			"cancelOnPush": true, "branch": "release", "minInstances": float64(1), "maxInstances": float64(3 + i),
		}

		for k, v := range want {
			if body[k] != v {
				t.Errorf("PUT %d: %s = %v, want %v (body %v)", i, k, body[k], v, body)
			}
		}
	}
}

func TestScale_UnknownFlavorListsTheValidOnes(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolScale, withFake(clevertest.WithBody(flavorsURL, flavorsBody)))

	var out obj

	// XL is in the catalog but not available; XXL is not in it.
	h.ok(toolScale, items(scaleOne(obj{argMaxFlavor: sizeXXL}), obj{argOrg: orgA, argApp: appThree, argMaxFlavor: "XL"}), &out)

	for _, r := range resultsOf(t, out) {
		e := asString(r[keyError])
		if r[keyStatus] != statusItemError || !strings.Contains(e, "valid names are XS, S") || strings.Contains(e, "XL,") || !strings.Contains(e, "example:") {
			t.Errorf("result = %v", r)
		}
	}

	if n := len(mutations(h)); n != 0 {
		t.Errorf("%d writes for unknown flavors", n)
	}
}

func TestScale_FlavorCatalogFailureOnlyAffectsFlavorItems(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolScale, withFake(clevertest.WithStatus(flavorsURL, http.StatusInternalServerError)))

	var out obj

	// The second item cannot raise the cost (no size, max_instances unchanged), so it needs no prices.
	h.ok(toolScale, items(scaleOne(obj{argMaxFlavor: "S"}), obj{argOrg: orgA, argApp: appThree, argMinInst: 1}), &out)

	results := resultsOf(t, out)
	if results[0][keyError] != msgFlavorsError || results[1][keyStatus] != statusItemOK {
		t.Errorf("results = %v", results)
	}

	if n := len(mutations(h)); n != 1 {
		t.Errorf("%d writes, want 1: only the item with no flavor", n)
	}
}

func TestScale_MinAboveMaxAfterMerging(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolScale)

	var out obj

	// The fixture application runs 1 to 1: a minimum of 3 alone is above the maximum.
	h.ok(toolScale, items(scaleOne(obj{argMinInst: 3})), &out)

	if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemError || !strings.Contains(asString(r[keyError]), "above max_instances") {
		t.Errorf("result = %v", r)
	}

	if n := len(mutations(h)); n != 0 {
		t.Errorf("%d writes for an impossible range", n)
	}
}

func TestScale_ChargesTheCatalogReadOnlyWhenPricesAreNeeded(t *testing.T) {
	t.Parallel()

	tc := batchCases()[4]

	cases := []struct {
		name string
		args obj
		want int
	}{
		{"minimum only: no price needed", items(scaleOne(obj{argMinInst: 1}), obj{argOrg: orgA, argApp: appThree, argMinInst: 1}), 2 * scaleCallsPerItem},
		{"max_instances: items plus the catalog", items(tc.item(0), tc.item(1)), 2*scaleCallsPerItem + scaleSharedCalls},
		{"one flavor: items plus the catalog", items(scaleOne(obj{argMaxFlavor: "XS"}), tc.item(1)), 2*scaleCallsPerItem + scaleSharedCalls},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			tokens, requests := batchCost(t, tc, c.args)
			if tokens != c.want || requests != c.want {
				t.Errorf("tokens = %d, requests = %d, want %d for both", tokens, requests, c.want)
			}
		})
	}
}

func TestScale_BoundaryValuesAreAccepted(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolScale)

	var out obj

	h.ok(toolScale, items(scaleOne(obj{argMinInst: minScaleInstances, argMaxInst: maxScaleInstances})), &out)

	if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemOK {
		t.Errorf("result = %v", r)
	}
}

// ------------------------------------------------------------- domains

func TestValidDomain(t *testing.T) {
	t.Parallel()

	for _, d := range []string{domNew, "a.b", "xn--bcher-kva.example", "a-b.c-d.example", "example.com/", "x1.example.io", strings.Repeat("a", maxDomainLabelLen) + ".org"} {
		if !validDomain(d) {
			t.Errorf("validDomain(%q) = false", d)
		}
	}

	for _, d := range badDomainNames() {
		if validDomain(d) {
			t.Errorf("validDomain(%q) = true", d)
		}
	}
}

func TestAddDomains_AddsAndIsIdempotent(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolAddDomains, toolListDomains), withFixture(batchFixture()))

	var out obj

	h.ok(toolAddDomains, items(obj{argOrg: orgA, argApp: appOne, argDomain: domNew}, obj{argOrg: orgA, argApp: appOne, argDomain: domOld}), &out)

	results := resultsOf(t, out)
	if results[0]["domain"] != domNew || results[0][keyStatus] != statusItemOK || results[1][keyStatus] != statusItemOK {
		t.Errorf("results = %v", results)
	}

	var domains obj

	h.ok(toolListDomains, appArgs(nil), &domains)

	got := []string{}
	for _, d := range list(t, domains, "domains") {
		got = append(got, asString(d["name"]))
	}

	if !slices.Contains(got, domNew) || !slices.Contains(got, domOld) || len(got) != 3 {
		t.Errorf("domains = %v", got)
	}
}

func TestRemoveDomains_ReportsADomainThatIsNotThere(t *testing.T) {
	t.Parallel()

	h := newBatchHarness(t, toolRemoveDomains)

	var out obj

	h.ok(toolRemoveDomains, items(
		obj{argOrg: orgA, argApp: appOne, argDomain: domOld},
		obj{argOrg: orgA, argApp: appOne, argDomain: "gone.example.org"},
	), &out)

	results := resultsOf(t, out)
	if results[0][keyStatus] != statusItemOK || results[1][keyError] != msgDomainMissing {
		t.Errorf("results = %v", results)
	}

	if want := "1 removed, 1 failed: item 1"; out["summary"] != want {
		t.Errorf("summary = %v, want %q", out["summary"], want)
	}
}

// ------------------------------------------------------------ engine

// Not parallel: the goroutine count is only stable while no parallel test runs.
func TestRunBatch_NoGoroutineLeakAndCancelMarksTheRestNotAttempted(t *testing.T) { //nolint:paralleltest // the goroutine count is only stable while no parallel test runs.
	bt := appBatch("done", "", 5, oneCall[appItem], errorHints{})
	its := []appItem{{orgA, "app_a"}, {orgA, "app_b"}, {orgA, "app_c"}}
	now := func() time.Time { return time.Unix(0, 0) }

	before := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ran := 0

	out, err := runBatch(ctx, now, bt, its, func(context.Context, int, appItem) (batchResult, error) {
		ran++

		cancel()

		return batchResult{}, fmt.Errorf("%w", context.Canceled)
	})
	if err != nil {
		t.Fatal(err)
	}

	if ran != 1 || len(out.Results) != 3 || len(out.Remaining) != 0 {
		t.Fatalf("ran = %d, results = %+v, remaining = %v", ran, out.Results, out.Remaining)
	}

	if want := msgCanceled + msgMaybeApplied; out.Results[0].Error != want {
		t.Errorf("item 0 error = %q, want %q", out.Results[0].Error, want)
	}

	for _, r := range out.Results[1:] {
		if r.Error != msgItemNotAttempted {
			t.Errorf("result = %+v, want %q", r, msgItemNotAttempted)
		}
	}

	if after := runtime.NumGoroutine(); after > before {
		t.Errorf("%d goroutines after, %d before: runBatch leaked", after, before)
	}
}

func TestRunBatch_NoSharedStateBetweenCalls(t *testing.T) {
	t.Parallel()

	bt := appBatch("done", "", 5, oneCall[appItem], errorHints{})
	now := func() time.Time { return time.Unix(0, 0) }

	for range 3 {
		out, err := runBatch(context.Background(), now, bt, []appItem{{orgA, appOne}}, func(context.Context, int, appItem) (batchResult, error) {
			return batchResult{}, nil
		})
		if err != nil || out.Succeeded != 1 || out.Summary != "1 done" || out.Remaining == nil {
			t.Fatalf("out = %+v, err = %v", out, err)
		}
	}
}
