package cleverauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
	"github.com/samber/clevercloud-mcp/internal/obs"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	// maxOrgsListed bounds the organisations offered one by one: each costs two
	// Clever Cloud calls (applications and add-ons) while the page renders. The
	// others can only be chosen as part of "All".
	maxOrgsListed = 30
	// orgResourceCalls is what one listed organisation costs: its applications
	// and its add-ons.
	orgResourceCalls = 2
	// maxResourcesListedPerOrg bounds the applications and add-ons offered one by
	// one inside an organisation, so the page and its form stay small. An
	// organisation with more can only be chosen as part of "All".
	maxResourcesListedPerOrg = 60
	// maxNameRunes cuts the names shown: they are untrusted text of any length.
	maxNameRunes = 80
	// maxFormBytes bounds the selection form. The largest honest form lists
	// maxOrgsListed*maxResourcesListedPerOrg ids of about 50 bytes each, under 100 KiB.
	maxFormBytes = 256 << 10
	// maxValuesPerField bounds the repeated fields (org, app, addon): above the
	// 1800 resources the page can offer at most, below what a flood would send.
	maxValuesPerField = 2000

	// Fields of the selection form.
	fieldPending      = "pending"
	fieldSession      = "session"
	fieldOrgMode      = "org_mode"
	fieldOrg          = "org"
	fieldResourceMode = "resource_mode"
	fieldApp          = "app"
	fieldAddon        = "addon"
	fieldAccess       = "access"
	fieldMetrics      = "metrics"
	fieldBilling      = "billing"
	fieldDelete       = "delete"
	fieldS3List       = "s3_list"
	fieldS3Get        = "s3_get"
	fieldS3Write      = "s3_write"
	// fieldDBPrefix starts the radio name of each database engine: db_postgresql,
	// db_mysql, db_redis. The value is dbNone, dbRead or dbWrite.
	fieldDBPrefix = "db_"
	// fieldAcceptSelfSigned and fieldRedisPlaintext are the opt-in boxes of the
	// Databases block that relax the TLS rule of one engine family.
	fieldAcceptSelfSigned = "db_accept_self_signed"
	fieldRedisPlaintext   = "db_redis_plaintext"

	labelPersonalSpace = "Personal space"
	labelUnnamed       = "Unnamed"
	ellipsis           = "…"

	msgEmptySelection  = "Choose at least one item, or choose All."
	msgForeignResource = "You ticked an application or add-on of an organisation you did not select. Untick it, or select its organisation."
	msgTickedUnderAll  = "You ticked items but chose All. Choose Only these, or untick the boxes."
)

var (
	errInvalidSelection = errors.New("cleverauth: invalid selection")
	errEmptySelection   = errors.New("cleverauth: empty selection")
	// errForeignResource reports a ticked resource whose organisation the
	// selection leaves out.
	errForeignResource = errors.New("cleverauth: resource of an unselected organisation")
)

// resource is an application or an add-on offered on the page.
type resource struct {
	ID, Name string
	// Checked: the user ticked it before the page was shown again.
	Checked bool
}

// orgView is an organisation, or the personal space, as the page lists it.
type orgView struct {
	ID      string
	Label   string
	Checked bool
	// Apps and Addons are the resources offered one by one; empty when the
	// organisation is TooMany or Unlisted.
	Apps, Addons []resource
	// TooMany: the organisation has more resources than maxResourcesListedPerOrg.
	TooMany bool
	// Unlisted: Clever Cloud refused to list the organisation's resources.
	Unlisted bool
}

// account is what the page offers: the user's organisations and their resources.
type account struct {
	orgs []orgView
	// capped: the account has more organisations than maxOrgsListed.
	capped bool
}

