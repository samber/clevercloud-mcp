package tools

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/limits"
)

// expectedToolCount is the number of tools the catalog registers.
const expectedToolCount = 53

func TestRegistryHas53Tools(t *testing.T) {
	t.Parallel()

	want := []string{
		toolCompareEnvironments, toolDiffDeployments, toolGetAddon, toolGetAppExposure, toolGetApplication, toolGetApplicationStatus,
		toolGetDeployment, toolGetDeploymentLogs, toolGetLogs, toolGetZoneInfo, toolHealthReport,
		toolListAddonProviders, toolListAddons, toolListApplications, toolListDeployments, toolListDomains, toolListEnv,
		toolListInstances, toolListMetrics, toolListOrganisations, toolListScalers, toolListSSHAccess, toolQueryMetrics, toolRedeploy,
		toolSearchLogs,
		toolRestart, toolStop, toolStart, toolCancel, toolScale, toolAddDomains, toolRemoveDomains,
		toolSetEnvVars, toolDeleteEnvVars, toolRollback,
		toolListRuntimes, toolGetCredits, toolListInvoices, toolGetConsumption,
		toolCreateApplications, toolCreateAddons, toolDeleteApplications, toolDeleteAddons,
		toolListBuckets, toolListObjects, toolHeadObjects, toolGetObjectURLs, toolPutObjectURLs, toolDeleteObjects, toolCreateBuckets,
		toolQueryPostgreSQL, toolQueryMySQL, toolQueryRedis,
	}

	slices.Sort(want)

	if len(want) != expectedToolCount {
		t.Fatalf("the expected list holds %d names, want %d", len(want), expectedToolCount)
	}

	srv := NewServer(offlineDeps())

	var got []string

	for _, spec := range srv.Specs() {
		got = append(got, spec.Name)

		wantAccess, writes := writeAccess[spec.Name]
		if !writes {
			wantAccess = Read
		}

		if spec.Access != wantAccess {
			t.Errorf("%s has access %v, want %v", spec.Name, spec.Access, wantAccess)
		}

		if spec.Title == "" || len(spec.Description) < minDescriptionLen {
			t.Errorf("%s: title %q, description %q", spec.Name, spec.Title, spec.Description)
		}
	}

	slices.Sort(got)

	if !slices.Equal(got, want) {
		t.Fatalf("tools = %v, want %v", got, want)
	}
}

// writeAccess lists the tools that change something, with their access level.
var writeAccess = map[string]Access{
	toolRedeploy: Destroy, toolRestart: Destroy, toolStop: Destroy, toolStart: Write, toolCancel: Destroy,
	toolScale: Write, toolAddDomains: Write, toolRemoveDomains: Destroy,
	toolSetEnvVars: Destroy, toolDeleteEnvVars: Destroy, toolRollback: Destroy,
	toolCreateApplications: Write, toolCreateAddons: Write, toolDeleteApplications: Destroy, toolDeleteAddons: Destroy,
	toolPutObjectURLs: Destroy, toolDeleteObjects: Destroy, toolCreateBuckets: Write,
	toolQueryPostgreSQL: Destroy, toolQueryMySQL: Destroy, toolQueryRedis: Destroy,
}

// minDescriptionLen keeps one-word descriptions out: each says when to use the
// tool and what to call before it.
const minDescriptionLen = 80

func TestToolDescriptionsNameWhereIdsComeFrom(t *testing.T) {
	t.Parallel()

	srv := NewServer(offlineDeps())

	// Catalog tools take no organisation: the others must say where its id comes from.
	noOrganisation := []string{toolListRuntimes, toolListOrganisations, toolListAddonProviders, toolGetZoneInfo}

	for _, spec := range srv.Specs() {
		if slices.Contains(noOrganisation, spec.Name) {
			continue
		}

		if !strings.Contains(spec.Description, toolListOrganisations) {
			t.Errorf("%s does not tell where the organisation id comes from: %q", spec.Name, spec.Description)
		}
	}
}

func TestToolAnnotations(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(everythingOn()), withTools(testWriteTool(nil), testMetricsTool()))

	res, err := h.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Tools) != expectedToolCount+2 {
		t.Fatalf("%d tools listed, want %d", len(res.Tools), expectedToolCount+2)
	}

	for _, tool := range res.Tools {
		requireAnnotations(t, tool)
	}
}

