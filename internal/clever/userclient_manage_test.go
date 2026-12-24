package clever_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	appBase      = "/v2/organisations/" + orgA + "/applications/" + appOne
	deploymentID = "dep_1"
	// zoneParis and namespaceDefault are the zone and the redirection namespace the fake serves.
	zoneParis        = "par"
	namespaceDefault = "default"
	secretValue      = "n3w-s3cret-value-9f"
	// opNameUpdateApplication is the operation name of the PUT application route.
	opNameUpdateApplication = "update_application"
)

// managedCall is one typed method of the management operations, with the
// operation name it runs and whether it needs a write grant.
type managedCall struct {
	op    string
	write bool
	run   func(ctx context.Context, u *clever.UserClient, org, app string) error
}

func managedCalls() []managedCall {
	one, flavor := 2, "M"

	return []managedCall{
		{"get_deployment", false, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			_, err := u.Deployment(ctx, org, app, deploymentID)
			return err
		}},
		{"list_vhosts", false, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			_, err := u.Vhosts(ctx, org, app)
			return err
		}},
		{"list_instances", false, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			_, err := u.Instances(ctx, org, app)
			return err
		}},
		{"application_exposed_env", false, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			_, err := u.ExposedEnv(ctx, org, app)
			return err
		}},
		{"list_tcp_redirs", false, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			_, err := u.TCPRedirections(ctx, org, app)
			return err
		}},
		{"list_udp_redirs", false, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			_, err := u.UDPRedirections(ctx, org, app)
			return err
		}},
		{"stop_application", true, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			return u.StopApplication(ctx, org, app)
		}},
		{"cancel_deployment", true, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			return u.CancelDeployment(ctx, org, app, deploymentID)
		}},
		{opNameUpdateApplication, true, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			// The update merges into the settings just read: the read is a request of
			// its own, a plain read the wall allows a read-only grant.
			current, err := u.ApplicationSettings(ctx, org, app)
			if err != nil {
				return err
			}

			return u.UpdateApplication(ctx, org, app, current, clever.ApplicationUpdate{MaxInstances: &one, MinFlavor: &flavor})
		}},
		{"put_vhost", true, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			return u.PutVhost(ctx, org, app, "a.example.test")
		}},
		{"delete_vhost", true, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			// The fake answers 404 for a domain the application lacks, so add it first.
			if err := u.PutVhost(ctx, org, app, "a.example.test"); err != nil {
				return err
			}

			return u.DeleteVhost(ctx, org, app, "a.example.test")
		}},
		{"put_env_var", true, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			return u.PutEnvVar(ctx, org, app, clever.EnvVar{Name: "NEW_VAR", Value: secretValue})
		}},
		{"delete_env_var", true, func(ctx context.Context, u *clever.UserClient, org, app string) error {
			return u.DeleteEnvVar(ctx, org, app, "A_PLAIN")
		}},
	}
}

// Every new operation is refused by the wall before any request: read-only grant
// on a write, an organisation or an application outside the selection.
func TestManage_WallDeniesBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	for _, mc := range managedCalls() {
		cases := []struct {
			name  string
			grant grants.Grant
			org   string
			app   string
			want  error
		}{
			{"org outside", writeGrant([]string{appOne}, nil), orgB, appForgn, grants.ErrOrgNotGranted},
			{"app outside", writeGrant([]string{appOne}, nil), orgA, appTwo, grants.ErrResourceNotGranted},
			{caseZeroGrant, grants.Grant{}, orgA, appOne, grants.ErrOrgNotGranted},
		}

		if mc.write {
			cases = append(cases, struct {
				name  string
				grant grants.Grant
				org   string
				app   string
				want  error
			}{"read-only", onlyGrant([]string{appOne}, nil), orgA, appOne, grants.ErrReadOnly})
		}

		for _, tc := range cases {
			t.Run(mc.op+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				h := newHarness(t)

				err := mc.run(context.Background(), h.user(tc.grant), tc.org, tc.app)
				if !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}

				requireNothingWrittenBy(t, h, mc, tc.name)
			})
		}
	}
}

