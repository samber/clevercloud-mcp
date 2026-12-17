package cleverauth_test

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/cleverauth"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mcpauth/conformance"
)

const (
	// Form values and field names of the selection form.
	modeOnly          = "only"
	modeAll           = "all"
	fieldAccess       = "access"
	fieldApp          = "app"
	fieldOrgMode      = "org_mode"
	fieldResourceMode = "resource_mode"
	fieldMetrics      = "metrics"
	fieldOrg          = "org"
	accessRead        = "read"
	accessWrite       = "write"

	titleInvalidSelection = "Invalid selection"
	titleExpired          = "Sign-in expired"
	titleTooLarge         = "Request too large"
	titleAccessEnded      = "Clever Cloud access ended"
	titleRateLimited      = "Too many requests"
	// msgEmptySelection is the inline message of a refused empty selection.
	msgEmptySelection = "Choose at least one item, or choose All."
	// msgForeignResource is the inline message of a ticked resource whose organisation is not selected.
	msgForeignResource = "You ticked an application or add-on of an organisation you did not select"
	// msgTooMany is the notice of an organisation too large to list.
	msgTooMany = "Too many applications and add-ons to list"
	// msgOrgsCapped is the notice of an account with too many organisations.
	msgOrgsCapped = "Only the first"
)

var (
	scriptRe = regexp.MustCompile(`(?i)<script`)
	// inlineScriptRe captures the body of a script element without attributes.
	inlineScriptRe = regexp.MustCompile(`(?s)<script>(.*?)</script>`)
	styleRe        = regexp.MustCompile(`(?i)\sstyle\s*=`)
	handlerRe      = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
)

// choose sets the selection fields of a form; an empty mode leaves the field out.
type choice struct {
	access, orgMode, resourceMode string
	orgs, apps, addons            []string
	metrics                       bool
}

func (c choice) apply(form url.Values) {
	for _, k := range []string{fieldOrgMode, fieldOrg, fieldResourceMode, fieldApp, "addon", fieldAccess, fieldMetrics} {
		form.Del(k)
	}

	set := func(k, v string) {
		if v != "" {
			form.Set(k, v)
		}
	}

	set(fieldAccess, c.access)
	set(fieldOrgMode, c.orgMode)
	set(fieldResourceMode, c.resourceMode)

	for _, v := range c.orgs {
		form.Add(fieldOrg, v)
	}

	for _, v := range c.apps {
		form.Add(fieldApp, v)
	}

	for _, v := range c.addons {
		form.Add("addon", v)
	}

	if c.metrics {
		form.Set(fieldMetrics, "on")
	}
}

func (c choice) mutate() func(url.Values) { return c.apply }

func TestSelectionPage_DefaultsAreAllReadOnlyMetricsOn(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	body := e.selectionPage(b, clientA).Body

	for _, want := range [][2]string{
		{fieldOrgMode, modeAll}, {fieldResourceMode, modeAll}, {fieldAccess, accessRead}, {fieldMetrics, "on"},
	} {
		if !isChecked(body, want[0], want[1]) {
			t.Errorf("input %s=%s is not checked by default", want[0], want[1])
		}
	}

	for _, unwanted := range [][2]string{
		{fieldOrgMode, modeOnly},
		{fieldResourceMode, modeOnly},
		{fieldAccess, accessWrite},
		{fieldOrg, orgAcme},
		{fieldApp, appAPI},
		{"addon", addonPG},
	} {
		if isChecked(body, unwanted[0], unwanted[1]) {
			t.Errorf("input %s=%s is checked by default", unwanted[0], unwanted[1])
		}
	}

	for _, words := range []string{"read-only", "read-write", fieldMetrics, "connecting again"} {
		if !strings.Contains(strings.ToLower(body), words) {
			t.Errorf("the page does not explain %q", words)
		}
	}
}

// The access choices must not promise secret values (masking is best effort) nor
// vague "changes": the page names the writes, warns that creating can cost
// money and that a deletion cannot be undone.
func TestSelectionPage_AccessWordingIsAccurate(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	body := e.selectionPage(b, clientA).Body

	for _, want := range []string{
		"environment variable names; values that look secret are masked (best effort)",
		"it can also redeploy, restart, stop, start and scale applications",
		"Creating can cost money.",
		"A deletion cannot be undone.",
		"credits, consumption and invoices",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not say %q", want)
		}
	}

	for _, unwanted := range []string{"secrets included", "change things"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("the page still says %q", unwanted)
		}
	}
}

