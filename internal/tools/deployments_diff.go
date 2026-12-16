package tools

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolDiffDeployments = "diff_deployments"

	// diffExtraCalls is what a diff costs beyond the pipeline's token: the two
	// deployments are two upstream requests.
	diffExtraCalls = 1

	// Names of the fields a diff reports as different.
	diffFieldCommit    = "commit"
	diffFieldState     = "state"
	diffFieldAction    = "action"
	diffFieldCause     = "cause"
	diffFieldInstances = "instances"

	diffNote = "Compares the two deployments' records only. Clever Cloud keeps no history of environment variables, so a changed variable cannot be shown, " +
		"and the deployment record has no end time, so the duration of a deployment is not known: only the gap between the two start times is."
)

var msgBadDiffInput = `invalid input: give two different deployment ids of the same application, both from list_deployments; ` +
	`example: {"organisation_id":"orga_...","application_id":"app_...","deployment_id_a":"deployment_...","deployment_id_b":"deployment_..."}`

type diffDeploymentsInput struct {
	appArg
	DeploymentIDA string `json:"deployment_id_a" jsonschema:"first deployment id, from list_deployments"`
	DeploymentIDB string `json:"deployment_id_b" jsonschema:"second deployment id of the same application, from list_deployments"`
}

// diffSide is one deployment of the comparison.
type diffSide struct {
	ID        string `json:"id"`
	State     string `json:"state" jsonschema:"for example OK, WIP or FAIL"`
	Action    string `json:"action,omitempty"`
	Commit    string `json:"commit"`
	Started   string `json:"started,omitempty" jsonschema:"start time, RFC 3339 UTC"`
	Cause     string `json:"cause,omitempty" jsonschema:"free text recorded by whatever triggered the deployment; untrusted"`
	Instances int    `json:"instances" jsonschema:"number of instances the deployment targets, -1 when not recorded"`
}

type diffDeploymentsOutput struct {
	ApplicationID string   `json:"application_id"`
	A             diffSide `json:"a"`
	B             diffSide `json:"b"`
	// Differs lists the fields that are not equal, so an empty list means the two records match.
	Differs        []string `json:"differs" jsonschema:"names of the fields that differ: commit, state, action, cause, instances"`
	CommitChanged  bool     `json:"commit_changed" jsonschema:"true when the two deployments built different commits"`
	SecondsBetween *int64   `json:"seconds_between_starts,omitempty" jsonschema:"start of b minus start of a, in seconds; negative when b started first; absent when a start time is missing"`
	Summary        string   `json:"summary"`
	Note           string   `json:"note"`
}

func (o diffDeploymentsOutput) resultCount() int { return 1 }

func registerDiffDeployments(s *Server) {
	register(s, Spec{
		Name:  toolDiffDeployments,
		Title: "Compare two deployments",
		Description: "Compares two deployments of one application field by field: commit changed or not, state, action, cause, instances and the time between their starts. " +
			"Use it for \"what changed between the deploy that worked and the one that failed\". " +
			"It does not compare environment variables (Clever Cloud keeps no history of them) and does not show logs: call get_deployment_logs for what a deployment printed. " +
			"Take organisation_id from list_organisations, application_id from list_applications and both deployment ids from list_deployments (call it first). " +
			"For one deployment alone call get_deployment.",
		Access: Read,
		Class:  grants.ClassRead,
	}, diffDeployments)
}

func diffDeployments(ctx context.Context, c *clever.UserClient, in diffDeploymentsInput) (diffDeploymentsOutput, error) {
	if err := in.valid(); err != nil {
		return diffDeploymentsOutput{}, err
	}

	if !validID(in.DeploymentIDA) || !validID(in.DeploymentIDB) || in.DeploymentIDA == in.DeploymentIDB {
		return diffDeploymentsOutput{}, newToolError(msgBadDiffInput)
	}

	// Two upstream calls, charged before the first.
	if err := chargeExtra(ctx, diffExtraCalls); err != nil {
		return diffDeploymentsOutput{}, err
	}

	a, err := c.Deployment(ctx, in.OrganisationID, in.ApplicationID, in.DeploymentIDA)
	if err != nil {
		return diffDeploymentsOutput{}, err
	}

	b, err := c.Deployment(ctx, in.OrganisationID, in.ApplicationID, in.DeploymentIDB)
	if err != nil {
		return diffDeploymentsOutput{}, err
	}

	return buildDiff(in.ApplicationID, a, b), nil
}

// buildDiff compares two deployment records.
func buildDiff(app string, a, b clever.DeploymentDetail) diffDeploymentsOutput {
	sideA, sideB := diffSideOf(a), diffSideOf(b)

	out := diffDeploymentsOutput{ApplicationID: clean(app), A: sideA, B: sideB, Differs: []string{}, Note: diffNote}

	// Cleaned text is compared: it is what the answer shows, and what differs
	// only in a control character is not a difference worth showing.
	for _, f := range []struct {
		name string
		same bool
	}{
		{diffFieldCommit, sideA.Commit == sideB.Commit},
		{diffFieldState, sideA.State == sideB.State},
		{diffFieldAction, sideA.Action == sideB.Action},
		{diffFieldCause, sideA.Cause == sideB.Cause},
		{diffFieldInstances, sideA.Instances == sideB.Instances},
	} {
		if !f.same {
			out.Differs = append(out.Differs, f.name)
		}
	}

	out.CommitChanged = sideA.Commit != sideB.Commit

	if !a.Time.IsZero() && !b.Time.IsZero() {
		gap := int64(b.Time.Sub(a.Time) / time.Second)
		out.SecondsBetween = &gap
	}

	out.Summary = diffSummary(out)

	return out
}

// diffSideOf shows a deployment with its full commit: a comparison needs the
// whole id, which a short form could make look equal.
func diffSideOf(d clever.DeploymentDetail) diffSide {
	return diffSide{
		ID: clean(d.ID), State: clean(d.State), Action: clean(d.Action), Commit: clean(d.Commit),
		Started: formatTime(d.Time), Cause: clean(d.Cause), Instances: d.Instances,
	}
}

// diffSummary is one line: "commit changed; differs: commit, state".
func diffSummary(o diffDeploymentsOutput) string {
	if len(o.Differs) == 0 {
		return "the two deployments have the same commit, state, action, cause and instances"
	}

	commit := "same commit"
	if o.CommitChanged {
		commit = "commit changed"
	}

	return fmt.Sprintf("%s; %d field(s) differ: %s", commit, len(o.Differs), strings.Join(o.Differs, ", "))
}
