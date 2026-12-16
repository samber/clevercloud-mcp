package clever

import (
	"context"
	"net/url"
	"strings"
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
	var wire applicationWire

	if err := u.get(ctx, opGetApplication, appParams(org, app), nil, &wire); err != nil {
		return ApplicationSettings{}, err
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
	}, nil
}

// safePushURL removes credentials from a push address. An ssh address keeps its
// bare user (git@host is what makes the remote usable) unless it holds a
// password; any other scheme loses its userinfo, where a token often sits. Text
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

	return parsed.String()
}
