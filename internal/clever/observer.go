package clever

// Observer receives the counted events of a Client, for metrics. It cannot be
// the metrics type itself: that package imports this one. Every value passed is
// one of the constants and lists below, never an id.
type Observer interface {
	// WallRefused reports a call the wall refused; class is one of WallClasses.
	WallRefused(class string)
	// AddonLookup reports the resolution of an add-on id; result is one of
	// AddonLookupResults.
	AddonLookup(result string)
	// StatsToken reports a stats token request; result is one of StatsTokenResults.
	StatsToken(result string)
	// PromQLQuery reports a free-form PromQL query call; mode is one of
	// PromQLModes and result one of PromQLResults.
	PromQLQuery(mode, result string)
	// MetricsDiscovery reports a metric name listing; scope is one of
	// DiscoveryScopes and result one of PromQLResults.
	MetricsDiscovery(scope, result string)
}

// Results of an add-on id resolution.
const (
	// AddonCacheHit is an id resolved from the grant-bound client's cache.
	AddonCacheHit = "cache_hit"
	// AddonResolved is an id resolved by a get_addon call.
	AddonResolved = "resolved"
	// AddonLookupFailed is a resolution that refused the call (fail closed).
	AddonLookupFailed = "failed"
)

// Results of a stats token request.
const (
	// StatsTokenCacheHit is a token served from the in-memory cache.
	StatsTokenCacheHit = "cache_hit"
	// StatsTokenMinted is a token minted by Clever Cloud.
	StatsTokenMinted = "minted"
	// StatsTokenFailed is a mint that failed.
	StatsTokenFailed = "failed"
)

// Modes of a free-form PromQL query.
const (
	// PromQLInstant is a query evaluated at the current time.
	PromQLInstant = "instant"
	// PromQLRange is a query evaluated over a range with a step.
	PromQLRange = "range"
)

// Results of a free-form PromQL query call.
const (
	// PromQLOk is a query answered.
	PromQLOk = "ok"
	// PromQLRefused is a query refused before any request: it does not parse,
	// it names another resource, or the grant refuses it.
	PromQLRefused = "refused"
	// PromQLFailed is a query that reached the proxy and failed.
	PromQLFailed = "failed"
)

// Scopes of a metric name listing.
const (
	// DiscoveryOrganisation lists the names of a whole organisation.
	DiscoveryOrganisation = "organisation"
	// DiscoveryResource lists the names of one application or add-on.
	DiscoveryResource = "resource"
)

// DiscoveryScopes lists the values of the scope of MetricsDiscovery.
var DiscoveryScopes = []string{DiscoveryOrganisation, DiscoveryResource}

// PromQLModes lists the values of the mode of PromQLQuery.
var PromQLModes = []string{PromQLInstant, PromQLRange}

// PromQLResults lists the values of the result of PromQLQuery.
var PromQLResults = []string{PromQLOk, PromQLRefused, PromQLFailed}

// WallClasses lists the values WallRefused reports: which part of the grant
// refused a call, as in the "class" log attribute.
var WallClasses = []string{
	classNoGrant, classReadOnly, classMetricsDisabled, classBillingDisabled, classDeleteDisabled,
	classDatabaseDisabled, classDatabaseWriteDisabled,
	classS3ListDisabled, classS3GetDisabled, classS3WriteDisabled,
	classOrganisation, classResource, classInvalid, classAddonLookup, classUpstreamAuth, classOther,
}

// AddonLookupResults lists the values AddonLookup reports.
var AddonLookupResults = []string{AddonCacheHit, AddonResolved, AddonLookupFailed}

// StatsTokenResults lists the values StatsToken reports.
var StatsTokenResults = []string{StatsTokenCacheHit, StatsTokenMinted, StatsTokenFailed}

// noObserver drops every event.
type noObserver struct{}

func (noObserver) WallRefused(string)              {}
func (noObserver) AddonLookup(string)              {}
func (noObserver) StatsToken(string)               {}
func (noObserver) PromQLQuery(string, string)      {}
func (noObserver) MetricsDiscovery(string, string) {}
