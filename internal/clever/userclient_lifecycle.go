package clever

import (
	"context"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/samber/clevercloud-mcp/internal/clever/api"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	// maxResourceNameChars is the longest application or add-on name Clever Cloud
	// documents (255 characters, not blank); longer names are refused before any request.
	maxResourceNameChars = 255
	// maxAddonOptions bounds the provider-specific options of an add-on creation: a
	// handful of settings (version, encryption...) is normal, and the cap keeps a
	// runaway argument from becoming a huge signed request.
	maxAddonOptions = 16
	// maxOptionChars bounds one option key or value.
	maxOptionChars = 256

	// deployTypeGit is the deployment method of a new application: a Git push.
	deployTypeGit = "git"
)

// slugPattern is the shape of a runtime, variant, zone, provider or plan
// identifier ("node", "par", "postgresql-addon", "s_sml"): letters, digits and
// the separators Clever Cloud uses, and nothing that could change a body field.
var slugPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

var (
	opCreateApplication = mustOp("create_application")
	opDeleteApplication = mustOp("delete_application")
	opCreateAddon       = mustOp("create_addon")
	opDeleteAddon       = mustOp("delete_addon")
	opListRuntimes      = mustOp("list_runtimes")
)

// ApplicationCreate is what a new application needs. InstanceType and
// InstanceVariant come from Runtimes; Zone from Zones; the flavors from Flavors.
type ApplicationCreate struct {
	Name            string
	Zone            string
	InstanceType    string
	InstanceVariant string
	MinFlavor       string
	MaxFlavor       string
	MinInstances    int
	MaxInstances    int
}

// AddonCreate is what a new add-on needs. ProviderID and Plan come from
// AddonProviders; Region from Zones.
type AddonCreate struct {
	Name       string
	ProviderID string
	Plan       string
	Region     string
	// Options are provider-specific settings, sent as strings.
	Options map[string]string
}

// Created names a resource just created: its public id and its name as Clever
// Cloud stored it. Nothing else of the answer is kept (an application answer
// carries its environment).
type Created struct {
	ID   string
	Name string
}

// Runtime is one runtime an application can be created with.
type Runtime struct {
	// Type is the instance type ("node", "docker"); Version its version label.
	Type    string
	Version string
	// VariantID and VariantSlug name the build variant; the creation needs the id.
	VariantID   string
	VariantSlug string
	Name        string
	Enabled     bool
	ComingSoon  bool
}

