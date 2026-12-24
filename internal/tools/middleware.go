package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/store"
)

// Per-call pipeline, in order:
//
//  1. gateCalls (a receiving middleware): read the user and client ids from the
//     bearer token's context, load the connection's grant (any failure means no
//     usable grant: fail closed with msgReconnect), and refuse a tool this
//     connection does not list, or does not exist, with msgNotAvailable.
//  2. handle, around every tool body: touch the user, take the read or write
//     rate-limit tokens, take the user's write lock (writes only), build the
//     grant-bound Clever Cloud client, run the body, map errors to tool errors.
//  3. finishCall: one log line and one metric sample, never with arguments or
//     results above debug.
//
// The client's own wall still checks every request against the grant, so a
// tool body that forgot a check would be refused there.

// Methods the middleware treats specially.
const (
	methodToolsCall = "tools/call"
	methodToolsList = "tools/list"
	// methodSubscriptionsListen is the JSON-RPC method of a notification stream
	// (protocol 2026-07-28). Its handler returns only when its context ends, so
	// its HTTP request stays open until the client leaves.
	methodSubscriptionsListen = "subscriptions/listen"
)

// callState is what the gate learned about a call; handle reads it, so the
// grant is loaded once per call and the handler cannot run without the gate.
type callState struct {
	userID string
	grant  grants.Grant
	// charged reports that the gate already took the user's token for this
	// call, before reading the grant; runTool then does not take it again.
	charged bool
}

type callStateKey struct{}

func stateFrom(ctx context.Context) (callState, bool) {
	st, ok := ctx.Value(callStateKey{}).(callState)

	return st, ok
}

// identity reads the user and client ids the bearer verifier stored in ctx.
func identity(ctx context.Context) (userID, clientID string, ok bool) {
	userID, userOK := mcpauth.UserID(ctx)
	clientID, clientOK := mcpauth.ClientID(ctx)

	return userID, clientID, userOK && clientOK
}

// loadGrant returns the grant of the connection in ctx. Any failure, including
// a store error, is "no usable grant": the caller answers msgReconnect and never
// falls back to a wider access.
func (s *Server) loadGrant(ctx context.Context, userID, clientID string) (grants.Grant, error) {
	g, err := s.deps.Grants.GrantFor(ctx, userID, clientID)
	if err == nil {
		return g, nil
	}

	class := errorClassGrantRead
	if errors.Is(err, store.ErrNoGrant) {
		class = errorClassNoGrant
	}

	// The cause may name the database; only its class is logged.
	s.deps.logger().WarnContext(ctx, "tools: no usable grant", slog.String(keyErrorClass, class), slog.String("user_id", userID))

	return grants.Grant{}, refusal(msgReconnect)
}

// listToolsFiltered is the tools/list middleware: it answers only the tools
// whose class the connection's grant allows. A connection without a usable
// grant gets a JSON-RPC error carrying msgReconnect rather than an empty list:
// an empty list reads as "this server has no tools", while the error tells the
// user what to do. A grant is created when the connector is authorised, so this
// only happens after the owner revoked or removed it.
func (s *Server) listToolsFiltered(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
		if method != methodToolsList {
			return next(ctx, method, req)
		}

		// go-sdk runs this on its own goroutine without a recover: a panic here
		// (the store driver, a future edit) would end the process for every user.
		defer func() {
			if r := recover(); r != nil {
				s.deps.logHandlerPanic(ctx, methodToolsList, r)

				res, err = nil, newToolError(msgInternal)
			}
		}()

		userID, clientID, ok := identity(ctx)
		if !ok {
			return nil, newToolError(msgNoUser)
		}

		// A read token before the grant read: listing in a loop is bounded too.
		if te := allowUser(s.deps, userID, false); te != nil {
			return nil, te
		}

		grant, err := s.loadGrant(ctx, userID, clientID)
		if err != nil {
			return nil, newToolError(msgReconnect)
		}

		res, err = next(ctx, method, req)
		if err != nil {
			return res, err
		}

		listed, isList := res.(*mcp.ListToolsResult)
		if !isList {
			return res, nil
		}

		allowed := map[string]bool{}
		for _, spec := range s.specs {
			allowed[spec.Name] = classVisible(grant, spec.Class)
		}

		filtered := *listed
		filtered.Tools = make([]*mcp.Tool, 0, len(listed.Tools))

		for _, tool := range listed.Tools {
			if allowed[tool.Name] {
				filtered.Tools = append(filtered.Tools, tool)
			}
		}

		return &filtered, nil
	}
}

