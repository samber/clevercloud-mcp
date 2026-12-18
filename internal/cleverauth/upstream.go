// Package cleverauth is the Clever Cloud sign-in of the shared authorization
// server (internal/mcpauth). Start sends the browser to the Clever Cloud
// console with an OAuth 1.0a request token; Finish exchanges the approved
// token, stores the user and their encrypted access token, and shows the
// selection page where the user chooses what this connection may reach.
// HandleSelection stores that choice as the connection's grant and lets
// mcpauth issue the authorization code.
package cleverauth

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/crypto"
	"github.com/samber/clevercloud-mcp/internal/mcpauth"
	"github.com/samber/clevercloud-mcp/internal/obs"
	"github.com/samber/clevercloud-mcp/internal/store"
)

const (
	// paramToken, paramVerifier and paramState are the callback's query parameters:
	// the first two come from the console, the third is ours (see callbackWithState).
	paramToken    = "oauth_token" //nolint:gosec // G101: a query parameter name, not a credential.
	paramVerifier = "oauth_verifier"
	paramState    = "state"

	// defaultSelectURL is where the selection form posts when Config names none.
	defaultSelectURL = "/oauth/clever/select"

	// pageError and pageSelect are the adapter's pages in the shared layout.
	pageError  = "clever_error.html"
	pageSelect = "select.html"
	// templatesDir holds the adapter's pages, one *.html file each.
	templatesDir = "templates"

	// RevokeTimeout bounds each revoke of a Clever Cloud token that a sign-in
	// replaces or abandons: the browser waits for it before its page shows. It
	// must not exceed the stop's reserve (cmd/clevercloud-mcp shutdownReserve,
	// 5 s, pinned by a test there): a revoke running at the drain deadline then
	// ends before the process does.
	RevokeTimeout = 5 * time.Second

	// parkedVersion and stepVersion version the app data of the two steps, so a
	// sign-in parked by an older binary is refused instead of misread.
	parkedVersion = 1
	stepVersion   = 1

	// parkedAAD and sessionAAD bind a sealed value to its purpose, and aadSep
	// separates them from the pending sign-in id the value belongs to: a blob
	// sealed for one sign-in, or for the other purpose, never opens elsewhere.
	parkedAAD  = "cleverauth/request-token-secret/v1"
	sessionAAD = "cleverauth/selection-session/v1"
	aadSep     = "\x00"

	// signInLifetime is how long an app step lives: mcpauth's pending sign-ins
	// last 10 minutes from the authorization request (internal/mcpauth/README.md,
	// "app step"), and mcpauth exports no constant for it. The selection page's
	// session expires after the same time, counted from the page, so it cannot
	// outlive the sign-in it belongs to by more than the time the user took to
	// reach the page.
	signInLifetime = 10 * time.Minute
	// maxRerenders bounds how often one page may be shown again after a refused
	// selection: each costs up to 2*maxOrgsListed+1 Clever Cloud calls on the
	// user's token. Five lets a user fix a few mistakes.
	maxRerenders = 5
	// bindingCookieName is the cookie mcpauth binds an MCP sign-in to its browser
	// with (mcpauth/pending.go, csrfCookieName). The callback arrives in that
	// browser, so Finish reads it, and the selection POST must present it again.
	bindingCookieName = "mcpauth_csrf"
	// bindingLabel is the HKDF label of the key that digests the binding cookie.
	bindingLabel = "cleverauth/binding"

	// Log attribute keys.
	logKeyError  = "error"
	logKeyKind   = "kind"
	logKeyUserID = "user_id"
)

// RequiredRights are the OAuth 1.0a rights the consumer registered in the Clever
// Cloud console must hold, no more and no less: the flow cannot choose them, the
// console's registration does. They are the minimum of the tool set: credits,
// invoices and consumption are read-only; no members, SSH keys, password or
// organisation management. The documentation
// lists them for the operator and the live check at deployment verifies them.
var RequiredRights = []string{
	"access_personal_information",
	"access_organisations",
	"manage_organisations_applications",
	"manage_organisations_services",
	// Read-only billing rights: credits, invoices and consumption statistics.
	"access_organisations_credit_count",
	"access_organisations_bills",
	"access_organisations_consumption_statistics",
}

//go:embed templates/*.html
var templatesFS embed.FS

