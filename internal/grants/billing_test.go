package grants_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// otherOrg is an organisation the tests leave out of a selection.
const otherOrg = "orga_2"

func orgRef(id string) grants.Ref { return grants.Ref{Kind: grants.KindOrg, ID: id} }

func appRef(org, id string) grants.Ref { return grants.Ref{Org: org, Kind: grants.KindApp, ID: id} }

func grantWith(mutate func(*grants.Grant)) grants.Grant {
	g := grants.Grant{
		UserID: "user_1", ClientID: "client_1",
		Access: grants.AccessWrite, OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll,
	}
	mutate(&g)

	return g
}

func TestBillingClass(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		g    grants.Grant
		ref  grants.Ref
		want error
	}{
		{"switch off", grantWith(func(*grants.Grant) {}), orgRef("orga_1"), grants.ErrBillingDisabled},
		{"switch on", grantWith(func(g *grants.Grant) { g.BillingEnabled = true }), orgRef("orga_1"), nil},
		{"read-only connection with switch on", grantWith(func(g *grants.Grant) {
			g.Access, g.BillingEnabled = grants.AccessRead, true
		}), orgRef("orga_1"), nil},
		{"org outside selection", grantWith(func(g *grants.Grant) {
			g.BillingEnabled, g.OrgMode, g.Orgs = true, grants.ModeOnly, []string{otherOrg}
		}), orgRef("orga_1"), grants.ErrOrgNotGranted},
		{"allowed under a resource selection", grantWith(func(g *grants.Grant) {
			g.BillingEnabled, g.ResourceMode = true, grants.ModeOnly
		}), orgRef("orga_1"), nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, tc.g.Allows(grants.ClassBilling, tc.ref), tc.want)
		})
	}
}

func TestCreateClass(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		g    grants.Grant
		ref  grants.Ref
		want error
	}{
		{"read-only", grantWith(func(g *grants.Grant) { g.Access = grants.AccessRead }), orgRef("orga_1"), grants.ErrReadOnly},
		{"read-write", grantWith(func(*grants.Grant) {}), orgRef("orga_1"), nil},
		{"under a resource selection", grantWith(func(g *grants.Grant) { g.ResourceMode = grants.ModeOnly }), orgRef("orga_1"), nil},
		{"org outside selection", grantWith(func(g *grants.Grant) {
			g.OrgMode, g.Orgs = grants.ModeOnly, []string{otherOrg}
		}), orgRef("orga_1"), grants.ErrOrgNotGranted},
		{"inconsistent org ref", grantWith(func(*grants.Grant) {}), grants.Ref{Org: otherOrg, Kind: grants.KindOrg, ID: "orga_1"}, grants.ErrOrgNotGranted},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, tc.g.Allows(grants.ClassCreate, tc.ref), tc.want)
		})
	}
}

func TestDeleteClass(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		g    grants.Grant
		ref  grants.Ref
		want error
	}{
		{"switch off", grantWith(func(*grants.Grant) {}), appRef("orga_1", "app_1"), grants.ErrDeleteDisabled},
		{"switch on", grantWith(func(g *grants.Grant) { g.DeleteEnabled = true }), appRef("orga_1", "app_1"), nil},
		{"read-only wins over the switch", grantWith(func(g *grants.Grant) {
			g.Access, g.DeleteEnabled = grants.AccessRead, true
		}), appRef("orga_1", "app_1"), grants.ErrReadOnly},
		{"resource outside selection", grantWith(func(g *grants.Grant) {
			g.DeleteEnabled, g.ResourceMode, g.Apps = true, grants.ModeOnly, []string{"app_2"}
		}), appRef("orga_1", "app_1"), grants.ErrResourceNotGranted},
		{"listed resource", grantWith(func(g *grants.Grant) {
			g.DeleteEnabled, g.ResourceMode, g.Apps = true, grants.ModeOnly, []string{"app_1"}
		}), appRef("orga_1", "app_1"), nil},
		{"org-level ref under a resource selection", grantWith(func(g *grants.Grant) {
			g.DeleteEnabled, g.ResourceMode = true, grants.ModeOnly
		}), orgRef("orga_1"), grants.ErrResourceNotGranted},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, tc.g.Allows(grants.ClassDelete, tc.ref), tc.want)
		})
	}
}

func TestZeroGrantRefusesNewClasses(t *testing.T) {
	t.Parallel()

	for _, class := range []grants.Class{
		grants.ClassBilling, grants.ClassCreate, grants.ClassDelete,
		grants.ClassS3List, grants.ClassS3Get, grants.ClassS3Write,
	} {
		assert.Error(t, grants.Grant{}.Allows(class, orgRef("orga_1")))
	}
}
