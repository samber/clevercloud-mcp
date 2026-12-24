package clever

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	testClientID = "client_1"

	// caseOrgOutside names the table row of a call on an organisation the grant leaves out.
	caseOrgOutside = "organisation outside"
)

// testGrant allows everything: tests of other behaviour use it so the wall lets
// every call through.
var testGrant = &grants.Grant{
	UserID: testUserID, ClientID: testClientID, Access: grants.AccessWrite,
	OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll, MetricsEnabled: true,
}

func grantOf(access grants.Access, metrics bool, resources grants.Mode) *grants.Grant {
	return &grants.Grant{
		UserID: testUserID, ClientID: testClientID, Access: access,
		OrgMode: grants.ModeOnly, Orgs: []string{testOrgID},
		ResourceMode: resources, Apps: []string{testAppID}, MetricsEnabled: metrics,
	}
}

func TestWall_NonAllowlistedPathIsRefused(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	for _, op := range []Op{
		{Method: http.MethodGet, PathTemplate: selfKeysPath, Class: grants.ClassRead},
		{Method: http.MethodGet, PathTemplate: "/v2/organisations/{id}/applications/{appId}/secrets", Class: grants.ClassRead, OrgParam: "id"},
		{Method: http.MethodDelete, PathTemplate: orgsPath, Class: grants.ClassWrite, OrgParam: "id"},
		{Method: http.MethodDelete, PathTemplate: orgsPath + "/applications/{appId}/env", Class: grants.ClassWrite, OrgParam: "id"},
		// The table, not the op the caller passes, decides: a lookalike with a read class is still unlisted.
		{Method: http.MethodPost, PathTemplate: orgListPath, Class: grants.ClassRead},
	} {
		err := callDo(t, c, op, callArgs{cred: testCred, grant: testGrant, params: map[string]string{"id": testOrgID, paramApp: testAppID}})

		if ce := asError(t, err); ce.Kind != KindNotAllowed {
			t.Errorf("%s %s: kind = %s", op.Method, op.PathTemplate, ce.Kind)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}

func TestWall_SelfRoutesRefused(t *testing.T) {
	t.Parallel()

	for _, op := range Operations {
		if !op.PreGrant && strings.HasPrefix(op.PathTemplate, "/v2/self") {
			t.Errorf("%s: a grant-bound operation reaches %s", op.Name, op.PathTemplate)
		}
	}

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/v2/self"},
		{http.MethodGet, selfKeysPath},
		{http.MethodGet, "/v2/self/emails"},
		{http.MethodDelete, "/v2/self/tokens/abc"},
		{http.MethodPost, selfKeysPath},
	} {
		req, err := http.NewRequestWithContext(context.Background(), tc.method, c.baseURL+tc.path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		// A grant-bound generated client never reaches a self route, the sign-in ones included.
		if _, err := c.apiDoer(testCred, testGrant).Do(req); err == nil { //nolint:bodyclose // the call must fail.
			t.Errorf("%s %s accepted", tc.method, tc.path)
		} else if ce := asError(t, err); ce.Kind != KindNotAllowed {
			t.Errorf("%s %s: kind = %s", tc.method, tc.path, ce.Kind)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}

func TestWall_NoGrantNoCall(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	for _, op := range Operations {
		if op.PreGrant {
			continue
		}

		params := map[string]string{}

		for _, name := range []string{op.OrgParam, op.ResourceParam} {
			if name != "" {
				params[name] = "x"
			}
		}

		err := callDo(t, c, op, callArgs{cred: testCred, params: params})
		if !errors.Is(err, ErrNoGrant) {
			t.Errorf("%s: err = %v, want ErrNoGrant", op.Name, err)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}

func TestWall_PreGrantOperationsSkipTheWall(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })

	if err := callDo(t, c, opSelf, callArgs{cred: testCred}); err != nil {
		t.Fatal(err)
	}

	if hits.Load() != 1 {
		t.Fatalf("hits = %d", hits.Load())
	}
}

func TestWall_MetricsClass(t *testing.T) {
	t.Parallel()

	stats := opByName(t, "stats_token")
	params := map[string]string{orgParamV4: testOrgID}

	other := &grants.Grant{Access: grants.AccessRead, OrgMode: grants.ModeOnly, Orgs: []string{"other"}, ResourceMode: grants.ModeAll, MetricsEnabled: true}

	tests := []struct {
		name  string
		grant *grants.Grant
		kind  grants.Kind
		id    string
		want  error
		hits  int32
	}{
		{"disabled", grantOf(grants.AccessWrite, false, grants.ModeAll), grants.KindApp, testAppID, grants.ErrMetricsDisabled, 0},
		{"disabled under a selection", grantOf(grants.AccessRead, false, grants.ModeOnly), grants.KindApp, testAppID, grants.ErrMetricsDisabled, 0},
		{"no grant", nil, grants.KindApp, testAppID, ErrNoGrant, 0},
		// The mint is scoped to one resource, so a selection allows it for a
		// granted resource only.
		{"granted resource under a selection", grantOf(grants.AccessRead, true, grants.ModeOnly), grants.KindApp, testAppID, nil, 1},
		{"ungranted resource under a selection", grantOf(grants.AccessRead, true, grants.ModeOnly), grants.KindApp, "app_other", grants.ErrResourceNotGranted, 0},
		{"no resource named", grantOf(grants.AccessRead, true, grants.ModeAll), "", "", grants.ErrInvalidRequest, 0},
		{caseOrgOutside, other, grants.KindApp, testAppID, grants.ErrOrgNotGranted, 0},
		{"allowed", grantOf(grants.AccessRead, true, grants.ModeAll), grants.KindApp, testAppID, nil, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })

			err := callDo(t, c, stats, callArgs{cred: testCred, grant: tc.grant, params: params, resourceKind: tc.kind, resource: tc.id})
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if hits.Load() != tc.hits {
				t.Fatalf("hits = %d, want %d", hits.Load(), tc.hits)
			}
		})
	}
}

// The resource mint routes carry the resource in their path: the wall checks it as
// a metrics read of that application, like any path resource.
func TestWall_ResourceStatsTokenRoutes(t *testing.T) {
	t.Parallel()

	app := opByName(t, "stats_token_app")

	tests := []struct {
		name  string
		grant *grants.Grant
		id    string
		want  error
		hits  int32
	}{
		{"metrics off", grantOf(grants.AccessWrite, false, grants.ModeAll), testAppID, grants.ErrMetricsDisabled, 0},
		{"granted resource under a selection", grantOf(grants.AccessRead, true, grants.ModeOnly), testAppID, nil, 1},
		{"ungranted resource under a selection", grantOf(grants.AccessRead, true, grants.ModeOnly), "app_unlisted", grants.ErrResourceNotGranted, 0},
		{"allowed", grantOf(grants.AccessRead, true, grants.ModeAll), testAppID, nil, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })

			err := callDo(t, c, app, callArgs{cred: testCred, grant: tc.grant, params: map[string]string{orgParamV4: testOrgID, paramApp: tc.id}})
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if hits.Load() != tc.hits {
				t.Fatalf("hits = %d, want %d", hits.Load(), tc.hits)
			}
		})
	}

	// An add-on outside a selection is refused before any lookup.
	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })

	err := callDo(t, c, opByName(t, "stats_token_addon"), callArgs{
		cred: testCred, grant: grantOf(grants.AccessRead, true, grants.ModeOnly),
		params: map[string]string{orgParamV4: testOrgID, paramAddon: "addon_other"},
	})
	if !errors.Is(err, grants.ErrResourceNotGranted) || hits.Load() != 0 {
		t.Fatalf("ungranted add-on: err = %v, hits = %d", err, hits.Load())
	}
}

