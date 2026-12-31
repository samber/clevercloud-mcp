package clevertest

import (
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/samber/clevercloud-mcp/internal/clever"
)

const (
	// clockSkew is how far a request's timestamp may be from the fake's clock:
	// the window a real OAuth 1.0a server uses against replays of old requests.
	clockSkew = 5 * time.Minute

	// oauthScheme starts the Authorization header value.
	oauthScheme = "OAuth"

	paramConsumerKey = "oauth_consumer_key"
	paramToken       = "oauth_token" //nolint:gosec // G101: a parameter name, not a credential.
	paramMethod      = "oauth_signature_method"
	paramTimestamp   = "oauth_timestamp"
	paramNonce       = "oauth_nonce"
	paramSignature   = "oauth_signature"
	paramVerifier    = "oauth_verifier"
	paramCallback    = "oauth_callback"

	// signatureMethod is the only method clever.Sign produces.
	signatureMethod = "HMAC-SHA1"
	formMediaType   = "application/x-www-form-urlencoded"

	opRequestToken = "oauth_request_token" //nolint:gosec // G101: an operation name, not a credential.
	opAccessToken  = "oauth_access_token"  //nolint:gosec // G101: an operation name, not a credential.

	// tokenBytes gives 128 random bits per token, secret and verifier.
	tokenBytes = 16
	// tokenValidity is how long a minted access token is said to live.
	tokenValidity = 365 * 24 * time.Hour
)

var errMalformedAuthorization = errors.New("malformed Authorization header")

type tokenKind int

const (
	kindRequest tokenKind = iota
	kindAccess
)

// tokenState is a request or access token the fake issued.
type tokenState struct {
	secret string
	kind   tokenKind
	user   string

	// Request tokens only.
	callback   string
	verifier   string
	authorized bool
}

// authResult is the outcome of verifying a request's signature.
type authResult struct {
	ok     bool
	userID string
	token  string
	// params are the oauth_* parameters from the header.
	params url.Values
}

// parseAuthorization decodes `OAuth name="value", ...` into its parameters.
func parseAuthorization(header string) (url.Values, error) {
	scheme, rest, found := strings.Cut(strings.TrimSpace(header), " ")
	if !found || !strings.EqualFold(scheme, oauthScheme) {
		return nil, errMalformedAuthorization
	}

	params := url.Values{}

	for part := range strings.SplitSeq(rest, ",") {
		name, quoted, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || name == "" || len(quoted) < 2 || quoted[0] != '"' || quoted[len(quoted)-1] != '"' {
			return nil, errMalformedAuthorization
		}

		// RFC 5849 percent-encoding has no "+" for space, so PathUnescape fits.
		decodedName, err := url.PathUnescape(name)
		if err != nil {
			return nil, errMalformedAuthorization
		}

		value, err := url.PathUnescape(quoted[1 : len(quoted)-1])
		if err != nil {
			return nil, errMalformedAuthorization
		}

		params.Add(decodedName, value)
	}

	return params, nil
}

// requestURL rebuilds the URL the client signed. On a server r.URL has no scheme
// or host, so they come from the connection (plain http under httptest) and Host.
func requestURL(r *http.Request) *url.URL {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}

	return &url.URL{Scheme: scheme, Host: r.Host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
}

// formParams returns the body parameters when the body is form-encoded, which is
// when RFC 5849 section 3.4.1.3.1 folds them into the signature.
func formParams(r *http.Request, body []byte) (url.Values, error) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != formMediaType || len(body) == 0 {
		return nil, nil //nolint:nilerr // a missing or odd content type just means the body is not signed.
	}

	return url.ParseQuery(string(body))
}

// headerValid checks the protocol parameters of a parsed Authorization header:
// the fake's consumer, the one signature method, a timestamp within clockSkew and
// a nonce and signature that are present.
func headerValid(header url.Values) bool {
	if header.Get(paramConsumerKey) != consumerKey || header.Get(paramMethod) != signatureMethod {
		return false
	}

	secs, err := strconv.ParseInt(header.Get(paramTimestamp), 10, 64)
	if err != nil {
		return false
	}

	skew := time.Since(time.Unix(secs, 0))

	return skew <= clockSkew && skew >= -clockSkew && header.Get(paramNonce) != "" && header.Get(paramSignature) != ""
}

// signedParams are the parameters the signature covers: the header's, without
// the signature itself, plus the body's when it is form-encoded.
func signedParams(r *http.Request, body []byte, header url.Values) (url.Values, error) {
	signed := url.Values{}

	for name, values := range header {
		if name != paramSignature {
			signed[name] = values
		}
	}

	form, err := formParams(r, body)
	if err != nil {
		return nil, err
	}

	for name, values := range form {
		signed[name] = append(signed[name], values...)
	}

	return signed, nil
}

// authenticate verifies the signature of r with the algorithm of clever.Sign. It
// answers ok only for a known consumer, a timestamp within clockSkew, a token of
// the kind the operation needs, a matching signature and a nonce not seen before.
func (s *Server) authenticate(r *http.Request, body []byte, opName string) authResult {
	header, err := parseAuthorization(r.Header.Get("Authorization"))
	if err != nil || !headerValid(header) {
		return authResult{}
	}

	token := header.Get(paramToken)

	s.mu.Lock()
	state, known := s.tokens[token]
	s.mu.Unlock()

	if !tokenFits(opName, token, state, known) {
		return authResult{}
	}

	signed, err := signedParams(r, body, header)
	if err != nil {
		return authResult{}
	}

	base, err := clever.SignatureBaseString(r.Method, requestURL(r), signed)
	if err != nil {
		return authResult{}
	}

	tokenSecret := ""
	if known {
		tokenSecret = state.secret
	}

	if !clever.SignaturesEqual(header.Get(paramSignature), clever.HMACSignature(base, consumerSecret, tokenSecret)) {
		return authResult{}
	}

	// Remember the triple only for a valid signature, so garbage cannot fill the set.
	key := token + "\x00" + header.Get(paramNonce) + "\x00" + header.Get(paramTimestamp)

	s.mu.Lock()
	_, replayed := s.nonces[key]
	s.nonces[key] = struct{}{}
	s.mu.Unlock()

	if replayed {
		return authResult{}
	}

	res := authResult{ok: true, token: token, params: header}
	if known {
		res.userID = state.user
	}

	return res
}

