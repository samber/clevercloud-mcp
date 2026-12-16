package tools

import (
	"context"
	"fmt"
	"regexp"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolRollback = "rollback_applications"

	// One POST per item: the cap is the whole batch share, like redeploy.
	maxRollbackItems = maxBatchTokens

	// A git commit id is written in hex, abbreviated down to 7 characters (git's
	// own minimum) up to 64 (SHA-256).
	minCommitLen = 7
	maxCommitLen = 64

	exampleRollbackItem = `{"items":[{"organisation_id":"orga_...","application_id":"app_...","commit":"0123abc","use_cache":true}]}`
)

// commitPattern is a commit id in hex; the client checks the same shape.
var commitPattern = regexp.MustCompile(fmt.Sprintf(`^[0-9a-fA-F]{%d,%d}$`, minCommitLen, maxCommitLen))

// Item errors of a rollback, worded for what the assistant can do next.
const (
	msgRollbackNotFound = "not found: check application_id (list_applications); if it is right, the commit may not exist in the application's repository: take it from list_deployments"
	msgRollbackRefused  = "Clever Cloud refused to deploy that commit: check that it exists in the application's repository (list_deployments, get_deployment); retry or ask the user"
)

type rollbackItem struct {
	appItem

	Commit   string `json:"commit" jsonschema:"commit id to deploy, 7 to 64 hexadecimal characters; take it from list_deployments"`
	UseCache *bool  `json:"use_cache,omitempty" jsonschema:"false builds without the build cache (default true: use it)"`
}

type rollbackInput struct {
	Items []rollbackItem `json:"items" jsonschema:"the applications to redeploy at a given commit, at most 10; an application may appear once"`
}

var rollbackBatch = batchTool[rollbackItem]{
	verb: "rolled back",
	note: batchSummaryNote + "A rollback rebuilds the application at the given commit and replaces its instances; the new deployment shows in list_deployments. The application stays on that commit until its next deployment.",
	badInput: fmt.Sprintf(
		`invalid input: give %d to %d items, each with organisation_id, application_id and a commit of %d to %d hexadecimal characters taken from list_deployments, and optionally use_cache; example: %s`,
		minBatchItems, maxRollbackItems, minCommitLen, maxCommitLen, exampleRollbackItem),
	maxItems: maxRollbackItems,
	target:   func(it rollbackItem) (string, string) { return it.OrganisationID, it.ApplicationID },
	valid:    func(it rollbackItem) bool { return it.valid() && commitPattern.MatchString(it.Commit) },
	// One deployment per application per call: two commits for the same application
	// would race each other.
	key:   func(it rollbackItem) string { return it.key() },
	calls: oneCall[rollbackItem], shared: noSharedCalls[rollbackItem],
	hints: errorHints{notFound: msgRollbackNotFound, refused: msgRollbackRefused},
}

func registerRollback(s *Server) {
	register(s, Spec{
		Name:  toolRollback,
		Title: "Roll back applications to a commit",
		Description: "Redeploys applications at a given commit: each is rebuilt from that commit and its instances are replaced. Use it for \"go back to the version that worked\". " +
			"Take the commit from list_deployments and call get_deployment to confirm what that deployment was. Tell the user the exact commit and the application, and wait for their go-ahead before calling: it runs immediately and briefly interrupts the application. " +
			"It is not for deploying the current commit (call redeploy_applications) and not for a plain restart (call restart_applications). One result per item; the call is not atomic. " +
			"Take organisation_id from list_organisations and application_id from list_applications.",
		Access:    Destroy,
		Class:     grants.ClassWrite,
		TuneInput: tuneItems(toolRollback, minBatchItems, maxRollbackItems),
	}, s.rollbackApplications)
}

func (s *Server) rollbackApplications(ctx context.Context, c *clever.UserClient, in rollbackInput) (batchOutput[rollbackItem], error) {
	return runBatch(ctx, s.deps.clock, rollbackBatch, in.Items, func(ctx context.Context, _ int, it rollbackItem) (batchResult, error) {
		useCache := it.UseCache == nil || *it.UseCache

		id, err := c.RedeployCommit(ctx, it.OrganisationID, it.ApplicationID, it.Commit, useCache)
		if err != nil {
			return batchResult{}, err
		}

		return batchResult{DeploymentID: clean(id), Commit: clean(it.Commit)}, nil
	})
}
