package tools

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolAddDomains    = "add_domains"
	toolRemoveDomains = "remove_domains"

	// One request per item: the cap is the whole batch share.
	maxAddDomainItems    = maxBatchTokens
	maxRemoveDomainItems = maxBatchTokens

	// maxDomainLen is the longest hostname DNS allows (RFC 1035).
	maxDomainLen = 253
	// maxDomainLabelLen is the longest DNS label.
	maxDomainLabelLen = 63

	// domainRootSuffix is the trailing slash list_domains shows after a domain with
	// no path prefix; it is accepted and sent as given.
	domainRootSuffix = "/"
)

// domainLabelPattern is one lower-case DNS label; the tld must not be all digits,
// which keeps an IP address out.
var (
	domainLabelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	allDigitsPattern   = regexp.MustCompile(`^[0-9]+$`)
)

// validDomain reports whether d is a lower-case hostname with at least two labels,
// without scheme, port, wildcard or path (one trailing slash is allowed).
func validDomain(d string) bool {
	host := strings.TrimSuffix(d, domainRootSuffix)
	if host == "" || len(host) > maxDomainLen {
		return false
	}

	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}

	for _, l := range labels {
		if len(l) > maxDomainLabelLen || !domainLabelPattern.MatchString(l) {
			return false
		}
	}

	return !allDigitsPattern.MatchString(labels[len(labels)-1])
}

func badDomainItems(limit int) string {
	return fmt.Sprintf(
		`invalid input: give %d to %d items, each with organisation_id, application_id and a domain: a lower-case hostname such as www.example.com, without scheme, port, wildcard or path; `+
			`example: {"items":[{"organisation_id":"orga_...","application_id":"app_...","domain":"www.example.com"}]}`,
		minBatchItems, limit)
}

const (
	msgDomainRefused = "Clever Cloud refused the domain: it may already belong to another application, or be one it does not accept; check list_domains, then retry or ask the user"
	msgDomainMissing = "that domain is not attached to this application, or the application is not found; check list_domains"
)

// domainChange is one application and a domain to add or remove.
type domainChange struct {
	appItem

	Domain string `json:"domain" jsonschema:"hostname, lower case, without scheme, port or path, for example www.example.com"`
}

type addDomainsInput struct {
	Items []domainChange `json:"items" jsonschema:"the domains to add, at most 10; one application may repeat with other domains"`
}

type removeDomainsInput struct {
	Items []domainChange `json:"items" jsonschema:"the domains to remove, at most 10; one application may repeat with other domains"`
}

func domainBatch(verb, note string, limit int, hints errorHints) batchTool[domainChange] {
	return batchTool[domainChange]{
		verb: verb, note: note, badInput: badDomainItems(limit), maxItems: limit,
		target: func(it domainChange) (string, string) { return it.OrganisationID, it.ApplicationID },
		valid:  func(it domainChange) bool { return it.valid() && validDomain(it.Domain) },
		key:    func(it domainChange) string { return itemIDs(it.OrganisationID, it.ApplicationID, it.Domain) },
		calls:  oneCall[domainChange], shared: noSharedCalls[domainChange], hints: hints,
	}
}

var (
	addDomainBatch = domainBatch("added",
		batchSummaryNote+"Adding a domain does not touch DNS: the user must point the domain's DNS records at Clever Cloud. Check the result with list_domains.",
		maxAddDomainItems, errorHints{refused: msgDomainRefused})
	removeDomainBatch = domainBatch("removed",
		batchSummaryNote+"Requests to a removed domain are no longer served by the application. Clever Cloud decides which domains can be removed; its refusal is reported per item.",
		maxRemoveDomainItems, errorHints{notFound: msgDomainMissing, refused: msgDomainRefused})
)

func registerAddDomains(s *Server) {
	register(s, Spec{
		Name:  toolAddDomains,
		Title: "Add domains",
		Description: "Adds custom domains (plain hostnames such as www.example.com; wildcards and path prefixes are not accepted) to applications, so the application answers on them. " +
			"Use it for \"make my app answer on my domain\". It does not change DNS: the user must point the domain's DNS records at Clever Cloud. Call list_domains first to see what is attached; adding a domain already attached is accepted. " +
			"Tell the user which domains you will add and wait for their go-ahead. One result per item; the call is not atomic. " +
			"Take organisation_id from list_organisations and application_id from list_applications. To detach a domain call remove_domains.",
		Access:    Write,
		Class:     grants.ClassWrite,
		TuneInput: tuneItems(toolAddDomains, minBatchItems, maxAddDomainItems),
	}, s.addDomains)
}

func registerRemoveDomains(s *Server) {
	register(s, Spec{
		Name:  toolRemoveDomains,
		Title: "Remove domains",
		Description: "Detaches domains from applications: the application stops answering on them. The application itself stays (no tool deletes an application). " +
			"Use it for \"my app should no longer answer on this domain\". Give each domain as a plain hostname, as list_domains shows it (a trailing slash is fine). Domains with a path prefix or a wildcard, such as api.example.com/v1/ or *.example.com, cannot be removed with this tool. Clever Cloud decides which can be removed, the free default domain included, and its refusal is reported per item. " +
			"Tell the user which domains you will remove and wait for their go-ahead. One result per item; the call is not atomic. " +
			"Take organisation_id from list_organisations and application_id from list_applications. To attach a domain call add_domains.",
		Access:    Destroy,
		Class:     grants.ClassWrite,
		TuneInput: tuneItems(toolRemoveDomains, minBatchItems, maxRemoveDomainItems),
	}, s.removeDomains)
}

func (s *Server) addDomains(ctx context.Context, c *clever.UserClient, in addDomainsInput) (batchOutput[domainChange], error) {
	return runBatch(ctx, s.deps.clock, addDomainBatch, in.Items, writeOnly(func(ctx context.Context, it domainChange) error {
		return c.PutVhost(ctx, it.OrganisationID, it.ApplicationID, it.Domain)
	}, domainResult))
}

func (s *Server) removeDomains(ctx context.Context, c *clever.UserClient, in removeDomainsInput) (batchOutput[domainChange], error) {
	return runBatch(ctx, s.deps.clock, removeDomainBatch, in.Items, writeOnly(func(ctx context.Context, it domainChange) error {
		return c.DeleteVhost(ctx, it.OrganisationID, it.ApplicationID, it.Domain)
	}, domainResult))
}

func domainResult(it domainChange) batchResult { return batchResult{Domain: clean(it.Domain)} }
