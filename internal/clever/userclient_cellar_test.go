package clever_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	cellarAddon     = "addon_cellar"
	cellarAddonReal = "real_cellar"
	cellarSecret    = "cellar-secret-value"
	cellarHost      = "cellar-c2.services.clever-cloud.com"
	cellarKeyID     = "KEYID"
	cellarOrgName   = "Acme"
	cellarClient    = "client_1"
	cellarPGEnvName = "POSTGRESQL_ADDON_URI"
	cellarPGEnvURI  = "postgres://u:p@h/db" //nolint:gosec // G101: a fake DSN for the not-a-Cellar test.
)

func cellarOrgs(env map[string]string) []clevertest.Org {
	return []clevertest.Org{{
		ID: orgA, Name: cellarOrgName,
		Addons: []clevertest.Addon{
			{ID: cellarAddon, RealID: cellarAddonReal, Name: "files", Provider: "cellar-addon", Env: env},
			{ID: addonOne, RealID: addonOneReal, Name: "db", Env: map[string]string{cellarPGEnvName: cellarPGEnvURI}},
		},
	}}
}

func cellarEnv() map[string]string {
	return map[string]string{
		cellar.EnvHost: cellarHost, cellar.EnvKeyID: cellarKeyID, cellar.EnvKeySecret: cellarSecret,
	}
}

func s3Grant(mutate func(*grants.Grant)) grants.Grant {
	g := grants.Grant{
		UserID: testUser, ClientID: cellarClient, Access: grants.AccessWrite,
		OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll,
		S3ListEnabled: true, S3GetEnabled: true, S3WriteEnabled: true,
	}
	if mutate != nil {
		mutate(&g)
	}

	return g
}

func TestCellarCredentials_ReadsTheAddonEnvironmentEveryCall(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, cellarOrgs(cellarEnv()))
	u := h.user(s3Grant(nil))

	for _, class := range []grants.Class{grants.ClassS3List, grants.ClassS3Get, grants.ClassS3Write} {
		creds, err := u.CellarCredentials(t.Context(), orgA, cellarAddon, class)
		require.NoError(t, err)
		assert.Equal(t, cellar.Credentials{Host: cellarHost, KeyID: cellarKeyID, Secret: cellarSecret}, creds)
	}

	// Nothing is cached: each call read the environment.
	assert.Equal(t, 3, countOp(h.operations(), opAddonEnv))
}

func TestCellarCredentials_AcceptsTheProviderId(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, cellarOrgs(cellarEnv()))
	u := h.user(s3Grant(func(g *grants.Grant) {
		g.ResourceMode, g.Addons = grants.ModeOnly, []string{cellarAddon}
	}))

	creds, err := u.CellarCredentials(t.Context(), orgA, cellarAddonReal, grants.ClassS3Get)
	require.NoError(t, err)
	assert.Equal(t, cellarKeyID, creds.KeyID)
}

