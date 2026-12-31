package clevertest

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
)

const (

	// deploymentIDPrefix starts the uuid of a deployment the fake creates.
	deploymentIDPrefix = "deployment_"
	deployStateRunning = "WIP"
	deployStateOK      = "OK"
)

// Org is an organisation the fake serves to the user it was added with.
type Org struct {
	ID     string
	Name   string
	Apps   []App
	Addons []Addon
	// Credits is the credit balance served by the billing route; the zero value is a zero balance in EUR.
	Credits Credits
	// Invoices are served newest first by the invoice list.
	Invoices []Invoice
}

// Credits is the balance of an Org, in Currency ("EUR" when empty).
type Credits struct {
	Prepaid, Free float64
	Currency      string
}

// Invoice is one invoice of an Org.
type Invoice struct {
	Number       string
	Status       string
	Date         string
	TotalExclTax float64
	TotalTax     float64
}

// App is an application of an Org.
type App struct {
	ID   string
	Name string
	// Env is the application's own environment, served sorted by name.
	Env map[string]string
	// Logs are the lines of the application's log stream, oldest first.
	Logs []string
	// Linked lists the public ids of the add-ons linked to the application; their
	// environment comes with the linked-environment route.
	Linked []string
	// Deployments seeds the deployment list.
	Deployments []Deployment
	// Domains seeds the application's domains (fqdn); empty serves one default domain.
	Domains []string
	// Exposed is the environment the application exposes to its dependents.
	Exposed map[string]string
	// TCP and UDP seed the port redirections.
	TCP, UDP []Redirection
	// BuildFlavor, when set, turns on a separate build of this flavor.
	BuildFlavor string
	// DeployURL overrides the address the application's code is pushed to.
	DeployURL string
	// Stopped starts the application undeployed: no instance, state SHOULD_BE_DOWN.
	Stopped bool
	// UsageSeconds is how long the application ran, as the consumption query reports it.
	UsageSeconds float64
	// Settings are the application's other settings, served by the application
	// views and replaced by every PUT application, whose body must carry them: like
	// the strictest reading of the real route, a setting the body leaves out falls
	// back to its default.
	Settings Settings
}

// Settings are the settings of an App besides its name, scaling and environment.
type Settings struct {
	Description    string
	ForceHTTPS     string
	StickySessions bool
	CancelOnPush   bool
	Branch         string
}

// Redirection is a TCP or UDP port redirection of an App.
type Redirection struct {
	Namespace string
	Port      int
}

// Addon is an add-on of an Org.
type Addon struct {
	// ID is the public id (addon_...).
	ID string
	// RealID is the provider-side id; the add-on routes accept either id.
	RealID string
	Name   string
	// Provider is the provider id, "postgresql-addon" when empty.
	Provider string
	// Env holds the add-on's connection settings and credentials, served sorted by name.
	Env map[string]string
	// Logs are the lines of the add-on's log stream, oldest first.
	Logs []string
	// UsageSeconds is how long the add-on ran, as the consumption query reports it.
	UsageSeconds float64
	// ReadOnlyUsers seeds the read-only database users the provider route lists.
	ReadOnlyUsers []ReadOnlyUser
	// NoReadOnlyUsers makes the provider routes answer 404, as an add-on whose
	// engine offers none would.
	NoReadOnlyUsers bool
}

// ReadOnlyUser is a read-only database user of an Addon.
type ReadOnlyUser struct {
	Username, Password string
}

// Deployment is one entry of an application's deployment list.
type Deployment struct {
	UUID   string
	State  string
	Commit string
	Date   time.Time
}

type user struct {
	id string
	// orgs lists the ids of the user's organisations, personal space first.
	orgs []string
}

type orgState struct {
	id       string
	name     string
	personal bool
	apps     []*appState
	addons   []*addonState
	credits  Credits
	invoices []Invoice
}

type appState struct {
	App
	deployments []deploymentState
	// stopped is true after an undeploy: no instance is listed.
	stopped bool
	// scaling holds the last update's bounds, served back by the application views.
	minInstances, maxInstances int
	minFlavor, maxFlavor       string
}

type deploymentState struct {
	Deployment
	seq int
}

type addonState struct{ Addon }

// AddUser creates a user and returns the credentials of an access token for it.
//
// The user's personal space is an organisation whose id is the user id (what
// /v2/self and summary.user.id return); it is listed first. An Org in orgs whose
// ID equals the user id is the personal space and carries its applications,
// add-ons, env and logs; without one the personal space exists and is empty.
// The other orgs belong to the user alone. An organisation id that is already
// taken (twice in orgs, by another user, or as another user's personal space),
// or a user id added twice, fails the test.
func (s *Server) AddUser(id string, orgs []Org) clever.Credentials {
	s.t.Helper()

	if msg := s.addUserState(id, orgs); msg != "" {
		s.t.Fatalf("clevertest: %s", msg)
	}

	token, secret, err := s.mintToken(tokenState{kind: kindAccess, user: id})
	if err != nil {
		s.t.Fatalf("clevertest: cannot mint a token: %v", err)
	}

	return clever.Credentials{Token: token, Secret: secret}
}