// handlerRanKey keys, in a tools/call context, the flag handle sets when a
// registered handler ran.
type handlerRanKey struct{}

// markHandlerRan tells gateCalls that handle ran for this call.
func markHandlerRan(ctx context.Context) {
	if ran, ok := ctx.Value(handlerRanKey{}).(*atomic.Bool); ok {
		ran.Store(true)
	}
}

// refusedResult is the tool result of a call refused before any handler ran.
func refusedResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}

// gateCalls is the tools/call middleware (step 1 of the pipeline). It also
// gives a call that go-sdk refused against the input schema, before any handler
// ran, the same one log line and metric sample as other calls, with status
// invalid_input.
//
// A hidden tool and a tool that does not exist get the same answer, so a
// connection cannot probe for tools it was not given. Calls to unknown names
// stay unrecorded, so a client cannot grow the tool label with made-up names.
func (s *Server) gateCalls(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
		call, isCall := req.(*mcp.CallToolRequest)
		if method != methodToolsCall || !isCall || call.Params == nil {
			return next(ctx, method, req)
		}

		start := time.Now()
		name := call.Params.Name

		// go-sdk runs this on its own goroutine without a recover: a panic in the
		// gate (the store driver, the call log) would end the process for every
		// user. handle and runTool recover their own part.
		defer func() {
			if r := recover(); r != nil {
				s.deps.logHandlerPanic(ctx, name, r)

				res, err = refusedResult(msgInternal), nil
			}
		}()

		userID, clientID, ok := identity(ctx)
		if !ok {
			// Unreachable behind RequireBearerToken with our verifier.
			return refusedResult(msgNoUser), nil
		}

		spec, known := s.spec(name)

		// The user's token comes before the grant read and any other store
		// access: a client looping on calls, refused or not, is bounded by its
		// bucket, not by the single database connection.
		writes := known && spec.Access.writes()
		if te := allowUser(s.deps, userID, writes); te != nil {
			s.recordRefusal(ctx, name, userID, start, te)

			return refusedResult(te.msg), nil
		}

		grant, gerr := s.loadGrant(ctx, userID, clientID)
		if gerr != nil {
			s.recordRefusal(ctx, name, userID, start, gerr)

			return refusedResult(msgReconnect), nil
		}

		if !known || !classVisible(grant, spec.Class) {
			s.recordRefusal(ctx, name, userID, start, refusal(msgNotAvailable))

			return refusedResult(msgNotAvailable), nil
		}

		ran := &atomic.Bool{}
		ctx = context.WithValue(ctx, handlerRanKey{}, ran)
		ctx = context.WithValue(ctx, callStateKey{}, callState{userID: userID, grant: grant, charged: true})

		res, err = next(ctx, method, req)

		return s.settleCall(ctx, spec, ran.Load(), res, err, userID, start)
	}
}

// settleCall finishes a call that went through go-sdk: a refusal of the input
// schema (no handler ran) is logged and counted, and worded by redactInvalidInput
// when the tool takes secret values.
func (s *Server) settleCall(ctx context.Context, spec Spec, handlerRan bool, res mcp.Result, err error, userID string, start time.Time) (mcp.Result, error) {
	switch {
	case spec.SensitiveInput && !handlerRan:
		return s.redactInvalidInput(ctx, res, err, spec.Name, userID, start), nil
	case err != nil || handlerRan:
		return res, err
	}

	s.recordInvalidInput(ctx, res, spec.Name, userID, start)

	return res, nil
}

// redactInvalidInput answers a call to a SensitiveInput tool that go-sdk refused
// before any handler ran. go-sdk words that refusal from the arguments and may
// quote the offending value, so the answer is a fixed text. A result that is not a
// refusal passes through.
func (s *Server) redactInvalidInput(ctx context.Context, res mcp.Result, err error, name, userID string, start time.Time) mcp.Result {
	if result, isResult := res.(*mcp.CallToolResult); err == nil && (!isResult || !result.IsError) {
		return res
	}

	s.deps.finishCall(ctx, callRecord{
		tool: name, userID: userID, duration: time.Since(start),
		err: &toolError{msg: msgInvalidInput, invalidInput: true}, redactArgs: true,
	})

	return refusedResult(msgInvalidSensitiveInput)
}

