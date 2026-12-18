package tools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolRedeploy = "redeploy_applications"

	// maxRedeployItems caps one call. Each item is one POST charged to the user's
	// write bucket (30 per minute by default), so ten items take a third of the
	// minute: one call never spends the whole budget, and the worst case (ten
	// serialized POSTs at the client's timeout) stays near the assistant's request
	// timeout when Clever Cloud answers normally.
	maxRedeployItems = 10
	// minRedeployItems keeps an empty call from running.
	minRedeployItems = 1

	statusItemOK    = "ok"
	statusItemError = "error"

	// msgItemNotAttempted marks an item the call never reached because it was canceled.
	msgItemNotAttempted = "not attempted: the call was canceled before this item"
	// msgItemDuplicatePrefix starts the result of an item naming the same
	// application as an earlier one: it is not redeployed twice.
	msgItemDuplicatePrefix = "not attempted: duplicate of item "

	// redeployUseCache is what a redeploy sends: no build cache, so every redeploy is
	// a clean build. A restart (restart_applications) is the same request with the
	// cache on.
	redeployUseCache = false

	redeployNote = "Each item is its own request and the call is not atomic: check each status. A redeploy rebuilds the application's current commit from scratch, without the build cache, and replaces its instances; the new deployment shows in list_deployments."
)

var msgBadRedeployInput = fmt.Sprintf(
	`invalid input: give %d to %d items, each with a non-empty organisation_id and application_id from the list tools; `+
		`example: {"items":[{"organisation_id":"orga_...","application_id":"app_..."}]}`,
	minRedeployItems, maxRedeployItems)

