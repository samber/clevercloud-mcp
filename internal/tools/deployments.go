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
			"Take organisation_id from list_organisations and application_id from list_applications. Call get_application for the application's current status.",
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
}
