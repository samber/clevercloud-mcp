package tools

import (
	"context"
	"fmt"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Tools that change what an application runs: restart, stop, start and cancel a
// deployment. Each takes an items array and answers through runBatch.

const (
	toolRestart = "restart_applications"
	toolStop    = "stop_applications"
	toolStart   = "start_applications"
	toolCancel  = "cancel_deployments"

	// One request per item for restart, stop and cancel: the cap is the whole
	// batch share. start reads the application first, so an item costs two.
	maxRestartItems   = maxBatchTokens
	maxStopItems      = maxBatchTokens
	maxCancelItems    = maxBatchTokens
	startCallsPerItem = 2
	maxStartItems     = maxBatchTokens / startCallsPerItem

	// appStateStopped is the state Clever Cloud reports for an undeployed application.
	appStateStopped = appStateShouldBeDown

	// restartUseCache is what restart sends: the build cache is reused.
	restartUseCache = true

	exampleAppItem = `{"items":[{"organisation_id":"orga_...","application_id":"app_..."}]}`
)

// msgNotStopped answers a start of an application that is not stopped.
const msgNotStopped = "not started: this application is not stopped, so there is nothing to start; to restart a running application call restart_applications, to rebuild it call redeploy_applications"

// msgStateUnknown answers a start when Clever Cloud gave no usable state: starting
// an application whose state is unknown could restart a running one.
const msgStateUnknown = "not started: the application's state could not be read; check it with get_application and retry"

// msgCancelNotFound and msgCancelRefused word the two answers cancel_deployments
// gets for a deployment that cannot be cancelled.
const (
	msgCancelNotFound = "not found: check application_id (list_applications) and deployment_id (list_deployments); a deployment of another application, or one that no longer exists, cannot be cancelled"
	msgCancelRefused  = "Clever Cloud refused the cancel: the deployment has probably finished already; check its state with get_deployment"
)

func badAppItems(limit int) string {
	return fmt.Sprintf(
		`invalid input: give %d to %d items, each with a non-empty organisation_id and application_id from the list tools; example: %s`,
		minBatchItems, limit, exampleAppItem)
}

// appBatch builds the batchTool of the tools whose item is one application.
func appBatch(verb, note string, limit int, calls func(appItem) int, hints errorHints) batchTool[appItem] {
	return batchTool[appItem]{
		verb: verb, note: note, badInput: badAppItems(limit), maxItems: limit,
		target: appItem.target, valid: appItem.valid, key: appItem.key,
		calls: calls, shared: noSharedCalls[appItem], hints: hints,
	}
}

// ---------------------------------------------------------------- restart

type restartInput struct {
	Items []appItem `json:"items" jsonschema:"the running applications to restart now, at most 10; the same organisation may repeat"`
}

var restartBatch = appBatch("restarted",
	batchSummaryNote+"A restart rebuilds from the application's current commit with the build cache and replaces its instances; the new deployment shows in list_deployments.",
	maxRestartItems, oneCall[appItem], errorHints{})

func registerRestart(s *Server) {
	register(s, Spec{
		Name:  toolRestart,
		Title: "Restart applications",
		Description: "Restarts applications now: each one is deployed again from its current commit, REUSING the build cache (faster than a rebuild), and its instances are replaced. " +
			"Use it for \"restart\", \"reboot\", \"bounce\" or a plain \"deploy again\", for example to apply a changed variable. " +
			"For \"redeploy\", \"rebuild\", \"clean build\" or a build without the cache call redeploy_applications instead. " +
			"On a stopped application it starts it, so do not use it for that: call start_applications, which checks the state and warns about the cost. It runs immediately, with no preview, and briefly interrupts each application: " +
			"tell the user which applications you will restart and wait for their go-ahead before calling. One result per item; the call is not atomic. " +
			"Take organisation_id from list_organisations and application_id from list_applications. Use list_deployments afterwards to follow the new deployment.",
		Access:    Destroy,
		Class:     grants.ClassWrite,
		TuneInput: tuneItems(toolRestart, minBatchItems, maxRestartItems),
	}, s.restartApplications)
}

func (s *Server) restartApplications(ctx context.Context, c *clever.UserClient, in restartInput) (batchOutput[appItem], error) {
	return runBatch(ctx, s.deps.clock, restartBatch, in.Items, func(ctx context.Context, _ int, it appItem) (batchResult, error) {
		id, err := c.Redeploy(ctx, it.OrganisationID, it.ApplicationID, restartUseCache)
		if err != nil {
			return batchResult{}, err
		}

		return batchResult{DeploymentID: clean(id)}, nil
	})
}

// ------------------------------------------------------------------- stop

type stopInput struct {
	Items []appItem `json:"items" jsonschema:"the applications to stop now, at most 10; the same organisation may repeat"`
}

var stopBatch = appBatch("stopped",
	batchSummaryNote+"A stopped application serves nothing until start_applications runs; its code, settings, domains and variables stay.",
	maxStopItems, oneCall[appItem], errorHints{})

func registerStop(s *Server) {
	register(s, Spec{
		Name:  toolStop,
		Title: "Stop applications",
		Description: "Stops applications now: their instances are removed and they serve no request until started again with start_applications. Code, settings, domains and variables stay. " +
			"Use it for \"turn my app off\". It is not a deletion (no tool deletes an application) and not the cancel of a build in progress (use cancel_deployments). " +
			"It runs immediately: tell the user which applications you will stop, that they will go offline, and wait for their go-ahead before calling. One result per item; the call is not atomic. " +
			"Take organisation_id from list_organisations and application_id from list_applications. Check list_instances afterwards.",
		Access:    Destroy,
		Class:     grants.ClassWrite,
		TuneInput: tuneItems(toolStop, minBatchItems, maxStopItems),
	}, s.stopApplications)
}

func (s *Server) stopApplications(ctx context.Context, c *clever.UserClient, in stopInput) (batchOutput[appItem], error) {
	return runBatch(ctx, s.deps.clock, stopBatch, in.Items, writeOnly(func(ctx context.Context, it appItem) error {
		return c.StopApplication(ctx, it.OrganisationID, it.ApplicationID)
	}, func(appItem) batchResult { return batchResult{} }))
}

// ------------------------------------------------------------------ start

type startInput struct {
	Items []appItem `json:"items" jsonschema:"the stopped applications to start, at most 5; the same organisation may repeat"`
}

var startBatch = appBatch("started",
	batchSummaryNote+"Only stopped applications start; the others come back as errors naming restart_applications or redeploy_applications. The new deployment shows in list_deployments.",
	maxStartItems, func(appItem) int { return startCallsPerItem }, errorHints{})

func registerStart(s *Server) {
	register(s, Spec{
		Name:  toolStart,
		Title: "Start stopped applications",
		Description: "Starts applications that are stopped (state SHOULD_BE_DOWN, for example after stop_applications), from their current commit. " +
			"It reads each application first and refuses one that is not stopped: for a running application call restart_applications, to rebuild it call redeploy_applications. " +
			"Tell the user which applications you will start, since running instances cost money, and wait for their go-ahead. One result per item; the call is not atomic. " +
			"Take organisation_id from list_organisations and application_id from list_applications (its state shows there). Use list_deployments afterwards to follow the new deployment.",
		Access:    Write,
		Class:     grants.ClassWrite,
		TuneInput: tuneItems(toolStart, minBatchItems, maxStartItems),
	}, s.startApplications)
}

func (s *Server) startApplications(ctx context.Context, c *clever.UserClient, in startInput) (batchOutput[appItem], error) {
	return runBatch(ctx, s.deps.clock, startBatch, in.Items, func(ctx context.Context, _ int, it appItem) (batchResult, error) {
		app, err := c.Application(ctx, it.OrganisationID, it.ApplicationID)
		if err != nil {
			return batchResult{}, err
		}

		// Only the exact stopped state starts: any other value, an empty one
		// included, could be a running application, which a start would restart.
		switch app.State {
		case appStateStopped:
		case "":
			return batchResult{}, newToolError(msgStateUnknown)
		default:
			return batchResult{}, newToolError(msgNotStopped)
		}

		id, err := c.Redeploy(ctx, it.OrganisationID, it.ApplicationID, restartUseCache)
		if err != nil {
			return batchResult{}, err
		}

		return batchResult{DeploymentID: clean(id)}, nil
	})
}

// ----------------------------------------------------------------- cancel

type cancelItem struct {
	appItem

	DeploymentID string `json:"deployment_id" jsonschema:"deployment id from list_deployments, one in progress"`
}

type cancelInput struct {
	Items []cancelItem `json:"items" jsonschema:"the deployments to cancel, at most 10; the same application may repeat with other deployments"`
}

var cancelBatch = batchTool[cancelItem]{
	verb:     "cancelled",
	note:     batchSummaryNote + "Only a deployment still in progress can be cancelled; check the outcome with get_deployment.",
	maxItems: maxCancelItems,
	badInput: fmt.Sprintf(
		`invalid input: give %d to %d items, each with a non-empty organisation_id, application_id and deployment_id (from list_deployments); example: {"items":[{"organisation_id":"orga_...","application_id":"app_...","deployment_id":"deployment_..."}]}`,
		minBatchItems, maxCancelItems),
	target: func(it cancelItem) (string, string) { return it.OrganisationID, it.ApplicationID },
	valid:  func(it cancelItem) bool { return it.valid() && validID(it.DeploymentID) },
	key:    func(it cancelItem) string { return itemIDs(it.OrganisationID, it.ApplicationID, it.DeploymentID) },
	calls:  oneCall[cancelItem], shared: noSharedCalls[cancelItem],
	hints: errorHints{notFound: msgCancelNotFound, refused: msgCancelRefused},
}

func registerCancel(s *Server) {
	register(s, Spec{
		Name:  toolCancel,
		Title: "Cancel deployments",
		Description: "Cancels deployments that are still in progress (state WIP): the build or start stops and the previous version keeps running. " +
			"Use it for \"stop this deploy\" or \"abort the build\". It does not undo a deployment that finished (call redeploy_applications for that) and does not stop a running application (call stop_applications). " +
			"Tell the user which deployments you will cancel and wait for their go-ahead. One result per item; the call is not atomic. " +
			"Take organisation_id from list_organisations, application_id from list_applications and deployment_id from list_deployments (call it first to find the one in progress).",
		Access:    Destroy,
		Class:     grants.ClassWrite,
		TuneInput: tuneItems(toolCancel, minBatchItems, maxCancelItems),
	}, s.cancelDeployments)
}

func (s *Server) cancelDeployments(ctx context.Context, c *clever.UserClient, in cancelInput) (batchOutput[cancelItem], error) {
	return runBatch(ctx, s.deps.clock, cancelBatch, in.Items, writeOnly(func(ctx context.Context, it cancelItem) error {
		return c.CancelDeployment(ctx, it.OrganisationID, it.ApplicationID, it.DeploymentID)
	}, func(it cancelItem) batchResult { return batchResult{DeploymentID: clean(it.DeploymentID)} }))
}
