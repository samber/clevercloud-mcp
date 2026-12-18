package clever

import (
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	// foreignOrgID is an organisation the grants below never name.
	foreignOrgID = "orga_foreign"
	// caseNoGrant names the table row that sends a nil grant.
	caseNoGrant = "no grant"
)

// switched returns a grant like grantOf with the billing and delete switches set.
func switched(access grants.Access, resources grants.Mode, billing, del bool) *grants.Grant {
	g := grantOf(access, true, resources)
	g.BillingEnabled, g.DeleteEnabled = billing, del

	return g
}

// wallCase is one grant a class is tried with: the error the wall must answer
// (nil to let the call through) and how many requests may reach the server.
type wallCase struct {
	name  string
	grant *grants.Grant
	want  error
	hits  int32
}

// runWallCases calls each operation of ops once per case with params and checks
// the wall's answer and the number of requests that reached the server.
func runWallCases(t *testing.T, ops []string, params map[string]string, cases []wallCase) {
	t.Helper()

	for _, name := range ops {
		op := opByName(t, name)

		for _, tc := range cases {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })

				err := callDo(t, c, op, callArgs{cred: testCred, grant: tc.grant, params: params})
				if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}

				if hits.Load() != tc.hits {
					t.Fatalf("hits = %d, want %d", hits.Load(), tc.hits)
				}
			})
		}
	}
}

func TestWall_BillingClass(t *testing.T) {
	t.Parallel()

	foreign := &grants.Grant{Access: grants.AccessRead, OrgMode: grants.ModeOnly, Orgs: []string{foreignOrgID}, ResourceMode: grants.ModeAll, BillingEnabled: true}

	runWallCases(t, []string{"get_credits", "list_invoices"}, map[string]string{orgParamV4: testOrgID}, []wallCase{
		{"switch off", switched(grants.AccessWrite, grants.ModeAll, false, true), grants.ErrBillingDisabled, 0},
		{caseNoGrant, nil, ErrNoGrant, 0},
		{"organisation outside", foreign, grants.ErrOrgNotGranted, 0},
		{"switch on, read-only", switched(grants.AccessRead, grants.ModeAll, true, false), nil, 1},
		// Billing is organisation-wide: a resource selection does not block it.
		{"switch on under a resource selection", switched(grants.AccessRead, grants.ModeOnly, true, false), nil, 1},
	})
}

func TestWall_CreateClass(t *testing.T) {
	t.Parallel()

	foreign := &grants.Grant{Access: grants.AccessWrite, OrgMode: grants.ModeOnly, Orgs: []string{foreignOrgID}, ResourceMode: grants.ModeAll}

	runWallCases(t, []string{"create_application", "create_addon"}, map[string]string{orgParamV2: testOrgID}, []wallCase{
		{"read-only", switched(grants.AccessRead, grants.ModeAll, true, true), grants.ErrReadOnly, 0},
		{caseNoGrant, nil, ErrNoGrant, 0},
		{"organisation outside", foreign, grants.ErrOrgNotGranted, 0},
		{"read-write", switched(grants.AccessWrite, grants.ModeAll, false, false), nil, 1},
		// A new resource is in nobody's list yet: a selection must not block the create.
		{"read-write under a resource selection", switched(grants.AccessWrite, grants.ModeOnly, false, false), nil, 1},
	})
}

func TestWall_DeleteClass(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		wallCase
		app string
	}{
		{wallCase{"switch off", switched(grants.AccessWrite, grants.ModeAll, true, false), grants.ErrDeleteDisabled, 0}, testAppID},
		{wallCase{"read-only wins over the switch", switched(grants.AccessRead, grants.ModeAll, true, true), grants.ErrReadOnly, 0}, testAppID},
		{wallCase{caseNoGrant, nil, ErrNoGrant, 0}, testAppID},
		{wallCase{"switch on", switched(grants.AccessWrite, grants.ModeAll, false, true), nil, 1}, testAppID},
		{wallCase{"listed under a selection", switched(grants.AccessWrite, grants.ModeOnly, false, true), nil, 1}, testAppID},
		{wallCase{"unlisted under a selection", switched(grants.AccessWrite, grants.ModeOnly, false, true), grants.ErrResourceNotGranted, 0}, "app_other"},
	} {
		runWallCases(t, []string{"delete_application"},
			map[string]string{orgParamV2: testOrgID, paramApp: tc.app}, []wallCase{tc.wallCase})
	}
}

// An add-on delete under a resource selection is refused before any lookup when
// its public id is not listed, like every other add-on route.
func TestWall_DeleteAddonUnderSelectionIsRefusedBeforeLookup(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
	g := switched(grants.AccessWrite, grants.ModeOnly, false, true)
	g.Addons = []string{"addon_listed"}

	err := callDo(t, c, opByName(t, "delete_addon"), callArgs{
		cred: testCred, grant: g, addons: newAddonCache(c.now),
		params: map[string]string{orgParamV2: testOrgID, paramAddon: "addon_unlisted"},
	})
	if !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Fatalf("err = %v, want ErrResourceNotGranted", err)
	}

	if hits.Load() != 0 {
		t.Fatalf("hits = %d, want 0: the refusal costs no request", hits.Load())
	}
}

func TestWallClass_NewSwitches(t *testing.T) {
	t.Parallel()

	if got := wallClass(grants.ErrBillingDisabled); got != classBillingDisabled {
		t.Fatalf("billing class = %q", got)
	}

	if got := wallClass(grants.ErrDeleteDisabled); got != classDeleteDisabled {
		t.Fatalf("delete class = %q", got)
	}

	for err, want := range map[error]string{
		grants.ErrS3ListDisabled:  classS3ListDisabled,
		grants.ErrS3GetDisabled:   classS3GetDisabled,
		grants.ErrS3WriteDisabled: classS3WriteDisabled,
	} {
		if got := wallClass(err); got != want {
			t.Fatalf("class of %v = %q, want %q", err, got, want)
		}
	}
}
