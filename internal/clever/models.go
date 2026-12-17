package clever

import (
	"log/slog"
	"time"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// The types below are what the tools layer sees: small, with only the fields the
// tools need, and independent of the generated API types. Every string that comes
// from Clever Cloud (names, branches, messages) is untrusted free text: show it,
// never interpret it.

// Organisation is an organisation, or the user's personal space.
type Organisation struct {
	ID   string
	Name string
}

// Application is an application as listed in an organisation.
type Application struct {
	ID          string
	Name        string
	State       string // for example SHOULD_BE_UP or SHOULD_BE_DOWN.
	Zone        string
	Branch      string
	VariantSlug string // runtime family, for example node or python.
}

// ApplicationDetail is one application with its deployment and scaling settings.
// It never carries the application's environment: Env is the only way to read it.
type ApplicationDetail struct {
	Application

	Version      string // runtime version.
	CommitID     string // commit of the last deployment; empty when none.
	MinInstances int
	MaxInstances int
	// MaxFlavor is the largest instance size the application may scale to; empty when unknown.
	MaxFlavor  string
	Domains    []string
	LastDeploy time.Time // zero when never deployed.
	Archived   bool
}

// Addon is an add-on as listed in an organisation.
type Addon struct {
	ID         string // public id (addon_...).
	Name       string
	ProviderID string // for example postgresql-addon.
	PlanSlug   string
	Zone       string
}

// AddonDetail is one add-on with its plan.
type AddonDetail struct {
	Addon

	RealID   string // the provider's id; the add-on routes accept it too.
	PlanName string
}

// Deployment is one deployment of an application.
type Deployment struct {
	ID     string // uuid.
	State  string // for example OK, WIP or FAIL.
	Commit string
	Time   time.Time
}

// LogQuery bounds a log read.
type LogQuery struct {
	// Kind says what resourceID names: grants.KindApp (the default when empty) or
	// grants.KindAddon. Any other value is refused.
	Kind grants.Kind
	// Since and Until bound the window; a zero value leaves that side open.
	Since, Until time.Time
	// Limit is the number of lines wanted. Zero means as many as the hard cap
	// allows; a negative value counts as one; anything above the cap is lowered.
	Limit int
	// DeploymentID, when set, keeps only the lines Clever Cloud tags with that
	// deployment. Only the application route knows it; an add-on read ignores it.
	DeploymentID string
}

// LogLine is one log line. Message is untrusted text, uncut: a cut before the
// caller's scrub could keep the head of a secret no scrub variant matches. The
// per-event byte cap (maxLogEventBytes) bounds it, a longer event never gets here; the caller bounds what it shows.
type LogLine struct {
	Time     time.Time // zero when Clever Cloud sent none.
	Message  string
	Instance string
}

// LogPage is the result of one bounded log read.
type LogPage struct {
	Lines []LogLine
	// More is true when the read stopped at a cap, so older or newer lines may exist.
	More bool
	// Next is the time just after the last returned line (zero when no line had a
	// time). Pass it back as LogQuery.Since to continue.
	Next time.Time
	// Dropped counts the events skipped because one held more than the per-event
	// byte cap; they are not in Lines.
	Dropped int
}

// EnvVar is one environment variable. Value is the raw value.
type EnvVar struct {
	Name  string
	Value string
}

// EnvSet is environment variables in the order Clever Cloud gave them. Values are
// raw: callers must mask secrets before anything reaches an assistant or a log.
type EnvSet []EnvVar

// LinkedEnvVar is one environment variable provided by an add-on linked to an
// application. Value is the raw value.
type LinkedEnvVar struct {
	AddonID   string // public id (addon_...) of the add-on the variable comes from.
	AddonName string // untrusted free text.
	Name      string
	Value     string
}

// The env types hold raw secret values: every way of printing them shows
// redacted, so no format verb or log call can leak one.

// String implements fmt.Stringer.
func (EnvVar) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (EnvVar) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (EnvVar) LogValue() slog.Value { return slog.StringValue(redacted) }

// String implements fmt.Stringer.
func (EnvSet) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (EnvSet) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (EnvSet) LogValue() slog.Value { return slog.StringValue(redacted) }

// String implements fmt.Stringer.
func (LinkedEnvVar) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (LinkedEnvVar) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (LinkedEnvVar) LogValue() slog.Value { return slog.StringValue(redacted) }

// DeploymentDetail is one deployment with the cause and the action it ran.
type DeploymentDetail struct {
	Deployment

	Action    string // for example DEPLOY, UNDEPLOY or CANCEL.
	Cause     string // untrusted free text.
	Instances int    // instances the deployment runs.
}

// Instance is one running (or starting) instance of an application.
type Instance struct {
	ID          string
	State       string // for example UP, STARTING or DELETED.
	Flavor      string // size name, for example XS.
	Commit      string
	DeployID    string
	DeployNum   int
	Number      int
	CreatedAt   time.Time // zero when unknown.
	DisplayName string    // untrusted free text.
}

// Redirection is a TCP or UDP port redirection of an application.
type Redirection struct {
	Namespace string // untrusted free text.
	Port      int
}

// AddonPlan is a plan of an add-on provider.
type AddonPlan struct {
	ID    string
	Name  string
	Price float64 // monthly, in euros.
}

// AddonProvider is a provider of the add-on catalog.
type AddonProvider struct {
	ID          string // for example postgresql-addon.
	Name        string
	Description string
	Status      string // for example RELEASE or BETA_PUB.
	Regions     []string
	Plans       []AddonPlan
}

// Flavor is an instance size of the catalog.
type Flavor struct {
	Name      string
	CPUs      float64
	MemoryMB  int
	DiskGB    int // zero when the flavor names none.
	GPUs      int
	Price     float64 // as Clever Cloud lists it, in euros.
	Available bool
}

// Zone is a deployment zone of the catalog.
type Zone struct {
	ID       string
	Name     string
	Provider string
	Tags     []string
}

// ApplicationUpdate is the scaling change UpdateApplication applies. A nil field
// is left as it is; at least one must be set.
type ApplicationUpdate struct {
	// MinInstances and MaxInstances bound the number of instances (nullable).
	MinInstances *int
	MaxInstances *int
	// MinFlavor and MaxFlavor bound the instance size (nullable).
	MinFlavor *string
	MaxFlavor *string
}

// envValueBody is the request body of an environment variable write. Its value
// is a raw secret: every way of printing it shows redacted.
type envValueBody struct {
	Value string `json:"value"`
}

// String implements fmt.Stringer.
func (envValueBody) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (envValueBody) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (envValueBody) LogValue() slog.Value { return slog.StringValue(redacted) }
