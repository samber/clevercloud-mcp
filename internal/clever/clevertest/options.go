package clevertest

import "time"

// Option configures a Server.
type Option func(*config)

type config struct {
	endlessLogs   bool
	foreignSeries bool
	metricNames   []string
	authorizeUser string
	status        map[string]int
	methodStatus  map[string]int
	echoStatus    map[string]int
	body          map[string]string
	retryAfter    map[string]int
	delay         map[string]time.Duration
	// appliedFailure maps "METHOD path" to a status: the request is applied, then
	// answered with that error.
	appliedFailure map[string]int
}

func newConfig(opts []Option) config {
	c := config{
		appliedFailure: map[string]int{},
		status:         map[string]int{},
		methodStatus:   map[string]int{},
		echoStatus:     map[string]int{},
		body:           map[string]string{},
		retryAfter:     map[string]int{},
		delay:          map[string]time.Duration{},
	}

	for _, o := range opts {
		o(&c)
	}

	return c
}

// WithEndlessLogs makes every log stream keep producing lines until the client
// disconnects, instead of ending with END_OF_STREAM.
func WithEndlessLogs() Option { return func(c *config) { c.endlessLogs = true } }

// WithMetricNames sets the metric names the fake proxy lists (default
// DefaultMetricNames).
func WithMetricNames(names ...string) Option {
	return func(c *config) { c.metricNames = append([]string{}, names...) }
}

// WithForeignSeries makes every metrics answer carry one more series, for an
// application that is not in the query's selectors (ForeignAppID), so a caller
// that must filter the answer has something to filter.
func WithForeignSeries() Option { return func(c *config) { c.foreignSeries = true } }

// WithAuthorizeUser sets the user the authorize step approves as (the default is
// the first user added).
func WithAuthorizeUser(id string) Option { return func(c *config) { c.authorizeUser = id } }

// WithStatus makes every request whose path equals path answer code with a JSON
// error body, before any authentication check.
func WithStatus(path string, code int) Option {
	return func(c *config) { c.status[path] = code }
}

// WithBody makes every request whose path equals path answer 200 with body as
// JSON text, whatever it holds, before any authentication check (for tests of a
// malformed answer).
func WithBody(path, body string) Option {
	return func(c *config) { c.body[path] = body }
}

// WithRetryAfter adds a Retry-After header, in seconds, to the answers
// WithStatus produces for path (for 429 tests).
func WithRetryAfter(path string, seconds int) Option {
	return func(c *config) { c.retryAfter[path] = seconds }
}

// WithDelay makes the fake wait d before answering requests whose path equals
// path (for timeout tests). The wait ends early when the client gives up.
func WithDelay(path string, d time.Duration) Option {
	return func(c *config) { c.delay[path] = d }
}

// WithMethodStatus is WithStatus for one HTTP method only: a write route can fail
// while the read of the same path still works.
func WithMethodStatus(method, path string, code int) Option {
	return func(c *config) { c.methodStatus[method+" "+path] = code }
}

// WithAppliedFailure makes requests with method on path take effect and then
// answer code, as when the answer is lost after Clever Cloud applied the change.
func WithAppliedFailure(method, path string, code int) Option {
	return func(c *config) { c.appliedFailure[method+" "+path] = code }
}

// WithEchoedBody makes requests with method on path fail with code and an error
// message that is the request body, as a careless upstream would answer: a caller
// must not let that message reach anyone.
func WithEchoedBody(method, path string, code int) Option {
	return func(c *config) { c.echoStatus[method+" "+path] = code }
}
