package clever

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	// maxEnvValueBytes bounds the value of one environment variable write: far
	// above any real credential or certificate, and it keeps a runaway argument
	// from becoming a huge signed request.
	maxEnvValueBytes = 64 << 10
	// maxPathValueBytes bounds a domain, an environment name or a deployment id
	// taken from a caller: the longest legal domain with a path stays well below.
	maxPathValueBytes = 512
	// minInstancesFloor is the lowest instance count Clever Cloud accepts for a
	// minimum or a maximum.
	minInstancesFloor = 1
	// maxInstanceCount is the largest count the request type can carry (an int32).
	// Clever Cloud's own ceiling is far lower; the tools enforce it before this.
	maxInstanceCount = math.MaxInt32

	contentTypeJSON = "application/json"
)

var (
	// envNamePattern is the shape of an environment variable name Clever Cloud accepts.
	envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// deploymentIDPattern covers the uuid of a deployment; the character set keeps
	// a value from changing the route it is placed in.
	deploymentIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	// domainPattern covers a domain, optionally with a path ("example.com/api/").
	domainPattern = regexp.MustCompile(`^[A-Za-z0-9*._~/-]+$`)
	// flavorPattern is the shape of a flavor name (XS, M, nano, M_gpu...).
	flavorPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
)

var (
	opGetDeployment      = mustOp("get_deployment")
	opListVhosts         = mustOp("list_vhosts")
	opListInstances      = mustOp("list_instances")
	opExposedEnv         = mustOp("application_exposed_env")
	opListTCPRedirs      = mustOp("list_tcp_redirs")
	opListUDPRedirs      = mustOp("list_udp_redirs")
	opListAddonProviders = mustOp("list_addon_providers")
	opListFlavors        = mustOp("list_flavors")
	opListZones          = mustOp("list_zones")
	opStopApplication    = mustOp("stop_application")
	opCancelDeployment   = mustOp("cancel_deployment")
	opUpdateApplication  = mustOp("update_application")
	opPutVhost           = mustOp("put_vhost")
	opDeleteVhost        = mustOp("delete_vhost")
	opPutEnvVar          = mustOp("put_env_var")
	opDeleteEnvVar       = mustOp("delete_env_var")
)

// write runs a write operation and discards the answer: Clever Cloud answers an
// application write with the whole application, environment values included, and
// nothing here may read them. body, when not nil, is sent as JSON; it is never
// part of an error. A write is never retried after a 5xx or a lost answer.
func (u *UserClient) write(ctx context.Context, op Op, params map[string]string, body any) error {
	resp, err := u.send(ctx, op, params, body) //nolint:bodyclose // discard closes the body.
	if err != nil {
		return err
	}

	discard(resp.Body)

	return nil
}

// send builds and sends a write request and returns the response, which the
// caller must read or discard. body, when not nil, is sent as JSON; the encoder's
// error is dropped because it could quote the body.
func (u *UserClient) send(ctx context.Context, op Op, params map[string]string, body any) (*http.Response, error) {
	a := u.args(params, nil)

	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, &Error{Kind: KindMalformed}
		}

		a.body = bytes.NewReader(data)
		a.header = http.Header{"Content-Type": {contentTypeJSON}}
	}

	return u.c.do(ctx, op, a)
}

func cleanPathValue(value string, pattern *regexp.Regexp) error {
	if value == "" || len(value) > maxPathValueBytes || !pattern.MatchString(value) {
		return grants.ErrInvalidRequest
	}

	// "." and ".." are refused by the path builder; refuse them here with the others.
	if value == "." || value == ".." {
		return grants.ErrInvalidRequest
	}

	return nil
}

// Deployment returns one deployment of an application.
func (u *UserClient) Deployment(ctx context.Context, org, app, deploymentID string) (DeploymentDetail, error) {
	if err := cleanPathValue(deploymentID, deploymentIDPattern); err != nil {
		return DeploymentDetail{}, err
	}

	var wire struct {
		UUID      string `json:"uuid"`
		State     string `json:"state"`
		Commit    string `json:"commit"`
		Date      int64  `json:"date"`
		Action    string `json:"action"`
		Cause     string `json:"cause"`
		Instances int    `json:"instances"`
	}

	params := appParams(org, app)
	params[paramDeployment] = deploymentID

	if err := u.get(ctx, opGetDeployment, params, nil, &wire); err != nil {
		return DeploymentDetail{}, err
	}

	return DeploymentDetail{
		Deployment: Deployment{ID: wire.UUID, State: wire.State, Commit: wire.Commit, Time: millis(wire.Date)},
		Action:     wire.Action, Cause: wire.Cause, Instances: wire.Instances,
	}, nil
}

