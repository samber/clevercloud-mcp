package clever

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Op is one allowlisted Clever Cloud operation. Operations is the only list of
// routes the client will call; endpoints.txt is derived from it and a test keeps
// the two equal.
type Op struct {
	// Name is the snake_case identifier of the operation.
	Name string
	// Method is the HTTP method.
	Method string
	// PathTemplate is the route with {param} placeholders, as in the OpenAPI file.
	PathTemplate string
	// Class is the kind of access the operation needs (zero for pre-grant operations).
	Class grants.Class
	// OrgParam is the exact name of the path parameter holding the organisation
	// id: "id" on /v2 routes, "orgId" on /v4 routes. Empty when the route has none.
	OrgParam string
	// ResourceParam is the path parameter holding the application or add-on id
	// the operation acts on. Empty for organisation-level routes.
	ResourceParam string
	// ResourceKind says what ResourceParam holds. On a ResourceArg operation it
	// pins the kind the call may name: any other kind is refused.
	ResourceKind grants.Kind
	// ResourceArg marks an operation whose resource is not in its path: the caller
	// names it in callArgs (resource and resourceKind) and the wall checks it like a
	// path resource. A call that names none is refused (fail closed). Only the stats
	// token mint uses it: its token is scoped to one application or add-on.
	ResourceArg bool
	// OrgArg marks an operation whose organisation is not in its path: the caller
	// names it in callArgs.org and the wall checks it like a path organisation.
	// Only the add-on provider routes use it: they are addressed by the provider's
	// own add-on id, with no organisation in the route, so the wall must not let
	// the route stand in for the check. It goes with ResourceArg, which resolves
	// the add-on under that organisation.
	OrgArg bool
	// Catalog marks a public product catalog read (add-on providers, flavors,
	// zones): no organisation, no resource, no per-user data. Only a GET of class
	// read may be one; the wall still needs a usable grant, and the generated
	// client may call it under any organisation selection.
	Catalog bool
	// ExtraParams names path parameters that are neither the organisation nor a
	// grantable resource: the token to revoke, a deployment id, a domain name, an
	// environment variable name. The resource of the route still decides the grant.
	ExtraParams []string
	// PreGrant marks the operations the sign-in uses before any grant exists.
	// They are methods of Client, never reachable from a grant-bound call, and
	// the grant check skips them.
	PreGrant bool
	// OrgLevelArg lets a ResourceArg operation also be called for a whole
	// organisation, by naming the kind grants.KindOrg and no resource. The wall then
	// checks it as an organisation-level reference, which a resource selection
	// refuses for every class but read, create and billing.
	OrgLevelArg bool
	// NotInSpec marks an operation Clever Cloud's OpenAPI file does not describe
	// (hand-written client). It is left out of endpoints.txt and of codegen.
	NotInSpec bool
	// Stream marks a Server-Sent Events operation: no whole-response timeout and
	// the body is read with ReadSSE.
	Stream bool
}

const (
	// opNameFirstLeg is the OAuth first leg, the one operation sent without an
	// access token.
	opNameFirstLeg = "oauth_request_token"

	// orgParamV2 and orgParamV4 are the organisation parameter names the two API
	// generations use in their routes.
	orgParamV2 = "id"
	orgParamV4 = "orgId"

	paramApp      = "appId"
	paramAddon    = "addonId"
	paramResource = "resourceId"
	paramToken    = "token"
	// paramRealAddon is the provider's own add-on id in an add-on provider route.
	paramRealAddon = "realAddonId"

	paramDeployment = "deploymentId"
	paramDomain     = "domain"
	paramEnvName    = "envName"

	orgListPath    = "/v2/organisations"
	orgsPath       = orgListPath + "/{id}"
	logsOrgPath    = "/v4/logs/organisations/{orgId}"
	statsOrgPath   = "/v4/stats/organisations/{orgId}"
	billingOrgPath = "/v4/billing/organisations/{orgId}"
	appPath        = orgsPath + "/applications/{appId}"
	addonPath      = orgsPath + "/addons/{addonId}"
	oauthBasePath  = "/v2/oauth"

	// addonProvidersPath is the root of the add-on providers' own API, which the
	// console uses for what only the provider can do (read-only database users).
	addonProvidersPath = "/v4/addon-providers"

	productsV2Path = "/v2/products"
	productsV4Path = "/v4/products"
)

