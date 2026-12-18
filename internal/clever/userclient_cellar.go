package clever

import (
	"context"
	"slices"

	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// opCellarAccess is the gate of a Cellar call: the add-on environment route
// checked as an S3 class instead of as a secret read. It is not an operation of
// its own, so it is not in Operations and is never sent: CellarCredentials hands
// it to the wall alone, then reads the environment through addon_env.
var opCellarAccess = Op{
	Name: "cellar_access", Method: opAddonEnv.Method, PathTemplate: opAddonEnv.PathTemplate,
	OrgParam: orgParamV2, ResourceParam: paramAddon, ResourceKind: grants.KindAddon,
}

// CellarCredentials returns the endpoint and the access key of one Cellar
// add-on, read from the add-on's environment at this very call: nothing is
// cached, so a key the owner rotated or removed stops working at once.
//
// The grant is checked first, as class (grants.ClassS3List, ClassS3Get or
// ClassS3Write) on the add-on, with the wall's own id binding: a provider id is
// resolved to the public id and the public id is what is checked. The
// environment is then read as the secret-class call it is, which the wall also
// checks. A refusal is returned as the grants error, before any request.
//
// The add-on id may be a public or a provider id. The result is for the caller's
// one call: it holds the secret, prints as [redacted] and must never be stored,
// logged or returned.
func (u *UserClient) CellarCredentials(ctx context.Context, org, addonID string, class grants.Class) (cellar.Credentials, error) {
	if !slices.Contains([]grants.Class{grants.ClassS3List, grants.ClassS3Get, grants.ClassS3Write}, class) {
		return cellar.Credentials{}, grants.ErrInvalidRequest
	}

	gate := opCellarAccess
	gate.Class = class

	checked, err := u.c.wall(ctx, gate, u.args(addonParams(org, addonID), nil))
	if err != nil {
		class := wallClass(err)
		u.c.observer.WallRefused(class)
		u.c.log.DebugContext(ctx, "cellar call refused", "class", class)

		return cellar.Credentials{}, err //nolint:wrapcheck // callers match the grants errors with errors.Is.
	}

	env, err := u.AddonEnv(ctx, org, checked.params[paramAddon])
	if err != nil {
		return cellar.Credentials{}, err
	}

	creds, err := credentialsOf(env)
	if err != nil {
		return cellar.Credentials{}, err
	}

	return creds, nil
}

// credentialsOf picks the Cellar variables out of an add-on environment. An
// environment without the three is not a Cellar add-on's.
func credentialsOf(env EnvSet) (cellar.Credentials, error) {
	var host, keyID, secret string

	for _, v := range env {
		switch v.Name {
		case cellar.EnvHost:
			host = v.Value
		case cellar.EnvKeyID:
			keyID = v.Value
		case cellar.EnvKeySecret:
			secret = v.Value
		}
	}

	if host == "" || keyID == "" || secret == "" {
		return cellar.Credentials{}, cellar.ErrNotCellar
	}

	return cellar.NewCredentials(host, keyID, secret) //nolint:wrapcheck // callers match the cellar errors with errors.Is.
}
