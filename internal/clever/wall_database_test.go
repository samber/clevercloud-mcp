package clever

import (
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// The add-on provider routes carry their organisation and add-on in the call: the
// wall refuses each one before any request when the engine's switch is off, the
// organisation is outside the selection, there is no grant or the call names no
// resource. (A call that passes needs the add-on lookup; the UserClient tests
// cover it.)
func TestWall_ProviderRoutesAreRefusedBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	ops := map[string]grants.Class{
		"postgresql_readonly_users":       grants.ClassPostgresRead,
		"postgresql_create_readonly_user": grants.ClassPostgresRead,
		"mysql_readonly_users":            grants.ClassMySQLRead,
		"mysql_create_readonly_user":      grants.ClassMySQLRead,
	}

	for name := range ops {
		op := opByName(t, name)

		on := func(mutate func(*grants.Grant)) *grants.Grant {
			g := grantOf(grants.AccessRead, true, grants.ModeAll)
			g.PostgresRead, g.MySQLRead = true, true

			if mutate != nil {
				mutate(g)
			}

			return g
		}

		cases := []struct {
			name  string
			grant *grants.Grant
			args  func(callArgs) callArgs
			want  error
		}{
			{"no grant", nil, nil, ErrNoGrant},
			{"switch off", grantOf(grants.AccessRead, true, grants.ModeAll), nil, grants.ErrDatabaseDisabled},
			{caseOrgOutside, on(func(g *grants.Grant) {
				g.OrgMode, g.Orgs = grants.ModeOnly, []string{foreignOrgID}
			}), nil, grants.ErrOrgNotGranted},
			{"no organisation named", on(nil), func(a callArgs) callArgs { a.org = ""; return a }, grants.ErrOrgNotGranted},
			{"add-on outside the selection", on(func(g *grants.Grant) {
				g.ResourceMode, g.Addons = grants.ModeOnly, []string{"addon_other"}
			}), nil, grants.ErrResourceNotGranted},
			{"no resource named", on(nil), func(a callArgs) callArgs { a.resource = ""; return a }, grants.ErrResourceNotGranted},
			{"no kind named", on(nil), func(a callArgs) callArgs { a.resourceKind = ""; return a }, grants.ErrInvalidRequest},
			{"an application is not an add-on", on(nil), func(a callArgs) callArgs { a.resourceKind = grants.KindApp; return a }, grants.ErrInvalidRequest},
		}

		for _, tc := range cases {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })

				a := callArgs{
					cred: testCred, grant: tc.grant, params: map[string]string{paramRealAddon: "postgresql_real"},
					org: testOrgID, resource: "addon_1", resourceKind: grants.KindAddon,
				}
				if tc.args != nil {
					a = tc.args(a)
				}

				err := callDo(t, c, op, a)
				if !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}

				if hits.Load() != 0 {
					t.Fatalf("%d requests reached the server", hits.Load())
				}
			})
		}
	}
}

func TestWallClassOfDatabaseRefusals(t *testing.T) {
	t.Parallel()

	if got := wallClass(grants.ErrDatabaseDisabled); got != classDatabaseDisabled {
		t.Fatalf("database class = %q", got)
	}

	if got := wallClass(grants.ErrDatabaseWriteDisabled); got != classDatabaseWriteDisabled {
		t.Fatalf("database write class = %q", got)
	}
}
