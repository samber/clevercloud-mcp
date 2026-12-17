package clever_test

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Every test here runs against the in-process fake: no request leaves the
// machine, and no real Clever Cloud account is involved.

const (
	usageApp     = 7200.0
	usageAddon   = 3600.0
	warpExecPath = "/promql/api/v0/exec"
)

// warpScriptShape is the one script the client may send.
var warpScriptShape = regexp.MustCompile(`^'[A-Za-z0-9._~+/=-]+' 'orga_1' '[0-9T:Z-]+' '[0-9T:Z-]+' @clevercloud/(app|addon)_consumption$`)

func consumptionFixture() []clevertest.Org {
	orgs := fixture()
	orgs[0].Apps[0].UsageSeconds = usageApp
	orgs[0].Addons[0].UsageSeconds = usageAddon

	return orgs
}

func consumptionGrant() grants.Grant {
	g := allGrant()
	// Consumption needs the billing switch and the metrics switch.
	g.BillingEnabled, g.MetricsEnabled = true, true

	return g
}

func window() (time.Time, time.Time) {
	to := time.Now().UTC().Truncate(time.Second)

	return to.Add(-30 * 24 * time.Hour), to
}

func TestConsumption_ReadsAnApplicationAndAnAddon(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, consumptionFixture())
	u := h.user(consumptionGrant())
	from, to := window()

	app, err := u.Consumption(context.Background(), orgA, grants.KindApp, appOne, from, to)
	if err != nil {
		t.Fatal(err)
	}

	if app.Seconds != usageApp || app.ID != appOne || app.Dropped != 0 {
		t.Fatalf("app consumption = %+v", app)
	}

	// An add-on is named by its provider id here: the wall resolves it to the public id.
	addon, err := u.Consumption(context.Background(), orgA, grants.KindAddon, addonOneReal, from, to)
	if err != nil {
		t.Fatal(err)
	}

	if addon.Seconds != usageAddon || addon.ID != addonOne {
		t.Fatalf("add-on consumption = %+v", addon)
	}
}

func TestConsumption_ZeroWhenTheAnswerNamesNothing(t *testing.T) {
	t.Parallel()

	h := newHarness(t) // no usage seeded
	from, to := window()

	got, err := h.user(consumptionGrant()).Consumption(context.Background(), orgA, grants.KindApp, appOne, from, to)
	if err != nil {
		t.Fatal(err)
	}

	if got.Seconds != 0 {
		t.Fatalf("seconds = %v", got.Seconds)
	}
}

// The script is one fixed shape and the token is the only secret in it.
func TestConsumption_SendsOneFixedScript(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, consumptionFixture())
	from, to := window()

	if _, err := h.user(consumptionGrant()).Consumption(context.Background(), orgA, grants.KindApp, appOne, from, to); err != nil {
		t.Fatal(err)
	}

	var scripts int

	for _, r := range h.fake.Requests() {
		if r.Path != warpExecPath {
			continue
		}

		scripts++

		if !warpScriptShape.Match(r.Body) {
			t.Fatalf("script = %q does not have the fixed shape", r.Body)
		}

		if r.Method != http.MethodPost {
			t.Fatalf("method = %s", r.Method)
		}
	}

	if scripts != 1 {
		t.Fatalf("scripts sent = %d, want 1", scripts)
	}
}

func TestConsumption_GrantRules(t *testing.T) {
	t.Parallel()

	off := allGrant() // billing switch off

	metricsOff := consumptionGrant()
	metricsOff.MetricsEnabled = false

	selection := consumptionGrant()
	selection.ResourceMode, selection.Apps = grants.ModeOnly, []string{appOne}

	otherOrg := consumptionGrant()
	otherOrg.OrgMode, otherOrg.Orgs = grants.ModeOnly, []string{orgB}

	tests := []struct {
		name  string
		grant grants.Grant
		app   string
		want  error
	}{
		{"billing switch off", off, appOne, grants.ErrBillingDisabled},
		{"metrics switch off", metricsOff, appOne, grants.ErrMetricsDisabled},
		{caseZeroGrant, grants.Grant{}, appOne, grants.ErrOrgNotGranted},
		{"organisation outside", otherOrg, appOne, grants.ErrOrgNotGranted},
		{"unlisted application", selection, appTwo, grants.ErrResourceNotGranted},
		{"listed application", selection, appOne, nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarnessWith(t, consumptionFixture())
			from, to := window()

			_, err := h.user(tc.grant).Consumption(context.Background(), orgA, grants.KindApp, tc.app, from, to)
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if tc.want != nil && len(h.fake.Requests()) != 0 {
				t.Fatalf("a refused read sent %d request(s)", len(h.fake.Requests()))
			}
		})
	}
}

