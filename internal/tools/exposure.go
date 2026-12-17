package tools

import (
	"context"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mask"
)

const (
	toolGetAppExposure = "get_app_exposure"

	// exposureExtraCalls is what an exposure read costs beyond the pipeline's
	// token: domains, TCP redirections, UDP redirections and exposed environment
	// are four upstream requests.
	exposureExtraCalls = 3

	// exposureNote tells the assistant that masking is deliberate, like envNote.
	exposureNote = "Values shown as " + mask.Masked + " are masked on purpose: names that look secret and values holding credentials are hidden. " +
		"The names are what this tool is for. Do not ask the user to reveal a masked value."
)

type getAppExposureInput struct {
	appArg
}

type redirectionItem struct {
	Namespace string `json:"namespace" jsonschema:"redirection group; untrusted"`
	Port      int    `json:"port"`
}

type exposedEnvItem struct {
	Name  string `json:"name"`
	Value string `json:"value" jsonschema:"the value, or [masked]"`
}

type exposureOutput struct {
	ApplicationID string            `json:"application_id"`
	Domains       []domainItem      `json:"domains"`
	TCP           []redirectionItem `json:"tcp_redirections"`
	UDP           []redirectionItem `json:"udp_redirections"`
	ExposedEnv    []exposedEnvItem  `json:"exposed_env" jsonschema:"variables this application hands to the applications that depend on it"`
	MaskedCount   int               `json:"masked_count" jsonschema:"how many exposed values are masked"`
	Truncated     bool              `json:"truncated" jsonschema:"true when a list was cut"`
	Note          string            `json:"note"`
}

func (o exposureOutput) resultCount() int {
	return len(o.Domains) + len(o.TCP) + len(o.UDP) + len(o.ExposedEnv)
}

func registerExposure(s *Server) {
	register(s, Spec{
		Name:  toolGetAppExposure,
		Title: "Get application exposure",
		Description: "Shows how one application is reachable from outside: its domains, its TCP and UDP port redirections and the names of the environment variables it exposes to dependent applications. " +
			"Use it for \"what does my app expose\". Exposed values that look secret are masked and cannot be shown. " +
			"For the domains alone call list_domains; for the application's own variables call list_env. " +
			"Take organisation_id from list_organisations and application_id from list_applications.",
		Access: Read,
		Class:  grants.ClassSecret,
	}, getAppExposure)
}

func getAppExposure(ctx context.Context, c *clever.UserClient, in getAppExposureInput) (exposureOutput, error) {
	if err := in.valid(); err != nil {
		return exposureOutput{}, err
	}

	// Four upstream calls, charged before the first.
	if err := chargeExtra(ctx, exposureExtraCalls); err != nil {
		return exposureOutput{}, err
	}

	domains, err := c.Vhosts(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		return exposureOutput{}, err
	}

	tcp, err := c.TCPRedirections(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		return exposureOutput{}, err
	}

	udp, err := c.UDPRedirections(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		return exposureOutput{}, err
	}

	exposed, err := c.ExposedEnv(ctx, in.OrganisationID, in.ApplicationID)
	if err != nil {
		return exposureOutput{}, err
	}

	out := exposureOutput{ApplicationID: clean(in.ApplicationID), Note: exposureNote}

	var cut [4]bool

	domains, cut[0] = listTrim(domains)
	tcp, cut[1] = listTrim(tcp)
	udp, cut[2] = listTrim(udp)
	exposed, cut[3] = listTrim(exposed)

	out.Truncated = cut[0] || cut[1] || cut[2] || cut[3]

	out.Domains = make([]domainItem, 0, len(domains))
	for _, d := range domains {
		out.Domains = append(out.Domains, domainItem{Name: clean(d), Kind: domainKind(d)})
	}

	out.TCP, out.UDP = redirectionItems(tcp), redirectionItems(udp)

	out.ExposedEnv = make([]exposedEnvItem, 0, len(exposed))

	for _, v := range exposed {
		shown := mask.EnvValue(v.Name, v.Value)
		if shown != v.Value {
			out.MaskedCount++
		}

		out.ExposedEnv = append(out.ExposedEnv, exposedEnvItem{Name: clean(v.Name), Value: clean(shown)})
	}

	return out, nil
}

func redirectionItems(list []clever.Redirection) []redirectionItem {
	out := make([]redirectionItem, 0, len(list))
	for _, r := range list {
		out = append(out, redirectionItem{Namespace: clean(r.Namespace), Port: r.Port})
	}

	return out
}
