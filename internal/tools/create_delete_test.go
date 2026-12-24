package tools

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	flavorsPath  = "/v2/products/flavors"
	costlyFlavor = `[{"name":"XS","available":true,"price":0.2,"gpus":0,"microservice":false,"nice":0,"cpuFactor":1,"memFactor":1,"machine_learning":false,"systemOverheadFactor":1,"mem":1024,"cpus":1}]`
	argAccept    = "accept_monthly_cost_eur"
	testZoneID   = "par"
	testProvider = "postgresql-addon"
	opCreateApp  = "create_application"
	opDeleteApp  = "delete_application"
	opDeleteAdd  = "delete_addon"
)

// newApp is a valid create_applications item: XS at most two instances.
func newApp(extra obj) obj {
	it := obj{
		argOrg: orgA, "name": "fresh", "zone": testZoneID, "runtime_type": "node", "runtime_variant": "variant_node",
		argMinFlavor: "XS", argMaxFlavor: "XS", "min_instances": 1, "max_instances": 2,
	}
	maps.Copy(it, extra)

	return it
}

func TestCreateApplications_CheapCreateGoesThrough(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(everythingOn()), withOnlyTools(toolCreateApplications))

	var out obj

	h.ok(toolCreateApplications, items(newApp(nil)), &out)

	res := resultsOf(t, out)[0]
	if res[keyStatus] != statusItemOK || asString(res["id"]) == "" {
		t.Fatalf("result = %v, want ok with the new id", res)
	}

	if n := len(fakeOps(h, opCreateApp)); n != 1 {
		t.Fatalf("%d create requests, want 1", n)
	}
}

func TestCreateApplications_CostGuard(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		extra    obj
		wantSent bool
	}{
		{"refused above 100 without acceptance", nil, false},
		{"refused when the accepted amount is lower", obj{argAccept: 50.0}, false},
		{"allowed when the estimate is accepted", obj{argAccept: 292.0}, true},
		{"refused at one instance too: 146 EUR", obj{"max_instances": 1}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// 0.2 EUR/h * 730 h * 2 instances = 292 EUR/month; one instance = 146, still above 100.
			h := newHarness(t, withGrant(everythingOn()), withOnlyTools(toolCreateApplications), withFake(clevertest.WithBody(flavorsPath, costlyFlavor)))

			var out obj

			h.ok(toolCreateApplications, items(newApp(tc.extra)), &out)

			sent := len(fakeOps(h, opCreateApp)) == 1

			if sent != tc.wantSent {
				t.Fatalf("create sent = %v, want %v; results %v", sent, tc.wantSent, out)
			}

			if !tc.wantSent {
				if msg := asString(resultsOf(t, out)[0][keyError]); !strings.Contains(msg, "accept_monthly_cost_eur") {
					t.Errorf("error = %q, want the guard text naming accept_monthly_cost_eur", msg)
				}
			}
		})
	}
}

func TestCreateApplications_UnknownPriceRefuses(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(everythingOn()), withOnlyTools(toolCreateApplications))

	var out obj

	h.ok(toolCreateApplications, items(newApp(obj{argMaxFlavor: "NOPE"})), &out)

	if n := len(fakeOps(h, opCreateApp)); n != 0 {
		t.Fatalf("%d create requests, want none when the price is unknown", n)
	}

	if res := resultsOf(t, out)[0]; res[keyStatus] != statusItemError {
		t.Fatalf("result = %v, want an error", res)
	}
}

func TestCreateApplications_JoinsAnOnlyTheseSelection(t *testing.T) {
	t.Parallel()

	g := everythingOn()
	g.ResourceMode, g.OrgMode, g.Orgs, g.Apps = grants.ModeOnly, grants.ModeOnly, []string{orgA}, []string{appOne}

	h := newHarness(t, withGrant(g), withOnlyTools(toolCreateApplications))

	var out obj

	h.ok(toolCreateApplications, items(newApp(nil)), &out)

	id := asString(resultsOf(t, out)[0]["id"])

	got, err := h.grants.GrantFor(t.Context(), testUserID, testClientID)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Contains(got.Apps, id) {
		t.Fatalf("grant apps = %v, want the new application %q added", got.Apps, id)
	}
}