// selectView is the data of select.html.
type selectView struct {
	// Action, Pending and Session make up the form: Session is the sealed
	// session of this sign-in (see session).
	Action, Pending, Session string
	// Error is an inline message above the form; empty omits it.
	Error      string
	Orgs       []orgView
	OrgsCapped bool
	MaxOrgs    int
	// OrgOnly, ResourceOnly, Write, Metrics, Billing and Delete are the radios
	// and the boxes as the user left them; a first page has the defaults (all,
	// all, read, metrics on, billing off, delete off). S3List, S3Get and S3Write
	// are the boxes of the Cellar block, all off by default.
	OrgOnly, ResourceOnly, Write, Metrics, Billing, Delete bool
	S3List, S3Get, S3Write                                 bool
	// Databases is one row per engine, with the level the user left.
	Databases []dbView
	// DBAcceptSelfSigned and DBRedisPlaintext are the TLS opt-in boxes of the block, off by default.
	DBAcceptSelfSigned, DBRedisPlaintext bool
}

// Levels of one database engine on the selection page.
const (
	dbNone  = "none"
	dbRead  = "read"
	dbWrite = "write"
)

// dbLabels names each engine on the page, in the order of grants.Engines.
var dbLabels = map[grants.Engine]string{
	grants.EnginePostgreSQL: "PostgreSQL",
	grants.EngineMySQL:      "MySQL",
	grants.EngineRedis:      "Redis",
}

// dbSwitches maps an engine and a level to the grant_switches_total value.
var dbSwitches = map[grants.Engine]map[string]string{
	grants.EnginePostgreSQL: {dbRead: obs.SwitchPostgresRead, dbWrite: obs.SwitchPostgresWrite},
	grants.EngineMySQL:      {dbRead: obs.SwitchMySQLRead, dbWrite: obs.SwitchMySQLWrite},
	grants.EngineRedis:      {dbRead: obs.SwitchRedisRead, dbWrite: obs.SwitchRedisWrite},
}

// dbView is one row of the Databases block: a radio group of three levels.
type dbView struct {
	// Field is the radio name, Label the engine as the user knows it.
	Field, Label string
	// None, Read and Write say which radio is checked.
	None, Read, Write bool
}

// dbViews builds the rows of the block for the levels in sel (nil: all none).
func dbViews(levels map[grants.Engine]string) []dbView {
	rows := make([]dbView, 0, len(grants.Engines))

	for _, e := range grants.Engines {
		lvl := levels[e]
		rows = append(rows, dbView{
			Field: fieldDBPrefix + string(e), Label: dbLabels[e],
			None: lvl == "" || lvl == dbNone, Read: lvl == dbRead, Write: lvl == dbWrite,
		})
	}

	return rows
}

// session is what the page's form carries back, sealed for the one pending
// sign-in. HandleSelection can then re-show the page after a refused selection
// without consuming the sign-in, which Server.Resume does. It only serves that
// re-render: the grant is always built from the app data Resume hands back.
type session struct {
	Version  int    `json:"v"`
	UserID   string `json:"user_id"`
	CleverID string `json:"clever_id"`
	// Deadline (Unix seconds) ends the session: signInLifetime after the page was first shown.
	Deadline int64 `json:"deadline"`
	// Binding is a keyed digest of the sign-in's browser binding cookie (see
	// bindingDigest): only the browser that started the sign-in can use the session.
	Binding []byte `json:"binding"`
	// Rerenders counts the pages shown again after a refused selection.
	Rerenders int `json:"rerenders"`
}

// bindingDigest is HMAC-SHA256, under a key derived from the keyring, of the
// pending sign-in id and the binding cookie value. A digest rather than the
// cookie itself: the session reaches the browser and the cookie is HttpOnly,
// which the page's own copy must not undo. The id is in it so a digest taken
// for one sign-in means nothing for another.
func (u *Upstream) bindingDigest(pendingID, cookie string) []byte {
	active, _ := u.kr.HMACSecrets(bindingLabel)

	return digestWith(active, pendingID, cookie)
}

func digestWith(key []byte, pendingID, cookie string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(pendingID + aadSep + cookie))

	return mac.Sum(nil)
}

// bindingMatches reports whether cookie is the binding the session was made
// for, under the active key or one still listed after a rotation.
func (u *Upstream) bindingMatches(s session, pendingID, cookie string) bool {
	active, rotated := u.kr.HMACSecrets(bindingLabel)

	for _, key := range append([][]byte{active}, rotated...) {
		if hmac.Equal(s.Binding, digestWith(key, pendingID, cookie)) {
			return true
		}
	}

	return false
}