func TestSelectionPage_ListsOrgsAndResources(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	body := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA).Body

	for _, want := range [][2]string{
		{fieldOrg, orgAcme},
		{fieldOrg, orgSide},
		{fieldApp, appAPI},
		{fieldApp, appWeb},
		{fieldApp, appBlog},
		{fieldApp, appPers},
		{"addon", addonPG},
	} {
		if _, ok := inputTag(body, want[0], want[1]); !ok {
			t.Errorf("no input %s=%s on the page", want[0], want[1])
		}
	}

	for _, name := range []string{"Acme", "Side project", "api-prod", "web", "blog", "pg-main", "personal-app"} {
		if !strings.Contains(body, name) {
			t.Errorf("the page does not show %q", name)
		}
	}
}

func TestSelectionPage_ShowsPersonalSpaceAsOrganisation(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	body := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA).Body

	if !strings.Contains(body, "Personal space") {
		t.Fatalf("the personal space is not labelled: %s", body)
	}

	if _, ok := inputTag(body, fieldOrg, testUserID); !ok {
		t.Error("the personal space cannot be chosen as an organisation")
	}
}

func TestSelectionPage_LongNamesAreTruncated(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", cleverauth.MaxNameRunes+20)
	e := newEnv(t, []clevertest.Org{{ID: testUserID, Apps: []clevertest.App{{ID: appPers, Name: long}}}})
	body := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA).Body

	if !strings.Contains(body, strings.Repeat("x", cleverauth.MaxNameRunes)+"…") {
		t.Error("a long name is not cut at the cap with an ellipsis")
	}

	if strings.Contains(body, strings.Repeat("x", cleverauth.MaxNameRunes+1)) {
		t.Error("a long name is shown beyond the cap")
	}
}

func TestSelectionPage_UnlistableOrgFallsBackToAll(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs(), clevertest.WithStatus("/v2/organisations/"+orgSide+"/applications", http.StatusNotFound))
	body := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA).Body

	if _, ok := inputTag(body, fieldOrg, orgSide); !ok {
		t.Error("an organisation whose resources cannot be listed is not offered as an organisation")
	}

	if _, ok := inputTag(body, fieldApp, appAPI); !ok {
		t.Error("the other organisations lost their resources")
	}

	if !strings.Contains(body, "could not be listed") {
		t.Error("the page does not say that the resources could not be listed")
	}
}

func TestSelectionPage_CapsOrganisations(t *testing.T) {
	t.Parallel()

	orgs := []clevertest.Org{{ID: testUserID}}
	for i := range cleverauth.MaxOrgsListed + 2 {
		orgs = append(orgs, clevertest.Org{ID: fmt.Sprintf("orga_%03d", i), Name: fmt.Sprintf("org %d", i)})
	}

	e := newEnv(t, orgs)
	body := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA).Body

	if got := strings.Count(body, `name="org" value=`); got != cleverauth.MaxOrgsListed {
		t.Errorf("%d organisations listed, want %d", got, cleverauth.MaxOrgsListed)
	}

	if !strings.Contains(body, msgOrgsCapped) {
		t.Error("the page does not say that organisations are left out")
	}
}

func TestSelect_OneHashedScriptNoInlineStyle(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	page := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA)
	body := page.Body

	for name, re := range map[string]*regexp.Regexp{"style attribute": styleRe, "event handler": handlerRe} {
		if m := re.FindString(body); m != "" {
			t.Errorf("the page has a %s: %q", name, m)
		}
	}

	// Exactly one inline script, no external one, allowed by its hash alone.
	if got := len(scriptRe.FindAllString(body, -1)); got != 1 {
		t.Fatalf("the page has %d script elements, want 1", got)
	}

	m := inlineScriptRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the page has no inline script without attributes: %s", body)
	}

	sum := sha256.Sum256([]byte(m[1]))
	wantHash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	csp := page.Header.Get("Content-Security-Policy")

	if !strings.Contains(csp, "script-src "+wantHash) {
		t.Errorf("Content-Security-Policy %q does not allow the script by hash %s", csp, wantHash)
	}

	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "script-src 'self'"} {
		if strings.Contains(csp, bad) {
			t.Errorf("Content-Security-Policy %q holds %q", csp, bad)
		}
	}
}

