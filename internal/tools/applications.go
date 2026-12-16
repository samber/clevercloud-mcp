package tools

import (
	"context"
	"regexp"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolListApplications = "list_applications"
	toolGetApplication   = "get_application"

	// recentDeploymentsConcise and recentDeploymentsDetailed bound the
	// deployments get_application shows: the last few answer "did the last
	// deploy work", and list_deployments gives more.
	recentDeploymentsConcise  = 3
	recentDeploymentsDetailed = 10
)

// orgArg is the organisation argument of every tool below the organisation.
type orgArg struct {
	OrganisationID string `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
}

// appArg adds the application argument.
type appArg struct {
	orgArg
	ApplicationID string `json:"application_id" jsonschema:"application id from list_applications"`
}

// idPattern is the shape of every Clever Cloud id (orga_..., app_...,
// addon_..., user_..., provider ids): checked at the tool boundary, so a huge
// or odd value never reaches a signed URL. 128 characters is several times the
// longest real id.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// validID reports whether id has the shape of a Clever Cloud id.
func validID(id string) bool { return idPattern.MatchString(id) }

// valid refuses an empty or malformed id without echoing it.
func (a orgArg) valid() error {
	if !validID(a.OrganisationID) {
		return badInput()
	}

	return nil
}

func (a appArg) valid() error {
	if err := a.orgArg.valid(); err != nil {
		return err
	}

	if !validID(a.ApplicationID) {
		return badInput()
	}

	return nil
}

type listApplicationsInput struct {
	orgArg
	formatArg
}

// applicationItem is one application of a list.
type applicationItem struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state" jsonschema:"for example SHOULD_BE_UP or SHOULD_BE_DOWN: what Clever Cloud should run"`
	// The fields below are set in the detailed form only.
	Zone    string `json:"zone,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Variant string `json:"variant,omitempty" jsonschema:"runtime family, for example node or python"`
}

type applicationsOutput struct {
	OrganisationID string            `json:"organisation_id"`
	Applications   []applicationItem `json:"applications"`
	Count          int               `json:"count"`
	Truncated      bool              `json:"truncated" jsonschema:"true when only the first applications are listed"`
}

func (o applicationsOutput) resultCount() int { return o.Count }

type getApplicationInput struct {
	appArg
	formatArg
}

type instancesInfo struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// deploymentItem is one deployment.
type deploymentItem struct {
	ID     string `json:"id"`
	State  string `json:"state" jsonschema:"for example OK, WIP or FAIL"`
	Commit string `json:"commit" jsonschema:"commit id; shortened in the concise form"`
	Time   string `json:"time,omitempty" jsonschema:"start time, RFC 3339 UTC"`
}

type applicationOutput struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	State     string        `json:"state"`
	Variant   string        `json:"variant,omitempty"`
	Instances instancesInfo `json:"instances"`
	Domains   []string      `json:"domains"`
	// LastDeploy is the time of the last deployment, empty when none.
	LastDeploy  string           `json:"last_deploy,omitempty" jsonschema:"time of the last deployment, RFC 3339 UTC"`
	Deployments []deploymentItem `json:"deployments" jsonschema:"the most recent deployments, newest first"`
	// The fields below are set in the detailed form only.
	Zone     string `json:"zone,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Commit   string `json:"commit,omitempty" jsonschema:"commit of the last deployment"`
	Version  string `json:"version,omitempty" jsonschema:"runtime version"`
	Archived *bool  `json:"archived,omitempty"`
}

func (o applicationOutput) resultCount() int { return 1 }

// formatTime renders t in RFC 3339 UTC, empty for the zero time.
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}

	return t.UTC().Format(time.RFC3339)
}

func deploymentItems(in []clever.Deployment, detailed bool) []deploymentItem {
	out := make([]deploymentItem, 0, len(in))

	for _, d := range in {
		commit := shortCommit(d.Commit)
		if detailed {
			commit = clean(d.Commit)
		}

		out = append(out, deploymentItem{ID: clean(d.ID), State: clean(d.State), Commit: commit, Time: formatTime(d.Time)})
	}

	return out
}

func registerApplications(s *Server) {
	register(s, Spec{
		Name:  toolListApplications,
		Title: "List applications",
		Description: "Lists the applications of one organisation that this connection can access, with their state. " +
			"Use it to find an application id or to see what an organisation runs. " +
			"Take organisation_id from list_organisations. Call get_application for one application's details.",
		Access: Read,
		Class:  grants.ClassRead,
	}, func(ctx context.Context, c *clever.UserClient, in listApplicationsInput) (applicationsOutput, error) {
		detailed, err := in.detailed()
		if err != nil {
			return applicationsOutput{}, err
		}

		if err := in.valid(); err != nil {
			return applicationsOutput{}, err
		}

		apps, err := c.Applications(ctx, in.OrganisationID)
		if err != nil {
			return applicationsOutput{}, err
		}

		apps, truncated := listTrim(apps)
		items := make([]applicationItem, 0, len(apps))

		for _, a := range apps {
			item := applicationItem{ID: clean(a.ID), Name: clean(a.Name), State: clean(a.State)}
			if detailed {
				item.Zone, item.Branch, item.Variant = clean(a.Zone), clean(a.Branch), clean(a.VariantSlug)
			}

			items = append(items, item)
		}

		return applicationsOutput{OrganisationID: clean(in.OrganisationID), Applications: items, Count: len(items), Truncated: truncated}, nil
	})

	register(s, Spec{
		Name:  toolGetApplication,
		Title: "Get an application",
		Description: "Shows one application: its state, runtime, instance count, domains, last deployment and the most recent deployments. " +
			"Use it for the details of one application and \"what is deployed\"; for \"is my app running or healthy\" call get_application_status first. " +
			"Take organisation_id from list_organisations and application_id from list_applications. " +
			"Call list_deployments for a longer deployment history and list_env for its variables.",
		Access: Read,
		Class:  grants.ClassRead,
	}, getApplication)
}

func getApplication(ctx context.Context, c *clever.UserClient, in getApplicationInput) (applicationOutput, error) {
	detailed, err := in.detailed()
	if err != nil {
		return applicationOutput{}, err
	}

	if err := in.valid(); err != nil {
		return applicationOutput{}, err
	}

	// Two upstream calls: the application, then its deployments.
	if err := chargeExtra(ctx, 1); err != nil {
		return applicationOutput{}, err
	}

	app, err := c.Application(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		return applicationOutput{}, err
	}

	deployments, err := c.Deployments(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		return applicationOutput{}, err
	}

	recent := recentDeploymentsConcise
	if detailed {
		recent = recentDeploymentsDetailed
	}

	if len(deployments) > recent {
		deployments = deployments[:recent]
	}

	out := applicationOutput{
		ID:          clean(app.ID),
		Name:        clean(app.Name),
		State:       clean(app.State),
		Variant:     clean(app.VariantSlug),
		Instances:   instancesInfo{Min: app.MinInstances, Max: app.MaxInstances},
		Domains:     nonNil(cleanAll(app.Domains)),
		LastDeploy:  formatTime(app.LastDeploy),
		Deployments: deploymentItems(deployments, detailed),
	}

	if detailed {
		archived := app.Archived
		out.Zone, out.Branch, out.Commit, out.Version = clean(app.Zone), clean(app.Branch), clean(app.CommitID), clean(app.Version)
		out.Archived = &archived
	}

	return out, nil
}