// sealSession seals s for pendingID and encodes it for a hidden field.
func (u *Upstream) sealSession(pendingID string, s session) (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("cleverauth: encode session: %w", err)
	}

	ct, err := u.kr.Encrypt(raw, aad(sessionAAD, pendingID))
	if err != nil {
		return "", fmt.Errorf("cleverauth: seal session: %w", err)
	}

	return base64.RawURLEncoding.EncodeToString(ct), nil
}

// openSession opens the form's session for pendingID; a session sealed for
// another sign-in, or altered, does not open.
func (u *Upstream) openSession(pendingID, sealed string) (session, bool) {
	ct, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil || pendingID == "" {
		return session{}, false
	}

	raw, err := u.kr.Decrypt(ct, aad(sessionAAD, pendingID))
	if err != nil {
		return session{}, false
	}

	var s session
	if err := json.Unmarshal(raw, &s); err != nil || s.Version != stepVersion || s.UserID == "" {
		return session{}, false
	}

	return s, true
}

// newSelectView builds the page of pendingID for sess.
func (u *Upstream) newSelectView(pendingID string, sess session, acc account) (selectView, error) {
	sealed, err := u.sealSession(pendingID, sess)
	if err != nil {
		return selectView{}, err
	}

	return u.viewOf(pendingID, sealed, acc, "", nil), nil
}

// viewOf builds the page. sel is the choice to show again after a refusal; nil
// shows the defaults.
func (u *Upstream) viewOf(pendingID, sealedSession string, acc account, msg string, sel *selection) selectView {
	v := selectView{
		Action: u.selectURL, Pending: pendingID, Session: sealedSession, Error: msg,
		Orgs: acc.orgs, OrgsCapped: acc.capped, MaxOrgs: maxOrgsListed, Metrics: true,
		Databases: dbViews(nil),
	}

	if sel == nil {
		return v
	}

	v.OrgOnly, v.ResourceOnly = sel.orgMode == grants.ModeOnly, sel.resourceMode == grants.ModeOnly
	v.Write, v.Metrics = sel.access == grants.AccessWrite, sel.metrics
	v.Billing, v.Delete = sel.billing, sel.delete
	v.S3List, v.S3Get, v.S3Write = sel.s3List, sel.s3Get, sel.s3Write
	v.Databases = dbViews(sel.databases)
	v.DBAcceptSelfSigned, v.DBRedisPlaintext = sel.acceptSelfSigned, sel.redisPlaintext
	v.Orgs = make([]orgView, len(acc.orgs))

	for i, o := range acc.orgs {
		o.Checked = slices.Contains(sel.orgs, o.ID)
		o.Apps = ticked(o.Apps, sel.apps)
		o.Addons = ticked(o.Addons, sel.addons)
		v.Orgs[i] = o
	}

	return v
}

// ticked copies list with the entries of ids marked Checked. Only ids the
// account offers are in list, so a foreign id the user sent is never shown.
func ticked(list []resource, ids []string) []resource {
	out := make([]resource, len(list))

	for i, r := range list {
		r.Checked = slices.Contains(ids, r.ID)
		out[i] = r
	}

	return out
}

// readAllGrant lets the page read the whole account: the selection it builds is
// what narrows later reads. It is built in code and never stored.
func readAllGrant() grants.Grant {
	return grants.Grant{Access: grants.AccessRead, OrgMode: grants.ModeAll, ResourceMode: grants.ModeAll}
}

// cleanName shows an untrusted name: control characters become spaces, and the
// text is cut at maxNameRunes. The template escapes what remains.
func cleanName(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}

		return r
	}, s))

	if s == "" {
		return labelUnnamed
	}

	if utf8.RuneCountInString(s) <= maxNameRunes {
		return s
	}

	return string([]rune(s)[:maxNameRunes]) + ellipsis
}

// readAccount reads the organisations of the user behind cred, with their
// applications and add-ons. personalID is the user's Clever Cloud id, which is
// also the id of their personal space; the space is listed first and labelled.
// errGlobalBudget stops an account read the global Clever Cloud budget refused.
var errGlobalBudget = errors.New("cleverauth: global clever cloud budget exhausted")

