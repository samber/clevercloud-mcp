package tools

import (
	"context"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mask"
)

const (
	toolListEnv = "list_env"

	// envNote tells the assistant, in every answer, that masking is deliberate.
	envNote = "Values shown as " + mask.Masked + " are masked on purpose: variables whose name looks secret, values holding credentials and every add-on value are hidden. " +
		"The names are what this tool is for. Do not ask the user to reveal a masked value."
)

type listEnvInput struct {
	appArg
	IncludeLinkedAddons bool `json:"include_linked_addons,omitempty" jsonschema:"also list the variables of the add-ons linked to the application (default false); all their values are masked"`
	formatArg
}

// envItem is one environment variable. Value is already masked.
type envItem struct {
	Name  string `json:"name"`
	Value string `json:"value" jsonschema:"the value, or [masked]"`
	// AddonID and AddonName name the linked add-on a variable comes from; empty
	// for the application's own variables.
	AddonID   string `json:"addon_id,omitempty"`
	AddonName string `json:"addon_name,omitempty"`
	// Masked is set in the detailed form only.
	Masked *bool `json:"masked,omitempty" jsonschema:"true when the value was masked"`
}

type envOutput struct {
	OrganisationID string    `json:"organisation_id"`
	ApplicationID  string    `json:"application_id"`
	Variables      []envItem `json:"variables"`
	Count          int       `json:"count"`
	MaskedCount    int       `json:"masked_count" jsonschema:"how many values are masked"`
	Truncated      bool      `json:"truncated" jsonschema:"true when only the first variables are listed"`
	Note           string    `json:"note"`
}

func (o envOutput) resultCount() int { return o.Count }

// envBuilder collects masked variables up to maxListItems.
type envBuilder struct {
	detailed  bool
	items     []envItem
	maskedN   int
	truncated bool
}

// add masks and appends one variable. maskFn is mask.EnvValue for the
// application's own variables and mask.AddonValue for add-on variables.
func (b *envBuilder) add(name, raw, addonID, addonName string, maskFn func(name, value string) string) {
	if len(b.items) >= maxListItems {
		b.truncated = true

		return
	}

	shown := maskFn(name, raw)
	masked := shown != raw

	if masked {
		b.maskedN++
	}

	item := envItem{Name: clean(name), Value: clean(shown), AddonID: clean(addonID), AddonName: clean(addonName)}
	if b.detailed {
		item.Masked = &masked
	}

	b.items = append(b.items, item)
}

func registerEnv(s *Server) {
	register(s, Spec{
		Name:  toolListEnv,
		Title: "List environment variables",
		Description: "Lists the environment variable names of one application, with their values masked when they look secret (names such as password, token or key, and credentials inside URLs). " +
			"Use it to see which variables an application has or whether one is set. Masked values cannot be shown. " +
			"Set include_linked_addons to also list the variables of the add-ons linked to the application; all of those values are masked. " +
			"To compare two applications' variable names call compare_environments. " +
			"Take organisation_id from list_organisations and application_id from list_applications.",
		Access: Read,
		Class:  grants.ClassSecret,
	}, func(ctx context.Context, c *clever.UserClient, in listEnvInput) (envOutput, error) {
		detailed, err := in.detailed()
		if err != nil {
			return envOutput{}, err
		}

		if err := in.valid(); err != nil {
			return envOutput{}, err
		}

		env, err := c.Env(ctx, in.OrganisationID, in.ApplicationID)
		if err != nil {
			return envOutput{}, err
		}

		b := &envBuilder{detailed: detailed}

		for _, v := range env {
			b.add(v.Name, v.Value, "", "", mask.EnvValue)
		}

		if in.IncludeLinkedAddons {
			// A second upstream call: the linked add-ons' environment.
			if err := chargeExtra(ctx, 1); err != nil {
				return envOutput{}, err
			}

			linked, err := c.LinkedAddonEnv(ctx, in.OrganisationID, in.ApplicationID)
			if err != nil {
				return envOutput{}, err
			}

			for _, v := range linked {
				b.add(v.Name, v.Value, v.AddonID, v.AddonName, mask.AddonValue)
			}
		}

		return envOutput{
			OrganisationID: clean(in.OrganisationID),
			ApplicationID:  clean(in.ApplicationID),
			Variables:      nonNil(b.items),
			Count:          len(b.items),
			MaskedCount:    b.maskedN,
			Truncated:      b.truncated,
			Note:           envNote,
		}, nil
	})
}
