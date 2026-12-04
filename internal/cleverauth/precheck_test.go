package cleverauth_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/cleverauth"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mcpauth/conformance"
)

const (
	fieldSession = "session"
	fieldPending = "pending"
	// msgTicked is the inline message of a form that ticks items but chooses All.
	msgTicked = "You ticked items but chose All."
	// listedName is on the page only when the account is listed.
	listedName = "Acme"
)

// wantRefused asserts the generic refusal of a pre-check: a 400 page that lists nothing.
func wantRefused(t *testing.T, status int, body string) {
	t.Helper()

	if status != http.StatusBadRequest || !strings.Contains(body, titleExpired) {
		t.Fatalf("answer = %d, want the refusal page %q: %s", status, titleExpired, body)
	}

	if strings.Contains(body, listedName) || strings.Contains(body, `name="org_mode"`) {
		t.Fatalf("a refused pre-check listed the account: %s", body)
	}
}

// formOf returns the selection route and the hidden fields of page, plus an empty "only" choice.
func formOf(t *testing.T, page conformance.Answer) (string, url.Values) {
	t.Helper()

	action, form := conformance.ConsentForm(t, page)
	choice{orgMode: modeOnly}.apply(form)

	return action, form
}

func TestPrecheck_RefusesWithoutBindingCookie(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	page := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA)
	action, form := formOf(t, page)

	status, body := e.rawPost("", action, form)
	wantRefused(t, status, body)
	e.wantNoGrant(clientA)
}

func TestPrecheck_RefusesWrongBindingCookie(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	page := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA)
	action, form := formOf(t, page)

	status, body := e.rawPost(cleverauth.BindingCookie+"=not-the-binding-value", action, form)
	wantRefused(t, status, body)
	e.wantNoGrant(clientA)
}

func TestPrecheck_RefusesExpiredSession(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	page := e.selectionPage(b, clientA)

	e.clock.advance(cleverauth.SessionTTL + time.Second)

	a := e.submit(b, page, emptyMutate)
	wantRefused(t, a.Status, a.Body)
	e.wantNoGrant(clientA)
}

// emptyMutate turns the form into an empty "only" choice.
func emptyMutate(f url.Values) { choice{orgMode: modeOnly}.apply(f) }

func TestPrecheck_RefusesBeyondRerenderLimit(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	page := e.selectionPage(b, clientA)

	for i := range cleverauth.MaxRerenders {
		page = e.submit(b, page, emptyMutate)
		if page.Status != http.StatusBadRequest || !strings.Contains(page.Body, msgEmptySelection) {
			t.Fatalf("re-render %d: %d %s", i+1, page.Status, page.Body)
		}
	}

	a := e.submit(b, page, emptyMutate)
	wantRefused(t, a.Status, a.Body)
	e.wantNoGrant(clientA)
}

func TestPrecheck_NoClevercallsWhenRefused(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	page := e.selectionPage(b, clientA)
	other := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientB)
	action, form := formOf(t, page)

	before := len(e.fake.Requests())

	// No cookie, a wrong cookie, the session of another sign-in, then an expired one.
	e.rawPost("", action, form)
	e.rawPost(cleverauth.BindingCookie+"=wrong", action, form)

	_, otherForm := conformance.ConsentForm(t, other)

	e.submit(b, page, func(f url.Values) {
		f.Set(fieldSession, otherForm.Get(fieldSession))
		emptyMutate(f)
	})

	e.clock.advance(cleverauth.SessionTTL + time.Second)
	e.submit(b, page, emptyMutate)

	if got := len(e.fake.Requests()); got != before {
		t.Fatalf("refused pre-checks made %d Clever Cloud requests, want 0", got-before)
	}
}

func TestPrecheck_SessionFromAnotherSignInRefused(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b1 := conformance.NewBrowser(t, e.srv.URL)
	b2 := conformance.NewBrowser(t, e.srv.URL)
	page1 := e.selectionPage(b1, clientA)
	page2 := e.selectionPage(b2, clientB)

	_, form2 := conformance.ConsentForm(t, page2)

	a := e.submit(b1, page1, func(f url.Values) {
		f.Set(fieldSession, form2.Get(fieldSession))
		emptyMutate(f)
	})

	wantRefused(t, a.Status, a.Body)
	wantNoCode(t, a)
	e.wantNoGrant(clientA)
}