// selectScript is the selection page's inline script (ticking a box selects
// "Only these", disabled choices follow the access level and the organisations).
// It is fixed code shipped with the binary, never built from request data.
//
//go:embed select.js
var selectScript string

// PageTemplates returns the adapter's pages for mcpauth.Config.PageTemplates.
func PageTemplates() fs.FS {
	sub, err := fs.Sub(templatesFS, templatesDir)
	if err != nil {
		// The directory is embedded at build time; an error is a build defect.
		panic(fmt.Sprintf("cleverauth: templates: %v", err))
	}

	return sub
}

// Pages renders the adapter's pages in the shared layout; *mcpauth.Server
// implements it.
type Pages interface {
	RenderPage(w http.ResponseWriter, r *http.Request, status int, name string, data any)
	RenderPageWithScript(w http.ResponseWriter, r *http.Request, status int, name string, data any, script string)
}

// Resumer ends an app step: *mcpauth.Server implements it. A fake stands in for
// it in tests that do not need a real authorization server.
type Resumer interface {
	Resume(w http.ResponseWriter, r *http.Request, pendingID string,
		finish func(ctx context.Context, appData []byte) (userID string, err error))
}

// Config wires the adapter.
type Config struct {
	// Client calls Clever Cloud with the hosted OAuth consumer.
	Client *clever.Client
	// Store keeps the users, their Clever Cloud tokens and the grants.
	Store *store.Store
	// Keyring seals the request token secret while a sign-in is parked.
	Keyring *crypto.Keyring
	// CallbackURL is the absolute URL the console sends the browser back to: the
	// public origin plus mcpauth's callback path. https, or http on a loopback host.
	CallbackURL string
	// SelectURL is where the selection form posts, absolute or a path; empty
	// selects /oauth/clever/select.
	SelectURL string
	// Resumer ends the sign-in once the selection is stored. It may be left nil
	// and set with UseResumer, because the server that implements it is built
	// with the adapter.
	Resumer Resumer
	// Limiter charges the selection form's account read to the user's read
	// bucket and to the global Clever Cloud budget (nullable: nil charges
	// nothing); UseLimiter may set it later.
	Limiter Limiter
	// Log receives structured logs; nil selects slog.Default.
	Log *slog.Logger
	// Now is the clock of the selection session's deadline; nil selects time.Now.
	Now func() time.Time
	// Observer counts sign-ins, selections and saved connections (nullable: nil
	// counts nothing).
	Observer Observer
}

// Observer receives the counted events of the sign-in, for metrics;
// *obs.Metrics implements it. Every value is one of the obs.SignIn* and
// obs.Selection* constants, or an access and mode of the grants package.
type Observer interface {
	// SignIn reports the outcome of one callback.
	SignIn(result string)
	// Selection reports the outcome of one selection page submission.
	Selection(result string)
	// GrantSaved reports one saved connection and the optional switches it turns on.
	GrantSaved(access, orgs, resources string, metrics, billing, deletions bool)
	// GrantDatabases reports the database switches a saved connection turned on
	// (grant_switches_total values), apart from GrantSaved so the two stay independent.
	GrantDatabases(switches []string)
}

// noObserver drops every event.
type noObserver struct{}

func (noObserver) SignIn(string)                                       {}
func (noObserver) Selection(string)                                    {}
func (noObserver) GrantSaved(string, string, string, bool, bool, bool) {}
func (noObserver) GrantDatabases([]string)                             {}

// Limiter is the part of *limits.Limiter the selection form needs.
type Limiter interface {
	AllowN(userID string, write bool, n int) (ok bool, retryAfter time.Duration)
	AllowGlobalN(n int) (ok bool, retryAfter time.Duration)
}

// Upstream signs users in with Clever Cloud; it implements mcpauth.Upstream.
type Upstream struct {
	client      *clever.Client
	st          *store.Store
	kr          *crypto.Keyring
	callbackURL string
	selectURL   string
	log         *slog.Logger
	now         func() time.Time

	// pages renders the pages; nil writes nothing and leaves the server's
	// generic page. resumer ends the sign-in; nil makes the selection fail.
	pages   Pages
	resumer Resumer
	// limiter charges the selection form's account read (nullable: nil
	// charges nothing).
	limiter  Limiter
	observer Observer
}

var _ mcpauth.Upstream = (*Upstream)(nil)

