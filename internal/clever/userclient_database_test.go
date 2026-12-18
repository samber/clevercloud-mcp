package clever_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	dbAddonPublic = "addon_db"
	dbAddonReal   = "postgresql_real_db"
	dbMySQLPublic = "addon_my"
	dbMySQLReal   = "mysql_real_my"
	dbRoPassword  = "ro-pass-1"
)

// dbOrgs holds a PostgreSQL add-on with a read-only user, a MySQL add-on with
// none, and a PostgreSQL add-on in another organisation.
func dbOrgs() []clevertest.Org {
	return []clevertest.Org{
		{
			ID: orgA, Name: "Acme",
			Addons: []clevertest.Addon{
				{
					ID: dbAddonPublic, RealID: dbAddonReal, Name: "db", Provider: "postgresql-addon",
					Env:           map[string]string{"POSTGRESQL_ADDON_PASSWORD": "owner-secret"},
					ReadOnlyUsers: []clevertest.ReadOnlyUser{{Username: "ro", Password: dbRoPassword}},
				},
				{ID: dbMySQLPublic, RealID: dbMySQLReal, Name: "my", Provider: "mysql-addon", Env: map[string]string{"MYSQL_ADDON_PASSWORD": "my-secret"}},
			},
		},
		{
			ID: orgB, Name: "Other",
			Addons: []clevertest.Addon{{ID: addonForgn, RealID: "postgresql_real_x", Name: "foreign-db", Provider: "postgresql-addon"}},
		},
	}
}

func dbGrant(mutate func(*grants.Grant)) grants.Grant {
	g := allGrant()
	mutate(&g)

	return g
}

func TestDatabaseAddon_ChecksTheEngineSwitchAndTheSelection(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	read, write, _ := grants.DatabaseClasses(grants.EnginePostgreSQL)

	tests := []struct {
		name  string
		grant grants.Grant
		class grants.Class
		org   string
		addon string
		want  error
	}{
		{"read allowed", dbGrant(func(g *grants.Grant) { g.PostgresRead = true }), read, orgA, dbAddonPublic, nil},
		{"read by the provider id", dbGrant(func(g *grants.Grant) { g.PostgresRead = true }), read, orgA, dbAddonReal, nil},
		{"read switch off", dbGrant(func(*grants.Grant) {}), read, orgA, dbAddonPublic, grants.ErrDatabaseDisabled},
		{"write switch off", dbGrant(func(g *grants.Grant) { g.PostgresRead = true }), write, orgA, dbAddonPublic, grants.ErrDatabaseWriteDisabled},
		{"write allowed", dbGrant(func(g *grants.Grant) { g.SetDatabase(grants.EnginePostgreSQL, true, true) }), write, orgA, dbAddonPublic, nil},
		{"write on a read-only connection", dbGrant(func(g *grants.Grant) {
			g.Access = grants.AccessRead
			g.SetDatabase(grants.EnginePostgreSQL, true, true)
		}), write, orgA, dbAddonPublic, grants.ErrReadOnly},
		{"add-on outside the selection", dbGrant(func(g *grants.Grant) {
			g.PostgresRead, g.ResourceMode, g.Addons = true, grants.ModeOnly, []string{dbMySQLPublic}
		}), read, orgA, dbAddonPublic, grants.ErrResourceNotGranted},
		{"organisation outside the selection", dbGrant(func(g *grants.Grant) {
			g.PostgresRead, g.OrgMode, g.Orgs = true, grants.ModeOnly, []string{orgB}
		}), read, orgA, dbAddonPublic, grants.ErrOrgNotGranted},
		// Clever Cloud answers 404 for an add-on of another organisation.
		{"add-on of another organisation", dbGrant(func(g *grants.Grant) { g.PostgresRead = true }), read, orgA, addonForgn, clever.ErrAddonLookup},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarnessWith(t, dbOrgs())
			u := h.user(tc.grant)

			a, err := u.DatabaseAddon(ctx, tc.org, tc.addon, tc.class)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, dbAddonPublic, a.ID)
			assert.Equal(t, "postgresql-addon", a.ProviderID)
			assert.Equal(t, dbAddonReal, a.RealID)
		})
	}
}

func TestDatabaseSecrets_AreCheckedAgainstTheClassAndNeverPrint(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	read, write, _ := grants.DatabaseClasses(grants.EnginePostgreSQL)

	h := newHarnessWith(t, dbOrgs())
	u := h.user(dbGrant(func(g *grants.Grant) { g.PostgresRead = true }))

	a, err := u.DatabaseAddon(ctx, orgA, dbAddonPublic, read)
	require.NoError(t, err)

	// The read class may fetch the owner's settings: the tool decides when to use them.
	secrets, err := u.DatabaseSecrets(ctx, orgA, a, read)
	require.NoError(t, err)
	assert.Equal(t, "owner-secret", secrets["POSTGRESQL_ADDON_PASSWORD"])

	for _, shown := range []string{fmt.Sprint(secrets), fmt.Sprintf("%v %+v %#v", secrets, secrets, secrets)} {
		assert.NotContains(t, shown, "owner-secret")
	}

	// A write class the grant lacks never reaches the add-on's environment.
	before := countOp(h.operations(), "addon_env")
	_, err = u.DatabaseSecrets(ctx, orgA, a, write)
	require.ErrorIs(t, err, grants.ErrDatabaseWriteDisabled)
	assert.Equal(t, before, countOp(h.operations(), "addon_env"))

	// Nor does a class that is not a database class.
	_, err = u.DatabaseSecrets(ctx, orgA, a, grants.ClassRead)
	require.ErrorIs(t, err, grants.ErrInvalidRequest)
}

