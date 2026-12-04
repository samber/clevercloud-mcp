package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/limits"
)

const (
	argItems    = "items"
	argUseCache = "use_cache"

	opRedeploy = "redeploy_application"

	missingApp = "app_missing"
)

func item(org, app string) obj { return obj{argOrg: org, argApp: app} }

func items(its ...obj) obj { return obj{argItems: its} }

// fourDistinctItems names four different applications; the last is missing at
// Clever Cloud, which still costs its POST.
func fourDistinctItems() obj {
	return items(item(orgA, appOne), item(orgA, appTwo), item(orgB, appForgn), item(orgA, missingApp))
}

func TestRedeploy_RunsImmediatelyAndRecordsUseCache(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		useCache any
		want     string // the raw query of each POST
	}{
		{"default uses the cache", nil, ""},
		{"explicit true uses the cache", true, ""},
		{"false builds without the cache", false, "useCache=no"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy))

			args := items(item(orgA, appOne), item(orgA, appTwo))
			if tc.useCache != nil {
				args[argUseCache] = tc.useCache
			}

			var out obj

			h.ok(toolRedeploy, args, &out)

			requireRedeployPosts(t, fakeOps(h, opRedeploy), tc.want)
			requireAllRedeployed(t, out)
		})
	}
}

// requireRedeployPosts checks one successful POST per item, each with the given query.
func requireRedeployPosts(t *testing.T, reqs []clevertest.Recorded, wantQuery string) {
	t.Helper()

	if len(reqs) != 2 {
		t.Fatalf("%d redeploy requests, want one per item", len(reqs))
	}

	for _, r := range reqs {
		if r.Method != http.MethodPost || r.RawQuery != wantQuery || r.Status != http.StatusOK {
			t.Errorf("request %+v, want POST with query %q", r, wantQuery)
		}
	}
}

func requireAllRedeployed(t *testing.T, out obj) {
	t.Helper()

	results := list(t, out, "results")
	if len(results) != 2 || out["summary"] != "2 redeployed" || asFloat(t, out["succeeded"]) != 2 {
		t.Fatalf("output = %v", out)
	}

	for i, r := range results {
		if r["status"] != "ok" || asString(r["deployment_id"]) == "" || asFloat(t, r["index"]) != float64(i) {
			t.Errorf("result %d = %v", i, r)
		}
	}
}

func TestRedeploy_ReadOnlyGrantRefused(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(readAll()), withOnlyTools(toolRedeploy, toolListOrganisations))

	if slices.Contains(toolNames(t, h.session), toolRedeploy) {
		t.Error("redeploy_applications is listed to a read-only connection")
	}

	if got := h.failText(toolRedeploy, items(item(orgA, appOne))); got != msgNotAvailable {
		t.Errorf("refusal = %q, want %q", got, msgNotAvailable)
	}

	if n := len(h.fake.Requests()); n != 0 {
		t.Errorf("the fake saw %d requests, want 0", n)
	}

	// Below the registry gate the client's wall refuses each item too.
	uc, err := h.clients.Client(context.Background(), testUserID, readAll())
	if err != nil {
		t.Fatal(err)
	}

	out, err := redeploy(context.Background(), uc, redeployInput{Items: []redeployItem{{OrganisationID: orgA, ApplicationID: appOne}}})
	if err != nil {
		t.Fatal(err)
	}

	if out.Failed != 1 || out.Results[0].Error != msgNotGrantedReadOnly {
		t.Errorf("results = %+v", out.Results)
	}

	if n := len(fakeOps(h, opRedeploy)); n != 0 {
		t.Errorf("%d redeploy requests under a read-only grant", n)
	}
}

func TestRedeploy_PartialFailureReportsPerItem(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy))

	var out obj

	res := h.ok(toolRedeploy, items(item(orgA, appOne), item(orgA, missingApp), item(orgA, appTwo)), &out)
	if res.IsError {
		t.Fatal("a failed item must not fail the call")
	}

	results := list(t, out, "results")
	if len(results) != 3 {
		t.Fatalf("results = %v", results)
	}

	if results[0]["status"] != "ok" || results[2]["status"] != "ok" {
		t.Errorf("results = %v", results)
	}

	if results[1]["status"] != "error" || results[1]["error"] != msgNotFound || asString(results[1]["deployment_id"]) != "" {
		t.Errorf("failed item = %v", results[1])
	}

	if want := "2 redeployed, 1 failed: item 1"; out["summary"] != want {
		t.Errorf("summary = %v, want %q", out["summary"], want)
	}

	// A failed POST is never repeated.
	count := 0

	for _, r := range fakeOps(h, opRedeploy) {
		if strings.Contains(r.Path, missingApp) {
			count++
		}
	}

	if count != 1 {
		t.Errorf("%d POSTs for the failing item, want exactly 1", count)
	}
}