func TestSelect_NamesAreEscaped(t *testing.T) {
	t.Parallel()

	const evil = `<img src=x onerror=1>`

	e := newEnv(t, []clevertest.Org{
		{ID: testUserID, Name: evil, Apps: []clevertest.App{{ID: appPers, Name: evil}}},
		{ID: orgAcme, Name: evil, Addons: []clevertest.Addon{{ID: addonPG, Name: evil}}},
	})
	body := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA).Body

	if strings.Contains(body, "<img src=x") {
		t.Fatalf("an untrusted name is rendered as markup: %s", body)
	}

	if !strings.Contains(body, "&lt;img src=x onerror=1&gt;") {
		t.Error("the untrusted name is not shown, escaped")
	}
}

func TestSelect_CapOffersOnlyAllForHugeOrg(t *testing.T) {
	t.Parallel()

	orgs := accountOrgs()
	huge := clevertest.Org{ID: "orga_huge", Name: "Huge"}

	for i := range cleverauth.MaxResourcesListedPerOrg + 1 {
		huge.Apps = append(huge.Apps, clevertest.App{ID: fmt.Sprintf("app_h%03d", i), Name: fmt.Sprintf("h%d", i)})
	}

	e := newEnv(t, append(orgs, huge))
	b := conformance.NewBrowser(t, e.srv.URL)
	page := e.selectionPage(b, clientA)

	if _, ok := inputTag(page.Body, fieldOrg, "orga_huge"); !ok {
		t.Error("the huge organisation cannot be chosen as an organisation")
	}

	if _, ok := inputTag(page.Body, fieldApp, "app_h000"); ok {
		t.Error("an application of the huge organisation is offered individually")
	}

	if _, ok := inputTag(page.Body, fieldApp, appAPI); !ok {
		t.Error("a small organisation is not listed")
	}

	if !strings.Contains(page.Body, msgTooMany) {
		t.Error("the page does not say that the huge organisation can only be chosen with All")
	}

	// An id that was not offered is dropped, so choosing only it is an empty selection.
	a := e.submit(b, page, choice{resourceMode: modeOnly, apps: []string{"app_h000"}}.mutate())
	wantPage(t, a, http.StatusBadRequest, msgEmptySelection)
	wantNoCode(t, a)
	e.wantNoGrant(clientA)
}

func TestSelect_SubmitStoresGrant(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	a := e.submitted(clientA, choice{
		access: accessRead, orgMode: modeOnly, orgs: []string{orgAcme},
		resourceMode: modeOnly, apps: []string{appAPI, appWeb},
	}.mutate())
	wantCode(t, a)

	want := grants.Grant{
		UserID: e.user().ID, ClientID: clientA,
		Access: grants.AccessRead, OrgMode: grants.ModeOnly, ResourceMode: grants.ModeOnly,
		MetricsEnabled: false,
		Orgs:           []string{orgAcme}, Apps: []string{appAPI, appWeb},
	}
	if got := e.grant(clientA); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored grant = %+v, want %+v", got, want)
	}
}

func TestSelect_SubmitDefaultForm(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	// The page's own defaults, submitted untouched, store "all, read-only, metrics on".
	wantCode(t, e.submitted(clientA, nil))

	want := grants.Grant{
		UserID: e.user().ID, ClientID: clientA,
		Access: grants.AccessRead, OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll, MetricsEnabled: true,
	}
	if got := e.grant(clientA); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored grant = %+v, want %+v", got, want)
	}
}

func TestSelect_MissingFieldsDefaultToReadAll(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, choice{}.mutate()))

	want := grants.Grant{
		UserID: e.user().ID, ClientID: clientA,
		Access: grants.AccessRead, OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll,
	}
	if got := e.grant(clientA); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored grant = %+v, want %+v", got, want)
	}
}

func TestSelect_WriteWithMetricsAndAddons(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, choice{
		access: accessWrite, orgMode: modeAll, resourceMode: modeOnly, addons: []string{addonPG}, metrics: true,
	}.mutate()))

	want := grants.Grant{
		UserID: e.user().ID, ClientID: clientA,
		Access: grants.AccessWrite, OrgMode: grants.ModeAll, ResourceMode: grants.ModeOnly, MetricsEnabled: true,
		Addons: []string{addonPG},
	}
	if got := e.grant(clientA); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored grant = %+v, want %+v", got, want)
	}
}

