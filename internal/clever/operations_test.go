package clever

import (
	"bufio"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

var pathParamRe = regexp.MustCompile(`\{([^}]+)\}`)

func pathParams(template string) []string {
	var out []string
	for _, m := range pathParamRe.FindAllStringSubmatch(template, -1) {
		out = append(out, m[1])
	}

	return out
}

// scopedPrefixes are the route families that name an organisation in their path.
var scopedPrefixes = []string{
	orgListPath,
	"/v4/logs/organisations/{orgId}/",
	"/v4/stats/organisations/{orgId}/",
	"/v4/billing/organisations/{orgId}/",
	// The add-on providers' own routes have no organisation in the path: their
	// operations carry OrgArg, so the wall takes the organisation from the call.
	"/v4/addon-providers/",
}

// organisationScoped reports whether op is a public catalog or sits under a route
// family that names an organisation.
func organisationScoped(op Op) bool {
	return op.Catalog || slices.ContainsFunc(scopedPrefixes, func(p string) bool { return strings.HasPrefix(op.PathTemplate, p) })
}

func TestOperations_AllPathsAreOrganisationScoped(t *testing.T) {
	t.Parallel()

	if len(Operations) == 0 {
		t.Fatal("Operations is empty")
	}

	for _, op := range Operations {
		if op.PreGrant {
			continue
		}

		if !organisationScoped(op) {
			t.Errorf("%s: %s is not organisation scoped", op.Name, op.PathTemplate)
		}

		if strings.Contains(op.PathTemplate, "/self") {
			t.Errorf("%s: %s must not use a /self route", op.Name, op.PathTemplate)
		}

		// Only the organisation list, the public catalogs and the add-on provider
		// routes (OrgArg) have no organisation in their path.
		if op.OrgParam == "" {
			if op.PathTemplate != orgListPath && !op.Catalog && !op.OrgArg {
				t.Errorf("%s: no OrgParam", op.Name)
			}

			continue
		}

		if !strings.Contains(op.PathTemplate, "{"+op.OrgParam+"}") {
			t.Errorf("%s: OrgParam %q not in %s", op.Name, op.OrgParam, op.PathTemplate)
		}
	}
}

func TestOperations_SelfRoutesAreOnlySignIn(t *testing.T) {
	t.Parallel()

	// Pre-grant routes: the /v2/self family is limited to /v2/self and the token revoke.
	for _, op := range Operations {
		if !op.PreGrant || !strings.HasPrefix(op.PathTemplate, "/v2/self") {
			continue
		}

		if op.PathTemplate != "/v2/self" && op.PathTemplate != "/v2/self/tokens/{token}" {
			t.Errorf("%s: unexpected self route %s", op.Name, op.PathTemplate)
		}
	}
}

// nonGetClasses are the only classes a non-GET operation may have outside the sign-in.
var nonGetClasses = []grants.Class{grants.ClassWrite, grants.ClassCreate, grants.ClassDelete, grants.ClassMetrics}

func TestOperations_WriteOpsAreTheKnownSet(t *testing.T) {
	t.Parallel()

	var writes []string

	for _, op := range Operations {
		if op.Class == grants.ClassWrite {
			writes = append(writes, op.Method+" "+op.PathTemplate)

			// Every write acts on one application: no organisation-level or account-level write.
			if op.OrgParam == "" || op.ResourceParam == "" || op.ResourceKind != grants.KindApp {
				t.Errorf("%s: a write must name an organisation and an application", op.Name)
			}
		}

		// Any non-GET operation outside the sign-in must be a write, a create, a
		// delete or the stats token.
		if !slices.Contains(nonGetClasses, op.Class) && op.Method != http.MethodGet && !op.PreGrant && !op.OrgArg {
			t.Errorf("%s: non-GET with class %v", op.Name, op.Class)
		}
	}

	want := []string{
		"POST /v2/organisations/{id}/applications/{appId}/instances",
		"DELETE /v2/organisations/{id}/applications/{appId}/instances",
		"DELETE /v2/organisations/{id}/applications/{appId}/deployments/{deploymentId}/instances",
		"PUT /v2/organisations/{id}/applications/{appId}",
		"PUT /v2/organisations/{id}/applications/{appId}/vhosts/{domain}",
		"DELETE /v2/organisations/{id}/applications/{appId}/vhosts/{domain}",
		"PUT /v2/organisations/{id}/applications/{appId}/env/{envName}",
		"DELETE /v2/organisations/{id}/applications/{appId}/env/{envName}",
	}

	slices.Sort(writes)
	slices.Sort(want)

	if !slices.Equal(writes, want) {
		t.Fatalf("write operations = %v, want %v", writes, want)
	}
}

// Creates are organisation-level POSTs (the resource does not exist yet); deletes
// are DELETEs of one application or add-on. Both sets are closed: a new one is a
// decision, not a side effect.
func TestOperations_CreateAndDeleteOpsAreTheKnownSet(t *testing.T) {
	t.Parallel()

	var creates, deletes []string

	for _, op := range Operations {
		if op.Class == grants.ClassCreate {
			creates = append(creates, op.Method+" "+op.PathTemplate)

			if op.Method != http.MethodPost || op.OrgParam == "" || op.ResourceParam != "" || op.ResourceArg {
				t.Errorf("%s: a create must be an organisation-level POST", op.Name)
			}
		}

		if op.Class == grants.ClassDelete {
			deletes = append(deletes, op.Method+" "+op.PathTemplate)

			if op.Method != http.MethodDelete || op.OrgParam == "" || op.ResourceParam == "" {
				t.Errorf("%s: a delete must be a DELETE of one named resource", op.Name)
			}
		}
	}

	wantCreates := []string{
		"POST /v2/organisations/{id}/applications",
		"POST /v2/organisations/{id}/addons",
	}
	wantDeletes := []string{
		"DELETE /v2/organisations/{id}/applications/{appId}",
		"DELETE /v2/organisations/{id}/addons/{addonId}",
	}

	slices.Sort(creates)
	slices.Sort(deletes)
	slices.Sort(wantCreates)
	slices.Sort(wantDeletes)

	if !slices.Equal(creates, wantCreates) {
		t.Fatalf("create operations = %v, want %v", creates, wantCreates)
	}

	if !slices.Equal(deletes, wantDeletes) {
		t.Fatalf("delete operations = %v, want %v", deletes, wantDeletes)
	}
}

// isPlainCatalogRead reports whether op is a GET of class read that names nothing.
func isPlainCatalogRead(op Op) bool {
	return op.Method == http.MethodGet && op.Class == grants.ClassRead && !op.PreGrant && !op.NotInSpec &&
		op.OrgParam == "" && op.ResourceParam == "" && !op.ResourceArg && len(pathParams(op.PathTemplate)) == 0
}

func TestOperations_CatalogOpsAreReadOnlyGets(t *testing.T) {
	t.Parallel()

	var names []string

	for _, op := range Operations {
		if !op.Catalog {
			continue
		}

		names = append(names, op.Name)

		if !isPlainCatalogRead(op) {
			t.Errorf("%s: a catalog op must be a plain GET of class read with no parameter, got %+v", op.Name, op)
		}
	}

	slices.Sort(names)

	if want := []string{"list_addon_providers", "list_flavors", "list_runtimes", "list_zones"}; !slices.Equal(names, want) {
		t.Fatalf("catalog ops = %v, want %v", names, want)
	}
}

func TestOperations_OnlyAccountListAndCatalogsHaveNoOrganisation(t *testing.T) {
	t.Parallel()

	for _, op := range Operations {
		if !op.PreGrant && !op.Catalog && !op.OrgArg && op.OrgParam == "" && op.Name != "list_organisations" {
			t.Errorf("%s: no organisation and not a catalog", op.Name)
		}
	}
}

func TestOperations_ClassSetExceptPreGrant(t *testing.T) {
	t.Parallel()

	for _, op := range Operations {
		if op.PreGrant && op.Class != 0 {
			t.Errorf("%s: a pre-grant op has no class, got %v", op.Name, op.Class)
		}

		if !op.PreGrant && op.Class == 0 {
			t.Errorf("%s: missing class (fail closed)", op.Name)
		}
	}
}

func TestOperations_ClassSecretOnEnvOps(t *testing.T) {
	t.Parallel()

	for _, op := range Operations {
		// GET routes only: the env write routes (PUT, DELETE) are writes, not secret reads.
		isEnv := op.Method == http.MethodGet && (strings.HasSuffix(op.PathTemplate, "/env") || strings.HasSuffix(op.PathTemplate, "/exposed_env"))
		if isEnv && op.Class != grants.ClassSecret {
			t.Errorf("%s: env route with class %v, want secret", op.Name, op.Class)
		}

		if !isEnv && op.Class == grants.ClassSecret {
			t.Errorf("%s: secret class on a non-env route", op.Name)
		}
	}

	var n int

	for _, op := range Operations {
		if op.Class == grants.ClassSecret {
			n++
		}
	}

	const envOps = 4 // application env, exposed env, linked add-on env, add-on env
	if n != envOps {
		t.Fatalf("secret ops = %d, want %d", n, envOps)
	}
}

func TestOperations_PathParamsNamed(t *testing.T) {
	t.Parallel()

	for _, op := range Operations {
		for _, p := range pathParams(op.PathTemplate) {
			switch p {
			case op.OrgParam, op.ResourceParam:
			default:
				found := false

				for _, e := range op.ExtraParams {
					found = found || e == p
				}

				if !found {
					t.Errorf("%s: parameter {%s} is neither OrgParam, ResourceParam nor ExtraParams", op.Name, p)
				}
			}
		}

		if op.ResourceParam != "" {
			if !strings.Contains(op.PathTemplate, "{"+op.ResourceParam+"}") {
				t.Errorf("%s: ResourceParam %q not in path", op.Name, op.ResourceParam)
			}

			if op.ResourceKind == "" {
				t.Errorf("%s: ResourceParam without ResourceKind", op.Name)
			}
		}
	}
}

func TestOperations_NamesUniqueSnakeCaseAndPathsUnique(t *testing.T) {
	t.Parallel()

	names := map[string]bool{}
	routes := map[string]bool{}
	snake := regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

	for _, op := range Operations {
		if !snake.MatchString(op.Name) {
			t.Errorf("name %q is not snake_case", op.Name)
		}

		if names[op.Name] {
			t.Errorf("duplicate name %q", op.Name)
		}

		names[op.Name] = true

		key := op.Method + " " + op.PathTemplate
		if routes[key] {
			t.Errorf("duplicate route %q", key)
		}

		routes[key] = true
	}
}

func TestOperations_StatsTokenIsNotInSpec(t *testing.T) {
	t.Parallel()

	var found bool

	for _, op := range Operations {
		if op.Class == grants.ClassMetrics {
			found = true

			if !op.NotInSpec {
				t.Errorf("%s: the stats token is absent from the OpenAPI file and must be NotInSpec", op.Name)
			}
		}

		// The stats token, the billing reads and the add-on provider routes are the
		// only routes the OpenAPI file lacks.
		if op.NotInSpec && op.Class != grants.ClassMetrics && op.Class != grants.ClassBilling && !op.OrgArg {
			t.Errorf("%s: only the stats token, the billing reads and the provider routes are NotInSpec", op.Name)
		}

		if op.Class == grants.ClassBilling && (!op.NotInSpec || op.Method != http.MethodGet) {
			t.Errorf("%s: a billing operation must be a NotInSpec GET", op.Name)
		}
	}

	if !found {
		t.Fatal("no metrics operation")
	}
}

func TestEndpointsFileMatchesOperations(t *testing.T) {
	t.Parallel()

	f, err := os.Open("endpoints.txt")
	if err != nil {
		t.Fatalf("open endpoints.txt: %v", err)
	}

	defer func() {
		if err := f.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	}()

	inFile := map[string]bool{}

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}

		if inFile[line] {
			t.Errorf("duplicate endpoints line %q", line)
		}

		inFile[line] = true
	}

	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}

	inTable := map[string]bool{}

	for _, op := range Operations {
		if op.NotInSpec {
			continue
		}

		key := op.Method + " " + op.PathTemplate
		inTable[key] = true

		if !inFile[key] {
			t.Errorf("%q is in Operations but not in endpoints.txt", key)
		}
	}

	for line := range inFile {
		if !inTable[line] {
			t.Errorf("%q is in endpoints.txt but not in Operations (or is NotInSpec)", line)
		}
	}
}

