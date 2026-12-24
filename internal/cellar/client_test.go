package cellar

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testHost and testBucket are the endpoint and bucket the tests use.
const (
	testHost   = "cellar-c2.services.clever-cloud.com"
	testBucket = "my-bucket"
)

var testCreds = Credentials{Host: testHost, KeyID: "KEYID", Secret: "TOPSECRETVALUE"}

type recordingObserver struct {
	mu        sync.Mutex
	requests  []string
	presigned []string
}

func (o *recordingObserver) Request(op, result string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.requests = append(o.requests, op+":"+result)
}

func (o *recordingObserver) Presigned(m string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.presigned = append(o.presigned, m)
}

func noSleep(context.Context, time.Duration) error { return nil }

// newTestClient returns a Client sending to server, with a fixed clock and no waits.
func newTestClient(server *httptest.Server, obs Observer) *Client {
	return New(Config{
		Endpoint: server.URL, Observer: obs, Sleep: noSleep, UserAgent: "test/1",
		Now: func() time.Time { return awsExampleTime },
	})
}

func xmlError(code string) string {
	return `<?xml version="1.0"?><Error><Code>` + code + `</Code><Message>secret detail TOPSECRETVALUE bucket-name</Message></Error>`
}

func TestListBuckets(t *testing.T) {
	t.Parallel()

	var got *http.Request

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(`<ListAllMyBucketsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Buckets>` +
			`<Bucket><Name>photos</Name><CreationDate>2024-05-01T10:00:00.000Z</CreationDate></Bucket>` +
			`<Bucket><Name>backups</Name><CreationDate>bad</CreationDate></Bucket></Buckets></ListAllMyBucketsResult>`))
	}))
	defer server.Close()

	obs := &recordingObserver{}
	buckets, truncated, err := newTestClient(server, obs).ListBuckets(t.Context(), testCreds)
	require.NoError(t, err)

	assert.False(t, truncated)
	require.Len(t, buckets, 2)
	assert.Equal(t, "photos", buckets[0].Name)
	assert.Equal(t, 2024, buckets[0].Created.Year())
	assert.True(t, buckets[1].Created.IsZero())

	assert.Equal(t, "/", got.URL.Path)
	assert.Equal(t, "test/1", got.Header.Get("User-Agent"))
	assert.Equal(t, "20130524T000000Z", got.Header.Get("X-Amz-Date"))
	assert.Equal(t, emptyPayloadHash, got.Header.Get("X-Amz-Content-Sha256"))
	assert.True(t, strings.HasPrefix(got.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=KEYID/20130524/default/s3/aws4_request,"))
	assert.NotContains(t, got.Header.Get("Authorization"), "TOPSECRETVALUE")
	assert.Equal(t, []string{"list_buckets:ok"}, obs.requests)
}

func TestListObjects(t *testing.T) {
	t.Parallel()

	var got *http.Request

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>tok/1+2</NextContinuationToken>` +
			`<Contents><Key>a b/c.txt</Key><Size>12</Size><ETag>"abc"</ETag><LastModified>2024-05-01T10:00:00.000Z</LastModified><StorageClass>STANDARD</StorageClass></Contents>` +
			`<CommonPrefixes><Prefix>a b/sub/</Prefix></CommonPrefixes></ListBucketResult>`))
	}))
	defer server.Close()

	page, err := newTestClient(server, nil).ListObjects(t.Context(), testCreds, testBucket, ListOptions{
		Prefix: "a b/", Delimiter: "/", Limit: 5, Token: "prev token",
	})
	require.NoError(t, err)

	assert.Equal(t, "/my-bucket", got.URL.Path)

	q := got.URL.Query()
	assert.Equal(t, "2", q.Get("list-type"))
	assert.Equal(t, "a b/", q.Get("prefix"))
	assert.Equal(t, "/", q.Get("delimiter"))
	assert.Equal(t, "5", q.Get("max-keys"))
	assert.Equal(t, "prev token", q.Get("continuation-token"))
	// The query is sent in the canonical form the signature covers.
	assert.Equal(t, "continuation-token=prev%20token&delimiter=%2F&list-type=2&max-keys=5&prefix=a%20b%2F", got.URL.RawQuery)

	require.Len(t, page.Objects, 1)
	assert.Equal(t, Object{Key: "a b/c.txt", Size: 12, ETag: "abc", LastModified: page.Objects[0].LastModified, StorageClass: "STANDARD"}, page.Objects[0])
	assert.Equal(t, 2024, page.Objects[0].LastModified.Year())
	assert.Equal(t, []string{"a b/sub/"}, page.Prefixes)
	assert.Equal(t, "tok/1+2", page.NextToken)
}

func TestListObjects_LastPageHasNoToken(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<ListBucketResult><IsTruncated>false</IsTruncated><NextContinuationToken>stale</NextContinuationToken></ListBucketResult>`))
	}))
	defer server.Close()

	page, err := newTestClient(server, nil).ListObjects(t.Context(), testCreds, testBucket, ListOptions{})
	require.NoError(t, err)
	assert.Empty(t, page.NextToken)
	assert.Empty(t, page.Objects)
}