// Vhosts lists the domains of an application.
func (u *UserClient) Vhosts(ctx context.Context, org, app string) ([]string, error) {
	var wire []struct {
		FQDN string `json:"fqdn"`
	}

	if err := u.get(ctx, opListVhosts, appParams(org, app), nil, &wire); err != nil {
		return nil, err
	}

	out := make([]string, 0, len(wire))
	for _, v := range wire {
		out = append(out, v.FQDN)
	}

	return out, nil
}

// Instances lists the instances of an application.
func (u *UserClient) Instances(ctx context.Context, org, app string) ([]Instance, error) {
	var wire []struct {
		ID           string `json:"id"`
		State        string `json:"state"`
		Commit       string `json:"commit"`
		DeployID     string `json:"deployId"`
		DeployNumber int    `json:"deployNumber"`
		Number       int    `json:"instanceNumber"`
		CreationDate int64  `json:"creationDate"`
		DisplayName  string `json:"displayName"`
		Flavor       *struct {
			Name string `json:"name"`
		} `json:"flavor"`
	}

	if err := u.get(ctx, opListInstances, appParams(org, app), nil, &wire); err != nil {
		return nil, err
	}

	out := make([]Instance, 0, len(wire))

	for _, w := range wire {
		i := Instance{
			ID: w.ID, State: w.State, Commit: w.Commit, DeployID: w.DeployID, DeployNum: w.DeployNumber,
			Number: w.Number, CreatedAt: millis(w.CreationDate), DisplayName: w.DisplayName,
		}

		if w.Flavor != nil {
			i.Flavor = w.Flavor.Name
		}

		out = append(out, i)
	}

	return out, nil
}

// ExposedEnv returns the environment an application exposes to the applications
// that depend on it, with raw values. Callers must mask secrets before anything
// reaches an assistant or a log. Clever Cloud answers a name-to-value object; a
// list of name and value pairs is accepted too.
func (u *UserClient) ExposedEnv(ctx context.Context, org, app string) (EnvSet, error) {
	var raw json.RawMessage

	if err := u.get(ctx, opExposedEnv, appParams(org, app), nil, &raw); err != nil {
		return nil, err
	}

	var object map[string]string
	if err := json.Unmarshal(raw, &object); err == nil {
		out := make(EnvSet, 0, len(object))

		for _, name := range slices.Sorted(maps.Keys(object)) {
			out = append(out, EnvVar{Name: name, Value: object[name]})
		}

		return out, nil
	}

	var pairs []envWire
	if err := json.Unmarshal(raw, &pairs); err != nil {
		return nil, &Error{Kind: KindMalformed}
	}

	return envSet(pairs), nil
}

// TCPRedirections lists the TCP port redirections of an application.
func (u *UserClient) TCPRedirections(ctx context.Context, org, app string) ([]Redirection, error) {
	return u.redirections(ctx, opListTCPRedirs, org, app)
}

// UDPRedirections lists the UDP port redirections of an application.
func (u *UserClient) UDPRedirections(ctx context.Context, org, app string) ([]Redirection, error) {
	return u.redirections(ctx, opListUDPRedirs, org, app)
}

func (u *UserClient) redirections(ctx context.Context, op Op, org, app string) ([]Redirection, error) {
	var wire []struct {
		Namespace string `json:"namespace"`
		Port      int    `json:"port"`
	}

	if err := u.get(ctx, op, appParams(org, app), nil, &wire); err != nil {
		return nil, err
	}

	out := make([]Redirection, 0, len(wire))
	for _, r := range wire {
		out = append(out, Redirection(r))
	}

	return out, nil
}

