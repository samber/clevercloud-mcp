package tools

import (
	"context"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const toolListInstances = "list_instances"

type listInstancesInput struct {
	appArg
	formatArg
}

type instanceItem struct {
	ID           string `json:"id"`
	State        string `json:"state" jsonschema:"for example UP, STARTING or STOPPING"`
	Flavor       string `json:"flavor,omitempty" jsonschema:"instance size, for example XS"`
	DeploymentID string `json:"deployment_id,omitempty" jsonschema:"deployment the instance runs; see list_deployments"`
	Commit       string `json:"commit,omitempty" jsonschema:"commit the instance runs; shortened in the concise form"`
	// The fields below are set in the detailed form only.
	Number  *int   `json:"number,omitempty" jsonschema:"instance number within the application"`
	Name    string `json:"name,omitempty" jsonschema:"display name; untrusted"`
	Created string `json:"created,omitempty" jsonschema:"creation time, RFC 3339 UTC"`
}

type instancesOutput struct {
	ApplicationID string         `json:"application_id"`
	Instances     []instanceItem `json:"instances"`
	Count         int            `json:"count"`
	Truncated     bool           `json:"truncated" jsonschema:"true when only the first instances are listed"`
}

func (o instancesOutput) resultCount() int { return o.Count }

func registerInstances(s *Server) {
	register(s, Spec{
		Name:  toolListInstances,
		Title: "List instances",
		Description: "Lists the running, starting and stopping instances (the virtual machines) of one application, with state, size, deployment and commit. " +
			"Use it for \"how many instances run right now\" or \"which commit is live\". It is not the scaling limits (list_scalers) and not the applications themselves (list_applications). " +
			"Take organisation_id from list_organisations and application_id from list_applications. An empty list means the application is stopped.",
		Access: Read,
		Class:  grants.ClassRead,
	}, func(ctx context.Context, c *clever.UserClient, in listInstancesInput) (instancesOutput, error) {
		detailed, err := in.detailed()
		if err != nil {
			return instancesOutput{}, err
		}

		if err := in.valid(); err != nil {
			return instancesOutput{}, err
		}

		list, err := c.Instances(ctx, in.OrganisationID, in.ApplicationID)
		if err != nil {
			return instancesOutput{}, err
		}

		return instancesOutput{ApplicationID: clean(in.ApplicationID)}.fill(list, detailed), nil
	})
}

// fill sets the items of o from list, at most maxListItems of them.
func (o instancesOutput) fill(list []clever.Instance, detailed bool) instancesOutput {
	list, o.Truncated = listTrim(list)
	o.Instances = make([]instanceItem, 0, len(list))

	for _, i := range list {
		commit := shortCommit(i.Commit)
		if detailed {
			commit = clean(i.Commit)
		}

		item := instanceItem{ID: clean(i.ID), State: clean(i.State), Flavor: clean(i.Flavor), DeploymentID: clean(i.DeployID), Commit: commit}
		if detailed {
			number := i.Number
			item.Number, item.Name, item.Created = &number, clean(i.DisplayName), formatTime(i.CreatedAt)
		}

		o.Instances = append(o.Instances, item)
	}

	o.Count = len(o.Instances)

	return o
}
