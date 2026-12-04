package clever

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// A ResourceArg operation names an application or an add-on; an organisation
// (or any other kind) is refused even with the organisation's own id.
func TestWall_ResourceArgRefusesOtherKinds(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
	stats := opByName(t, "stats_token")

	for _, kind := range []grants.Kind{grants.KindOrg, "cluster"} {
		err := callDo(t, c, stats, callArgs{
			cred: testCred, grant: testGrant,
			params: map[string]string{orgParamV4: testOrgID}, resourceKind: kind, resource: testOrgID,
		})
		if !errors.Is(err, grants.ErrInvalidRequest) {
			t.Errorf("kind %q: err = %v, want ErrInvalidRequest", kind, err)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}

// Under a resource selection an add-on id outside the grant is refused with
// the resource refusal before any lookup: no upstream call, and the same answer
// whether the add-on exists or not.
func TestWall_UnselectedAddonRefusedWithoutLookup(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		// The existing add-on: a lookup would succeed for it.
		if r.URL.Path == "/v2/organisations/"+testOrgID+"/addons/addon_exists" {
			_, _ = io.WriteString(w, `{"id":"addon_exists","realId":"postgresql_1"}`)
			return
		}

		http.NotFound(w, r)
	})

	g := grantOf(grants.AccessRead, true, grants.ModeOnly)
	g.Addons = []string{"addon_granted"}

	for _, id := range []string{"addon_exists", "addon_missing"} {
		err := callDo(t, c, opByName(t, "get_addon"), callArgs{
			cred: testCred, grant: g, params: map[string]string{orgParamV2: testOrgID, paramAddon: id},
		})
		if !errors.Is(err, grants.ErrResourceNotGranted) {
			t.Errorf("%s: err = %v, want ErrResourceNotGranted", id, err)
		}
	}

	if hits.Load() != 0 {
		t.Fatalf("%d lookup(s) reached the server", hits.Load())
	}
}

// A caller's cookie jar never reaches the shared client: cookies would cross users.
func TestNew_DropsCookieJar(t *testing.T) {
	t.Parallel()

	c := New(Config{BaseURL: "https://api.example.com", HTTP: &http.Client{Jar: fakeJar{}}})
	if c.http.Jar != nil {
		t.Fatal("the shared client keeps a cookie jar")
	}
}

type fakeJar struct{ http.CookieJar }

// Only the request-token step may go out without an access token: Self,
// Summary and RevokeToken with empty credentials are refused before sending.
func TestPreGrant_EmptyTokenRefusedExceptRequestToken(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
	ctx := context.Background()

	if _, err := c.Self(ctx, Credentials{}); err == nil {
		t.Error("Self accepted empty credentials")
	}

	if _, err := c.Summary(ctx, Credentials{}); err == nil {
		t.Error("Summary accepted empty credentials")
	}

	if err := c.RevokeToken(ctx, Credentials{}, "tok"); err == nil {
		t.Error("RevokeToken accepted empty credentials")
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}