func TestOperations_PreGrantSetIsExactlyFive(t *testing.T) {
	t.Parallel()

	want := map[string]bool{
		"POST /v2/oauth/request_token":   true,
		"POST /v2/oauth/access_token":    true,
		"GET /v2/self":                   true,
		"GET /v2/summary":                true,
		"DELETE /v2/self/tokens/{token}": true,
	}

	got := map[string]bool{}

	for _, op := range Operations {
		if op.PreGrant {
			got[op.Method+" "+op.PathTemplate] = true
		}
	}

	if len(got) != len(want) {
		t.Fatalf("pre-grant routes = %v, want exactly %v", got, want)
	}

	for k := range want {
		if !got[k] {
			t.Errorf("%s is no longer pre-grant", k)
		}
	}
}

func TestOperationName(t *testing.T) {
	t.Parallel()

	cases := []struct {
		method, path, want string
		ok                 bool
	}{
		{http.MethodGet, "/v2/summary", "summary", true},
		{http.MethodGet, "/v2/organisations/orga_1/applications/app_1", "get_application", true},
		{http.MethodPost, "/v2/organisations/orga_1/applications/app_1/instances", "redeploy_application", true},
		{http.MethodDelete, "/v2/self/tokens/abc", "revoke_token", true},
		{http.MethodPost, "/v2/oauth/request_token", "oauth_request_token", true},
		// Same path, method outside the table: no operation.
		{http.MethodDelete, "/v2/summary", "", false},
		{http.MethodGet, "/v2/other", "", false},
		{http.MethodGet, "", "", false},
	}

	for _, c := range cases {
		got, ok := OperationName(c.method, c.path)
		if got != c.want || ok != c.ok {
			t.Errorf("OperationName(%s %q) = %q, %v; want %q, %v", c.method, c.path, got, ok, c.want, c.ok)
		}
	}
}