// ValidateCallbackURL checks that raw is an absolute https URL, or an http URL
// on a loopback host, without credentials or fragment.
func ValidateCallbackURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("cleverauth: callback URL is not a valid URL")
	}

	loopback := isLoopback(u.Hostname())

	switch {
	case u.Host == "" || u.Hostname() == "":
		return errors.New("cleverauth: callback URL must be absolute")
	case u.Scheme != "https" && (u.Scheme != "http" || !loopback):
		return errors.New("cleverauth: callback URL must be https, or http on a loopback host")
	case u.User != nil || u.Fragment != "":
		return errors.New("cleverauth: callback URL must carry no credentials or fragment")
	}

	return nil
}

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// New returns the Clever Cloud sign-in. It panics on a callback URL that
// ValidateCallbackURL refuses: that is a deployment defect, found at start-up
// rather than at the first sign-in. Call UsePages and UseResumer once the
// server exists, before serving.
func New(cfg Config) *Upstream {
	if err := ValidateCallbackURL(cfg.CallbackURL); err != nil {
		panic(err.Error())
	}

	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	selectURL := cfg.SelectURL
	if selectURL == "" {
		selectURL = defaultSelectURL
	}

	observer := cfg.Observer
	if observer == nil {
		observer = noObserver{}
	}

	return &Upstream{
		client: cfg.Client, st: cfg.Store, kr: cfg.Keyring,
		callbackURL: cfg.CallbackURL, selectURL: selectURL, log: log, now: now, resumer: cfg.Resumer,
		limiter: cfg.Limiter, observer: observer,
	}
}

// UseLimiter sets what charges the selection form's account read. Call it
// before serving.
func (u *Upstream) UseLimiter(l Limiter) { u.limiter = l }

// UsePages sets the renderer of the adapter's pages, the server built with
// PageTemplates. Call it before serving.
func (u *Upstream) UsePages(p Pages) { u.pages = p }

// UseResumer sets what ends the sign-in after the selection. Call it before serving.
func (u *Upstream) UseResumer(r Resumer) { u.resumer = r }

// page is a refusal shown in the user's browser; Title and Message are what
// clever_error.html reads. Messages never quote Clever Cloud. Message is
// template.HTML so a page can bold a word with <strong>: every message is a
// constant written here, never built from request or Clever Cloud data.
type page struct {
	status  int
	Title   string
	Message template.HTML
	// RetryURL, when set, adds a button that replays the client's authorization
	// request, so the user lands on Clever Cloud's authorization page again.
	RetryURL string
	// RetryLabel is the button's text; read only when RetryURL is set.
	RetryLabel string
}

const restart = "Start again from your assistant."

// retryLabel names the button of a refusal the user can fix by authorizing again.
const retryLabel = "Authorize on Clever Cloud again"

var (
	pageNotCompleted = &page{
		status: http.StatusBadRequest, Title: "Sign-in not completed",
		Message: "Clever Cloud did not confirm this sign-in. " + restart,
	}
	pageDenied = &page{
		status: http.StatusForbidden, Title: "Access not authorized",
		Message: "The connection was not authorized on Clever Cloud, so nothing was connected. " + restart,
	}
	pageCleverFailed = &page{
		status: http.StatusBadGateway, Title: "Clever Cloud sign-in failed",
		Message: "Clever Cloud did not complete the sign-in. " + restart,
	}
	// pageMissingRights is a template: missingRightsPage copies it and sets the
	// retry URL of the sign-in it refuses.
	pageMissingRights = &page{
		status: http.StatusForbidden, Title: "Permissions missing on Clever Cloud",
		Message: "Clever Cloud did not grant all required permissions: " +
			"<strong>read your profile</strong>, <strong>read your organisations</strong>, " +
			"<strong>manage their applications and add-ons</strong>. Nothing was connected. " +
			"Authorize again and accept them all. If it keeps failing, the server operator must add them to its Clever Cloud consumer.",
		RetryLabel: retryLabel,
	}
	pageInternal = &page{
		status: http.StatusInternalServerError, Title: "Something went wrong",
		Message: "The server could not complete the sign-in. " + restart,
	}
	pageAccessEnded = &page{
		status: http.StatusBadRequest, Title: "Clever Cloud access ended",
		Message: "The authorization given to this server on Clever Cloud is no longer valid. " + restart,
	}
	pageSessionRefused = &page{
		status: http.StatusBadRequest, Title: "Sign-in expired",
		Message: "This selection form expired, was used too often, or was not opened in this browser. " + restart,
	}
	pageInvalidSelection = &page{
		status: http.StatusBadRequest, Title: "Invalid selection",
		Message: "The selection could not be read. Go back and choose again, or " + restart,
	}
	pageRateLimited = &page{
		status: http.StatusTooManyRequests, Title: "Too many requests",
		Message: "Clever Cloud is asked too often right now. Wait a minute, then submit the selection again.",
	}
	pageTooLarge = &page{
		status: http.StatusRequestEntityTooLarge, Title: "Request too large",
		Message: "The selection form is larger than this server accepts. " + restart,
	}
)