// addUserState registers the user and its organisations; it returns a failure
// message, with nothing registered, when an id is already taken.
func (s *Server) addUserState(id string, orgs []Org) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.users[id]; exists {
		return "user " + strconv.Quote(id) + " already added"
	}

	taken := map[string]bool{}

	if _, exists := s.orgs[id]; exists {
		return "organisation id " + strconv.Quote(id) + " already exists"
	}

	for _, o := range orgs {
		if _, exists := s.orgs[o.ID]; exists || taken[o.ID] {
			return "organisation id " + strconv.Quote(o.ID) + " already exists"
		}

		taken[o.ID] = true
	}

	personal := &orgState{id: id, name: id, personal: true}
	u := &user{id: id, orgs: []string{id}}

	for _, o := range orgs {
		if o.ID == id {
			personal = newOrgState(o)
			personal.personal = true

			if personal.name == "" {
				personal.name = id
			}

			continue
		}

		s.orgs[o.ID] = newOrgState(o)
		u.orgs = append(u.orgs, o.ID)
	}

	s.orgs[id] = personal
	s.users[id] = u
	s.userOrder = append(s.userOrder, id)

	return ""
}

// newOrgState deep-copies o so the caller's later changes cannot race the server.
func newOrgState(o Org) *orgState {
	st := &orgState{id: o.ID, name: o.Name, credits: o.Credits, invoices: slices.Clone(o.Invoices)}

	for _, a := range o.Apps {
		a.Env = maps.Clone(a.Env)
		a.Logs = slices.Clone(a.Logs)
		a.Linked = slices.Clone(a.Linked)
		a.Domains = slices.Clone(a.Domains)
		a.Exposed = maps.Clone(a.Exposed)
		a.TCP = slices.Clone(a.TCP)
		a.UDP = slices.Clone(a.UDP)

		as := &appState{App: a, minInstances: 1, maxInstances: 1, stopped: a.Stopped}
		for i, d := range a.Deployments {
			as.deployments = append(as.deployments, deploymentState{Deployment: d, seq: i + 1})
		}

		st.apps = append(st.apps, as)
	}

	for _, a := range o.Addons {
		a.Env = maps.Clone(a.Env)
		a.Logs = slices.Clone(a.Logs)

		st.addons = append(st.addons, &addonState{Addon: a})
	}

	return st
}

// org returns the organisation id if userID may see it, nil otherwise. A missing
// organisation and one that belongs to someone else look the same (404).
// The caller holds s.mu.
func (s *Server) org(userID, id string) *orgState {
	u, ok := s.users[userID]
	if !ok || !slices.Contains(u.orgs, id) {
		return nil
	}

	return s.orgs[id]
}

func (o *orgState) app(id string) *appState {
	for _, a := range o.apps {
		if a.ID == id {
			return a
		}
	}

	return nil
}

// addon finds an add-on by public or real id.
func (o *orgState) addon(id string) *addonState {
	for _, a := range o.addons {
		if a.ID == id || (a.RealID != "" && a.RealID == id) {
			return a
		}
	}

	return nil
}

// dispatch runs the handler of c.op.
func (s *Server) dispatch(c *call) {
	switch c.op.Name {
	case opRequestToken:
		c.handleRequestToken()
	case opAccessToken:
		c.handleAccessToken()
	case "revoke_token":
		c.handleRevokeToken()
	case "self":
		c.handleSelf()
	case "summary":
		c.handleSummary()
	case "list_organisations":
		c.handleListOrganisations()
	case "stats_token", "stats_token_app", "stats_token_addon":
		c.handleStatsToken()
	case "postgresql_readonly_users", "postgresql_create_readonly_user", "mysql_readonly_users", "mysql_create_readonly_user":
		c.handleReadOnlyUsers()
	case "list_addon_providers", "list_flavors", "list_zones", "list_runtimes":
		c.handleCatalog()
	case "application_logs", "resource_logs":
		c.handleLogs()
	default:
		c.handleOrgScoped()
	}
}

// respond runs fn under the state lock and writes what it returns after the
// lock is released: writing records the status, which takes the same lock.
func (c *call) respond(fn func() (int, any)) {
	c.s.mu.Lock()
	status, body := fn()
	c.s.mu.Unlock()

	writeJSON(c.w, status, body)
}

