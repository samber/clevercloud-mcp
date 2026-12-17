package tools

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolListAddonProviders = "list_addon_providers"
	toolGetZoneInfo        = "get_zone_info"

	// maxPlansPerProvider caps the plans shown for one provider: a provider can
	// offer dozens of sizes, and the first ones tell the assistant what exists.
	maxPlansPerProvider = 30
	// maxZoneFilterRunes bounds the zone name filter: no zone name or tag is
	// longer, so a longer filter is a mistake or an attempt to flood the logs.
	maxZoneFilterRunes = 64
)

type listAddonProvidersInput struct {
	formatArg
}

type addonPlanItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// PricePerMonth is set in the detailed form only.
	PricePerMonth *float64 `json:"price_per_month,omitempty" jsonschema:"monthly price in euros, as Clever Cloud lists it"`
}

type addonProviderItem struct {
	ID          string          `json:"id" jsonschema:"provider id, for example postgresql-addon: the kind of service"`
	Name        string          `json:"name"`
	Status      string          `json:"status,omitempty" jsonschema:"for example RELEASE or BETA_PUB"`
	Description string          `json:"description,omitempty"`
	Plans       []addonPlanItem `json:"plans"`
	MorePlans   bool            `json:"more_plans" jsonschema:"true when the provider has more plans than listed"`
	// Regions is set in the detailed form only.
	Regions []string `json:"regions,omitempty" jsonschema:"zones where the provider is offered"`
}

type addonProvidersOutput struct {
	Providers []addonProviderItem `json:"providers"`
	Count     int                 `json:"count"`
	Truncated bool                `json:"truncated" jsonschema:"true when only the first providers are listed"`
}

func (o addonProvidersOutput) resultCount() int { return o.Count }

type getZoneInfoInput struct {
	Name string `json:"name,omitempty" jsonschema:"keep only the zones whose id, name or a tag contains this text, case-insensitive; for example par or eu"`
}

type zoneItem struct {
	ID       string   `json:"id" jsonschema:"zone id, for example par"`
	Name     string   `json:"name,omitempty"`
	Provider string   `json:"provider,omitempty"`
	Tags     []string `json:"tags" jsonschema:"labels such as the region or the infrastructure; untrusted text"`
}

type zonesOutput struct {
	Zones     []zoneItem `json:"zones"`
	Count     int        `json:"count"`
	Truncated bool       `json:"truncated" jsonschema:"true when only the first zones are listed"`
}

func (o zonesOutput) resultCount() int { return o.Count }

func registerCatalogs(s *Server) {
	register(s, Spec{
		Name:  toolListAddonProviders,
		Title: "List add-on types",
		Description: "Lists the kinds of add-on (managed services such as PostgreSQL or Redis) that CAN be created on Clever Cloud, with their plans. " +
			"It is the catalog, not the user's add-ons: for the databases an organisation already has, call list_addons. " +
			"It needs no organisation_id; take organisation_id from list_organisations only for list_addons. Use it for \"which databases can I create\" or \"what plans exist\".",
		Access: Read,
		Class:  grants.ClassRead,
	}, listAddonProviders)

	register(s, Spec{
		Name:  toolGetZoneInfo,
		Title: "Get zones",
		Description: "Lists the zones (regions) where Clever Cloud can run applications and add-ons: id, name, provider and tags. " +
			"Use it for \"where can I deploy\" or to read the zone id shown by list_applications. " +
			"Give name to keep only matching zones. It is the catalog, not where the user's applications run (list_applications with response_format detailed). " +
			"It needs no organisation_id; applications and add-ons come from list_organisations and the list tools.",
		Access: Read,
		Class:  grants.ClassRead,
	}, getZoneInfo)
}

func listAddonProviders(ctx context.Context, c *clever.UserClient, in listAddonProvidersInput) (addonProvidersOutput, error) {
	detailed, err := in.detailed()
	if err != nil {
		return addonProvidersOutput{}, err
	}

	providers, err := c.AddonProviders(ctx)
	if err != nil {
		return addonProvidersOutput{}, err
	}

	providers, truncated := listTrim(providers)
	items := make([]addonProviderItem, 0, len(providers))

	for _, p := range providers {
		item := addonProviderItem{
			ID: clean(p.ID), Name: clean(p.Name), Status: clean(p.Status), Description: clean(p.Description),
			Plans: make([]addonPlanItem, 0, min(len(p.Plans), maxPlansPerProvider)), MorePlans: len(p.Plans) > maxPlansPerProvider,
		}

		for _, pl := range p.Plans[:min(len(p.Plans), maxPlansPerProvider)] {
			plan := addonPlanItem{ID: clean(pl.ID), Name: clean(pl.Name)}
			if detailed {
				price := pl.Price
				plan.PricePerMonth = &price
			}

			item.Plans = append(item.Plans, plan)
		}

		if detailed {
			item.Regions = cleanAll(p.Regions)
		}

		items = append(items, item)
	}

	return addonProvidersOutput{Providers: items, Count: len(items), Truncated: truncated}, nil
}

func getZoneInfo(ctx context.Context, c *clever.UserClient, in getZoneInfoInput) (zonesOutput, error) {
	if utf8.RuneCountInString(in.Name) > maxZoneFilterRunes {
		return zonesOutput{}, newToolError(`invalid input: name is a short text such as "par"; example: {"name":"par"}`)
	}

	zones, err := c.Zones(ctx)
	if err != nil {
		return zonesOutput{}, err
	}

	filter := strings.ToLower(strings.TrimSpace(in.Name))
	kept := make([]clever.Zone, 0, len(zones))

	for _, z := range zones {
		if filter == "" || zoneMatches(z, filter) {
			kept = append(kept, z)
		}
	}

	kept, truncated := listTrim(kept)
	items := make([]zoneItem, 0, len(kept))

	for _, z := range kept {
		items = append(items, zoneItem{ID: clean(z.ID), Name: clean(z.Name), Provider: clean(z.Provider), Tags: nonNil(cleanAll(z.Tags))})
	}

	return zonesOutput{Zones: items, Count: len(items), Truncated: truncated}, nil
}

// zoneMatches reports whether a zone's id, name or one of its tags contains
// filter, which is lower case.
func zoneMatches(z clever.Zone, filter string) bool {
	if strings.Contains(strings.ToLower(z.ID), filter) || strings.Contains(strings.ToLower(z.Name), filter) {
		return true
	}

	return slices.ContainsFunc(z.Tags, func(tag string) bool { return strings.Contains(strings.ToLower(tag), filter) })
}
