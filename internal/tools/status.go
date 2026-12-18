package tools

import (
	"context"
	"log/slog"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolGetApplicationStatus = "get_application_status"

	// statusExtraCalls is what a status read costs beyond the pipeline's token:
	// the application, its deployments and its instances are three upstream
	// requests (the domains come with the application).
	statusExtraCalls = 2

	// instanceStateUp and instanceStateStarting are the instance states counted
	// as running and starting; any other state is counted as other.
	instanceStateUp       = "UP"
	instanceStateStarting = "STARTING"
)

type getApplicationStatusInput struct {
	appArg
}

// instanceCounts is what runs against what is configured. The counts are
// nullable: they are absent when the instances could not be read.
type instanceCounts struct {
	Running  *int `json:"running,omitempty" jsonschema:"instances in state UP"`
	Starting *int `json:"starting,omitempty" jsonschema:"instances in state STARTING"`
	Other    *int `json:"other,omitempty" jsonschema:"instances in any other state, for example STOPPING"`
	Min      int  `json:"configured_min" jsonschema:"minimum number of instances the application is configured for"`
	Max      int  `json:"configured_max" jsonschema:"maximum number of instances the application may scale to"`
}

type flavorRange struct {
	Min string `json:"min,omitempty" jsonschema:"smallest instance size"`
	Max string `json:"max,omitempty" jsonschema:"largest instance size"`
}

// applicationStatusOutput answers "is my app healthy" in one call. A part that
// could not be read is left out and its error is told in the matching *_error
// field: the rest of the status is still true.
type applicationStatusOutput struct {
	ApplicationID    string          `json:"application_id"`
	Name             string          `json:"name"`
	State            string          `json:"state" jsonschema:"what Clever Cloud should run, for example SHOULD_BE_UP or SHOULD_BE_DOWN"`
	Flavor           flavorRange     `json:"flavor"`
	DomainsCount     int             `json:"domains_count"`
	Instances        instanceCounts  `json:"instances"`
	InstancesError   string          `json:"instances_error,omitempty" jsonschema:"why the running counts are missing"`
	LatestDeployment *deploymentItem `json:"latest_deployment,omitempty" jsonschema:"the newest deployment; absent when none or when it could not be read"`
	DeploymentError  string          `json:"deployment_error,omitempty" jsonschema:"why the latest deployment is missing"`
	Partial          bool            `json:"partial" jsonschema:"true when a part could not be read; see the *_error fields"`
}

func (o applicationStatusOutput) resultCount() int { return 1 }

func registerStatus(s *Server) {
	register(s, Spec{
		Name:  toolGetApplicationStatus,
		Title: "Get application status",
		Description: "Answers \"is my app healthy\" in one call: the application's state, its latest deployment, how many instances run against the configured minimum and maximum, the instance size range and the number of domains. " +
			"Prefer it over calling get_application, list_deployments and list_instances one after the other; for many applications of an organisation call health_report. " +
			"If one part cannot be read, the rest is still returned with an error text for that part. " +
			"Take organisation_id from list_organisations and application_id from list_applications. " +
			"Call list_deployments, list_instances or list_domains for the full lists.",
		Access: Read,
		Class:  grants.ClassRead,
	}, getApplicationStatus)
}

func getApplicationStatus(ctx context.Context, c *clever.UserClient, in getApplicationStatusInput) (applicationStatusOutput, error) {
	if err := in.valid(); err != nil {
		return applicationStatusOutput{}, err
	}

	// Three upstream calls, charged before the first: a status read must not be
	// a cheap way to fan out.
	if err := chargeExtra(ctx, statusExtraCalls); err != nil {
		return applicationStatusOutput{}, err
	}

	// The application read decides the whole call: an id Clever Cloud does not
	// know or a connection that may not read it has no status to show.
	app, err := c.ApplicationSettings(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		return applicationStatusOutput{}, err
	}

	out := applicationStatusOutput{
		ApplicationID: clean(app.ID),
		Name:          clean(app.Name),
		State:         clean(app.State),
		Flavor:        flavorRange{Min: clean(app.MinFlavor), Max: clean(app.MaxFlavor)},
		DomainsCount:  len(app.Domains),
		Instances:     instanceCounts{Min: app.MinInstances, Max: app.MaxInstances},
	}

	// The other parts fail alone: their text is the mapped, assistant-safe message.
	deployments, err := c.Deployments(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		recordItemFailure(ctx, err, slog.String(keyPart, partDeployments))

		out.DeploymentError, out.Partial = mapError(err, false).Error(), true
	} else if len(deployments) > 0 {
		out.LatestDeployment = &deploymentItems(deployments[:1], false)[0]
	}

	instances, err := c.Instances(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		recordItemFailure(ctx, err, slog.String(keyPart, partInstances))

		out.InstancesError, out.Partial = mapError(err, false).Error(), true
	} else {
		out.Instances = countInstances(instances, out.Instances)
	}

	return out, nil
}

// countInstances sets the running, starting and other counts of base.
func countInstances(list []clever.Instance, base instanceCounts) instanceCounts {
	var running, starting, other int

	for _, i := range list {
		switch strings.ToUpper(i.State) {
		case instanceStateUp:
			running++
		case instanceStateStarting:
			starting++
		default:
			other++
		}
	}

	base.Running, base.Starting, base.Other = &running, &starting, &other

	return base
}
