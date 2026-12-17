package tools

import (
	"context"
	"slices"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	toolCompareEnvironments = "compare_environments"

	// maxCompareNames caps each of the three name lists: a larger environment is
	// rare and the truncated flag says so; two hundred names stay under 10 KB.
	maxCompareNames = 200

	// compareEnvCalls and compareEnvLinkedCalls are the upstream requests of a
	// comparison: the two environments, plus the two linked add-on environments.
	compareEnvCalls       = 2
	compareEnvLinkedCalls = 4

	compareEnvNote = "Only variable names are compared. Values are never read into this answer, and a name present on both sides says nothing about equal values."
)

type compareEnvRef struct {
	OrganisationID string `json:"organisation_id" jsonschema:"organisation id from list_organisations"`
	ApplicationID  string `json:"application_id" jsonschema:"application id from list_applications"`
}

func (r compareEnvRef) valid() error {
	if !validID(r.OrganisationID) || !validID(r.ApplicationID) {
		return badInput()
	}

	return nil
}

type compareEnvInput struct {
	A                   compareEnvRef `json:"application_a" jsonschema:"the first application"`
	B                   compareEnvRef `json:"application_b" jsonschema:"the second application; may belong to another organisation"`
	IncludeLinkedAddons bool          `json:"include_linked_addons,omitempty" jsonschema:"also compare the variable names of the add-ons linked to each application (default false)"`
}

// nameDiff is the three-way split of two sets of variable names.
type nameDiff struct {
	OnlyInA   []string `json:"only_in_a"`
	OnlyInB   []string `json:"only_in_b"`
	InBoth    []string `json:"in_both"`
	Truncated bool     `json:"truncated" jsonschema:"true when a list was cut"`
}

type compareEnvOutput struct {
	ApplicationA string    `json:"application_a"`
	ApplicationB string    `json:"application_b"`
	Variables    nameDiff  `json:"variables"`
	LinkedAddons *nameDiff `json:"linked_addon_variables,omitempty" jsonschema:"set when include_linked_addons is true"`
	Note         string    `json:"note"`
}

func (o compareEnvOutput) resultCount() int {
	n := len(o.Variables.OnlyInA) + len(o.Variables.OnlyInB) + len(o.Variables.InBoth)
	if o.LinkedAddons != nil {
		n += len(o.LinkedAddons.OnlyInA) + len(o.LinkedAddons.OnlyInB) + len(o.LinkedAddons.InBoth)
	}

	return n
}

func registerCompareEnvironments(s *Server) {
	register(s, Spec{
		Name:  toolCompareEnvironments,
		Title: "Compare environment variable names",
		Description: "Compares the environment variable NAMES of two applications: names only in the first, only in the second, and in both. " +
			"Use it for \"what is missing in staging compared to production\". It never shows values and says nothing about whether the values of a shared name are equal. " +
			"For one application's own variables and their masked values call list_env. " +
			"Both applications must be reachable by this connection; they may belong to different organisations. Set include_linked_addons to compare the linked add-ons' variable names too. " +
			"Take each organisation_id from list_organisations and each application_id from list_applications.",
		Access: Read,
		Class:  grants.ClassSecret,
	}, compareEnvironments)
}

func compareEnvironments(ctx context.Context, c *clever.UserClient, in compareEnvInput) (compareEnvOutput, error) {
	if err := in.A.valid(); err != nil {
		return compareEnvOutput{}, err
	}

	if err := in.B.valid(); err != nil {
		return compareEnvOutput{}, err
	}

	// Both applications must be inside the grant, before any request or charge.
	targets := []grantTarget{
		{label: "application_a", org: in.A.OrganisationID, app: in.A.ApplicationID},
		{label: "application_b", org: in.B.OrganisationID, app: in.B.ApplicationID},
	}
	if err := checkGrant(ctx, grants.ClassSecret, targets); err != nil {
		return compareEnvOutput{}, err
	}

	calls := compareEnvCalls
	if in.IncludeLinkedAddons {
		calls = compareEnvLinkedCalls
	}

	// Every request is charged before the first; the pipeline took one token.
	if err := chargeExtra(ctx, calls-1); err != nil {
		return compareEnvOutput{}, err
	}

	envA, err := c.Env(ctx, in.A.OrganisationID, in.A.ApplicationID)
	if err != nil {
		return compareEnvOutput{}, err
	}

	envB, err := c.Env(ctx, in.B.OrganisationID, in.B.ApplicationID)
	if err != nil {
		return compareEnvOutput{}, err
	}

	out := compareEnvOutput{
		ApplicationA: clean(in.A.ApplicationID),
		ApplicationB: clean(in.B.ApplicationID),
		Variables:    diffNames(envNames(envA), envNames(envB)),
		Note:         compareEnvNote,
	}

	if !in.IncludeLinkedAddons {
		return out, nil
	}

	linkedA, err := c.LinkedAddonEnv(ctx, in.A.OrganisationID, in.A.ApplicationID)
	if err != nil {
		return compareEnvOutput{}, err
	}

	linkedB, err := c.LinkedAddonEnv(ctx, in.B.OrganisationID, in.B.ApplicationID)
	if err != nil {
		return compareEnvOutput{}, err
	}

	linked := diffNames(linkedNames(linkedA), linkedNames(linkedB))
	out.LinkedAddons = &linked

	return out, nil
}

// envNames returns the names of env, never its values.
func envNames(env clever.EnvSet) []string {
	names := make([]string, 0, len(env))
	for _, v := range env {
		names = append(names, v.Name)
	}

	return names
}

// linkedNames returns the variable names of linked add-ons, never their values.
func linkedNames(env []clever.LinkedEnvVar) []string {
	names := make([]string, 0, len(env))
	for _, v := range env {
		names = append(names, v.Name)
	}

	return names
}

// diffNames splits two name lists into only-in-a, only-in-b and in-both. Names are
// cleaned, deduplicated and sorted, and each list is cut at maxCompareNames.
func diffNames(a, b []string) nameDiff {
	setA, setB := nameSet(a), nameSet(b)
	out := nameDiff{OnlyInA: []string{}, OnlyInB: []string{}, InBoth: []string{}}

	for _, n := range sortedKeys(setA) {
		if _, both := setB[n]; both {
			out.InBoth = append(out.InBoth, n)
		} else {
			out.OnlyInA = append(out.OnlyInA, n)
		}
	}

	for _, n := range sortedKeys(setB) {
		if _, both := setA[n]; !both {
			out.OnlyInB = append(out.OnlyInB, n)
		}
	}

	var cutA, cutB, cutBoth bool

	out.OnlyInA, cutA = capNames(out.OnlyInA)
	out.OnlyInB, cutB = capNames(out.OnlyInB)
	out.InBoth, cutBoth = capNames(out.InBoth)
	out.Truncated = cutA || cutB || cutBoth

	return out
}

func nameSet(names []string) map[string]struct{} {
	set := make(map[string]struct{}, len(names))
	for _, n := range names {
		set[clean(n)] = struct{}{}
	}

	return set
}

func sortedKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}

	slices.Sort(keys)

	return keys
}

func capNames(names []string) ([]string, bool) {
	if len(names) <= maxCompareNames {
		return names, false
	}

	return names[:maxCompareNames], true
}
