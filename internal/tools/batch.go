package tools

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// This file is the core of the batch write tools (restart, stop, start, cancel,
// scale, add and remove domains). A tool describes its items and what one item
// does; runBatch validates, deduplicates, charges every upstream request before
// the first one starts, runs the items one after the other and builds the answer
// every batch tool shares: one result per item, a summary line, and the items it
// had no time for.

const (
	// minBatchItems keeps an empty call from running.
	minBatchItems = 1
	// maxBatchTokens is the share of the default per-minute write budget (30) one
	// batch call may take: a third, so one call never spends the whole minute and
	// its worst case (serialized requests, 30 s each at most) stays near the
	// assistant's request timeout when Clever Cloud answers normally. Each tool
	// derives its item cap from it and from the requests one item costs.
	maxBatchTokens = 10

	// writeItemReserve is the time one item may still need once started: Clever
	// Cloud requests end at the client's 30 s attempt timeout. An item starts only
	// when the call's time budget (fanOutBudget) still holds it.
	writeItemReserve = 30 * time.Second
)

// batchSummaryNote ends every batch answer.
const batchSummaryNote = "Each item is its own request and the call is not atomic: check each status. "

// batchResult is the answer for one item. Fields a tool does not use stay empty.
type batchResult struct {
	Index          int    `json:"index" jsonschema:"position of the item in the request, starting at 0"`
	Status         string `json:"status" jsonschema:"ok or error"`
	OrganisationID string `json:"organisation_id"`
	ApplicationID  string `json:"application_id,omitempty" jsonschema:"the application the item names; empty for an add-on or an organisation-level item"`
	// ID and Warning serve the create and delete tools.
	ID           string `json:"id,omitempty" jsonschema:"the id of the application or add-on created or deleted"`
	Warning      string `json:"warning,omitempty" jsonschema:"something to tell the user although the item succeeded"`
	DeploymentID string `json:"deployment_id,omitempty" jsonschema:"the deployment started or cancelled, when the tool has one"`
	Domain       string `json:"domain,omitempty" jsonschema:"the domain added or removed"`
	Name         string `json:"name,omitempty" jsonschema:"the environment variable written or removed; its value is never returned"`
	Commit       string `json:"commit,omitempty" jsonschema:"the commit the application was deployed at"`
	// Scaling is nullable: set only by scale_applications, for an item that succeeded.
	Scaling *scalingLimits `json:"scaling,omitempty" jsonschema:"the limits configured after the change"`
	Error   string         `json:"error,omitempty" jsonschema:"what to do, when status is error"`

	// billable is set by create_addons for an item that succeeded: whether its plan
	// costs anything. It is never sent; it only decides the note of the answer.
	billable *bool
}

// scalingLimits are the scaling bounds of an application.
type scalingLimits struct {
	MinInstances int    `json:"min_instances"`
	MaxInstances int    `json:"max_instances"`
	MinFlavor    string `json:"min_flavor,omitempty"`
	MaxFlavor    string `json:"max_flavor,omitempty"`
}

// batchOutput is the answer of every batch tool. I is the tool's item type, so
// Remaining can be passed back unchanged.
type batchOutput[I any] struct {
	Results   []batchResult `json:"results"`
	Count     int           `json:"count"`
	Succeeded int           `json:"succeeded"`
	Failed    int           `json:"failed"`
	Remaining []I           `json:"remaining" jsonschema:"items not attempted because the call ran out of time; call again with exactly these"`
	Summary   string        `json:"summary" jsonschema:"one line, for example: 3 restarted, 1 failed: item 2"`
	Note      string        `json:"note"`
}

func (o batchOutput[I]) resultCount() int { return o.Count }

// batchCounts is what the call's metrics record: items that succeeded, items
// that failed, and items the call ran out of time before.
func (o batchOutput[I]) batchCounts() (succeeded, failed, remaining int) {
	return o.Succeeded, o.Failed, len(o.Remaining)
}

// batchCounter is implemented by the output of every batch write tool.
type batchCounter interface {
	batchCounts() (succeeded, failed, remaining int)
}

