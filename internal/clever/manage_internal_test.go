package clever

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// newOps are the operations the management tools use.
var newOps = []string{
	"get_deployment", "list_vhosts", "list_instances", "application_exposed_env", "list_tcp_redirs", "list_udp_redirs",
	"stop_application", "cancel_deployment", "update_application", "put_vhost", "delete_vhost", "put_env_var", "delete_env_var",
}

// checkGranted: a matching grant passes, metrics on or off (the switch is irrelevant here).
func checkGranted(t *testing.T, wall func(*grants.Grant, string, string) error) {
	t.Helper()

	for _, metrics := range []bool{true, false} {
		if err := wall(grantOf(grants.AccessWrite, metrics, grants.ModeOnly), testOrgID, testAppID); err != nil {
			t.Errorf("granted (metrics=%v): %v", metrics, err)
		}
	}

	if err := wall(testGrant, testOrgID, "app_any"); err != nil {
		t.Errorf("all-resources grant: %v", err)
	}
}

// checkReadOnly: a read-only grant is refused for a write, allowed for a read and a secret read.
func checkReadOnly(t *testing.T, wall func(*grants.Grant, string, string) error, isWrite bool) {
	t.Helper()

	err := wall(grantOf(grants.AccessRead, true, grants.ModeOnly), testOrgID, testAppID)
	if isWrite && !errors.Is(err, grants.ErrReadOnly) || !isWrite && err != nil {
		t.Errorf("read-only: err = %v, write=%v", err, isWrite)
	}
}

// checkRefused: wrong organisation, ungranted application, no grant and a zero grant.
func checkRefused(t *testing.T, wall func(*grants.Grant, string, string) error) {
	t.Helper()

	only := grantOf(grants.AccessWrite, true, grants.ModeOnly)

	if err := wall(only, "orga_other", testAppID); !errors.Is(err, grants.ErrOrgNotGranted) {
		t.Errorf("wrong organisation: err = %v", err)
	}

	if err := wall(only, testOrgID, "app_other"); !errors.Is(err, grants.ErrResourceNotGranted) {
		t.Errorf("ungranted application: err = %v", err)
	}

	if err := wall(nil, testOrgID, testAppID); !errors.Is(err, ErrNoGrant) {
		t.Errorf("no grant: err = %v", err)
	}

	if err := wall(&grants.Grant{}, testOrgID, testAppID); err == nil {
		t.Error("zero grant allowed")
	}
}

var catalogOps = []string{"list_addon_providers", "list_flavors", "list_zones"}

// opParams fills every placeholder of op: the granted organisation and
// application, and a harmless value for each extra parameter.
func opParams(op Op, org, app string) map[string]string {
	params := map[string]string{}

	if op.OrgParam != "" {
		params[op.OrgParam] = org
	}

	if op.ResourceParam != "" {
		params[op.ResourceParam] = app
	}

	for _, extra := range op.ExtraParams {
		params[extra] = "x"
	}

	return params
}

func TestWall_NewOperations(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	for _, name := range newOps {
		op := opByName(t, name)
		isWrite := op.Class == grants.ClassWrite

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			wall := func(g *grants.Grant, org, app string) error {
				_, err := c.wall(context.Background(), op, callArgs{grant: g, params: opParams(op, org, app)})

				return err
			}

			checkGranted(t, wall)
			checkReadOnly(t, wall, isWrite)
			checkRefused(t, wall)
		})
	}

	if hits.Load() != 0 {
		t.Fatalf("%d request(s) reached the server", hits.Load())
	}
}

func TestWall_CatalogOperations(t *testing.T) {
	t.Parallel()

	c, _, _ := newTestClient(t, func(http.ResponseWriter, *http.Request) {})

	for _, name := range catalogOps {
		op := opByName(t, name)
		wall := func(g *grants.Grant) error {
			_, err := c.wall(context.Background(), op, callArgs{grant: g})

			return err
		}

		for label, g := range map[string]*grants.Grant{
			"read-only selection": grantOf(grants.AccessRead, false, grants.ModeOnly),
			"write, all":          testGrant,
		} {
			if err := wall(g); err != nil {
				t.Errorf("%s %s: %v", name, label, err)
			}
		}

		if err := wall(nil); !errors.Is(err, ErrNoGrant) {
			t.Errorf("%s: no grant: err = %v", name, err)
		}

		if err := wall(&grants.Grant{}); !errors.Is(err, grants.ErrOrgNotGranted) {
			t.Errorf("%s: zero grant: err = %v", name, err)
		}

		// A catalog entry that were a write would be refused: the account level only reads.
		write := op
		write.Class = grants.ClassWrite

		if _, err := c.wall(context.Background(), write, callArgs{grant: testGrant}); !errors.Is(err, grants.ErrInvalidRequest) {
			t.Errorf("%s as a write: err = %v", name, err)
		}
	}
}