// recordInvalidInput logs and counts a call go-sdk refused against the input
// schema before any handler ran.
func (s *Server) recordInvalidInput(ctx context.Context, res mcp.Result, name, userID string, start time.Time) {
	if result, isResult := res.(*mcp.CallToolResult); isResult && result.IsError {
		s.deps.finishCall(ctx, callRecord{
			tool: name, userID: userID, duration: time.Since(start),
			err: &toolError{msg: msgInvalidInput, invalidInput: true},
		})
	}
}

// recordRefusal logs and counts a call the gate refused. Only registered names
// are recorded: a made-up name would grow the tool label and the logs without
// bound.
func (s *Server) recordRefusal(ctx context.Context, tool, userID string, start time.Time, err error) {
	if !s.registered(tool) {
		return
	}

	s.deps.finishCall(ctx, callRecord{tool: tool, userID: userID, duration: time.Since(start), err: err})
}

// handle wraps a tool body with step 2 of the pipeline.
func handle[In, Out any](deps Deps, spec Spec, h func(context.Context, *clever.UserClient, In) (Out, error)) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in In) (res *mcp.CallToolResult, out Out, err error) {
		// runTool recovers a panic in the call itself; this recover covers
		// the call log, the metrics and the error mapping after it.
		defer func() {
			if r := recover(); r != nil {
				var zero Out

				res, out, err = nil, zero, deps.recoverHandler(ctx, spec.Name, r)
			}
		}()

		markHandlerRan(ctx)

		deps.Metrics.ToolStart()
		defer deps.Metrics.ToolEnd()

		ctx, cancel := callContext(ctx)
		defer cancel()

		start := time.Now()
		st, _ := stateFrom(ctx)
		ctx = withItemLog(ctx, deps, spec.Name, st.userID)
		res, out, err = runTool(ctx, deps, st, spec, h, in)
		deps.finishCall(ctx, callRecord{
			tool:     spec.Name,
			userID:   st.userID,
			duration: time.Since(start),
			args:     in,
			out:      out,
			err:      err,
			secret:   spec.Class == grants.ClassSecret || spec.SensitiveOutput,
			// A tool that takes secret values never has its arguments logged.
			redactArgs: spec.SensitiveInput,
		})

		if err != nil {
			var zero Out
			return nil, zero, publicError(err)
		}

		return res, out, nil
	}
}

// recoverHandler answers a call whose handler panicked after runTool returned:
// in the call log, the metrics or the error mapping. go-sdk runs handlers in
// goroutines without a recover, so the panic would otherwise crash the server
// for every user. Only the panic's type and stack are logged, never its value,
// which could embed arguments or results.
func (d Deps) recoverHandler(ctx context.Context, tool string, r any) error {
	d.logHandlerPanic(ctx, tool, r)

	return &toolError{msg: msgInternal}
}

// logHandlerPanic logs a panic recovered in handle. The logger may be what
// panicked: a panic while logging is dropped, as nothing is left to report it.
func (d Deps) logHandlerPanic(ctx context.Context, tool string, r any) {
	defer func() { _ = recover() }()

	d.logger().ErrorContext(ctx, msgHandlerPanicLog, slog.String("tool", tool),
		slog.String("panic_type", fmt.Sprintf("%T", r)), slog.String("stack", string(debug.Stack())))
}

