package tools

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolScale = "scale_applications"

	// scaleCallsPerItem is what one item costs: the settings read (current limits and
	// every other setting, which the PUT sends back unchanged) and the PUT.
	scaleCallsPerItem = 2
	// scaleSharedCalls is the flavor catalog read, made once per call when an item
	// names a flavor or raises max_instances: the cost guard needs the prices.
	scaleSharedCalls = 1
	// scaledVerb words the cost-guard refusals of scale_applications.
	scaledVerb = "scaled"
	// maxScaleItems fits maxBatchTokens: the items plus the catalog read.
	maxScaleItems = (maxBatchTokens - scaleSharedCalls) / scaleCallsPerItem

	// minScaleInstances is the lowest count Clever Cloud accepts for a minimum or
	// a maximum.
	minScaleInstances = 1
	// maxScaleInstances is the per-application ceiling Clever Cloud reports
	// (maxAllowedInstances); a larger request is refused before any request.
	maxScaleInstances = 40
	// maxFlavorNameLen is the longest flavor name the client accepts.
	maxFlavorNameLen = 32
	// maxFlavorNamesShown keeps the list of valid names in an error short.
	maxFlavorNamesShown = 30
)

var flavorNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,` + strconv.Itoa(maxFlavorNameLen) + `}$`)

var msgBadScaleInput = fmt.Sprintf(
	`invalid input: give %d to %d items, each with organisation_id, application_id and at least one of min_instances, max_instances (integers %d to %d, minimum not above maximum), `+
		`min_flavor, max_flavor (names from list_scalers); example: {"items":[{"organisation_id":"orga_...","application_id":"app_...","min_instances":1,"max_instances":3,"max_flavor":"S"}]}`,
	minBatchItems, maxScaleItems, minScaleInstances, maxScaleInstances)

const (
	msgScaleRefused = "Clever Cloud refused these limits (for example above what the application's plan allows); call list_scalers for the current limits and retry with other values"
	msgFlavorsError = "the flavor catalog could not be read, so the flavor names cannot be checked; retry later or scale without flavors"
	// msgScaleCostCatalog answers a scale that may raise the cost when the prices
	// cannot be read: it is never sent blind.
	msgScaleCostCatalog = "not scaled: the flavor catalog could not be read, so the cost cannot be estimated; retry later, " +
		"or give a max_instances that is not above the current one"
)

// scaleItem is one application and the limits to change. Every limit is nullable:
// nil keeps the current value.
type scaleItem struct {
	appItem

	MinInstances *int    `json:"min_instances,omitempty" jsonschema:"smallest number of instances, 1 to 40"`
	MaxInstances *int    `json:"max_instances,omitempty" jsonschema:"largest number of instances, 1 to 40, not below min_instances"`
	MinFlavor    *string `json:"min_flavor,omitempty" jsonschema:"smallest instance size, a name from list_scalers or the catalog"`
	MaxFlavor    *string `json:"max_flavor,omitempty" jsonschema:"largest instance size, a name from list_scalers or the catalog"`

	AcceptMonthlyCostEUR *float64 `json:"accept_monthly_cost_eur,omitempty" jsonschema:"the monthly cost in EUR the user agreed to; needed only when the new limits cost more than 100 and more than now"`
}

type scaleInput struct {
	Items []scaleItem `json:"items" jsonschema:"the applications to scale, at most 4; the same organisation may repeat"`
}

func (it scaleItem) hasChange() bool {
	return it.MinInstances != nil || it.MaxInstances != nil || it.MinFlavor != nil || it.MaxFlavor != nil
}

func (it scaleItem) usesFlavor() bool { return it.MinFlavor != nil || it.MaxFlavor != nil }

// needsPrices is true when the cost guard may have to price the item: it names a
// size or sets max_instances, the only changes that can raise the estimate.
func (it scaleItem) needsPrices() bool { return it.usesFlavor() || it.MaxInstances != nil }

func validInstances(n *int) bool {
	return n == nil || (*n >= minScaleInstances && *n <= maxScaleInstances)
}

func validFlavorShape(f *string) bool { return f == nil || flavorNamePattern.MatchString(*f) }

func (it scaleItem) valid() bool {
	if !it.appItem.valid() || !it.hasChange() || !validInstances(it.MinInstances) || !validInstances(it.MaxInstances) {
		return false
	}

	if it.MinInstances != nil && it.MaxInstances != nil && *it.MinInstances > *it.MaxInstances {
		return false
	}

	return validFlavorShape(it.MinFlavor) && validFlavorShape(it.MaxFlavor)
}

var scaleBatch = batchTool[scaleItem]{
	verb:     "scaled",
	note:     batchSummaryNote + "scaling shows the limits now configured; the platform applies them to the running instances itself. Larger limits can raise the bill.",
	badInput: msgBadScaleInput,
	maxItems: maxScaleItems,
	target:   func(it scaleItem) (string, string) { return it.OrganisationID, it.ApplicationID },
	valid:    scaleItem.valid,
	key:      func(it scaleItem) string { return itemIDs(it.OrganisationID, it.ApplicationID) },
	calls:    func(scaleItem) int { return scaleCallsPerItem },
	shared: func(items []scaleItem) int {
		if slices.ContainsFunc(items, scaleItem.needsPrices) {
			return scaleSharedCalls
		}

		return 0
	},
	hints: errorHints{refused: msgScaleRefused},
}

func registerScale(s *Server) {
	register(s, Spec{
		Name:  toolScale,
		Title: "Scale applications",
		Description: "Changes the scaling limits of applications: the smallest and largest number of instances (min_instances, max_instances) and the smallest and largest instance size (min_flavor, max_flavor). Give at least one limit per item. " +
			"Scaling up costs money: call list_scalers first for the current limits and the size names, tell the user the exact new limits and the estimated monthly cost, confirm their intent and wait for their go-ahead before calling. " +
			"The estimate is the price of the dearer of min_flavor and max_flavor times max_instances for a month, on the limits as they will be after the change; " +
			"above 100 EUR per month, and above what the application costs now, the server refuses the item unless accept_monthly_cost_eur is at least the estimate, which you pass only after the user agreed. " +
			"A change that does not raise the estimate never needs it. A min_flavor dearer than max_flavor, or a size whose price cannot be found, is refused. " +
			"An unknown size is refused with the valid names. It does not start a stopped application (start_applications) or rebuild one (redeploy_applications). " +
			"One result per item with the limits now configured; the call is not atomic. Take organisation_id from list_organisations and application_id from list_applications.",
		Access:    Write,
		Class:     grants.ClassWrite,
		TuneInput: tuneItems(toolScale, minBatchItems, maxScaleItems),
	}, s.scaleApplications)
}

// flavorCatalog reads the flavor catalog once, on first use, for the whole call.
type flavorCatalog struct {
	read  bool
	all   []clever.Flavor   // every flavor served, available or not: current sizes may be retired ones.
	names map[string]string // lower case name -> catalog spelling.
	list  []string          // catalog spellings, sorted as served.
	err   error
}

func (f *flavorCatalog) load(ctx context.Context, c *clever.UserClient) {
	if f.read {
		return
	}

	f.read = true

	flavors, err := c.Flavors(ctx)
	if err != nil {
		f.err = err

		return
	}

	f.all = flavors
	f.names = make(map[string]string, len(flavors))

	for _, fl := range flavors {
		if !fl.Available {
			continue
		}

		f.names[strings.ToLower(fl.Name)] = fl.Name
		f.list = append(f.list, fl.Name)
	}
}

// resolve returns the catalog spelling of name, or an error listing the valid names.
func (f *flavorCatalog) resolve(name string) (string, error) {
	if canonical, ok := f.names[strings.ToLower(name)]; ok {
		return canonical, nil
	}

	shown := f.list
	if len(shown) > maxFlavorNamesShown {
		shown = shown[:maxFlavorNamesShown]
	}

	return "", newToolError(fmt.Sprintf("unknown flavor %q: valid names are %s; example: \"max_flavor\":%q",
		clean(name), clean(strings.Join(shown, ", ")), firstOr(shown, "S")))
}

func firstOr(list []string, fallback string) string {
	if len(list) == 0 {
		return fallback
	}

	return list[0]
}

func (s *Server) scaleApplications(ctx context.Context, c *clever.UserClient, in scaleInput) (batchOutput[scaleItem], error) {
	var catalog flavorCatalog

	return runBatch(ctx, s.deps.clock, scaleBatch, in.Items, func(ctx context.Context, _ int, it scaleItem) (batchResult, error) {
		upd := clever.ApplicationUpdate{MinInstances: it.MinInstances, MaxInstances: it.MaxInstances}

		if it.usesFlavor() {
			catalog.load(ctx, c)

			if catalog.err != nil {
				return batchResult{}, newToolError(msgFlavorsError)
			}

			var err error

			if upd.MinFlavor, err = resolveFlavor(&catalog, it.MinFlavor); err != nil {
				return batchResult{}, err
			}

			if upd.MaxFlavor, err = resolveFlavor(&catalog, it.MaxFlavor); err != nil {
				return batchResult{}, err
			}
		}

		current, err := c.ApplicationSettings(ctx, it.OrganisationID, it.ApplicationID)
		if err != nil {
			return batchResult{}, err
		}

		final := scalingAfter(current, upd)
		if final.MinInstances > final.MaxInstances {
			return batchResult{}, newToolError(fmt.Sprintf(
				"not scaled: min_instances %d would be above max_instances %d once applied (current limits %d to %d); give a minimum not above the maximum",
				final.MinInstances, final.MaxInstances, current.MinInstances, current.MaxInstances))
		}

		if err := guardScale(ctx, c, &catalog, it, current, upd); err != nil {
			return batchResult{}, err
		}

		if err := c.UpdateApplication(ctx, it.OrganisationID, it.ApplicationID, current, upd); err != nil {
			return batchResult{}, err
		}

		return batchResult{Scaling: &final}, nil
	})
}

// guardScale applies the cost guard to the limits an application holds once upd is
// applied: the dearer of its minimum and maximum flavor times its maximum instance
// count. It lets through a change that cannot raise the estimate (no size named
// and max_instances not above the current one), and one whose estimate does not
// exceed what the application costs now: scaling down always works, even above
// the threshold. Otherwise it refuses above confirmCostThresholdEUR unless the
// user accepted the estimate. A price it cannot find refuses.
func guardScale(ctx context.Context, c *clever.UserClient, catalog *flavorCatalog, it scaleItem, current clever.ApplicationSettings, upd clever.ApplicationUpdate) error {
	raisesInstances := upd.MaxInstances != nil && *upd.MaxInstances > current.MaxInstances
	if !it.usesFlavor() && !raisesInstances {
		return nil
	}

	catalog.load(ctx, c)

	if catalog.err != nil {
		return newToolError(msgScaleCostCatalog)
	}

	minName, maxName := valueOr(upd.MinFlavor, current.MinFlavor), valueOr(upd.MaxFlavor, current.MaxFlavor)

	minFlavor, maxFlavor, err := pricedFlavors(catalog, minName, maxName)
	if err != nil {
		return err
	}

	if it.usesFlavor() && !flavorsInOrder(minFlavor, maxFlavor) {
		return newToolError(fmt.Sprintf(msgFlavorOrder, scaledVerb, clean(minName), clean(maxName)))
	}

	estimate := monthlyApplicationCost(minFlavor, maxFlavor, valueOr(upd.MaxInstances, current.MaxInstances))

	// The current estimate may be unknown (a size the catalog no longer lists, or
	// none set): then only the threshold and the acceptance decide.
	if curMin, curMax, err := pricedFlavors(catalog, current.MinFlavor, current.MaxFlavor); err == nil &&
		estimate <= monthlyApplicationCost(curMin, curMax, current.MaxInstances) {
		return nil
	}

	if d := guardCost(scaledVerb, estimate, it.AcceptMonthlyCostEUR); d.refusal != "" {
		return newToolError(d.refusal)
	}

	return nil
}

// valueOr is *v, or fallback when v is nil.
func valueOr[T any](v *T, fallback T) T {
	if v == nil {
		return fallback
	}

	return *v
}

// pricedFlavors finds both sizes in the catalog, or an error naming the first one
// whose price cannot be found.
func pricedFlavors(catalog *flavorCatalog, minName, maxName string) (minFlavor, maxFlavor clever.Flavor, err error) {
	for i, name := range []string{minName, maxName} {
		f, found := flavorByName(catalog.all, name)
		if !found {
			return clever.Flavor{}, clever.Flavor{}, newToolError(fmt.Sprintf(msgPriceUnknown, scaledVerb,
				"the size "+clean(name), "check the size names with list_scalers, or name the sizes in the call"))
		}

		if i == 0 {
			minFlavor = f
		} else {
			maxFlavor = f
		}
	}

	return minFlavor, maxFlavor, nil
}

func resolveFlavor(catalog *flavorCatalog, name *string) (*string, error) {
	if name == nil {
		return nil, nil //nolint:nilnil // a nil flavor means "keep the current one".
	}

	canonical, err := catalog.resolve(*name)
	if err != nil {
		return nil, err
	}

	return &canonical, nil
}

// scalingAfter is the limits an application holds once upd is applied to current.
func scalingAfter(current clever.ApplicationSettings, upd clever.ApplicationUpdate) scalingLimits {
	out := scalingLimits{
		MinInstances: current.MinInstances, MaxInstances: current.MaxInstances,
		MinFlavor: clean(current.MinFlavor), MaxFlavor: clean(current.MaxFlavor),
	}

	if upd.MinInstances != nil {
		out.MinInstances = *upd.MinInstances
	}

	if upd.MaxInstances != nil {
		out.MaxInstances = *upd.MaxInstances
	}

	if upd.MinFlavor != nil {
		out.MinFlavor = clean(*upd.MinFlavor)
	}

	if upd.MaxFlavor != nil {
		out.MaxFlavor = clean(*upd.MaxFlavor)
	}

	return out
}