type redeployItem struct {
	OrganisationID string `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
	ApplicationID  string `json:"application_id" jsonschema:"application id from list_applications"`
}

type redeployInput struct {
	Items []redeployItem `json:"items" jsonschema:"the applications to rebuild and redeploy from scratch now, at most 10; the same organisation may repeat"`
}

type redeployResult struct {
	Index          int    `json:"index" jsonschema:"position of the item in the request, starting at 0"`
	Status         string `json:"status" jsonschema:"ok or error"`
	OrganisationID string `json:"organisation_id"`
	ApplicationID  string `json:"application_id"`
	DeploymentID   string `json:"deployment_id,omitempty" jsonschema:"the new deployment, when status is ok"`
	Error          string `json:"error,omitempty" jsonschema:"what to do, when status is error"`
}

type redeployOutput struct {
	Results   []redeployResult `json:"results"`
	Count     int              `json:"count"`
	Succeeded int              `json:"succeeded"`
	Failed    int              `json:"failed"`
	Summary   string           `json:"summary" jsonschema:"one line, for example: 3 redeployed, 1 failed: item 2"`
	Note      string           `json:"note"`
}

func (o redeployOutput) resultCount() int { return o.Count }

// tuneRedeployInput states the item bounds in the schema, which struct tags
// cannot express, so a client knows them before it calls.
func tuneRedeployInput(schema *jsonschema.Schema) {
	items, ok := schema.Properties["items"]
	if !ok {
		panic("tools: redeploy input has no items property")
	}

	minItems, maxItems := minRedeployItems, maxRedeployItems
	items.MinItems, items.MaxItems = &minItems, &maxItems
}

func registerRedeploy(s *Server) {
	register(s, Spec{
		Name:  toolRedeploy,
		Title: "Redeploy applications",
		Description: "Redeploys applications from scratch now: each one's current commit is rebuilt WITHOUT the build cache (a clean build, slower than a restart) and its instances are replaced. " +
			"Use it for \"redeploy\", \"rebuild\", \"clean build\" or \"rebuild without the cache\", for example after a build that failed on stale cache. " +
			"For \"restart\", \"reboot\" or a plain \"deploy again\" call restart_applications instead, which keeps the cache and is faster. It deploys the current commit only: to go back to an older one call rollback_applications. " +
			"It runs immediately, with no preview, and briefly interrupts the application: tell the user which applications you will redeploy and wait for their go-ahead before calling. One result per item; the call is not atomic. " +
			"Take organisation_id from list_organisations and application_id from list_applications. Use list_deployments afterwards to follow the new deployment.",
		Access:    Destroy,
		Class:     grants.ClassWrite,
		TuneInput: tuneRedeployInput,
	}, redeploy)
}

// redeploy validates in, charges the write bucket for every item, then redeploys
// the items one after the other (the pipeline holds the user's write lock). A
// failed item never stops the others, and a failed POST is never repeated: the
// client does not retry a POST, and neither does this loop.
func redeploy(ctx context.Context, c *clever.UserClient, in redeployInput) (redeployOutput, error) {
	if !validRedeployItems(in.Items) {
		return redeployOutput{}, newToolError(msgBadRedeployInput)
	}

	// An item outside the grant refuses the whole call, before any charge.
	targets := indexedTargets("item", len(in.Items), func(i int) (string, string) {
		return in.Items[i].OrganisationID, in.Items[i].ApplicationID
	})
	if err := checkGrant(ctx, grants.ClassWrite, targets); err != nil {
		return redeployOutput{}, err
	}

	firstOf := firstOccurrences(in.Items)

	// The pipeline took one token; the other distinct items pay before any
	// request starts. A duplicate sends nothing, so it pays nothing.
	if err := chargeAll(ctx, len(distinctItems(firstOf))-1); err != nil {
		return redeployOutput{}, err
	}

	out := redeployOutput{Results: make([]redeployResult, 0, len(in.Items))}

	var failed []string

	for i, it := range in.Items {
		res := redeployResult{Index: i, OrganisationID: clean(it.OrganisationID), ApplicationID: clean(it.ApplicationID)}

		if first := firstOf[i]; first != i {
			res.Status, res.Error = statusItemError, msgItemDuplicatePrefix+strconv.Itoa(first)
		} else if ctx.Err() != nil {
			res.Status, res.Error = statusItemError, msgItemNotAttempted
		} else if id, err := c.Redeploy(ctx, it.OrganisationID, it.ApplicationID, redeployUseCache); err != nil {
			res.Status, res.Error = statusItemError, itemError(ctx, i, err)
		} else {
			res.Status, res.DeploymentID = statusItemOK, clean(id)
		}

		if res.Status == statusItemOK {
			out.Succeeded++
		} else {
			out.Failed++

			failed = append(failed, strconv.Itoa(i))
		}

		out.Results = append(out.Results, res)
	}

	out.Count = len(out.Results)
	out.Summary = redeploySummary(out.Succeeded, failed)
	out.Note = redeployNote

	return out, nil
}

// validRedeployItems reports whether items holds the accepted number of items,
// each with well-formed ids.
func validRedeployItems(items []redeployItem) bool {
	if n := len(items); n < minRedeployItems || n > maxRedeployItems {
		return false
	}

	for _, it := range items {
		if !validID(it.OrganisationID) || !validID(it.ApplicationID) {
			return false
		}
	}

	return true
}

// firstOccurrences maps each item to the index of the first item naming the
// same (organisation, application).
func firstOccurrences(items []redeployItem) []int {
	seen := make(map[redeployItem]int, len(items))
	first := make([]int, len(items))

	for i, it := range items {
		if j, ok := seen[it]; ok {
			first[i] = j

			continue
		}

		seen[it], first[i] = i, i
	}

	return first
}

// distinctItems returns the indexes of the items that are their own first
// occurrence.
func distinctItems(firstOf []int) []int {
	var out []int

	for i, f := range firstOf {
		if f == i {
			out = append(out, i)
		}
	}

	return out
}

// itemError is the message of one failed item: the same text a failed call would
// carry, without its log details. A cancel reaching an item means its POST
// had started: Clever Cloud may have begun the redeploy.
func itemError(ctx context.Context, index int, err error) string {
	if errors.Is(err, context.Canceled) {
		return msgCanceled + msgMaybeApplied
	}

	recordItemFailure(ctx, err, slog.Int(keyItem, index))

	return publicError(mapError(err, true)).Error()
}

// redeploySummary is the one-line result: "3 redeployed, 1 failed: item 2".
func redeploySummary(succeeded int, failed []string) string {
	summary := strconv.Itoa(succeeded) + " redeployed"
	if len(failed) == 0 {
		return summary
	}

	noun := "item"
	if len(failed) > 1 {
		noun = "items"
	}

	return summary + ", " + strconv.Itoa(len(failed)) + " failed: " + noun + " " + strings.Join(failed, ", ")
}