// Operations lists every route the client can call. Dependencies, env history,
// tasks, per-resource consumption (read through Warp 10, not a route here) and
// every /v2/self route except the sign-in ones are deliberately absent.
var Operations = []Op{
	{Name: "list_organisations", Method: http.MethodGet, PathTemplate: orgListPath, Class: grants.ClassRead},
	{Name: "list_applications", Method: http.MethodGet, PathTemplate: orgsPath + "/applications", Class: grants.ClassRead, OrgParam: orgParamV2},
	{Name: "get_application", Method: http.MethodGet, PathTemplate: appPath, Class: grants.ClassRead, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "list_addons", Method: http.MethodGet, PathTemplate: orgsPath + "/addons", Class: grants.ClassRead, OrgParam: orgParamV2},
	{Name: "get_addon", Method: http.MethodGet, PathTemplate: addonPath, Class: grants.ClassRead, OrgParam: orgParamV2, ResourceParam: paramAddon, ResourceKind: grants.KindAddon},
	{Name: "list_deployments", Method: http.MethodGet, PathTemplate: appPath + "/deployments", Class: grants.ClassRead, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "application_env", Method: http.MethodGet, PathTemplate: appPath + "/env", Class: grants.ClassSecret, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "linked_addon_env", Method: http.MethodGet, PathTemplate: appPath + "/addons/env", Class: grants.ClassSecret, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "addon_env", Method: http.MethodGet, PathTemplate: addonPath + "/env", Class: grants.ClassSecret, OrgParam: orgParamV2, ResourceParam: paramAddon, ResourceKind: grants.KindAddon},
	{Name: "application_logs", Method: http.MethodGet, PathTemplate: logsOrgPath + "/applications/{appId}/logs", Class: grants.ClassRead, OrgParam: orgParamV4, ResourceParam: paramApp, ResourceKind: grants.KindApp, Stream: true},
	// The resource of a resource log stream is an add-on.
	{Name: "resource_logs", Method: http.MethodGet, PathTemplate: logsOrgPath + "/resources/{resourceId}/logs", Class: grants.ClassRead, OrgParam: orgParamV4, ResourceParam: paramResource, ResourceKind: grants.KindAddon, Stream: true},
	{Name: "redeploy_application", Method: http.MethodPost, PathTemplate: appPath + "/instances", Class: grants.ClassWrite, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	// Application reads beyond the basics. exposed_env is the environment the
	// application exposes to the applications that depend on it: values are raw
	// secrets, so it is a secret route like the env reads.
	{Name: "get_deployment", Method: http.MethodGet, PathTemplate: appPath + "/deployments/{deploymentId}", Class: grants.ClassRead, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp, ExtraParams: []string{paramDeployment}},
	{Name: "list_vhosts", Method: http.MethodGet, PathTemplate: appPath + "/vhosts", Class: grants.ClassRead, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "list_instances", Method: http.MethodGet, PathTemplate: appPath + "/instances", Class: grants.ClassRead, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "application_exposed_env", Method: http.MethodGet, PathTemplate: appPath + "/exposed_env", Class: grants.ClassSecret, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "list_tcp_redirs", Method: http.MethodGet, PathTemplate: appPath + "/tcpRedirs", Class: grants.ClassRead, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "list_udp_redirs", Method: http.MethodGet, PathTemplate: appPath + "/udpRedirs", Class: grants.ClassRead, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},

	// Public product catalogs: no organisation, no resource.
	{Name: "list_addon_providers", Method: http.MethodGet, PathTemplate: productsV2Path + "/addonproviders", Class: grants.ClassRead, Catalog: true},
	{Name: "list_flavors", Method: http.MethodGet, PathTemplate: productsV2Path + "/flavors", Class: grants.ClassRead, Catalog: true},
	{Name: "list_zones", Method: http.MethodGet, PathTemplate: productsV4Path + "/zones", Class: grants.ClassRead, Catalog: true},

	// Application writes. Each one is checked as a write of the application.
	{Name: "stop_application", Method: http.MethodDelete, PathTemplate: appPath + "/instances", Class: grants.ClassWrite, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "cancel_deployment", Method: http.MethodDelete, PathTemplate: appPath + "/deployments/{deploymentId}/instances", Class: grants.ClassWrite, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp, ExtraParams: []string{paramDeployment}},
	{Name: "update_application", Method: http.MethodPut, PathTemplate: appPath, Class: grants.ClassWrite, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "put_vhost", Method: http.MethodPut, PathTemplate: appPath + "/vhosts/{domain}", Class: grants.ClassWrite, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp, ExtraParams: []string{paramDomain}},
	{Name: "delete_vhost", Method: http.MethodDelete, PathTemplate: appPath + "/vhosts/{domain}", Class: grants.ClassWrite, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp, ExtraParams: []string{paramDomain}},
	{Name: "put_env_var", Method: http.MethodPut, PathTemplate: appPath + "/env/{envName}", Class: grants.ClassWrite, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp, ExtraParams: []string{paramEnvName}},
	{Name: "delete_env_var", Method: http.MethodDelete, PathTemplate: appPath + "/env/{envName}", Class: grants.ClassWrite, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp, ExtraParams: []string{paramEnvName}},
	// Creation and deletion. A create is checked as an organisation-level reference
	// (the resource does not exist yet), which a resource selection allows; the tool
	// adds the new resource to the grant. A delete is checked as a delete of the
	// application or add-on, which also needs the grant's delete switch.
	{Name: "create_application", Method: http.MethodPost, PathTemplate: orgsPath + "/applications", Class: grants.ClassCreate, OrgParam: orgParamV2},
	{Name: "delete_application", Method: http.MethodDelete, PathTemplate: appPath, Class: grants.ClassDelete, OrgParam: orgParamV2, ResourceParam: paramApp, ResourceKind: grants.KindApp},
	{Name: "create_addon", Method: http.MethodPost, PathTemplate: orgsPath + "/addons", Class: grants.ClassCreate, OrgParam: orgParamV2},
	{Name: "delete_addon", Method: http.MethodDelete, PathTemplate: addonPath, Class: grants.ClassDelete, OrgParam: orgParamV2, ResourceParam: paramAddon, ResourceKind: grants.KindAddon},
	// Read-only database users, managed by the add-on provider's control plane. The
	// routes are a guess from the console's component: not in Clever Cloud's OpenAPI
	// file, to be checked on a real account. The organisation comes from the call
	// (OrgArg), the add-on from the call too (ResourceArg); the provider's own id of
	// the add-on is the path parameter. Listing and creating are checked as a read of
	// the engine: the user they hand out can only read.
	{Name: "postgresql_readonly_users", Method: http.MethodGet, PathTemplate: addonProvidersPath + "/postgresql-addon/addons/{realAddonId}/read-only-users", Class: grants.ClassPostgresRead, OrgArg: true, ResourceArg: true, ResourceKind: grants.KindAddon, ExtraParams: []string{paramRealAddon}, NotInSpec: true},
	{Name: "postgresql_create_readonly_user", Method: http.MethodPost, PathTemplate: addonProvidersPath + "/postgresql-addon/addons/{realAddonId}/read-only-users", Class: grants.ClassPostgresRead, OrgArg: true, ResourceArg: true, ResourceKind: grants.KindAddon, ExtraParams: []string{paramRealAddon}, NotInSpec: true},
	{Name: "mysql_readonly_users", Method: http.MethodGet, PathTemplate: addonProvidersPath + "/mysql-addon/addons/{realAddonId}/read-only-users", Class: grants.ClassMySQLRead, OrgArg: true, ResourceArg: true, ResourceKind: grants.KindAddon, ExtraParams: []string{paramRealAddon}, NotInSpec: true},
	{Name: "mysql_create_readonly_user", Method: http.MethodPost, PathTemplate: addonProvidersPath + "/mysql-addon/addons/{realAddonId}/read-only-users", Class: grants.ClassMySQLRead, OrgArg: true, ResourceArg: true, ResourceKind: grants.KindAddon, ExtraParams: []string{paramRealAddon}, NotInSpec: true},

	// Runtimes (instance types and variants) an application can be created with.
	{Name: "list_runtimes", Method: http.MethodGet, PathTemplate: productsV2Path + "/instances", Class: grants.ClassRead, Catalog: true},

	// Billing reads, behind the grant's billing switch. Clever Cloud's OpenAPI file
	// does not describe them; the paths come from its v4 reference and a client SDK
	// and are unverified against a live account.
	{Name: "get_credits", Method: http.MethodGet, PathTemplate: billingOrgPath + "/credits/summary", Class: grants.ClassBilling, OrgParam: orgParamV4, NotInSpec: true},
	{Name: "list_invoices", Method: http.MethodGet, PathTemplate: billingOrgPath + "/invoices", Class: grants.ClassBilling, OrgParam: orgParamV4, NotInSpec: true},

	// The v4 stats API that mints Warp 10 read tokens is not in Clever Cloud's OpenAPI file.
	// stats_token mints an organisation-wide token; the two resource routes mint one
	// scoped to an application or an add-on (same Clever Cloud route, one op per kind
	// so the wall checks the path id as that kind).
	{Name: "stats_token", Method: http.MethodPost, PathTemplate: statsOrgPath + "/tokens/read", Class: grants.ClassMetrics, OrgParam: orgParamV4, ResourceArg: true, OrgLevelArg: true, NotInSpec: true},
	{Name: "stats_token_app", Method: http.MethodPost, PathTemplate: statsOrgPath + "/resources/{appId}/tokens/read", Class: grants.ClassMetrics, OrgParam: orgParamV4, ResourceParam: paramApp, ResourceKind: grants.KindApp, NotInSpec: true},
	{Name: "stats_token_addon", Method: http.MethodPost, PathTemplate: statsOrgPath + "/resources/{addonId}/tokens/read", Class: grants.ClassMetrics, OrgParam: orgParamV4, ResourceParam: paramAddon, ResourceKind: grants.KindAddon, NotInSpec: true},

	// Sign-in operations: used before any grant exists.
	{Name: opNameFirstLeg, Method: http.MethodPost, PathTemplate: oauthBasePath + "/request_token", PreGrant: true},
	{Name: "oauth_access_token", Method: http.MethodPost, PathTemplate: oauthBasePath + "/access_token", PreGrant: true},
	{Name: "self", Method: http.MethodGet, PathTemplate: "/v2/self", PreGrant: true},
	{Name: "summary", Method: http.MethodGet, PathTemplate: "/v2/summary", PreGrant: true},
	{Name: "revoke_token", Method: http.MethodDelete, PathTemplate: "/v2/self/tokens/{token}", PreGrant: true, ExtraParams: []string{paramToken}},
}

// lookupOp returns the table entry for a method and a path template.
func lookupOp(method, template string) (Op, bool) {
	for _, op := range Operations {
		if op.Method == method && op.PathTemplate == template {
			return op, true
		}
	}

	return Op{}, false
}

// matchOp returns the table entry whose template matches a concrete request
// path, with the decoded path parameters. A template matches when it has the
// same number of segments, equal literal segments and a non-empty value for
// each placeholder.
func matchOp(method, escapedPath string) (Op, map[string]string, bool) {
	segs := strings.Split(strings.Trim(escapedPath, "/"), "/")

	for _, op := range Operations {
		if op.Method != method {
			continue
		}

		if params, ok := matchTemplate(op.PathTemplate, segs); ok {
			return op, params, true
		}
	}

	return Op{}, nil, false
}

// OperationName returns the name of the operation a request matches, for
// metrics: the table entry of matchOp without its parameters. escapedPath is the
// request's path as sent; ok is false when it matches no entry.
func OperationName(method, escapedPath string) (name string, ok bool) {
	op, _, ok := matchOp(method, escapedPath)
	if !ok {
		return "", false
	}

	return op.Name, true
}

func matchTemplate(template string, segs []string) (map[string]string, bool) {
	tsegs := strings.Split(strings.Trim(template, "/"), "/")
	if len(tsegs) != len(segs) {
		return nil, false
	}

	params := map[string]string{}

	for i, ts := range tsegs {
		if name, isParam := strings.CutPrefix(ts, "{"); isParam {
			name = strings.TrimSuffix(name, "}")

			value, err := url.PathUnescape(segs[i])
			if err != nil || value == "" {
				return nil, false
			}

			params[name] = value

			continue
		}

		if ts != segs[i] {
			return nil, false
		}
	}

	return params, true
}
