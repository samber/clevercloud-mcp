package grants_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

func addonRef(org, id string) grants.Ref {
	return grants.Ref{Org: org, Kind: grants.KindAddon, ID: id}
}

func TestDatabaseClasses(t *testing.T) {
	t.Parallel()

	for _, engine := range grants.Engines {
		read, write, ok := grants.DatabaseClasses(engine)
		require.True(t, ok, engine)

		tests := []struct {
			name      string
			mutate    func(*grants.Grant)
			class     grants.Class
			wantError error
		}{
			{"read off", func(*grants.Grant) {}, read, grants.ErrDatabaseDisabled},
			{"read on", func(g *grants.Grant) { g.SetDatabase(engine, true, false) }, read, nil},
			{"read on, read-only connection", func(g *grants.Grant) {
				g.Access = grants.AccessRead
				g.SetDatabase(engine, true, false)
			}, read, nil},
			{"write needs the switch", func(g *grants.Grant) { g.SetDatabase(engine, true, false) }, write, grants.ErrDatabaseWriteDisabled},
			{"write on", func(g *grants.Grant) { g.SetDatabase(engine, true, true) }, write, nil},
			{"write on but read-only connection", func(g *grants.Grant) {
				g.Access = grants.AccessRead
				g.SetDatabase(engine, true, true)
			}, write, grants.ErrReadOnly},
		}

		for _, tc := range tests {
			t.Run(string(engine)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				g := grantWith(tc.mutate)
				require.ErrorIs(t, g.Allows(tc.class, addonRef("orga_1", "addon_1")), tc.wantError)
			})
		}
	}
}

// One engine's switches never open another engine.
func TestDatabaseSwitchesAreIndependent(t *testing.T) {
	t.Parallel()

	g := grantWith(func(g *grants.Grant) { g.SetDatabase(grants.EnginePostgreSQL, true, true) })

	_, mysqlWrite, _ := grants.DatabaseClasses(grants.EngineMySQL)
	mysqlRead, _, _ := grants.DatabaseClasses(grants.EngineMySQL)
	redisRead, _, _ := grants.DatabaseClasses(grants.EngineRedis)

	require.ErrorIs(t, g.Allows(mysqlRead, addonRef("orga_1", "addon_1")), grants.ErrDatabaseDisabled)
	require.ErrorIs(t, g.Allows(mysqlWrite, addonRef("orga_1", "addon_1")), grants.ErrDatabaseWriteDisabled)
	require.ErrorIs(t, g.Allows(redisRead, addonRef("orga_1", "addon_1")), grants.ErrDatabaseDisabled)
}

// The add-on selection still applies on top of the engine switches.
func TestDatabaseClassHonoursTheSelection(t *testing.T) {
	t.Parallel()

	read, write, _ := grants.DatabaseClasses(grants.EnginePostgreSQL)

	g := grantWith(func(g *grants.Grant) {
		g.SetDatabase(grants.EnginePostgreSQL, true, true)
		g.ResourceMode, g.Addons = grants.ModeOnly, []string{"addon_1"}
	})

	assert.NoError(t, g.Allows(read, addonRef("orga_1", "addon_1")))
	assert.NoError(t, g.Allows(write, addonRef("orga_1", "addon_1")))
	require.ErrorIs(t, g.Allows(read, addonRef("orga_1", "addon_2")), grants.ErrResourceNotGranted)
	require.ErrorIs(t, g.Allows(write, addonRef("orga_1", "addon_2")), grants.ErrResourceNotGranted)

	// An organisation-level reference cannot reach the data of every add-on.
	require.ErrorIs(t, g.Allows(read, orgRef("orga_1")), grants.ErrResourceNotGranted)
	require.ErrorIs(t, g.Allows(write, orgRef("orga_1")), grants.ErrResourceNotGranted)

	g.OrgMode, g.Orgs = grants.ModeOnly, []string{otherOrg}
	require.ErrorIs(t, g.Allows(read, addonRef("orga_1", "addon_1")), grants.ErrOrgNotGranted)
}

func TestSetDatabaseNormalisesWriteWithoutRead(t *testing.T) {
	t.Parallel()

	var g grants.Grant

	g.SetDatabase(grants.EngineRedis, false, true)

	read, write := g.DatabaseSwitches(grants.EngineRedis)
	assert.True(t, read)
	assert.True(t, write)
}