// requireNothingWrittenBy fails when a refused call sent anything: except the
// settings read an update starts with, which a read-only grant may make.
func requireNothingWrittenBy(t *testing.T, h *harness, mc managedCall, name string) {
	t.Helper()

	reqs := h.fake.Requests()

	if mc.op == opNameUpdateApplication && name == "read-only" {
		for _, r := range reqs {
			if r.Method != http.MethodGet {
				t.Fatalf("a read-only update sent %s %s", r.Method, r.Path)
			}
		}

		return
	}

	if len(reqs) != 0 || h.rt.count() != 0 {
		t.Fatalf("%d request(s) left the client", len(reqs))
	}
}

// With a matching grant every typed method reaches its own operation, signed,
// once; metrics being off changes nothing.
func TestManage_GrantedCallsReachTheirOperation(t *testing.T) {
	t.Parallel()

	for _, mc := range managedCalls() {
		t.Run(mc.op, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)

			g := writeGrant([]string{appOne}, nil)
			g.MetricsEnabled = false

			if err := mc.run(context.Background(), h.user(g), orgA, appOne); err != nil {
				t.Fatal(err)
			}

			var hits []clevertest.Recorded

			for _, r := range h.fake.Requests() {
				if r.Operation == mc.op {
					hits = append(hits, r)
				}
			}

			if len(hits) != 1 || !hits[0].SignatureOK || hits[0].Status != http.StatusOK {
				t.Fatalf("requests for %s = %+v", mc.op, hits)
			}
		})
	}
}

func TestManage_CatalogsNeedAUsableGrantOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	calls := map[string]func(u *clever.UserClient) error{
		"list_addon_providers": func(u *clever.UserClient) error { _, err := u.AddonProviders(ctx); return err },
		"list_flavors":         func(u *clever.UserClient) error { _, err := u.Flavors(ctx); return err },
		"list_zones":           func(u *clever.UserClient) error { _, err := u.Zones(ctx); return err },
	}

	for name, run := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			// A read-only selection of one application reads the catalog.
			h := newHarness(t)
			if err := run(h.user(onlyGrant([]string{appOne}, nil))); err != nil {
				t.Fatal(err)
			}

			if !slices.Contains(h.operations(), name) {
				t.Fatalf("operations = %v", h.operations())
			}

			// An unusable grant is refused with no request.
			h = newHarness(t)
			if err := run(h.user(grants.Grant{})); !errors.Is(err, grants.ErrOrgNotGranted) {
				t.Fatalf("zero grant: err = %v", err)
			}

			if len(h.fake.Requests()) != 0 {
				t.Fatal("a request left the client")
			}
		})
	}
}

// mustRead fails the test on a read error and returns the value.
func mustRead[T any](t *testing.T, v T, err error) T {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}

	return v
}

func expectEqual(t *testing.T, what string, got, want any) {
	t.Helper()

	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %+v, want %+v", what, got, want)
	}
}

func TestManage_DeploymentAndDomainReadsDecode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	u := newHarness(t).user(onlyGrant([]string{appOne}, nil))

	dep, err := u.Deployment(ctx, orgA, appOne, deploymentID)
	dep = mustRead(t, dep, err)
	expectEqual(t, "deployment", []string{dep.ID, dep.State, dep.Commit, dep.Action, dep.Cause}, []string{deploymentID, "OK", "abc123", "DEPLOY", "Manual redeploy"})
	expectEqual(t, "deployment instances", dep.Instances, 1)

	vhosts, err := u.Vhosts(ctx, orgA, appOne)
	expectEqual(t, "vhosts", mustRead(t, vhosts, err), []string{"web.example.test"})

	instances, err := u.Instances(ctx, orgA, appOne)

	list := mustRead(t, instances, err)
	if len(list) != 1 {
		t.Fatalf("instances = %+v", list)
	}

	expectEqual(t, "instance", []string{list[0].State, list[0].Flavor}, []string{"UP", "XS"})

	if list[0].CreatedAt.IsZero() {
		t.Error("instance creation date not decoded")
	}
}