// AddonProviders lists the add-on catalog (public: it names no organisation).
func (u *UserClient) AddonProviders(ctx context.Context) ([]AddonProvider, error) {
	var wire []struct {
		ID        string   `json:"id"`
		Name      string   `json:"name"`
		ShortDesc string   `json:"shortDesc"`
		Status    string   `json:"status"`
		Regions   []string `json:"regions"`
		Plans     []struct {
			ID    string  `json:"id"`
			Name  string  `json:"name"`
			Price float64 `json:"price"`
		} `json:"plans"`
	}

	if err := u.get(ctx, opListAddonProviders, nil, nil, &wire); err != nil {
		return nil, err
	}

	out := make([]AddonProvider, 0, len(wire))

	for _, w := range wire {
		p := AddonProvider{ID: w.ID, Name: w.Name, Description: w.ShortDesc, Status: w.Status, Regions: w.Regions}
		for _, pl := range w.Plans {
			p.Plans = append(p.Plans, AddonPlan(pl))
		}

		out = append(out, p)
	}

	return out, nil
}

// Flavors lists the instance sizes of the catalog.
func (u *UserClient) Flavors(ctx context.Context) ([]Flavor, error) {
	var wire []struct {
		Name      string          `json:"name"`
		CPUs      json.RawMessage `json:"cpus"`
		Mem       int             `json:"mem"`
		Disk      int             `json:"disk"`
		GPUs      int             `json:"gpus"`
		Price     float64         `json:"price"`
		Available bool            `json:"available"`
	}

	if err := u.get(ctx, opListFlavors, nil, nil, &wire); err != nil {
		return nil, err
	}

	out := make([]Flavor, 0, len(wire))

	for _, w := range wire {
		// cpus is a bare number; anything else leaves it zero rather than failing the list.
		var cpus float64

		if len(w.CPUs) > 0 {
			if err := json.Unmarshal(w.CPUs, &cpus); err != nil {
				cpus = 0

				// The catalog stays usable; the text of err could quote the answer, so it is not logged.
				u.c.log.DebugContext(ctx, "clever flavor cpus is not a number, left at zero")
			}
		}

		out = append(out, Flavor{Name: w.Name, CPUs: cpus, MemoryMB: w.Mem, DiskGB: w.Disk, GPUs: w.GPUs, Price: w.Price, Available: w.Available})
	}

	return out, nil
}

// Zones lists the deployment zones of the catalog.
func (u *UserClient) Zones(ctx context.Context) ([]Zone, error) {
	var wire []struct {
		ID       string   `json:"id"`
		Name     string   `json:"name"`
		Provider string   `json:"provider"`
		Tags     []string `json:"tags"`
	}

	if err := u.get(ctx, opListZones, nil, nil, &wire); err != nil {
		return nil, err
	}

	out := make([]Zone, 0, len(wire))
	for _, z := range wire {
		out = append(out, Zone(z))
	}

	return out, nil
}

// StopApplication undeploys an application: its instances stop, its code and
// settings stay. The request is never retried after a 5xx.
func (u *UserClient) StopApplication(ctx context.Context, org, app string) error {
	return u.write(ctx, opStopApplication, appParams(org, app), nil)
}

// CancelDeployment cancels a deployment in progress.
func (u *UserClient) CancelDeployment(ctx context.Context, org, app, deploymentID string) error {
	if err := cleanPathValue(deploymentID, deploymentIDPattern); err != nil {
		return err
	}

	params := appParams(org, app)
	params[paramDeployment] = deploymentID

	return u.write(ctx, opCancelDeployment, params, nil)
}

