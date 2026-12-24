package clevertest

import (
	"encoding/json"
	"net/http"
	"slices"
)

const (
	// deployStateCancelled is the state of a deployment cancelled while running.
	deployStateCancelled = "CANCELLED"
	// messageTypeSuccess is the type of the Message answers of the write routes.
	messageTypeSuccess = "success"
	// instanceStateUp is the state the fake gives its one instance per running app.
	instanceStateUp = "UP"
	// flavorSlug is the flavor name served by the instance and the catalog.
	flavorSlug = "XS"
)

// messageView is the Message answer of the write routes.
func messageView(msg string) map[string]any {
	return map[string]any{"id": http.StatusOK, keyType: messageTypeSuccess, keyMessage: msg}
}

// handleManage serves the application reads and writes added for the management
// tools. It reports whether it knew the operation. The caller holds c.s.mu and
// has resolved the organisation o.
//
//nolint:gocyclo // one case per operation keeps the route table readable.
func (c *call) handleManage(o *orgState) (int, any, bool) {
	a := o.app(c.params["appId"])
	if a == nil {
		if isManageOp(c.op.Name) {
			status, body := errorAnswer(http.StatusNotFound, "application not found")

			return status, body, true
		}

		return 0, nil, false
	}

	switch c.op.Name {
	case "get_deployment":
		for _, d := range a.deployments {
			if d.UUID == c.params["deploymentId"] {
				return http.StatusOK, deploymentView(c.userID, d), true
			}
		}

		return notFound("deployment not found")
	case "list_vhosts":
		return http.StatusOK, vhostViews(a, appName(a)), true
	case "list_instances":
		return http.StatusOK, instanceViews(a), true
	case "application_exposed_env":
		if a.Exposed == nil {
			return http.StatusOK, map[string]string{}, true
		}

		return http.StatusOK, a.Exposed, true
	case "list_tcp_redirs":
		return http.StatusOK, redirViews(a.TCP), true
	case "list_udp_redirs":
		return http.StatusOK, redirViews(a.UDP), true
	case "stop_application":
		a.stopped = true

		return http.StatusOK, messageView("Undeploy of " + a.ID + " started"), true
	case "cancel_deployment":
		for i := range a.deployments {
			if a.deployments[i].UUID == c.params["deploymentId"] {
				a.deployments[i].State = deployStateCancelled

				return http.StatusOK, messageView("Deployment cancelled"), true
			}
		}

		return notFound("deployment not found")
	case "update_application":
		return c.updateApp(o, a)
	case "put_vhost":
		domain := c.params["domain"]
		if !slices.Contains(a.Domains, domain) {
			a.Domains = append(a.Domains, domain)
		}

		return http.StatusOK, messageView("Domain added"), true
	case "delete_vhost":
		i := slices.Index(a.Domains, c.params["domain"])
		if i < 0 {
			return notFound("domain not found")
		}

		a.Domains = slices.Delete(a.Domains, i, i+1)

		return http.StatusOK, messageView("Domain removed"), true
	case "put_env_var":
		return c.putEnv(o, a)
	case "delete_env_var":
		if _, ok := a.Env[c.params["envName"]]; !ok {
			return notFound("variable not found")
		}

		delete(a.Env, c.params["envName"])

		// Like the real route, the answer is the whole application, env included.
		return http.StatusOK, appView(o, a), true
	default:
		return 0, nil, false
	}
}

func isManageOp(name string) bool {
	switch name {
	case "get_deployment", "list_vhosts", "list_instances", "application_exposed_env", "list_tcp_redirs",
		"list_udp_redirs", "stop_application", "cancel_deployment", "update_application", "put_vhost",
		"delete_vhost", "put_env_var", "delete_env_var":
		return true
	default:
		return false
	}
}

func notFound(msg string) (int, any, bool) {
	status, body := errorAnswer(http.StatusNotFound, msg)

	return status, body, true
}

func badRequest(msg string) (int, any, bool) {
	status, body := errorAnswer(http.StatusBadRequest, msg)

	return status, body, true
}

func appName(a *appState) string {
	if a.Name == "" {
		return a.ID
	}

	return a.Name
}