func TestReadOnlyUser(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	pgRead, _, _ := grants.DatabaseClasses(grants.EnginePostgreSQL)
	myRead, _, _ := grants.DatabaseClasses(grants.EngineMySQL)

	grant := dbGrant(func(g *grants.Grant) { g.PostgresRead, g.MySQLRead = true, true })

	t.Run("uses a listed user", func(t *testing.T) {
		t.Parallel()

		h := newHarnessWith(t, dbOrgs())
		u := h.user(grant)

		a, err := u.DatabaseAddon(ctx, orgA, dbAddonPublic, pgRead)
		require.NoError(t, err)

		ro, err := u.ReadOnlyUser(ctx, orgA, a, grants.EnginePostgreSQL)
		require.NoError(t, err)
		assert.Equal(t, "ro", ro.Username)
		assert.Equal(t, dbRoPassword, ro.Password)
		assert.NotContains(t, fmt.Sprintf("%v %+v %#v", ro, ro, ro), dbRoPassword)
		assert.Equal(t, 0, countOp(h.operations(), "postgresql_create_readonly_user"))
	})

	t.Run("creates one when none is listed", func(t *testing.T) {
		t.Parallel()

		h := newHarnessWith(t, dbOrgs())
		u := h.user(grant)

		a, err := u.DatabaseAddon(ctx, orgA, dbMySQLPublic, myRead)
		require.NoError(t, err)

		ro, err := u.ReadOnlyUser(ctx, orgA, a, grants.EngineMySQL)
		require.NoError(t, err)
		assert.NotEmpty(t, ro.Username)
		assert.NotEmpty(t, ro.Password)
		assert.Equal(t, 1, countOp(h.operations(), "mysql_create_readonly_user"))

		// A second call finds the user it made.
		again, err := u.ReadOnlyUser(ctx, orgA, a, grants.EngineMySQL)
		require.NoError(t, err)
		assert.Equal(t, ro.Username, again.Username)
		assert.Equal(t, 1, countOp(h.operations(), "mysql_create_readonly_user"))
	})

	t.Run("fails closed when the provider has none", func(t *testing.T) {
		t.Parallel()

		orgs := dbOrgs()
		orgs[0].Addons[0].NoReadOnlyUsers = true

		h := newHarnessWith(t, orgs)
		u := h.user(grant)

		a, err := u.DatabaseAddon(ctx, orgA, dbAddonPublic, pgRead)
		require.NoError(t, err)

		_, err = u.ReadOnlyUser(ctx, orgA, a, grants.EnginePostgreSQL)
		require.ErrorIs(t, err, clever.ErrReadOnlyUnavailable)
	})

	t.Run("fails closed when the route fails", func(t *testing.T) {
		t.Parallel()

		h := newHarnessWith(t, dbOrgs(), clevertest.WithStatus("/v4/addon-providers/postgresql-addon/addons/"+dbAddonReal+"/read-only-users", 500))
		u := h.user(grant)

		a, err := u.DatabaseAddon(ctx, orgA, dbAddonPublic, pgRead)
		require.NoError(t, err)

		_, err = u.ReadOnlyUser(ctx, orgA, a, grants.EnginePostgreSQL)
		require.ErrorIs(t, err, clever.ErrReadOnlyUnavailable)
	})

	t.Run("redis has none", func(t *testing.T) {
		t.Parallel()

		h := newHarnessWith(t, dbOrgs())
		u := h.user(grant)

		a, err := u.DatabaseAddon(ctx, orgA, dbAddonPublic, pgRead)
		require.NoError(t, err)

		_, err = u.ReadOnlyUser(ctx, orgA, a, grants.EngineRedis)
		require.ErrorIs(t, err, clever.ErrReadOnlyUnavailable)
	})

	t.Run("refused by the grant before any provider request", func(t *testing.T) {
		t.Parallel()

		h := newHarnessWith(t, dbOrgs())
		open := h.user(grant)

		a, err := open.DatabaseAddon(ctx, orgA, dbAddonPublic, pgRead)
		require.NoError(t, err)

		off := h.user(dbGrant(func(g *grants.Grant) { g.MySQLRead = true }))
		_, err = off.ReadOnlyUser(ctx, orgA, a, grants.EnginePostgreSQL)
		require.ErrorIs(t, err, grants.ErrDatabaseDisabled)
		assert.False(t, errors.Is(err, clever.ErrReadOnlyUnavailable))
		assert.Equal(t, 0, countOp(h.operations(), "postgresql_readonly_users"))
	})

	t.Run("an add-on of another engine is not there", func(t *testing.T) {
		t.Parallel()

		h := newHarnessWith(t, dbOrgs())
		u := h.user(grant)

		a, err := u.DatabaseAddon(ctx, orgA, dbAddonPublic, pgRead)
		require.NoError(t, err)

		// The MySQL route with a PostgreSQL add-on's id: the provider answers 404.
		_, err = u.ReadOnlyUser(ctx, orgA, a, grants.EngineMySQL)
		require.ErrorIs(t, err, clever.ErrReadOnlyUnavailable)
	})
}
