package tools

import (
	"fmt"
	"math"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever"
)

// Estimated costs. Every figure here comes from Clever Cloud's public catalogs,
// whose price units are not documented: a flavor price is read as euros per hour
// and an add-on plan price as euros per month (GUESS, see CLAUDE.md "GUESS /
// verify at smoke test"). The figures are estimates the assistant relays and
// labels as such, never a bill.
const (
	// hoursPerMonth is the average month in hours (365.25 * 24 / 12, rounded):
	// the factor from an hourly price to a monthly one.
	hoursPerMonth = 730
	// secondsPerHour converts the usage seconds a consumption query returns.
	secondsPerHour = 3600
	// confirmCostThresholdEUR is the estimated monthly cost above which a create
	// needs the user's go-ahead, stated as accept_monthly_cost_eur. The server
	// refuses above it without that amount.
	confirmCostThresholdEUR = 100.0
	// centsPerEuro rounds an estimate up to the cent, so the amount the user
	// accepts is never below what the server compares with.
	centsPerEuro = 100
)

// msgCostGuard words the refusal of a change (create or scale) whose estimated
// monthly cost is above confirmCostThresholdEUR and was not accepted. The first %s
// is the verb ("created", "scaled"), the second the estimate, "123.45".
const msgCostGuard = "not %s: the estimated cost is %s EUR per month, above the %.0f EUR per month that needs the user's permission; " +
	"tell the user the estimate, and only if they agree call again with accept_monthly_cost_eur set to at least %s"

// msgPriceUnknown answers a change whose price cannot be estimated: a change that
// may cost money is never sent blind. The first %s is the verb ("created", "scaled").
const msgPriceUnknown = "not %s: the price of %s could not be found, so the cost cannot be estimated; %s"

// msgFlavorOrder refuses a minimum size dearer than the maximum size: the
// application would be billed at the dearer one. The %s are the two names.
const msgFlavorOrder = "not %s: min_flavor %s costs more than max_flavor %s; give a minimum size that is not dearer than the maximum, " +
	"example: \"min_flavor\":\"XS\",\"max_flavor\":\"S\" (prices come from list_scalers)"

// roundUpCents rounds a euro amount up to the cent.
func roundUpCents(eur float64) float64 { return math.Ceil(eur*centsPerEuro) / centsPerEuro }

// formatEUR prints a euro amount with two decimals.
func formatEUR(eur float64) string { return fmt.Sprintf("%.2f", eur) }

// monthlyApplicationCost is the estimated monthly cost of an application at its
// largest: instances of the dearer of its minimum and maximum flavor running all
// month. Clever Cloud may run any size between the two, so the dearer one is the
// bound the user must agree to.
func monthlyApplicationCost(minFlavor, maxFlavor clever.Flavor, instances int) float64 {
	return roundUpCents(max(minFlavor.Price, maxFlavor.Price) * float64(instances) * hoursPerMonth)
}

// flavorsInOrder reports whether the minimum flavor is no dearer than the maximum.
func flavorsInOrder(minFlavor, maxFlavor clever.Flavor) bool {
	return minFlavor.Price <= maxFlavor.Price
}

// costDecision is what the guard says about a change.
type costDecision struct {
	// refusal is the text to answer when the create must not go; empty lets it go.
	refusal string
}

// guardCost decides whether a change (verb "created" or "scaled") with an
// estimated monthly cost goes ahead: it does when the estimate is within
// confirmCostThresholdEUR, or when the user accepted at least the estimate.
func guardCost(verb string, estimate float64, accepted *float64) costDecision {
	if estimate <= confirmCostThresholdEUR {
		return costDecision{}
	}

	if accepted != nil && !math.IsNaN(*accepted) && *accepted >= estimate {
		return costDecision{}
	}

	return costDecision{refusal: fmt.Sprintf(msgCostGuard, verb, formatEUR(estimate), confirmCostThresholdEUR, formatEUR(estimate))}
}

// flavorByName finds a flavor of the catalog by name, ignoring case.
func flavorByName(catalog []clever.Flavor, name string) (clever.Flavor, bool) {
	for _, f := range catalog {
		if strings.EqualFold(f.Name, name) {
			return f, true
		}
	}

	return clever.Flavor{}, false
}

// planPrice finds the monthly price of a plan of a provider; the plan is matched
// by id or name, ignoring case.
func planPrice(catalog []clever.AddonProvider, providerID, plan string) (float64, bool) {
	for _, p := range catalog {
		if !strings.EqualFold(p.ID, providerID) {
			continue
		}

		for _, pl := range p.Plans {
			if strings.EqualFold(pl.ID, plan) || strings.EqualFold(pl.Name, plan) {
				return pl.Price, true
			}
		}
	}

	return 0, false
}

// usageCostApplication estimates the cost of an application's usage: the hours it
// ran at the price of its largest flavor. It is an upper bound, since the
// application may have run a smaller flavor.
func usageCostApplication(f clever.Flavor, seconds float64) float64 {
	return roundUpCents(f.Price * seconds / secondsPerHour)
}

// usageCostAddon estimates the cost of an add-on's usage: its monthly plan price
// spread over the hours of a month.
func usageCostAddon(monthly, seconds float64) float64 {
	return roundUpCents(monthly * seconds / secondsPerHour / hoursPerMonth)
}