// runTool is the body of handle. Its errors are mapped by mapError but may
// still carry an error class and a stack, which handle logs and strips.
//
// A panicking handler becomes msgInternal. go-sdk runs handlers on its own
// goroutine and never recovers, so without this one nil dereference in any tool
// would crash the instance for every user. The recover is deferred first, so
// it runs last: the write lock is already released when it runs.
func runTool[In, Out any](ctx context.Context, deps Deps, st callState, spec Spec, h func(context.Context, *clever.UserClient, In) (Out, error), in In) (res *mcp.CallToolResult, out Out, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero Out

			// Only the value's type is kept: its text may quote arguments
			// or results.
			res, out, err = nil, zero, &toolError{
				msg:     msgInternal,
				class:   errorClassPanic,
				errType: fmt.Sprintf("%T", r),
				stack:   string(debug.Stack()),
			}
		}
	}()

	var zero Out

	// Without the gate's state there is no grant: fail closed. The class is
	// checked again so a tool registered but hidden never runs even if the gate
	// is bypassed.
	if st.userID == "" || !classVisible(st.grant, spec.Class) {
		return nil, zero, refusal(msgReconnect)
	}

	if err := deps.Store.TouchUser(ctx, st.userID); err != nil {
		// last_seen only drives retention; a failed update must not block
		// the user's call.
		deps.logger().WarnContext(ctx, "tools: touch user", slog.Any("error", err))
	}

	writes := spec.Access.writes()

	// Rate limits before the write lock, so a refused write never waits. The
	// user's bucket comes first (in the gate, or here for a call that did not
	// pass it), so one user cannot drain the global budget with calls their
	// own bucket refuses.
	if !st.charged {
		if te := allowUser(deps, st.userID, writes); te != nil {
			return nil, zero, te
		}
	}

	if allowed, retry := deps.Limiter.AllowGlobal(); !allowed {
		return nil, zero, &toolError{msg: rateLimitedMessage(retry), rateKind: rateKindGlobal}
	}

	if writes {
		// Mutations of one user run one at a time.
		unlock := deps.Limiter.WriteLock(st.userID)
		defer unlock()
	}

	c, err := deps.Clever.Client(ctx, st.userID, st.grant)
	if err != nil {
		return nil, zero, mapError(err, writes)
	}

	out, err = h(withCharger(ctx, deps, st.userID, writes), c, in)
	if err != nil {
		return nil, zero, mapError(err, writes)
	}

	// Clients such as claude.ai hand only `content` to the model and drop
	// `structuredContent`, so the serialized output travels in a text block
	// too (MCP 2025-06-18). Setting Content here keeps the result independent
	// of the SDK's fallback, which only applies while Content is nil.
	data, err := json.Marshal(out)
	if err != nil {
		return nil, zero, internalError(err)
	}

	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, out, nil
}

// allowUser takes one token from the user's read or write bucket, or returns
// the rate-limit refusal.
func allowUser(deps Deps, userID string, writes bool) *toolError {
	allowed, retry := deps.Limiter.Allow(userID, writes)
	if allowed {
		return nil
	}

	kind := rateKindRead
	if writes {
		kind = rateKindWrite
	}

	return &toolError{msg: rateLimitedMessage(retry), rateKind: kind}
}

// chargerKey keys, in a handler's context, the function that takes extra rate
// limit tokens.
type chargerKey struct{}

// withCharger lets a handler pay for the upstream calls beyond the one token the
// pipeline took: a tool that fans out to n Clever Cloud calls pays for each, so
// it cannot get n times the budget.
func withCharger(ctx context.Context, deps Deps, userID string, writes bool) context.Context {
	return context.WithValue(ctx, chargerKey{}, func(n int, strict bool) error {
		if n <= 0 {
			return nil
		}

		kind := rateKindRead
		if writes {
			kind = rateKindWrite
		}

		// The pipeline already took one token, so at most burst-1 more can ever
		// be available: a bigger charge would be refused on every call.
		if maxExtra := deps.Limiter.Burst(writes) - 1; n > maxExtra {
			if strict {
				// A call that must pay for every request it makes is refused
				// rather than undercharged.
				return newToolError(msgOverBudget(maxExtra + 1))
			}

			// Otherwise a small configured rate makes a fan-out call cheaper,
			// never impossible.
			n = maxExtra
		}

		if n <= 0 {
			return nil
		}

		if allowed, retry := deps.Limiter.AllowN(userID, writes, n); !allowed {
			return &toolError{msg: rateLimitedMessage(retry), rateKind: kind}
		}

		if allowed, retry := deps.Limiter.AllowGlobalN(n); !allowed {
			return &toolError{msg: rateLimitedMessage(retry), rateKind: rateKindGlobal}
		}

		return nil
	})
}

// chargeExtra takes n more tokens from the call's bucket and from the global
// one. It returns the rate-limit error when they are not available; without a
// charger in ctx (never in a real call) it charges nothing.
func chargeExtra(ctx context.Context, n int) error {
	return charge(ctx, n, false)
}

// chargeAll is chargeExtra for a call that must pay for every request: when n
// plus the pipeline's token exceeds the per-minute budget the call is refused
// (msgOverBudget) instead of being charged less than it costs.
func chargeAll(ctx context.Context, n int) error {
	return charge(ctx, n, true)
}

func charge(ctx context.Context, n int, strict bool) error {
	fn, ok := ctx.Value(chargerKey{}).(func(int, bool) error)
	if !ok {
		return nil
	}

	return fn(n, strict)
}

// msgOverBudget answers a write call that needs more requests than the user's
// per-minute write budget allows in one call.
func msgOverBudget(budget int) string {
	return fmt.Sprintf("this call needs more requests than the per-minute write budget of %d allows (each item costs one or more requests, and a read of an application's data counts as one); send fewer items per call", budget)
}

