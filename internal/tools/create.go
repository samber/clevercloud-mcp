package tools

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Tools that create applications and add-ons, and the catalog read they need.
// A create can cost money, so the server estimates the monthly cost and refuses
// above confirmCostThresholdEUR unless the user accepted at least that amount.

const (
	toolListRuntimes       = "list_runtimes"
	toolCreateApplications = "create_applications"
	toolCreateAddons       = "create_addons"

	// maxCreateItems bounds one create call: each item is a request that may start
	// something that costs money, and the catalog read comes on top.
	maxCreateItems = 5
	// createCatalogCalls is the one catalog read a create call makes for all its items.
	createCatalogCalls = 1

	// createdVerb words the cost-guard refusals of the create tools.
	createdVerb = "created"

	// costRule is the sentence every create description carries: the guard the
	// server enforces, worded for the assistant.
	costRule = "Creating costs money. Ask the user for permission before creating anything whose estimated cost is above 100 EUR per month: tell them the estimate, " +
		"and only after they agree pass that amount as accept_monthly_cost_eur; the server refuses a create above 100 EUR per month without it. "
)

// --------------------------------------------------------------- runtimes

type runtimeItem struct {
	Type        string `json:"runtime_type" jsonschema:"value of runtime_type in create_applications"`
	Version     string `json:"version,omitempty"`
	Name        string `json:"name,omitempty"`
	VariantID   string `json:"runtime_variant" jsonschema:"value of runtime_variant in create_applications"`
	VariantSlug string `json:"variant_slug,omitempty"`
	Available   bool   `json:"available" jsonschema:"false for a runtime that is disabled or not released yet"`
}

type runtimesOutput struct {
	Runtimes []runtimeItem `json:"runtimes"`
	Count    int           `json:"count"`
}

func (o runtimesOutput) resultCount() int { return o.Count }

func registerListRuntimes(s *Server) {
	register(s, Spec{
		Name:  toolListRuntimes,
		Title: "List runtimes",
		Description: "Lists the runtimes an application can be created with (Node.js, Python, Docker and so on): the runtime_type and runtime_variant that create_applications needs. " +
			"Call it before create_applications. It reads the public catalog and needs no ids. For zones call get_zone_info; for instance sizes and their prices call list_scalers.",
		Access: Read,
		Class:  grants.ClassRead,
	}, func(ctx context.Context, c *clever.UserClient, _ noInput) (runtimesOutput, error) {
		runtimes, err := c.Runtimes(ctx)
		if err != nil {
			return runtimesOutput{}, err
		}

		items := make([]runtimeItem, 0, len(runtimes))
		for _, r := range runtimes {
			items = append(items, runtimeItem{
				Type: clean(r.Type), Version: clean(r.Version), Name: clean(r.Name),
				VariantID: clean(r.VariantID), VariantSlug: clean(r.VariantSlug),
				Available: r.Enabled && !r.ComingSoon,
			})
		}

		return runtimesOutput{Runtimes: items, Count: len(items)}, nil
	})
}

// ----------------------------------------------------------- joining a grant

// joinSelection adds a created resource to the connection's selection when that
// selection lists resources ("Only these"): otherwise the connection could not
// use what it made. It returns a warning for the user when that failed; the
// resource exists either way. It adds nothing under "All", which covers it.
func (s *Server) joinSelection(ctx context.Context, kind grants.Kind, id string) string {
	st, ok := stateFrom(ctx)
	if !ok || st.grant.ResourceMode != grants.ModeOnly {
		return ""
	}

	const msgNotJoined = "created, but it could not be added to this connection's selection, so this connection cannot see it until you reconnect the connector and select it"

	if s.deps.GrantItems == nil {
		return msgNotJoined
	}

	userID, clientID, ok := identity(ctx)
	if !ok {
		return msgNotJoined
	}

	if err := s.deps.GrantItems.AddGrantItem(ctx, userID, clientID, kind, id); err != nil {
		// The cause may name the database: only its class is logged.
		s.deps.logger().WarnContext(ctx, "tools: created resource not added to the grant", slog.String(keyErrorClass, errorClassGrantRead))

		return msgNotJoined
	}

	return ""
}

// ----------------------------------------------------- create applications