func TestSession_AndParkedSecretDoNotOpenAsEachOther(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())

	pa, _ := e.start(pendingA)

	var parked struct {
		SecretCT []byte `json:"secret_ct"`
	}
	if err := json.Unmarshal(pa.AppData(), &parked); err != nil || len(parked.SecretCT) == 0 {
		t.Fatalf("parked data: %v", err)
	}

	if cleverauth.OpenSession(e.up, pendingA, base64.RawURLEncoding.EncodeToString(parked.SecretCT)) {
		t.Fatal("a parked request-token secret opened as a session")
	}

	page := e.selectionPage(conformance.NewBrowser(t, e.srv.URL), clientA)
	_, form := conformance.ConsentForm(t, page)

	ct, err := base64.RawURLEncoding.DecodeString(form.Get(fieldSession))
	if err != nil {
		t.Fatalf("session is not base64: %v", err)
	}

	if err := cleverauth.DecryptAsParked(e.up, form.Get(fieldPending), ct); err == nil {
		t.Fatal("a session opened as a parked request-token secret")
	}

	if !cleverauth.OpenSession(e.up, form.Get(fieldPending), form.Get(fieldSession)) {
		t.Fatal("a session does not open under its own sign-in")
	}
}

func TestSelect_RetryRendersTheChosenSelection(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	page := e.selectionPage(b, clientA)

	refused := e.submit(b, page, choice{
		access: accessWrite, orgMode: modeOnly, orgs: []string{orgAcme, "orga_made_up"}, resourceMode: modeOnly,
	}.mutate())
	wantPage(t, refused, http.StatusBadRequest, msgEmptySelection)

	for _, want := range [][2]string{
		{fieldOrgMode, modeOnly}, {fieldResourceMode, modeOnly}, {fieldAccess, accessWrite}, {fieldOrg, orgAcme},
	} {
		if !isChecked(refused.Body, want[0], want[1]) {
			t.Errorf("%s=%s is not checked on the page shown again", want[0], want[1])
		}
	}

	for _, unwanted := range [][2]string{
		{fieldOrgMode, modeAll}, {fieldResourceMode, modeAll}, {fieldAccess, accessRead}, {fieldMetrics, "on"}, {fieldOrg, orgSide},
	} {
		if isChecked(refused.Body, unwanted[0], unwanted[1]) {
			t.Errorf("%s=%s is checked on the page shown again", unwanted[0], unwanted[1])
		}
	}
}

func TestSelect_TickedIdsUnderAllAreRefusedNotIgnored(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]choice{
		"organisations": {orgMode: modeAll, orgs: []string{orgAcme}},
		"applications":  {resourceMode: modeAll, apps: []string{appAPI}},
		"add-ons":       {resourceMode: modeAll, addons: []string{addonPG}},
		"by default":    {orgs: []string{orgAcme}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, accountOrgs())
			a := e.submitted(clientA, c.mutate())

			wantPage(t, a, http.StatusBadRequest, msgTicked)
			wantNoCode(t, a)
			e.wantNoGrant(clientA)

			// The choice is kept, so the user can fix it instead of starting over.
			if !isChecked(a.Body, fieldOrgMode, modeAll) {
				t.Error("the page shown again lost the chosen mode")
			}

			for _, id := range append(append(c.orgs, c.apps...), c.addons...) {
				if !strings.Contains(a.Body, `value="`+id+`" checked`) {
					t.Errorf("ticked id %s is not ticked on the page shown again", id)
				}
			}
		})
	}
}

func TestSelect_RetryThenSubmitGrantsExactlyTheSelection(t *testing.T) {
	t.Parallel()

	e := newEnv(t, accountOrgs())
	b := conformance.NewBrowser(t, e.srv.URL)
	page := e.selectionPage(b, clientA)

	refused := e.submit(b, page, choice{
		access: accessWrite, orgMode: modeOnly, orgs: []string{orgAcme}, resourceMode: modeOnly, metrics: true,
	}.mutate())
	wantPage(t, refused, http.StatusBadRequest, msgEmptySelection)

	// The user only ticks one application and presses Allow.
	wantCode(t, e.submit(b, refused, func(f url.Values) { f.Add(fieldApp, appAPI) }))

	want := grants.Grant{
		UserID: e.user().ID, ClientID: clientA,
		Access: grants.AccessWrite, OrgMode: grants.ModeOnly, ResourceMode: grants.ModeOnly, MetricsEnabled: true,
		Orgs: []string{orgAcme}, Apps: []string{appAPI},
	}
	if got := e.grant(clientA); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored grant = %+v, want %+v", got, want)
	}
}