// batchTool describes one batch write tool to runBatch.
type batchTool[I any] struct {
	// verb is the past participle in the summary ("restarted").
	verb string
	note string
	// noteFor, when set, replaces note with a text that depends on the results.
	noteFor func(results []batchResult) string
	// badInput is the refusal text of an invalid call: bounds and a correct example.
	badInput string
	maxItems int
	// target names the organisation and application of an item, for the result and
	// the id check.
	target func(I) (org, app string)
	// valid reports whether the item has the shape the tool accepts (ids included).
	valid func(I) bool
	// key identifies what an item changes: a later item with the key of an earlier
	// one is a duplicate and sends nothing.
	key func(I) string
	// calls is how many upstream requests the item costs when it runs.
	calls func(I) int
	// shared is the upstream requests the call makes once for all its items.
	shared func([]I) int
	// hints turns an upstream refusal into text that tells what to do.
	hints errorHints
	// class is what the call is checked as before anything is charged; zero means
	// ClassWrite. refs names what each item touches for that check; nil means the
	// application each item's target names. A create names its organisation, a
	// delete names an application or an add-on.
	class grants.Class
	refs  func([]I) []grantRef
}

// errorHints holds the item errors a tool words itself for the two answers a
// write route gives about what it was asked.
type errorHints struct {
	// notFound answers a 404; empty keeps the generic not-found text.
	notFound string
	// refused answers a 400, 409 or 422; empty keeps the generic upstream text.
	refused string
}

// batchItemFunc runs item i. It fills the fields of its own result (deployment,
// domain, scaling); the index, ids and status are set by runBatch. Any error is
// the item's, never the call's.
type batchItemFunc[I any] func(ctx context.Context, i int, it I) (batchResult, error)

// tuneItems returns the TuneInput of a tool whose input has an "items" array.
func tuneItems(tool string, minItems, maxItems int) func(*jsonschema.Schema) {
	return func(schema *jsonschema.Schema) {
		items, ok := schema.Properties["items"]
		if !ok {
			panic("tools: " + tool + " input has no items property")
		}

		lo, hi := minItems, maxItems
		items.MinItems, items.MaxItems = &lo, &hi
	}
}

// runBatch validates items, charges every request the call will make, then runs
// the items in order. The pipeline holds the user's write lock around it.
//
// A failed item never stops the others, and this loop retries nothing. The client
// retries no write after a 5xx or a lost answer, and no POST or PUT at all; it
// resends a DELETE only after a 429, which means the request was not processed. Items the time budget cannot
// hold come back as Remaining (already charged). Items a canceled call never
// reached are errors, not remaining: the client left.
func runBatch[I any](ctx context.Context, now func() time.Time, bt batchTool[I], items []I, run batchItemFunc[I]) (batchOutput[I], error) {
	var zero batchOutput[I]

	if n := len(items); n < minBatchItems || n > bt.maxItems {
		return zero, newToolError(bt.badInput)
	}

	for _, it := range items {
		if !bt.valid(it) {
			return zero, newToolError(bt.badInput)
		}
	}

	// An item outside the grant refuses the whole call, before any charge.
	if err := bt.checkItems(ctx, items); err != nil {
		return zero, err
	}

	firstOf := firstItems(items, bt.key)

	// Every request is paid before the first starts. The pipeline took one token.
	// A duplicate sends nothing and pays nothing.
	planned := bt.shared(items)

	for i, it := range items {
		if firstOf[i] == i {
			planned += bt.calls(it)
		}
	}

	if err := chargeAll(ctx, planned-1); err != nil {
		return zero, err
	}

	timer := newFanOutTimer(now)

	// fn never returns an error: an item's failure is its own result.
	results, _ := runFanOut(ctx, timer, writeItemReserve, len(items), func(i int) (batchResult, error) {
		return runBatchItem(ctx, bt, i, items[i], firstOf[i], run), nil
	})

	out := batchOutput[I]{Results: results, Remaining: []I{}, Note: bt.note}

	for i := len(results); i < len(items); i++ {
		if ctx.Err() == nil {
			out.Remaining = append(out.Remaining, items[i])

			continue
		}

		org, app := bt.target(items[i])
		out.Results = append(out.Results, batchResult{
			Index: i, Status: statusItemError, OrganisationID: clean(org), ApplicationID: clean(app), Error: msgItemNotAttempted,
		})
	}

	var failed []string

	for _, r := range out.Results {
		if r.Status == statusItemOK {
			out.Succeeded++

			continue
		}

		out.Failed++

		failed = append(failed, strconv.Itoa(r.Index))
	}

	out.Note = bt.noteOf(out.Results)

	out.Count = len(out.Results)
	out.Summary = batchSummary(bt.verb, out.Succeeded, failed, len(out.Remaining))

	return out, nil
}

// noteOf is the note of the answer: the tool's fixed note, or the one it words from
// the results.
func (bt batchTool[I]) noteOf(results []batchResult) string {
	if bt.noteFor != nil {
		return bt.noteFor(results)
	}

	return bt.note
}