// updateApp applies a PUT application body. The name is required, as in the real
// schema. The settings replace the stored ones: a setting the body leaves out
// falls back to its default, so a caller that sends only the scaling fields loses
// them (the strictest reading of the real route, which tests must survive).
func (c *call) updateApp(o *orgState, a *appState) (int, any, bool) {
	var body struct {
		Name           string  `json:"name"`
		MinInstances   *int    `json:"minInstances"`
		MaxInstances   *int    `json:"maxInstances"`
		MinFlavor      *string `json:"minFlavor"`
		MaxFlavor      *string `json:"maxFlavor"`
		Description    string  `json:"description"`
		ForceHTTPS     string  `json:"forceHttps"`
		StickySessions bool    `json:"stickySessions"`
		CancelOnPush   bool    `json:"cancelOnPush"`
		Branch         string  `json:"branch"`
	}

	if err := json.Unmarshal(c.body, &body); err != nil || body.Name == "" {
		return badRequest("name is required")
	}

	a.Settings = Settings{
		Description: body.Description, ForceHTTPS: body.ForceHTTPS, StickySessions: body.StickySessions,
		CancelOnPush: body.CancelOnPush, Branch: body.Branch,
	}

	if body.MinInstances != nil {
		a.minInstances = *body.MinInstances
	}

	if body.MaxInstances != nil {
		a.maxInstances = *body.MaxInstances
	}

	if body.MinFlavor != nil {
		a.minFlavor = *body.MinFlavor
	}

	if body.MaxFlavor != nil {
		a.maxFlavor = *body.MaxFlavor
	}

	return http.StatusOK, appView(o, a), true
}

// putEnv sets one variable; like the real route, the answer is the whole
// application, env included.
func (c *call) putEnv(o *orgState, a *appState) (int, any, bool) {
	var body struct {
		Value *string `json:"value"`
	}

	if err := json.Unmarshal(c.body, &body); err != nil || body.Value == nil {
		return badRequest("value is required")
	}

	if a.Env == nil {
		a.Env = map[string]string{}
	}

	a.Env[c.params["envName"]] = *body.Value

	return http.StatusOK, appView(o, a), true
}

func instanceViews(a *appState) []any {
	if a.stopped {
		return []any{}
	}

	return []any{map[string]any{
		"id":             "instance_" + a.ID,
		"appId":          a.ID,
		keyState:         instanceStateUp,
		"instanceNumber": 0,
		"flavor":         map[string]any{keyName: flavorSlug, "cpus": 1, "mem": 1024, keyPrice: 0.0},
		keyCreationDate:  fixedCreationDate,
	}}
}

func redirViews(list []Redirection) []any {
	out := make([]any, 0, len(list))
	for _, r := range list {
		out = append(out, map[string]any{"namespace": r.Namespace, "port": r.Port})
	}

	return out
}

// handleCatalog serves the public product catalogs; no organisation is involved.
// keyFeatures is the JSON key of a plan's feature list.
const keyFeatures = "features"

func (c *call) handleCatalog() {
	switch c.op.Name {
	case "list_addon_providers":
		writeJSON(c.w, http.StatusOK, []any{map[string]any{
			"id":           defaultProvider,
			keyName:        "PostgreSQL",
			"shortDesc":    "Managed PostgreSQL",
			keyStatus:      providerRelease,
			"openInNewTab": false,
			"canUpgrade":   true,
			"regions":      []any{zoneID},
			"features":     []any{},
			"plans": []any{
				map[string]any{"id": "plan_dev", keyName: "DEV", keyPrice: 0.0, "zones": []any{zoneID}, keyFeatures: []any{}},
				map[string]any{"id": "plan_pro", keyName: "PRO", keyPrice: 12.5, "zones": []any{zoneID}, keyFeatures: []any{}},
			},
		}})
	case "list_flavors":
		writeJSON(c.w, http.StatusOK, []any{flavorView()})
	case "list_runtimes":
		writeJSON(c.w, http.StatusOK, []any{map[string]any{
			keyType: instanceTypeNode, "version": "24", keyName: "Node.js", "enabled": true, "comingSoon": false,
			"variant": map[string]any{"id": "variant_node", "slug": instanceTypeNode, keyName: "Node.js", "deployType": "git"},
		}})
	default:
		writeJSON(c.w, http.StatusOK, []any{map[string]any{
			"id": zoneID, keyName: "Paris", "ownerId": "", "provider": "test", "tags": []any{"region:eu"}, "updatedAt": "2026-01-01T00:00:00Z",
		}})
	}
}