func TestManage_EnvAndRedirectionReadsDecode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	u := newHarness(t).user(onlyGrant([]string{appOne}, nil))

	exposed, err := u.ExposedEnv(ctx, orgA, appOne)
	expectEqual(t, "exposed env", []clever.EnvVar(mustRead(t, exposed, err)), []clever.EnvVar{{Name: "EXPOSED_A", Value: "a-value"}, {Name: "EXPOSED_B", Value: "b-value"}})

	tcp, err := u.TCPRedirections(ctx, orgA, appOne)
	expectEqual(t, "tcp", mustRead(t, tcp, err), []clever.Redirection{{Namespace: namespaceDefault, Port: 5000}})

	udp, err := u.UDPRedirections(ctx, orgA, appOne)
	expectEqual(t, "udp", mustRead(t, udp, err), []clever.Redirection{{Namespace: namespaceDefault, Port: 5001}})
}

func TestManage_CatalogReadsDecode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	u := newHarness(t).user(onlyGrant([]string{appOne}, nil))

	providers, err := u.AddonProviders(ctx)
	expectEqual(t, "providers", mustRead(t, providers, err), []clever.AddonProvider{{
		ID: providerPostgres, Name: "PostgreSQL", Description: "Managed PostgreSQL", Status: "RELEASE",
		Regions: []string{zoneParis}, Plans: []clever.AddonPlan{{ID: "plan_dev", Name: "DEV"}, {ID: "plan_pro", Name: "PRO", Price: 12.5}},
	}})

	flavors, err := u.Flavors(ctx)
	expectEqual(t, "flavors", mustRead(t, flavors, err), []clever.Flavor{{Name: "XS", CPUs: 1, MemoryMB: 1024, Available: true}})

	zones, err := u.Zones(ctx)
	expectEqual(t, "zones", mustRead(t, zones, err), []clever.Zone{{ID: zoneParis, Name: "Paris", Provider: "test", Tags: []string{"region:eu"}}})
}

func TestManage_DomainWritesChangeTheFake(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	h := newHarness(t)
	u := h.user(writeGrant([]string{appOne}, nil))

	if err := u.PutVhost(ctx, orgA, appOne, "shop.example.test"); err != nil {
		t.Fatal(err)
	}

	if vhosts, _ := u.Vhosts(ctx, orgA, appOne); !slices.Contains(vhosts, "shop.example.test") {
		t.Fatalf("vhosts = %v", vhosts)
	}

	if err := u.DeleteVhost(ctx, orgA, appOne, "shop.example.test"); err != nil {
		t.Fatal(err)
	}

	if vhosts, _ := u.Vhosts(ctx, orgA, appOne); slices.Contains(vhosts, "shop.example.test") {
		t.Fatalf("vhosts = %v", vhosts)
	}
}

func TestManage_EnvWritesChangeTheFake(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	h := newHarness(t)
	u := h.user(writeGrant([]string{appOne}, nil))

	// Env: set, read back, delete; a missing variable is a not-found.
	if err := u.PutEnvVar(ctx, orgA, appOne, clever.EnvVar{Name: "NEW_VAR", Value: secretValue}); err != nil {
		t.Fatal(err)
	}

	env, err := u.Env(ctx, orgA, appOne)
	if err != nil || !slices.Contains(env, clever.EnvVar{Name: "NEW_VAR", Value: secretValue}) {
		t.Fatalf("env = %v, %v", env, err)
	}

	if err := u.DeleteEnvVar(ctx, orgA, appOne, "NEW_VAR"); err != nil {
		t.Fatal(err)
	}

	var ce *clever.Error
	if err := u.DeleteEnvVar(ctx, orgA, appOne, "NEW_VAR"); !errors.As(err, &ce) || ce.Kind != clever.KindNotFound {
		t.Fatalf("second delete: err = %v", err)
	}
}