func TestHeadObject(t *testing.T) {
	t.Parallel()

	var got *http.Request

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r

		w.Header().Set("Content-Length", "42")
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("ETag", `"deadbeef"`)
		w.Header().Set("Last-Modified", "Fri, 01 Nov 2024 10:00:00 GMT")
		w.Header().Set("X-Amz-Meta-Owner", "me")
		w.Header().Set("X-Amz-Meta-Long", strings.Repeat("é", 400))
	}))
	defer server.Close()

	info, err := newTestClient(server, nil).HeadObject(t.Context(), testCreds, testBucket, "dir/é file+1.png")
	require.NoError(t, err)

	assert.Equal(t, http.MethodHead, got.Method)
	assert.Equal(t, "/my-bucket/dir/é file+1.png", got.URL.Path)
	assert.Equal(t, "/my-bucket/dir/%C3%A9%20file%2B1.png", got.URL.EscapedPath())
	assert.Equal(t, int64(42), info.Size)
	assert.Equal(t, "image/png", info.ContentType)
	assert.Equal(t, "deadbeef", info.ETag)
	assert.Equal(t, 2024, info.LastModified.Year())
	assert.Equal(t, "me", info.Metadata["owner"])
	assert.LessOrEqual(t, len(info.Metadata["long"]), maxMetadataValueBytes)
	assert.True(t, strings.HasPrefix(info.Metadata["long"], "é"))
}

func TestDeleteObject(t *testing.T) {
	t.Parallel()

	var method, path string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.EscapedPath()

		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	obs := &recordingObserver{}
	require.NoError(t, newTestClient(server, obs).DeleteObject(t.Context(), testCreds, testBucket, "a/b c"))
	assert.Equal(t, http.MethodDelete, method)
	assert.Equal(t, "/my-bucket/a/b%20c", path)
	assert.Equal(t, []string{"delete_object:ok"}, obs.requests)
}

func TestCreateBucket(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		status      int
		code        string
		wantCreated bool
		wantKind    Kind
		wantResult  string
	}{
		{"new", http.StatusOK, "", true, "", "create_bucket:ok"},
		{"already owned", http.StatusConflict, "BucketAlreadyOwnedByYou", false, "", "create_bucket:ok"},
		{"taken by someone else", http.StatusConflict, "BucketAlreadyExists", false, KindConflict, "create_bucket:failed"},
		{"conflict without code", http.StatusConflict, "", false, KindUpstream, "create_bucket:failed"},
		{"too many", http.StatusBadRequest, "TooManyBuckets", false, KindQuota, "create_bucket:failed"},
		{"denied", http.StatusForbidden, "AccessDenied", false, KindForbidden, "create_bucket:denied"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var method, path string

			var body []byte

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method, path = r.Method, r.URL.EscapedPath()
				body, _ = io.ReadAll(r.Body)

				w.WriteHeader(tc.status)

				if tc.code != "" {
					_, _ = w.Write([]byte(xmlError(tc.code)))
				}
			}))
			defer server.Close()

			obs := &recordingObserver{}
			created, err := newTestClient(server, obs).CreateBucket(t.Context(), testCreds, testBucket)

			assert.Equal(t, http.MethodPut, method)
			assert.Equal(t, "/my-bucket", path)
			assert.Empty(t, body)
			assert.Equal(t, tc.wantCreated, created)
			assert.Equal(t, []string{tc.wantResult}, obs.requests)

			if tc.wantKind == "" {
				require.NoError(t, err)

				return
			}

			assertKind(t, err, tc.wantKind)
		})
	}
}