// callRecord is everything logged about one finished tool call.
type callRecord struct {
	tool, userID string
	duration     time.Duration
	args, out    any
	err          error
	// secret marks a tool of the secret class: its result holds values that
	// masking, which goes by name and shape, may have let through, so it is
	// never logged, even at debug.
	secret bool
	// redactArgs marks a tool whose arguments hold secret values (Spec.SensitiveInput):
	// they are never logged, even at debug.
	redactArgs bool
}

// finishCall writes the call's one log line and records its metrics. The line
// holds only metadata; arguments and results, which are personal data, are
// added only when the logger is enabled at debug. A failure with an error class
// raises the line to error, or to warn for an unreachable Clever Cloud (an
// outage to watch, not a bug in this server).
func (d Deps) finishCall(ctx context.Context, rec callRecord) {
	log := d.logger()
	status, count := callStatus(rec), resultCount(rec.out)

	if status != statusOK {
		count = 0
	}

	te, isToolError := errors.AsType[*toolError](rec.err)
	if status == statusRateLimited && isToolError {
		d.Metrics.RateLimited(te.rateKind)
	}

	// The Clever Cloud status and kind follow the tool name: they are what an
	// operator reads first when scanning failed calls.
	attrs := []slog.Attr{slog.String("tool", rec.tool)}

	if isToolError {
		attrs = append(attrs, te.upstreamAttrs()...)
		attrs = append(attrs, te.dbAttrs()...)
	}

	attrs = append(attrs,
		slog.String("user_id", rec.userID),
		slog.Int64("duration_ms", rec.duration.Milliseconds()),
		slog.String("status", status),
		slog.Int("result_count", count),
	)

	level, failure := failureAttrs(rec.err)
	attrs = append(attrs, failure...)

	if log.Enabled(ctx, slog.LevelDebug) {
		if rec.redactArgs {
			attrs = append(attrs, slog.Bool(keyArgsRedacted, true))
		} else {
			attrs = append(attrs, slog.Any("args", rec.args))
		}

		if rec.err != nil {
			attrs = append(attrs, slog.String("error", publicError(rec.err).Error()))
		} else if !rec.secret {
			attrs = append(attrs, slog.Any("result", rec.out))
		}
	}

	log.LogAttrs(ctx, level, msgToolCallLog, attrs...)
	d.Metrics.ToolCall(rec.tool, status, rec.duration)

	if bc, ok := rec.out.(batchCounter); ok && rec.err == nil {
		succeeded, failed, remaining := bc.batchCounts()
		d.Metrics.BatchItems(rec.tool, succeeded, failed, remaining)
	}
}

// callStatus is the status label of a finished call.
func callStatus(rec callRecord) string {
	te, isToolError := errors.AsType[*toolError](rec.err)

	switch {
	case rec.err == nil:
		return statusOK
	case isToolError && te.rateKind != "":
		return statusRateLimited
	case isToolError && te.canceled:
		return statusCanceled
	case isToolError && te.invalidInput:
		return statusInvalidInput
	case isToolError && te.refused:
		return statusRefused
	}

	return statusError
}

// failureAttrs returns the log level of a call that ended with err and the
// attributes describing its failure. Every failure carries its error class, the
// Go type of its cause and, for a panic, its stack: never the text of the error,
// which may quote data. The level is info for an expected outcome (not found, a
// refusal, a rate limit: the client was told what to change), warn when Clever
// Cloud is unreachable, error otherwise. A success has no attributes.
func failureAttrs(err error) (slog.Level, []slog.Attr) {
	if err == nil {
		return slog.LevelInfo, nil
	}

	te, ok := errors.AsType[*toolError](err)
	if !ok {
		return slog.LevelError, []slog.Attr{slog.String(keyErrorClass, errorClassInternal), slog.String(keyErrorType, fmt.Sprintf("%T", err))}
	}

	class := te.logClass()

	level := slog.LevelError

	if _, expected := expectedClasses[class]; expected {
		level = slog.LevelInfo
	}

	if te.unreachable {
		level = slog.LevelWarn
	}

	attrs := []slog.Attr{slog.String(keyErrorClass, class)}
	if te.errType != "" {
		attrs = append(attrs, slog.String(keyErrorType, te.errType))
	}

	if te.stack != "" {
		attrs = append(attrs, slog.String(keyStack, te.stack))
	}

	if te.db != nil {
		// Last, and long: the short fields before it stay readable when a log
		// viewer cuts the line.
		attrs = append(attrs, slog.String(keyErrorText, te.db.text))
	}

	return level, attrs
}

