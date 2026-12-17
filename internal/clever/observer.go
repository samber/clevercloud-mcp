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

// WallClasses lists the values WallRefused reports: which part of the grant
// refused a call, as in the "class" log attribute.
var WallClasses = []string{
	classNoGrant, classReadOnly, classMetricsDisabled, classBillingDisabled, classDeleteDisabled,
	classOrganisation, classResource, classInvalid, classAddonLookup, classUpstreamAuth, classOther,
}

// AddonLookupResults lists the values AddonLookup reports.
var AddonLookupResults = []string{AddonCacheHit, AddonResolved, AddonLookupFailed}

// StatsTokenResults lists the values StatsToken reports.
var StatsTokenResults = []string{StatsTokenCacheHit, StatsTokenMinted, StatsTokenFailed}

// noObserver drops every event.
type noObserver struct{}

func (noObserver) WallRefused(string) {}
func (noObserver) AddonLookup(string) {}
func (noObserver) StatsToken(string)  {}
