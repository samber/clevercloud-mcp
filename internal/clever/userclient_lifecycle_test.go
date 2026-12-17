package clever_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Every test here runs against the in-process fake (clevertest): no request ever
// leaves the machine, and no real Clever Cloud account is involved.

const (
	// runtimeNode is the runtime the fake serves.
	runtimeNode   = "node"
	orgAppsPath   = "/v2/organisations/" + orgA + "/applications"
	orgAddonsPath = "/v2/organisations/" + orgA + "/addons"
)

func validAppCreate() clever.ApplicationCreate {
	return clever.ApplicationCreate{
		Name: "new-api", Zone: zoneParis, InstanceType: runtimeNode, InstanceVariant: "variant_node",
		MinFlavor: "XS", MaxFlavor: "XS", MinInstances: 1, MaxInstances: 2,
	}
}

func validAddonCreate() clever.AddonCreate {
	return clever.AddonCreate{Name: "new-db", ProviderID: "postgresql-addon", Plan: "dev", Region: zoneParis}
}

// deleteGrant is a read-write grant over every organisation and resource, with
// the delete switch on.
func deleteGrant() grants.Grant {
	g := allGrant()
	g.DeleteEnabled = true

	return g
}

func billingGrant(access grants.Access) grants.Grant {
	g := allGrant()
	g.Access, g.BillingEnabled = access, true

	return g
}

func TestCreateApplication_CreatesAndReturnsIDAndName(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	u := h.user(allGrant())

	got, err := u.CreateApplication(context.Background(), orgA, validAppCreate())
	if err != nil {
		t.Fatal(err)
	}

	if got.ID == "" || got.Name != "new-api" {
		t.Fatalf("created = %+v", got)
	}

	apps, err := u.Applications(context.Background(), orgA)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.ContainsFunc(apps, func(a clever.Application) bool { return a.ID == got.ID }) {
		t.Fatalf("the new application %q is not listed: %+v", got.ID, apps)
	}

	// The body names the runtime and carries no environment.
	for _, r := range h.fake.Requests() {
		if r.Operation != "create_application" {
			continue
		}

		var body map[string]any
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatal(err)
		}

		if body["instanceType"] != runtimeNode || body["name"] != "new-api" || body["deploy"] != "git" {
			t.Fatalf("body = %v", body)
		}

		if _, ok := body["env"]; ok {
			t.Fatalf("a create must not send an environment: %v", body)
		}
	}
}

func TestCreateApplication_GrantRules(t *testing.T) {
	t.Parallel()

	selection := writeGrant([]string{appOne}, nil)
	readOnly := allGrant()
	readOnly.Access = grants.AccessRead

	tests := []struct {
		name  string
		grant grants.Grant
		org   string
		want  error
	}{
		{"read-only", readOnly, orgA, grants.ErrReadOnly},
		{"organisation outside", selection, orgB, grants.ErrOrgNotGranted},
		{caseZeroGrant, grants.Grant{}, orgA, grants.ErrOrgNotGranted},
		// A new application is in no list yet: a resource selection allows the create.
		{"under a resource selection", selection, orgA, nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)

			_, err := h.user(tc.grant).CreateApplication(context.Background(), tc.org, validAppCreate())
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if tc.want != nil && len(h.fake.Requests()) != 0 {
				t.Fatalf("a refused create sent %d request(s)", len(h.fake.Requests()))
			}
		})
	}
}

func TestCreateApplication_InvalidFieldsSendNothing(t *testing.T) {
	t.Parallel()

	mutations := map[string]func(*clever.ApplicationCreate){
		"empty name":            func(c *clever.ApplicationCreate) { c.Name = "" },
		"blank name":            func(c *clever.ApplicationCreate) { c.Name = "   " },
		"control char in name":  func(c *clever.ApplicationCreate) { c.Name = "a\nb" },
		"name too long":         func(c *clever.ApplicationCreate) { c.Name = strings.Repeat("a", 256) },
		"zone with a quote":     func(c *clever.ApplicationCreate) { c.Zone = `par"` },
		"empty runtime":         func(c *clever.ApplicationCreate) { c.InstanceType = "" },
		"variant with a space":  func(c *clever.ApplicationCreate) { c.InstanceVariant = "a b" },
		"bad flavor":            func(c *clever.ApplicationCreate) { c.MinFlavor = "x y" },
		"zero min instances":    func(c *clever.ApplicationCreate) { c.MinInstances = 0 },
		"negative min":          func(c *clever.ApplicationCreate) { c.MinInstances = -1 },
		"min above max":         func(c *clever.ApplicationCreate) { c.MinInstances, c.MaxInstances = 3, 2 },
		"max above the ceiling": func(c *clever.ApplicationCreate) { c.MaxInstances = 1 << 40 },
	}

	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			c := validAppCreate()
			mutate(&c)

			if _, err := h.user(allGrant()).CreateApplication(context.Background(), orgA, c); !errors.Is(err, grants.ErrInvalidRequest) {
				t.Fatalf("err = %v, want ErrInvalidRequest", err)
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Fatalf("an invalid create sent %d request(s)", n)
			}
		})
	}
}