// dbAttrs are the engine, the add-on and the stable reason of a failed database
// connection, logged early in the line.
func (e *toolError) dbAttrs() []slog.Attr {
	if e.db == nil {
		return nil
	}

	return []slog.Attr{
		slog.String(keyEngine, e.db.engine),
		slog.String(keyAddonID, e.db.addonID),
		slog.String(keyDBErrorKind, string(e.db.kind)),
	}
}

// upstreamAttrs are the Clever Cloud status and kind of a failed call, when it
// had any.
func (e *toolError) upstreamAttrs() []slog.Attr {
	var attrs []slog.Attr

	if e.upstreamStatus != 0 {
		attrs = append(attrs, slog.Int("clever_status", e.upstreamStatus))
	}

	if e.upstreamKind != "" {
		attrs = append(attrs, slog.String(keyCleverKind, string(e.upstreamKind)))
	}

	return attrs
}

// itemLog is what an item site needs to log a failure that the call itself
// survives: the logger, the tool and the user.
type itemLog struct {
	deps         Deps
	tool, userID string
}

type itemLogKey struct{}

// withItemLog stores the call's item log in ctx. handle calls it once per call.
func withItemLog(ctx context.Context, deps Deps, tool, userID string) context.Context {
	return context.WithValue(ctx, itemLogKey{}, itemLog{deps: deps, tool: tool, userID: userID})
}

// recordItemFailure logs one failed item, or one failed part of an answer, of a
// call that returns without error: the client gets the mapped message in the
// answer, so finishCall never sees the failure. The line holds the error class,
// the Clever Cloud status and kind and the Go type of the cause, with the
// attributes the site adds (item index or part name); never the error text.
// Without a call in ctx it logs nothing.
func recordItemFailure(ctx context.Context, err error, extra ...slog.Attr) {
	il, ok := ctx.Value(itemLogKey{}).(itemLog)
	if !ok || err == nil {
		return
	}

	level, failure := failureAttrs(mapError(err, false))

	attrs := make([]slog.Attr, 0, len(extra)+len(failure)+5)
	attrs = append(attrs, slog.String("tool", il.tool), slog.String("user_id", il.userID))
	attrs = append(attrs, extra...)

	if te, isToolError := errors.AsType[*toolError](mapError(err, false)); isToolError {
		attrs = append(attrs, te.upstreamAttrs()...)
	}

	attrs = append(attrs, failure...)

	il.deps.logger().LogAttrs(ctx, level, msgItemFailureLog, attrs...)
}

// Log messages of a finished call: msgToolCallLog is the one line each tool
// call writes, msgHandlerPanicLog the line of a panic that handle recovered
// after runTool returned.
const (
	msgToolCallLog = "tool call"
	// msgItemFailureLog is the line of one failed item or part of an answer.
	msgItemFailureLog  = "tool item failed"
	msgHandlerPanicLog = "tools: tool call handler panicked"
)

// Log keys of a failed call besides keyErrorClass: the Go type of the
// underlying error or panic value (bounded by the code, never data), and a
// panic's stack trace (code locations only).
const (
	keyErrorType = "error_type"
	// Log keys of a failed database connection. keyErrorText holds the error's
	// text with every secret removed (dbquery.Redact).
	keyEngine      = "engine"
	keyAddonID     = "addon_id"
	keyDBErrorKind = "error_kind"
	keyErrorText   = "error_text"
	// keyCleverKind is the clever.Kind of a failed Clever Cloud call.
	keyCleverKind = "clever_kind"
	// keyItem is the index of a failed item; keyPart names a failed part of an
	// answer that has no index.
	keyItem = "item"
	keyPart = "part"
	// The parts of an answer that can fail alone.
	partApplication = "application"
	partDeployments = "deployments"
	partInstances   = "instances"
	keyStack        = "stack"
	// keyArgsRedacted tells a reader of a debug line that the arguments were left
	// out on purpose.
	keyArgsRedacted = "args_redacted"
)

// resultCounter is implemented by tool outputs that report how many items they
// return.
type resultCounter interface{ resultCount() int }

// resultCount is the number of items in a tool output, 0 for outputs that
// return none.
func resultCount(out any) int {
	if rc, ok := out.(resultCounter); ok {
		return rc.resultCount()
	}

	return 0
}