type createApplicationItem struct {
	OrganisationID       string   `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
	Name                 string   `json:"name" jsonschema:"name of the new application, not blank"`
	Zone                 string   `json:"zone" jsonschema:"zone id from get_zone_info, for example par"`
	RuntimeType          string   `json:"runtime_type" jsonschema:"runtime_type from list_runtimes, for example node"`
	RuntimeVariant       string   `json:"runtime_variant" jsonschema:"runtime_variant from list_runtimes"`
	MinFlavor            string   `json:"min_flavor" jsonschema:"smallest instance size, a name from list_scalers, for example XS"`
	MaxFlavor            string   `json:"max_flavor" jsonschema:"largest instance size, a name from list_scalers; the cost estimate uses the dearer of the two sizes"`
	MinInstances         int      `json:"min_instances" jsonschema:"fewest instances, at least 1"`
	MaxInstances         int      `json:"max_instances" jsonschema:"most instances, at most 40; the cost estimate uses it"`
	AcceptMonthlyCostEUR *float64 `json:"accept_monthly_cost_eur,omitempty" jsonschema:"the monthly cost in EUR the user agreed to; needed only when the estimate is above 100"`
}

type createApplicationsInput struct {
	Items []createApplicationItem `json:"items" jsonschema:"the applications to create, at most 5"`
}

const exampleCreateApplication = `{"items":[{"organisation_id":"orga_...","name":"my-api","zone":"par","runtime_type":"node","runtime_variant":"...","min_flavor":"XS","max_flavor":"S","min_instances":1,"max_instances":2}]}`

func (it createApplicationItem) valid() bool {
	return validID(it.OrganisationID) && strings.TrimSpace(it.Name) != "" &&
		it.Zone != "" && it.RuntimeType != "" && it.RuntimeVariant != "" && it.MinFlavor != "" && it.MaxFlavor != "" &&
		it.MinInstances >= 1 && it.MinInstances <= it.MaxInstances && it.MaxInstances <= maxScaleInstances
}

var createApplicationBatch = batchTool[createApplicationItem]{
	verb: "created",
	note: batchSummaryNote + "A new application has no code yet: push code to it, or link a repository in the Clever Cloud console, before it runs anything. " +
		"Creating can cost money once it runs instances.",
	badInput: fmt.Sprintf(
		`invalid input: give %d to %d items, each with organisation_id, name, zone, runtime_type, runtime_variant, min_flavor, max_flavor, min_instances (1 or more) and max_instances (at most %d); example: %s`,
		minBatchItems, maxCreateItems, maxScaleInstances, exampleCreateApplication),
	maxItems: maxCreateItems,
	target:   func(it createApplicationItem) (string, string) { return it.OrganisationID, "" },
	valid:    createApplicationItem.valid,
	key:      func(it createApplicationItem) string { return itemIDs(it.OrganisationID, it.Name) },
	calls:    oneCall[createApplicationItem],
	shared:   func([]createApplicationItem) int { return createCatalogCalls },
	hints:    errorHints{refused: "Clever Cloud refused the creation: check the zone (get_zone_info), the runtime (list_runtimes) and the sizes (list_scalers), and that the name is free"},
	class:    grants.ClassCreate,
	refs: func(items []createApplicationItem) []grantRef {
		return organisationRefs(len(items), func(i int) string { return items[i].OrganisationID })
	},
}

// organisationRefs names the organisation of each item, labelled "item i".
func organisationRefs(n int, orgOf func(i int) string) []grantRef {
	refs := make([]grantRef, 0, n)
	for i := range n {
		refs = append(refs, grantRef{label: fmt.Sprintf("item %d", i), ref: grants.Ref{Kind: grants.KindOrg, ID: orgOf(i)}})
	}

	return refs
}

func registerCreateApplications(s *Server) {
	register(s, Spec{
		Name:  toolCreateApplications,
		Title: "Create applications",
		Description: "Creates applications now, each with a runtime, a zone and scaling limits. The new application is empty: it needs code pushed to it before it runs. " +
			"Use it for \"create an app\" or \"set up a Node.js application\". To change an existing application's limits call scale_applications; to remove one call delete_applications. " +
			costRule +
			"The estimate is the price of the dearer of min_flavor and max_flavor times max_instances for a month; a min_flavor dearer than max_flavor, or a size whose price cannot be found, is refused. " +
			"It runs immediately: tell the user what you will create and wait for their go-ahead. One result per item, with the new id; the call is not atomic. " +
			"Take organisation_id from list_organisations, runtime_type and runtime_variant from list_runtimes, zone from get_zone_info, and sizes with their prices from list_scalers.",
		Access:    Write,
		Class:     grants.ClassCreate,
		TuneInput: tuneItems(toolCreateApplications, minBatchItems, maxCreateItems),
	}, s.createApplications)
}

func (s *Server) createApplications(ctx context.Context, c *clever.UserClient, in createApplicationsInput) (batchOutput[createApplicationItem], error) {
	catalog := lazyCatalog(c.Flavors)

	return runBatch(ctx, s.deps.clock, createApplicationBatch, in.Items, func(ctx context.Context, _ int, it createApplicationItem) (batchResult, error) {
		flavors, err := catalog(ctx)
		if err != nil {
			return batchResult{}, err
		}

		maxFlavor, found := flavorByName(flavors, it.MaxFlavor)
		if !found {
			return batchResult{}, newToolError(fmt.Sprintf(msgPriceUnknown, createdVerb, "the size "+clean(it.MaxFlavor), "check the size names with list_scalers"))
		}

		minFlavor, found := flavorByName(flavors, it.MinFlavor)
		if !found {
			return batchResult{}, newToolError(fmt.Sprintf(msgPriceUnknown, createdVerb, "the size "+clean(it.MinFlavor), "check the size names with list_scalers"))
		}

		if !flavorsInOrder(minFlavor, maxFlavor) {
			return batchResult{}, newToolError(fmt.Sprintf(msgFlavorOrder, createdVerb, clean(it.MinFlavor), clean(it.MaxFlavor)))
		}

		if d := guardCost(createdVerb, monthlyApplicationCost(minFlavor, maxFlavor, it.MaxInstances), it.AcceptMonthlyCostEUR); d.refusal != "" {
			return batchResult{}, newToolError(d.refusal)
		}

		created, err := c.CreateApplication(ctx, it.OrganisationID, clever.ApplicationCreate{
			Name: it.Name, Zone: it.Zone, InstanceType: it.RuntimeType, InstanceVariant: it.RuntimeVariant,
			MinFlavor: it.MinFlavor, MaxFlavor: it.MaxFlavor, MinInstances: it.MinInstances, MaxInstances: it.MaxInstances,
		})
		if err != nil {
			return batchResult{}, err
		}

		return batchResult{
			ID: clean(created.ID), Name: clean(created.Name),
			Warning: s.joinSelection(ctx, grants.KindApp, created.ID),
		}, nil
	})
}

// lazyCatalog wraps a catalog read so it runs at most once per call, on first
// use: the batch charged one request for it up front, and a call whose items are
// all refused before this point sends none.
func lazyCatalog[T any](read func(context.Context) ([]T, error)) func(context.Context) ([]T, error) {
	var (
		loaded bool
		cached []T
		err    error
	)

	return func(ctx context.Context) ([]T, error) {
		if !loaded {
			cached, err = read(ctx)
			loaded = true
		}

		return cached, err
	}
}

// ---------------------------------------------------------- create add-ons

type createAddonItem struct {
	OrganisationID       string            `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
	Name                 string            `json:"name" jsonschema:"name of the new add-on, not blank"`
	ProviderID           string            `json:"provider_id" jsonschema:"provider id from list_addon_providers, for example postgresql-addon"`
	Plan                 string            `json:"plan" jsonschema:"plan id of that provider, from list_addon_providers"`
	Region               string            `json:"region" jsonschema:"zone id from get_zone_info, for example par"`
	Options              map[string]string `json:"options,omitempty" jsonschema:"provider-specific settings, such as a version; at most 16"`
	AcceptMonthlyCostEUR *float64          `json:"accept_monthly_cost_eur,omitempty" jsonschema:"the monthly cost in EUR the user agreed to; needed only when the plan costs more than 100"`
}

