package tools

import (
	"context"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolListAddons = "list_addons"
	toolGetAddon   = "get_addon"
)

type listAddonsInput struct {
	orgArg
	formatArg
}

// addonItem is one add-on of a list.
type addonItem struct {
	ID       string `json:"id" jsonschema:"add-on id to pass as addon_id"`
	Name     string `json:"name"`
	Provider string `json:"provider" jsonschema:"kind of service, for example postgresql-addon"`
	Plan     string `json:"plan" jsonschema:"plan slug"`
	// Zone is set in the detailed form only.
	Zone string `json:"zone,omitempty"`
}

type addonsOutput struct {
	OrganisationID string      `json:"organisation_id"`
	Addons         []addonItem `json:"addons"`
	Count          int         `json:"count"`
	Truncated      bool        `json:"truncated" jsonschema:"true when only the first add-ons are listed"`
}

func (o addonsOutput) resultCount() int { return o.Count }

type getAddonInput struct {
	orgArg
	AddonID string `json:"addon_id" jsonschema:"add-on id from list_addons"`
	formatArg
}

// addonOutput never carries credentials: the add-on's connection settings are
// not read by this tool.
type addonOutput struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider" jsonschema:"kind of service, for example postgresql-addon"`
	Plan     string `json:"plan" jsonschema:"plan name"`
	// The fields below are set in the detailed form only.
	PlanSlug string `json:"plan_slug,omitempty"`
	Zone     string `json:"zone,omitempty"`
	RealID   string `json:"real_id,omitempty" jsonschema:"the provider's own id for the add-on"`
}

func (o addonOutput) resultCount() int { return 1 }

func registerAddons(s *Server) {
	register(s, Spec{
		Name:  toolListAddons,
		Title: "List add-ons",
		Description: "Lists the add-ons (managed services such as databases) of one organisation that this connection can access, with their provider and plan. " +
			"Use it for \"which databases do I have\". " +
			"Take organisation_id from list_organisations. Call get_addon for one add-on.",
		Access: Read,
		Class:  grants.ClassRead,
	}, func(ctx context.Context, c *clever.UserClient, in listAddonsInput) (addonsOutput, error) {
		detailed, err := in.detailed()
		if err != nil {
			return addonsOutput{}, err
		}

		if err := in.valid(); err != nil {
			return addonsOutput{}, err
		}

		addons, err := c.Addons(ctx, in.OrganisationID)
		if err != nil {
			return addonsOutput{}, err
		}

		addons, truncated := listTrim(addons)
		items := make([]addonItem, 0, len(addons))

		for _, a := range addons {
			item := addonItem{ID: clean(a.ID), Name: clean(a.Name), Provider: clean(a.ProviderID), Plan: clean(a.PlanSlug)}
			if detailed {
				item.Zone = clean(a.Zone)
			}

			items = append(items, item)
		}

		return addonsOutput{OrganisationID: clean(in.OrganisationID), Addons: items, Count: len(items), Truncated: truncated}, nil
	})

	register(s, Spec{
		Name:  toolGetAddon,
		Title: "Get an add-on",
		Description: "Shows one add-on: its provider and plan. It never shows credentials or connection settings. " +
			"Take organisation_id from list_organisations and addon_id from list_addons.",
		Access: Read,
		Class:  grants.ClassRead,
	}, func(ctx context.Context, c *clever.UserClient, in getAddonInput) (addonOutput, error) {
		detailed, err := in.detailed()
		if err != nil {
			return addonOutput{}, err
		}

		if err := in.valid(); err != nil {
			return addonOutput{}, err
		}

		if !validID(in.AddonID) {
			return addonOutput{}, badInput()
		}

		// Two upstream calls: the wall's id lookup, then the add-on.
		if err := chargeExtra(ctx, addonLookupCalls); err != nil {
			return addonOutput{}, err
		}

		a, err := c.Addon(ctx, in.OrganisationID, in.AddonID)
		if err != nil {
			return addonOutput{}, err
		}

		out := addonOutput{ID: clean(a.ID), Name: clean(a.Name), Provider: clean(a.ProviderID), Plan: clean(a.PlanName)}
		if detailed {
			out.PlanSlug, out.Zone, out.RealID = clean(a.PlanSlug), clean(a.Zone), clean(a.RealID)
		}

		return out, nil
	})
}