func TestCreateAddons_CreatesWithACatalogPlan(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(everythingOn()), withOnlyTools(toolCreateAddons))

	var out obj

	h.ok(toolCreateAddons, items(obj{argOrg: orgA, "name": "db", "provider_id": testProvider, "plan": "plan_dev", "region": testZoneID}), &out)

	if res := resultsOf(t, out)[0]; res[keyStatus] != statusItemOK {
		t.Fatalf("result = %v, want ok", res)
	}

	if n := len(fakeOps(h, "create_addon")); n != 1 {
		t.Fatalf("%d create_addon requests, want 1", n)
	}
}

// TestCreateAddons_BillingNoteFollowsThePrice: the answer tells the assistant the
// add-on is billed only when its plan costs something, and says a free plan is free.
func TestCreateAddons_BillingNoteFollowsThePrice(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, plan  string
		wantNote    string
		forbiddenIn string
	}{
		{"free plan", "plan_dev", "free", "billed"},
		{"priced plan", "plan_pro", "billed from now on", "is free"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, withGrant(everythingOn()), withOnlyTools(toolCreateAddons))

			var out obj

			h.ok(toolCreateAddons, items(obj{argOrg: orgA, argName: "db", "provider_id": testProvider, "plan": tc.plan, "region": testZoneID}), &out)

			note := asString(out["note"])
			if !strings.Contains(note, tc.wantNote) {
				t.Errorf("note = %q, want it to contain %q", note, tc.wantNote)
			}

			if strings.Contains(note, tc.forbiddenIn) {
				t.Errorf("note = %q, must not contain %q", note, tc.forbiddenIn)
			}
		})
	}
}

func TestCreateAndDelete_HiddenWithoutTheirSwitches(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		g    grants.Grant
		tool string
	}{
		{"create hidden when read-only", readAll(), toolCreateApplications},
		{"delete hidden without its switch", writeAll(), toolDeleteApplications},
		{"delete addons hidden without its switch", writeAll(), toolDeleteAddons},
		{"credits hidden without billing", writeAll(), toolGetCredits},
		{"consumption hidden without billing", writeAll(), toolGetConsumption},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, withGrant(tc.g), withOnlyTools(tc.tool))

			if text := h.failText(tc.tool, items(newApp(nil))); text != msgNotAvailable {
				t.Errorf("text = %q, want %q", text, msgNotAvailable)
			}
		})
	}
}

func TestDelete_RemovesOnlyWhatIsNamed(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(everythingOn()), withOnlyTools(toolDeleteApplications, toolDeleteAddons))

	var out obj

	h.ok(toolDeleteApplications, items(item(orgA, appOne)), &out)

	reqs := fakeOps(h, opDeleteApp)
	if len(reqs) != 1 || reqs[0].Method != http.MethodDelete || !strings.HasSuffix(reqs[0].Path, "/"+appOne) {
		t.Fatalf("requests = %+v, want one DELETE of %s", reqs, appOne)
	}

	h.ok(toolDeleteAddons, items(obj{argOrg: orgA, argAddon: addonOne}), &out)

	if n := len(fakeOps(h, opDeleteAdd)); n != 1 {
		t.Fatalf("%d delete_addon requests, want 1", n)
	}
}

func TestDelete_RefusesAnUnselectedApplicationBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	g := everythingOn()
	g.ResourceMode, g.Apps = grants.ModeOnly, []string{appTwo}

	h := newHarness(t, withGrant(g), withOnlyTools(toolDeleteApplications))

	_ = h.failText(toolDeleteApplications, items(item(orgA, appOne)))

	if n := len(fakeOps(h, opDeleteApp)); n != 0 {
		t.Fatalf("%d delete requests, want none", n)
	}
}

func TestDescriptionsCarryTheSafetyRules(t *testing.T) {
	t.Parallel()

	srv := NewServer(offlineDeps())

	need := map[string][]string{
		toolCreateApplications: {"100 EUR per month", "accept_monthly_cost_eur", "permission"},
		toolCreateAddons:       {"100 EUR per month", "accept_monthly_cost_eur", "permission"},
		toolDeleteApplications: {"cannot be undone", "go-ahead"},
		toolDeleteAddons:       {"cannot be undone", "go-ahead"},
	}

	for _, spec := range srv.Specs() {
		for _, phrase := range need[spec.Name] {
			if !strings.Contains(spec.Description, phrase) {
				t.Errorf("%s description lacks %q", spec.Name, phrase)
			}
		}
	}
}

