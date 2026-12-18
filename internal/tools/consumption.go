package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// get_consumption reads how long applications and add-ons ran over a window, and
// estimates what that cost. It needs the connection's billing and metrics switches.

const (
	toolGetConsumption = "get_consumption"

	// maxConsumptionItems bounds one call: each item costs several requests.
	maxConsumptionItems = 5
	// defaultConsumptionDays is the window when the call names none.
	defaultConsumptionDays = 30
	// maxConsumptionDays mirrors the client's longest window (93 days).
	maxConsumptionDays = int(clever.MaxConsumptionRange / (24 * time.Hour))
	// consumptionCallsPerItem is the requests one item makes: stats token, query, and the detail read for the estimate.
	consumptionCallsPerItem = 3
	// consumptionSharedCalls is the catalog reads (sizes, providers) a call may make once.
	consumptionSharedCalls = 2

	kindApplication = "application"
	kindAddon       = "add-on"

	noteConsumption = "Hours are how long the resource ran in the window. The cost is an ESTIMATE from public catalog prices, an upper bound for applications (priced at their largest size), never a bill: " +
		"for what was charged call list_invoices. "
)

type consumptionItem struct {
	OrganisationID string `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
	ResourceKind   string `json:"resource_kind" jsonschema:"application or add-on"`
	ResourceID     string `json:"resource_id" jsonschema:"application id (app_...) or add-on id (addon_...)"`
}

type consumptionInput struct {
	Items []consumptionItem `json:"items" jsonschema:"the applications or add-ons to read, at most 5"`
	Days  int               `json:"days,omitempty" jsonschema:"how many days back from now, 1 to 93; 30 when left out"`
}

type consumptionResult struct {
	Index         int      `json:"index"`
	Status        string   `json:"status" jsonschema:"ok or error"`
	ResourceKind  string   `json:"resource_kind,omitempty"`
	ResourceID    string   `json:"resource_id,omitempty"`
	Hours         float64  `json:"hours,omitempty"`
	EstimatedCost *float64 `json:"estimated_cost_eur,omitempty" jsonschema:"estimate in EUR; absent when the price could not be found"`
	CostBasis     string   `json:"cost_basis,omitempty"`
	Error         string   `json:"error,omitempty" jsonschema:"what to do, when status is error"`
}

type consumptionOutput struct {
	Results []consumptionResult `json:"results"`
	Count   int                 `json:"count"`
	Days    int                 `json:"days"`
	Note    string              `json:"note"`
}

func (o consumptionOutput) resultCount() int { return o.Count }

const exampleConsumption = `{"items":[{"organisation_id":"orga_...","resource_kind":"application","resource_id":"app_..."}],"days":30}`

func registerGetConsumption(s *Server) {
	register(s, Spec{
		Name:  toolGetConsumption,
		Title: "Get consumption",
		Description: "Reads how long applications and add-ons ran over the last days, with an estimated cost in EUR. " +
			"Use it for \"what does this app cost me\" or \"how long did this database run\". It does not return invoices (call list_invoices) or the credit balance (call get_credits). " +
			"One result per item; a failing one does not stop the others. Take organisation_id from list_organisations, resource_id from list_applications or list_addons. " +
			"Only available when the owner allowed credits and billing and metrics for this connection.",
		Access:    Read,
		Class:     grants.ClassBilling,
		TuneInput: tuneItems(toolGetConsumption, minBatchItems, maxConsumptionItems),
	}, getConsumption)
}

func (it consumptionItem) kind() (grants.Kind, bool) {
	switch it.ResourceKind {
	case kindApplication:
		return grants.KindApp, true
	case kindAddon:
		return grants.KindAddon, true
	}

	return "", false
}

// consumptionRefs validates the call and names what each item touches.
func consumptionRefs(in consumptionInput) (days int, refs []grantRef, err error) {
	days = in.Days
	if days == 0 {
		days = defaultConsumptionDays
	}

	bad := newToolError(fmt.Sprintf(`invalid input: give %d to %d items with organisation_id, resource_kind ("application" or "add-on") and resource_id, and days from 1 to %d; example: %s`,
		minBatchItems, maxConsumptionItems, maxConsumptionDays, exampleConsumption))

	if days < 1 || days > maxConsumptionDays || len(in.Items) < minBatchItems || len(in.Items) > maxConsumptionItems {
		return 0, nil, bad
	}

	refs = make([]grantRef, 0, len(in.Items))

	for i, it := range in.Items {
		kind, ok := it.kind()
		if !ok || !validID(it.OrganisationID) || !validID(it.ResourceID) {
			return 0, nil, bad
		}

		refs = append(refs, grantRef{label: fmt.Sprintf("item %d", i), ref: grants.Ref{Org: it.OrganisationID, Kind: kind, ID: it.ResourceID}})
	}

	return days, refs, nil
}

func getConsumption(ctx context.Context, c *clever.UserClient, in consumptionInput) (consumptionOutput, error) {
	days, refs, err := consumptionRefs(in)
	if err != nil {
		return consumptionOutput{}, err
	}

	if err := checkRefs(ctx, grants.ClassBilling, refs); err != nil {
		return consumptionOutput{}, err
	}

	if err := chargeAll(ctx, consumptionCallsPerItem*len(in.Items)+consumptionSharedCalls-1); err != nil {
		return consumptionOutput{}, err
	}

	to := time.Now()
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	flavors := lazyCatalog(c.Flavors)
	providers := lazyCatalog(c.AddonProviders)
	out := consumptionOutput{Results: make([]consumptionResult, 0, len(in.Items)), Days: days, Note: noteConsumption}

	for i, it := range in.Items {
		kind, _ := it.kind()
		res := consumptionResult{Index: i, ResourceKind: it.ResourceKind, ResourceID: clean(it.ResourceID)}

		usage, err := c.Consumption(ctx, it.OrganisationID, kind, it.ResourceID, from, to)
		if err != nil {
			res.Status, res.Error = statusItemError, billingError(ctx, i, err)
			out.Results = append(out.Results, res)

			continue
		}

		res.Status = statusItemOK
		res.Hours = usage.Seconds / secondsPerHour
		estimateUsage(ctx, c, it, kind, usage.Seconds, flavors, providers, &res)
		out.Results = append(out.Results, res)
	}

	out.Count = len(out.Results)

	return out, nil
}

// estimateUsage fills the cost of a resource's usage; it leaves the cost out, with
// the reason, when a price cannot be found: an estimate is never invented.
func estimateUsage(ctx context.Context, c *clever.UserClient, it consumptionItem, kind grants.Kind, seconds float64,
	flavors func(context.Context) ([]clever.Flavor, error), providers func(context.Context) ([]clever.AddonProvider, error), res *consumptionResult,
) {
	const msgNoPrice = "price not found in the catalog"

	if kind == grants.KindApp {
		detail, err := c.Application(ctx, it.OrganisationID, it.ResourceID)
		if err != nil || detail.MaxFlavor == "" {
			res.CostBasis = msgNoPrice

			return
		}

		catalog, err := flavors(ctx)
		if err != nil {
			res.CostBasis = msgNoPrice

			return
		}

		flavor, found := flavorByName(catalog, detail.MaxFlavor)
		if !found {
			res.CostBasis = msgNoPrice

			return
		}

		cost := usageCostApplication(flavor, seconds)
		res.setEstimate(cost, "largest size "+clean(flavor.Name))

		return
	}

	detail, err := c.Addon(ctx, it.OrganisationID, it.ResourceID)
	if err != nil {
		res.CostBasis = msgNoPrice

		return
	}

	catalog, err := providers(ctx)
	if err != nil {
		res.CostBasis = msgNoPrice

		return
	}

	price, found := planPrice(catalog, detail.ProviderID, detail.PlanSlug)
	if !found {
		res.CostBasis = msgNoPrice

		return
	}

	res.setEstimate(usageCostAddon(price, seconds), "plan "+clean(detail.PlanSlug))
}

// setEstimate records an estimate and what it was computed from.
func (r *consumptionResult) setEstimate(cost float64, basis string) {
	r.EstimatedCost = &cost
	r.CostBasis = basis
}
