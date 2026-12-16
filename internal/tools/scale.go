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
	// names a flavor.
	scaleSharedCalls = 1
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
)

// scaleItem is one application and the limits to change. Every limit is nullable:
// nil keeps the current value.
type scaleItem struct {
	appItem

	MinInstances *int    `json:"min_instances,omitempty" jsonschema:"smallest number of instances, 1 to 40"`
	MaxInstances *int    `json:"max_instances,omitempty" jsonschema:"largest number of instances, 1 to 40, not below min_instances"`
	MinFlavor    *string `json:"min_flavor,omitempty" jsonschema:"smallest instance size, a name from list_scalers or the catalog"`
	MaxFlavor    *string `json:"max_flavor,omitempty" jsonschema:"largest instance size, a name from list_scalers or the catalog"`
}

type scaleInput struct {
	Items []scaleItem `json:"items" jsonschema:"the applications to scale, at most 4; the same organisation may repeat"`
}

func (it scaleItem) hasChange() bool {
	return it.MinInstances != nil || it.MaxInstances != nil || it.MinFlavor != nil || it.MaxFlavor != nil
}

func (it scaleItem) usesFlavor() bool { return it.MinFlavor != nil || it.MaxFlavor != nil }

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
		if slices.ContainsFunc(items, scaleItem.usesFlavor) {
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
			"Scaling up costs money: call list_scalers first for the current limits and the size names, tell the user the exact new limits, confirm their intent and wait for their go-ahead before calling. " +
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

		if err := c.UpdateApplication(ctx, it.OrganisationID, it.ApplicationID, current, upd); err != nil {
			return batchResult{}, err
		}

		return batchResult{Scaling: &final}, nil
	})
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
