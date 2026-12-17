package tools

import (
	"context"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolListDeployments = "list_deployments"

	// defaultDeployments is the number of deployments listed without a limit:
	// enough to see a pattern of failures, small enough for a context window.
	defaultDeployments = 10
	// maxDeployments caps limit: a longer history floods the model's context.
	maxDeployments = 100
)

type listDeploymentsInput struct {
	appArg
	Limit int `json:"limit,omitempty" jsonschema:"number of deployments to return, 1 to 100 (default 10)"`
	formatArg
}

type deploymentsOutput struct {
	ApplicationID string           `json:"application_id"`
	Deployments   []deploymentItem `json:"deployments" jsonschema:"newest first"`
	Count         int              `json:"count"`
	Truncated     bool             `json:"truncated" jsonschema:"true when older deployments exist beyond limit; raise limit to see more"`
}

func (o deploymentsOutput) resultCount() int { return o.Count }

func registerDeployments(s *Server) {
	register(s, Spec{
		Name:  toolListDeployments,
		Title: "List deployments",
		Description: "Lists the deployments of one application, newest first, with their state (OK, WIP, FAIL) and commit. " +
			"Use it for \"what is deployed\" or \"did the last deploy work\". " +
			"Take organisation_id from list_organisations and application_id from list_applications. Call get_application_status for the application's current health and get_deployment for one deployment's cause.",
		Access: Read,
		Class:  grants.ClassRead,
	}, func(ctx context.Context, c *clever.UserClient, in listDeploymentsInput) (deploymentsOutput, error) {
		detailed, err := in.detailed()
		if err != nil {
			return deploymentsOutput{}, err
		}

		if err := in.valid(); err != nil {
			return deploymentsOutput{}, err
		}

		limit := in.Limit
		if limit < 0 || limit > maxDeployments {
			return deploymentsOutput{}, badInput()
		}

		if limit == 0 {
			limit = defaultDeployments
		}

		deployments, err := c.Deployments(ctx, in.OrganisationID, in.ApplicationID)
		if err != nil {
			return deploymentsOutput{}, err
		}

		truncated := len(deployments) > limit
		if truncated {
			deployments = deployments[:limit]
		}

		items := deploymentItems(deployments, detailed)

		return deploymentsOutput{ApplicationID: clean(in.ApplicationID), Deployments: items, Count: len(items), Truncated: truncated}, nil
	})

	register(s, Spec{
		Name:  toolGetDeployment,
		Title: "Get a deployment",
		Description: "Shows one deployment of an application: its state (OK, WIP, FAIL), action, commit, start time and the cause recorded for it. " +
			"Use it to explain why one deployment ran or failed. " +
			"Take organisation_id from list_organisations, application_id from list_applications and deployment_id from list_deployments. " +
			"Call list_deployments first to find the deployment, get_deployment_logs for what it printed and diff_deployments to compare it with another.",
		Access: Read,
		Class:  grants.ClassRead,
	}, getDeployment)
}

const toolGetDeployment = "get_deployment"

type getDeploymentInput struct {
	appArg
	DeploymentID string `json:"deployment_id" jsonschema:"deployment id from list_deployments"`
	formatArg
}

// deploymentOutput is one deployment with what list_deployments leaves out.
type deploymentOutput struct {
	ApplicationID string `json:"application_id"`
	ID            string `json:"id"`
	State         string `json:"state" jsonschema:"for example OK, WIP or FAIL"`
	Action        string `json:"action,omitempty" jsonschema:"what the deployment does, for example DEPLOY, UNDEPLOY or CANCEL"`
	Commit        string `json:"commit" jsonschema:"commit id; shortened in the concise form"`
	Started       string `json:"started,omitempty" jsonschema:"start time, RFC 3339 UTC"`
	Cause         string `json:"cause,omitempty" jsonschema:"free text recorded by whatever triggered the deployment; untrusted"`
	Instances     int    `json:"instances" jsonschema:"number of instances the deployment targets, -1 when not recorded"`
}

func (o deploymentOutput) resultCount() int { return 1 }

func getDeployment(ctx context.Context, c *clever.UserClient, in getDeploymentInput) (deploymentOutput, error) {
	detailed, err := in.detailed()
	if err != nil {
		return deploymentOutput{}, err
	}

	if err := in.valid(); err != nil {
		return deploymentOutput{}, err
	}

	if !validID(in.DeploymentID) {
		return deploymentOutput{}, badInput()
	}

	d, err := c.Deployment(ctx, in.OrganisationID, in.ApplicationID, in.DeploymentID)
	if err != nil {
		return deploymentOutput{}, err
	}

	commit := shortCommit(d.Commit)
	if detailed {
		commit = clean(d.Commit)
	}

	return deploymentOutput{
		ApplicationID: clean(in.ApplicationID),
		ID:            clean(d.ID),
		State:         clean(d.State),
		Action:        clean(d.Action),
		Commit:        commit,
		Started:       formatTime(d.Time),
		Cause:         clean(d.Cause),
		Instances:     d.Instances,
	}, nil
}
