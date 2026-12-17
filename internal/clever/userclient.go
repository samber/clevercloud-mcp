package clever

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/samber/clevercloud-mcp/internal/clever/api"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	// maxLogFieldBytes caps the short fields of a log event (instance id).
	maxLogFieldBytes = 128
	// nextLogGap is added to the last line's time to get LogPage.Next: Clever
	// Cloud stamps lines to the millisecond, so a smaller gap would return the last
	// line again.
	nextLogGap = time.Millisecond
	// truncationMark ends a log line that was cut.
	truncationMark = "..."

	// useCacheOff is the value that makes a redeploy build without the build
	// cache. Clever Cloud treats any other value, or none, as "use the cache".
	useCacheOff   = "no"
	paramUseCache = "useCache"
	paramCommit   = "commit"
)

// commitPattern accepts a git commit hash, abbreviated or full (SHA-1 or SHA-256).
var commitPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

var (
	opListOrganisations = mustOp("list_organisations")
	opListApplications  = mustOp("list_applications")
	opGetApplication    = mustOp("get_application")
	opListAddons        = mustOp("list_addons")
	opListDeployments   = mustOp("list_deployments")
	opApplicationEnv    = mustOp("application_env")
	opLinkedAddonEnv    = mustOp("linked_addon_env")
	opAddonEnv          = mustOp("addon_env")
	opApplicationLogs   = mustOp("application_logs")
	opResourceLogs      = mustOp("resource_logs")
	opRedeploy          = mustOp("redeploy_application")
)

// UserClient is a Client bound to one user's credentials and one grant. Every
// method goes through Client.do, whose wall checks the grant before any request,
// so a method that forgot a check would still be refused. It is safe for
// concurrent use; its add-on id cache belongs to it alone.
type UserClient struct {
	c      *Client
	cred   Credentials
	grant  *grants.Grant
	addons *addonCache
}

// For binds cred and g. The grant is copied: later changes to g's slices do not
// reach the returned client.
func (c *Client) For(cred Credentials, g grants.Grant) *UserClient {
	g.Orgs = slices.Clone(g.Orgs)
	g.Apps = slices.Clone(g.Apps)
	g.Addons = slices.Clone(g.Addons)

	return &UserClient{c: c, cred: cred, grant: &g, addons: newAddonCache(c.now)}
}

// apiClient returns a generated client whose requests go through the wall with
// this client's grant and cache. No tool uses it; it exists so the generated
// path is tested to be as closed as the typed one.
func (u *UserClient) apiClient() (*api.ClientWithResponses, error) {
	doer := apiDoer{c: u.c, cred: u.cred, grant: u.grant, addons: u.addons}

	cli, err := api.NewClientWithResponses(u.c.baseURL, api.WithHTTPClient(doer))
	if err != nil {
		return nil, fmt.Errorf("build generated client: %w", err)
	}

	return cli, nil
}

func (u *UserClient) args(params map[string]string, query url.Values) callArgs {
	return callArgs{params: params, query: query, cred: u.cred, grant: u.grant, addons: u.addons}
}

// get runs op and decodes its JSON answer into out.
func (u *UserClient) get(ctx context.Context, op Op, params map[string]string, query url.Values, out any) error {
	resp, err := u.c.do(ctx, op, u.args(params, query)) //nolint:bodyclose // decodeJSON reads and closes the body.
	if err != nil {
		return err
	}

	return u.c.decodeJSON(resp, out)
}

func orgParams(org string) map[string]string { return map[string]string{orgParamV2: org} }

func appParams(org, app string) map[string]string {
	return map[string]string{orgParamV2: org, paramApp: app}
}

func addonParams(org, addon string) map[string]string {
	return map[string]string{orgParamV2: org, paramAddon: addon}
}

// Wire shapes: only the fields the domain types need.

type applicationWire struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Zone     string `json:"zone"`
	Branch   string `json:"branch"`
	CommitID string `json:"commitId"`
	Archived bool   `json:"archived"`
	Last     int64  `json:"last_deploy"`
	Instance struct {
		Version      string      `json:"version"`
		MinInstances int         `json:"minInstances"`
		MaxInstances int         `json:"maxInstances"`
		MinFlavor    *flavorWire `json:"minFlavor"`
		MaxFlavor    *flavorWire `json:"maxFlavor"`
		Variant      struct {
			Slug string `json:"slug"`
		} `json:"variant"`
	} `json:"instance"`
	BuildFlavor   *flavorWire `json:"buildFlavor"`
	SeparateBuild bool        `json:"separateBuild"`
	Deployment    struct {
		Type    string `json:"type"`
		URL     string `json:"url"`
		HTTPURL string `json:"httpUrl"`
	} `json:"deployment"`
	Vhosts []struct {
		FQDN string `json:"fqdn"`
	} `json:"vhosts"`
}

