package tools

import (
	"context"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolListOrganisations = "list_organisations"

	// personalSpacePrefix starts the id of a personal space: Clever Cloud names it
	// after the user (user_...), while organisations start with orga_.
	personalSpacePrefix = "user_"
)

// organisationItem is one organisation of the connection.
type organisationItem struct {
	ID   string `json:"id" jsonschema:"organisation id to pass as organisation_id to the other tools"`
	Name string `json:"name"`
	// Personal marks the user's own space, which is an organisation of one.
	Personal bool `json:"personal" jsonschema:"true for the user's personal space"`
}

// organisationsOutput is the output of list_organisations.
type organisationsOutput struct {
	Organisations []organisationItem `json:"organisations"`
	Count         int                `json:"count"`
}

func (o organisationsOutput) resultCount() int { return o.Count }

// noInput is the input of a tool without arguments.
type noInput struct{}

func registerOrganisations(s *Server) {
	register(s, Spec{
		Name:  toolListOrganisations,
		Title: "List organisations",
		Description: "Lists the organisations, including the user's personal space, that this connection can access. " +
			"Call it first: its ids are the organisation_id every other tool needs. " +
			"Use list_applications or list_addons next to see what an organisation runs.",
		Access: Read,
		Class:  grants.ClassRead,
	}, func(ctx context.Context, c *clever.UserClient, _ noInput) (organisationsOutput, error) {
		orgs, err := c.Organisations(ctx)
		if err != nil {
			return organisationsOutput{}, err
		}

		items := make([]organisationItem, 0, len(orgs))
		for _, o := range orgs {
			items = append(items, organisationItem{ID: clean(o.ID), Name: clean(o.Name), Personal: strings.HasPrefix(o.ID, personalSpacePrefix)})
		}

		return organisationsOutput{Organisations: items, Count: len(items)}, nil
	})
}
