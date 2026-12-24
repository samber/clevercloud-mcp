package cellar

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// MethodGet is the method of a presigned download link.
	MethodGet = http.MethodGet
	// MethodPut is the method of a presigned upload link.
	MethodPut = http.MethodPut

	// requestTimeout bounds one attempt: Cellar answers a list or a head in well
	// under a second, and an assistant waits on the call.
	requestTimeout = 20 * time.Second
	// maxResponseBytes caps a decoded answer: a listing of 1000 keys is about
	// 0.5 MiB, and a hostile or buggy endpoint must not exhaust memory.
	maxResponseBytes = 4 << 20
	// maxRetries bounds the retries of an idempotent request after a 5xx or a 429.
	maxRetries = 2
	// maxRetryAfterWait is the longest Retry-After waited for; a longer one is
	// returned to the caller (KindRateLimited with RetryAfter).
	maxRetryAfterWait = 10 * time.Second
	// retryBase is the first backoff after a 5xx; each retry doubles it and adds
	// up to the same amount of jitter.
	retryBase = 200 * time.Millisecond
	// MaxPresignExpiry is S3's longest link lifetime, seven days.
	MaxPresignExpiry = 7 * 24 * time.Hour

	// MaxListLimit is S3's cap on keys per ListObjectsV2 page.
	MaxListLimit = 1000
	// MaxBuckets caps the buckets read from a ListBuckets answer.
	MaxBuckets = 1000
	// maxMetadata and maxMetadataValueBytes bound the user metadata of one object read.
	maxMetadata           = 20
	maxMetadataValueBytes = 256

	defaultUserAgent = "clevercloud-mcp"
	headerRetryAfter = "Retry-After"
	metaHeaderPrefix = "X-Amz-Meta-"
)

