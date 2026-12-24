package grants

import "slices"

// Access is the access level chosen on the selection page.
type Access string

// Mode says whether a dimension (organisations, resources) is open or listed.
type Mode string

// Class is the kind of operation being checked.
type Class int

// Kind is the type of object a Ref points at.
type Kind string

const (
	// AccessRead allows read, secret and metrics classes only.
	AccessRead Access = "read"
	// AccessWrite additionally allows the write class.
	AccessWrite Access = "write"

	// ModeAll allows everything of the dimension, including objects created later.
	ModeAll Mode = "all"
	// ModeOnly allows just the listed ids; an empty list allows nothing.
	ModeOnly Mode = "only"

	// KindOrg is an organisation-level reference.
	KindOrg Kind = "org"
	// KindApp is an application.
	KindApp Kind = "app"
	// KindAddon is an add-on.
	KindAddon Kind = "addon"
)

// Classes start at 1 so the zero value is not a valid class (fail closed).
const (
	ClassRead Class = iota + 1
	ClassWrite
	ClassSecret
	ClassMetrics
	// ClassBilling reads credits, consumption and invoices; refused unless the
	// billing switch is on.
	ClassBilling
	// ClassCreate creates an application or add-on in an organisation. It needs
	// read-write access and an organisation-level ref, which is allowed even
	// under a resource selection of ModeOnly: the new resource is added to the
	// grant by the caller.
	ClassCreate
	// ClassDelete deletes an application or add-on; refused unless the delete
	// switch is on, on top of read-write access.
	ClassDelete
	// The database classes query the data inside an add-on, one pair per engine.
	// A read class needs the engine's read switch; a write class needs the
	// engine's write switch on top of read-write access. Both name one add-on.
	ClassPostgresRead
	ClassPostgresWrite
	ClassMySQLRead
	ClassMySQLWrite
	ClassRedisRead
	ClassRedisWrite
	// ClassS3List lists the buckets and the objects of a Cellar add-on; refused
	// unless the S3 list switch is on.
	ClassS3List
	// ClassS3Get reads an object of a Cellar add-on (its metadata, a download
	// link); refused unless the S3 get switch is on.
	ClassS3Get
	// ClassS3Write puts or deletes an object of a Cellar add-on (an upload link,
	// a deletion); refused unless the S3 write switch is on, on top of read-write
	// access.
	ClassS3Write
)

// Ref identifies what an operation touches.
//
// For KindOrg, ID is the organisation id and Org must be empty or equal to ID;
// any other Org is refused as inconsistent. For KindApp and KindAddon, Org is
// the owning organisation and must not be empty.
//
// An organisation-level ref reaches every resource of the organisation, so
// under a resource selection of ModeOnly only ClassRead (listing calls, whose
// results the caller filters with FilterResources), ClassCreate and
// ClassBilling are allowed on it; ClassWrite, ClassSecret, ClassMetrics,
// ClassDelete and the three S3 classes are refused with ErrResourceNotGranted.
type Ref struct {
	Org  string
	Kind Kind
	ID   string
}

// Grant is one connection's selection. The zero value allows nothing.
//
// Listed ids are stored without their organisation, so they are matched on the
// id alone: the caller must take the organisation from the route, and Clever
// Cloud answers 404 when an id does not belong to the organisation in the path.
type Grant struct {
	UserID, ClientID string
	Access           Access
	OrgMode          Mode
	ResourceMode     Mode
	MetricsEnabled   bool
	// BillingEnabled allows ClassBilling operations (credits, consumption, invoices).
	BillingEnabled bool
	// DeleteEnabled allows ClassDelete operations, on top of AccessWrite.
	DeleteEnabled bool
	// The database switches choose what a connection may do inside the add-ons of
	// each engine. A write switch is only valid with its read switch on (the
	// store refuses the other combination) and, like every write, needs AccessWrite.
	PostgresRead, PostgresWrite bool
	MySQLRead, MySQLWrite       bool
	RedisRead, RedisWrite       bool
	// RedisPlaintext lets a Redis add-on that offers no TLS be queried in plain text.
	// Only meaningful with RedisRead; the connection's opt-in, off by default.
	RedisPlaintext bool
	// AcceptSelfSigned keeps TLS on for PostgreSQL and MySQL but does not verify the
	// add-on's certificate (Clever Cloud add-on hosts only). Only meaningful with a
	// PostgreSQL or MySQL read switch; the connection's opt-in, off by default.
	AcceptSelfSigned bool
	// S3ListEnabled allows ClassS3List operations: the buckets and objects of a
	// selected Cellar add-on can be listed.
	S3ListEnabled bool
	// S3GetEnabled allows ClassS3Get operations: an object of a selected Cellar
	// add-on can be described and a download link made for it.
	S3GetEnabled bool
	// S3WriteEnabled allows ClassS3Write operations, on top of AccessWrite: an
	// object of a selected Cellar add-on can be deleted and an upload link made.
	S3WriteEnabled bool
	Orgs           []string
	Apps           []string
	Addons         []string
}

