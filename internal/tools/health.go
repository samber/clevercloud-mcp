package tools

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolHealthReport = "health_report"

	minHealthApps = 1
	// maxHealthApps caps the applications one call checks. Each costs three
	// upstream requests (application, deployments, instances): ten are 30 of the
	// 120 reads per minute a user gets by default, and ten sequential checks fit
	// fanOutBudget when Clever Cloud answers normally. Larger organisations are
	// paged with the remaining ids.
	maxHealthApps = 10
	// healthCallsPerApp is the requests one application's check makes.
	healthCallsPerApp = 3
	// healthRecentDeployments is how many of the newest deployments are searched
	// for failures: enough to see a pattern, the same window get_application uses
	// in its detailed form.
	healthRecentDeployments = recentDeploymentsDetailed

	deploymentStateFail  = "FAIL"
	appStateShouldBeDown = "SHOULD_BE_DOWN"

	// Problem texts, shown as they are.
	problemNoRunning     = "no instance is running"
	problemBelowMinimum  = "fewer instances run than the configured minimum"
	problemLatestFailed  = "the latest deployment failed"
	problemRecentFailure = "failed deployments among the most recent ones"

	healthNote = "One entry per application, read one after the other; the call is not atomic. Only resources are reported. An application with state SHOULD_BE_DOWN has no running instance on purpose."
)

var msgBadHealthInput = fmt.Sprintf(
	`invalid input: give an organisation_id from list_organisations and, optionally, up to %d different application_ids of that organisation (the remaining ids of an earlier answer); `+
		`example: {"organisation_id":"orga_...","application_ids":["app_..."]}`, maxHealthApps)

type healthReportInput struct {
	orgArg
	ApplicationIDs []string `json:"application_ids,omitempty" jsonschema:"applications to check, at most 10; omit to check the organisation's applications this connection may access"`
}

// healthItem is the health of one application.
type healthItem struct {
	Index         int    `json:"index" jsonschema:"position in this answer, starting at 0"`
	Status        string `json:"status" jsonschema:"ok or error"`
	ApplicationID string `json:"application_id"`
	Name          string `json:"name,omitempty"`
	State         string `json:"state,omitempty" jsonschema:"what Clever Cloud should run, for example SHOULD_BE_UP or SHOULD_BE_DOWN"`
	// The fields below are absent when their part could not be read.
	LatestDeployment *deploymentItem `json:"latest_deployment,omitempty"`
	RecentFailed     *int            `json:"recent_failed_deployments,omitempty" jsonschema:"deployments in FAIL state among the newest 10"`
	Running          *int            `json:"running_instances,omitempty"`
	Starting         *int            `json:"starting_instances,omitempty"`
	MinInstances     int             `json:"configured_min_instances"`
	MaxInstances     int             `json:"configured_max_instances"`
	Problems         []string        `json:"problems" jsonschema:"what looks wrong; empty when nothing does"`
	DeploymentError  string          `json:"deployment_error,omitempty"`
	InstancesError   string          `json:"instances_error,omitempty"`
	Error            string          `json:"error,omitempty" jsonschema:"why the application could not be read, when status is error"`
}

type healthReportOutput struct {
	OrganisationID string       `json:"organisation_id"`
	Applications   []healthItem `json:"applications"`
	Checked        int          `json:"checked" jsonschema:"applications checked, failed ones included"`
	WithProblems   int          `json:"with_problems"`
	Failed         int          `json:"failed" jsonschema:"applications that could not be read"`
	// NoRunning lists the applications read without any running instance.
	NoRunning      []string `json:"without_running_instances" jsonschema:"ids of applications with no running instance"`
	Remaining      []string `json:"remaining" jsonschema:"application ids not checked (over the cap of 10, or out of time); call again with them as application_ids"`
	RemainingTotal int      `json:"remaining_total"`
	Summary        string   `json:"summary"`
	Note           string   `json:"note"`
}

func (o healthReportOutput) resultCount() int { return o.Checked }

func tuneHealthInput(schema *jsonschema.Schema) {
	ids, ok := schema.Properties["application_ids"]
	if !ok {
		panic("tools: health_report input has no application_ids property")
	}

	minItems, maxItems := minHealthApps, maxHealthApps
	ids.MinItems, ids.MaxItems = &minItems, &maxItems
}

