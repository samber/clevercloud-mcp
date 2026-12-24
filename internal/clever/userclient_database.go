package clever

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/grants"
)

// ErrReadOnlyUnavailable means the add-on provider gave no read-only database
// user, so a read of that add-on is refused: a read must never run on the
// owner's credentials (fail closed).
var ErrReadOnlyUnavailable = errors.New("clever: no read-only database user available")

// maxReadOnlyUsers bounds how many users of one list are looked at: the list is
// the provider's, and only the first with a password is used.
const maxReadOnlyUsers = 50

var (
	opPostgresROUsers  = mustOp("postgresql_readonly_users")
	opPostgresROCreate = mustOp("postgresql_create_readonly_user")
	opMySQLROUsers     = mustOp("mysql_readonly_users")
	opMySQLROCreate    = mustOp("mysql_create_readonly_user")
)

// DatabaseSecrets are the raw environment values of an add-on (host, user,
// password...). Every way of printing them shows redacted, so no format verb or
// log call can leak one.
type DatabaseSecrets map[string]string

// String implements fmt.Stringer.
func (DatabaseSecrets) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (DatabaseSecrets) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (DatabaseSecrets) LogValue() slog.Value { return slog.StringValue(redacted) }

// ReadOnlyUser is a database user that can only read, as the add-on provider
// hands it out. The password never prints.
type ReadOnlyUser struct {
	Username string
	Password string
}

// String implements fmt.Stringer.
func (ReadOnlyUser) String() string { return redacted }

// GoString implements fmt.GoStringer.
func (ReadOnlyUser) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (ReadOnlyUser) LogValue() slog.Value { return slog.StringValue(redacted) }

// DatabaseAddon resolves addonID in org and checks class on it (a read or write
// class of a database engine). It is the one check the database tools run before
// they ask for credentials: the add-on must be in the grant and the engine's
// switch must allow class. It returns the add-on with its public and provider ids.
//
// The lookup goes through the wall (an organisation-level read, then the add-on
// read); the class check here is the grant's own answer for the add-on that
// lookup resolved, so the id checked is the id used afterwards.
func (u *UserClient) DatabaseAddon(ctx context.Context, org, addonID string, class grants.Class) (AddonDetail, error) {
	a, err := u.Addon(ctx, org, addonID)
	if err != nil {
		return AddonDetail{}, err
	}

	if err := u.allowDatabase(class, org, a); err != nil {
		return AddonDetail{}, err
	}

	return a, nil
}

// allowDatabase asks the grant whether class may touch add-on a of org.
func (u *UserClient) allowDatabase(class grants.Class, org string, a AddonDetail) error {
	if !isDatabaseClass(class) {
		return grants.ErrInvalidRequest
	}

	return u.grant.Allows(class, grants.Ref{Org: org, Kind: grants.KindAddon, ID: a.ID}) //nolint:wrapcheck // callers match the grants errors with errors.Is.
}

func isDatabaseClass(c grants.Class) bool {
	for _, e := range grants.Engines {
		read, write, _ := grants.DatabaseClasses(e)
		if c == read || c == write {
			return true
		}
	}

	return false
}

// DatabaseSecrets returns the raw environment of add-on a, the owner's
// connection settings. class is checked again here, so a caller that holds a
// read class can never obtain the credentials a write class guards.
func (u *UserClient) DatabaseSecrets(ctx context.Context, org string, a AddonDetail, class grants.Class) (DatabaseSecrets, error) {
	if err := u.allowDatabase(class, org, a); err != nil {
		return nil, err
	}

	env, err := u.AddonEnv(ctx, org, a.ID)
	if err != nil {
		return nil, err
	}

	out := make(DatabaseSecrets, len(env))
	for _, v := range env {
		out[v.Name] = v.Value
	}

	return out, nil
}

// ReadOnlyUser returns a read-only database user of add-on a for engine: the first
// the provider lists with a password, else a new one it creates. Any failure other
// than an authentication failure, a grant refusal or a canceled call is
// ErrReadOnlyUnavailable: the read is refused rather than run with more rights.
// The user's password is never logged.
func (u *UserClient) ReadOnlyUser(ctx context.Context, org string, a AddonDetail, engine grants.Engine) (ReadOnlyUser, error) {
	list, create, class, err := readOnlyOps(engine)
	if err != nil {
		return ReadOnlyUser{}, err
	}

	if err := u.allowDatabase(class, org, a); err != nil {
		return ReadOnlyUser{}, err
	}

	if a.RealID == "" {
		return ReadOnlyUser{}, fmt.Errorf("%w: the add-on has no provider id", ErrReadOnlyUnavailable)
	}

	users, err := u.readOnlyList(ctx, list, org, a)
	if err != nil {
		return ReadOnlyUser{}, readOnlyFailure(ctx, err)
	}

	for _, ro := range users {
		if ro.Username != "" && ro.Password != "" {
			return ro, nil
		}
	}

	created, err := u.readOnlyCreate(ctx, create, org, a)
	if err != nil {
		return ReadOnlyUser{}, readOnlyFailure(ctx, err)
	}

	if created.Username == "" || created.Password == "" {
		return ReadOnlyUser{}, fmt.Errorf("%w: the provider returned no credentials", ErrReadOnlyUnavailable)
	}

	return created, nil
}