// checkItems checks every item against the grant of the call.
func (bt batchTool[I]) checkItems(ctx context.Context, items []I) error {
	class := bt.class
	if class == 0 {
		class = grants.ClassWrite
	}

	if bt.refs != nil {
		return checkRefs(ctx, class, bt.refs(items))
	}

	return checkGrant(ctx, class, indexedTargets("item", len(items), func(i int) (string, string) { return bt.target(items[i]) }))
}

// runBatchItem runs one item, or reports why it did not run.
func runBatchItem[I any](ctx context.Context, bt batchTool[I], i int, it I, first int, run batchItemFunc[I]) batchResult {
	org, app := bt.target(it)

	switch {
	case first != i:
		return batchResult{Index: i, Status: statusItemError, OrganisationID: clean(org), ApplicationID: clean(app), Error: msgItemDuplicatePrefix + strconv.Itoa(first)}
	case ctx.Err() != nil:
		return batchResult{Index: i, Status: statusItemError, OrganisationID: clean(org), ApplicationID: clean(app), Error: msgItemNotAttempted}
	}

	res, err := run(ctx, i, it)
	res.Index, res.OrganisationID, res.ApplicationID = i, clean(org), clean(app)

	if err != nil {
		return batchResult{Index: i, Status: statusItemError, OrganisationID: res.OrganisationID, ApplicationID: res.ApplicationID, Error: bt.hints.text(ctx, i, err)}
	}

	res.Status = statusItemOK

	return res
}

// text is the message of one failed item.
func (h errorHints) text(ctx context.Context, index int, err error) string {
	if ce, ok := errors.AsType[*clever.Error](err); ok {
		switch {
		case ce.Kind == clever.KindNotFound && h.notFound != "":
			return h.notFound
		case ce.Kind == clever.KindUpstream && isRefusalStatus(ce.Status) && h.refused != "":
			return h.refused
		}
	}

	return itemError(ctx, index, err)
}

// isRefusalStatus reports whether status is Clever Cloud refusing the request
// itself (not a failure on its side): it understood it and refused it for what it
// names, such as a deployment already finished or a domain already taken.
func isRefusalStatus(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusConflict || status == http.StatusUnprocessableEntity
}

// firstItems maps each item to the index of the first item with the same key.
func firstItems[I any](items []I, key func(I) string) []int {
	seen := make(map[string]int, len(items))
	first := make([]int, len(items))

	for i, it := range items {
		k := key(it)
		if j, ok := seen[k]; ok {
			first[i] = j

			continue
		}

		seen[k], first[i] = i, i
	}

	return first
}

// batchSummary is the one-line result: "3 restarted, 1 failed: item 2".
func batchSummary(verb string, succeeded int, failed []string, remaining int) string {
	summary := strconv.Itoa(succeeded) + " " + verb

	if len(failed) > 0 {
		noun := "item"
		if len(failed) > 1 {
			noun = "items"
		}

		summary += ", " + strconv.Itoa(len(failed)) + " failed: " + noun + " " + strings.Join(failed, ", ")
	}

	if remaining > 0 {
		summary += ", " + strconv.Itoa(remaining) + " not attempted (out of time): see remaining"
	}

	return summary
}

// itemIDs joins the ids of an item into a duplicate key.
func itemIDs(parts ...string) string { return strings.Join(parts, "\x00") }

// appItem is an item that names one application.
type appItem struct {
	OrganisationID string `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
	ApplicationID  string `json:"application_id" jsonschema:"application id from list_applications"`
}

func (it appItem) target() (string, string) { return it.OrganisationID, it.ApplicationID }
func (it appItem) valid() bool              { return validID(it.OrganisationID) && validID(it.ApplicationID) }
func (it appItem) key() string              { return itemIDs(it.OrganisationID, it.ApplicationID) }

// oneCall is the cost of an item that is one upstream request.
func oneCall[I any](I) int { return 1 }

// noSharedCalls is the shared cost of a tool that makes none.
func noSharedCalls[I any]([]I) int { return 0 }

// writeOnly turns a write that answers nothing but success into a batchItemFunc;
// result builds the item's fields from the item.
func writeOnly[I any](do func(ctx context.Context, it I) error, result func(I) batchResult) batchItemFunc[I] {
	return func(ctx context.Context, _ int, it I) (batchResult, error) {
		if err := do(ctx, it); err != nil {
			return batchResult{}, err
		}

		return result(it), nil
	}
}
