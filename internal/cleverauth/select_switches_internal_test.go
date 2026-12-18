package cleverauth

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// accessWrite is the form value of the read-write choice.
const accessWrite = string(grants.AccessWrite)

func TestParseSelection_BillingAndDeleteSwitches(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		form         url.Values
		wantBilling  bool
		wantDelete   bool
		wantAccessRW bool
	}{
		{"defaults are off", url.Values{}, false, false, false},
		{"billing box", url.Values{fieldBilling: {"on"}}, true, false, false},
		{"delete box on read-write", url.Values{fieldAccess: {accessWrite}, fieldDelete: {"on"}}, false, true, true},
		{"delete box on read-only is dropped", url.Values{fieldAccess: {"read"}, fieldDelete: {"on"}}, false, false, false},
		{"delete box with no access field is dropped", url.Values{fieldDelete: {"on"}}, false, false, false},
		{"empty box value is off", url.Values{fieldAccess: {accessWrite}, fieldDelete: {""}, fieldBilling: {""}}, false, false, true},
		{"both boxes", url.Values{fieldAccess: {accessWrite}, fieldDelete: {"on"}, fieldBilling: {"on"}}, true, true, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sel, err := parseSelection(tc.form)
			require.NoError(t, err)
			assert.Equal(t, tc.wantBilling, sel.billing)
			assert.Equal(t, tc.wantDelete, sel.delete)
			assert.Equal(t, tc.wantAccessRW, sel.access == grants.AccessWrite)
		})
	}
}

func TestSelectionGrant_CarriesSwitches(t *testing.T) {
	t.Parallel()

	sel, err := parseSelection(url.Values{fieldAccess: {accessWrite}, fieldDelete: {"on"}, fieldBilling: {"on"}})
	require.NoError(t, err)

	g, err := sel.grant("user_1", "client_1", account{})
	require.NoError(t, err)
	assert.True(t, g.BillingEnabled)
	assert.True(t, g.DeleteEnabled)

	off, err := parseSelection(url.Values{})
	require.NoError(t, err)

	g, err = off.grant("user_1", "client_1", account{})
	require.NoError(t, err)
	assert.False(t, g.BillingEnabled)
	assert.False(t, g.DeleteEnabled)
}

func TestViewOf_ShowsSwitchesAgainAfterRefusal(t *testing.T) {
	t.Parallel()

	var u Upstream

	first := u.viewOf("pending", "session", account{}, "", nil)
	assert.False(t, first.Billing)
	assert.False(t, first.Delete)

	sel := selection{access: grants.AccessWrite, orgMode: grants.ModeAll, resourceMode: grants.ModeAll, billing: true, delete: true}
	again := u.viewOf("pending", "session", account{}, "refused", &sel)
	assert.True(t, again.Billing)
	assert.True(t, again.Delete)
	assert.True(t, again.Write)
}

func TestParseSelection_S3Switches(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                         string
		form                         url.Values
		wantList, wantGet, wantWrite bool
	}{
		{"defaults are off", url.Values{}, false, false, false},
		{"list box", url.Values{fieldS3List: {"on"}}, true, false, false},
		{"get box", url.Values{fieldS3Get: {"on"}}, false, true, false},
		{"put and delete box on read-write", url.Values{fieldAccess: {accessWrite}, fieldS3Write: {"on"}}, false, false, true},
		{"put and delete box on read-only is dropped", url.Values{fieldAccess: {"read"}, fieldS3Write: {"on"}}, false, false, false},
		{"put and delete box with no access field is dropped", url.Values{fieldS3Write: {"on"}}, false, false, false},
		{"list and get stay on read-only", url.Values{fieldAccess: {"read"}, fieldS3List: {"on"}, fieldS3Get: {"on"}, fieldS3Write: {"on"}}, true, true, false},
		{"empty values are off", url.Values{fieldAccess: {accessWrite}, fieldS3List: {""}, fieldS3Get: {""}, fieldS3Write: {""}}, false, false, false},
		{"all three", url.Values{fieldAccess: {accessWrite}, fieldS3List: {"on"}, fieldS3Get: {"on"}, fieldS3Write: {"on"}}, true, true, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sel, err := parseSelection(tc.form)
			require.NoError(t, err)
			assert.Equal(t, tc.wantList, sel.s3List)
			assert.Equal(t, tc.wantGet, sel.s3Get)
			assert.Equal(t, tc.wantWrite, sel.s3Write)

			g, err := sel.grant("user_1", "client_1", account{})
			require.NoError(t, err)
			assert.Equal(t, tc.wantList, g.S3ListEnabled)
			assert.Equal(t, tc.wantGet, g.S3GetEnabled)
			assert.Equal(t, tc.wantWrite, g.S3WriteEnabled)
		})
	}
}

func TestViewOf_ShowsS3SwitchesAgainAfterRefusal(t *testing.T) {
	t.Parallel()

	var u Upstream

	first := u.viewOf("pending", "session", account{}, "", nil)
	assert.False(t, first.S3List || first.S3Get || first.S3Write)

	sel := selection{access: grants.AccessWrite, orgMode: grants.ModeAll, resourceMode: grants.ModeAll, s3List: true, s3Get: true, s3Write: true}
	again := u.viewOf("pending", "session", account{}, "refused", &sel)
	assert.True(t, again.S3List && again.S3Get && again.S3Write)
}

func TestSwitchesOn_NamesEveryEnabledSwitch(t *testing.T) {
	t.Parallel()

	assert.Empty(t, switchesOn(grants.Grant{}))
	assert.Equal(t, []string{"metrics", "billing", "delete", "s3_list", "s3_get", "s3_write"}, switchesOn(grants.Grant{
		MetricsEnabled: true, BillingEnabled: true, DeleteEnabled: true,
		S3ListEnabled: true, S3GetEnabled: true, S3WriteEnabled: true,
	}))
	assert.Equal(t, []string{"s3_get"}, switchesOn(grants.Grant{S3GetEnabled: true}))
}
