package tools

import (
	"context"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolListScalers   = "list_scalers"
	toolListSSHAccess = "list_ssh_access"
)

type listScalersInput struct {
	appArg
}

type scalersOutput struct {
	ApplicationID string      `json:"application_id"`
	Name          string      `json:"name"`
	Instances     instancesIn `json:"instances" jsonschema:"configured minimum and maximum number of instances"`
	Flavor        flavorRange `json:"flavor" jsonschema:"configured smallest and largest instance size"`
	// BuildFlavor is empty when the build runs on the run instance.
	BuildFlavor   string `json:"build_flavor,omitempty" jsonschema:"size of the dedicated build instance"`
	SeparateBuild bool   `json:"separate_build" jsonschema:"true when the build runs on its own instance"`
	Autoscaling   bool   `json:"autoscaling" jsonschema:"true when the application may scale: its maximum instances or size is above its minimum"`
}

// instancesIn holds the configured instance bounds.
type instancesIn struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

func (o scalersOutput) resultCount() int { return 1 }

type listSSHAccessInput struct {
	appArg
}

type sshAccessOutput struct {
	ApplicationID string `json:"application_id"`
	DeployType    string `json:"deployment_type,omitempty" jsonschema:"how code is pushed, for example GIT or FTP"`
	GitURL        string `json:"git_url,omitempty" jsonschema:"the git remote to push to; credentials are never shown"`
	HTTPURL       string `json:"http_url,omitempty" jsonschema:"the HTTP form of the git remote, when there is one"`
	Branch        string `json:"branch,omitempty" jsonschema:"branch the application deploys"`
	Note          string `json:"note"`
}

func (o sshAccessOutput) resultCount() int { return 1 }

const (
	// sshNoRemoteNote says why no remote is shown: the application model gave none.
	sshNoRemoteNote = "Clever Cloud reports no git remote for this application, so none is shown. No SSH keys are read or shown by this server."
	// sshRemoteNote ends every answer that has a remote.
	sshRemoteNote = "Pushing the application's branch to this remote deploys it. No SSH keys are read or shown by this server."
)

func registerSettings(s *Server) {
	register(s, Spec{
		Name:  toolListScalers,
		Title: "List scaling settings",
		Description: "Shows the scaling settings of one application: minimum and maximum number of instances, smallest and largest instance size, build instance size and whether it can scale automatically. " +
			"Use it for \"how far can my app scale\" or \"what size is it\". It is the configured limits, not what runs now (list_instances). " +
			"Take organisation_id from list_organisations and application_id from list_applications.",
		Access: Read,
		Class:  grants.ClassRead,
	}, getScalers)

	register(s, Spec{
		Name:  toolListSSHAccess,
		Title: "Show how to deploy by git",
		Description: "Shows how to deploy one application by git: the git remote to push to, the deployment type and the branch the application deploys. " +
			"Use it for \"how do I push my code\". It never shows SSH keys or credentials. " +
			"Take organisation_id from list_organisations and application_id from list_applications. Call list_deployments to see what was deployed.",
		Access: Read,
		Class:  grants.ClassRead,
	}, getSSHAccess)
}

func getScalers(ctx context.Context, c *clever.UserClient, in listScalersInput) (scalersOutput, error) {
	if err := in.valid(); err != nil {
		return scalersOutput{}, err
	}

	app, err := c.ApplicationSettings(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		return scalersOutput{}, err
	}

	sizeRange := app.MinFlavor != "" && app.MaxFlavor != "" && app.MinFlavor != app.MaxFlavor

	return scalersOutput{
		ApplicationID: clean(app.ID),
		Name:          clean(app.Name),
		Instances:     instancesIn{Min: app.MinInstances, Max: app.MaxInstances},
		Flavor:        flavorRange{Min: clean(app.MinFlavor), Max: clean(app.MaxFlavor)},
		BuildFlavor:   clean(app.BuildFlavor),
		SeparateBuild: app.SeparateBuild,
		Autoscaling:   app.MaxInstances > app.MinInstances || sizeRange,
	}, nil
}

func getSSHAccess(ctx context.Context, c *clever.UserClient, in listSSHAccessInput) (sshAccessOutput, error) {
	if err := in.valid(); err != nil {
		return sshAccessOutput{}, err
	}

	app, err := c.ApplicationSettings(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		return sshAccessOutput{}, err
	}

	out := sshAccessOutput{
		ApplicationID: clean(in.ApplicationID),
		DeployType:    clean(app.DeployType),
		GitURL:        clean(app.DeployURL),
		HTTPURL:       clean(app.DeployHTTPURL),
		Branch:        clean(app.Branch),
		Note:          sshRemoteNote,
	}

	// A remote is only told when Clever Cloud gave one: nothing is derived from the id.
	if out.GitURL == "" && out.HTTPURL == "" {
		out.Note = sshNoRemoteNote
	}

	return out, nil
}