type createdWire struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type runtimeWire struct {
	Type    string `json:"type"`
	Version string `json:"version"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Coming  bool   `json:"comingSoon"`
	Variant struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	} `json:"variant"`
}

// validResourceName reports whether name is usable as an application or add-on
// name: not blank, at most maxResourceNameChars, valid UTF-8, no control character.
func validResourceName(name string) bool {
	if strings.TrimSpace(name) == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxResourceNameChars {
		return false
	}

	return !strings.ContainsFunc(name, unicode.IsControl)
}

func (c ApplicationCreate) validate() error {
	if !validResourceName(c.Name) {
		return grants.ErrInvalidRequest
	}

	for _, slug := range []string{c.Zone, c.InstanceType, c.InstanceVariant} {
		if !slugPattern.MatchString(slug) {
			return grants.ErrInvalidRequest
		}
	}

	for _, f := range []string{c.MinFlavor, c.MaxFlavor} {
		if !flavorPattern.MatchString(f) {
			return grants.ErrInvalidRequest
		}
	}

	if c.MinInstances < minInstancesFloor || c.MaxInstances > maxInstanceCount || c.MinInstances > c.MaxInstances {
		return grants.ErrInvalidRequest
	}

	return nil
}

func (a AddonCreate) validate() error {
	if !validResourceName(a.Name) {
		return grants.ErrInvalidRequest
	}

	for _, slug := range []string{a.ProviderID, a.Plan, a.Region} {
		if !slugPattern.MatchString(slug) {
			return grants.ErrInvalidRequest
		}
	}

	if len(a.Options) > maxAddonOptions {
		return grants.ErrInvalidRequest
	}

	for k, v := range a.Options {
		if k == "" || utf8.RuneCountInString(k) > maxOptionChars || utf8.RuneCountInString(v) > maxOptionChars {
			return grants.ErrInvalidRequest
		}
	}

	return nil
}

// CreateApplication creates an application in org and returns its id and name. An
// invalid field is refused before any request. A create is never retried after a
// 5xx or a lost answer: a retry could create a second application. The answer is
// read for its id and name only.
func (u *UserClient) CreateApplication(ctx context.Context, org string, c ApplicationCreate) (Created, error) {
	if err := c.validate(); err != nil {
		return Created{}, err
	}

	deploy := deployTypeGit
	minInstances, maxInstances := int32(c.MinInstances), int32(c.MaxInstances) //nolint:gosec // validate bounds both to an int32.
	body := api.WannabeApplication{
		Name: &c.Name, Zone: &c.Zone, Deploy: &deploy,
		InstanceType: &c.InstanceType, InstanceVariant: &c.InstanceVariant,
		MinFlavor: &c.MinFlavor, MaxFlavor: &c.MaxFlavor,
		MinInstances: &minInstances, MaxInstances: &maxInstances,
	}

	return u.create(ctx, opCreateApplication, org, body)
}

// CreateAddon provisions an add-on in org and returns its public id and name. An
// invalid field is refused before any request; the call is never retried.
func (u *UserClient) CreateAddon(ctx context.Context, org string, a AddonCreate) (Created, error) {
	if err := a.validate(); err != nil {
		return Created{}, err
	}

	body := struct {
		Name       string            `json:"name"`
		ProviderID string            `json:"providerId"`
		Plan       string            `json:"plan"`
		Region     string            `json:"region"`
		Options    map[string]string `json:"options,omitempty"`
	}{a.Name, a.ProviderID, a.Plan, a.Region, a.Options}

	return u.create(ctx, opCreateAddon, org, body)
}

func (u *UserClient) create(ctx context.Context, op Op, org string, body any) (Created, error) {
	resp, err := u.send(ctx, op, orgParams(org), body) //nolint:bodyclose // decodeJSON reads and closes the body.
	if err != nil {
		return Created{}, err
	}

	var w createdWire
	if err := u.c.decodeJSON(resp, &w); err != nil {
		return Created{}, err
	}

	// An answer without an id would leave the caller unable to name what was created.
	if w.ID == "" {
		return Created{}, &Error{Kind: KindMalformed}
	}

	return Created(w), nil
}

// DeleteApplication deletes an application for good. The grant's delete switch
// is checked by the wall; the call is never retried after a 5xx.
func (u *UserClient) DeleteApplication(ctx context.Context, org, app string) error {
	return u.write(ctx, opDeleteApplication, appParams(org, app), nil)
}

// DeleteAddon deletes an add-on for good, with its data. addonID is a public or
// a provider id; the wall resolves it before the request.
func (u *UserClient) DeleteAddon(ctx context.Context, org, addonID string) error {
	return u.write(ctx, opDeleteAddon, addonParams(org, addonID), nil)
}

// Runtimes returns the runtimes an application can be created with.
func (u *UserClient) Runtimes(ctx context.Context) ([]Runtime, error) {
	var wire []runtimeWire
	if err := u.get(ctx, opListRuntimes, nil, nil, &wire); err != nil {
		return nil, err
	}

	out := make([]Runtime, 0, len(wire))
	for _, w := range wire {
		out = append(out, Runtime{
			Type: w.Type, Version: w.Version, Name: w.Name, Enabled: w.Enabled, ComingSoon: w.Coming,
			VariantID: w.Variant.ID, VariantSlug: w.Variant.Slug,
		})
	}

	return out, nil
}
