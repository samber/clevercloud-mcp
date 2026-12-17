package clever

import (
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// switched returns a grant like grantOf with the billing and delete switches set.
func switched(access grants.Access, resources grants.Mode, billing, del bool) *grants.Grant {
	g := grantOf(access, true, resources)
	g.BillingEnabled, g.DeleteEnabled = billing, del

	return g
}

func TestWall_BillingClass(t *testing.T) {
	t.Parallel()

	params := map[string]string{orgParamV4: testOrgID}
	other := &grants.Grant{Access: grants.AccessRead, OrgMode: grants.ModeOnly, Orgs: []string{"other"}, ResourceMode: grants.ModeAll, BillingEnabled: true}

	tests := []struct {
		name  string
		grant *grants.Grant
		want  error
		hits  int32
	}{
		{"switch off", switched(grants.AccessWrite, grants.ModeAll, false, true), grants.ErrBillingDisabled, 0},
		{"no grant", nil, ErrNoGrant, 0},
		{"organisation outside", other, grants.ErrOrgNotGranted, 0},
		{"switch on, read-only", switched(grants.AccessRead, grants.ModeAll, true, false), nil, 1},
		// Billing is organisation-wide: a resource selection does not block it.
		{"switch on under a resource selection", switched(grants.AccessRead, grants.ModeOnly, true, false), nil, 1},
	}

	for _, name := range []string{"get_credits", "list_invoices"} {
		op := opByName(t, name)

		for _, tc := range tests {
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

func TestWall_CreateClass(t *testing.T) {
	t.Parallel()

	params := map[string]string{orgParamV2: testOrgID}
	other := &grants.Grant{Access: grants.AccessWrite, OrgMode: grants.ModeOnly, Orgs: []string{"other"}, ResourceMode: grants.ModeAll}

	tests := []struct {
		name  string
		grant *grants.Grant
		want  error
		hits  int32
	}{
		{"read-only", switched(grants.AccessRead, grants.ModeAll, true, true), grants.ErrReadOnly, 0},
		{"no grant", nil, ErrNoGrant, 0},
		{"organisation outside", other, grants.ErrOrgNotGranted, 0},
		{"read-write", switched(grants.AccessWrite, grants.ModeAll, false, false), nil, 1},
		// A new resource is in nobody's list yet: a selection must not block the create.
		{"read-write under a resource selection", switched(grants.AccessWrite, grants.ModeOnly, false, false), nil, 1},
	}

	for _, name := range []string{"create_application", "create_addon"} {
		op := opByName(t, name)

		for _, tc := range tests {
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

func TestWall_DeleteClass(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		grant *grants.Grant
		app   string
		want  error
		hits  int32
	}{
		{"switch off", switched(grants.AccessWrite, grants.ModeAll, true, false), testAppID, grants.ErrDeleteDisabled, 0},
		{"read-only wins over the switch", switched(grants.AccessRead, grants.ModeAll, true, true), testAppID, grants.ErrReadOnly, 0},
		{"no grant", nil, testAppID, ErrNoGrant, 0},
		{"switch on", switched(grants.AccessWrite, grants.ModeAll, false, true), testAppID, nil, 1},
		{"listed under a selection", switched(grants.AccessWrite, grants.ModeOnly, false, true), testAppID, nil, 1},
		{"unlisted under a selection", switched(grants.AccessWrite, grants.ModeOnly, false, true), "app_other", grants.ErrResourceNotGranted, 0},
	}

	op := opByName(t, "delete_application")

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })

			err := callDo(t, c, op, callArgs{cred: testCred, grant: tc.grant, params: map[string]string{orgParamV2: testOrgID, paramApp: tc.app}})
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if hits.Load() != tc.hits {
				t.Fatalf("hits = %d, want %d", hits.Load(), tc.hits)
			}
		})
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
}