// Add-on answer notes. Billing is mentioned only for a plan that costs something.
const (
	addonLinkNote   = "Link it to an application in the Clever Cloud console, or read its connection settings with list_env on the add-on's application once linked."
	addonBilledNote = "A new add-on is billed from now on. "
	addonFreeNote   = "The plan of a new add-on is free (0 EUR per month). "
)

// addonNote words the answer of create_addons from the plans of the items that
// were created: billing is stated for a priced plan, a free plan is said to be
// free, and a call that created nothing says neither.
func addonNote(results []batchResult) string {
	var billed, free bool

	for _, r := range results {
		switch {
		case r.billable == nil:
		case *r.billable:
			billed = true
		default:
			free = true
		}
	}

	note := batchSummaryNote

	switch {
	case billed:
		note += addonBilledNote
	case free:
		note += addonFreeNote
	}

	return note + addonLinkNote
}

type createAddonsInput struct {
	Items []createAddonItem `json:"items" jsonschema:"the add-ons to create, at most 5"`
}

const exampleCreateAddon = `{"items":[{"organisation_id":"orga_...","name":"my-db","provider_id":"postgresql-addon","plan":"...","region":"par"}]}`

func (it createAddonItem) valid() bool {
	return validID(it.OrganisationID) && strings.TrimSpace(it.Name) != "" && it.ProviderID != "" && it.Plan != "" && it.Region != ""
}

