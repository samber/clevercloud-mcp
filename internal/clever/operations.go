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
	// ResourceKind says what ResourceParam holds.
	ResourceKind grants.Kind
	// ResourceArg marks an operation whose resource is not in its path: the caller
	// names it in callArgs (resource and resourceKind) and the wall checks it like a
	// path resource. A call that names none is refused (fail closed). Only the stats
	// token mint uses it: its token is scoped to one application or add-on.
	ResourceArg bool
	// ExtraParams names path parameters that are neither the organisation nor a
	// grantable resource (only the token to revoke).
	ExtraParams []string
	// PreGrant marks the operations the sign-in uses before any grant exists.
	// They are methods of Client, never reachable from a grant-bound call, and
	// the grant check skips them.
	PreGrant bool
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

	orgsPath      = "/v2/organisations/{id}"
	logsOrgPath   = "/v4/logs/organisations/{orgId}"
	statsOrgPath  = "/v4/stats/organisations/{orgId}"
	appPath       = orgsPath + "/applications/{appId}"
	addonPath     = orgsPath + "/addons/{addonId}"
	oauthBasePath = "/v2/oauth"
)

// Operations lists every route the client can call. Instance listing, writes
// other than the redeploy and every /v2/self route except the sign-in ones are
// deliberately absent.
var Operations = []Op{
	{Name: "list_organisations", Method: http.MethodGet, PathTemplate: "/v2/organisations", Class: grants.ClassRead},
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
	// The v4 stats API that mints Warp 10 read tokens is not in Clever Cloud's OpenAPI file.
	{Name: "stats_token", Method: http.MethodPost, PathTemplate: statsOrgPath + "/tokens/read", Class: grants.ClassMetrics, OrgParam: orgParamV4, ResourceArg: true, NotInSpec: true},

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