// The add-on provider routes carry their organisation and add-on in the call, so
// the wall can check both; the path holds only the provider's own add-on id. They
// serve read-only database users, and the only non-GET among them creates one.
func TestOperations_ProviderRoutesAreCheckedFromTheCall(t *testing.T) {
	t.Parallel()

	var names []string

	for _, op := range Operations {
		if !op.OrgArg {
			continue
		}

		names = append(names, op.Name)
		checkProviderRoute(t, op)
	}

	slices.Sort(names)

	want := []string{"mysql_create_readonly_user", "mysql_readonly_users", "postgresql_create_readonly_user", "postgresql_readonly_users"}
	if !slices.Equal(names, want) {
		t.Fatalf("provider routes = %v, want %v", names, want)
	}
}

func checkProviderRoute(t *testing.T, op Op) {
	t.Helper()

	if !op.ResourceArg || op.ResourceKind != grants.KindAddon || !op.NotInSpec || op.OrgParam != "" || op.ResourceParam != "" || op.PreGrant || op.Catalog {
		t.Errorf("%s: a provider route needs OrgArg + ResourceArg + NotInSpec and no path organisation or resource: %+v", op.Name, op)
	}

	if !slices.Equal(op.ExtraParams, []string{paramRealAddon}) || !strings.HasPrefix(op.PathTemplate, addonProvidersPath+"/") {
		t.Errorf("%s: unexpected provider route %s", op.Name, op.PathTemplate)
	}

	checkProviderRouteClass(t, op)
}

func checkProviderRouteClass(t *testing.T, op Op) {
	t.Helper()

	if op.Class != grants.ClassPostgresRead && op.Class != grants.ClassMySQLRead {
		t.Errorf("%s: class %v is not a database read class", op.Name, op.Class)
	}

	if op.Method != http.MethodGet && op.Method != http.MethodPost {
		t.Errorf("%s: unexpected method %s", op.Name, op.Method)
	}
}