// tokenFits says whether the token a request names is the kind its operation
// needs: none for the request-token step, a request token for the access-token
// step, an access token for everything else.
func tokenFits(opName, token string, state *tokenState, known bool) bool {
	switch opName {
	case opRequestToken:
		return token == ""
	case opAccessToken:
		return known && state.kind == kindRequest
	default:
		return known && state.kind == kindAccess
	}
}

// mintToken stores a new token and returns it with its secret.
func (s *Server) mintToken(state tokenState) (string, string, error) {
	token, err := randomHex(tokenBytes)
	if err != nil {
		return "", "", err
	}

	secret, err := randomHex(tokenBytes)
	if err != nil {
		return "", "", err
	}

	state.secret = secret

	s.mu.Lock()
	s.tokens[token] = &state
	s.mu.Unlock()

	return token, secret, nil
}

// handleRequestToken is POST /v2/oauth/request_token.
func (c *call) handleRequestToken() {
	callback := c.auth.params.Get(paramCallback)
	if u, err := url.Parse(callback); err != nil || u.Scheme == "" || u.Host == "" {
		writeError(c.w, http.StatusBadRequest, "oauth_callback must be an absolute URL")

		return
	}

	token, secret, err := c.s.mintToken(tokenState{kind: kindRequest, callback: callback})
	if err != nil {
		writeError(c.w, http.StatusInternalServerError, "cannot mint a token")

		return
	}

	c.writeForm(url.Values{
		paramToken:                 {token},
		"oauth_token_secret":       {secret},
		"oauth_callback_confirmed": {"true"},
	})
}

// handleAuthorize is GET /v2/oauth/authorize, the console page: the fake approves
// as the configured user and sends the browser back to the registered callback.
func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get(paramToken)

	s.mu.Lock()
	state, known := s.tokens[token]
	user := s.cfg.authorizeUser

	if user == "" && len(s.userOrder) > 0 {
		user = s.userOrder[0]
	}

	_, userKnown := s.users[user]
	s.mu.Unlock()

	if !known || state.kind != kindRequest || !userKnown {
		writeError(w, http.StatusBadRequest, "unknown request token or no user to approve as")

		return
	}

	verifier, err := randomHex(tokenBytes)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot mint a verifier")

		return
	}

	s.mu.Lock()
	state.verifier, state.authorized, state.user = verifier, true, user
	callback := state.callback
	s.mu.Unlock()

	target, err := url.Parse(callback)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "bad stored callback")

		return
	}

	q := target.Query()
	q.Set(paramToken, token)
	q.Set(paramVerifier, verifier)
	target.RawQuery = q.Encode()

	http.Redirect(w, r, target.String(), http.StatusFound)
}

// handleAccessToken is POST /v2/oauth/access_token: it checks the verifier
// (single use, consumed only on success) and mints the user's access token.
func (c *call) handleAccessToken() {
	verifier := c.auth.params.Get(paramVerifier)

	c.s.mu.Lock()
	state := c.s.tokens[c.auth.token]
	valid := state != nil && state.authorized && verifier != "" && clever.SignaturesEqual(verifier, state.verifier)

	var user string

	if valid {
		user = state.user

		delete(c.s.tokens, c.auth.token)
	}

	c.s.mu.Unlock()

	if !valid {
		writeError(c.w, http.StatusUnauthorized, "invalid or already used oauth_verifier")

		return
	}

	token, secret, err := c.s.mintToken(tokenState{kind: kindAccess, user: user})
	if err != nil {
		writeError(c.w, http.StatusInternalServerError, "cannot mint a token")

		return
	}

	c.writeForm(url.Values{
		paramToken:           {token},
		"oauth_token_secret": {secret},
		"expiration_date":    {time.Now().Add(tokenValidity).UTC().Format(time.RFC3339)},
	})
}

// handleRevokeToken is DELETE /v2/self/tokens/{token}. Like Clever Cloud for a
// token that is not almighty (the fake mints none), a token can only revoke
// itself: a request signed by another token of the same user answers 403.
func (c *call) handleRevokeToken() {
	target := c.params["token"]

	c.s.mu.Lock()
	state, known := c.s.tokens[target]
	allowed := known && state.kind == kindAccess && state.user == c.userID

	if allowed && target != c.auth.token {
		c.s.mu.Unlock()
		writeError(c.w, http.StatusForbidden, "only the token itself can be revoked")

		return
	}

	if allowed {
		delete(c.s.tokens, target)

		c.s.revoked = append(c.s.revoked, target)
	}

	c.s.mu.Unlock()

	if !allowed {
		writeError(c.w, http.StatusNotFound, "no such token")

		return
	}

	writeJSON(c.w, http.StatusOK, map[string]any{"id": 1, keyType: "success", keyMessage: "token revoked"}) //nolint:goconst // a wire value of the fake answer, kept literal beside the other fields.
}

// writeForm answers with a form-encoded body, as the token steps do.
func (c *call) writeForm(v url.Values) {
	c.w.Header().Set("Content-Type", formMediaType)
	c.w.WriteHeader(http.StatusOK)

	_, _ = c.w.Write([]byte(v.Encode())) // a failed write means the client is gone.
}