func TestSelect_ForeignIdsDropped(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	e.fake.AddUser("user_2", []clevertest.Org{{ID: "orga_other", Name: "Other", Apps: []clevertest.App{{ID: "app_b1", Name: "secret-app"}}}})

	wantCode(t, e.submitted(clientA, choice{
		orgMode: modeOnly, orgs: []string{orgAcme, "orga_other", "orga_made_up", userIDOfSomeoneElse},
		resourceMode: modeOnly, apps: []string{appAPI, "app_b1", "app_made_up"}, addons: []string{addonPG, "addon_made_up"},
	}.mutate()))

	want := grants.Grant{
		UserID: e.user().ID, ClientID: clientA,
		Access: grants.AccessRead, OrgMode: grants.ModeOnly, ResourceMode: grants.ModeOnly,
		Orgs: []string{orgAcme}, Apps: []string{appAPI}, Addons: []string{addonPG},
	}
	if got := e.grant(clientA); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored grant = %+v, want only the user's own ids: %+v", got, want)
	}
}

// userIDOfSomeoneElse is another account's id, as an organisation id.
const userIDOfSomeoneElse = "user_2"

func TestSelect_ResourceOfExcludedOrgRefused(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	refused := e.submitted(clientA, choice{
		orgMode: modeOnly, orgs: []string{orgAcme},
		resourceMode: modeOnly, apps: []string{appAPI, appBlog, appPers},
	}.mutate())
	wantPage(t, refused, http.StatusBadRequest, msgForeignResource)

	// The refused form stores no grant, and the right choice still passes.
	wantCode(t, e.submitted(clientA, choice{
		orgMode: modeOnly, orgs: []string{orgAcme},
		resourceMode: modeOnly, apps: []string{appAPI},
	}.mutate()))
}

func TestSelect_ReconnectReplacesGrant(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, choice{
		access: accessWrite, orgMode: modeOnly, orgs: []string{orgAcme, orgSide},
		resourceMode: modeOnly, apps: []string{appAPI, appWeb, appBlog}, addons: []string{addonPG}, metrics: true,
	}.mutate()))

	wantCode(t, e.submitted(clientA, choice{
		access: accessRead, orgMode: modeAll, resourceMode: modeOnly, apps: []string{appAPI},
	}.mutate()))

	want := grants.Grant{
		UserID: e.user().ID, ClientID: clientA,
		Access: grants.AccessRead, OrgMode: grants.ModeAll, ResourceMode: grants.ModeOnly,
		Apps: []string{appAPI},
	}
	if got := e.grant(clientA); !reflect.DeepEqual(got, want) {
		t.Fatalf("grant after reconnecting = %+v, want the new selection only: %+v", got, want)
	}
}

func TestSelect_TwoClientsTwoGrants(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	wantCode(t, e.submitted(clientA, choice{access: accessRead, orgMode: modeOnly, orgs: []string{orgAcme}}.mutate()))
	wantCode(t, e.submitted(clientB, choice{access: accessWrite, metrics: true}.mutate()))

	ga, gb := e.grant(clientA), e.grant(clientB)

	if ga.Access != grants.AccessRead || ga.OrgMode != grants.ModeOnly || !reflect.DeepEqual(ga.Orgs, []string{orgAcme}) || ga.MetricsEnabled {
		t.Errorf("grant of client A = %+v", ga)
	}

	if gb.Access != grants.AccessWrite || gb.OrgMode != grants.ModeAll || !gb.MetricsEnabled || len(gb.Orgs) != 0 {
		t.Errorf("grant of client B = %+v", gb)
	}
}

func TestSelect_ExpiredSignInShowsError(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	page := e.selectionPage(b, clientA)

	a := e.submit(b, page, func(f url.Values) { f.Set(fieldPending, "an-unknown-sign-in") })

	wantPage(t, a, http.StatusBadRequest, titleExpired)
	wantNoCode(t, a)
	e.wantNoGrant(clientA)
}

func TestSelect_SecondSubmitOfSameSignInIsRefused(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	page := e.selectionPage(b, clientA)

	wantCode(t, e.submit(b, page, nil))

	again := e.submit(b, page, choice{access: accessWrite}.mutate())
	wantPage(t, again, http.StatusBadRequest, titleExpired)

	if got := e.grant(clientA).Access; got != grants.AccessRead {
		t.Fatalf("a replayed form changed the grant to %s", got)
	}
}