func TestRedeploy_ForeignAppRefusedPerItem(t *testing.T) {
	t.Parallel()

	g := onlyGrant([]string{appOne}, nil)
	g.Access = writeAll().Access

	h := newHarness(t, withGrant(g), withOnlyTools(toolRedeploy))

	var out obj

	h.ok(toolRedeploy, items(item(orgA, appOne), item(orgA, appTwo), item(orgB, appForgn)), &out)

	results := list(t, out, "results")
	if results[0]["status"] != "ok" || results[1]["error"] != msgNotGrantedResource || results[2]["error"] != msgNotGrantedOrg {
		t.Fatalf("results = %v", results)
	}

	if n := len(fakeOps(h, opRedeploy)); n != 1 {
		t.Errorf("%d POSTs reached the fake, want only the granted one", n)
	}
}

func TestRedeploy_OverMaxItemsRefusedWithExample(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy))

	many := make([]obj, 0, maxRedeployItems+1)
	for range maxRedeployItems + 1 {
		many = append(many, item(orgA, appOne))
	}

	// Through MCP the schema's maxItems refuses it first, with go-sdk's own text
	// (it carries no example): that text must at least name the limit.
	if text := h.failText(toolRedeploy, obj{argItems: many}); !strings.Contains(text, strconv.Itoa(maxRedeployItems)) {
		t.Errorf("the schema refusal %q does not name the limit %d", text, maxRedeployItems)
	}

	h.failText(toolRedeploy, obj{argItems: []obj{}})

	if n := len(fakeOps(h, opRedeploy)); n != 0 {
		t.Errorf("%d POSTs for refused calls", n)
	}

	// The body keeps its own check, with a correct example, for any caller that
	// skips the schema.
	uc, err := h.clients.Client(context.Background(), testUserID, writeAll())
	if err != nil {
		t.Fatal(err)
	}

	for name, its := range map[string][]redeployItem{
		"over the max": slices.Repeat([]redeployItem{{OrganisationID: orgA, ApplicationID: appOne}}, maxRedeployItems+1),
		"empty":        nil,
		"empty id":     {{OrganisationID: orgA}},
	} {
		_, err := redeploy(context.Background(), uc, redeployInput{Items: its})
		if err == nil || err.Error() != msgBadRedeployInput {
			t.Errorf("%s: err = %v", name, err)
		}
	}

	var example struct {
		Items []redeployItem `json:"items"`
	}

	raw := msgBadRedeployInput[strings.Index(msgBadRedeployInput, "example: ")+len("example: "):]
	if err := json.Unmarshal([]byte(raw), &example); err != nil || len(example.Items) != 1 {
		t.Errorf("the example %q is not a valid input: %v", raw, err)
	}

	if n := len(fakeOps(h, opRedeploy)); n != 0 {
		t.Errorf("%d POSTs for refused calls", n)
	}
}

func TestRedeploy_NoCommitArgument(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy))

	tools, err := h.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tool := range tools.Tools {
		if tool.Name != toolRedeploy {
			continue
		}

		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}

		if strings.Contains(strings.ToLower(string(raw)), "commit") || strings.Contains(string(raw), "dry_run") {
			t.Errorf("the input schema offers a commit or dry_run argument: %s", raw)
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

		if got := schema.Properties.Items; got.MinItems == nil || *got.MinItems != minRedeployItems || got.MaxItems == nil || *got.MaxItems != maxRedeployItems {
			t.Errorf("items bounds = %+v, want %d to %d", got, minRedeployItems, maxRedeployItems)
		}

		return
	}

	t.Fatal("redeploy_applications not listed")
}

func TestRedeploy_ChargesOneWriteTokenPerItem(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy), withLimiter(limits.New(testRateBudget, 5)))

	// Four distinct applications: duplicates are not redeployed and pay nothing.
	h.ok(toolRedeploy, fourDistinctItems(), nil)

	// One token is left: a call of two items needs two.
	text := h.failText(toolRedeploy, items(item(orgA, appOne), item(orgA, appTwo)))
	if !strings.HasPrefix(text, msgRateLimitedPrefix) {
		t.Errorf("second call = %q, want a rate limit", text)
	}

	if n := len(fakeOps(h, opRedeploy)); n != 4 {
		t.Errorf("%d POSTs, want 4: the limited call must start nothing", n)
	}
}

func TestRedeploy_MoreItemsThanTheWriteBudgetRefused(t *testing.T) {
	t.Parallel()

	// A budget of 3 writes per minute cannot pay for 4 items: refusing is honest,
	// charging 3 and running 4 POSTs is not.
	const budget = 3

	h := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy), withLimiter(limits.New(testRateBudget, budget)))

	text := h.failText(toolRedeploy, fourDistinctItems())
	if !strings.Contains(text, strconv.Itoa(budget)) || !strings.Contains(text, "items") {
		t.Errorf("refusal = %q, want an actionable text naming the budget %d", text, budget)
	}

	if n := len(fakeOps(h, opRedeploy)); n != 0 {
		t.Errorf("%d POSTs for a refused call", n)
	}

	// Up to the budget still works (on a fresh bucket: the refused call spent a token).
	h2 := newHarness(t, withGrant(writeAll()), withOnlyTools(toolRedeploy), withLimiter(limits.New(testRateBudget, budget)))
	h2.ok(toolRedeploy, items(item(orgA, appOne), item(orgA, appTwo), item(orgA, appOne)), nil)
}