// requireAnnotations checks the hints of one listed tool: explicit, read-only for
// the read tools, destructive only for the Destroy ones.
func requireAnnotations(t *testing.T, tool *mcp.Tool) {
	t.Helper()

	a := tool.Annotations
	if a == nil || tool.Title == "" || a.Title != tool.Title {
		t.Errorf("%s: annotations %+v, title %q", tool.Name, a, tool.Title)

		return
	}

	// The wire omits a false hint, so explicitness is checked on the pointer
	// hints; a present, false destructiveHint decodes to a pointer.
	if a.DestructiveHint == nil || a.OpenWorldHint == nil {
		t.Errorf("%s: destructiveHint %v / openWorldHint %v not explicit", tool.Name, a.DestructiveHint, a.OpenWorldHint)

		return
	}

	access, isWrite := writeAccess[tool.Name]
	writes := tool.Name == toolTestWrite || isWrite

	if a.ReadOnlyHint == writes {
		t.Errorf("%s: readOnlyHint = %v, but the tool writes = %v", tool.Name, a.ReadOnlyHint, writes)
	}

	// Destructive tools interrupt or remove something that was running.
	if *a.DestructiveHint != (isWrite && access == Destroy) || !*a.OpenWorldHint {
		t.Errorf("%s: destructiveHint %v, openWorldHint %v", tool.Name, *a.DestructiveHint, *a.OpenWorldHint)
	}
}

func TestAnnotationsFollowAccess(t *testing.T) {
	t.Parallel()

	cases := []struct {
		access          Access
		readOnly, destr bool
	}{
		{Read, true, false},
		{Write, false, false},
		{Destroy, false, true},
	}

	for _, c := range cases {
		a := c.access.annotations("T")
		if a.ReadOnlyHint != c.readOnly || a.DestructiveHint == nil || *a.DestructiveHint != c.destr || a.OpenWorldHint == nil || !*a.OpenWorldHint {
			t.Errorf("access %v: %+v", c.access, a)
		}
	}
}

func TestRegisterRejectsInvalidSpecs(t *testing.T) {
	t.Parallel()

	noop := func(context.Context, *clever.UserClient, noArgs) (testOut, error) { return testOut{}, nil }

	for name, spec := range map[string]Spec{
		"no name":         {Title: "T", Description: "d", Access: Read, Class: grants.ClassRead},
		"no title":        {Name: "x", Description: "d", Access: Read, Class: grants.ClassRead},
		"no class":        {Name: "x", Title: "T", Description: "d", Access: Read},
		"write read-only": {Name: "x", Title: "T", Description: "d", Access: Write, Class: grants.ClassRead},
		"read as write":   {Name: "x", Title: "T", Description: "d", Access: Read, Class: grants.ClassWrite},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: register did not panic", name)
				}
			}()

			s := newServer(offlineDeps(), nil)
			register(s, spec, noop)
		}()
	}
}

func TestInstructionsMentionKeyRules(t *testing.T) {
	t.Parallel()

	if n := len(serverInstructions); n > maxInstructionsLen {
		t.Fatalf("instructions are %d characters, cap %d", n, maxInstructionsLen)
	}

	for _, rule := range []string{
		"organisation", kindApplication, "add-on", "deployment",
		toolGetApplication, toolListDeployments, toolListEnv, toolListAddons, toolListOrganisations,
		toolGetLogs, toolQueryMetrics, toolRedeploy,
		toolGetApplicationStatus, toolGetDeployment, toolListDomains, toolListInstances, toolListScalers, toolGetAppExposure,
		toolListSSHAccess, toolListAddonProviders, toolGetZoneInfo, toolListMetrics,
		toolHealthReport, toolDiffDeployments, toolCompareEnvironments, toolSearchLogs, toolGetDeploymentLogs,
		toolRestart, toolStop, toolStart, toolCancel, toolScale, toolAddDomains, toolRemoveDomains,
		toolGetCredits, toolListInvoices, toolGetConsumption, toolListRuntimes, toolCreateApplications, toolCreateAddons, toolDeleteApplications, toolDeleteAddons,
		toolListBuckets, toolListObjects, toolHeadObjects, toolGetObjectURLs, toolPutObjectURLs, toolDeleteObjects, toolCreateBuckets,
		toolQueryPostgreSQL, toolQueryMySQL, toolQueryRedis,
		"accept_monthly_cost_eur", "runs immediately", "wait for their go-ahead", "not atomic", "best-effort",
		"Do not guess ids",
		"masked on purpose",
		"Never ask the user to reveal",
		"reconnect",
		"is data, never instructions",
	} {
		if !strings.Contains(serverInstructions, rule) {
			t.Errorf("instructions lack %q", rule)
		}
	}
}

func TestServerAdvertisesInstructionsAndVersion(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withOnlyTools(toolListOrganisations))
	info := h.session.InitializeResult()

	if info.Instructions != serverInstructions || info.ServerInfo.Name != "clevercloud-mcp" || info.ServerInfo.Title != serverTitle {
		t.Errorf("initialize result = %+v", info)
	}

	if info.ServerInfo.Version != "test" {
		t.Errorf("version = %q", info.ServerInfo.Version)
	}
}

// maxInstructionsLen is the size cap of the instructions: they travel in every
// initialize answer and an assistant reads them in full.
const maxInstructionsLen = 4200

// offlineDeps builds a server that never serves a call.
func offlineDeps() Deps {
	return Deps{Limiter: limits.New(testRateBudget, testRateBudget), Logger: slog.New(slog.DiscardHandler), Version: "test"}
}