func registerHealth(s *Server) {
	register(s, Spec{
		Name:  toolHealthReport,
		Title: "Health report of an organisation",
		Description: "Checks many applications of one organisation at once: per application the state, the latest deployment, failed recent deployments and running instances against the configured minimum, " +
			"and lists the applications with no running instance. Use it for \"is anything broken in my organisation\" or \"which apps are down\". " +
			"For ONE application call get_application_status. It checks at most 10 applications per call; remaining lists the ones not checked, to pass back as application_ids. " +
			"A failed read of one application never hides the others. " +
			"Take organisation_id from list_organisations; application_ids, when you give them, from list_applications.",
		Access:    Read,
		Class:     grants.ClassRead,
		TuneInput: tuneHealthInput,
	}, s.healthReport)
}

// healthTargets returns the applications to check and the ids left for a later
// call, and whether the list was read from Clever Cloud (one request).
func healthTargets(ctx context.Context, c *clever.UserClient, in healthReportInput) (ids, remaining []string, listed bool, err error) {
	if in.ApplicationIDs != nil {
		return in.ApplicationIDs, nil, false, nil
	}

	// The pipeline's token pays this request.
	apps, err := c.Applications(ctx, in.OrganisationID)
	if err != nil {
		return nil, nil, true, err
	}

	for _, a := range apps {
		ids = append(ids, a.ID)
	}

	if len(ids) > maxHealthApps {
		ids, remaining = ids[:maxHealthApps], ids[maxHealthApps:]
	}

	return ids, remaining, true, nil
}

// checkHealthIDs validates the application ids a call names and refuses the
// whole call when any is outside the grant, before any request or charge. Without
// ids the list of the organisation is filtered by the grant instead.
func checkHealthIDs(ctx context.Context, in healthReportInput) error {
	if in.ApplicationIDs == nil {
		return nil
	}

	if n := len(in.ApplicationIDs); n < minHealthApps || n > maxHealthApps {
		return newToolError(msgBadHealthInput)
	}

	for i, id := range in.ApplicationIDs {
		if !validID(id) || slices.Contains(in.ApplicationIDs[:i], id) {
			return newToolError(msgBadHealthInput)
		}
	}

	targets := indexedTargets("application_ids entry", len(in.ApplicationIDs), func(i int) (string, string) {
		return in.OrganisationID, in.ApplicationIDs[i]
	})

	return checkGrant(ctx, grants.ClassRead, targets)
}

func (s *Server) healthReport(ctx context.Context, c *clever.UserClient, in healthReportInput) (healthReportOutput, error) {
	if err := in.valid(); err != nil {
		return healthReportOutput{}, err
	}

	if err := checkHealthIDs(ctx, in); err != nil {
		return healthReportOutput{}, err
	}

	ids, remaining, listed, err := healthTargets(ctx, c, in)
	if err != nil {
		return healthReportOutput{}, err
	}

	// Every request of the checks is charged before the first. The pipeline's
	// token paid the application list, or one of the checks when ids were given.
	extra := healthCallsPerApp * len(ids)
	if !listed {
		extra--
	}

	if err := chargeExtra(ctx, extra); err != nil {
		return healthReportOutput{}, err
	}

	timer := newFanOutTimer(s.deps.clock)

	items, err := runFanOut(ctx, timer, healthReadReserve, len(ids), func(i int) (healthItem, error) {
		return healthOne(ctx, c, in.OrganisationID, i, ids[i])
	})
	if err != nil {
		return healthReportOutput{}, err
	}

	// Out of time: the applications not started join the ones over the cap.
	remaining = slices.Concat(ids[len(items):], remaining)

	return healthOutput(in.OrganisationID, items, remaining), nil
}