// UpdateApplication changes the scaling bounds of an application. The PUT route
// takes the application's settings, so the body is current (the settings read just
// before, see ApplicationSettings) with only the fields of upd replaced: every
// other setting goes back as it was read. A change with no field set, an instance
// count below one, a minimum above the maximum (also once merged with the current
// bounds) or a flavor name of the wrong shape is refused before any request. The
// read and the PUT are two requests: a change made elsewhere in between is
// overwritten.
func (u *UserClient) UpdateApplication(ctx context.Context, org, app string, current ApplicationSettings, upd ApplicationUpdate) error {
	if err := upd.validate(); err != nil {
		return err
	}

	// A caller the grant would refuse the write must not cost a request.
	if err := u.grant.Allows(grants.ClassWrite, grants.Ref{Org: org, Kind: grants.KindApp, ID: app}); err != nil {
		return err //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	// Without a read there is nothing to merge into: a zero value would send a
	// body with only the new limits, which is what this method exists to avoid.
	if current.current.Name == nil || current.current.MinInstances == nil || current.current.MaxInstances == nil {
		return grants.ErrInvalidRequest
	}

	// A copy: body shares its pointers with current, which the caller keeps.
	body := current.current
	minInstances, maxInstances := *body.MinInstances, *body.MaxInstances

	if upd.MinInstances != nil {
		minInstances = int32(*upd.MinInstances) //nolint:gosec // validate bounds it to maxInstanceCount, an int32.
	}

	if upd.MaxInstances != nil {
		maxInstances = int32(*upd.MaxInstances) //nolint:gosec // validate bounds it to maxInstanceCount, an int32.
	}

	if minInstances > maxInstances {
		return grants.ErrInvalidRequest
	}

	body.MinInstances, body.MaxInstances = &minInstances, &maxInstances

	if upd.MinFlavor != nil {
		body.MinFlavor = upd.MinFlavor
	}

	if upd.MaxFlavor != nil {
		body.MaxFlavor = upd.MaxFlavor
	}

	return u.write(ctx, opUpdateApplication, appParams(org, app), body)
}

func (upd ApplicationUpdate) validate() error {
	if upd.MinInstances == nil && upd.MaxInstances == nil && upd.MinFlavor == nil && upd.MaxFlavor == nil {
		return grants.ErrInvalidRequest
	}

	if err := upd.validateInstances(); err != nil {
		return err
	}

	for _, f := range []*string{upd.MinFlavor, upd.MaxFlavor} {
		if f != nil && !flavorPattern.MatchString(*f) {
			return grants.ErrInvalidRequest
		}
	}

	return nil
}

func (upd ApplicationUpdate) validateInstances() error {
	for _, n := range []*int{upd.MinInstances, upd.MaxInstances} {
		if n != nil && (*n < minInstancesFloor || *n > maxInstanceCount) {
			return grants.ErrInvalidRequest
		}
	}

	if upd.MinInstances != nil && upd.MaxInstances != nil && *upd.MinInstances > *upd.MaxInstances {
		return grants.ErrInvalidRequest
	}

	return nil
}

// PutVhost adds a domain to an application (an existing one is kept).
func (u *UserClient) PutVhost(ctx context.Context, org, app, domain string) error {
	return u.vhost(ctx, opPutVhost, org, app, domain)
}

// DeleteVhost removes a domain from an application.
func (u *UserClient) DeleteVhost(ctx context.Context, org, app, domain string) error {
	return u.vhost(ctx, opDeleteVhost, org, app, domain)
}

// domainShapeOK refuses what domainPattern's character set still lets through: a
// host with an empty label ("a..b", ".a", a leading slash) and a path segment that
// climbs or stays ("." or ".."). The tools validate hostnames more strictly; this
// is the client's own check, so no caller can build a route from a crafted domain.
func domainShapeOK(domain string) bool {
	host, path, _ := strings.Cut(domain, "/")

	for label := range strings.SplitSeq(host, ".") {
		if label == "" {
			return false
		}
	}

	for segment := range strings.SplitSeq(path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}

	return true
}

func (u *UserClient) vhost(ctx context.Context, op Op, org, app, domain string) error {
	if err := cleanPathValue(domain, domainPattern); err != nil || !domainShapeOK(domain) {
		return grants.ErrInvalidRequest
	}

	params := appParams(org, app)
	params[paramDomain] = domain

	return u.write(ctx, op, params, nil)
}

// PutEnvVar sets one environment variable of an application. v.Value is a raw
// secret: it only goes into the request body, never into an error or a log. The
// name must be a valid variable name and the value at most maxEnvValueBytes.
func (u *UserClient) PutEnvVar(ctx context.Context, org, app string, v EnvVar) error {
	if err := cleanPathValue(v.Name, envNamePattern); err != nil || len(v.Value) > maxEnvValueBytes {
		return grants.ErrInvalidRequest
	}

	params := appParams(org, app)
	params[paramEnvName] = v.Name

	return u.write(ctx, opPutEnvVar, params, envValueBody{Value: v.Value})
}

// DeleteEnvVar removes one environment variable of an application.
func (u *UserClient) DeleteEnvVar(ctx context.Context, org, app, name string) error {
	if err := cleanPathValue(name, envNamePattern); err != nil {
		return err
	}

	params := appParams(org, app)
	params[paramEnvName] = name

	return u.write(ctx, opDeleteEnvVar, params, nil)
}