// payGlobal charges n Clever Cloud calls to the global budget; nil limiter
// charges nothing.
func (u *Upstream) payGlobal(n int) error {
	if u.limiter == nil {
		return nil
	}

	if ok, _ := u.limiter.AllowGlobalN(n); !ok {
		return errGlobalBudget
	}

	return nil
}

// readAccount reads the organisations and their resources. pay (nullable:
// nil is free) is charged before each Clever Cloud call: one for the list,
// orgResourceCalls per organisation.
func (u *Upstream) readAccount(ctx context.Context, cred clever.Credentials, personalID string, pay func(n int) error) (account, error) {
	if pay == nil {
		pay = func(int) error { return nil }
	}

	uc := u.client.For(cred, readAllGrant())

	if err := pay(1); err != nil {
		return account{}, err
	}

	orgs, err := uc.Organisations(ctx)
	if err != nil {
		return account{}, fmt.Errorf("list organisations: %w", err)
	}

	slices.SortStableFunc(orgs, func(a, b clever.Organisation) int {
		return boolRank(b.ID == personalID) - boolRank(a.ID == personalID)
	})

	var acc account

	for i, o := range orgs {
		if i >= maxOrgsListed {
			acc.capped = true
			break
		}

		ov := orgView{ID: o.ID, Label: cleanName(o.Name)}
		if o.ID == personalID && personalID != "" {
			ov.Label = labelPersonalSpace
		}

		if err := pay(orgResourceCalls); err != nil {
			return account{}, err
		}

		if err := u.fillResources(ctx, uc, &ov); err != nil {
			return account{}, err
		}

		acc.orgs = append(acc.orgs, ov)
	}

	return acc, nil
}

func boolRank(b bool) int {
	if b {
		return 1
	}

	return 0
}

// fillResources lists the applications and add-ons of ov. An organisation whose
// resources Clever Cloud will not list, or that has too many, is left without
// them: it can only be chosen as part of "All".
func (u *Upstream) fillResources(ctx context.Context, uc *clever.UserClient, ov *orgView) error {
	apps, err := uc.Applications(ctx, ov.ID)
	if err == nil {
		var addons []clever.Addon

		addons, err = uc.Addons(ctx, ov.ID)
		if err == nil {
			if len(apps)+len(addons) > maxResourcesListedPerOrg {
				ov.TooMany = true
				return nil
			}

			for _, a := range apps {
				ov.Apps = append(ov.Apps, resource{ID: a.ID, Name: cleanName(a.Name)})
			}

			for _, a := range addons {
				ov.Addons = append(ov.Addons, resource{ID: a.ID, Name: cleanName(a.Name)})
			}

			return nil
		}
	}

	if ce, ok := errors.AsType[*clever.Error](err); ok && (ce.Kind == clever.KindNotFound || ce.Kind == clever.KindForbidden) {
		ov.Unlisted = true
		return nil
	}

	return fmt.Errorf("list resources: %w", err)
}

// selection is the user's choice as the form states it, before it is checked
// against the account.
type selection struct {
	access                grants.Access
	orgMode, resourceMode grants.Mode
	orgs, apps, addons    []string
	metrics               bool
	// billing and delete are the opt-in boxes for credits and invoices and for
	// deleting applications and add-ons. delete only holds on a read-write selection.
	billing, delete bool
	// s3List, s3Get and s3Write are the opt-in boxes of the Cellar block: listing
	// buckets and objects, reading objects, and putting and deleting objects.
	// s3Write only holds on a read-write selection.
	s3List, s3Get, s3Write bool
	// databases holds the level (dbNone, dbRead, dbWrite) of each engine. A
	// write level only holds on a read-write selection.
	databases map[grants.Engine]string
	// acceptSelfSigned and redisPlaintext are the TLS opt-ins. Each only holds with
	// an engine level it relaxes (PostgreSQL or MySQL, Redis), else it is dropped.
	acceptSelfSigned, redisPlaintext bool
}

