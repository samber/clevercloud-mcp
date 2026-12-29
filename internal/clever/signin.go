package clever

import (
	"context"
	"net/http"
	"net/url"
)

// The sign-in operations are methods of Client, not of a grant-bound client:
// they run before any grant exists.

const (
	// authorizePath is where the user approves a request token in the console.
	authorizePath = "/v2/oauth/authorize"

	paramOAuthCallback = "oauth_callback"
	paramVerifier      = "oauth_verifier"
	fieldToken         = "oauth_token"        //nolint:gosec // G101: a form field name, not a credential.
	fieldTokenSecret   = "oauth_token_secret" //nolint:gosec // G101: a form field name, not a credential.

	acceptForm = "application/x-www-form-urlencoded"
)

// mustOp returns the Operations entry called name. A missing name is a
// programming error that the table tests catch at once, so it panics at init.
func mustOp(name string) Op {
	for _, op := range Operations {
		if op.Name == name {
			return op
		}
	}

	panic("clever: no operation named " + name)
}

var (
	opRequestToken = mustOp("oauth_request_token")
	opAccessToken  = mustOp("oauth_access_token")
	opSelf         = mustOp("self")
	opSummary      = mustOp("summary")
	opRevokeToken  = mustOp("revoke_token")
)

// Self is the signed-in user. The email is kept only to name the user in log lines.
type Self struct {
	ID    string `json:"id"`
	Name  string `json:"name"` // empty until the user sets a display name.
	Email string `json:"email"`
}

// Resource is the id and name of an application or an add-on.
type Resource struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SummaryOrg is an organisation (or the personal space) with its resources.
type SummaryOrg struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Applications []Resource `json:"applications"`
	Addons       []Resource `json:"addons"`
}

// Summary is the account summary: the user's personal space and every organisation.
type Summary struct {
	User          SummaryOrg   `json:"user"`
	Organisations []SummaryOrg `json:"organisations"`
}

// RequestToken starts the OAuth 1.0a flow: it asks for a request token for
// callbackURL and returns it with the console URL the user must visit.
func (c *Client) RequestToken(ctx context.Context, callbackURL string) (Credentials, string, error) {
	cred, err := c.tokenExchange(ctx, opRequestToken, Credentials{}, url.Values{paramOAuthCallback: {callbackURL}})
	if err != nil {
		return Credentials{}, "", err
	}

	authorize := c.baseURL + authorizePath + "?" + fieldToken + "=" + url.QueryEscape(cred.Token)

	return cred, authorize, nil
}

// AccessToken exchanges an authorized request token and its verifier for an access token.
func (c *Client) AccessToken(ctx context.Context, requestCred Credentials, verifier string) (Credentials, error) {
	return c.tokenExchange(ctx, opAccessToken, requestCred, url.Values{paramVerifier: {verifier}})
}

// tokenExchange runs one of the two token steps and parses the form-encoded answer.
func (c *Client) tokenExchange(ctx context.Context, op Op, cred Credentials, extra url.Values) (Credentials, error) {
	resp, err := c.do(ctx, op, callArgs{cred: cred, extra: extra, accept: acceptForm})
	if err != nil {
		return Credentials{}, err
	}

	data, err := c.readBody(resp)
	if err != nil {
		return Credentials{}, err
	}

	form, err := url.ParseQuery(string(data))
	if err != nil || form.Get(fieldToken) == "" || form.Get(fieldTokenSecret) == "" {
		// The parse error would quote the body, which holds a secret.
		return Credentials{}, &Error{Kind: KindMalformed, Status: resp.StatusCode}
	}

	return Credentials{Token: form.Get(fieldToken), Secret: form.Get(fieldTokenSecret)}, nil
}

// Self returns the user the token belongs to.
func (c *Client) Self(ctx context.Context, cred Credentials) (Self, error) {
	var s Self

	err := c.getJSON(ctx, opSelf, cred, &s)

	return s, err
}

// Summary returns the user's organisations with the id and name of their
// applications and add-ons.
func (c *Client) Summary(ctx context.Context, cred Credentials) (Summary, error) {
	var s Summary

	err := c.getJSON(ctx, opSummary, cred, &s)

	return s, err
}

// RevokeToken deletes one of the user's access tokens at Clever Cloud.
func (c *Client) RevokeToken(ctx context.Context, cred Credentials, token string) error {
	resp, err := c.do(ctx, opRevokeToken, callArgs{cred: cred, params: map[string]string{paramToken: token}})
	if err != nil {
		return err
	}

	// The answer is a message; only the status matters. Read it capped so the connection is reusable.
	_, err = c.readBody(resp)

	return err
}

func (c *Client) getJSON(ctx context.Context, op Op, cred Credentials, v any) error {
	resp, err := c.do(ctx, op, callArgs{cred: cred, header: http.Header{}}) //nolint:bodyclose // decodeJSON reads and closes the body.
	if err != nil {
		return err
	}

	return c.decodeJSON(resp, v)
}
