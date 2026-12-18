package tools

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Access says what a tool does to the user's Clever Cloud account; it selects
// the rate-limit bucket, the write lock and the annotation hints.
type Access int

const (
	// Read tools never change anything: readOnlyHint true.
	Read Access = iota
	// Write tools add or change data: readOnlyHint false, destructiveHint false.
	Write
	// Destroy tools remove or clear data: readOnlyHint false, destructiveHint true.
	Destroy
)

// writeWarning ends the description of every Write and Destroy tool.
const writeWarning = "This changes the user's real Clever Cloud account."

// Spec describes one tool.
type Spec struct {
	Name, Title, Description string
	Access                   Access
	// Class is what the tool does in the grant's terms: it decides whether a
	// connection lists the tool (see classVisible). Write and Destroy tools
	// have grants.ClassWrite (or ClassCreate, ClassDelete, ClassS3Write); read
	// tools have ClassRead, ClassSecret, ClassMetrics, ClassBilling, ClassS3List
	// or ClassS3Get.
	Class grants.Class
	// SensitiveOutput marks a tool whose output may carry text secrets that no
	// masking can promise to remove (log lines): the result is never logged, even
	// at debug, like the output of the secret class.
	SensitiveOutput bool
	// SensitiveInput marks a tool whose call arguments carry secret values: they
	// are never logged at any level, never put in metric labels, and never quoted in
	// an error text, including the refusals go-sdk builds from the input schema.
	SensitiveInput bool
	// TuneInput adjusts the input schema inferred from the input type, for what
	// struct tags cannot say (minItems, maxItems). Nil keeps the inferred schema.
	TuneInput func(*jsonschema.Schema)
}

// annotations returns the hints for a, all explicit: Claude's and OpenAI's
// directories reject tools without them. Every tool reaches Clever Cloud, so
// every tool is open-world.
func (a Access) annotations(title string) *mcp.ToolAnnotations {
	hintTrue, hintFalse := true, false
	destructive := &hintFalse

	if a == Destroy {
		destructive = &hintTrue
	}

	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    a == Read,
		DestructiveHint: destructive,
		OpenWorldHint:   &hintTrue,
	}
}

func (a Access) writes() bool { return a == Write || a == Destroy }

// valid reports whether the spec is complete and its class matches its access.
func (s Spec) valid() bool {
	if s.Name == "" || s.Title == "" || s.Description == "" || s.Access < Read || s.Access > Destroy {
		return false
	}

	switch s.Class {
	case grants.ClassWrite, grants.ClassCreate, grants.ClassDelete, grants.ClassS3Write:
		return s.Access.writes()
	case grants.ClassRead, grants.ClassSecret, grants.ClassMetrics, grants.ClassBilling, grants.ClassS3List, grants.ClassS3Get:
		return !s.Access.writes()
	case grants.ClassPostgresRead, grants.ClassMySQLRead, grants.ClassRedisRead:
		// A database tool is listed by its engine's read switch and takes a mode: it
		// is a Destroy tool, because its write mode changes data.
		return s.Access == Destroy
	case grants.ClassPostgresWrite, grants.ClassMySQLWrite, grants.ClassRedisWrite:
		// Write mode is a mode of the tool, never the class a tool is listed under.
		return false
	}

	return false
}

// classVisible reports whether a connection holding g may use tools of class:
// a read-only connection sees no write tool, a connection with metrics off sees
// no metrics tool, and a connection with an unusable grant sees nothing.
//
// It asks Grant.Allows about an organisation-level reference, the one check the
// grant itself defines for a class. The selection (which organisations and
// resources) is opened first, because it decides what a call may touch, not
// which tools exist: every handler is still checked against the real selection
// by the client's wall. What remains of Allows is the access level, the metrics
// switch and the validity of the grant.
func classVisible(g grants.Grant, class grants.Class) bool {
	open := g
	open.OrgMode = grants.ModeAll
	open.ResourceMode = grants.ModeAll

	const probe = "probe"

	return open.Allows(class, grants.Ref{Kind: grants.KindOrg, ID: probe}) == nil
}

// register adds a tool to s. Every call goes through the same middleware: the
// registry gate (gateCalls) then, in handle, the rate limits, the user's write
// lock, the grant-bound client, the handler and the error mapping. The result
// carries structured content plus one text block with the same JSON. Every call
// ends with one log line and one metric sample.
//
// register panics on an invalid spec, a name already registered (go-sdk would
// silently replace the earlier tool) or an output type without a JSON schema:
// all are programming errors caught by the registry tests.
func register[In, Out any](s *Server, spec Spec, h func(ctx context.Context, c *clever.UserClient, in In) (Out, error)) {
	if !spec.valid() {
		panic(fmt.Sprintf("tools: invalid spec %+v", spec))
	}

	if s.registered(spec.Name) {
		panic("tools: tool registered twice: " + spec.Name)
	}

	if s.deps.skipsTool(spec.Name) {
		return
	}

	if spec.Access.writes() && !strings.Contains(spec.Description, writeWarning) {
		spec.Description = strings.TrimSpace(spec.Description) + " " + writeWarning
	}

	tool := &mcp.Tool{
		Name:         spec.Name,
		Title:        spec.Title,
		Description:  spec.Description,
		Annotations:  spec.Access.annotations(spec.Title),
		OutputSchema: outputSchema[Out](),
	}

	if spec.TuneInput != nil {
		tool.InputSchema = tunedInputSchema[In](spec.TuneInput)
	}

	mcp.AddTool(s.mcp, tool, handle(s.deps, spec, h))
	s.specs = append(s.specs, spec)
}

// outputSchemas maps each Out type to its inferred schema. go-sdk's schema
// cache keys provided schemas by pointer, so returning the same pointer per
// type is what lets schemaCache skip re-resolving it for every Server.
var outputSchemas sync.Map // reflect.Type -> *jsonschema.Schema

// inputSchemas caches tuned input schemas per In type, for the same reason as
// outputSchemas.
var inputSchemas sync.Map // reflect.Type -> *jsonschema.Schema

// tunedInputSchema infers the schema of In and applies tune, once per type.
func tunedInputSchema[In any](tune func(*jsonschema.Schema)) *jsonschema.Schema {
	rt := reflect.TypeFor[In]()
	if cached, ok := inputSchemas.Load(rt); ok {
		if schema, isSchema := cached.(*jsonschema.Schema); isSchema {
			return schema
		}
	}

	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("tools: input schema of %v: %v", rt, err))
	}

	tune(schema)

	stored, _ := inputSchemas.LoadOrStore(rt, schema)

	out, isSchema := stored.(*jsonschema.Schema)
	if !isSchema {
		panic(fmt.Sprintf("tools: cached input schema of %v has type %T", rt, stored))
	}

	return out
}

// outputSchema returns the schema of Out, inferring it once per type.
func outputSchema[Out any]() *jsonschema.Schema {
	rt := reflect.TypeFor[Out]()
	if cached, ok := outputSchemas.Load(rt); ok {
		if schema, isSchema := cached.(*jsonschema.Schema); isSchema {
			return schema
		}
	}

	schema, err := jsonschema.For[Out](nil)
	if err != nil {
		panic(fmt.Sprintf("tools: output schema of %v: %v", rt, err))
	}

	// Another goroutine may have stored a schema first: keep that one, so
	// every caller shares one pointer.
	stored, _ := outputSchemas.LoadOrStore(rt, schema)

	out, isSchema := stored.(*jsonschema.Schema)
	if !isSchema {
		panic(fmt.Sprintf("tools: cached output schema of %v has type %T", rt, stored))
	}

	return out
}
