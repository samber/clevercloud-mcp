package clevertest

import (
	"maps"
	"slices"
	"strings"
)

// The views below mirror the response schemas of Clever Cloud's OpenAPI file:
// every required property is present with the schema's JSON type. Values the
// tests never read are fixed placeholders. The views are plain maps, never the
// generated api types, which only package clever may import.

const (
	defaultProvider  = "postgresql-addon"
	instanceTypeNode = "node"
	zoneID           = "par"

	// fixedCreationDate is a stable creation date in milliseconds (2026-01-01),
	// so answers are deterministic.
	fixedCreationDate = 1767225600000
	// fixedLastDeploy is a stable last-deploy date in milliseconds.
	fixedLastDeploy = 1767312000000

	roleAdmin        = "ADMIN"
	vatNotNeeded     = "NOT_NEEDED"
	appStateUp       = "SHOULD_BE_UP"
	appStateDown     = "SHOULD_BE_DOWN"
	providerRelease  = "RELEASE"
	instanceLifetime = "REGULAR"
	appMaxInstances  = 40
	// Defaults of the settings a PUT application may leave out.
	defaultForceHTTPS = "DISABLED"
	defaultBranch     = "master"
	flavorMemoryBytes = 1 << 30 // 1 GiB, a plausible XS flavor.
)

func selfView(id string) map[string]any {
	return map[string]any{
		"id":             id,
		keyName:          "User " + id,
		"email":          id + "@example.test",
		"emailValidated": true,
		"oauthApps":      []any{},
		"admin":          false,
		"canPay":         false,
		"preferredMFA":   "NONE",
		"hasPassword":    true,
		"lang":           "en",
		keyCreationDate:  fixedCreationDate,
	}
}

func organisationView(o *orgState) map[string]any {
	return map[string]any{
		"id":               o.id,
		keyName:            orgName(o),
		"description":      "",
		"vatState":         vatNotNeeded,
		"canPay":           true,
		"canSEPA":          false,
		"cleverEnterprise": false,
		"isTrusted":        true,
		"contextFlags":     []any{},
	}
}

func orgName(o *orgState) string {
	if o.name != "" {
		return o.name
	}

	return o.id
}

// envPairs lists env as name/value pairs sorted by name.
func envPairs(env map[string]string) []any {
	names := slices.Sorted(maps.Keys(env))
	out := make([]any, 0, len(names))

	for _, n := range names {
		out = append(out, map[string]any{keyName: n, keyValue: env[n]})
	}

	return out
}

func flavorView() map[string]any { return flavorNamed(flavorSlug) }

// flavorNamed is the catalog flavor with the given name, "XS" when empty.
func flavorNamed(name string) map[string]any {
	if name == "" {
		name = flavorSlug
	}

	return map[string]any{
		keyName:                name,
		"gpus":                 0,
		keyPrice:               0.0,
		"available":            true,
		"microservice":         false,
		"nice":                 0,
		"cpuFactor":            1.0,
		"memFactor":            1.0,
		"machine_learning":     false,
		"systemOverheadFactor": 1.0,
		"cpus":                 1,
		"mem":                  1024,
		"memory":               map[string]any{"unit": "B", keyValue: flavorMemoryBytes},
	}
}

func appView(o *orgState, a *appState) map[string]any {
	name := a.Name
	if name == "" {
		name = a.ID
	}

	view := map[string]any{
		"id":          a.ID,
		keyName:       name,
		"description": a.Settings.Description,
		"zone":        zoneID,
		"zoneId":      zoneID,
		"instance": map[string]any{
			keyType:               instanceTypeNode,
			"version":             "24",
			"variant":             map[string]any{"id": "variant_node", "slug": instanceTypeNode, keyName: "Node.js", "deployType": "git"},
			"minInstances":        a.minInstances,
			"maxInstances":        a.maxInstances,
			"minFlavor":           flavorNamed(a.minFlavor),
			"maxFlavor":           flavorNamed(a.maxFlavor),
			"maxAllowedInstances": appMaxInstances,
			"flavors":             []any{flavorView()},
			"defaultEnv":          map[string]any{},
			"lifetime":            instanceLifetime,
			"instanceAndVersion":  "node-24",
		},
		"deployment": map[string]any{
			"shutdownable": true,
			"type":         "GIT",
			"repoState":    "CREATED",
			"url":          deployURL(a),
			"httpUrl":      "https://push.example.test/" + a.ID + ".git",
		},
		"vhosts":                    vhostViews(a, name),
		"env":                       envPairs(a.Env),
		keyCreationDate:             fixedCreationDate,
		"last_deploy":               fixedLastDeploy,
		"archived":                  false,
		"stickySessions":            a.Settings.StickySessions,
		"homogeneous":               false,
		"favourite":                 false,
		"cancelOnPush":              a.Settings.CancelOnPush,
		"redeployOnLinkedEnvChange": false,
		"separateBuild":             false,
		"ownerId":                   o.id,
		keyState:                    appStateUp,
		"forceHttps":                orDefault(a.Settings.ForceHTTPS, defaultForceHTTPS),
		"branch":                    orDefault(a.Settings.Branch, defaultBranch),
	}

	if a.stopped {
		view[keyState] = appStateDown
	}

	if a.BuildFlavor != "" {
		view["separateBuild"] = true
		view["buildFlavor"] = flavorNamed(a.BuildFlavor)
	}

	return view
}