// parseSelection reads the form's fields. A field left out takes the page's
// default (read-only, all organisations, all resources); a value it cannot
// take, or a repeated field that is too long, is an error. The metrics,
// billing, delete and Cellar boxes are checkboxes: on when the browser sent them,
// off when it did not. The delete and the put-and-delete boxes are dropped on a
// read-only selection, which cannot change anything anyway, so the stored grant
// never claims a right it cannot use.
func parseSelection(f url.Values) (selection, error) {
	s := selection{
		access:       grants.AccessRead,
		orgMode:      grants.ModeAll,
		resourceMode: grants.ModeAll,
		orgs:         f[fieldOrg],
		apps:         f[fieldApp],
		addons:       f[fieldAddon],
		metrics:      f.Get(fieldMetrics) != "",
		billing:      f.Get(fieldBilling) != "",
		s3List:       f.Get(fieldS3List) != "",
		s3Get:        f.Get(fieldS3Get) != "",
		databases:    map[grants.Engine]string{},
	}

	switch v := f.Get(fieldAccess); grants.Access(v) {
	case "", grants.AccessRead:
	case grants.AccessWrite:
		s.access = grants.AccessWrite
		s.delete = f.Get(fieldDelete) != ""
		s.s3Write = f.Get(fieldS3Write) != ""
	default:
		return selection{}, errInvalidSelection
	}

	var err error

	if s.orgMode, err = parseMode(f.Get(fieldOrgMode)); err != nil {
		return selection{}, err
	}

	if s.resourceMode, err = parseMode(f.Get(fieldResourceMode)); err != nil {
		return selection{}, err
	}

	for _, list := range [][]string{s.orgs, s.apps, s.addons} {
		if len(list) > maxValuesPerField {
			return selection{}, errInvalidSelection
		}
	}

	if s.databases, err = parseDatabases(f, s.access); err != nil {
		return selection{}, err
	}

	s.acceptSelfSigned = f.Get(fieldAcceptSelfSigned) != ""
	s.redisPlaintext = f.Get(fieldRedisPlaintext) != ""

	return s, nil
}

// parseDatabases reads the radio of each engine. A field left out is none; a
// value other than none, read or write is an error. Write is lowered to read on
// a read-only selection, which cannot write, so the stored grant never claims a
// right it cannot use.
func parseDatabases(f url.Values, access grants.Access) (map[grants.Engine]string, error) {
	levels := make(map[grants.Engine]string, len(grants.Engines))

	for _, e := range grants.Engines {
		switch v := f.Get(fieldDBPrefix + string(e)); v {
		case "", dbNone:
			levels[e] = dbNone
		case dbRead:
			levels[e] = dbRead
		case dbWrite:
			levels[e] = dbWrite
			if access != grants.AccessWrite {
				levels[e] = dbRead
			}
		default:
			return nil, errInvalidSelection
		}
	}

	return levels, nil
}

// applyDatabases sets the six database switches of g from the levels.
func (s selection) applyDatabases(g *grants.Grant) {
	for _, e := range grants.Engines {
		lvl := s.databases[e]
		g.SetDatabase(e, lvl == dbRead || lvl == dbWrite, lvl == dbWrite)
	}

	// A TLS opt-in without the engine it relaxes would claim a switch with nothing
	// behind it: the store refuses that pair, so it is dropped here.
	g.AcceptSelfSigned = s.acceptSelfSigned && (g.PostgresRead || g.MySQLRead)
	g.RedisPlaintext = s.redisPlaintext && g.RedisRead
}

// databaseSwitches lists the grant_switches_total values of the database
// levels g turned on, for the observer.
func databaseSwitches(g grants.Grant) []string {
	var out []string

	for _, e := range grants.Engines {
		read, write := g.DatabaseSwitches(e)
		if read {
			out = append(out, dbSwitches[e][dbRead])
		}

		if write {
			out = append(out, dbSwitches[e][dbWrite])
		}
	}

	return out
}

// ambiguous reports a form that chose All for a dimension yet ticked items of
// it: ignoring the ticks would grant more than the user may mean, so it is refused.
func (s selection) ambiguous() bool {
	return (s.orgMode == grants.ModeAll && len(s.orgs) > 0) ||
		(s.resourceMode == grants.ModeAll && len(s.apps)+len(s.addons) > 0)
}