func validAccess(a Access) bool { return a == AccessRead || a == AccessWrite }
func validMode(m Mode) bool     { return m == ModeAll || m == ModeOnly }

func contains(list []string, id string) bool { return slices.Contains(list, id) }

// orgAllowed reports whether org is inside the organisation selection.
func (g Grant) orgAllowed(org string) bool {
	if org == "" {
		return false
	}

	switch g.OrgMode {
	case ModeAll:
		return true
	case ModeOnly:
		return contains(g.Orgs, org)
	default:
		return false
	}
}

// resourceAllowed reports whether an app or add-on id is inside the resource
// selection. The organisation must already have been checked.
func (g Grant) resourceAllowed(kind Kind, id string) bool {
	if id == "" {
		return false
	}

	switch g.ResourceMode {
	case ModeAll:
		return true
	case ModeOnly:
		switch kind {
		case KindApp:
			return contains(g.Apps, id)
		case KindAddon:
			return contains(g.Addons, id)
		case KindOrg:
			return false
		}
	}

	return false
}

// classAllowed applies the access level and metrics switch to a class.
func (g Grant) classAllowed(c Class) error {
	switch c {
	case ClassRead, ClassSecret:
		return nil
	case ClassWrite, ClassCreate:
		return g.needsWrite()
	case ClassMetrics:
		if !g.MetricsEnabled {
			return ErrMetricsDisabled
		}

		return nil
	case ClassBilling:
		if !g.BillingEnabled {
			return ErrBillingDisabled
		}

		return nil
	case ClassDelete:
		if err := g.needsWrite(); err != nil {
			return err
		}

		if !g.DeleteEnabled {
			return ErrDeleteDisabled
		}

		return nil
	case ClassPostgresRead, ClassPostgresWrite, ClassMySQLRead, ClassMySQLWrite, ClassRedisRead, ClassRedisWrite:
		return g.databaseClassAllowed(c)
	case ClassS3List, ClassS3Get, ClassS3Write:
		return g.s3Allowed(c)
	default:
		return ErrInvalidRequest
	}
}

// needsWrite refuses a read-only connection.
func (g Grant) needsWrite() error {
	if g.Access != AccessWrite {
		return ErrReadOnly
	}

	return nil
}

// databaseClassAllowed applies the switches of the database classes.
func (g Grant) databaseClassAllowed(c Class) error {
	for _, e := range Engines {
		read, write, _ := DatabaseClasses(e)
		onRead, onWrite := g.DatabaseSwitches(e)

		if c == read {
			return databaseRead(onRead)
		}

		if c == write {
			return g.databaseWrite(onWrite)
		}
	}

	return ErrInvalidRequest
}

// databaseRead applies an engine's read switch.
func databaseRead(on bool) error {
	if !on {
		return ErrDatabaseDisabled
	}

	return nil
}

// databaseWrite applies an engine's write switch and the access level.
func (g Grant) databaseWrite(on bool) error {
	if g.Access != AccessWrite {
		return ErrReadOnly
	}

	if !on {
		return ErrDatabaseWriteDisabled
	}

	return nil
}

// s3Allowed applies the Cellar switch of an S3 class. Put and delete also need
// read-write access.
func (g Grant) s3Allowed(c Class) error {
	if c == ClassS3List && !g.S3ListEnabled {
		return ErrS3ListDisabled
	}

	if c == ClassS3Get && !g.S3GetEnabled {
		return ErrS3GetDisabled
	}

	if c == ClassS3Write {
		if err := g.needsWrite(); err != nil {
			return err
		}

		if !g.S3WriteEnabled {
			return ErrS3WriteDisabled
		}
	}

	return nil
}

