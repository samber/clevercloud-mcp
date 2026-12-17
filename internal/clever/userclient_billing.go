package clever

import (
	"context"
	"net/url"
	"strconv"
)

const (
	// maxInvoicesListed bounds the invoices one read returns: a year of monthly
	// invoices fits, and the cap keeps a long history from filling the answer.
	maxInvoicesListed = 36
)

var (
	opGetCredits   = mustOp("get_credits")
	opListInvoices = mustOp("list_invoices")
)

// Credits is the credit balance of an organisation, in Currency.
//
// The wire shape is a guess (see CLAUDE.md "GUESS / verify at smoke test"):
// prepaidCredit, freeCredit and currency, from a client SDK.
type Credits struct {
	Prepaid  float64
	Free     float64
	Currency string
}

// Invoice is one invoice of an organisation. The fields are guesses, see Credits.
type Invoice struct {
	Number       string
	Status       string
	Date         string
	TotalExclTax float64
	TotalTax     float64
	Currency     string
}

type creditsWire struct {
	Prepaid  float64 `json:"prepaidCredit"`
	Free     float64 `json:"freeCredit"`
	Currency string  `json:"currency"`
}

type invoiceWire struct {
	Number       string  `json:"invoice_number"`
	Status       string  `json:"status"`
	Date         string  `json:"emission_date"`
	TotalExclTax float64 `json:"total_tax_excluded"`
	TotalTax     float64 `json:"total_tax"`
	Currency     string  `json:"currency"`
}

func billingParams(org string) map[string]string { return map[string]string{orgParamV4: org} }

// Credits returns the credit balance of an organisation. The grant's billing
// switch is checked by the wall.
func (u *UserClient) Credits(ctx context.Context, org string) (Credits, error) {
	var w creditsWire
	if err := u.get(ctx, opGetCredits, billingParams(org), nil, &w); err != nil {
		return Credits{}, err
	}

	return Credits(w), nil
}

// Invoices returns the most recent invoices of an organisation, at most limit
// (and never more than maxInvoicesListed). A limit below one asks for the maximum.
func (u *UserClient) Invoices(ctx context.Context, org string, limit int) ([]Invoice, error) {
	if limit < 1 || limit > maxInvoicesListed {
		limit = maxInvoicesListed
	}

	query := url.Values{"limit": {strconv.Itoa(limit)}}

	var wire []invoiceWire
	if err := u.get(ctx, opListInvoices, billingParams(org), query, &wire); err != nil {
		return nil, err
	}

	// The cap holds even when the server ignores the query.
	if len(wire) > limit {
		wire = wire[:limit]
	}

	out := make([]Invoice, 0, len(wire))
	for _, w := range wire {
		out = append(out, Invoice(w))
	}

	return out, nil
}