func parseMode(v string) (grants.Mode, error) {
	switch grants.Mode(v) {
	case "", grants.ModeAll:
		return grants.ModeAll, nil
	case grants.ModeOnly:
		return grants.ModeOnly, nil
	default:
		return "", errInvalidSelection
	}
}

// keepKnown returns the ids of want, once each and in the order given, that
// known accepts. Ids are matched exactly; the others are dropped.
func keepKnown(want []string, known func(string) bool) []string {
	var out []string

	for _, id := range want {
		if known(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}

	return out
}

// grant builds the grant of (userID, clientID) from the selection and the
// account read just now: an id the account does not offer is dropped, as is a
// A mode "only" left with nothing is errEmptySelection; a ticked resource of
// an organisation the selection leaves out is errForeignResource.
func (s selection) grant(userID, clientID string, acc account) (grants.Grant, error) {
	g := grants.Grant{
		UserID: userID, ClientID: clientID, Access: s.access,
		OrgMode: s.orgMode, ResourceMode: s.resourceMode, MetricsEnabled: s.metrics,
		BillingEnabled: s.billing, DeleteEnabled: s.delete,
		S3ListEnabled: s.s3List, S3GetEnabled: s.s3Get, S3WriteEnabled: s.s3Write,
	}
	s.applyDatabases(&g)

	offeredOrg := map[string]bool{}
	appOrg, addonOrg := map[string]string{}, map[string]string{}

	for _, o := range acc.orgs {
		offeredOrg[o.ID] = true

		for _, a := range o.Apps {
			appOrg[a.ID] = o.ID
		}

		for _, a := range o.Addons {
			addonOrg[a.ID] = o.ID
		}
	}

	if s.orgMode == grants.ModeOnly {
		g.Orgs = keepKnown(s.orgs, func(id string) bool { return offeredOrg[id] })
		if len(g.Orgs) == 0 {
			return grants.Grant{}, errEmptySelection
		}
	}

	orgAllowed := func(org string) bool {
		return s.orgMode == grants.ModeAll || slices.Contains(g.Orgs, org)
	}

	if s.resourceMode == grants.ModeOnly {
		if hasForeign(s.apps, appOrg, orgAllowed) || hasForeign(s.addons, addonOrg, orgAllowed) {
			return grants.Grant{}, errForeignResource
		}

		g.Apps = keepKnown(s.apps, func(id string) bool { o, ok := appOrg[id]; return ok && orgAllowed(o) })
		g.Addons = keepKnown(s.addons, func(id string) bool { o, ok := addonOrg[id]; return ok && orgAllowed(o) })

		if len(g.Apps)+len(g.Addons) == 0 {
			return grants.Grant{}, errEmptySelection
		}
	}

	return g, nil
}

// hasForeign reports whether ids holds a resource the account offers whose
// organisation (orgOf) allowed refuses. Ids the account does not offer are not
// foreign: keepKnown drops them.
func hasForeign(ids []string, orgOf map[string]string, allowed func(org string) bool) bool {
	return slices.ContainsFunc(ids, func(id string) bool {
		o, ok := orgOf[id]
		return ok && !allowed(o)
	})
}

// snapshot is an account read made for a sign-in's user during this request.
type snapshot struct {
	userID string
	acc    account
}

// accountOf reads the account of userID with the token stored for them. It
// returns the page to show when that fails: the token is gone or revoked
// (access ended), or Clever Cloud failed.
func (u *Upstream) accountOf(ctx context.Context, userID, personalID string) (account, *page) {
	// The form can be posted again until the sign-in's deadline, and each post
	// re-reads the account: one token of the user's read bucket per post, and
	// every Clever Cloud call charged to the global budget as it goes.
	if u.limiter != nil {
		if ok, _ := u.limiter.AllowN(userID, false, 1); !ok {
			u.log.InfoContext(ctx, "cleverauth: selection refused by the user's rate limit", slog.String(logKeyUserID, userID))
			return account{}, pageRateLimited
		}
	}

	tok, err := u.st.CleverToken(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return account{}, pageAccessEnded
	}

	if err != nil {
		u.log.ErrorContext(ctx, "cleverauth: load clever token", slog.String(logKeyUserID, userID), slog.Any(logKeyError, err))
		return account{}, pageInternal
	}

	acc, err := u.readAccount(ctx, clever.Credentials{Token: tok.Token, Secret: tok.Secret}, personalID, u.payGlobal)
	if err != nil {
		if errors.Is(err, errGlobalBudget) {
			u.log.InfoContext(ctx, "cleverauth: selection refused by the global rate limit")
			return account{}, pageRateLimited
		}

		if ce, ok := errors.AsType[*clever.Error](err); ok && ce.Kind == clever.KindUnauthorized {
			u.log.InfoContext(ctx, "cleverauth: stored clever token no longer valid", slog.String(logKeyUserID, userID))
			return account{}, pageAccessEnded
		}

		u.log.WarnContext(ctx, "cleverauth: account read failed", clever.ErrorAttr(err))

		return account{}, pageCleverFailed
	}

	return acc, nil
}

// showPage writes a refusal page that does not end the sign-in.
func (u *Upstream) showPage(w http.ResponseWriter, r *http.Request, pg *page) {
	u.observer.Selection(selectionResult(pg))
	u.render(w, r, pg.status, pageError, pg)
}

// selectionResult is the selections_total result of a page that ends a
// submission without a connection.
func selectionResult(pg *page) string {
	switch pg {
	case pageTooLarge, pageInvalidSelection:
		return obs.SelectionInvalid
	case pageSessionRefused:
		return obs.SelectionRefused
	default:
		return obs.SelectionFailed
	}
}

// HandleSelection serves the selection form's POST: the only way to an
// authorization code. It reads the choice, reads the account again from Clever
// Cloud with the stored token (the form's ids are never trusted), stores the
// grant of this client for this user, and only then lets mcpauth issue the code.
// An empty "only" selection shows the page again, with a message, and keeps the
// sign-in open for the rest of its 10 minutes.
func (u *Upstream) HandleSelection(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)

	if err := r.ParseForm(); err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			u.showPage(w, r, pageTooLarge)
			return
		}

		u.showPage(w, r, pageInvalidSelection)

		return
	}

	form := r.PostForm

	sel, err := parseSelection(form)
	if err != nil {
		u.showPage(w, r, pageInvalidSelection)
		return
	}

	pendingID := form.Get(fieldPending)

	snap, done := u.precheck(w, r, pendingID, form.Get(fieldSession), sel)
	if done {
		return
	}

	if u.resumer == nil {
		u.log.ErrorContext(ctx, "cleverauth: no resumer set")
		u.showPage(w, r, pageInternal)

		return
	}

	u.resumer.Resume(w, r, pendingID, func(ctx context.Context, appData []byte) (string, error) {
		userID, err := u.storeGrant(ctx, appData, sel, snap)
		if err != nil {
			u.observer.Selection(obs.SelectionFailed)
		}

		return userID, err
	})
}