func (w applicationWire) application() Application {
	return Application{ID: w.ID, Name: w.Name, State: w.State, Zone: w.Zone, Branch: w.Branch, VariantSlug: w.Instance.Variant.Slug}
}

func (w applicationWire) detail() ApplicationDetail {
	d := ApplicationDetail{
		Application:  w.application(),
		Version:      w.Instance.Version,
		CommitID:     w.CommitID,
		MinInstances: w.Instance.MinInstances,
		MaxInstances: w.Instance.MaxInstances,
		MaxFlavor:    w.Instance.MaxFlavor.value(),
		LastDeploy:   millis(w.Last),
		Archived:     w.Archived,
	}

	for _, v := range w.Vhosts {
		d.Domains = append(d.Domains, v.FQDN)
	}

	return d
}

type addonWire struct {
	ID       string `json:"id"`
	RealID   string `json:"realId"`
	Name     string `json:"name"`
	Region   string `json:"region"`
	ZoneID   string `json:"zoneId"`
	Provider struct {
		ID string `json:"id"`
	} `json:"provider"`
	Plan struct {
		Name string `json:"name"`
		Slug string `json:"slug"`
	} `json:"plan"`
}

func (w addonWire) addon() Addon {
	zone := w.ZoneID
	if zone == "" {
		zone = w.Region
	}

	return Addon{ID: w.ID, Name: w.Name, ProviderID: w.Provider.ID, PlanSlug: w.Plan.Slug, Zone: zone}
}

// millis converts a Unix time in milliseconds; zero stays the zero time.
func millis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}

	return time.UnixMilli(ms).UTC()
}

// Organisations lists the organisations (and the personal space) the grant allows.
func (u *UserClient) Organisations(ctx context.Context) ([]Organisation, error) {
	var wire []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}

	if err := u.get(ctx, opListOrganisations, nil, nil, &wire); err != nil {
		return nil, err
	}

	ids := make([]string, len(wire))
	for i, o := range wire {
		ids[i] = o.ID
	}

	allowed := idSet(u.grant.FilterOrgs(ids))
	out := make([]Organisation, 0, len(allowed))

	for _, o := range wire {
		if allowed[o.ID] {
			out = append(out, Organisation{ID: o.ID, Name: o.Name})
		}
	}

	return out, nil
}

func idSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}

	return set
}

// listGranted runs a list operation of org and keeps the entries whose id the
// grant allows for kind, in the order Clever Cloud gave them. It never returns an
// id the grant does not allow, whatever the answer holds.
func listGranted[W, T any](ctx context.Context, u *UserClient, op Op, org string, kind grants.Kind, id func(W) string, convert func(W) T) ([]T, error) {
	var wire []W

	if err := u.get(ctx, op, orgParams(org), nil, &wire); err != nil {
		return nil, err
	}

	ids := make([]string, len(wire))
	for i, w := range wire {
		ids[i] = id(w)
	}

	allowed := idSet(u.grant.FilterResources(org, kind, ids))
	out := make([]T, 0, len(allowed))

	for _, w := range wire {
		if allowed[id(w)] {
			out = append(out, convert(w))
		}
	}

	return out, nil
}

// Applications lists the applications of org that the grant allows.
func (u *UserClient) Applications(ctx context.Context, org string) ([]Application, error) {
	return listGranted(ctx, u, opListApplications, org, grants.KindApp,
		func(w applicationWire) string { return w.ID }, applicationWire.application)
}

// Application returns one application of org.
func (u *UserClient) Application(ctx context.Context, org, app string) (ApplicationDetail, error) {
	var wire applicationWire

	if err := u.get(ctx, opGetApplication, appParams(org, app), nil, &wire); err != nil {
		return ApplicationDetail{}, err
	}

	return wire.detail(), nil
}

// Addons lists the add-ons of org that the grant allows.
func (u *UserClient) Addons(ctx context.Context, org string) ([]Addon, error) {
	return listGranted(ctx, u, opListAddons, org, grants.KindAddon,
		func(w addonWire) string { return w.ID }, addonWire.addon)
}

// Addon returns one add-on of org; addonID is its public id or its provider's id.
func (u *UserClient) Addon(ctx context.Context, org, addonID string) (AddonDetail, error) {
	var wire addonWire

	if err := u.get(ctx, opGetAddon, addonParams(org, addonID), nil, &wire); err != nil {
		return AddonDetail{}, err
	}

	return AddonDetail{Addon: wire.addon(), RealID: wire.RealID, PlanName: wire.Plan.Name}, nil
}