func TestCreateBucket_RefusesABadNameAndDoesNotRetryAServerError(t *testing.T) {
	t.Parallel()

	var calls int

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++

		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	c := newTestClient(server, nil)

	_, err := c.CreateBucket(t.Context(), testCreds, "Bad_Name")
	assertKind(t, err, KindInvalid)
	assert.Zero(t, calls)

	_, err = c.CreateBucket(t.Context(), testCreds, testBucket)
	assertKind(t, err, KindUpstream)
	assert.Equal(t, 1, calls, "a PUT that may have been applied must not be retried after a 5xx")
}

func TestErrors_MapKindsAndNeverQuoteTheBody(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		code   string
		kind   Kind
		want   string
	}{
		{"no such bucket", 404, "NoSuchBucket", KindNotFound, "cellar: not_found (HTTP 404) NoSuchBucket"},
		{"no such key", 404, "NoSuchKey", KindNotFound, "cellar: not_found (HTTP 404) NoSuchKey"},
		{"access denied", 403, "AccessDenied", KindForbidden, "cellar: forbidden (HTTP 403) AccessDenied"},
		{"bad key id", 403, "InvalidAccessKeyId", KindUnauthorized, "cellar: unauthorized (HTTP 403) InvalidAccessKeyId"},
		{"bad signature", 403, "SignatureDoesNotMatch", KindUnauthorized, "cellar: unauthorized (HTTP 403) SignatureDoesNotMatch"},
		{"403 without code", 403, "", KindForbidden, "cellar: forbidden (HTTP 403)"},
		{"unknown code is dropped", 403, "TopSecretBucketName", KindForbidden, "cellar: forbidden (HTTP 403)"},
		{"429", 429, "", KindRateLimited, "cellar: rate_limited (HTTP 429)"},
		{"slow down", 503, "SlowDown", KindRateLimited, "cellar: rate_limited (HTTP 503) SlowDown"},
		{"bucket taken", 409, "BucketAlreadyExists", KindConflict, "cellar: conflict (HTTP 409) BucketAlreadyExists"},
		{"too many buckets", 400, "TooManyBuckets", KindQuota, "cellar: quota (HTTP 400) TooManyBuckets"},
		{"400", 400, "InvalidArgument", KindUpstream, "cellar: upstream (HTTP 400) InvalidArgument"},
		{"500", 500, "", KindUpstream, "cellar: upstream (HTTP 500)"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(xmlError(tc.code)))
			}))
			defer server.Close()

			obs := &recordingObserver{}
			_, _, err := newTestClient(server, obs).ListBuckets(t.Context(), testCreds)

			ce, ok := asError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.kind, ce.Kind)
			assert.Equal(t, tc.want, err.Error())
			assert.NotContains(t, err.Error(), "TOPSECRETVALUE")
			assert.NotContains(t, err.Error(), "bucket-name")
			assert.Len(t, obs.requests, 1)
		})
	}
}

func TestResultsOfRequests(t *testing.T) {
	t.Parallel()

	assert.Equal(t, ResultOK, resultOf(nil))
	assert.Equal(t, ResultFailed, resultOf(errors.New("x")))
	assert.Equal(t, ResultNotFound, resultOf(&Error{Kind: KindNotFound}))
	assert.Equal(t, ResultDenied, resultOf(&Error{Kind: KindForbidden}))
	assert.Equal(t, ResultDenied, resultOf(&Error{Kind: KindUnauthorized}))
	assert.Equal(t, ResultRateLimited, resultOf(&Error{Kind: KindRateLimited}))
	assert.Equal(t, ResultFailed, resultOf(&Error{Kind: KindUpstream}))
}

