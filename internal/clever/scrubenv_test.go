package clever_test

import (
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	grantedAddonValue  = "granted-addon-pass"
	withheldAddonValue = "withheld-addon-pass"
)

func scrubEnvClient(t *testing.T, g grants.Grant) (*clever.UserClient, *clevertest.Server) {
	t.Helper()

	srv := clevertest.New(t)
	cred := srv.AddUser(testUser, []clevertest.Org{{
		ID: orgA, Name: "A",
		Apps: []clevertest.App{
			{ID: appOne, Name: "site", Linked: []string{addonOne, addonTwo}},
			{ID: appTwo, Name: "job", Linked: []string{addonTwo}},
		},
		Addons: []clevertest.Addon{
			{ID: addonOne, RealID: addonOneReal, Name: "db", Env: map[string]string{"PG_PASSWORD": grantedAddonValue}},
			{ID: addonTwo, RealID: addonTwoReal, Name: "cache", Env: map[string]string{"REDIS_PASSWORD": withheldAddonValue}},
		},
	}})
	c := clever.New(clever.Config{BaseURL: srv.URL(), Consumer: srv.Consumer(), Log: slog.New(slog.DiscardHandler)})

	return c.For(cred, g), srv
}

func selectionGrant() grants.Grant {
	return grants.Grant{
		Access: grants.AccessRead, OrgMode: grants.ModeAll,
		ResourceMode: grants.ModeOnly, Apps: []string{appOne}, Addons: []string{addonOne},
	}
}

func TestLinkedAddonEnvForScrub_CoversWithheldAddons(t *testing.T) {
	t.Parallel()

	u, _ := scrubEnvClient(t, selectionGrant())

	// The tool-visible read keeps hiding the withheld add-on.
	visible, err := u.LinkedAddonEnv(t.Context(), orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	if len(visible) == 0 {
		t.Fatal("the granted add-on is not listed")
	}

	for _, v := range visible {
		if v.AddonID != addonOne {
			t.Errorf("LinkedAddonEnv shows add-on %q", v.AddonID)
		}
	}

	values, err := u.LinkedAddonEnvForScrub(t.Context(), orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	slices.Sort(values)

	if want := []string{grantedAddonValue, withheldAddonValue}; !slices.Equal(values, want) {
		t.Errorf("scrub values = %v, want %v", values, want)
	}
}

func TestLinkedAddonEnvForScrub_StillNeedsTheGrantedApplication(t *testing.T) {
	t.Parallel()

	u, srv := scrubEnvClient(t, selectionGrant())

	if _, err := u.LinkedAddonEnvForScrub(t.Context(), orgA, appTwo); !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Errorf("err = %v, want ErrResourceNotGranted", err)
	}

	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests for an ungranted application", n)
	}
}
