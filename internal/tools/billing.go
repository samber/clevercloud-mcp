package tools

import (
	"context"
	"errors"
	"log/slog"
	"strconv"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Tools that read what an organisation has paid and has left: credits and
// invoices. They need the connection's billing switch.

const (
	toolGetCredits   = "get_credits"
	toolListInvoices = "list_invoices"

	// maxCreditOrganisations bounds one get_credits call: one request each.
	maxCreditOrganisations = 5
	// defaultInvoiceLimit is how many invoices list_invoices returns when asked for none.
	defaultInvoiceLimit = 12
	// maxInvoiceLimit mirrors the client's cap.
	maxInvoiceLimit = 36
)

// msgBillingRights answers a billing read Clever Cloud refused: the stored token
// predates the billing rights of the connector, or the account has no billing
// role in that organisation.
const msgBillingRights = "Clever Cloud refused this billing read: reconnect this connector to grant the billing rights, and check that the connected account may see billing in that organisation"

// billingError words a failed billing read: a 403 is about rights, not a generic refusal.
func billingError(ctx context.Context, index int, err error) string {
	if ce, ok := errors.AsType[*clever.Error](err); ok && ce.Kind == clever.KindForbidden {
		recordItemFailure(ctx, err, slog.Int(keyItem, index))

		return msgBillingRights
	}

	return itemError(ctx, index, err)
}

// ---------------------------------------------------------------- credits

type organisationItemInput struct {
	OrganisationID string `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
}

type creditsInput struct {
	Items []organisationItemInput `json:"items" jsonschema:"the organisations to read the credits of, at most 5"`
}

type creditsItem struct {
	OrganisationID string  `json:"organisation_id"`
	Status         string  `json:"status" jsonschema:"ok or error"`
	PrepaidCredit  float64 `json:"prepaid_credit,omitempty"`
	FreeCredit     float64 `json:"free_credit,omitempty"`
	TotalCredit    float64 `json:"total_credit,omitempty" jsonschema:"prepaid plus free"`
	Currency       string  `json:"currency,omitempty"`
	Error          string  `json:"error,omitempty" jsonschema:"what to do, when status is error"`
}

type creditsOutput struct {
	Results []creditsItem `json:"results"`
	Count   int           `json:"count"`
	Note    string        `json:"note"`
}

func (o creditsOutput) resultCount() int { return o.Count }

const noteCredits = "Credits are what is left to spend, as Clever Cloud reports them for the organisation; the amounts are in the currency shown. "

func registerGetCredits(s *Server) {
	register(s, Spec{
		Name:  toolGetCredits,
		Title: "Get credits",
		Description: "Reads the credit balance of organisations: prepaid credit, free credit and their total, in the currency Clever Cloud uses. " +
			"Use it for \"how many credits do I have left\" or \"will my balance cover this\". For what was spent over a period call get_consumption; for past invoices call list_invoices. " +
			"One result per organisation; a failing one does not stop the others. Take organisation_id from list_organisations. " +
			"Only available when the owner allowed credits and billing for this connection.",
		Access:    Read,
		Class:     grants.ClassBilling,
		TuneInput: tuneItems(toolGetCredits, minBatchItems, maxCreditOrganisations),
	}, getCredits)
}

func getCredits(ctx context.Context, c *clever.UserClient, in creditsInput) (creditsOutput, error) {
	ids, err := distinctOrganisations(in.Items, maxCreditOrganisations)
	if err != nil {
		return creditsOutput{}, err
	}

	if err := checkOrganisations(ctx, grants.ClassBilling, ids); err != nil {
		return creditsOutput{}, err
	}

	if err := chargeAll(ctx, len(ids)-1); err != nil {
		return creditsOutput{}, err
	}

	out := creditsOutput{Results: make([]creditsItem, 0, len(ids)), Note: noteCredits}

	for i, id := range ids {
		item := creditsItem{OrganisationID: clean(id)}

		credits, err := c.Credits(ctx, id)
		if err != nil {
			item.Status, item.Error = statusItemError, billingError(ctx, i, err)
			out.Results = append(out.Results, item)

			continue
		}

		item.Status = statusItemOK
		item.PrepaidCredit, item.FreeCredit, item.Currency = credits.Prepaid, credits.Free, clean(credits.Currency)
		item.TotalCredit = credits.Prepaid + credits.Free
		out.Results = append(out.Results, item)
	}

	out.Count = len(out.Results)

	return out, nil
}

// distinctOrganisations validates the organisation ids of items and drops repeats.
func distinctOrganisations(items []organisationItemInput, limit int) ([]string, error) {
	if len(items) < minBatchItems || len(items) > limit {
		return nil, newToolError(badOrganisationItems(limit))
	}

	seen := map[string]bool{}
	ids := make([]string, 0, len(items))

	for _, it := range items {
		if !validID(it.OrganisationID) {
			return nil, newToolError(badOrganisationItems(limit))
		}

		if !seen[it.OrganisationID] {
			seen[it.OrganisationID] = true

			ids = append(ids, it.OrganisationID)
		}
	}

	return ids, nil
}

func badOrganisationItems(limit int) string {
	return `invalid input: give 1 to ` + strconv.Itoa(limit) + ` items, each with an organisation_id from list_organisations; example: {"items":[{"organisation_id":"orga_..."}]}`
}

// checkOrganisations refuses the call as a whole when the grant does not allow
// class on every organisation named.
func checkOrganisations(ctx context.Context, class grants.Class, ids []string) error {
	refs := make([]grantRef, 0, len(ids))
	for i, id := range ids {
		refs = append(refs, grantRef{label: "item " + strconv.Itoa(i), ref: grants.Ref{Kind: grants.KindOrg, ID: id}})
	}

	return checkRefs(ctx, class, refs)
}

// --------------------------------------------------------------- invoices

type invoicesInput struct {
	OrganisationID string `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
	Limit          int    `json:"limit,omitempty" jsonschema:"how many of the most recent invoices, 1 to 36; 12 when left out"`
}

type invoiceItem struct {
	Number       string  `json:"number"`
	Status       string  `json:"status,omitempty"`
	Date         string  `json:"date,omitempty"`
	TotalExclTax float64 `json:"total_excluding_tax"`
	TotalTax     float64 `json:"total_tax"`
	Currency     string  `json:"currency,omitempty"`
}

type invoicesOutput struct {
	Invoices []invoiceItem `json:"invoices" jsonschema:"most recent first, as Clever Cloud lists them"`
	Count    int           `json:"count"`
}

func (o invoicesOutput) resultCount() int { return o.Count }

func registerListInvoices(s *Server) {
	register(s, Spec{
		Name:  toolListInvoices,
		Title: "List invoices",
		Description: "Lists the most recent invoices of an organisation: number, status, date and totals with and without tax. " +
			"Use it for \"what did I pay\" or \"show my invoices\". It does not return the invoice documents. For the balance left call get_credits; for current usage call get_consumption. " +
			"Take organisation_id from list_organisations. Only available when the owner allowed credits and billing for this connection.",
		Access: Read,
		Class:  grants.ClassBilling,
	}, listInvoices)
}

func listInvoices(ctx context.Context, c *clever.UserClient, in invoicesInput) (invoicesOutput, error) {
	limit := in.Limit

	switch {
	case limit == 0:
		limit = defaultInvoiceLimit
	case limit < 1 || limit > maxInvoiceLimit:
		return invoicesOutput{}, badInput()
	}

	if !validID(in.OrganisationID) {
		return invoicesOutput{}, badInput()
	}

	invoices, err := c.Invoices(ctx, in.OrganisationID, limit)
	if err != nil {
		if ce, ok := errors.AsType[*clever.Error](err); ok && ce.Kind == clever.KindForbidden {
			return invoicesOutput{}, newToolError(msgBillingRights)
		}

		return invoicesOutput{}, err
	}

	items := make([]invoiceItem, 0, len(invoices))
	for _, inv := range invoices {
		items = append(items, invoiceItem{
			Number: clean(inv.Number), Status: clean(inv.Status), Date: clean(inv.Date),
			TotalExclTax: inv.TotalExclTax, TotalTax: inv.TotalTax, Currency: clean(inv.Currency),
		})
	}

	return invoicesOutput{Invoices: items, Count: len(items)}, nil
}