func TestRetries(t *testing.T) {
	t.Parallel()

	t.Run("a read retries a 503 and then succeeds", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)

				return
			}

			_, _ = w.Write([]byte(`<ListAllMyBucketsResult><Buckets></Buckets></ListAllMyBucketsResult>`))
		}))
		defer server.Close()

		_, _, err := newTestClient(server, nil).ListBuckets(t.Context(), testCreds)
		require.NoError(t, err)
		assert.EqualValues(t, 3, calls.Load())
	})

	t.Run("a read gives up after the retries", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer server.Close()

		_, _, err := newTestClient(server, nil).ListBuckets(t.Context(), testCreds)
		require.Error(t, err)
		assert.EqualValues(t, maxRetries+1, calls.Load())
	})

	t.Run("a delete is not retried after a 500", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()

		require.Error(t, newTestClient(server, nil).DeleteObject(t.Context(), testCreds, testBucket, "k"))
		assert.EqualValues(t, 1, calls.Load())
	})

	t.Run("a delete is retried after a SlowDown", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(xmlError("SlowDown")))

				return
			}

			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()

		require.NoError(t, newTestClient(server, nil).DeleteObject(t.Context(), testCreds, testBucket, "k"))
		assert.EqualValues(t, 2, calls.Load())
	})

	t.Run("a long Retry-After is returned, not waited", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer server.Close()

		_, _, err := newTestClient(server, nil).ListBuckets(t.Context(), testCreds)

		ce, ok := asError(err)
		require.True(t, ok)
		assert.Equal(t, KindRateLimited, ce.Kind)
		assert.Equal(t, 120*time.Second, ce.RetryAfter)
		assert.EqualValues(t, 1, calls.Load())
	})
}

func TestRedirectsAreNeverFollowed(t *testing.T) {
	t.Parallel()

	var elsewhere atomic.Int32

	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer server.Close()

	_, _, err := newTestClient(server, nil).ListBuckets(t.Context(), testCreds)
	require.Error(t, err)
	assert.Zero(t, elsewhere.Load(), "the signed request followed a redirect")
}

func TestInvalidInputSendsNothing(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()

	c := newTestClient(server, nil)
	long := strings.Repeat("k", MaxKeyBytes+1)

	for _, bucket := range []string{"", "ab", "Upper", "under_score", "a..b", "-start", strings.Repeat("a", 64), "a/b"} {
		_, err := c.ListObjects(t.Context(), testCreds, bucket, ListOptions{})
		assertKind(t, err, KindInvalid)
	}

	for _, key := range []string{"", long, "a/../b", "./a", "a/.", "bad\x00key", "bad\nkey", "\xff"} {
		_, err := c.HeadObject(t.Context(), testCreds, testBucket, key)
		assertKind(t, err, KindInvalid)
		assertKind(t, c.DeleteObject(t.Context(), testCreds, testBucket, key), KindInvalid)
	}

	_, err := c.ListObjects(t.Context(), testCreds, testBucket, ListOptions{Prefix: "a\x01"})
	assertKind(t, err, KindInvalid)

	_, err = c.ListObjects(t.Context(), testCreds, testBucket, ListOptions{Token: strings.Repeat("t", MaxContinuationTokenBytes+1)})
	assertKind(t, err, KindInvalid)

	assert.Zero(t, calls.Load())
}

func assertKind(t *testing.T, err error, kind Kind) {
	t.Helper()

	ce, ok := asError(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, kind, ce.Kind)
}

func TestHostIsCheckedWithoutAnEndpoint(t *testing.T) {
	t.Parallel()

	c := New(Config{Sleep: noSleep})

	for _, host := range []string{"", "evil.example.com", "127.0.0.1", "cellar.clever-cloud.com:8080", "cellar.clever-cloud.com/x"} {
		creds := Credentials{Host: host, KeyID: "k", Secret: "s"}

		_, _, err := c.ListBuckets(t.Context(), creds)
		assertKind(t, err, KindInvalid)
		require.ErrorIs(t, err, ErrHostNotAllowed)

		_, err = c.Presign(creds, PresignInput{Method: MethodGet, Bucket: testBucket, Key: "k", Expires: time.Minute})
		assertKind(t, err, KindInvalid)
	}
}