func TestSelect_EmptyOnlySelectionIsRefusedAndRetryable(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]choice{
		"no organisation":    {orgMode: modeOnly},
		"no resource":        {resourceMode: modeOnly},
		"only unknown ids":   {orgMode: modeOnly, orgs: []string{"orga_made_up"}},
		"only unknown items": {resourceMode: modeOnly, apps: []string{"app_made_up"}, addons: []string{"addon_made_up"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, accountOrgs())
			b := conformance.NewBrowser(t, e.srv.URL)
			page := e.selectionPage(b, clientA)
			_, first := conformance.ConsentForm(t, page)

			refused := e.submit(b, page, c.mutate())
			wantPage(t, refused, http.StatusBadRequest, msgEmptySelection, `name="org_mode"`)
			wantNoCode(t, refused)
			e.wantNoGrant(clientA)

			// The sign-in is still open: the same form, sent again, ends it.
			// The page comes back with the choice made, not the broadest defaults.
			if c.orgMode == modeOnly && (!isChecked(refused.Body, fieldOrgMode, modeOnly) || isChecked(refused.Body, fieldOrgMode, modeAll)) {
				t.Error("the organisation radio is not on Only these after the refusal")
			}

			if c.resourceMode == modeOnly && (!isChecked(refused.Body, fieldResourceMode, modeOnly) || isChecked(refused.Body, fieldResourceMode, modeAll)) {
				t.Error("the resource radio is not on Only these after the refusal")
			}

			_, second := conformance.ConsentForm(t, refused)
			if second.Get(fieldPending) != first.Get(fieldPending) {
				t.Fatalf("the page after the refusal belongs to another sign-in")
			}

			wantCode(t, e.submit(b, refused, choice{orgMode: modeOnly, orgs: []string{orgAcme}}.mutate()))

			if got := e.grant(clientA).Orgs; !reflect.DeepEqual(got, []string{orgAcme}) {
				t.Fatalf("orgs after the retry = %v", got)
			}
		})
	}
}

func TestSelect_InvalidAccessIsRefused(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]choice{
		fieldAccess:     {access: "admin"},
		"org mode":      {orgMode: "some"},
		"resource mode": {resourceMode: "everything"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, accountOrgs())
			a := e.submitted(clientA, c.mutate())

			wantPage(t, a, http.StatusBadRequest, titleInvalidSelection)
			wantNoCode(t, a)
			e.wantNoGrant(clientA)
		})
	}
}

func TestSelect_OversizedBodyRefused(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	a := e.submitted(clientA, func(f url.Values) { f.Set("padding", strings.Repeat("a", 2<<20)) })

	wantPage(t, a, http.StatusRequestEntityTooLarge, titleTooLarge)
	wantNoCode(t, a)
	e.wantNoGrant(clientA)
}

func TestSelect_TooManyValuesRefused(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	a := e.submitted(clientA, func(f url.Values) {
		for i := range 5000 {
			f.Add(fieldOrg, fmt.Sprintf("o%d", i))
		}
	})

	wantPage(t, a, http.StatusBadRequest, titleInvalidSelection)
	wantNoCode(t, a)
	e.wantNoGrant(clientA)
}

func TestSelect_UpstreamTokenRevokedShowsError(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	page := e.selectionPage(b, clientA)

	// The user removes the application in the Clever Cloud console meanwhile.
	// A token that is not almighty can revoke only itself.
	stored := e.storedToken()
	if err := e.client.RevokeToken(t.Context(), stored, stored.Token); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	a := e.submit(b, page, choice{orgMode: modeOnly, orgs: []string{orgAcme}}.mutate())

	wantPage(t, a, http.StatusBadRequest, titleAccessEnded, "Start again from your assistant")
	wantNoCode(t, a)
	e.wantNoGrant(clientA)
}

// budgetLimiter grants or refuses the user's and the global buckets.
type budgetLimiter struct{ user, global bool }

func (l budgetLimiter) AllowN(string, bool, int) (bool, time.Duration) {
	return l.user, time.Second
}

func (l budgetLimiter) AllowGlobalN(int) (bool, time.Duration) {
	return l.global, time.Second
}

// A selection POST re-reads the account from Clever Cloud: it is charged to
// the user's read bucket and to the global budget, so a replayed form cannot
// drive unbounded traffic under the hosted consumer.
func TestSelect_SubmitIsRateLimited(t *testing.T) {
	t.Parallel()

	for name, lim := range map[string]budgetLimiter{
		"user bucket empty": {user: false, global: true},
		"global budget out": {user: true, global: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, accountOrgs())
			b := conformance.NewBrowser(t, e.srv.URL)
			page := e.selectionPage(b, clientA)

			e.up.UseLimiter(lim)

			before := len(e.fake.Requests())

			a := e.submit(b, page, choice{orgMode: modeOnly, orgs: []string{orgAcme}}.mutate())

			wantPage(t, a, http.StatusTooManyRequests, titleRateLimited)
			wantNoCode(t, a)
			e.wantNoGrant(clientA)

			if n := len(e.fake.Requests()) - before; n != 0 {
				t.Fatalf("%d request(s) reached Clever Cloud after the refusal", n)
			}
		})
	}
}