// An add-on outside a resource selection is refused before any lookup.
func TestConsumption_UnlistedAddonIsRefusedBeforeLookup(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, consumptionFixture())
	g := consumptionGrant()
	g.ResourceMode, g.Addons = grants.ModeOnly, []string{addonOne}
	from, to := window()

	_, err := h.user(g).Consumption(context.Background(), orgA, grants.KindAddon, addonTwo, from, to)
	if !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Fatalf("err = %v, want ErrResourceNotGranted", err)
	}

	if n := len(h.fake.Requests()); n != 0 {
		t.Fatalf("a refused read sent %d request(s)", n)
	}
}

func TestConsumption_InvalidInputSendsNothing(t *testing.T) {
	t.Parallel()

	from, to := window()

	tests := map[string]func(*clever.UserClient) error{
		"window too long": func(u *clever.UserClient) error {
			_, err := u.Consumption(context.Background(), orgA, grants.KindApp, appOne, to.Add(-clever.MaxConsumptionRange-time.Hour), to)
			return err
		},
		"empty window": func(u *clever.UserClient) error {
			_, err := u.Consumption(context.Background(), orgA, grants.KindApp, appOne, to, to)
			return err
		},
		"reversed window": func(u *clever.UserClient) error {
			_, err := u.Consumption(context.Background(), orgA, grants.KindApp, appOne, to, from)
			return err
		},
		"organisation kind": func(u *clever.UserClient) error {
			_, err := u.Consumption(context.Background(), orgA, grants.KindOrg, orgA, from, to)
			return err
		},
		"id with a quote": func(u *clever.UserClient) error {
			_, err := u.Consumption(context.Background(), orgA, grants.KindApp, "app_1' 'x", from, to)
			return err
		},
		"organisation id with a quote": func(u *clever.UserClient) error {
			_, err := u.Consumption(context.Background(), "orga_1'", grants.KindApp, appOne, from, to)
			return err
		},
	}

	for name, run := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarnessWith(t, consumptionFixture())

			if err := run(h.user(consumptionGrant())); err == nil {
				t.Fatal("expected an error")
			}

			if n := len(h.fake.Requests()); n != 0 {
				t.Fatalf("invalid input sent %d request(s)", n)
			}
		})
	}
}

// The token may see more than was asked for: entries of other resources are
// dropped and counted, never returned.
func TestConsumption_DropsOtherResourcesEntries(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, consumptionFixture(), clevertest.WithForeignSeries())
	from, to := window()

	got, err := h.user(consumptionGrant()).Consumption(context.Background(), orgA, grants.KindApp, appOne, from, to)
	if err != nil {
		t.Fatal(err)
	}

	if got.Seconds != usageApp || got.Dropped < 1 {
		t.Fatalf("consumption = %+v, want %v seconds and a dropped entry", got, usageApp)
	}
}

// A failure of the exec route never carries the token (it is in the script).
func TestConsumption_ErrorsDoNotCarryTheToken(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, consumptionFixture(), clevertest.WithStatus(warpExecPath, http.StatusInternalServerError))
	from, to := window()

	_, err := h.user(consumptionGrant()).Consumption(context.Background(), orgA, grants.KindApp, appOne, from, to)
	if err == nil {
		t.Fatal("expected an error")
	}

	for _, token := range h.fake.IssuedMetricsTokens() {
		if strings.Contains(err.Error(), token) {
			t.Fatalf("the error carries a stats token: %v", err)
		}
	}
}

// The consumption token is its own purpose: a metrics token minted for the same
// resource must not answer a consumption query, and the reverse.
func TestConsumption_TokenIsNotSharedWithMetrics(t *testing.T) {
	t.Parallel()

	h := newHarnessWith(t, consumptionFixture())
	u := h.user(consumptionGrant())
	from, to := window()

	if _, err := u.Metrics(context.Background(), orgA, appOne, clever.MetricCPU, time.Hour); err != nil {
		t.Fatal(err)
	}

	if _, err := u.Consumption(context.Background(), orgA, grants.KindApp, appOne, from, to); err != nil {
		t.Fatal(err)
	}

	mints := 0

	for _, r := range h.fake.Requests() {
		if r.Operation == "stats_token" {
			mints++
		}
	}

	if mints != 2 {
		t.Fatalf("token mints = %d, want 2 (one per purpose)", mints)
	}
}