// errRefused ends a sign-in the adapter refused; its page says why.
var errRefused = errors.New("cleverauth: sign-in refused")

// parked is what Start keeps in the pending sign-in for Finish. The request
// token is public (it travels in the console URL); its secret is sealed.
type parked struct {
	Version  int    `json:"v"`
	Token    string `json:"token"`
	SecretCT []byte `json:"secret_ct"`
}

// aad binds a sealed value to its purpose and to one pending sign-in.
func aad(purpose, pendingID string) []byte { return []byte(purpose + aadSep + pendingID) }

// callbackWithState is the callback URL the console redirects to. OAuth 1.0a
// carries no state, so the sign-in id rides in the callback's own query: mcpauth
// finds the pending sign-in by it.
func (u *Upstream) callbackWithState(pendingID string) (string, error) {
	cb, err := url.Parse(u.callbackURL)
	if err != nil {
		return "", fmt.Errorf("cleverauth: callback URL: %w", err)
	}

	q := cb.Query()
	q.Set(paramState, pendingID)
	cb.RawQuery = q.Encode()

	return cb.String(), nil
}

// Start implements mcpauth.Upstream: it asks Clever Cloud for a request token,
// parks it with its sealed secret, and sends the browser to the console.
func (u *Upstream) Start(w http.ResponseWriter, r *http.Request, p *mcpauth.Pending) error {
	callback, err := u.callbackWithState(p.ID)
	if err != nil {
		return err
	}

	cred, authorizeURL, err := u.client.RequestToken(r.Context(), callback)
	if err != nil {
		return fmt.Errorf("cleverauth: request token: %w", err)
	}

	secretCT, err := u.kr.Encrypt([]byte(cred.Secret), aad(parkedAAD, p.ID))
	if err != nil {
		return fmt.Errorf("cleverauth: seal request token secret: %w", err)
	}

	data, err := json.Marshal(parked{Version: parkedVersion, Token: cred.Token, SecretCT: secretCT})
	if err != nil {
		return fmt.Errorf("cleverauth: encode sign-in: %w", err)
	}

	p.SetAppData(data)
	http.Redirect(w, r, authorizeURL, http.StatusSeeOther)

	return nil
}

// openParked opens the request token and secret Start parked for the sign-in
// pendingID; a blob parked for another sign-in does not open.
func (u *Upstream) openParked(pendingID string, data []byte) (clever.Credentials, error) {
	var pk parked
	if err := json.Unmarshal(data, &pk); err != nil {
		return clever.Credentials{}, errors.New("cleverauth: parked sign-in is not readable")
	}

	if pk.Version != parkedVersion || pk.Token == "" {
		return clever.Credentials{}, errors.New("cleverauth: parked sign-in has an unknown version")
	}

	secret, err := u.kr.Decrypt(pk.SecretCT, aad(parkedAAD, pendingID))
	if err != nil {
		return clever.Credentials{}, fmt.Errorf("cleverauth: open request token secret: %w", err)
	}

	return clever.Credentials{Token: pk.Token, Secret: string(secret)}, nil
}

// step is all an app step keeps in the pending sign-in: who signed in and for
// which MCP client. Everything else is read again when the form comes back.
type step struct {
	Version  int    `json:"v"`
	UserID   string `json:"user_id"`
	ClientID string `json:"client_id"`
}