// precheck runs before Server.Resume, which ends the sign-in on any error of
// its finish function: a selection the user can fix is shown again instead. It
// needs the sign-in's user, which only the app data holds and only Resume can
// read, so it relies on the form's sealed session, and since it runs before
// mcpauth's own browser and stage checks it makes them itself: the session must
// open for this sign-in, be unexpired, carry the digest of this browser's
// binding cookie, and not have been used for more than maxRerenders pages.
// Otherwise it answers a generic page without reading the account. done is true
// when it wrote the answer.
func (u *Upstream) precheck(w http.ResponseWriter, r *http.Request, pendingID, sealed string, sel selection) (snap *snapshot, done bool) {
	ctx := r.Context()

	sess, ok := u.openSession(pendingID, sealed)
	cookie, cookieErr := r.Cookie(bindingCookieName)

	if !ok || cookieErr != nil || !u.now().Before(time.Unix(sess.Deadline, 0)) ||
		!u.bindingMatches(sess, pendingID, cookie.Value) || sess.Rerenders >= maxRerenders {
		u.log.InfoContext(ctx, "cleverauth: selection session refused")
		u.showPage(w, r, pageSessionRefused)

		return nil, true
	}

	acc, pg := u.accountOf(ctx, sess.UserID, sess.CleverID)
	if pg != nil {
		u.showPage(w, r, pg)
		return nil, true
	}

	msg := ""

	switch _, err := sel.grant(sess.UserID, "", acc); {
	case sel.ambiguous():
		msg = msgTickedUnderAll
	case errors.Is(err, errEmptySelection):
		msg = msgEmptySelection
	case errors.Is(err, errForeignResource):
		msg = msgForeignResource
	}

	if msg == "" {
		return &snapshot{userID: sess.UserID, acc: acc}, false
	}

	// The page comes back with the user's choice and a session that counts this page.
	sess.Rerenders++

	u.observer.Selection(obs.SelectionRerendered)

	next, err := u.sealSession(pendingID, sess)
	if err != nil {
		u.log.ErrorContext(ctx, "cleverauth: seal session", slog.Any(logKeyError, err))
		u.showPage(w, r, pageInternal)

		return nil, true
	}

	u.render(w, r, http.StatusBadRequest, pageSelect, u.viewOf(pendingID, next, acc, msg, &sel))

	return nil, true
}

