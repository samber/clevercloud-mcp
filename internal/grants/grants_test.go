package grants

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// addon1 is a public add-on id reused across cases.
const addon1 = "addon_1"

func writeGrant() Grant {
	return Grant{
		UserID: "u1", ClientID: "c1",
		Access: AccessWrite, OrgMode: ModeAll, ResourceMode: ModeAll,
		MetricsEnabled: true,
	}
}

func readGrant() Grant {
	g := writeGrant()
	g.Access = AccessRead

	return g
}

func app(org, id string) Ref   { return Ref{Org: org, Kind: KindApp, ID: id} }
func addon(org, id string) Ref { return Ref{Org: org, Kind: KindAddon, ID: id} }
func org(id string) Ref        { return Ref{Kind: KindOrg, ID: id} }

func TestAllows(t *testing.T) {
	t.Parallel()

	onlyOrgs := func(g Grant, ids ...string) Grant {
		g.OrgMode, g.Orgs = ModeOnly, ids
		return g
	}
	onlyApps := func(g Grant, ids ...string) Grant {
		g.ResourceMode, g.Apps = ModeOnly, ids
		return g
	}
	onlyAddons := func(g Grant, ids ...string) Grant {
		g.ResourceMode, g.Addons = ModeOnly, ids
		return g
	}
	noMetrics := func(g Grant) Grant { g.MetricsEnabled = false; return g }

	tests := []struct {
		name  string
		grant Grant
		class Class
		ref   Ref
		want  error
	}{
		{"write on read grant", readGrant(), ClassWrite, app("o1", "a1"), ErrReadOnly},
		{"write on read grant, org ref", readGrant(), ClassWrite, org("o1"), ErrReadOnly},
		{"write on write grant in-grant app", onlyApps(writeGrant(), "a1"), ClassWrite, app("o1", "a1"), nil},
		{"read on read grant", readGrant(), ClassRead, app("o1", "a1"), nil},
		{"read on write grant", writeGrant(), ClassRead, app("o1", "a1"), nil},
		{"secret on read grant", readGrant(), ClassSecret, app("o1", "a1"), nil},
		{"secret on write grant", writeGrant(), ClassSecret, app("o1", "a1"), nil},
		{"secret outside the grant", onlyApps(readGrant(), "a1"), ClassSecret, app("o1", "a2"), ErrResourceNotGranted},
		{"metrics disabled on write grant", noMetrics(writeGrant()), ClassMetrics, app("o1", "a1"), ErrMetricsDisabled},
		{"metrics disabled on read grant", noMetrics(readGrant()), ClassMetrics, app("o1", "a1"), ErrMetricsDisabled},
		{"metrics enabled on read grant", readGrant(), ClassMetrics, app("o1", "a1"), nil},
		{"metrics enabled outside the grant", onlyApps(readGrant(), "a1"), ClassMetrics, app("o1", "a2"), ErrResourceNotGranted},
		{"read ignores metrics switch", noMetrics(readGrant()), ClassRead, app("o1", "a1"), nil},
		{"write ignores metrics switch", noMetrics(writeGrant()), ClassWrite, app("o1", "a1"), nil},

		{"org only: other org", onlyOrgs(readGrant(), "o1"), ClassRead, app("o2", "a1"), ErrOrgNotGranted},
		{"org only: listed org", onlyOrgs(readGrant(), "o1"), ClassRead, app("o1", "a1"), nil},
		{"org only: second listed org", onlyOrgs(readGrant(), "o1", "o2"), ClassRead, app("o2", "a1"), nil},
		{"org only: empty list allows nothing", onlyOrgs(readGrant()), ClassRead, app("o1", "a1"), ErrOrgNotGranted},
		{"org only: nil list allows nothing", Grant{Access: AccessRead, OrgMode: ModeOnly, ResourceMode: ModeAll}, ClassRead, org("o1"), ErrOrgNotGranted},
		{"org only: org ref listed", onlyOrgs(readGrant(), "o1"), ClassRead, org("o1"), nil},
		{"org only: org ref not listed", onlyOrgs(readGrant(), "o1"), ClassRead, org("o2"), ErrOrgNotGranted},
		{"org all: any org ref", readGrant(), ClassRead, org("never-seen"), nil},
		{"org all: any org for an app", readGrant(), ClassRead, app("never-seen", "a1"), nil},

		{"org ref with matching Org field", readGrant(), ClassRead, Ref{Org: "o1", Kind: KindOrg, ID: "o1"}, nil},
		{"org ref with different Org field", readGrant(), ClassRead, Ref{Org: "o2", Kind: KindOrg, ID: "o1"}, ErrOrgNotGranted},
		{"org ref with empty id", readGrant(), ClassRead, Ref{Org: "o1", Kind: KindOrg}, ErrOrgNotGranted},

		{"resource only: other app in allowed org", onlyApps(readGrant(), "a1"), ClassRead, app("o1", "a2"), ErrResourceNotGranted},
		{"resource only: listed app", onlyApps(readGrant(), "a1"), ClassRead, app("o1", "a1"), nil},
		{"resource only: listed app in non-granted org", onlyApps(onlyOrgs(readGrant(), "o1"), "a1"), ClassRead, app("o2", "a1"), ErrOrgNotGranted},
		{"resource only: empty list allows no app", onlyApps(readGrant()), ClassRead, app("o1", "a1"), ErrResourceNotGranted},
		{"resource only: app id is not an add-on id", onlyApps(readGrant(), "x1"), ClassRead, addon("o1", "x1"), ErrResourceNotGranted},
		{"resource only: listed add-on", onlyAddons(readGrant(), addon1), ClassRead, addon("o1", addon1), nil},
		{"resource only: other add-on", onlyAddons(readGrant(), addon1), ClassRead, addon("o1", "addon_2"), ErrResourceNotGranted},
		{"resource only: add-on id is not an app id", onlyAddons(readGrant(), "x1"), ClassRead, app("o1", "x1"), ErrResourceNotGranted},
		{"resource only: org ref unaffected", onlyApps(readGrant()), ClassRead, org("o1"), nil},

		{"resource all: app never seen before", readGrant(), ClassRead, app("o1", "created-later"), nil},
		{"resource all: add-on never seen before", readGrant(), ClassRead, addon("o1", "addon_new"), nil},
		{"resource all: still bound to org selection", onlyOrgs(readGrant(), "o1"), ClassRead, app("o2", "a1"), ErrOrgNotGranted},

		{"zero value grant, app", Grant{}, ClassRead, app("o1", "a1"), ErrOrgNotGranted},
		{"zero value grant, org", Grant{}, ClassRead, org("o1"), ErrOrgNotGranted},
		{"zero value grant, write", Grant{}, ClassWrite, app("o1", "a1"), ErrOrgNotGranted},
		{"zero value grant, metrics", Grant{}, ClassMetrics, app("o1", "a1"), ErrOrgNotGranted},
		{"unknown access", Grant{Access: "admin", OrgMode: ModeAll, ResourceMode: ModeAll}, ClassRead, org("o1"), ErrOrgNotGranted},
		{"unknown org mode", Grant{Access: AccessRead, OrgMode: "any", ResourceMode: ModeAll}, ClassRead, org("o1"), ErrOrgNotGranted},
		{"empty org mode", Grant{Access: AccessRead, ResourceMode: ModeAll}, ClassRead, org("o1"), ErrOrgNotGranted},
		{"unknown resource mode", Grant{Access: AccessRead, OrgMode: ModeAll, ResourceMode: "any"}, ClassRead, app("o1", "a1"), ErrOrgNotGranted},
		{"empty resource mode", Grant{Access: AccessRead, OrgMode: ModeAll}, ClassRead, app("o1", "a1"), ErrOrgNotGranted},

		{"empty app id", readGrant(), ClassRead, app("o1", ""), ErrResourceNotGranted},
		{"empty add-on id", readGrant(), ClassRead, addon("o1", ""), ErrResourceNotGranted},
		{"empty org string on app", readGrant(), ClassRead, app("", "a1"), ErrOrgNotGranted},
		{"empty org string on add-on", readGrant(), ClassRead, addon("", "a1"), ErrOrgNotGranted},
		{"empty org id on org ref", readGrant(), ClassRead, org(""), ErrOrgNotGranted},
		{"empty org string listed in only mode", Grant{Access: AccessRead, OrgMode: ModeOnly, ResourceMode: ModeAll, Orgs: []string{""}}, ClassRead, app("", "a1"), ErrOrgNotGranted},
		{"empty id listed in only mode", onlyApps(readGrant(), ""), ClassRead, app("o1", ""), ErrResourceNotGranted},

		{"unknown class", readGrant(), Class(0), app("o1", "a1"), ErrInvalidRequest},
		{"out of range class", readGrant(), Class(99), app("o1", "a1"), ErrInvalidRequest},
		{"unknown kind", readGrant(), ClassRead, Ref{Org: "o1", Kind: "volume", ID: "v1"}, ErrInvalidRequest},
		{"empty kind", readGrant(), ClassRead, Ref{Org: "o1", ID: "a1"}, ErrInvalidRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := tc.grant.Allows(tc.class, tc.ref)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("Allows = %v, want nil", got)
				}

				return
			}

			if !errors.Is(got, tc.want) {
				t.Fatalf("Allows = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestErrorsAreDistinctAndUserFacing(t *testing.T) {
	t.Parallel()

	errs := []error{ErrReadOnly, ErrMetricsDisabled, ErrOrgNotGranted, ErrResourceNotGranted}
	for i, a := range errs {
		if !strings.Contains(a.Error(), "reconnecting the connector") {
			t.Errorf("%v does not tell the user to reconnect", a)
		}

		for j, b := range errs {
			if i != j && errors.Is(a, b) {
				t.Errorf("%v matches %v", a, b)
			}
		}
	}
}

func TestErrorsCarryNoIDs(t *testing.T) {
	t.Parallel()

	g := Grant{Access: AccessRead, OrgMode: ModeOnly, ResourceMode: ModeOnly, Orgs: []string{"org-secret"}}
	for _, ref := range []Ref{app("org-other", "app-secret"), app("org-secret", "app-secret")} {
		err := g.Allows(ClassRead, ref)
		if err == nil {
			t.Fatal("want an error")
		}

		for _, id := range []string{"org-secret", "org-other", "app-secret"} {
			if strings.Contains(err.Error(), id) {
				t.Errorf("error %q contains id %q", err, id)
			}
		}
	}
}

func TestFilterOrgs(t *testing.T) {
	t.Parallel()

	only := Grant{Access: AccessRead, OrgMode: ModeOnly, ResourceMode: ModeAll, Orgs: []string{"o1", "o3"}}

	tests := []struct {
		name  string
		grant Grant
		in    []string
		want  []string
	}{
		{"all keeps everything in order", readGrant(), []string{"o3", "o1", "o2"}, []string{"o3", "o1", "o2"}},
		{"only keeps listed in input order", only, []string{"o3", "o2", "o1"}, []string{"o3", "o1"}},
		{"only with no match", only, []string{"o2", "o4"}, []string{}},
		{"nil input", only, nil, []string{}},
		{"empty input", readGrant(), []string{}, []string{}},
		{"empty id dropped under all", readGrant(), []string{"", "o1"}, []string{"o1"}},
		{"zero value grant", Grant{}, []string{"o1"}, []string{}},
		{"no access level", Grant{OrgMode: ModeAll, ResourceMode: ModeAll}, []string{"o1"}, []string{}},
		{"only with empty list", Grant{Access: AccessRead, OrgMode: ModeOnly, ResourceMode: ModeAll}, []string{"o1"}, []string{}},
		{"duplicates kept", only, []string{"o1", "o1"}, []string{"o1", "o1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := tc.grant.FilterOrgs(tc.in)
			if got == nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("FilterOrgs = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestFilterResources(t *testing.T) {
	t.Parallel()

	only := Grant{
		Access: AccessRead, OrgMode: ModeOnly, ResourceMode: ModeOnly,
		Orgs: []string{"o1"}, Apps: []string{"a1", "a3"}, Addons: []string{addon1},
	}

	tests := []struct {
		name  string
		grant Grant
		org   string
		kind  Kind
		in    []string
		want  []string
	}{
		{"all keeps everything in order", readGrant(), "o1", KindApp, []string{"a3", "a1", "a2"}, []string{"a3", "a1", "a2"}},
		{"only apps in input order", only, "o1", KindApp, []string{"a3", "a2", "a1"}, []string{"a3", "a1"}},
		{"only add-ons", only, "o1", KindAddon, []string{"addon_2", addon1}, []string{addon1}},
		{"app ids are not add-on ids", only, "o1", KindAddon, []string{"a1"}, []string{}},
		{"org not granted", only, "o2", KindApp, []string{"a1"}, []string{}},
		{"empty org", readGrant(), "", KindApp, []string{"a1"}, []string{}},
		{"org kind is not a resource", readGrant(), "o1", KindOrg, []string{"o1"}, []string{}},
		{"unknown kind", readGrant(), "o1", Kind("volume"), []string{"v1"}, []string{}},
		{"nil input", readGrant(), "o1", KindApp, nil, []string{}},
		{"empty id dropped", readGrant(), "o1", KindApp, []string{"", "a1"}, []string{"a1"}},
		{"zero value grant", Grant{}, "o1", KindApp, []string{"a1"}, []string{}},
		{"no access level", Grant{OrgMode: ModeAll, ResourceMode: ModeAll}, "o1", KindApp, []string{"a1"}, []string{}},
		{"only with empty list", Grant{Access: AccessRead, OrgMode: ModeAll, ResourceMode: ModeOnly}, "o1", KindApp, []string{"a1"}, []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := tc.grant.FilterResources(tc.org, tc.kind, tc.in)
			if got == nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("FilterResources = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestFiltersDoNotAliasInput(t *testing.T) {
	t.Parallel()

	g := readGrant()
	in := []string{"o1", "o2"}
	out := g.FilterOrgs(in)
	out[0] = "changed"

	if in[0] != "o1" {
		t.Fatalf("FilterOrgs aliases its input: %v", in)
	}

	in = []string{"a1", "a2"}
	out = g.FilterResources("o1", KindApp, in)
	out[0] = "changed"

	if in[0] != "a1" {
		t.Fatalf("FilterResources aliases its input: %v", in)
	}
}

// FilterOrgs and Allows must agree, so a listed id is never visible yet
// refused (or the reverse).
func TestFiltersAgreeWithAllows(t *testing.T) {
	t.Parallel()

	g := Grant{
		Access: AccessRead, OrgMode: ModeOnly, ResourceMode: ModeOnly,
		Orgs: []string{"o1"}, Apps: []string{"a1"}, Addons: []string{addon1},
	}
	for _, o := range []string{"o1", "o2", ""} {
		visible := len(g.FilterOrgs([]string{o})) == 1
		if allowed := g.Allows(ClassRead, org(o)) == nil; visible != allowed {
			t.Errorf("org %q: filter=%v allows=%v", o, visible, allowed)
		}

		for _, k := range []Kind{KindApp, KindAddon} {
			for _, id := range []string{"a1", addon1, "x", ""} {
				visible := len(g.FilterResources(o, k, []string{id})) == 1
				if allowed := g.Allows(ClassRead, Ref{Org: o, Kind: k, ID: id}) == nil; visible != allowed {
					t.Errorf("org %q kind %s id %q: filter=%v allows=%v", o, k, id, visible, allowed)
				}
			}
		}
	}
}

func TestAllows_OrgRefUnderResourceSelection(t *testing.T) {
	t.Parallel()

	only := onlyAppsGrant(writeGrant())

	tests := []struct {
		name  string
		grant Grant
		class Class
		want  error
	}{
		{"only: write refused", only, ClassWrite, ErrResourceNotGranted},
		{"only: secret refused", only, ClassSecret, ErrResourceNotGranted},
		{"only: metrics refused", only, ClassMetrics, ErrResourceNotGranted},
		{"only: read allowed", only, ClassRead, nil},
		{"all: write allowed", writeGrant(), ClassWrite, nil},
		{"all: secret allowed", writeGrant(), ClassSecret, nil},
		{"all: metrics allowed", writeGrant(), ClassMetrics, nil},
		{"all: read allowed", writeGrant(), ClassRead, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := tc.grant.Allows(tc.class, org("o1"))
			if !errors.Is(got, tc.want) {
				t.Fatalf("Allows = %v, want %v", got, tc.want)
			}
		})
	}
}

func onlyAppsGrant(g Grant) Grant {
	g.ResourceMode, g.Apps = ModeOnly, []string{"a1"}

	return g
}

// Listed ids carry no organisation in the stored model, so the id alone
// matches; the wall takes the organisation from the route and Clever Cloud
// answers 404 for an id outside it.
func TestAllows_ListedIDsAreNotBoundToTheirOrg(t *testing.T) {
	t.Parallel()

	g := onlyAppsGrant(readGrant())
	if err := g.Allows(ClassRead, app("o2", "a1")); err != nil {
		t.Fatalf("Allows = %v, want nil", err)
	}
}