// deployURL is the address the application's code is pushed to: the seeded one,
// else a platform git address.
func deployURL(a *appState) string {
	if a.DeployURL != "" {
		return a.DeployURL
	}

	return "git+ssh://git@push.example.test/" + a.ID + ".git"
}

func addonView(a *addonState) map[string]any {
	provider := a.Provider
	if provider == "" {
		provider = defaultProvider
	}

	return map[string]any{
		"id":            a.ID,
		"realId":        a.RealID,
		keyName:         a.Name,
		"region":        zoneID,
		"zoneId":        zoneID,
		keyCreationDate: fixedCreationDate,
		"configKeys":    slices.Sorted(maps.Keys(a.Env)),
		"tags":          []any{},
		"provider": map[string]any{
			"id":           provider,
			keyName:        provider,
			keyStatus:      providerRelease,
			"openInNewTab": false,
			"canUpgrade":   true,
			"regions":      []any{zoneID},
		},
		"plan": map[string]any{
			"id":        "plan_dev",
			keyName:     "DEV",
			"slug":      "dev",
			keyPrice:    0.0,
			"zones":     []any{zoneID},
			keyFeatures: []any{map[string]any{keyName: "storage", "type": "BYTES", keyValue: "268435456"}},
		},
	}
}

func deploymentView(userID string, d deploymentState) map[string]any {
	state := d.State
	if state == "" {
		state = deployStateOK
	}

	return map[string]any{
		"id":        d.seq,
		"uuid":      d.UUID,
		keyState:    state,
		"action":    "DEPLOY",
		"instances": 1,
		"author":    map[string]any{"id": userID, keyName: "User " + userID},
		"cause":     "Manual redeploy",
		"commit":    d.Commit,
		"date":      d.Date.UnixMilli(),
	}
}

func summaryApp(a *appState) map[string]any {
	return map[string]any{
		"id":              a.ID,
		keyName:           a.Name,
		"instanceType":    instanceTypeNode,
		"instanceVariant": "variant_node",
		"variantSlug":     instanceTypeNode,
		"archived":        false,
		"homogeneous":     false,
		keyState:          appStateUp,
		"commit":          "",
		"variantLogoUrl":  "https://assets.example.test/node.svg",
		"systemTags":      []any{},
		"customerTags":    []any{},
	}
}

func summaryAddon(a *addonState) map[string]any {
	provider := a.Provider
	if provider == "" {
		provider = defaultProvider
	}

	return map[string]any{
		"id":           a.ID,
		keyName:        a.Name,
		"realId":       a.RealID,
		"providerId":   provider,
		"logoUrl":      "https://assets.example.test/addon.svg",
		"systemTags":   []any{},
		"customerTags": []any{},
	}
}

func summaryResources(o *orgState) (apps, addons []any) {
	apps, addons = []any{}, []any{}

	for _, a := range o.apps {
		apps = append(apps, summaryApp(a))
	}

	for _, a := range o.addons {
		addons = append(addons, summaryAddon(a))
	}

	return apps, addons
}

// summaryView builds GET /v2/summary: the personal space as "user", every other
// organisation of the caller under "organisations".
func summaryView(userID string, personal *orgState, orgs []*orgState) map[string]any {
	apps, addons := summaryResources(personal)

	out := make([]any, 0, len(orgs))

	for _, o := range orgs {
		oApps, oAddons := summaryResources(o)

		out = append(out, map[string]any{
			"id":               o.id,
			keyName:            orgName(o),
			"avatar":           "",
			"role":             roleAdmin,
			"applications":     oApps,
			"addons":           oAddons,
			"consumers":        []any{},
			"providers":        []any{},
			"vatState":         vatNotNeeded,
			"canPay":           true,
			"canSEPA":          false,
			"cleverEnterprise": false,
			"emergencyNumber":  "",
			"isTrusted":        true,
			"contextFlags":     []any{},
		})
	}

	return map[string]any{
		"user": map[string]any{
			"id":                userID,
			"email":             userID + "@example.test",
			keyName:             "User " + userID,
			"avatar":            "",
			"lang":              "en",
			"admin":             false,
			"canSEPA":           false,
			"partnerId":         "",
			"partnerName":       "",
			"partnerConsoleUrl": "",
			"contextFlags":      []any{},
			"applications":      apps,
			"addons":            addons,
			"consumers":         []any{},
		},
		"organisations": out,
	}
}

// vhostViews lists the application's domains; an application with none seeded
// has one default domain, as every real application does.
func vhostViews(a *appState, name string) []any {
	if len(a.Domains) == 0 {
		return []any{map[string]any{"fqdn": strings.ToLower(name) + ".example.test"}}
	}

	out := make([]any, 0, len(a.Domains))
	for _, d := range a.Domains {
		out = append(out, map[string]any{"fqdn": d})
	}

	return out
}

// orDefault returns value, or fallback when it is empty.
func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}

	return value
}
