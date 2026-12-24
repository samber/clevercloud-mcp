package cellar

// Observer receives the counted events of a Client, for metrics. An interface
// because internal/obs imports this package. Every value passed is one of the
// lists below, never a bucket, a key or a host.
type Observer interface {
	// Request reports one request sent to Cellar; operation is one of Operations
	// and result one of Results.
	Request(operation, result string)
	// Presigned reports one link signed; method is one of PresignMethods.
	Presigned(method string)
}

// Operations of Request.
const (
	OpListBuckets = "list_buckets"
	OpListObjects = "list_objects"
	OpHeadObject  = "head_object"
	OpDeleteObj   = "delete_object"
	OpCreateBkt   = "create_bucket"
)

// Results of Request.
const (
	ResultOK          = "ok"
	ResultNotFound    = "not_found"
	ResultDenied      = "denied"
	ResultRateLimited = "rate_limited"
	ResultFailed      = "failed"
)

// Operations lists the values of the operation of Request.
var Operations = []string{OpListBuckets, OpListObjects, OpHeadObject, OpDeleteObj, OpCreateBkt}

// Results lists the values of the result of Request.
var Results = []string{ResultOK, ResultNotFound, ResultDenied, ResultRateLimited, ResultFailed}

// PresignMethods lists the values of the method of Presigned.
var PresignMethods = []string{MethodGet, MethodPut}

type noObserver struct{}

func (noObserver) Request(string, string) {}
func (noObserver) Presigned(string)       {}

// resultOf maps the error of a request to its Result.
func resultOf(err error) string {
	if err == nil {
		return ResultOK
	}

	ce, ok := asError(err)
	if !ok {
		return ResultFailed
	}

	switch ce.Kind {
	case KindNotFound:
		return ResultNotFound
	case KindUnauthorized, KindForbidden:
		return ResultDenied
	case KindRateLimited:
		return ResultRateLimited
	case KindUnreachable, KindUpstream, KindMalformed, KindInvalid, KindConflict, KindQuota:
		return ResultFailed
	}

	return ResultFailed
}