// storeGrant is the finish function of Server.Resume: it builds the grant from
// the sign-in's parked user and client and the account as Clever Cloud shows it
// now, replaces that client's grant, and returns the user id for the code. snap
// is an account read made a moment ago for the same user, if any.
func (u *Upstream) storeGrant(ctx context.Context, appData []byte, sel selection, snap *snapshot) (string, error) {
	var st step
	if err := json.Unmarshal(appData, &st); err != nil || st.Version != stepVersion || st.UserID == "" || st.ClientID == "" {
		return "", errors.New("cleverauth: parked step is not usable")
	}

	var acc account

	if snap != nil && snap.userID == st.UserID {
		acc = snap.acc
	} else {
		var pg *page

		if acc, pg = u.accountOf(ctx, st.UserID, ""); pg != nil {
			return "", fmt.Errorf("cleverauth: read account: %s", pg.Title)
		}
	}

	g, err := sel.grant(st.UserID, st.ClientID, acc)
	if err != nil {
		return "", err
	}

	if err := u.st.SaveGrant(ctx, g); err != nil {
		u.log.ErrorContext(ctx, "cleverauth: save grant", slog.String(logKeyUserID, st.UserID), slog.Any(logKeyError, err))
		return "", fmt.Errorf("cleverauth: save grant: %w", err)
	}

	u.observer.Selection(obs.SelectionSaved)
	u.observer.GrantSaved(string(g.Access), string(g.OrgMode), string(g.ResourceMode), switchesOn(g)...)

	u.log.InfoContext(ctx, "cleverauth: grant saved", slog.String(logKeyUserID, st.UserID),
		slog.String("access", string(g.Access)), slog.String("org_mode", string(g.OrgMode)),
		slog.String("resource_mode", string(g.ResourceMode)), slog.Bool("metrics", g.MetricsEnabled),
		slog.Bool("billing", g.BillingEnabled), slog.Bool("delete", g.DeleteEnabled),
		slog.Bool("s3_list", g.S3ListEnabled), slog.Bool("s3_get", g.S3GetEnabled), slog.Bool("s3_write", g.S3WriteEnabled),
		slog.Int("databases_on", len(databaseSwitches(g))))

	return st.UserID, nil
}

// switchesOn lists the optional switches g turns on, as obs.GrantSwitches names them.
func switchesOn(g grants.Grant) []string {
	var on []string

	for _, s := range []struct {
		name    string
		enabled bool
	}{
		{obs.SwitchMetrics, g.MetricsEnabled},
		{obs.SwitchBilling, g.BillingEnabled},
		{obs.SwitchDelete, g.DeleteEnabled},
		{obs.SwitchS3List, g.S3ListEnabled},
		{obs.SwitchS3Get, g.S3GetEnabled},
		{obs.SwitchS3Write, g.S3WriteEnabled},
	} {
		if s.enabled {
			on = append(on, s.name)
		}
	}

	if g.RedisPlaintext {
		on = append(on, obs.SwitchRedisPlaintext)
	}

	if g.AcceptSelfSigned {
		on = append(on, obs.SwitchAcceptSelfSigned)
	}

	return append(on, databaseSwitches(g)...)
}