// Finish implements mcpauth.Upstream: it ends the console's sign-in, stores the
// user and their Clever Cloud token, and shows the selection page as an app
// step. A refused sign-in stores nothing; one that fails after the access-token
// exchange also revokes the token the exchange created.
func (u *Upstream) Finish(w http.ResponseWriter, r *http.Request, p *mcpauth.Pending) (mcpauth.FinishResult, error) {
	ctx := r.Context()
	q := r.URL.Query()

	// The callback's state is the id Start parked the request token under; the
	// pending sign-in's own id has been renewed since.
	requestCred, err := u.openParked(q.Get(paramState), p.AppData())
	if err != nil {
		u.log.WarnContext(ctx, "cleverauth: parked sign-in unusable", slog.String(logKeyKind, p.Kind))
		u.log.DebugContext(ctx, "cleverauth: parked sign-in unusable detail", slog.Any(logKeyError, err))

		return u.refuse(w, r, pageNotCompleted)
	}

	if p.Kind != mcpauth.KindMCP || p.ClientID() == "" {
		u.log.WarnContext(ctx, "cleverauth: sign-in has no MCP client", slog.String(logKeyKind, p.Kind))
		return u.refuse(w, r, pageNotCompleted)
	}

	// The callback comes back in the browser that started the sign-in, so it carries the binding cookie.
	binding, err := r.Cookie(bindingCookieName)
	if err != nil || binding.Value == "" {
		u.log.WarnContext(ctx, "cleverauth: callback without the sign-in's browser binding")
		return u.refuse(w, r, pageNotCompleted)
	}

	if subtle.ConstantTimeCompare([]byte(q.Get(paramToken)), []byte(requestCred.Token)) != 1 {
		u.log.WarnContext(ctx, "cleverauth: callback names another request token")
		return u.refuse(w, r, pageNotCompleted)
	}

	verifier := q.Get(paramVerifier)
	if verifier == "" {
		u.log.InfoContext(ctx, "cleverauth: authorization denied or without verifier")
		return u.refuse(w, r, pageDenied)
	}

	access, err := u.client.AccessToken(ctx, requestCred, verifier)
	if err != nil {
		u.log.WarnContext(ctx, "cleverauth: access token exchange failed", clever.ErrorAttr(err))
		return u.refuse(w, r, pageCleverFailed)
	}

	view, pg := u.signedIn(ctx, access, p, binding.Value)
	if pg != nil {
		u.revokeToken(ctx, access, access.Token, "a failed sign-in's token")
		return u.refuse(w, r, pg)
	}

	u.observer.SignIn(obs.SignInOK)
	u.render(w, r, http.StatusOK, pageSelect, view)

	return mcpauth.FinishResult{AppStep: true}, nil
}

// signedIn runs what follows the access-token exchange: the user, the account
// read for the selection page, the token swap, and the parked step. It returns
// the page's data, or the refusal page of the step that failed, logged. The
// account is read first, so nothing is stored for a user the page cannot serve.
func (u *Upstream) signedIn(ctx context.Context, access clever.Credentials, p *mcpauth.Pending, binding string) (selectView, *page) {
	self, err := u.client.Self(ctx, access)
	if err != nil {
		u.log.WarnContext(ctx, "cleverauth: self lookup failed", clever.ErrorAttr(err))
		return selectView{}, u.cleverFailurePage(ctx, err, p)
	}

	// The first read follows a token exchange the user just completed: it is not
	// replayable, so it is not charged.
	acc, err := u.readAccount(ctx, access, self.ID, nil)
	if err != nil {
		u.log.WarnContext(ctx, "cleverauth: account read failed", clever.ErrorAttr(err))
		return selectView{}, u.cleverFailurePage(ctx, err, p)
	}

	user, err := u.st.UpsertUser(ctx, self.ID)
	if err != nil {
		u.log.ErrorContext(ctx, "cleverauth: upsert user", slog.Any(logKeyError, err))
		return selectView{}, pageInternal
	}

	// The step and the page are built before the token is stored: a failure
	// after the save would revoke a token the user's other connections now use.
	data, err := json.Marshal(step{Version: stepVersion, UserID: user.ID, ClientID: p.ClientID()})
	if err != nil {
		u.log.ErrorContext(ctx, "cleverauth: encode step", slog.Any(logKeyError, err))
		return selectView{}, pageInternal
	}

	view, err := u.newSelectView(p.ID, session{
		Version: stepVersion, UserID: user.ID, CleverID: self.ID,
		Deadline: u.now().Add(signInLifetime).Unix(), Binding: u.bindingDigest(p.ID, binding),
	}, acc)
	if err != nil {
		u.log.ErrorContext(ctx, "cleverauth: build selection page", slog.Any(logKeyError, err))
		return selectView{}, pageInternal
	}

	// A new sign-in always replaces the stored token: one per user, shared by
	// their connections. The swap returns the token it replaced in the same
	// transaction, so of two concurrent sign-ins each revokes a different one
	// and no token is left live at Clever Cloud and stored nowhere.
	previous, prevErr, err := u.st.SwapCleverToken(ctx, user.ID, store.CleverToken{Token: access.Token, Secret: access.Secret})
	if err != nil {
		u.log.ErrorContext(ctx, "cleverauth: save clever token", slog.String(logKeyUserID, user.ID), slog.Any(logKeyError, err))
		return selectView{}, pageInternal
	}

	if prevErr != nil {
		// A token that cannot be read (a lost key, say) must not lock the user out:
		// the new one replaced the row, and the old one is left to expire.
		u.log.WarnContext(ctx, "cleverauth: previous token unreadable", slog.String(logKeyUserID, user.ID), slog.Any(logKeyError, prevErr))
	}

	if previous.Token != "" && previous.Token != access.Token {
		// Signed by the replaced token itself: Clever Cloud lets a token that is
		// not almighty revoke only itself, so the new token would get a 403.
		u.revokeToken(ctx, clever.Credentials{Token: previous.Token, Secret: previous.Secret}, previous.Token, "the replaced token")
	}

	p.SetAppData(data)

	return view, nil
}

