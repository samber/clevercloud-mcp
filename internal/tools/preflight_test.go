package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/limits"
)

// itemZero labels the first item in the refusals the unit tests build.
const itemZero = "item 0"

// requireWholeRefusal fails unless text is the refusal of a call as a whole that
// names label with the given reason.
func requireWholeRefusal(t *testing.T, text, label, reason string) {
	t.Helper()

	if !strings.HasPrefix(text, msgPreflightRefusedPrefix) {
		t.Errorf("refusal = %q, want the prefix %q", text, msgPreflightRefusedPrefix)
	}

	if want := label + ": " + reason; !strings.Contains(text, want) {
		t.Errorf("refusal = %q, want it to contain %q", text, want)
	}
}

// refusalTokens runs a refused call and returns the tokens it took: what is
// missing from the burst once probeTool, one token a call, has drained the rest.
func refusalTokens(t *testing.T, h *harness, tool string, args obj, probeTool string) int {
	t.Helper()

	if text := h.failText(tool, args); !strings.HasPrefix(text, msgPreflightRefusedPrefix) {
		t.Fatalf("%s: %q, want a refusal as a whole", tool, text)
	}

	left := 0

	for range probeBudget {
		if h.call(probeTool, obj{}).IsError {
			break
		}

		left++
	}

	return probeBudget - left
}

// The three multi-item tools that do not go through runBatch (the batch tools
// have their own table in batch_tools_test.go) refuse a mixed call as a whole,
// with no request and no charge beyond the call's admission token.
func TestPreflight_MixedCallIsRefusedWithNothingSentOrCharged(t *testing.T) {
	t.Parallel()

	writeOne := onlyGrant([]string{appOne}, nil)
	writeOne.Access = grants.AccessWrite

	readOne := onlyGrant([]string{appOne}, nil)

	cases := []struct {
		name      string
		build     func(t *testing.T) *harness
		tool      string
		args      obj
		probeTool string
		label     string
		reason    string
	}{
		{
			name: "redeploy_applications",
			build: func(t *testing.T) *harness {
				t.Helper()

				return newHarness(t, withGrant(writeOne), withOnlyTools(toolRedeploy), withTools(testWriteTool(nil)), withLimiter(limits.New(testRateBudget, probeBudget)))
			},
			tool:      toolRedeploy,
			args:      items(item(orgA, appOne), item(orgA, appTwo)),
			probeTool: toolTestWrite, label: "item 1", reason: msgNotGrantedResource,
		},
		{
			name: "compare_environments",
			build: func(t *testing.T) *harness {
				t.Helper()

				return newCompositeHarness(t, toolCompareEnvironments, withGrant(readOne), withLimiter(limits.New(probeBudget, testRateBudget)), withOnlyTools(toolCompareEnvironments, toolListOrganisations))
			},
			tool: toolCompareEnvironments,
			// The first application is granted, the second is not: it must not be read.
			args:      compareArgs(nil),
			probeTool: toolListOrganisations, label: "application_b", reason: msgNotGrantedResource,
		},
		{
			name: "health_report",
			build: func(t *testing.T) *harness {
				t.Helper()

				return newCompositeHarness(t, toolHealthReport, withGrant(readOne), withLimiter(limits.New(probeBudget, testRateBudget)), withOnlyTools(toolHealthReport, toolListOrganisations))
			},
			tool:      toolHealthReport,
			args:      obj{argOrg: orgA, argAppIDs: []string{appOne, appTwo}},
			probeTool: toolListOrganisations, label: "application_ids entry 1", reason: msgNotGrantedResource,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := tc.build(t)

			text := h.failText(tc.tool, tc.args)
			requireWholeRefusal(t, text, tc.label, tc.reason)

			if n := len(h.fake.Requests()); n != 0 {
				t.Errorf("%d request(s) reached Clever Cloud, including for the granted item", n)
			}

			// A second harness measures the tokens: the first call above is the same.
			h2 := tc.build(t)
			if spent := refusalTokens(t, h2, tc.tool, tc.args, tc.probeTool); spent != 1 {
				t.Errorf("the refused call took %d token(s), want only the admission token", spent)
			}
		})
	}
}

// Under a read-only grant the preflight words the refusal like the wall: the
// registry gate hides write tools first, so this is reached only below it.
func TestCheckGrant_ReadOnlyGrantRefusesWrites(t *testing.T) {
	t.Parallel()

	ctx := context.WithValue(context.Background(), callStateKey{}, callState{userID: testUserID, grant: readAll()})

	err := checkGrant(ctx, grants.ClassWrite, []grantTarget{{label: itemZero, org: orgA, app: appOne}})
	if err == nil {
		t.Fatal("a write was allowed under a read-only grant")
	}

	requireWholeRefusal(t, err.Error(), itemZero, msgNotGrantedReadOnly)

	// A read of the same application is allowed.
	if err := checkGrant(ctx, grants.ClassRead, []grantTarget{{label: itemZero, org: orgA, app: appOne}}); err != nil {
		t.Errorf("read refused: %v", err)
	}
}

// Without the state of a call (a body called directly) the preflight steps aside;
// the client's wall still refuses each request.
func TestCheckGrant_NoCallStateIsNotChecked(t *testing.T) {
	t.Parallel()

	if err := checkGrant(context.Background(), grants.ClassWrite, []grantTarget{{label: itemZero, org: orgA, app: appOne}}); err != nil {
		t.Errorf("err = %v", err)
	}
}

// Reasons are grouped: several items refused for the same reason name it once.
func TestCheckGrant_GroupsItemsByReason(t *testing.T) {
	t.Parallel()

	g := onlyGrant([]string{appOne}, nil)
	g.Access = grants.AccessWrite
	ctx := context.WithValue(context.Background(), callStateKey{}, callState{userID: testUserID, grant: g})

	err := checkGrant(ctx, grants.ClassWrite, []grantTarget{
		{label: itemZero, org: orgA, app: appOne},
		{label: "item 1", org: orgA, app: appTwo},
		{label: "item 2", org: orgA, app: appThree},
		{label: "item 3", org: orgB, app: appForgn},
	})
	if err == nil {
		t.Fatal("no refusal")
	}

	requireWholeRefusal(t, err.Error(), "item 1, item 2", msgNotGrantedResource)
	requireWholeRefusal(t, err.Error(), "item 3", msgNotGrantedOrg)

	if strings.Count(err.Error(), msgNotGrantedResource) != 1 {
		t.Errorf("the resource reason is repeated: %q", err.Error())
	}
}