// Allows returns nil when the operation class on ref is inside the grant, and
// otherwise the typed error naming the part of the grant that refused it.
//
// Listed app and add-on ids are matched without their organisation (see
// Grant). With ResourceMode ModeOnly, an organisation-level ref allows only
// ClassRead (see Ref).
func (g Grant) Allows(c Class, ref Ref) error {
	if !g.valid() {
		return ErrOrgNotGranted
	}

	if err := g.classAllowed(c); err != nil {
		return err
	}

	switch ref.Kind {
	case KindOrg:
		return g.allowsOrg(c, ref)
	case KindApp, KindAddon:
		if !g.orgAllowed(ref.Org) {
			return ErrOrgNotGranted
		}

		if !g.resourceAllowed(ref.Kind, ref.ID) {
			return ErrResourceNotGranted
		}

		return nil
	default:
		return ErrInvalidRequest
	}
}

// allowsOrg checks an organisation-level reference once the class passed.
func (g Grant) allowsOrg(c Class, ref Ref) error {
	if ref.Org != "" && ref.Org != ref.ID {
		return ErrOrgNotGranted
	}

	if !g.orgAllowed(ref.ID) {
		return ErrOrgNotGranted
	}

	// Create and billing target the organisation itself, not a resource of it, so
	// they are the only non-read classes an organisation-level ref allows under a
	// resource selection. The billing switch is the user's explicit opt-in to
	// organisation-wide figures.
	if c != ClassRead && c != ClassCreate && c != ClassBilling && g.ResourceMode == ModeOnly {
		return ErrResourceNotGranted
	}

	return nil
}

// FilterOrgs returns the ids inside the organisation selection, in input
// order, as a new non-nil slice.
func (g Grant) FilterOrgs(ids []string) []string {
	out := make([]string, 0, len(ids))
	if !g.valid() {
		return out
	}

	for _, id := range ids {
		if g.orgAllowed(id) {
			out = append(out, id)
		}
	}

	return out
}

// FilterResources returns the app or add-on ids of org that the grant allows,
// in input order, as a new non-nil slice. KindOrg is not a resource and
// matches nothing.
func (g Grant) FilterResources(org string, kind Kind, ids []string) []string {
	out := make([]string, 0, len(ids))
	if !g.valid() || (kind != KindApp && kind != KindAddon) || !g.orgAllowed(org) {
		return out
	}

	for _, id := range ids {
		if g.resourceAllowed(kind, id) {
			out = append(out, id)
		}
	}

	return out
}

func (g Grant) valid() bool {
	return validAccess(g.Access) && validMode(g.OrgMode) && validMode(g.ResourceMode)
}

// Engine is a kind of database an add-on can run.
type Engine string

const (
	// EnginePostgreSQL is the PostgreSQL add-on.
	EnginePostgreSQL Engine = "postgresql"
	// EngineMySQL is the MySQL add-on.
	EngineMySQL Engine = "mysql"
	// EngineRedis is the Redis add-on.
	EngineRedis Engine = "redis"
)

// Engines lists every engine, in the order the selection page shows them.
var Engines = []Engine{EnginePostgreSQL, EngineMySQL, EngineRedis}

// DatabaseClasses returns the read and write class of an engine; ok is false for
// an unknown engine.
func DatabaseClasses(e Engine) (read, write Class, ok bool) {
	switch e {
	case EnginePostgreSQL:
		return ClassPostgresRead, ClassPostgresWrite, true
	case EngineMySQL:
		return ClassMySQLRead, ClassMySQLWrite, true
	case EngineRedis:
		return ClassRedisRead, ClassRedisWrite, true
	default:
		return 0, 0, false
	}
}

// DatabaseSwitches returns the read and write switches of an engine.
func (g Grant) DatabaseSwitches(e Engine) (read, write bool) {
	switch e {
	case EnginePostgreSQL:
		return g.PostgresRead, g.PostgresWrite
	case EngineMySQL:
		return g.MySQLRead, g.MySQLWrite
	case EngineRedis:
		return g.RedisRead, g.RedisWrite
	default:
		return false, false
	}
}

// SetDatabase sets both switches of an engine. A write without read is
// normalised to no access at all: the pair is only valid read-first.
func (g *Grant) SetDatabase(e Engine, read, write bool) {
	read = read || write

	switch e {
	case EnginePostgreSQL:
		g.PostgresRead, g.PostgresWrite = read, write
	case EngineMySQL:
		g.MySQLRead, g.MySQLWrite = read, write
	case EngineRedis:
		g.RedisRead, g.RedisWrite = read, write
	}
}
