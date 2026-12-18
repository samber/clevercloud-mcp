package grants_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// The organisations and add-on of the S3 table tests.
const (
	s3Org    = "orga_1"
	otherOrg = "orga_2"
	s3Addon  = "addon_1"
)

func addonRef(org, id string) grants.Ref { return grants.Ref{Org: org, Kind: grants.KindAddon, ID: id} }

// TestS3Classes pins each S3 class against its switch, the access level and the
// resource selection: the switch decides, a listed add-on is needed, and only the
// put and delete class also needs read-write access.
func TestS3Classes(t *testing.T) {
	t.Parallel()

	classes := []struct {
		class   grants.Class
		off     error
		enable  func(*grants.Grant)
		disable func(*grants.Grant)
		write   bool
	}{
		{grants.ClassS3List, grants.ErrS3ListDisabled, func(g *grants.Grant) { g.S3ListEnabled = true }, func(g *grants.Grant) { g.S3ListEnabled = false }, false},
		{grants.ClassS3Get, grants.ErrS3GetDisabled, func(g *grants.Grant) { g.S3GetEnabled = true }, func(g *grants.Grant) { g.S3GetEnabled = false }, false},
		{grants.ClassS3Write, grants.ErrS3WriteDisabled, func(g *grants.Grant) { g.S3WriteEnabled = true }, func(g *grants.Grant) { g.S3WriteEnabled = false }, true},
	}

	for _, c := range classes {
		t.Run("switch off", func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, grantWith(func(*grants.Grant) {}).Allows(c.class, addonRef(s3Org, s3Addon)), c.off)
		})

		t.Run("switch on", func(t *testing.T) {
			t.Parallel()
			assert.NoError(t, grantWith(c.enable).Allows(c.class, addonRef(s3Org, s3Addon)))
		})

		t.Run("other switches do not help", func(t *testing.T) {
			t.Parallel()

			// Every switch but this class's own is on.
			g := grantWith(func(g *grants.Grant) {
				g.MetricsEnabled, g.BillingEnabled, g.DeleteEnabled = true, true, true
				g.S3ListEnabled, g.S3GetEnabled, g.S3WriteEnabled = true, true, true
			})
			c.disable(&g)
			assert.ErrorIs(t, g.Allows(c.class, addonRef(s3Org, s3Addon)), c.off)
		})

		t.Run("read-only connection", func(t *testing.T) {
			t.Parallel()

			g := grantWith(func(g *grants.Grant) {
				c.enable(g)
				g.Access = grants.AccessRead
			})

			if c.write {
				assert.ErrorIs(t, g.Allows(c.class, addonRef(s3Org, s3Addon)), grants.ErrReadOnly)

				return
			}

			assert.NoError(t, g.Allows(c.class, addonRef(s3Org, s3Addon)))
		})

		t.Run("add-on outside the selection", func(t *testing.T) {
			t.Parallel()

			g := grantWith(func(g *grants.Grant) {
				c.enable(g)
				g.ResourceMode, g.Addons = grants.ModeOnly, []string{"addon_2"}
			})
			assert.ErrorIs(t, g.Allows(c.class, addonRef(s3Org, s3Addon)), grants.ErrResourceNotGranted)
		})

		t.Run("listed add-on", func(t *testing.T) {
			t.Parallel()

			g := grantWith(func(g *grants.Grant) {
				c.enable(g)
				g.ResourceMode, g.Addons = grants.ModeOnly, []string{s3Addon}
			})
			assert.NoError(t, g.Allows(c.class, addonRef(s3Org, s3Addon)))
		})

		t.Run("organisation outside the selection", func(t *testing.T) {
			t.Parallel()

			g := grantWith(func(g *grants.Grant) {
				c.enable(g)
				g.OrgMode, g.Orgs = grants.ModeOnly, []string{otherOrg}
			})
			assert.ErrorIs(t, g.Allows(c.class, addonRef(s3Org, s3Addon)), grants.ErrOrgNotGranted)
		})

		t.Run("org-level ref under a resource selection", func(t *testing.T) {
			t.Parallel()

			g := grantWith(func(g *grants.Grant) {
				c.enable(g)
				g.ResourceMode = grants.ModeOnly
			})
			assert.ErrorIs(t, g.Allows(c.class, orgRef(s3Org)), grants.ErrResourceNotGranted)
		})
	}
}
