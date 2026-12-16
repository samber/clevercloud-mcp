package clever

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/samber/clevercloud-mcp/internal/clever/api"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// apiDoer lets the generated client send through Client.do. The generated code
// never owns an http.Client: it builds a request, hands it here, and this
// adapter maps it back to an Operations entry (or refuses it), so the generated
// client cannot reach a route the table does not list. Every call carries the
// grant of the user it was built for, so it crosses the same wall as a typed
// method: there is no grant-less generated client.
type apiDoer struct {
	c      *Client
	cred   Credentials
	grant  *grants.Grant
	addons *addonCache
}

var _ api.HttpRequestDoer = apiDoer{}

func (c *Client) apiDoer(cred Credentials, g *grants.Grant) api.HttpRequestDoer {
	return apiDoer{c: c, cred: cred, grant: g, addons: newAddonCache(c.now)}
}

// apiClient returns a generated client for one set of credentials and one grant.
func (c *Client) apiClient(cred Credentials, g *grants.Grant) (*api.ClientWithResponses, error) {
	cli, err := api.NewClientWithResponses(c.baseURL, api.WithHTTPClient(c.apiDoer(cred, g)))
	if err != nil {
		return nil, fmt.Errorf("build generated client: %w", err)
	}

	return cli, nil
}

// Do implements api.HttpRequestDoer.
func (d apiDoer) Do(req *http.Request) (*http.Response, error) {
	op, params, err := d.route(req)
	if err != nil {
		return nil, err
	}

	// The sign-in routes skip the grant wall, the stats token has no generated
	// code, and streams must be bounded by ReadSSE: none may go through here.
	if op.PreGrant || op.NotInSpec || op.Stream {
		return nil, &Error{Kind: KindNotAllowed}
	}

	// The account-wide list is filtered by the typed method, which the generated
	// client bypasses: only a selection of every organisation may see it as is.
	// A public catalog holds nothing to filter, so it needs no such selection
	// (the wall still wants a usable grant).
	if op.OrgParam == "" && !op.Catalog && (d.grant == nil || d.grant.OrgMode != grants.ModeAll) {
		return nil, &Error{Kind: KindNotAllowed}
	}

	resp, err := d.c.do(req.Context(), op, callArgs{
		params: params,
		query:  req.URL.Query(),
		body:   req.Body,
		cred:   d.cred,
		header: req.Header,
		grant:  d.grant,
		addons: d.addons,
	})
	if err != nil {
		return nil, err
	}

	// Generated Parse*Response functions call io.ReadAll without a limit.
	resp.Body = &cappedBody{ReadCloser: resp.Body, remaining: d.c.maxResponseBytes}

	return resp, nil
}

// route maps a request to its Operations entry and path parameters; a request
// for another host or for a route outside the table is refused.
func (d apiDoer) route(req *http.Request) (Op, map[string]string, error) {
	base, err := url.Parse(d.c.baseURL)
	if err != nil {
		return Op{}, nil, &Error{Kind: KindNotAllowed, Cause: stripURL(err)}
	}

	if req.URL.Scheme != base.Scheme || req.URL.Host != base.Host {
		return Op{}, nil, &Error{Kind: KindNotAllowed}
	}

	path, ok := strings.CutPrefix(req.URL.EscapedPath(), strings.TrimRight(base.EscapedPath(), "/"))
	if !ok {
		return Op{}, nil, &Error{Kind: KindNotAllowed}
	}

	op, params, ok := matchOp(req.Method, path)
	if !ok {
		return Op{}, nil, &Error{Kind: KindNotAllowed}
	}

	return op, params, nil
}

// cappedBody fails a read with a KindMalformed *Error once more than the allowed
// bytes were read. The generated io.ReadAll surfaces it as a read error, so memory
// stays bounded by the cap plus one read. Close closes the underlying body.
type cappedBody struct {
	io.ReadCloser
	remaining int64
}

func (b *cappedBody) Read(p []byte) (int, error) {
	// Allow one byte beyond the cap so that exceeding it is detected.
	if int64(len(p)) > b.remaining+1 {
		p = p[:b.remaining+1]
	}

	n, err := b.ReadCloser.Read(p)
	b.remaining -= int64(n)

	if b.remaining < 0 {
		return n - 1 + int(b.remaining+1), &Error{Kind: KindMalformed}
	}

	return n, err //nolint:wrapcheck // io.EOF and read errors must reach io.ReadAll unchanged.
}