func TestPresign(t *testing.T) {
	t.Parallel()

	obs := &recordingObserver{}
	c := New(Config{Observer: obs, Now: func() time.Time { return awsExampleTime.Add(500 * time.Millisecond) }})

	link, err := c.Presign(testCreds, PresignInput{Method: MethodGet, Bucket: testBucket, Key: "dir/a b+c.txt", Expires: 15 * time.Minute})
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(link.URL, "https://cellar-c2.services.clever-cloud.com/my-bucket/dir/a%20b%2Bc.txt?X-Amz-Algorithm=AWS4-HMAC-SHA256&"), link.URL)
	assert.Contains(t, link.URL, "X-Amz-Credential=KEYID%2F20130524%2Fdefault%2Fs3%2Faws4_request")
	assert.Contains(t, link.URL, "X-Amz-Date=20130524T000000Z")
	assert.Contains(t, link.URL, "X-Amz-Expires=900")
	assert.Contains(t, link.URL, "X-Amz-SignedHeaders=host&")
	assert.Regexp(t, `&X-Amz-Signature=[0-9a-f]{64}$`, link.URL)
	assert.NotContains(t, link.URL, "TOPSECRETVALUE")
	assert.Equal(t, MethodGet, link.Method)
	assert.Nil(t, link.Headers)
	assert.Equal(t, awsExampleTime.Add(15*time.Minute), link.ExpiresAt)

	put, err := c.Presign(testCreds, PresignInput{Method: MethodPut, Bucket: testBucket, Key: "up.png", Expires: time.Hour, ContentType: "image/png"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"Content-Type": "image/png"}, put.Headers)
	assert.Contains(t, put.URL, "X-Amz-SignedHeaders=content-type%3Bhost&")

	assert.Equal(t, []string{"GET", "PUT"}, obs.presigned)
}

func TestPresign_RefusesWhatCannotBeSigned(t *testing.T) {
	t.Parallel()

	c := New(Config{})
	ok := PresignInput{Method: MethodGet, Bucket: testBucket, Key: "k", Expires: time.Minute}

	for name, mutate := range map[string]func(*PresignInput){
		"method":              func(in *PresignInput) { in.Method = "DELETE" },
		"no lifetime":         func(in *PresignInput) { in.Expires = 0 },
		"under a second":      func(in *PresignInput) { in.Expires = 500 * time.Millisecond },
		"over seven days":     func(in *PresignInput) { in.Expires = MaxPresignExpiry + time.Second },
		"bucket":              func(in *PresignInput) { in.Bucket = "Bad_Bucket" },
		"key":                 func(in *PresignInput) { in.Key = "a/../b" },
		"content type on get": func(in *PresignInput) { in.ContentType = "text/plain" },
		"content type shape":  func(in *PresignInput) { in.Method, in.ContentType = MethodPut, "text/plain\r\nX: y" },
		"content type bare":   func(in *PresignInput) { in.Method, in.ContentType = MethodPut, "plain" },
	} {
		in := ok
		mutate(&in)

		_, err := c.Presign(testCreds, in)
		require.Error(t, err, name)
		assertKind(t, err, KindInvalid)
	}

	_, err := c.Presign(testCreds, PresignInput{Method: MethodGet, Bucket: testBucket, Key: "k", Expires: MaxPresignExpiry})
	require.NoError(t, err)
}

func TestMalformedAnswer(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not xml <"))
	}))
	defer server.Close()

	_, _, err := newTestClient(server, nil).ListBuckets(t.Context(), testCreds)
	assertKind(t, err, KindMalformed)
}

func TestOversizedAnswer(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", maxResponseBytes+10)))
	}))
	defer server.Close()

	_, _, err := newTestClient(server, nil).ListBuckets(t.Context(), testCreds)
	assertKind(t, err, KindMalformed)
}

func TestBucketsAreCapped(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var b strings.Builder

		b.WriteString("<ListAllMyBucketsResult><Buckets>")

		for range MaxBuckets + 5 {
			b.WriteString("<Bucket><Name>bucket</Name></Bucket>")
		}

		b.WriteString("</Buckets></ListAllMyBucketsResult>")
		_, _ = w.Write([]byte(b.String()))
	}))
	defer server.Close()

	buckets, truncated, err := newTestClient(server, nil).ListBuckets(t.Context(), testCreds)
	require.NoError(t, err)
	assert.Len(t, buckets, MaxBuckets)
	assert.True(t, truncated)
}

func TestCanceledCallStopsRetrying(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer server.Close()

	ctx, cancel := context.WithCancel(t.Context())
	c := New(Config{Endpoint: server.URL, Sleep: func(ctx context.Context, _ time.Duration) error {
		cancel()

		return ctx.Err()
	}})

	_, _, err := c.ListBuckets(ctx, testCreds)
	assertKind(t, err, KindUnreachable)
}