func TestWall_OrgLevelWriteUnderResourceSelectionIsRefused(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})
	synthetic := Op{Name: "synthetic_org_write", Class: grants.ClassWrite, OrgParam: "id"}
	args := func(g *grants.Grant) callArgs {
		return callArgs{grant: g, params: map[string]string{"id": testOrgID}}
	}

	_, err := c.wall(context.Background(), synthetic, args(grantOf(grants.AccessWrite, true, grants.ModeOnly)))
	if !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Fatalf("err = %v, want ErrResourceNotGranted", err)
	}

	if _, err := c.wall(context.Background(), synthetic, args(grantOf(grants.AccessWrite, true, grants.ModeAll))); err != nil {
		t.Fatalf("an all-resources selection allows an organisation-level write: %v", err)
	}

	if _, err := c.wall(context.Background(), synthetic, args(grantOf(grants.AccessRead, true, grants.ModeAll))); !errors.Is(err, grants.ErrReadOnly) {
		t.Fatalf("err = %v, want ErrReadOnly", err)
	}

	// An operation with a zero class, or an account-level write, never passes.
	for _, op := range []Op{
		{Name: "zero_class", OrgParam: "id"},
		{Name: "account_write", Class: grants.ClassWrite},
		{Name: "account_secret", Class: grants.ClassSecret},
	} {
		if _, err := c.wall(context.Background(), op, args(testGrant)); !errors.Is(err, grants.ErrInvalidRequest) {
			t.Errorf("%s: err = %v, want ErrInvalidRequest", op.Name, err)
		}
	}
}

