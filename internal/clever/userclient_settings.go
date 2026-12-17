package clever

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever/api"
)

// ApplicationSettings is one application with the scaling and deployment
// settings the plain detail leaves out. It never carries the environment.
type ApplicationSettings struct {
	ApplicationDetail

	MinFlavor     string // smallest instance size; empty when Clever Cloud names none.
	MaxFlavor     string // largest instance size; empty when Clever Cloud names none.
	BuildFlavor   string // size of the build instance; empty when the build is not separate.
	SeparateBuild bool
	DeployType    string // how code is pushed, for example GIT or FTP.
	DeployURL     string // push address without credentials; empty when none.
	DeployHTTPURL string // HTTP push address without credentials; empty when none.

	// current is every setting of the application that a PUT application accepts and
	// the read returns, as the request type carries them: UpdateApplication sends
	// it back with only the scaling fields changed. It never holds the environment.
	current api.WannabeApplication
}

// applicationWritable is the part of the read answer that has a counterpart in the
// body of a PUT application. The environment is not part of it.
type applicationWritable struct {
	Name                      string      `json:"name"`
	Description               string      `json:"description"`
	Zone                      string      `json:"zone"`
	Branch                    *string     `json:"branch"`
	Archived                  bool        `json:"archived"`
	CancelOnPush              bool        `json:"cancelOnPush"`
	Favourite                 bool        `json:"favourite"`
	ForceHTTPS                string      `json:"forceHttps"`
	Homogeneous               bool        `json:"homogeneous"`
	StickySessions            bool        `json:"stickySessions"`
	SeparateBuild             bool        `json:"separateBuild"`
	RedeployOnLinkedEnvChange bool        `json:"redeployOnLinkedEnvChange"`
	BuildFlavor               *flavorWire `json:"buildFlavor"`
	Deployment                struct {
		Shutdownable bool `json:"shutdownable"`
	} `json:"deployment"`
	Instance struct {
		Lifetime     string      `json:"lifetime"`
		MinInstances int32       `json:"minInstances"`
		MaxInstances int32       `json:"maxInstances"`
		MinFlavor    *flavorWire `json:"minFlavor"`
		MaxFlavor    *flavorWire `json:"maxFlavor"`
	} `json:"instance"`
}

// request is the PUT body that leaves the application as it is. A field the read
// does not return stays out of it (absent): the runtime (type, variant, version),
// the deployment method, the linked repository, the appliance and the tags. A text
// the read leaves empty stays out too, rather than being sent as an empty value.
func (w applicationWritable) request() api.WannabeApplication {
	req := api.WannabeApplication{
		Name:                      &w.Name,
		Description:               &w.Description,
		Branch:                    w.Branch,
		Archived:                  &w.Archived,
		CancelOnPush:              &w.CancelOnPush,
		Favourite:                 &w.Favourite,
		Homogeneous:               &w.Homogeneous,
		StickySessions:            &w.StickySessions,
		SeparateBuild:             &w.SeparateBuild,
		RedeployOnLinkedEnvChange: &w.RedeployOnLinkedEnvChange,
		Shutdownable:              &w.Deployment.Shutdownable,
		MinInstances:              &w.Instance.MinInstances,
		MaxInstances:              &w.Instance.MaxInstances,
	}

	setIfNotEmpty(&req.ForceHttps, w.ForceHTTPS)
	setIfNotEmpty(&req.Zone, w.Zone)
	setIfNotEmpty(&req.BuildFlavor, w.BuildFlavor.value())
	setIfNotEmpty(&req.MinFlavor, w.Instance.MinFlavor.value())
	setIfNotEmpty(&req.MaxFlavor, w.Instance.MaxFlavor.value())

	if w.Instance.Lifetime != "" {
		lifetime := api.InstanceLifetime(w.Instance.Lifetime)
		req.InstanceLifetime = &lifetime
	}

	return req
}

func setIfNotEmpty(dst **string, value string) {
	if value != "" {
		*dst = &value
	}
}

// flavorWire is a flavor reference inside an application; the name is nullable.
type flavorWire struct {
	Name *string `json:"name"`
}

func (f *flavorWire) value() string {
	if f == nil || f.Name == nil {
		return ""
	}

	return *f.Name
}

// ApplicationSettings returns one application with its scaling and deployment
// settings, in one request. The push addresses never carry credentials: the
// address of a linked third-party repository can hold a token.
func (u *UserClient) ApplicationSettings(ctx context.Context, org, app string) (ApplicationSettings, error) {
	var (
		raw      json.RawMessage
		wire     applicationWire
		writable applicationWritable
	)

	if err := u.get(ctx, opGetApplication, appParams(org, app), nil, &raw); err != nil {
		return ApplicationSettings{}, err
	}

	// The answer holds the environment values: both views decode only their own
	// fields, and neither keeps the rest.
	if json.Unmarshal(raw, &wire) != nil || json.Unmarshal(raw, &writable) != nil {
		return ApplicationSettings{}, &Error{Kind: KindMalformed}
	}

	return ApplicationSettings{
		ApplicationDetail: wire.detail(),
		MinFlavor:         wire.Instance.MinFlavor.value(),
		MaxFlavor:         wire.Instance.MaxFlavor.value(),
		BuildFlavor:       wire.BuildFlavor.value(),
		SeparateBuild:     wire.SeparateBuild,
		DeployType:        wire.Deployment.Type,
		DeployURL:         safePushURL(wire.Deployment.URL),
		DeployHTTPURL:     safePushURL(wire.Deployment.HTTPURL),
		current:           writable.request(),
	}, nil
}

// safePushURL removes credentials from a push address. An ssh address keeps its
// bare user (git@host is what makes the remote usable) unless it holds a
// password; any other scheme loses its userinfo, where a token often sits. The query
// string and the fragment go too. Text
// that does not parse as a URL with a scheme is dropped rather than shown.
func safePushURL(raw string) string {
	if raw == "" {
		return ""
	}

	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" {
		return ""
	}

	if parsed.User != nil {
		_, hasPassword := parsed.User.Password()
		if hasPassword || !strings.Contains(parsed.Scheme, "ssh") {
			parsed.User = nil
		}
	}

	// A token can ride in the query string or the fragment as well.
	parsed.RawQuery, parsed.ForceQuery, parsed.Fragment, parsed.RawFragment = "", false, "", ""

	return parsed.String()
}