func TestManage_UpdateWritesChangeTheFake(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	h := newHarness(t)
	u := h.user(writeGrant([]string{appOne}, nil))

	// Scaling: the PUT body names the application and carries no env.
	minI, maxI := 1, 3

	current, err := u.ApplicationSettings(ctx, orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	if err := u.UpdateApplication(ctx, orgA, appOne, current, clever.ApplicationUpdate{MinInstances: &minI, MaxInstances: &maxI}); err != nil {
		t.Fatal(err)
	}

	detail, err := u.Application(ctx, orgA, appOne)
	if err != nil || detail.MinInstances != 1 || detail.MaxInstances != 3 {
		t.Fatalf("detail = %+v, %v", detail, err)
	}

	for _, r := range h.fake.Requests() {
		if r.Operation != opNameUpdateApplication {
			continue
		}

		var body map[string]any
		if err := json.Unmarshal(r.Body, &body); err != nil || body["name"] != appOneName || body["env"] != nil || r.Method != http.MethodPut {
			t.Fatalf("update request = %s %s", r.Method, r.Body)
		}
	}
}

// The PUT sends every setting it read back as it was, with only the requested
// limits replaced. The fake treats a setting missing from the body as reset to its
// default, so a body of the limits alone would fail the second half of this test.
func TestManage_UpdateKeepsEverySettingTheRequestDidNotMention(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	settings := clevertest.Settings{Description: "the shop", ForceHTTPS: "ENABLED", StickySessions: true, CancelOnPush: true, Branch: "release"}
	orgs := []clevertest.Org{{ID: orgA, Name: orgNameAcme, Apps: []clevertest.App{{ID: appOne, Name: appOneName, Settings: settings, Env: map[string]string{"DB_PASSWORD": passwordValue}}}}}
	h := newHarnessWith(t, orgs)
	u := h.user(writeGrant([]string{appOne}, nil))

	current, err := u.ApplicationSettings(ctx, orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	maxI := 3
	if err := u.UpdateApplication(ctx, orgA, appOne, current, clever.ApplicationUpdate{MaxInstances: &maxI}); err != nil {
		t.Fatal(err)
	}

	body := lastUpdateBody(t, h)

	requireFields(t, body, map[string]any{
		"name": appOneName, "description": "the shop", "forceHttps": "ENABLED", "stickySessions": true, "cancelOnPush": true,
		"branch": "release", "archived": false, "favourite": false, "homogeneous": false, "separateBuild": false,
		"redeployOnLinkedEnvChange": false, "shutdownable": true, "zone": zoneParis, "instanceLifetime": "REGULAR",
		"minInstances": float64(1), "maxInstances": float64(maxI),
	})

	// The environment is never sent, and no value of it is in the body.
	if _, has := body["env"]; has || strings.Contains(string(mustJSON(t, body)), passwordValue) {
		t.Errorf("the PUT body carries the environment: %v", body)
	}

	// What the application serves afterwards is what it had.
	after, err := u.ApplicationSettings(ctx, orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	if after.MaxInstances != maxI || after.MinInstances != 1 || after.Branch != "release" {
		t.Errorf("settings after = %+v", after)
	}

	// A second update, built from what the application serves now, carries the same
	// settings: the first one did not reset any of them.
	again, err := u.ApplicationSettings(ctx, orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	if err := u.UpdateApplication(ctx, orgA, appOne, again, clever.ApplicationUpdate{MaxInstances: &maxI}); err != nil {
		t.Fatal(err)
	}

	second := lastUpdateBody(t, h)

	if !reflect.DeepEqual(second, body) {
		t.Errorf("second PUT body = %v, want the first one's %v", second, body)
	}
}

// lastUpdateBody is the decoded body of the last PUT application the fake received.
func lastUpdateBody(t *testing.T, h *harness) map[string]any {
	t.Helper()

	var last []byte

	for _, r := range h.fake.Requests() {
		if r.Operation == opNameUpdateApplication {
			last = r.Body
		}
	}

	var body map[string]any
	if err := json.Unmarshal(last, &body); err != nil {
		t.Fatalf("PUT body %s: %v", last, err)
	}

	return body
}

func requireFields(t *testing.T, body, want map[string]any) {
	t.Helper()

	for k, v := range want {
		if body[k] != v {
			t.Errorf("PUT body %s = %v, want %v (body: %v)", k, body[k], v, body)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()

	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func TestManage_UpdateRefusesWhatCannotBeMerged(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	h := newHarness(t)
	u := h.user(writeGrant([]string{appOne}, nil))

	current, err := u.ApplicationSettings(ctx, orgA, appOne)
	if err != nil {
		t.Fatal(err)
	}

	two, huge := 2, math.MaxInt32+1
	before := len(h.fake.Requests())

	cases := map[string]func() error{
		// The fixture runs 1 to 1: a minimum of 2 alone passes the shape check but not the merge.
		"minimum above the current maximum": func() error {
			return u.UpdateApplication(ctx, orgA, appOne, current, clever.ApplicationUpdate{MinInstances: &two})
		},
		"count beyond what the request carries": func() error {
			return u.UpdateApplication(ctx, orgA, appOne, current, clever.ApplicationUpdate{MaxInstances: &huge})
		},
		"no settings read first": func() error {
			return u.UpdateApplication(ctx, orgA, appOne, clever.ApplicationSettings{}, clever.ApplicationUpdate{MaxInstances: &two})
		},
	}

	for name, run := range cases {
		if err := run(); !errors.Is(err, grants.ErrInvalidRequest) {
			t.Errorf("%s: err = %v, want ErrInvalidRequest", name, err)
		}
	}

	if n := len(h.fake.Requests()) - before; n != 0 {
		t.Errorf("%d requests for refused updates", n)
	}
}

func TestManage_LifecycleWritesChangeTheFake(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	h := newHarness(t)
	u := h.user(writeGrant([]string{appOne}, nil))

	// Cancel marks the deployment, stop empties the instance list, a redeploy brings it back.
	if err := u.CancelDeployment(ctx, orgA, appOne, deploymentID); err != nil {
		t.Fatal(err)
	}

	if dep, _ := u.Deployment(ctx, orgA, appOne, deploymentID); dep.State != "CANCELLED" {
		t.Fatalf("deployment = %+v", dep)
	}

	if err := u.StopApplication(ctx, orgA, appOne); err != nil {
		t.Fatal(err)
	}

	if inst, _ := u.Instances(ctx, orgA, appOne); len(inst) != 0 {
		t.Fatalf("instances after stop = %+v", inst)
	}

	if _, err := u.Redeploy(ctx, orgA, appOne, true); err != nil {
		t.Fatal(err)
	}

	if inst, _ := u.Instances(ctx, orgA, appOne); len(inst) != 1 {
		t.Fatalf("instances after redeploy = %+v", inst)
	}
}

func TestManage_InvalidInputIsRefusedBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	zero, one, two, huge := 0, 1, 2, strings.Repeat("v", 64<<10+1)
	badFlavor := "M L"

	tests := map[string]func(u *clever.UserClient) error{
		"empty update": func(u *clever.UserClient) error {
			return u.UpdateApplication(ctx, orgA, appOne, clever.ApplicationSettings{}, clever.ApplicationUpdate{})
		},
		"zero min": func(u *clever.UserClient) error {
			return u.UpdateApplication(ctx, orgA, appOne, clever.ApplicationSettings{}, clever.ApplicationUpdate{MinInstances: &zero})
		},
		"min above max": func(u *clever.UserClient) error {
			return u.UpdateApplication(ctx, orgA, appOne, clever.ApplicationSettings{}, clever.ApplicationUpdate{MinInstances: &two, MaxInstances: &one})
		},
		"flavor shape": func(u *clever.UserClient) error {
			return u.UpdateApplication(ctx, orgA, appOne, clever.ApplicationSettings{}, clever.ApplicationUpdate{MinFlavor: &badFlavor})
		},
		"env name slash": func(u *clever.UserClient) error {
			return u.PutEnvVar(ctx, orgA, appOne, clever.EnvVar{Name: "A/B", Value: "x"})
		},
		"env name empty": func(u *clever.UserClient) error {
			return u.PutEnvVar(ctx, orgA, appOne, clever.EnvVar{Name: "", Value: "x"})
		},
		"env name digit": func(u *clever.UserClient) error { return u.DeleteEnvVar(ctx, orgA, appOne, "1A") },
		"env value too large": func(u *clever.UserClient) error {
			return u.PutEnvVar(ctx, orgA, appOne, clever.EnvVar{Name: "A", Value: huge})
		},
		"domain space":         func(u *clever.UserClient) error { return u.PutVhost(ctx, orgA, appOne, "a b") },
		"domain dotdot":        func(u *clever.UserClient) error { return u.DeleteVhost(ctx, orgA, appOne, "..") },
		"domain empty":         func(u *clever.UserClient) error { return u.PutVhost(ctx, orgA, appOne, "") },
		"domain empty label":   func(u *clever.UserClient) error { return u.PutVhost(ctx, orgA, appOne, "a..example.test") },
		"domain leading dot":   func(u *clever.UserClient) error { return u.PutVhost(ctx, orgA, appOne, ".example.test") },
		"domain leading slash": func(u *clever.UserClient) error { return u.PutVhost(ctx, orgA, appOne, "/example.test") },
		"domain path climbs": func(u *clever.UserClient) error {
			return u.DeleteVhost(ctx, orgA, appOne, "a.example.test/../../env/DB_PASSWORD")
		},
		"domain path dot":   func(u *clever.UserClient) error { return u.PutVhost(ctx, orgA, appOne, "a.example.test/./x") },
		"deployment dotdot": func(u *clever.UserClient) error { return u.CancelDeployment(ctx, orgA, appOne, "../x") },
		"deployment get":    func(u *clever.UserClient) error { _, err := u.Deployment(ctx, orgA, appOne, ""); return err },
		"commit not hex": func(u *clever.UserClient) error {
			_, err := u.RedeployCommit(ctx, orgA, appOne, "main", true)
			return err
		},
		"commit too short": func(u *clever.UserClient) error {
			_, err := u.RedeployCommit(ctx, orgA, appOne, "abc12", true)
			return err
		},
	}

	for name, run := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)

			if err := run(h.user(allGrant())); !errors.Is(err, grants.ErrInvalidRequest) {
				t.Fatalf("err = %v, want ErrInvalidRequest", err)
			}

			if len(h.fake.Requests()) != 0 {
				t.Fatal("a request left the client")
			}
		})
	}
}

func TestRedeployCommit_SendsCommitAndCacheFlags(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	u := h.user(writeGrant([]string{appOne}, nil))

	const sha = "0123abc"

	for _, tc := range []struct {
		commit   string
		useCache bool
		want     string
	}{
		{"", true, ""},
		{sha, true, "commit=0123abc"},
		{sha, false, "commit=0123abc&useCache=no"},
		{"", false, "useCache=no"},
	} {
		if id, err := u.RedeployCommit(context.Background(), orgA, appOne, tc.commit, tc.useCache); err != nil || id == "" {
			t.Fatalf("%+v: id=%q err=%v", tc, id, err)
		}
	}

	var queries []string

	for _, r := range h.fake.Requests() {
		if r.Operation == "redeploy_application" {
			queries = append(queries, r.RawQuery)
		}
	}

	if want := []string{"", "commit=0123abc", "commit=0123abc&useCache=no", "useCache=no"}; !slices.Equal(queries, want) {
		t.Fatalf("queries = %v, want %v", queries, want)
	}
}

// A failing env write must not carry the value anywhere the client reports:
// not the error, not the debug log. The value did reach the fake (the control),
// and a 5xx is not retried.
func TestPutEnvVar_ErrorPathNeverShowsTheValue(t *testing.T) {
	t.Parallel()

	const envPath = appBase + "/env/SECRET_KEY"

	fake := clevertest.New(t, clevertest.WithStatus(envPath, http.StatusInternalServerError))
	cred := fake.AddUser(testUser, fixture())

	var logs bytes.Buffer

	c := clever.New(clever.Config{
		BaseURL:  fake.URL(),
		Consumer: fake.Consumer(),
		Log:      slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})

	u := c.For(cred, allGrant())

	err := u.PutEnvVar(context.Background(), orgA, appOne, clever.EnvVar{Name: "SECRET_KEY", Value: secretValue})

	var ce *clever.Error
	if !errors.As(err, &ce) || ce.Kind != clever.KindUpstream {
		t.Fatalf("err = %v, want an upstream error", err)
	}

	for _, out := range []string{err.Error(), logs.String(), ce.Error()} {
		if strings.Contains(out, secretValue) {
			t.Fatalf("the value leaked: %s", out)
		}
	}

	var puts int

	for _, r := range fake.Requests() {
		if r.Method == http.MethodPut && r.Path == envPath {
			puts++
		}
	}

	if puts != 1 {
		t.Fatalf("PUT sent %d times, want exactly 1 (a write is not retried on 5xx)", puts)
	}
}