// Config configures a Client.
type Config struct {
	// HTTP is the transport; nil uses a default client. Its redirect policy and
	// Timeout are overridden: redirects are never followed (a signed request must
	// reach only the host that was checked) and timeouts apply per attempt.
	HTTP *http.Client
	// UserAgent is the User-Agent of every request, "program/version"; empty uses
	// the program name alone.
	UserAgent string
	// Now is the clock of signatures; nil uses time.Now.
	Now func() time.Time
	// Observer counts requests and signed links; nil drops them.
	Observer Observer
	// Endpoint replaces "https://<host>" as the base URL of every request, and
	// switches the host check off. Only tests set it, to reach a fake server.
	Endpoint string

	// Sleep waits between retries; nil uses a context-aware timer. Tests set it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Client sends requests to Cellar with credentials passed per call. It holds no
// credential, is safe for concurrent use, and has no cache.
type Client struct {
	http      *http.Client
	userAgent string
	now       func() time.Time
	observer  Observer
	endpoint  string
	sleep     func(ctx context.Context, d time.Duration) error
}

// New builds a Client.
func New(cfg Config) *Client {
	c := &Client{
		userAgent: cfg.UserAgent,
		now:       cfg.Now,
		observer:  cfg.Observer,
		endpoint:  strings.TrimSuffix(cfg.Endpoint, "/"),
		sleep:     cfg.Sleep,
	}

	base := cfg.HTTP
	if base == nil {
		base = &http.Client{}
	}

	clone := *base
	clone.Timeout = 0
	clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.http = &clone

	if c.userAgent == "" {
		c.userAgent = defaultUserAgent
	}

	if c.now == nil {
		c.now = time.Now
	}

	if c.observer == nil {
		c.observer = noObserver{}
	}

	if c.sleep == nil {
		c.sleep = sleepContext
	}

	return c
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("cellar: wait: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

func asError(err error) (*Error, bool) { return errors.AsType[*Error](err) }

// base returns the scheme and host requests for creds go to, after the host check.
func (c *Client) base(creds Credentials) (scheme, host string, err error) {
	if c.endpoint != "" {
		u, perr := url.Parse(c.endpoint)
		if perr != nil || u.Host == "" {
			return "", "", invalid(ErrHostNotAllowed)
		}

		return u.Scheme, u.Host, nil
	}

	if herr := validHost(creds.Host); herr != nil {
		return "", "", invalid(herr)
	}

	return "https", creds.Host, nil
}

// objectPath returns the decoded and the encoded path of a bucket, or of one of its keys.
func objectPath(bucket, key string) (decoded, encoded string) {
	decoded = "/" + bucket
	if key != "" {
		decoded += "/" + key
	}

	return decoded, uriEncode(decoded, false)
}

// Bucket is one bucket of a listing.
type Bucket struct {
	Name    string
	Created time.Time
}

// ListBuckets returns the buckets of the add-on's key, at most MaxBuckets.
func (c *Client) ListBuckets(ctx context.Context, creds Credentials) (buckets []Bucket, truncated bool, err error) {
	defer func() { c.observer.Request(OpListBuckets, resultOf(err)) }()

	body, _, err := c.do(ctx, creds, http.MethodGet, "", "", nil)
	if err != nil {
		return nil, false, err
	}

	var doc struct {
		Buckets []struct {
			Name    string `xml:"Name"`
			Created string `xml:"CreationDate"`
		} `xml:"Buckets>Bucket"`
	}

	if err := xml.Unmarshal(body, &doc); err != nil {
		return nil, false, &Error{Kind: KindMalformed, Cause: err}
	}

	for _, b := range doc.Buckets {
		if len(buckets) == MaxBuckets {
			return buckets, true, nil
		}

		created, _ := time.Parse(time.RFC3339, b.Created)
		buckets = append(buckets, Bucket{Name: b.Name, Created: created})
	}

	return buckets, false, nil
}

// ListOptions narrows a listing of objects.
type ListOptions struct {
	// Prefix keeps the keys that start with it.
	Prefix string
	// Delimiter groups keys that share the text between the prefix and its first
	// occurrence into one common prefix, which gives a folder-like view with "/".
	Delimiter string
	// Limit is the page size, 1 to MaxListLimit; 0 means MaxListLimit.
	Limit int
	// Token continues a previous listing; it is NextToken of that page.
	Token string
}

// Object is one object of a listing.
type Object struct {
	Key          string
	Size         int64
	ETag         string
	LastModified time.Time
	StorageClass string
}

// ListPage is one page of a listing.
type ListPage struct {
	Objects []Object
	// Prefixes are the common prefixes, when a delimiter was given.
	Prefixes []string
	// NextToken continues the listing; empty on the last page.
	NextToken string
}

// ListObjects returns one page of the objects of a bucket (ListObjectsV2).
func (c *Client) ListObjects(ctx context.Context, creds Credentials, bucket string, opt ListOptions) (page ListPage, err error) {
	defer func() { c.observer.Request(OpListObjects, resultOf(err)) }()

	if !ValidBucket(bucket) {
		return ListPage{}, invalid(errBucket)
	}

	if !ValidPrefix(opt.Prefix) || !ValidPrefix(opt.Delimiter) {
		return ListPage{}, invalid(errPrefix)
	}

	if !validToken(opt.Token) {
		return ListPage{}, invalid(errToken)
	}

	limit := opt.Limit
	if limit <= 0 || limit > MaxListLimit {
		limit = MaxListLimit
	}

	q := url.Values{"list-type": {"2"}, "max-keys": {strconv.Itoa(limit)}}
	setIf(q, "prefix", opt.Prefix)
	setIf(q, "delimiter", opt.Delimiter)
	setIf(q, "continuation-token", opt.Token)

	body, _, err := c.do(ctx, creds, http.MethodGet, bucket, "", q)
	if err != nil {
		return ListPage{}, err
	}

	var doc struct {
		Contents []struct {
			Key          string `xml:"Key"`
			Size         int64  `xml:"Size"`
			ETag         string `xml:"ETag"`
			LastModified string `xml:"LastModified"`
			StorageClass string `xml:"StorageClass"`
		} `xml:"Contents"`
		CommonPrefixes []struct {
			Prefix string `xml:"Prefix"`
		} `xml:"CommonPrefixes"`
		Truncated bool   `xml:"IsTruncated"`
		NextToken string `xml:"NextContinuationToken"`
	}

	if err := xml.Unmarshal(body, &doc); err != nil {
		return ListPage{}, &Error{Kind: KindMalformed, Cause: err}
	}

	for _, o := range doc.Contents {
		modified, _ := time.Parse(time.RFC3339, o.LastModified)
		page.Objects = append(page.Objects, Object{
			Key: o.Key, Size: o.Size, ETag: strings.Trim(o.ETag, `"`), LastModified: modified, StorageClass: o.StorageClass,
		})
	}

	for _, p := range doc.CommonPrefixes {
		page.Prefixes = append(page.Prefixes, p.Prefix)
	}

	if doc.Truncated {
		page.NextToken = doc.NextToken
	}

	return page, nil
}

func setIf(q url.Values, k, v string) {
	if v != "" {
		q.Set(k, v)
	}
}

// ObjectInfo is what HeadObject learns about an object.
type ObjectInfo struct {
	Size         int64
	ContentType  string
	ETag         string
	LastModified time.Time
	StorageClass string
	// Metadata is the user metadata (x-amz-meta-*), lower-case names, bounded.
	Metadata map[string]string
}

// HeadObject returns the metadata of one object.
func (c *Client) HeadObject(ctx context.Context, creds Credentials, bucket, key string) (info ObjectInfo, err error) {
	defer func() { c.observer.Request(OpHeadObject, resultOf(err)) }()

	if err := checkObject(bucket, key); err != nil {
		return ObjectInfo{}, err
	}

	_, h, err := c.do(ctx, creds, http.MethodHead, bucket, key, nil)
	if err != nil {
		return ObjectInfo{}, err
	}

	size, _ := strconv.ParseInt(h.Get("Content-Length"), 10, 64)
	modified, _ := http.ParseTime(h.Get("Last-Modified"))

	info = ObjectInfo{
		Size: size, ContentType: h.Get("Content-Type"), ETag: strings.Trim(h.Get("ETag"), `"`),
		LastModified: modified, StorageClass: h.Get("X-Amz-Storage-Class"), Metadata: map[string]string{},
	}

	for name, values := range h {
		meta, ok := strings.CutPrefix(name, metaHeaderPrefix)
		if !ok || len(values) == 0 || len(info.Metadata) >= maxMetadata {
			continue
		}

		info.Metadata[strings.ToLower(meta)] = boundString(values[0], maxMetadataValueBytes)
	}

	return info, nil
}

// boundString cuts s to at most n bytes on a rune boundary.
func boundString(s string, n int) string {
	if len(s) <= n {
		return s
	}

	for n > 0 && !isRuneStart(s[n]) {
		n--
	}

	return s[:n]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// DeleteObject deletes one object. Deleting a key that does not exist succeeds, as in S3.
func (c *Client) DeleteObject(ctx context.Context, creds Credentials, bucket, key string) (err error) {
	defer func() { c.observer.Request(OpDeleteObj, resultOf(err)) }()

	if err := checkObject(bucket, key); err != nil {
		return err
	}

	_, _, err = c.do(ctx, creds, http.MethodDelete, bucket, key, nil)

	return err
}

// CreateBucket creates a bucket and reports whether it is new: false means the
// key already owned a bucket of that name, which is not an error. A name held by
// another account is KindConflict.
//
// The request is a PUT, so a 5xx or a lost answer is never retried: the bucket
// may exist, and the caller sees that on the next CreateBucket (false) or in a
// listing. A 429 or SlowDown, which mean it was not processed, is retried.
func (c *Client) CreateBucket(ctx context.Context, creds Credentials, bucket string) (created bool, err error) {
	defer func() { c.observer.Request(OpCreateBkt, resultOf(err)) }()

	if !ValidBucket(bucket) {
		return false, invalid(errBucket)
	}

	if _, _, err = c.do(ctx, creds, http.MethodPut, bucket, "", nil); err != nil {
		if ce, ok := asError(err); ok && ce.Status == http.StatusConflict && ce.Code == codeBucketOwned {
			return false, nil
		}

		return false, err
	}

	return true, nil
}

func checkObject(bucket, key string) error {
	if !ValidBucket(bucket) {
		return invalid(errBucket)
	}

	if !ValidKey(key) {
		return invalid(errKey)
	}

	return nil
}

// PresignInput describes a link to sign.
type PresignInput struct {
	// Method is MethodGet or MethodPut.
	Method string
	Bucket string
	Key    string
	// Expires is how long the link works, 1 second to MaxPresignExpiry.
	Expires time.Duration
	// ContentType, for MethodPut only, is signed: the upload must send the same
	// Content-Type header. Empty signs nothing.
	ContentType string
}

// Presigned is a signed link.
type Presigned struct {
	URL    string
	Method string
	// Headers are the request headers the link requires, nil when none.
	Headers   map[string]string
	ExpiresAt time.Time
}

// Presign signs a link for one object. It sends nothing: the signature is
// computed here, so no request, and no file, goes through this server.
func (c *Client) Presign(creds Credentials, in PresignInput) (Presigned, error) {
	switch {
	case in.Method != MethodGet && in.Method != MethodPut:
		return Presigned{}, invalid(errors.New("method must be GET or PUT"))
	case in.Expires < time.Second || in.Expires > MaxPresignExpiry:
		return Presigned{}, invalid(errExpiry)
	case in.ContentType != "" && (in.Method != MethodPut || !ValidContentType(in.ContentType)):
		return Presigned{}, invalid(errContentType)
	}

	if err := checkObject(in.Bucket, in.Key); err != nil {
		return Presigned{}, err
	}

	scheme, host, err := c.base(creds)
	if err != nil {
		return Presigned{}, err
	}

	now := c.now().UTC().Truncate(time.Second)
	_, path := objectPath(in.Bucket, in.Key)
	query := newSigner(creds).presign(in.Method, path, host, in.ContentType, now, in.Expires)

	out := Presigned{
		URL:       scheme + "://" + host + path + "?" + query,
		Method:    in.Method,
		ExpiresAt: now.Add(in.Expires),
	}
	if in.ContentType != "" {
		out.Headers = map[string]string{"Content-Type": in.ContentType}
	}

	c.observer.Presigned(in.Method)

	return out, nil
}

// do sends one signed request with an empty body and returns the answer's body
// (empty for HEAD) and headers. Idempotent methods are retried after a 5xx or a
// 429; a DELETE is retried only after a 429 or SlowDown, which mean the request
// was not processed.
func (c *Client) do(ctx context.Context, creds Credentials, method, bucket, key string, query url.Values) ([]byte, http.Header, error) {
	scheme, host, err := c.base(creds)
	if err != nil {
		return nil, nil, err
	}

	decoded, encoded := objectPath(bucket, key)
	if bucket == "" {
		decoded, encoded = "/", "/"
	}

	rawQuery := canonicalQuery(query)

	for attempt := 0; ; attempt++ {
		body, header, derr := c.attempt(ctx, creds, method, scheme, host, decoded, encoded, rawQuery)
		if derr == nil {
			return body, header, nil
		}

		wait, retry := retryWait(method, derr, attempt)
		if !retry {
			return nil, nil, derr
		}

		if err := c.sleep(ctx, wait); err != nil {
			return nil, nil, &Error{Kind: KindUnreachable, Cause: err}
		}
	}
}

// attempt sends the request once.
func (c *Client) attempt(ctx context.Context, creds Credentials, method, scheme, host, decoded, encoded, rawQuery string) ([]byte, http.Header, *Error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	now := c.now().UTC()

	req, err := http.NewRequestWithContext(ctx, method, scheme+"://"+host+"/", http.NoBody)
	if err != nil {
		return nil, nil, &Error{Kind: KindInvalid, Cause: stripURL(err)}
	}

	req.URL.Path, req.URL.RawPath, req.URL.RawQuery = decoded, encoded, rawQuery
	req.Header.Set("Authorization", newSigner(creds).authorization(method, encoded, rawQuery, host, now))
	req.Header.Set("X-Amz-Date", now.Format(timeLayout))
	req.Header.Set("X-Amz-Content-Sha256", emptyPayloadHash)
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, &Error{Kind: KindUnreachable, Cause: stripURL(err)}
	}

	defer resp.Body.Close() //nolint:errcheck // nothing to do about a failed close after the body was read.

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, nil, &Error{Kind: KindUnreachable, Status: resp.StatusCode, Cause: stripURL(err)}
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		code := ""
		if len(data) <= maxErrorBodyBytes {
			code = errorCode(data)
		}

		return nil, nil, statusError(resp.StatusCode, code, resp.Header, now)
	}

	if len(data) > maxResponseBytes {
		return nil, nil, &Error{Kind: KindMalformed, Status: resp.StatusCode}
	}

	return data, resp.Header, nil
}

// retryWait decides whether a failed attempt is retried and after how long. A
// rate-limited answer (429, SlowDown) means the request was not processed, so
// any method may be retried; a 5xx is retried for reads only, since a delete may
// have been applied. A timeout or a lost connection is never retried: waiting
// again would run past the assistant's own timeout.
func retryWait(method string, err *Error, attempt int) (time.Duration, bool) {
	if attempt >= maxRetries {
		return 0, false
	}

	if err.Kind == KindRateLimited {
		if err.RetryAfter > maxRetryAfterWait {
			return 0, false
		}

		return max(err.RetryAfter, retryBase), true
	}

	if err.Kind == KindUpstream && (method == http.MethodGet || method == http.MethodHead) {
		base := retryBase << attempt

		return base + time.Duration(rand.Int64N(int64(base))), true //nolint:gosec // jitter, not security.
	}

	return 0, false
}
