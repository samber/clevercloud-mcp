package tools

import (
	"context"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolListDomains = "list_domains"

	// defaultDomainSuffix ends the free domain Clever Cloud gives every
	// application; the vhost list carries no flag for it, so it is told by suffix.
	defaultDomainSuffix = ".cleverapps.io"
	// Domain kinds shown to the assistant.
	domainKindDefault = "default"
	domainKindCustom  = "custom"
)

type listDomainsInput struct {
	appArg
}

type domainItem struct {
	Name string `json:"name" jsonschema:"domain name, followed by its path prefix when it has one"`
	Kind string `json:"kind" jsonschema:"default for the free *.cleverapps.io domain, custom for any other"`
}

type domainsOutput struct {
	ApplicationID string       `json:"application_id"`
	Domains       []domainItem `json:"domains"`
	Count         int          `json:"count"`
	Truncated     bool         `json:"truncated" jsonschema:"true when only the first domains are listed"`
}

func (o domainsOutput) resultCount() int { return o.Count }

func registerDomains(s *Server) {
	register(s, Spec{
		Name:  toolListDomains,
		Title: "List domains",
		Description: "Lists the domains (hostnames) that route to one application: its free default domain and its custom domains. " +
			"Use it for \"which domain does my app answer on\". It does not list add-ons or DNS records. " +
			"Take organisation_id from list_organisations and application_id from list_applications. " +
			"Call get_app_exposure to also see its TCP and UDP ports.",
		Access: Read,
		Class:  grants.ClassRead,
	}, func(ctx context.Context, c *clever.UserClient, in listDomainsInput) (domainsOutput, error) {
		if err := in.valid(); err != nil {
			return domainsOutput{}, err
		}

		names, err := c.Vhosts(ctx, in.OrganisationID, in.ApplicationID)
		if err != nil {
			return domainsOutput{}, err
		}

		names, truncated := listTrim(names)
		items := make([]domainItem, 0, len(names))

		for _, n := range names {
			items = append(items, domainItem{Name: clean(n), Kind: domainKind(n)})
		}

		return domainsOutput{ApplicationID: clean(in.ApplicationID), Domains: items, Count: len(items), Truncated: truncated}, nil
	})
}

// domainKind tells the free default domain from a custom one.
func domainKind(fqdn string) string {
	host, _, _ := strings.Cut(strings.ToLower(fqdn), "/")
	if strings.HasSuffix(host, defaultDomainSuffix) {
		return domainKindDefault
	}

	return domainKindCustom
}
