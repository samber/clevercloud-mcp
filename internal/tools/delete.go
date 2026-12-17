package tools

import (
	"context"
	"fmt"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Tools that delete an application or an add-on. A deletion cannot be undone, so
// the owner turns it on per connection, and the description tells the assistant to
// name what will go and wait for the user's go-ahead.

const (
	toolDeleteApplications = "delete_applications"
	toolDeleteAddons       = "delete_addons"

	// maxDeleteItems bounds one delete call: each item is final.
	maxDeleteItems = 5

	deleteRule = "This cannot be undone: the code, variables, domains and (for an add-on) the data are lost. " +
		"Name every item you will delete, with its name from the list tools, and wait for the user's explicit go-ahead before calling. "
)

// ---------------------------------------------------------- applications

type deleteApplicationsInput struct {
	Items []appItem `json:"items" jsonschema:"the applications to delete for good, at most 5"`
}

var deleteApplicationBatch = batchTool[appItem]{
	verb:     "deleted",
	note:     batchSummaryNote + "A deleted application is gone for good, with its variables and domains.",
	badInput: badAppItems(maxDeleteItems),
	maxItems: maxDeleteItems,
	target:   appItem.target, valid: appItem.valid, key: appItem.key,
	calls: oneCall[appItem], shared: noSharedCalls[appItem],
	hints: errorHints{},
	class: grants.ClassDelete,
}

func registerDeleteApplications(s *Server) {
	register(s, Spec{
		Name:  toolDeleteApplications,
		Title: "Delete applications",
		Description: "Deletes applications for good. Use it only when the user asks to delete or remove an application; to turn one off without losing it call stop_applications. " +
			deleteRule +
			"One result per item; the call is not atomic. Take organisation_id from list_organisations and application_id from list_applications. " +
			"Only available when the owner allowed deletions for this connection, with read-write access.",
		Access:    Destroy,
		Class:     grants.ClassDelete,
		TuneInput: tuneItems(toolDeleteApplications, minBatchItems, maxDeleteItems),
	}, s.deleteApplications)
}

func (s *Server) deleteApplications(ctx context.Context, c *clever.UserClient, in deleteApplicationsInput) (batchOutput[appItem], error) {
	return runBatch(ctx, s.deps.clock, deleteApplicationBatch, in.Items, writeOnly(
		func(ctx context.Context, it appItem) error {
			return c.DeleteApplication(ctx, it.OrganisationID, it.ApplicationID)
		},
		func(it appItem) batchResult { return batchResult{ApplicationID: clean(it.ApplicationID)} },
	))
}

// --------------------------------------------------------------- add-ons

type deleteAddonItem struct {
	OrganisationID string `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
	AddonID        string `json:"addon_id" jsonschema:"add-on id from list_addons"`
}

func (it deleteAddonItem) target() (string, string) { return it.OrganisationID, it.AddonID }
func (it deleteAddonItem) valid() bool              { return validID(it.OrganisationID) && validID(it.AddonID) }

func (it deleteAddonItem) key() string { return itemIDs(it.OrganisationID, it.AddonID) }

type deleteAddonsInput struct {
	Items []deleteAddonItem `json:"items" jsonschema:"the add-ons to delete for good, at most 5"`
}

var deleteAddonBatch = batchTool[deleteAddonItem]{
	verb: "deleted",
	note: batchSummaryNote + "A deleted add-on is gone for good, with its data.",
	badInput: fmt.Sprintf(`invalid input: give %d to %d items, each with organisation_id and addon_id from the list tools; example: {"items":[{"organisation_id":"orga_...","addon_id":"addon_..."}]}`,
		minBatchItems, maxDeleteItems),
	maxItems: maxDeleteItems,
	target:   deleteAddonItem.target, valid: deleteAddonItem.valid, key: deleteAddonItem.key,
	calls: oneCall[deleteAddonItem], shared: noSharedCalls[deleteAddonItem],
	hints: errorHints{},
	class: grants.ClassDelete,
	refs: func(items []deleteAddonItem) []grantRef {
		refs := make([]grantRef, 0, len(items))
		for i, it := range items {
			refs = append(refs, grantRef{label: fmt.Sprintf("item %d", i), ref: grants.Ref{Kind: grants.KindAddon, Org: it.OrganisationID, ID: it.AddonID}})
		}

		return refs
	},
}

func registerDeleteAddons(s *Server) {
	register(s, Spec{
		Name:  toolDeleteAddons,
		Title: "Delete add-ons",
		Description: "Deletes managed add-ons, such as a database, for good, with their data. Use it only when the user asks to delete or remove an add-on. " +
			deleteRule +
			"One result per item; the call is not atomic. Take organisation_id from list_organisations and addon_id from list_addons. " +
			"Only available when the owner allowed deletions for this connection, with read-write access.",
		Access:    Destroy,
		Class:     grants.ClassDelete,
		TuneInput: tuneItems(toolDeleteAddons, minBatchItems, maxDeleteItems),
	}, s.deleteAddons)
}

func (s *Server) deleteAddons(ctx context.Context, c *clever.UserClient, in deleteAddonsInput) (batchOutput[deleteAddonItem], error) {
	return runBatch(ctx, s.deps.clock, deleteAddonBatch, in.Items, writeOnly(
		func(ctx context.Context, it deleteAddonItem) error {
			return c.DeleteAddon(ctx, it.OrganisationID, it.AddonID)
		},
		func(it deleteAddonItem) batchResult { return batchResult{ID: clean(it.AddonID)} },
	))
}