func readOnlyOps(engine grants.Engine) (list, create Op, class grants.Class, err error) {
	if engine == grants.EnginePostgreSQL {
		return opPostgresROUsers, opPostgresROCreate, grants.ClassPostgresRead, nil
	}

	if engine == grants.EngineMySQL {
		return opMySQLROUsers, opMySQLROCreate, grants.ClassMySQLRead, nil
	}

	return Op{}, Op{}, 0, fmt.Errorf("%w: %s has no read-only users", ErrReadOnlyUnavailable, engine)
}

// readOnlyFailure keeps the failures callers handle on their own and folds every
// other one into ErrReadOnlyUnavailable.
func readOnlyFailure(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, ErrUpstreamAuth), errors.Is(err, ErrAddonLookup), ctx.Err() != nil:
		return err
	case isGrantsError(err):
		return err
	default:
		return fmt.Errorf("%w: %w", ErrReadOnlyUnavailable, err)
	}
}

func isGrantsError(err error) bool {
	return errors.Is(err, grants.ErrReadOnly) || errors.Is(err, grants.ErrDatabaseDisabled) ||
		errors.Is(err, grants.ErrDatabaseWriteDisabled) || errors.Is(err, grants.ErrOrgNotGranted) ||
		errors.Is(err, grants.ErrResourceNotGranted) || errors.Is(err, grants.ErrInvalidRequest)
}

// readOnlyUserWire is one read-only user as the provider answers it. The field
// names are a guess: a username under either key, and the password when the
// provider shows it.
type readOnlyUserWire struct {
	Username string `json:"username"`
	User     string `json:"user"`
	Password string `json:"password"`
}

func (w readOnlyUserWire) user() ReadOnlyUser {
	name := w.Username
	if name == "" {
		name = w.User
	}

	return ReadOnlyUser{Username: strings.TrimSpace(name), Password: w.Password}
}

// providerArgs builds the call of an add-on provider route: the organisation and
// the add-on are named for the wall, the provider's own id goes in the path.
func (u *UserClient) providerArgs(org string, a AddonDetail) callArgs {
	args := u.args(map[string]string{paramRealAddon: a.RealID}, nil)
	args.org, args.resource, args.resourceKind = org, a.ID, grants.KindAddon

	return args
}

func (u *UserClient) readOnlyList(ctx context.Context, op Op, org string, a AddonDetail) ([]ReadOnlyUser, error) {
	resp, err := u.c.do(ctx, op, u.providerArgs(org, a)) //nolint:bodyclose // decodeJSON reads and closes the body.
	if err != nil {
		return nil, err
	}

	var wire []readOnlyUserWire

	if err := u.c.decodeJSON(resp, &wire); err != nil {
		return nil, err
	}

	out := make([]ReadOnlyUser, 0, min(len(wire), maxReadOnlyUsers))
	for _, w := range wire[:min(len(wire), maxReadOnlyUsers)] {
		out = append(out, w.user())
	}

	return out, nil
}

// readOnlyCreate asks the provider for a new read-only user. The request is never
// retried: a retry could create a second user.
func (u *UserClient) readOnlyCreate(ctx context.Context, op Op, org string, a AddonDetail) (ReadOnlyUser, error) {
	args := u.providerArgs(org, a)
	args.header = http.Header{"Content-Type": []string{"application/json"}}

	resp, err := u.c.do(ctx, op, args) //nolint:bodyclose // decodeJSON reads and closes the body.
	if err != nil {
		return ReadOnlyUser{}, err
	}

	var wire readOnlyUserWire

	if err := u.c.decodeJSON(resp, &wire); err != nil {
		return ReadOnlyUser{}, err
	}

	return wire.user(), nil
}

// DatabaseTLSRelaxations returns the connection's two opt-ins to a weaker TLS rule:
// plain text for a Redis add-on that offers no TLS, and an unverified certificate
// for PostgreSQL and MySQL. Both are off unless the owner ticked them on the
// selection page.
func (u *UserClient) DatabaseTLSRelaxations() (redisPlaintext, acceptSelfSigned bool) {
	return u.grant.RedisPlaintext, u.grant.AcceptSelfSigned
}