func TestGetCreditsAndInvoices(t *testing.T) {
	t.Parallel()

	fx := fixture()
	fx[1].Credits = clevertest.Credits{Prepaid: 12.5, Free: 2.5}

	h := newHarness(t, withGrant(everythingOn()), withFixture(fx), withOnlyTools(toolGetCredits, toolListInvoices))

	var out obj

	h.ok(toolGetCredits, items(obj{argOrg: orgA}), &out)

	if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemOK || asFloat(t, r["total_credit"]) != 15 {
		t.Fatalf("credits = %v, want total 15", r)
	}

	var inv obj

	h.ok(toolListInvoices, obj{argOrg: orgA}, &inv)

	if _, ok := inv["invoices"]; !ok {
		t.Fatalf("invoices output = %v", inv)
	}
}

func TestGetConsumption_ReportsHoursAndNeedsBothSwitches(t *testing.T) {
	t.Parallel()

	fx := fixture()
	fx[1].Apps[0].UsageSeconds = 7200

	h := newHarness(t, withGrant(everythingOn()), withFixture(fx), withOnlyTools(toolGetConsumption))

	var out obj

	h.ok(toolGetConsumption, obj{argItems: []obj{{argOrg: orgA, "resource_kind": kindApplication, "resource_id": appOne}}, "days": 7}, &out)

	if r := resultsOf(t, out)[0]; r[keyStatus] != statusItemOK || asFloat(t, r["hours"]) != 2 {
		t.Fatalf("consumption = %v, want 2 hours", r)
	}

	// Metrics off: the tool is visible (billing is on) but the wall refuses.
	g := everythingOn()
	g.MetricsEnabled = false
	h2 := newHarness(t, withGrant(g), withFixture(fx), withOnlyTools(toolGetConsumption))

	var out2 obj

	res := h2.call(toolGetConsumption, obj{argItems: []obj{{argOrg: orgA, "resource_kind": kindApplication, "resource_id": appOne}}})
	if !res.IsError {
		h2.ok(toolGetConsumption, obj{argItems: []obj{{argOrg: orgA, "resource_kind": kindApplication, "resource_id": appOne}}}, &out2)

		if r := resultsOf(t, out2)[0]; r[keyStatus] != statusItemError {
			t.Fatalf("consumption with metrics off = %v, want an error", r)
		}
	}
}

// A minimum size dearer than the maximum is refused before any request, and the
// estimate is made on the dearer of the two.
func TestCreateApplications_MinFlavorAboveMaxFlavorRefuses(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(everythingOn()), withOnlyTools(toolCreateApplications), withFake(clevertest.WithBody(flavorsPath, costCatalog)))

	var out obj

	// XXL (730 EUR a month) as the minimum, XS as the maximum: cheap by max_flavor alone.
	h.ok(toolCreateApplications, items(newApp(obj{argMinFlavor: sizeXXL, argMaxFlavor: "XS"})), &out)

	if n := len(fakeOps(h, opCreateApp)); n != 0 {
		t.Fatalf("%d create requests, want none", n)
	}

	if msg := asString(resultsOf(t, out)[0][keyError]); !strings.Contains(msg, "min_flavor") || !strings.Contains(msg, "example:") {
		t.Errorf("error = %q, want the min above max refusal with an example", msg)
	}
}

func TestCreateApplications_UnknownMinFlavorPriceRefuses(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(everythingOn()), withOnlyTools(toolCreateApplications), withFake(clevertest.WithBody(flavorsPath, costCatalog)))

	var out obj

	h.ok(toolCreateApplications, items(newApp(obj{argMinFlavor: "NOPE", argMaxFlavor: "XS"})), &out)

	if n := len(fakeOps(h, opCreateApp)); n != 0 {
		t.Fatalf("%d create requests, want none", n)
	}

	if msg := asString(resultsOf(t, out)[0][keyError]); !strings.Contains(msg, "could not be found") {
		t.Errorf("error = %q, want the unknown price refusal", msg)
	}
}

// Equal prices are fine: the estimate is the same either way.
func TestCreateApplications_EqualFlavorPricesGoThrough(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withGrant(everythingOn()), withOnlyTools(toolCreateApplications), withFake(clevertest.WithBody(flavorsPath, costCatalog)))

	var out obj

	h.ok(toolCreateApplications, items(newApp(obj{argMinFlavor: "XS", argMaxFlavor: "XS"})), &out)

	if n := len(fakeOps(h, opCreateApp)); n != 1 {
		t.Fatalf("%d create requests, want 1; %v", n, out)
	}
}
