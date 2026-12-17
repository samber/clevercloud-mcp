package clevertest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
)

const (
	// defaultCurrency is the currency of a balance seeded without one.
	defaultCurrency = "EUR"
	// createdAppPrefix and createdAddonPrefix start the ids the fake gives to
	// resources created through the API.
	createdAppPrefix   = "app_created_"
	createdAddonPrefix = "addon_created_"
	// fieldLimit is the query parameter that caps the invoice list.
	fieldLimit = "limit"
)

// handleLifecycle serves the billing reads and the create and delete routes. The
// caller holds c.s.mu and has resolved the organisation o. Like the real routes,
// an application create and delete answer with data a caller must not read: the
// create answer is the whole application view.
func (c *call) handleLifecycle(o *orgState) (int, any) {
	switch c.op.Name {
	case "get_credits":
		currency := o.credits.Currency
		if currency == "" {
			currency = defaultCurrency
		}

		return http.StatusOK, map[string]any{
			"prepaidCredit": o.credits.Prepaid, "freeCredit": o.credits.Free, "currency": currency,
		}
	case "list_invoices":
		return http.StatusOK, c.invoiceViews(o)
	case "create_application":
		return c.createApplication(o)
	case "create_addon":
		return c.createAddon(o)
	case "delete_application":
		i := slices.IndexFunc(o.apps, func(a *appState) bool { return a.ID == c.params["appId"] })
		if i < 0 {
			return errorAnswer(http.StatusNotFound, "application not found")
		}

		o.apps = slices.Delete(o.apps, i, i+1)

		return http.StatusOK, messageView("Application deleted")
	default:
		a := o.addon(c.params["addonId"])
		if a == nil {
			return errorAnswer(http.StatusNotFound, "add-on not found")
		}

		o.addons = slices.DeleteFunc(o.addons, func(x *addonState) bool { return x == a })

		return http.StatusOK, messageView("Add-on deleted")
	}
}

func (c *call) invoiceViews(o *orgState) []any {
	limit := len(o.invoices)

	if raw := c.r.URL.Query().Get(fieldLimit); raw != "" {
		var n int
		if _, err := fmt.Sscanf(raw, "%d", &n); err == nil && n >= 0 && n < limit {
			limit = n
		}
	}

	out := make([]any, 0, limit)

	for _, inv := range o.invoices[:limit] {
		out = append(out, map[string]any{
			"invoice_number": inv.Number, keyStatus: inv.Status, "emission_date": inv.Date,
			"total_tax_excluded": inv.TotalExclTax, "total_tax": inv.TotalTax, "currency": defaultCurrency,
		})
	}

	return out
}

// createApplication adds an application. The name is required, as in the real schema.
func (c *call) createApplication(o *orgState) (int, any) {
	var body struct {
		Name         string `json:"name"`
		Zone         string `json:"zone"`
		InstanceType string `json:"instanceType"`
		MinFlavor    string `json:"minFlavor"`
		MaxFlavor    string `json:"maxFlavor"`
		MinInstances int    `json:"minInstances"`
		MaxInstances int    `json:"maxInstances"`
	}

	if err := json.Unmarshal(c.body, &body); err != nil || body.Name == "" {
		return errorAnswer(http.StatusBadRequest, "name is required")
	}

	c.s.createSeq++
	a := &appState{
		App:          App{ID: fmt.Sprintf("%s%d", createdAppPrefix, c.s.createSeq), Name: body.Name},
		minInstances: max(body.MinInstances, 1), maxInstances: max(body.MaxInstances, 1),
		minFlavor: body.MinFlavor, maxFlavor: body.MaxFlavor,
	}
	o.apps = append(o.apps, a)

	return http.StatusOK, appView(o, a)
}

// createAddon adds an add-on. The name, provider, plan and region are required.
func (c *call) createAddon(o *orgState) (int, any) {
	var body struct {
		Name       string `json:"name"`
		ProviderID string `json:"providerId"`
		Plan       string `json:"plan"`
		Region     string `json:"region"`
	}

	if err := json.Unmarshal(c.body, &body); err != nil || body.Name == "" || body.ProviderID == "" || body.Plan == "" || body.Region == "" {
		return errorAnswer(http.StatusBadRequest, "name, plan, providerId and region are required")
	}

	c.s.createSeq++
	a := &addonState{Addon: Addon{
		ID:     fmt.Sprintf("%s%d", createdAddonPrefix, c.s.createSeq),
		RealID: fmt.Sprintf("real_created_%d", c.s.createSeq),
		Name:   body.Name, Provider: body.ProviderID,
	}}
	o.addons = append(o.addons, a)

	return http.StatusOK, addonView(a)
}