func TestCellarCredentials_RefusalsSendNothingBeyondTheLookup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		grant  grants.Grant
		addon  string
		class  grants.Class
		want   error
		noCall bool
	}{
		{"list switch off", s3Grant(func(g *grants.Grant) { g.S3ListEnabled = false }), cellarAddon, grants.ClassS3List, grants.ErrS3ListDisabled, true},
		{"get switch off", s3Grant(func(g *grants.Grant) { g.S3GetEnabled = false }), cellarAddon, grants.ClassS3Get, grants.ErrS3GetDisabled, true},
		{"write switch off", s3Grant(func(g *grants.Grant) { g.S3WriteEnabled = false }), cellarAddon, grants.ClassS3Write, grants.ErrS3WriteDisabled, true},
		{"write on a read-only connection", s3Grant(func(g *grants.Grant) { g.Access = grants.AccessRead }), cellarAddon, grants.ClassS3Write, grants.ErrReadOnly, true},
		{"organisation outside the selection", s3Grant(func(g *grants.Grant) { g.OrgMode, g.Orgs = grants.ModeOnly, []string{orgB} }), cellarAddon, grants.ClassS3List, grants.ErrOrgNotGranted, true},
		{"public id outside the selection", s3Grant(func(g *grants.Grant) { g.ResourceMode, g.Addons = grants.ModeOnly, []string{addonOne} }), cellarAddon, grants.ClassS3List, grants.ErrResourceNotGranted, true},
		{"provider id outside the selection", s3Grant(func(g *grants.Grant) { g.ResourceMode, g.Addons = grants.ModeOnly, []string{addonOne} }), cellarAddonReal, grants.ClassS3List, grants.ErrResourceNotGranted, false},
		{"zero grant", grants.Grant{}, cellarAddon, grants.ClassS3List, grants.ErrOrgNotGranted, true},
		{"not an S3 class", s3Grant(nil), cellarAddon, grants.ClassRead, grants.ErrInvalidRequest, true},
		{"a secret read does not stand for an S3 read", s3Grant(func(g *grants.Grant) { g.S3ListEnabled, g.S3GetEnabled = false, false }), cellarAddon, grants.ClassS3Get, grants.ErrS3GetDisabled, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarnessWith(t, cellarOrgs(cellarEnv()))

			_, err := h.user(tc.grant).CellarCredentials(t.Context(), orgA, tc.addon, tc.class)
			require.ErrorIs(t, err, tc.want)

			// The environment, where the secret is, was never read.
			assert.Zero(t, countOp(h.operations(), opAddonEnv))

			if tc.noCall {
				assert.Zero(t, h.rt.count(), "a refusal that needs no lookup sent a request")
			}
		})
	}
}

func TestCellarCredentials_NotACellarAddon(t *testing.T) {
	t.Parallel()

	for name, env := range map[string]map[string]string{
		"postgresql add-on": {cellarPGEnvName: cellarPGEnvURI},
		"no host":           {cellar.EnvKeyID: cellarKeyID, cellar.EnvKeySecret: cellarSecret},
		"no key id":         {cellar.EnvHost: cellarHost, cellar.EnvKeySecret: cellarSecret},
		"no secret":         {cellar.EnvHost: cellarHost, cellar.EnvKeyID: cellarKeyID},
		"empty":             {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarnessWith(t, cellarOrgs(env))

			_, err := h.user(s3Grant(nil)).CellarCredentials(t.Context(), orgA, cellarAddon, grants.ClassS3List)
			require.ErrorIs(t, err, cellar.ErrNotCellar)
		})
	}
}

func TestCellarCredentials_RefusesAHostOutsideCleverCloud(t *testing.T) {
	t.Parallel()

	for _, host := range []string{"evil.example.com", "http://cellar-c2.services.clever-cloud.com", "127.0.0.1", "cellar.clever-cloud.com:99"} {
		env := cellarEnv()
		env[cellar.EnvHost] = host

		h := newHarnessWith(t, cellarOrgs(env))

		_, err := h.user(s3Grant(nil)).CellarCredentials(t.Context(), orgA, cellarAddon, grants.ClassS3List)
		require.ErrorIs(t, err, cellar.ErrHostNotAllowed, host)
		assert.NotContains(t, fmt.Sprint(err), cellarSecret)
	}
}

func TestCellarCredentials_AddonOfAnotherOrganisationIsNotFound(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, cellarOrgs(cellarEnv()))

	_, err := h.user(s3Grant(nil)).CellarCredentials(t.Context(), orgA, "addon_missing", grants.ClassS3List)
	require.Error(t, err)

	var ce *clever.Error

	assert.True(t, errors.As(err, &ce) || errors.Is(err, clever.ErrAddonLookup), "%v", err)
}

func TestCellarCredentials_NoSecretInErrorsOrLogs(t *testing.T) {
	t.Parallel()

	env := cellarEnv()
	env[cellar.EnvHost] = "evil.example.com"

	h := newHarnessWith(t, cellarOrgs(env))

	_, err := h.user(s3Grant(nil)).CellarCredentials(t.Context(), orgA, cellarAddon, grants.ClassS3List)
	require.Error(t, err)

	for _, printed := range []string{err.Error(), fmt.Sprintf("%v %+v %#v", err, err, err)} {
		assert.NotContains(t, printed, cellarSecret)
	}
}