// Deployments lists the deployments of an application, newest first as Clever Cloud returns them.
func (u *UserClient) Deployments(ctx context.Context, org, app string) ([]Deployment, error) {
	var wire []struct {
		UUID   string `json:"uuid"`
		State  string `json:"state"`
		Commit string `json:"commit"`
		Date   int64  `json:"date"`
	}

	if err := u.get(ctx, opListDeployments, appParams(org, app), nil, &wire); err != nil {
		return nil, err
	}

	out := make([]Deployment, 0, len(wire))
	for _, d := range wire {
		out = append(out, Deployment{ID: d.UUID, State: d.State, Commit: d.Commit, Time: millis(d.Date)})
	}

	return out, nil
}

type envWire struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func envSet(wire []envWire) EnvSet {
	out := make(EnvSet, 0, len(wire))
	for _, e := range wire {
		out = append(out, EnvVar(e))
	}

	return out
}

// Env returns the environment of an application with raw values. Callers must
// mask secrets before anything reaches an assistant or a log.
func (u *UserClient) Env(ctx context.Context, org, app string) (EnvSet, error) {
	var wire []envWire

	if err := u.get(ctx, opApplicationEnv, appParams(org, app), nil, &wire); err != nil {
		return nil, err
	}

	return envSet(wire), nil
}

// LinkedAddonEnv returns the environment of the add-ons linked to an application,
// with raw values (callers must mask them), each entry carrying the add-on it comes
// from. The route is authorised by the application, but its answer holds other
// resources' credentials: entries of an add-on the grant does not allow are dropped.
func (u *UserClient) LinkedAddonEnv(ctx context.Context, org, app string) ([]LinkedEnvVar, error) {
	all, err := u.linkedAddonEnv(ctx, org, app)
	if err != nil {
		return nil, err
	}

	out := []LinkedEnvVar{}
	dropped := 0
	allowed := map[string]bool{}

	for _, v := range all {
		ok, seen := allowed[v.AddonID]
		if !seen {
			ok = u.grant.Allows(grants.ClassSecret, grants.Ref{Org: org, Kind: grants.KindAddon, ID: v.AddonID}) == nil
			allowed[v.AddonID] = ok

			if !ok {
				dropped++
			}
		}

		if ok {
			out = append(out, v)
		}
	}

	if dropped > 0 {
		u.c.log.DebugContext(ctx, "clever linked add-on env filtered", slog.Int("dropped_addons", dropped))
	}

	return out, nil
}

// LinkedAddonEnvForScrub returns the raw values of every add-on linked to an
// application, granted or not, and nothing else: no add-on id, name or variable
// name. It exists only so the log tool can remove those values from log lines.
//
// Invariant: the values go to a mask.Scrubber and nowhere else. They are never
// returned to an assistant, never logged and never stored beyond the per-user
// scrub cache of the tools package. The wall still checks the call as a read of
// the application's secret route, so an application outside the grant is refused;
// only the filtering of other resources' entries is skipped, because a credential
// the owner withheld must not leak through the logs of an application they
// granted. A test keeps every other caller out.
func (u *UserClient) LinkedAddonEnvForScrub(ctx context.Context, org, app string) ([]string, error) {
	all, err := u.linkedAddonEnv(ctx, org, app)
	if err != nil {
		return nil, err
	}

	values := make([]string, 0, len(all))
	for _, v := range all {
		values = append(values, v.Value)
	}

	return values, nil
}

// linkedAddonEnv reads the linked add-on environment through the wall, unfiltered.
func (u *UserClient) linkedAddonEnv(ctx context.Context, org, app string) ([]LinkedEnvVar, error) {
	var wire []struct {
		AddonID   string    `json:"addon_id"`
		AddonName string    `json:"addon_name"`
		Env       []envWire `json:"env"`
	}

	if err := u.get(ctx, opLinkedAddonEnv, appParams(org, app), nil, &wire); err != nil {
		return nil, err
	}

	var out []LinkedEnvVar

	for _, linked := range wire {
		for _, e := range linked.Env {
			out = append(out, LinkedEnvVar{AddonID: linked.AddonID, AddonName: linked.AddonName, Name: e.Name, Value: e.Value})
		}
	}

	return out, nil
}

// AddonEnv returns the environment of an add-on (public or provider id) with raw
// values. Callers must mask them.
func (u *UserClient) AddonEnv(ctx context.Context, org, addonID string) (EnvSet, error) {
	var wire []envWire

	if err := u.get(ctx, opAddonEnv, addonParams(org, addonID), nil, &wire); err != nil {
		return nil, err
	}

	return envSet(wire), nil
}

