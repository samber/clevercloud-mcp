package tools

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// Tools that write the environment of an application: set_env_vars and
// delete_env_vars. A value is write-only: it goes from the call to Clever Cloud and
// nowhere else. No result, summary, note, error, hint, log line or metric holds it,
// and the items of `remaining` carry names only.
//
// Before the first write to an application the call reads its environment
// (envPreRead): a variable it replaces or removes may hold a secret that the log
// tools can no longer learn from the environment afterwards, so its old value is
// kept for them (retiredStore) once the write succeeded. An item whose application
// cannot be read is refused before any write.

const (
	toolSetEnvVars    = "set_env_vars"
	toolDeleteEnvVars = "delete_env_vars"

	// An item costs its own PUT or DELETE, and a call also reads the environment of
	// each distinct application first (to keep the old value out of the logs, see
	// env_retire.go). Worst case every item names its own application: two requests
	// per item, so the cap is half the batch share.
	envCallsPerItemWorst = 2
	maxSetEnvItems       = maxBatchTokens / envCallsPerItemWorst
	maxDeleteEnvItems    = maxBatchTokens / envCallsPerItemWorst

	// maxEnvNameLen bounds a variable name: far above any real name, well below the
	// length of a path segment Clever Cloud accepts.
	maxEnvNameLen = 128
	// maxEnvValueBytes is the largest value one write sends: the bound the client
	// enforces too (a value this large is already unusual for an environment).
	maxEnvValueBytes = 64 << 10

	exampleSetEnvItem    = `{"items":[{"organisation_id":"orga_...","application_id":"app_...","name":"LOG_LEVEL","value":"info"}]}`
	exampleDeleteEnvItem = `{"items":[{"organisation_id":"orga_...","application_id":"app_...","name":"LOG_LEVEL"}]}`
)

// envNamePattern is the POSIX-style shape of a variable name Clever Cloud accepts.
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Item errors that carry no input: an upstream refusal never quotes the request.
const (
	msgEnvRefused = "Clever Cloud refused this variable: check that the name is valid for an environment variable and that the application accepts changes; retry once or ask the user"
	msgEnvMissing = "that variable does not exist on this application, or the application is not found; check the names with list_env"

	// msgSetEnvResend ends the note of a set_env_vars call that left items for later:
	// `remaining` holds names only, so the values must come from the user again.
	msgSetEnvResend = " Items in remaining are names only, with no values: send those variables again with their values."
)

func validEnvName(name string) bool {
	return len(name) <= maxEnvNameLen && envNamePattern.MatchString(name)
}

// validEnvValue accepts any text up to maxEnvValueBytes without a NUL byte, the
// empty string included: whether Clever Cloud keeps an empty value is its decision.
func validEnvValue(v string) bool {
	return len(v) <= maxEnvValueBytes && !strings.ContainsRune(v, 0)
}

// ----------------------------------------------------------------- set

// envVarItem names one variable of one application, without a value.
type envVarItem struct {
	appItem

	Name string `json:"name" jsonschema:"variable name: letters, digits and underscores, not starting with a digit, at most 128 characters; list_env shows the existing names"`
}

func (it envVarItem) valid() bool { return it.appItem.valid() && validEnvName(it.Name) }
func (it envVarItem) key() string { return itemIDs(it.OrganisationID, it.ApplicationID, it.Name) }

// envSetItem is a variable to write.
type envSetItem struct {
	envVarItem

	// Value is write-only: never copied into a result, error, log or note.
	Value string `json:"value" jsonschema:"the value to write, at most 65536 bytes, no NUL; it is sent to Clever Cloud and never shown again"`
}

type setEnvInput struct {
	Items []envSetItem `json:"items" jsonschema:"the variables to write, at most 5; one application may repeat with other names"`
}

var setEnvBatch = batchTool[envSetItem]{
	verb: "set",
	note: batchSummaryNote + "A variable change takes effect at the next deployment: call restart_applications on these applications (redeploy_applications only for a clean rebuild). Values are never returned; check the names with list_env.",
	badInput: fmt.Sprintf(
		`invalid input: give %d to %d items, each with organisation_id, application_id, a name (letters, digits and underscores, not starting with a digit, at most %d characters) and a value (at most %d bytes, no NUL); example: %s`,
		minBatchItems, maxSetEnvItems, maxEnvNameLen, maxEnvValueBytes, exampleSetEnvItem),
	maxItems: maxSetEnvItems,
	target:   func(it envSetItem) (string, string) { return it.OrganisationID, it.ApplicationID },
	valid:    func(it envSetItem) bool { return it.valid() && validEnvValue(it.Value) },
	key:      func(it envSetItem) string { return it.key() },
	calls:    oneCall[envSetItem], shared: envPreReads(func(it envSetItem) (string, string) { return it.OrganisationID, it.ApplicationID }),
	hints: errorHints{refused: msgEnvRefused},
}