var createAddonBatch = batchTool[createAddonItem]{
	verb:    "created",
	note:    batchSummaryNote + addonLinkNote,
	noteFor: addonNote,
	badInput: fmt.Sprintf(
		`invalid input: give %d to %d items, each with organisation_id, name, provider_id, plan and region from the catalog tools; example: %s`,
		minBatchItems, maxCreateItems, exampleCreateAddon),
	maxItems: maxCreateItems,
	target:   func(it createAddonItem) (string, string) { return it.OrganisationID, "" },
	valid:    createAddonItem.valid,
	key:      func(it createAddonItem) string { return itemIDs(it.OrganisationID, it.ProviderID, it.Name) },
	calls:    oneCall[createAddonItem],
	shared:   func([]createAddonItem) int { return createCatalogCalls },
	hints:    errorHints{refused: "Clever Cloud refused the creation: check the provider and plan (list_addon_providers), the zone (get_zone_info) and the options"},
	class:    grants.ClassCreate,
	refs: func(items []createAddonItem) []grantRef {
		return organisationRefs(len(items), func(i int) string { return items[i].OrganisationID })
	},
}

func registerCreateAddons(s *Server) {
	register(s, Spec{
		Name:  toolCreateAddons,
		Title: "Create add-ons",
		Description: "Creates managed add-ons now, such as a PostgreSQL database, from a provider, a plan and a zone. " +
			"Use it for \"create a database\" or \"add a Redis\". To see providers, plans and prices call list_addon_providers first. To remove an add-on call delete_addons. " +
			costRule +
			"The estimate is the plan's monthly price from the catalog; if the plan's price cannot be found, the item is refused. " +
			"It runs immediately: tell the user what you will create and wait for their go-ahead. One result per item, with the new id; the call is not atomic. " +
			"Take organisation_id from list_organisations, provider_id and plan from list_addon_providers, and region from get_zone_info.",
		Access:    Write,
		Class:     grants.ClassCreate,
		TuneInput: tuneItems(toolCreateAddons, minBatchItems, maxCreateItems),
	}, s.createAddons)
}

func (s *Server) createAddons(ctx context.Context, c *clever.UserClient, in createAddonsInput) (batchOutput[createAddonItem], error) {
	catalog := lazyCatalog(c.AddonProviders)

	return runBatch(ctx, s.deps.clock, createAddonBatch, in.Items, func(ctx context.Context, _ int, it createAddonItem) (batchResult, error) {
		providers, err := catalog(ctx)
		if err != nil {
			return batchResult{}, err
		}

		price, found := planPrice(providers, it.ProviderID, it.Plan)
		if !found {
			return batchResult{}, newToolError(fmt.Sprintf(msgPriceUnknown, createdVerb, "this plan", "check provider_id and plan with list_addon_providers"))
		}

		if d := guardCost(createdVerb, roundUpCents(price), it.AcceptMonthlyCostEUR); d.refusal != "" {
			return batchResult{}, newToolError(d.refusal)
		}

		created, err := c.CreateAddon(ctx, it.OrganisationID, clever.AddonCreate{
			Name: it.Name, ProviderID: it.ProviderID, Plan: it.Plan, Region: it.Region, Options: it.Options,
		})
		if err != nil {
			return batchResult{}, err
		}

		priced := price > 0

		return batchResult{
			ID: clean(created.ID), Name: clean(created.Name),
			Warning:  s.joinSelection(ctx, grants.KindAddon, created.ID),
			billable: &priced,
		}, nil
	})
}