// handleOrgScoped serves the /v2/organisations/{id}/... operations: every
// lookup goes through the caller's organisations, so another user's data cannot
// be reached by guessing an id.
func (c *call) handleOrgScoped() {
	c.respond(func() (int, any) {
		o := c.s.org(c.userID, c.params[c.op.OrgParam])
		if o == nil {
			return errorAnswer(http.StatusNotFound, "organisation not found")
		}

		switch c.op.Name {
		case "get_credits", "list_invoices", "create_application", "create_addon", "delete_application", "delete_addon":
			return c.handleLifecycle(o)
		case "list_applications":
			return http.StatusOK, mapApps(o)
		case "get_application", "list_deployments", "application_env", "linked_addon_env", "redeploy_application":
			a := o.app(c.params["appId"])
			if a == nil {
				return errorAnswer(http.StatusNotFound, "application not found")
			}

			return http.StatusOK, c.appAnswer(o, a)
		case "list_addons":
			return http.StatusOK, mapAddons(o)
		case "get_addon", "addon_env":
			a := o.addon(c.params["addonId"])
			if a == nil {
				return errorAnswer(http.StatusNotFound, "add-on not found")
			}

			if c.op.Name == "addon_env" {
				return http.StatusOK, envPairs(a.Env)
			}

			return http.StatusOK, addonView(a)
		default:
			if status, body, handled := c.handleManage(o); handled {
				return status, body
			}

			return errorAnswer(http.StatusNotFound, "no such route")
		}
	})
}

func mapApps(o *orgState) []any {
	out := make([]any, 0, len(o.apps))
	for _, a := range o.apps {
		out = append(out, appView(o, a))
	}

	return out
}

func mapAddons(o *orgState) []any {
	out := make([]any, 0, len(o.addons))
	for _, a := range o.addons {
		out = append(out, addonView(a))
	}

	return out
}

// appAnswer builds the answer of an application-scoped operation. The caller holds c.s.mu.
func (c *call) appAnswer(o *orgState, a *appState) any {
	switch c.op.Name {
	case "get_application":
		return appView(o, a)
	case "list_deployments":
		out := make([]any, 0, len(a.deployments))
		for _, d := range slices.Backward(a.deployments) { // newest first, as the console lists them.
			out = append(out, deploymentView(c.userID, d))
		}

		return out
	case "application_env":
		return envPairs(a.Env)
	case "linked_addon_env":
		return c.linkedEnv(o, a)
	default:
		return c.redeploy(a)
	}
}

func (c *call) linkedEnv(o *orgState, a *appState) any {
	out := make([]any, 0, len(a.Linked))

	for _, id := range a.Linked {
		ad := o.addon(id)
		if ad == nil {
			continue
		}

		provider := ad.Provider
		if provider == "" {
			provider = defaultProvider
		}

		out = append(out, map[string]any{
			"provider_id": provider,
			"addon_id":    ad.ID,
			"addon_name":  ad.Name,
			"env":         envPairs(ad.Env),
		})
	}

	return out
}

// redeploy records a new deployment on a. The caller holds c.s.mu.
func (c *call) redeploy(a *appState) any {
	c.s.deploySeq++

	suffix, err := randomHex(tokenBytes)
	if err != nil {
		suffix = strconv.Itoa(c.s.deploySeq)
	}

	d := deploymentState{
		Deployment: Deployment{UUID: deploymentIDPrefix + suffix, State: deployStateRunning, Date: time.Now()},
		seq:        c.s.deploySeq,
	}
	a.deployments = append(a.deployments, d)
	a.stopped = false

	return map[string]any{
		"id":           c.s.deploySeq,
		keyType:        "success", //nolint:goconst // a wire value of the fake answer, kept literal beside the other fields.
		keyMessage:     "Deployment of " + a.ID + " started",
		"deploymentId": d.UUID,
	}
}

// handleSelf is GET /v2/self.
func (c *call) handleSelf() {
	writeJSON(c.w, http.StatusOK, selfView(c.userID))
}

// handleListOrganisations is GET /v2/organisations: the personal space first.
func (c *call) handleListOrganisations() {
	c.respond(func() (int, any) {
		u := c.s.users[c.userID]
		out := make([]any, 0, len(u.orgs))

		for _, id := range u.orgs {
			out = append(out, organisationView(c.s.orgs[id]))
		}

		return http.StatusOK, out
	})
}

// handleSummary is GET /v2/summary.
func (c *call) handleSummary() {
	c.respond(func() (int, any) {
		u := c.s.users[c.userID]

		return http.StatusOK, summaryView(c.userID, c.s.orgs[u.orgs[0]], c.userOrgs(u))
	})
}

// userOrgs returns the user's organisations other than the personal space.
func (c *call) userOrgs(u *user) []*orgState {
	var out []*orgState

	for _, id := range u.orgs[1:] {
		out = append(out, c.s.orgs[id])
	}

	return out
}