func registerSetEnvVars(s *Server) {
	register(s, Spec{
		Name:  toolSetEnvVars,
		Title: "Set environment variables",
		Description: "Writes environment variables of applications: one name and one value per item, sent to Clever Cloud as given, creating the variable or replacing its value. " +
			"A change takes effect at the next deployment: after it succeeds, call restart_applications on the same applications so it applies (use redeploy_applications instead only when the user also wants a clean rebuild), and mention that restart when you ask for the go-ahead. Other variables stay as they are. " +
			"Values are write-only: this tool never returns one, and you must not repeat them in your answer or pass them to other tools. Call list_env first to see which names exist (values show masked there). " +
			"Replacing an existing variable destroys its previous value for good: it cannot be read back. " +
			"It runs immediately: tell the user which applications and names you will write, say which of them already exist and will be overwritten, and wait for their go-ahead before calling. One result per item, with the name only; the call is not atomic. " +
			"Take organisation_id from list_organisations and application_id from list_applications. To remove a variable call delete_env_vars.",
		// Destroy: a variable that exists is overwritten, and its old value is lost.
		Access:         Destroy,
		Class:          grants.ClassWrite,
		SensitiveInput: true,
		TuneInput:      tuneItems(toolSetEnvVars, minBatchItems, maxSetEnvItems),
	}, s.setEnvVars)
}

func (s *Server) setEnvVars(ctx context.Context, c *clever.UserClient, in setEnvInput) (batchOutput[envVarItem], error) {
	pre := newEnvPreRead(c)

	out, err := runBatch(ctx, s.deps.clock, setEnvBatch, in.Items, func(ctx context.Context, _ int, it envSetItem) (batchResult, error) {
		hidden, err := pre.hiddenOf(ctx, it.OrganisationID, it.ApplicationID)
		if err != nil {
			return batchResult{}, preReadFailure(err)
		}

		// A value set again to what it was needs no second life in the store.
		previous := hidden[it.Name]
		if previous == it.Value {
			previous = ""
		}

		// Before the write: if it times out after Clever Cloud applied it, the old
		// value must already be kept.
		s.beforeEnvWrite(ctx, it.OrganisationID, it.ApplicationID, previous)

		if err := c.PutEnvVar(ctx, it.OrganisationID, it.ApplicationID, clever.EnvVar{Name: it.Name, Value: it.Value}); err != nil {
			return batchResult{}, err
		}

		s.afterEnvWrite(it.OrganisationID, it.ApplicationID)

		return batchResult{Name: it.Name}, nil
	})
	if err != nil {
		return batchOutput[envVarItem]{}, err
	}

	// Remaining carries names only: the values must not travel back.
	remaining := make([]envVarItem, 0, len(out.Remaining))
	for _, it := range out.Remaining {
		remaining = append(remaining, it.envVarItem)
	}

	note := out.Note
	if len(remaining) > 0 {
		note += msgSetEnvResend
	}

	return batchOutput[envVarItem]{
		Results: out.Results, Count: out.Count, Succeeded: out.Succeeded, Failed: out.Failed,
		Remaining: remaining, Summary: out.Summary, Note: note,
	}, nil
}

// --------------------------------------------------------------- delete

type deleteEnvInput struct {
	Items []envVarItem `json:"items" jsonschema:"the variables to remove, at most 5; one application may repeat with other names"`
}

var deleteEnvBatch = batchTool[envVarItem]{
	verb: "removed",
	note: batchSummaryNote + "A removal takes effect at the next deployment: call redeploy_applications or restart_applications. Check the names with list_env.",
	badInput: fmt.Sprintf(
		`invalid input: give %d to %d items, each with organisation_id, application_id and a name (letters, digits and underscores, not starting with a digit, at most %d characters); example: %s`,
		minBatchItems, maxDeleteEnvItems, maxEnvNameLen, exampleDeleteEnvItem),
	maxItems: maxDeleteEnvItems,
	target:   func(it envVarItem) (string, string) { return it.OrganisationID, it.ApplicationID },
	valid:    envVarItem.valid, key: envVarItem.key,
	calls: oneCall[envVarItem], shared: envPreReads(func(it envVarItem) (string, string) { return it.OrganisationID, it.ApplicationID }),
	hints: errorHints{notFound: msgEnvMissing, refused: msgEnvRefused},
}

func registerDeleteEnvVars(s *Server) {
	register(s, Spec{
		Name:  toolDeleteEnvVars,
		Title: "Delete environment variables",
		Description: "Removes environment variables from applications, by name. The application may stop working at its next deployment if its code reads a removed variable. " +
			"Use list_env first to see the names that exist. To change a value instead call set_env_vars. " +
			"It runs immediately: tell the user which variables you will remove from which applications and wait for their go-ahead before calling. One result per item, with the name only; the call is not atomic. " +
			"Take organisation_id from list_organisations and application_id from list_applications. Call redeploy_applications or restart_applications to apply the change.",
		Access:    Destroy,
		Class:     grants.ClassWrite,
		TuneInput: tuneItems(toolDeleteEnvVars, minBatchItems, maxDeleteEnvItems),
	}, s.deleteEnvVars)
}

func (s *Server) deleteEnvVars(ctx context.Context, c *clever.UserClient, in deleteEnvInput) (batchOutput[envVarItem], error) {
	pre := newEnvPreRead(c)

	return runBatch(ctx, s.deps.clock, deleteEnvBatch, in.Items, func(ctx context.Context, _ int, it envVarItem) (batchResult, error) {
		hidden, err := pre.hiddenOf(ctx, it.OrganisationID, it.ApplicationID)
		if err != nil {
			return batchResult{}, preReadFailure(err)
		}

		// Before the delete, for the reason given in setEnvVars.
		s.beforeEnvWrite(ctx, it.OrganisationID, it.ApplicationID, hidden[it.Name])

		if err := c.DeleteEnvVar(ctx, it.OrganisationID, it.ApplicationID, it.Name); err != nil {
			return batchResult{}, err
		}

		s.afterEnvWrite(it.OrganisationID, it.ApplicationID)

		return batchResult{Name: it.Name}, nil
	})
}