// A create is never retried: a retry after a 5xx could create a second application.
func TestCreateApplication_IsNeverRetriedOnA5xx(t *testing.T) {
	t.Parallel()

	h := newHarness(t, clevertest.WithMethodStatus(http.MethodPost, orgAppsPath, http.StatusInternalServerError))

	if _, err := h.user(allGrant()).CreateApplication(context.Background(), orgA, validAppCreate()); err == nil {
		t.Fatal("expected an error")
	}

	posts := 0

	for _, r := range h.fake.Requests() {
		if r.Method == http.MethodPost && r.Path == orgAppsPath {
			posts++
		}
	}

	if posts != 1 {
		t.Fatalf("POSTs = %d, want 1", posts)
	}
}

func TestCreateAddon_CreatesAndReturnsThePublicID(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	u := h.user(allGrant())

	got, err := u.CreateAddon(context.Background(), orgA, validAddonCreate())
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(got.ID, "addon_") || got.Name != "new-db" {
		t.Fatalf("created = %+v", got)
	}

	list, err := u.Addons(context.Background(), orgA)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.ContainsFunc(list, func(a clever.Addon) bool { return a.ID == got.ID }) {
		t.Fatalf("the new add-on %q is not listed", got.ID)
	}
}

func TestCreateAddon_InvalidFieldsSendNothing(t *testing.T) {
	t.Parallel()

	mutations := map[string]func(*clever.AddonCreate){
		"empty name":     func(c *clever.AddonCreate) { c.Name = "" },
		"empty provider": func(c *clever.AddonCreate) { c.ProviderID = "" },
		"empty plan":     func(c *clever.AddonCreate) { c.Plan = "" },
		"bad region":     func(c *clever.AddonCreate) { c.Region = "p ar" },
		"too many options": func(c *clever.AddonCreate) {
			c.Options = map[string]string{}
			for i := range 17 {
				c.Options[strings.Repeat("k", i+1)] = "v"
			}
		},
		"empty option key": func(c *clever.AddonCreate) { c.Options = map[string]string{"": "v"} },
	}

	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			c := validAddonCreate()
			mutate(&c)

			if _, err := h.user(allGrant()).CreateAddon(context.Background(), orgA, c); !errors.Is(err, grants.ErrInvalidRequest) {
				t.Fatalf("err = %v, want ErrInvalidRequest", err)
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Fatalf("an invalid create sent %d request(s)", n)
			}
		})
	}
}

func TestDeleteApplication_NeedsTheDeleteSwitch(t *testing.T) {
	t.Parallel()

	readOnly := deleteGrant()
	readOnly.Access = grants.AccessRead

	unlisted := writeGrant([]string{appOne}, nil)
	unlisted.DeleteEnabled = true

	tests := []struct {
		name  string
		grant grants.Grant
		app   string
		// want is the refusal the wall must answer; nil lets the call through.
		want error
		// notFound expects the fake's 404 instead: the request was sent and refused upstream.
		notFound bool
	}{
		{"switch off", allGrant(), appTwo, grants.ErrDeleteDisabled, false},
		{"read-only with the switch", readOnly, appTwo, grants.ErrReadOnly, false},
		{"switch on", deleteGrant(), appTwo, nil, false},
		{"unlisted under a selection", unlisted, appTwo, grants.ErrResourceNotGranted, false},
		{"foreign application", deleteGrant(), appForgn, nil, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)

			err := h.user(tc.grant).DeleteApplication(context.Background(), orgA, tc.app)

			switch {
			case tc.notFound:
				if ce, ok := errors.AsType[*clever.Error](err); !ok || ce.Kind != clever.KindNotFound {
					t.Fatalf("err = %v, want a not-found error", err)
				}
			case tc.want == nil && err != nil:
				t.Fatalf("err = %v", err)
			case tc.want != nil && !errors.Is(err, tc.want):
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if tc.want != nil && len(h.fake.Requests()) != 0 {
				t.Fatalf("a refused delete sent %d request(s)", len(h.fake.Requests()))
			}
		})
	}
}

func TestDeleteApplication_RemovesIt(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	u := h.user(deleteGrant())

	if err := u.DeleteApplication(context.Background(), orgA, appTwo); err != nil {
		t.Fatal(err)
	}

	apps, err := u.Applications(context.Background(), orgA)
	if err != nil {
		t.Fatal(err)
	}

	if slices.ContainsFunc(apps, func(a clever.Application) bool { return a.ID == appTwo }) {
		t.Fatalf("%s is still listed after its deletion", appTwo)
	}
}