// cleverFailurePage picks the page for a Clever Cloud call that failed right
// after the token exchange. A 403 means the token lacks a right: the page says
// so and offers to authorize again. Any other failure keeps the generic page.
func (u *Upstream) cleverFailurePage(ctx context.Context, err error, p *mcpauth.Pending) *page {
	ce, ok := errors.AsType[*clever.Error](err)
	if !ok || ce.Kind != clever.KindForbidden {
		return pageCleverFailed
	}

	// The operator reads this line: a consumer registered without every right
	// cannot be fixed by the user, whatever they accept on Clever Cloud's page.
	u.log.WarnContext(ctx, "cleverauth: token lacks a required right; check the consumer's rights in the Clever Cloud console",
		slog.Any("required_rights", RequiredRights))

	pg := *pageMissingRights
	pg.RetryURL = p.AuthorizeURL()

	return &pg
}

// revokeToken revokes target at Clever Cloud, signing as cred; cred must be
// target's own credentials, since a token that is not almighty can revoke only
// itself. It runs detached
// from the request, so a browser that leaves does not cancel it, and within
// RevokeTimeout. A failure is only logged: the user can still remove the
// application in the console.
func (u *Upstream) revokeToken(ctx context.Context, cred clever.Credentials, target, what string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RevokeTimeout)
	defer cancel()

	if err := u.client.RevokeToken(ctx, cred, target); err != nil {
		u.log.WarnContext(ctx, "cleverauth: revoke at clever cloud failed: "+what, clever.ErrorAttr(err))
		return
	}

	u.log.InfoContext(ctx, "cleverauth: revoked at clever cloud: "+what)
}

// refuse ends the sign-in with pg, when a renderer is set.
func (u *Upstream) refuse(w http.ResponseWriter, r *http.Request, pg *page) (mcpauth.FinishResult, error) {
	u.observer.SignIn(signInResult(pg))
	u.render(w, r, pg.status, pageError, pg)

	return mcpauth.FinishResult{}, fmt.Errorf("%w: %s", errRefused, pg.Title)
}

// signInResult is the sign_ins_total result of a refusal page. The missing
// rights page is a copy of its template, told apart by the retry link it carries.
func signInResult(pg *page) string {
	switch {
	case pg.RetryURL != "":
		return obs.SignInMissingRights
	case pg == pageNotCompleted:
		return obs.SignInNotCompleted
	case pg == pageDenied:
		return obs.SignInDenied
	case pg == pageCleverFailed:
		return obs.SignInCleverFailed
	default:
		return obs.SignInFailed
	}
}

// render writes a page when a renderer is set. The selection page carries its
// one fixed script, which the page CSP allows by hash; no other page has one.
func (u *Upstream) render(w http.ResponseWriter, r *http.Request, status int, name string, data any) {
	if u.pages == nil {
		return
	}

	if name == pageSelect {
		u.pages.RenderPageWithScript(w, r, status, name, data, selectScript)

		return
	}

	u.pages.RenderPage(w, r, status, name, data)
}