// healthOne reads one application. The application read decides the item: a 404,
// a refusal or an expired connection on it leaves nothing to show. The
// deployments and the instances fail alone.
func healthOne(ctx context.Context, c *clever.UserClient, org string, i int, id string) (healthItem, error) {
	item := healthItem{Index: i, ApplicationID: clean(id), Problems: []string{}}

	app, err := c.ApplicationSettings(ctx, org, id)
	if err != nil {
		if callLevelError(err) {
			return healthItem{}, mapError(err, false)
		}

		recordItemFailure(ctx, err, slog.Int(keyItem, i), slog.String(keyPart, partApplication))

		item.Status, item.Error = statusItemError, publicError(mapError(err, false)).Error()

		return item, nil
	}

	item.Status = statusItemOK
	item.Name, item.State = clean(app.Name), clean(app.State)
	item.MinInstances, item.MaxInstances = app.MinInstances, app.MaxInstances

	deployments, err := c.Deployments(ctx, org, id)
	if err != nil {
		recordItemFailure(ctx, err, slog.Int(keyItem, i), slog.String(keyPart, partDeployments))

		item.DeploymentError = publicError(mapError(err, false)).Error()
	} else {
		applyDeployments(&item, deployments)
	}

	instances, err := c.Instances(ctx, org, id)
	if err != nil {
		recordItemFailure(ctx, err, slog.Int(keyItem, i), slog.String(keyPart, partInstances))

		item.InstancesError = publicError(mapError(err, false)).Error()
	} else {
		applyInstances(&item, instances)
	}

	return item, nil
}

// applyDeployments sets the latest deployment and the failures among the newest ones.
func applyDeployments(item *healthItem, deployments []clever.Deployment) {
	failed := 0

	for i, d := range deployments {
		if i >= healthRecentDeployments {
			break
		}

		if strings.EqualFold(d.State, deploymentStateFail) {
			failed++
		}
	}

	item.RecentFailed = &failed

	if len(deployments) == 0 {
		return
	}

	latest := deploymentItems(deployments[:1], false)[0]
	item.LatestDeployment = &latest

	if strings.EqualFold(deployments[0].State, deploymentStateFail) {
		item.Problems = append(item.Problems, problemLatestFailed)
	} else if failed > 0 {
		item.Problems = append(item.Problems, problemRecentFailure+": "+strconv.Itoa(failed))
	}
}

// applyInstances sets the instance counts and the problems they show.
func applyInstances(item *healthItem, instances []clever.Instance) {
	counts := countInstances(instances, instanceCounts{})
	item.Running, item.Starting = counts.Running, counts.Starting

	if strings.EqualFold(item.State, appStateShouldBeDown) {
		return
	}

	switch {
	case *counts.Running == 0:
		item.Problems = append(item.Problems, problemNoRunning)
	case *counts.Running < item.MinInstances:
		item.Problems = append(item.Problems, problemBelowMinimum+": "+strconv.Itoa(*counts.Running)+" of "+strconv.Itoa(item.MinInstances))
	}
}

// healthOutput assembles the answer. Applications over the cap, or not started
// for lack of time, are remaining.
func healthOutput(org string, items []healthItem, remaining []string) healthReportOutput {
	out := healthReportOutput{
		OrganisationID: clean(org),
		Applications:   nonNil(items),
		Checked:        len(items),
		NoRunning:      []string{},
		RemainingTotal: len(remaining),
		Note:           healthNote,
	}

	var failed []int

	remaining, _ = listTrim(remaining)
	out.Remaining = cleanAll(remaining)

	for _, it := range items {
		switch {
		case it.Status != statusItemOK:
			out.Failed++

			failed = append(failed, it.Index)
		case len(it.Problems) > 0:
			out.WithProblems++
		}

		if it.Running != nil && *it.Running == 0 {
			out.NoRunning = append(out.NoRunning, it.ApplicationID)
		}
	}

	out.Summary = healthSummary(out, failed)

	return out
}

// healthSummary is the one-line result: "10 checked, 2 with problems, 1 failed: item 4; 3 not checked".
func healthSummary(o healthReportOutput, failed []int) string {
	summary := strconv.Itoa(o.Checked) + " checked, " + strconv.Itoa(o.WithProblems) + " with problems, " +
		strconv.Itoa(len(o.NoRunning)) + " without a running instance"

	if len(failed) > 0 {
		summary += ", " + strconv.Itoa(len(failed)) + " failed: " + failedIndexes(failed)
	}

	if o.RemainingTotal > 0 {
		summary += "; " + strconv.Itoa(o.RemainingTotal) + " not checked: see remaining"
	}

	return summary
}