// Redeploy starts a new deployment of the application's current commit and returns
// its id. useCache false builds without the build cache. The request is never
// retried: a retry could start a second deployment.
func (u *UserClient) Redeploy(ctx context.Context, org, app string, useCache bool) (string, error) {
	return u.RedeployCommit(ctx, org, app, "", useCache)
}

// RedeployCommit is Redeploy for a given commit (a hash, which also rolls the
// application back to it); an empty commit deploys the current one. A commit that
// is not a hex hash is refused before any request.
func (u *UserClient) RedeployCommit(ctx context.Context, org, app, commit string, useCache bool) (string, error) {
	query := url.Values{}

	if commit != "" {
		if !commitPattern.MatchString(commit) {
			return "", grants.ErrInvalidRequest
		}

		query.Set(paramCommit, commit)
	}

	if !useCache {
		query.Set(paramUseCache, useCacheOff)
	}

	var wire struct {
		DeploymentID string `json:"deploymentId"`
	}

	if err := u.get(ctx, opRedeploy, appParams(org, app), query, &wire); err != nil {
		return "", err
	}

	if wire.DeploymentID == "" {
		return "", &Error{Kind: KindMalformed}
	}

	return wire.DeploymentID, nil
}

// Logs reads a bounded window of an application's or an add-on's logs (see
// LogQuery.Kind). The read stops at q.Limit lines, at the hard caps, or at the
// end of the window; More says whether a cap ended it. Lines are untrusted text.
func (u *UserClient) Logs(ctx context.Context, org, resourceID string, q LogQuery) (LogPage, error) {
	op, params, err := logRoute(q.Kind, org, resourceID)
	if err != nil {
		return LogPage{}, err
	}

	limit := q.Limit
	switch {
	case limit == 0 || limit > maxLogEvents:
		limit = maxLogEvents
	case limit < 1:
		limit = 1
	}

	events, more, _, stats, err := u.c.streamSSEStats(ctx, op, u.args(params, logQueryValues(q, limit)), limit, maxLogBytes)
	if err != nil {
		return LogPage{}, err
	}

	page := LogPage{Lines: make([]LogLine, 0, len(events)), More: more, Dropped: stats.Dropped}

	for _, ev := range events {
		line := parseLogLine(ev.Data)
		page.Lines = append(page.Lines, line)

		if !line.Time.IsZero() {
			page.Next = line.Time.Add(nextLogGap)
		}
	}

	return page, nil
}

// logRoute picks the stream operation and its path parameters.
func logRoute(kind grants.Kind, org, resourceID string) (Op, map[string]string, error) {
	if kind == grants.KindApp || kind == "" {
		return opApplicationLogs, map[string]string{orgParamV4: org, paramApp: resourceID}, nil
	}

	if kind == grants.KindAddon {
		return opResourceLogs, map[string]string{orgParamV4: org, paramResource: resourceID}, nil
	}

	return Op{}, nil, grants.ErrInvalidRequest
}

// queryDeploymentID is the parameter of the application log route that keeps one
// deployment's lines (the OpenAPI file names it deploymentId).
const queryDeploymentID = "deploymentId"

func logQueryValues(q LogQuery, limit int) url.Values {
	v := url.Values{"limit": {strconv.Itoa(limit)}}

	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339Nano))
	}

	if !q.Until.IsZero() {
		v.Set("until", q.Until.UTC().Format(time.RFC3339Nano))
	}

	// The add-on route has no such parameter: send it for applications only.
	if q.DeploymentID != "" && (q.Kind == grants.KindApp || q.Kind == "") {
		v.Set(queryDeploymentID, q.DeploymentID)
	}

	return v
}

// parseLogLine reads the JSON data of a log event: date (RFC 3339 text or Unix
// milliseconds), message and instanceId. Data that is not that JSON becomes the
// message as is; a missing field stays zero.
func parseLogLine(data string) LogLine {
	var ev struct {
		Date       json.RawMessage `json:"date"`
		Message    string          `json:"message"`
		InstanceID string          `json:"instanceId"`
	}

	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		return LogLine{Message: data}
	}

	return LogLine{Time: parseLogTime(ev.Date), Message: ev.Message, Instance: capText(ev.InstanceID, maxLogFieldBytes)}
}

func parseLogTime(raw json.RawMessage) time.Time {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		t, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return time.Time{}
		}

		return t.UTC()
	}

	var ms int64
	if err := json.Unmarshal(raw, &ms); err == nil {
		return millis(ms)
	}

	return time.Time{}
}

// capText cuts s to at most limit bytes on a rune boundary, marking the cut.
func capText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}

	cut := limit - len(truncationMark)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	return s[:cut] + truncationMark
}