func TestWall_MissingOrganisationParamIsRefused(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	for _, params := range []map[string]string{nil, {"id": ""}, {paramApp: testAppID}} {
		_, err := c.wall(context.Background(), opByName(t, "get_application"), callArgs{grant: testGrant, params: params})
		if !errors.Is(err, grants.ErrOrgNotGranted) {
			t.Errorf("params %v: err = %v, want ErrOrgNotGranted", params, err)
		}
	}
}

func TestApiDoer_UsesTheWall(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)

		_, _ = io.WriteString(w, `{"id":"app_1"}`)
	})

	readOnly := c.For(testCred, *grantOf(grants.AccessRead, true, grants.ModeOnly))

	cli, err := readOnly.apiClient()
	if err != nil {
		t.Fatal(err)
	}

	// The write route is refused by the grant, whatever the generated client asks.
	_, err = cli.DeployApplicationWithResponse(context.Background(), testOrgID, testAppID, nil)
	if !errors.Is(err, grants.ErrReadOnly) {
		t.Fatalf("redeploy: err = %v, want ErrReadOnly", err)
	}

	// An organisation or an application outside the grant never reaches the server.
	if _, err = cli.GetApplicationWithResponse(context.Background(), "orga_other", testAppID); !errors.Is(err, grants.ErrOrgNotGranted) {
		t.Fatalf("other organisation: err = %v, want ErrOrgNotGranted", err)
	}

	if _, err = cli.GetApplicationWithResponse(context.Background(), testOrgID, "app_other"); !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Fatalf("other application: err = %v, want ErrResourceNotGranted", err)
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}

	// The granted read goes through.
	resp, err := cli.GetApplicationWithResponse(context.Background(), testOrgID, testAppID)
	if err != nil || resp.StatusCode() != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("granted read: err=%v hits=%d", err, hits.Load())
	}
}

func TestApiDoer_UnfilteredOrganisationListNeedsAllOrganisations(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `[]`) })

	// A selection of organisations must not see the whole account list through the
	// generated client, which has no filter.
	cli, err := c.For(testCred, *grantOf(grants.AccessRead, true, grants.ModeAll)).apiClient()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := cli.ListOrganisationsWithResponse(context.Background()); err == nil {
		t.Fatal("organisation list accepted for an organisation selection")
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}

func TestAddonCache_IsBoundedAndSafe(t *testing.T) {
	t.Parallel()

	cache := newAddonCache(func() time.Time { return time.Unix(0, 0) })

	for i := range 3 * maxAddonCacheEntries {
		cache.put("org", "real_"+strconv.Itoa(i), "addon_"+strconv.Itoa(i))
	}

	if n := cache.size(); n > maxAddonCacheEntries {
		t.Fatalf("cache holds %d entries, cap %d", n, maxAddonCacheEntries)
	}
}