func TestDeleteAddon_ByPublicAndByRealID(t *testing.T) {
	t.Parallel()

	for _, id := range []string{addonTwo, addonTwoReal} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			u := h.user(deleteGrant())

			if err := u.DeleteAddon(context.Background(), orgA, id); err != nil {
				t.Fatal(err)
			}

			list, err := u.Addons(context.Background(), orgA)
			if err != nil {
				t.Fatal(err)
			}

			if slices.ContainsFunc(list, func(a clever.Addon) bool { return a.ID == addonTwo }) {
				t.Fatalf("%s is still listed", addonTwo)
			}
		})
	}
}

func TestDeleteAddon_RefusedWithoutTheSwitchOrOutsideTheSelection(t *testing.T) {
	t.Parallel()

	selection := writeGrant(nil, []string{addonOne})
	selection.DeleteEnabled = true

	tests := []struct {
		name  string
		grant grants.Grant
		id    string
		want  error
	}{
		{"switch off", allGrant(), addonTwo, grants.ErrDeleteDisabled},
		{"unlisted public id", selection, addonTwo, grants.ErrResourceNotGranted},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)

			if err := h.user(tc.grant).DeleteAddon(context.Background(), orgA, tc.id); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Fatalf("a refused delete sent %d request(s)", n)
			}
		})
	}
}

func TestRuntimes_ListsTheCatalog(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	// A catalog read needs a usable grant only, even a read-only selection.
	got, err := h.user(onlyGrant([]string{appOne}, nil)).Runtimes(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(got) == 0 || got[0].Type != runtimeNode || got[0].VariantID == "" || !got[0].Enabled {
		t.Fatalf("runtimes = %+v", got)
	}
}

func billingFixture() []clevertest.Org {
	orgs := fixture()
	orgs[0].Credits = clevertest.Credits{Prepaid: 42.5, Free: 7.25}
	orgs[0].Invoices = []clevertest.Invoice{
		{Number: "INV-3", Status: "PAID", Date: "2026-03-01", TotalExclTax: 30, TotalTax: 6},
		{Number: "INV-2", Status: "PAID", Date: "2026-02-01", TotalExclTax: 20, TotalTax: 4},
		{Number: "INV-1", Status: "PENDING", Date: "2026-01-01", TotalExclTax: 10, TotalTax: 2},
	}

	return orgs
}

func TestCredits_ReadsTheBalance(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, billingFixture())

	got, err := h.user(billingGrant(grants.AccessRead)).Credits(context.Background(), orgA)
	if err != nil {
		t.Fatal(err)
	}

	if got.Prepaid != 42.5 || got.Free != 7.25 || got.Currency != "EUR" {
		t.Fatalf("credits = %+v", got)
	}
}

func TestInvoices_ReadsAndCaps(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, billingFixture())
	u := h.user(billingGrant(grants.AccessRead))

	all, err := u.Invoices(context.Background(), orgA, 0)
	if err != nil {
		t.Fatal(err)
	}

	if len(all) != 3 || all[0].Number != "INV-3" || all[0].TotalExclTax != 30 {
		t.Fatalf("invoices = %+v", all)
	}

	two, err := u.Invoices(context.Background(), orgA, 2)
	if err != nil {
		t.Fatal(err)
	}

	if len(two) != 2 {
		t.Fatalf("limit 2 returned %d invoices", len(two))
	}
}

func TestBilling_GrantRules(t *testing.T) {
	t.Parallel()

	off := allGrant()

	selection := billingGrant(grants.AccessRead)
	selection.ResourceMode, selection.Apps = grants.ModeOnly, []string{appOne}

	otherOrg := billingGrant(grants.AccessRead)
	otherOrg.OrgMode, otherOrg.Orgs = grants.ModeOnly, []string{orgB}

	calls := map[string]func(*clever.UserClient, string) error{
		"credits": func(u *clever.UserClient, org string) error {
			_, err := u.Credits(context.Background(), org)
			return err
		},
		"invoices": func(u *clever.UserClient, org string) error {
			_, err := u.Invoices(context.Background(), org, 1)
			return err
		},
	}

	for name, call := range calls {
		t.Run(name+"/switch off", func(t *testing.T) {
			t.Parallel()

			h := newHarnessWith(t, billingFixture())

			if err := call(h.user(off), orgA); !errors.Is(err, grants.ErrBillingDisabled) {
				t.Fatalf("err = %v, want ErrBillingDisabled", err)
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Fatalf("a refused read sent %d request(s)", n)
			}
		})

		t.Run(name+"/organisation outside", func(t *testing.T) {
			t.Parallel()

			h := newHarnessWith(t, billingFixture())

			if err := call(h.user(otherOrg), orgA); !errors.Is(err, grants.ErrOrgNotGranted) {
				t.Fatalf("err = %v, want ErrOrgNotGranted", err)
			}
		})

		t.Run(name+"/allowed under a resource selection", func(t *testing.T) {
			t.Parallel()

			h := newHarnessWith(t, billingFixture())

			if err := call(h.user(selection), orgA); err != nil {
				t.Fatal(err)
			}
		})
	}
}