func TestApiDoer_CatalogNeedsNoAllOrganisationsSelection(t *testing.T) {
	t.Parallel()

	c, hits, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `[]`) })

	cli, err := c.For(testCred, *grantOf(grants.AccessRead, false, grants.ModeOnly)).apiClient()
	if err != nil {
		t.Fatal(err)
	}

	if _, err := cli.ListZonesWithResponse(context.Background(), nil); err != nil {
		t.Fatalf("catalog read: %v", err)
	}

	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	// The account list, which holds per-user data, stays closed to that selection.
	if _, err := cli.ListOrganisationsWithResponse(context.Background()); err == nil {
		t.Fatal("organisation list accepted")
	}
}

// A write is never retried after a 5xx, whatever its method; a PUT is not
// retried after a 429 either, while a DELETE keeps its 429 retry.
func TestDo_WritesAreNotRetriedOnServerError(t *testing.T) {
	t.Parallel()

	for _, name := range newOps {
		op := opByName(t, name)
		if op.Class != grants.ClassWrite {
			continue
		}

		for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
			t.Run(name+"/"+strconv.Itoa(status), func(t *testing.T) {
				t.Parallel()

				c, hits, rec := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })

				err := callDo(t, c, op, callArgs{cred: testCred, grant: testGrant, params: opParams(op, testOrgID, testAppID)})
				if ce := asError(t, err); ce.Kind != KindUpstream || ce.Status != status {
					t.Fatalf("kind=%s status=%d", ce.Kind, ce.Status)
				}

				if hits.Load() != 1 || len(rec.got()) != 0 {
					t.Fatalf("hits=%d waits=%v: a write must not be sent twice", hits.Load(), rec.got())
				}
			})
		}
	}
}

func TestDo_RateLimitRetryRuleIsUnchangedForWrites(t *testing.T) {
	t.Parallel()

	for _, name := range newOps {
		op := opByName(t, name)
		if op.Class != grants.ClassWrite {
			continue
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, hits, rec := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			})

			err := callDo(t, c, op, callArgs{cred: testCred, grant: testGrant, params: opParams(op, testOrgID, testAppID)})
			if ce := asError(t, err); ce.Kind != KindRateLimited {
				t.Fatalf("kind = %s", ce.Kind)
			}

			// DELETE retries a short 429 (nothing was applied); PUT and POST never do.
			want := int32(1)
			if op.Method == http.MethodDelete {
				want = 1 + maxRateLimitRetries
			}

			if hits.Load() != want {
				t.Fatalf("%s hits = %d, want %d (waits %v)", op.Method, hits.Load(), want, rec.got())
			}
		})
	}
}

// The body of an env write holds a raw secret: no way of printing it shows it.
func TestEnvValueBody_Redacts(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t-write-value"

	for name, v := range map[string]any{"value": envValueBody{Value: secret}, "pointer": &envValueBody{Value: secret}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			if out := fmt.Sprintf(verb, v); strings.Contains(out, secret) {
				t.Errorf("%s %s printed the value: %s", name, verb, out)
			}
		}

		var buf bytes.Buffer

		slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", slog.Any("body", v))
		slog.New(slog.NewTextHandler(&buf, nil)).Info("x", slog.Any("body", v))

		if strings.Contains(buf.String(), secret) {
			t.Errorf("%s: slog printed the value: %s", name, buf.String())
		}
	}
}

// The wire body still carries the value: redaction is for printing only.
func TestPutEnvVar_SendsTheValueOnTheWire(t *testing.T) {
	t.Parallel()

	var got []byte

	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{}`)
	})

	err := c.For(testCred, *testGrant).PutEnvVar(context.Background(), testOrgID, testAppID, EnvVar{Name: "TOKEN", Value: "v-1"})
	if err != nil {
		t.Fatal(err)
	}

	if string(got) != `{"value":"v-1"}` {
		t.Fatalf("body = %s", got)
	}
}
