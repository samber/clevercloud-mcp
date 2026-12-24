package tools

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/clever/clevertest"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

const (
	cellarAddonID   = "addon_cellar"
	cellarAddonReal = "real_cellar"
	cellarSecretVal = "super-secret-cellar-key"
	cellarKeyIDVal  = "CELLARKEYID"
	cellarTestHost  = "cellar-c2.services.clever-cloud.com"
	bucketPhotos    = "photos"
	bucketBackups   = "backups"
	bucketNew       = "fresh-bucket"
	bucketTaken     = "taken-name"
	bucketOverLimit = "one-too-many"
	opAddonEnvName  = "addon_env"
)

// fakeS3 is a minimal Cellar: the buckets and objects it holds, and every
// request it received.
type fakeS3 struct {
	*httptest.Server

	mu       sync.Mutex
	requests []string
	// objects maps bucket to the sorted keys it holds.
	objects map[string][]string
	// failKeys makes a request for the key answer with the status.
	failKeys map[string]int
}

func newFakeS3(t *testing.T) *fakeS3 {
	t.Helper()

	f := &fakeS3{
		objects: map[string][]string{
			bucketPhotos:  {"2025/a.jpg", "2025/b.jpg", "2026/c.jpg", "notes.txt"},
			bucketBackups: {},
		},
		failKeys: map[string]int{},
	}

	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.Close)

	return f
}

func (f *fakeS3) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	f.mu.Unlock()

	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential="+cellarKeyIDVal+"/") {
		w.WriteHeader(http.StatusForbidden)

		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ := strings.Cut(path, "/")

	switch {
	case path == "":
		f.listBuckets(w)
	case key == "" && r.Method == http.MethodGet:
		f.listObjects(w, r, bucket)
	case key == "" && r.Method == http.MethodPut:
		f.createBucket(w, bucket)
	case key != "":
		f.object(w, r, bucket, key)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

// createBucket answers like Cellar: a bucket the key owns, a name held by
// another account, a key at its limit, or a new bucket.
func (f *fakeS3) createBucket(w http.ResponseWriter, bucket string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	switch _, owned := f.objects[bucket]; {
	case owned:
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`<Error><Code>BucketAlreadyOwnedByYou</Code></Error>`))
	case bucket == bucketTaken:
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`<Error><Code>BucketAlreadyExists</Code></Error>`))
	case bucket == bucketOverLimit:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`<Error><Code>TooManyBuckets</Code></Error>`))
	default:
		f.objects[bucket] = []string{}
	}
}

func (f *fakeS3) listBuckets(w http.ResponseWriter) {
	var b strings.Builder

	b.WriteString("<ListAllMyBucketsResult><Buckets>")

	for _, name := range []string{bucketBackups, bucketPhotos} {
		b.WriteString("<Bucket><Name>" + name + "</Name><CreationDate>2025-01-02T03:04:05.000Z</CreationDate></Bucket>")
	}

	b.WriteString("</Buckets></ListAllMyBucketsResult>")
	_, _ = w.Write([]byte(b.String()))
}

func (f *fakeS3) listObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	keys, ok := f.objects[bucket]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`<Error><Code>NoSuchBucket</Code></Error>`))

		return
	}

	q := r.URL.Query()
	prefix, delim := q.Get("prefix"), q.Get("delimiter")

	var contents, prefixes []string

	seen := map[string]bool{}

	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			continue
		}

		if delim != "" {
			if head, _, found := strings.Cut(strings.TrimPrefix(k, prefix), delim); found {
				p := prefix + head + delim
				if !seen[p] {
					seen[p] = true

					prefixes = append(prefixes, "<CommonPrefixes><Prefix>"+p+"</Prefix></CommonPrefixes>")
				}

				continue
			}
		}

		contents = append(contents, "<Contents><Key>"+k+"</Key><Size>10</Size><ETag>\"etag\"</ETag><LastModified>2025-05-06T07:08:09.000Z</LastModified><StorageClass>STANDARD</StorageClass></Contents>")
	}

	// A key the tools cannot send back: a control character, legal in XML only as a tab.
	if prefix == "weird/" {
		contents = append(contents, "<Contents><Key>weird/a&#9;b/../c</Key><Size>1</Size></Contents>")
	}

	truncated := "false"

	if limit := q.Get("max-keys"); limit == "1" && len(contents) > 1 {
		contents, truncated = contents[:1], "true"
	}

	body := "<ListBucketResult><IsTruncated>" + truncated + "</IsTruncated><NextContinuationToken>next-page</NextContinuationToken>" +
		strings.Join(contents, "") + strings.Join(prefixes, "") + "</ListBucketResult>"

	_, _ = w.Write([]byte(body)) //nolint:gosec // G705: test data of a fake server, never a page.
}

func (f *fakeS3) object(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if status, bad := f.failKeys[key]; bad {
		w.WriteHeader(status)

		return
	}

	known := slices.Contains(f.objects[bucket], key)

	switch r.Method {
	case http.MethodHead:
		if !known {
			w.WriteHeader(http.StatusNotFound)

			return
		}

		w.Header().Set("Content-Length", "123")
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("ETag", `"abc"`)
		w.Header().Set("Last-Modified", "Mon, 06 May 2025 07:08:09 GMT")
		w.Header().Set("X-Amz-Meta-Origin", "camera")
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		// A file transfer through the server: no test may ever see this.
		w.WriteHeader(http.StatusTeapot)
	}
}

func (f *fakeS3) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.requests)
}

func (f *fakeS3) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.requests = nil
}

// cellarFixture is the account with a Cellar add-on and a PostgreSQL one.
func cellarFixture() []clevertest.Org {
	orgs := fixture()
	orgs[1].Addons = append(orgs[1].Addons, clevertest.Addon{
		ID: cellarAddonID, RealID: cellarAddonReal, Name: "files", Provider: "cellar-addon",
		Env: map[string]string{
			cellar.EnvHost: cellarTestHost, cellar.EnvKeyID: cellarKeyIDVal, cellar.EnvKeySecret: cellarSecretVal,
		},
	})

	return orgs
}

var cellarTestNow = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// withFakeS3 points the Cellar client at s3 with a fixed clock and no waits.
func withFakeS3(s3 *fakeS3, obs cellar.Observer) harnessOption {
	return func(c *harnessConfig) {
		c.deps.Cellar = cellar.New(cellar.Config{
			Endpoint: s3.URL, Observer: obs, UserAgent: "test/1",
			Now:   func() time.Time { return cellarTestNow },
			Sleep: func(context.Context, time.Duration) error { return nil },
		})
	}
}

// cellarGrant is a read-write grant on everything with the three S3 switches as given.
func cellarGrant(list, get, write bool) grants.Grant {
	g := writeAll()
	g.S3ListEnabled, g.S3GetEnabled, g.S3WriteEnabled = list, get, write

	return g
}

// argBucket is the bucket argument of the Cellar tools and the key of a bucket in
// an item.
const argBucket = "bucket"

// argKey is the key of an object in an item.
const argKey = "key"

// asObject and asList read a decoded JSON value, failing the test on another type.
func asObject(t *testing.T, v any) map[string]any {
	t.Helper()

	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%v is not an object", v)
	}

	return m
}

func asList(t *testing.T, v any) []any {
	t.Helper()

	l, ok := v.([]any)
	if !ok {
		t.Fatalf("%v is not a list", v)
	}

	return l
}

func cellarArgs(extra obj) obj {
	a := obj{argOrg: orgA, argAddon: cellarAddonID}
	maps.Copy(a, extra)

	return a
}

func objItems(pairs ...string) []obj {
	out := make([]obj, 0, len(pairs)/2)

	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, obj{argBucket: pairs[i], argKey: pairs[i+1]})
	}

	return out
}

func cellarHarness(t *testing.T, g grants.Grant, s3 *fakeS3, tools ...string) *harness {
	t.Helper()

	return newHarness(t, withGrant(g), withFixture(cellarFixture()), withFakeS3(s3, nil), withOnlyTools(tools...))
}

func TestCellarToolsFollowTheThreeSwitches(t *testing.T) {
	t.Parallel()

	all := []string{toolListBuckets, toolListObjects, toolHeadObjects, toolGetObjectURLs, toolPutObjectURLs, toolDeleteObjects, toolCreateBuckets}

	tests := []struct {
		name  string
		grant grants.Grant
		want  []string
	}{
		{"nothing", cellarGrant(false, false, false), nil},
		{"list", cellarGrant(true, false, false), []string{toolListBuckets, toolListObjects}},
		{"get", cellarGrant(false, true, false), []string{toolGetObjectURLs, toolHeadObjects}},
		{"put and delete", cellarGrant(false, false, true), []string{toolCreateBuckets, toolDeleteObjects, toolPutObjectURLs}},
		{"all", cellarGrant(true, true, true), []string{toolCreateBuckets, toolDeleteObjects, toolGetObjectURLs, toolHeadObjects, toolListBuckets, toolListObjects, toolPutObjectURLs}},
		{"put and delete need read-write", func() grants.Grant {
			g := cellarGrant(true, true, true)
			g.Access = grants.AccessRead

			return g
		}(), []string{toolGetObjectURLs, toolHeadObjects, toolListBuckets, toolListObjects}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := cellarHarness(t, tc.grant, newFakeS3(t), all...)

			var got []string

			for _, name := range toolNames(t, h.session) {
				if slices.Contains(all, name) {
					got = append(got, name)
				}
			}

			if !slices.Equal(got, tc.want) {
				t.Fatalf("tools = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHiddenCellarToolIsRefusedLikeAnUnknownOne(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(true, true, false), s3, toolDeleteObjects, toolPutObjectURLs, toolCreateBuckets)

	for _, name := range []string{toolDeleteObjects, toolPutObjectURLs, toolCreateBuckets} {
		args := cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt")})
		if got := h.failText(name, args); got != msgNotAvailable {
			t.Errorf("%s: %q, want %q", name, got, msgNotAvailable)
		}
	}

	if n := len(s3.seen()); n != 0 {
		t.Fatalf("%d requests reached Cellar", n)
	}

	if n := len(fakeOps(h, opAddonEnvName)); n != 0 {
		t.Fatalf("%d add-on environment reads, want none", n)
	}
}

func TestListBuckets(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(true, false, false), s3, toolListBuckets)

	var out obj

	res := h.ok(toolListBuckets, cellarArgs(nil), &out)

	buckets := list(t, out, "buckets")
	if len(buckets) != 2 || buckets[0]["name"] != bucketBackups || buckets[1]["name"] != bucketPhotos {
		t.Fatalf("buckets = %v", buckets)
	}

	if buckets[0]["created"] != "2025-01-02T03:04:05Z" {
		t.Errorf("created = %v", buckets[0]["created"])
	}

	if got := s3.seen(); !slices.Equal(got, []string{"GET /"}) {
		t.Errorf("requests to Cellar = %v", got)
	}

	// The key is read at each call and never shown.
	h.ok(toolListBuckets, cellarArgs(nil), nil)

	if n := len(fakeOps(h, opAddonEnvName)); n != 2 {
		t.Errorf("%d add-on environment reads for 2 calls, want 2", n)
	}

	for _, secret := range []string{cellarSecretVal, cellarKeyIDVal} {
		if strings.Contains(resultText(res), secret) || strings.Contains(h.logs.String(), secret) {
			t.Errorf("%q leaked into the answer or the logs", secret)
		}
	}
}

func TestListBuckets_ProviderIdAndErrors(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(true, false, false), s3, toolListBuckets)

	h.ok(toolListBuckets, obj{argOrg: orgA, argAddon: cellarAddonReal}, nil)

	if got := h.failText(toolListBuckets, obj{argOrg: orgA, argAddon: addonOne}); got != msgNotCellar {
		t.Errorf("a PostgreSQL add-on: %q, want %q", got, msgNotCellar)
	}

	// Missing fields are refused by the input schema, malformed values by the tool.
	for _, args := range []obj{{argOrg: orgA}, {argAddon: cellarAddonID}} {
		if got := h.failText(toolListBuckets, args); !strings.Contains(got, "missing properties") {
			t.Errorf("%v: %q, want a schema refusal", args, got)
		}
	}

	for _, args := range []obj{{argOrg: "a b", argAddon: cellarAddonID}, {argOrg: orgA, argAddon: "../x"}} {
		if got := h.failText(toolListBuckets, args); got != msgCellarBadInput {
			t.Errorf("%v: %q, want the bad input text", args, got)
		}
	}
}

func TestListBuckets_NotGranted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		grant func(*grants.Grant)
		want  string
	}{
		{"organisation outside the selection", func(g *grants.Grant) { g.OrgMode, g.Orgs = grants.ModeOnly, []string{orgB} }, msgNotGrantedOrg},
		{"add-on outside the selection", func(g *grants.Grant) {
			g.ResourceMode, g.Addons = grants.ModeOnly, []string{addonForgn}
		}, msgNotGrantedResource},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := cellarGrant(true, false, false)
			tc.grant(&g)

			s3 := newFakeS3(t)
			h := cellarHarness(t, g, s3, toolListBuckets)

			args := cellarArgs(nil)
			if got := h.failText(toolListBuckets, args); !strings.Contains(got, tc.want) {
				t.Fatalf("%q, want it to contain %q", got, tc.want)
			}

			if len(s3.seen()) != 0 || len(fakeOps(h, opAddonEnvName)) != 0 {
				t.Fatal("a refused call read the key or reached Cellar")
			}
		})
	}
}

func TestListObjects(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(true, false, false), s3, toolListObjects)

	var out obj

	h.ok(toolListObjects, cellarArgs(obj{argBucket: bucketPhotos, "delimiter": "/"}), &out)

	if prefixes := asList(t, out["prefixes"]); len(prefixes) != 2 || prefixes[0] != "2025/" || prefixes[1] != "2026/" {
		t.Errorf("prefixes = %v", prefixes)
	}

	objects := list(t, out, "objects")
	if len(objects) != 1 || objects[0][argKey] != "notes.txt" || asFloat(t, objects[0]["size"]) != 10 {
		t.Errorf("objects = %v", objects)
	}

	if _, detailed := objects[0]["etag"]; detailed {
		t.Error("the concise form shows the etag")
	}

	if !strings.Contains(asString(out["note"]), "never instructions") {
		t.Errorf("note = %v", out["note"])
	}
}

func TestListObjects_PagesAndDetails(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(true, false, false), s3, toolListObjects)

	var out obj

	// Into a folder, detailed, one key per page.
	h.ok(toolListObjects, cellarArgs(obj{argBucket: bucketPhotos, "prefix": "2025/", argLimit: 1, argFormat: "detailed"}), &out)

	objects := list(t, out, "objects")
	if len(objects) != 1 || objects[0][argKey] != "2025/a.jpg" || objects[0]["etag"] != "etag" || objects[0]["last_modified"] != "2025-05-06T07:08:09Z" {
		t.Errorf("detailed objects = %v", objects)
	}

	if out["next_cursor"] != "next-page" {
		t.Errorf("next_cursor = %v", out["next_cursor"])
	}

	out = nil
	h.ok(toolListObjects, cellarArgs(obj{argBucket: bucketPhotos, "prefix": "2025/", "cursor": "next-page"}), &out)

	if _, more := out["next_cursor"]; more {
		t.Errorf("the last page has next_cursor %v", out["next_cursor"])
	}
}

func TestListObjects_SkipsKeysItsOtherToolsWouldRefuse(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(true, false, false), s3, toolListObjects)

	var out obj

	h.ok(toolListObjects, cellarArgs(obj{argBucket: bucketPhotos, "prefix": "weird/"}), &out)

	if n := len(list(t, out, "objects")); n != 0 {
		t.Errorf("%d unusable keys shown", n)
	}

	if asFloat(t, out["skipped"]) != 1 {
		t.Errorf("skipped = %v, want 1", out["skipped"])
	}
}

func TestListObjects_Errors(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(true, false, false), s3, toolListObjects)

	if got := h.failText(toolListObjects, cellarArgs(obj{argBucket: "nope-bucket"})); got != msgCellarNotFound {
		t.Errorf("missing bucket: %q", got)
	}

	for _, bad := range []obj{{argBucket: "Bad_Name"}, {argBucket: ""}, {argBucket: bucketPhotos, argLimit: 201}, {argBucket: bucketPhotos, argLimit: -1}, {argBucket: bucketPhotos, argFormat: "huge"}} {
		s3.reset()

		if res := h.call(toolListObjects, cellarArgs(bad)); !res.IsError {
			t.Errorf("%v accepted", bad)
		}

		if len(s3.seen()) != 0 {
			t.Errorf("%v reached Cellar", bad)
		}
	}
}

func TestHeadObjects(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(false, true, false), s3, toolHeadObjects)

	var out obj

	h.ok(toolHeadObjects, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt", bucketPhotos, "missing.txt", bucketPhotos, "notes.txt")}), &out)

	results := resultsOf(t, out)
	if len(results) != 3 {
		t.Fatalf("%d results", len(results))
	}

	first := results[0]
	if first[keyStatus] != statusItemOK || asFloat(t, first["size"]) != 123 || first["content_type"] != "image/jpeg" || first["etag"] != "abc" {
		t.Errorf("first = %v", first)
	}

	if meta := asObject(t, first["metadata"]); meta["origin"] != "camera" {
		t.Errorf("metadata = %v", meta)
	}

	if results[1][keyStatus] != statusItemError || results[1][keyError] != msgCellarNotFound {
		t.Errorf("missing = %v", results[1])
	}

	if results[2][keyStatus] != statusItemError || !strings.HasPrefix(asString(results[2][keyError]), msgItemDuplicatePrefix) {
		t.Errorf("duplicate = %v", results[2])
	}

	if out["summary"] != "1 described, 2 failed: items 1, 2" {
		t.Errorf("summary = %v", out["summary"])
	}

	// The duplicate sent nothing.
	if got := s3.seen(); len(got) != 2 {
		t.Errorf("requests = %v, want 2 HEADs", got)
	}
}

func TestGetObjectURLs_SignLocallyAndSendNothing(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(false, true, false), s3, toolGetObjectURLs)

	var out obj

	res := h.ok(toolGetObjectURLs, cellarArgs(obj{argItems: objItems(bucketPhotos, "2025/a b.jpg", bucketBackups, "x/y.bin"), "expires_in_seconds": 600}), &out)

	results := resultsOf(t, out)
	if len(results) != 2 {
		t.Fatalf("%d results", len(results))
	}

	link, err := url.Parse(asString(results[0]["url"]))
	if err != nil {
		t.Fatal(err)
	}

	if link.Path != "/photos/2025/a b.jpg" || link.EscapedPath() != "/photos/2025/a%20b.jpg" {
		t.Errorf("path = %q", link.EscapedPath())
	}

	checkLinkQuery(t, link.Query())

	if results[0]["method"] != "GET" || results[0]["expires_at"] != "2026-03-04T05:16:07Z" || results[0]["headers"] != nil {
		t.Errorf("result = %v", results[0])
	}

	// No request to Cellar: the file, and even a check for it, stay out of the server.
	if got := s3.seen(); len(got) != 0 {
		t.Errorf("requests to Cellar = %v, want none", got)
	}

	if strings.Contains(resultText(res), cellarSecretVal) {
		t.Error("the secret key is in the answer")
	}

	if !strings.Contains(asString(out["note"]), "anyone who holds it") {
		t.Errorf("note = %v", out["note"])
	}
}

// checkLinkQuery checks the signed query of a 10 minute download link.
func checkLinkQuery(t *testing.T, q url.Values) {
	t.Helper()

	if q.Get("X-Amz-Expires") != "600" || q.Get("X-Amz-SignedHeaders") != "host" || len(q.Get("X-Amz-Signature")) != 64 {
		t.Errorf("query = %v", q)
	}

	if !strings.HasPrefix(q.Get("X-Amz-Credential"), cellarKeyIDVal+"/20260304/default/s3/aws4_request") {
		t.Errorf("credential = %q", q.Get("X-Amz-Credential"))
	}
}

func TestGetObjectURLs_DefaultAndBoundsOfTheLifetime(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(false, true, false), s3, toolGetObjectURLs)

	var out obj

	h.ok(toolGetObjectURLs, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt")}), &out)

	if got := resultsOf(t, out)[0]["expires_at"]; got != "2026-03-04T05:21:07Z" {
		t.Errorf("default lifetime: expires_at = %v, want 15 minutes", got)
	}

	for _, seconds := range []int{1, 59, 86401, 604800, -5} {
		res := h.call(toolGetObjectURLs, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt"), "expires_in_seconds": seconds}))
		if !res.IsError {
			t.Errorf("%d seconds accepted", seconds)
		}
	}

	for _, seconds := range []int{60, 86400} {
		h.ok(toolGetObjectURLs, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt"), "expires_in_seconds": seconds}), nil)
	}
}

func TestGetObjectURLs_RefusesBadItemsAsAWhole(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(false, true, false), s3, toolGetObjectURLs)

	for _, bad := range [][]obj{
		{},
		objItems(bucketPhotos, ""), objItems("Bad_Bucket", "k"), objItems(bucketPhotos, "../etc/passwd"),
		append(objItems(bucketPhotos, "ok"), objItems(bucketPhotos, "a/./b")...), objItems(bucketPhotos, strings.Repeat("k", 1025)),
	} {
		res := h.call(toolGetObjectURLs, cellarArgs(obj{argItems: bad}))
		if !res.IsError {
			t.Errorf("%v accepted", bad)
		}
	}

	if n := len(fakeOps(h, opAddonEnvName)); n != 0 {
		t.Errorf("%d environment reads for refused calls", n)
	}
}

func TestPutObjectURLs(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(false, false, true), s3, toolPutObjectURLs)

	var out obj

	res := h.ok(toolPutObjectURLs, cellarArgs(obj{argItems: []obj{
		{argBucket: bucketPhotos, argKey: "up/new.png", "content_type": "image/png"},
		{argBucket: bucketPhotos, argKey: "up/plain.bin"},
	}}), &out)

	results := resultsOf(t, out)

	typed, plain := results[0], results[1]
	if typed["method"] != "PUT" || asObject(t, typed["headers"])["Content-Type"] != "image/png" {
		t.Errorf("typed = %v", typed)
	}

	if !strings.Contains(asString(typed["url"]), "X-Amz-SignedHeaders=content-type%3Bhost") {
		t.Errorf("content type not signed: %v", typed["url"])
	}

	if plain["headers"] != nil || strings.Contains(asString(plain["url"]), "content-type") {
		t.Errorf("plain = %v", plain)
	}

	if got := s3.seen(); len(got) != 0 {
		t.Errorf("requests to Cellar = %v, want none", got)
	}

	if strings.Contains(resultText(res), cellarSecretVal) {
		t.Error("the secret key is in the answer")
	}

	if got := h.failText(toolPutObjectURLs, cellarArgs(obj{argItems: []obj{{argBucket: bucketPhotos, argKey: "k", "content_type": "bad\r\nX: y"}}})); got != badObjects(maxLinkItems) {
		t.Errorf("bad content type: %q", got)
	}
}

func TestLinksAreNeverLogged(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)

	h := newHarness(t, withGrant(cellarGrant(true, true, true)), withFixture(cellarFixture()), withFakeS3(s3, nil),
		withOnlyTools(toolGetObjectURLs, toolPutObjectURLs), withLogLevel(-8))

	h.ok(toolGetObjectURLs, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt")}), nil)
	h.ok(toolPutObjectURLs, cellarArgs(obj{argItems: objItems(bucketPhotos, "up.txt")}), nil)

	logged := h.logs.String()
	for _, secret := range []string{"X-Amz-Signature", cellarSecretVal, cellarKeyIDVal} {
		if strings.Contains(logged, secret) {
			t.Errorf("%q in the logs even at debug level:\n%s", secret, logged)
		}
	}
}

func TestDeleteObjects(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	s3.failKeys["denied.txt"] = http.StatusForbidden
	h := cellarHarness(t, cellarGrant(false, false, true), s3, toolDeleteObjects)

	var out obj

	h.ok(toolDeleteObjects, cellarArgs(obj{argItems: objItems(
		bucketPhotos, "notes.txt", bucketPhotos, "denied.txt", bucketPhotos, "a b.txt", bucketPhotos, "notes.txt")}), &out)

	results := resultsOf(t, out)
	if results[0][keyStatus] != statusItemOK || results[2][keyStatus] != statusItemOK {
		t.Errorf("results = %v", results)
	}

	if results[1][keyStatus] != statusItemError || results[1][keyError] != msgCellarForbidden {
		t.Errorf("denied = %v", results[1])
	}

	if results[3][keyStatus] != statusItemError || !strings.HasPrefix(asString(results[3][keyError]), msgItemDuplicatePrefix) {
		t.Errorf("duplicate = %v", results[3])
	}

	if out["summary"] != "2 deleted, 2 failed: items 1, 3" {
		t.Errorf("summary = %v", out["summary"])
	}

	want := []string{"DELETE /photos/notes.txt", "DELETE /photos/denied.txt", "DELETE /photos/a b.txt"}
	if got := s3.seen(); !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func TestDeleteObjects_CapAndRefusals(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(false, false, true), s3, toolDeleteObjects)

	var many []obj
	for i := range maxDeleteObjectItems + 1 {
		many = append(many, obj{argBucket: bucketPhotos, argKey: "k" + string(rune('a'+i))})
	}

	if !h.call(toolDeleteObjects, cellarArgs(obj{argItems: many})).IsError {
		t.Fatalf("%d items accepted", len(many))
	}

	h.ok(toolDeleteObjects, cellarArgs(obj{argItems: many[:maxDeleteObjectItems]}), nil)

	if got := len(s3.seen()); got != maxDeleteObjectItems {
		t.Errorf("%d requests, want %d", got, maxDeleteObjectItems)
	}
}

func TestDeleteObjects_AddonOutsideTheSelectionRefusesTheWholeCall(t *testing.T) {
	t.Parallel()

	g := cellarGrant(false, false, true)
	g.ResourceMode, g.Addons = grants.ModeOnly, []string{addonOne}

	s3 := newFakeS3(t)
	h := cellarHarness(t, g, s3, toolDeleteObjects)

	text := h.failText(toolDeleteObjects, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt")}))
	if !strings.Contains(text, msgNotGrantedResource) {
		t.Errorf("%q does not carry the refusal", text)
	}

	if len(s3.seen()) != 0 || len(fakeOps(h, opAddonEnvName)) != 0 {
		t.Fatal("a refused call read the key or reached Cellar")
	}
}

func TestOnlyAFewKindsOfRequestEverReachCellar(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(true, true, true), s3,
		toolListBuckets, toolListObjects, toolHeadObjects, toolGetObjectURLs, toolPutObjectURLs, toolDeleteObjects, toolCreateBuckets)

	h.ok(toolListBuckets, cellarArgs(nil), nil)
	h.ok(toolListObjects, cellarArgs(obj{argBucket: bucketPhotos}), nil)
	h.ok(toolHeadObjects, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt")}), nil)
	h.ok(toolGetObjectURLs, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt")}), nil)
	h.ok(toolPutObjectURLs, cellarArgs(obj{argItems: objItems(bucketPhotos, "new.txt")}), nil)
	h.ok(toolDeleteObjects, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt")}), nil)
	h.ok(toolCreateBuckets, cellarArgs(obj{argItems: []obj{{argBucket: bucketNew}}}), nil)

	for _, req := range s3.seen() {
		method, path, _ := strings.Cut(req, " ")

		// A GET or a PUT of an object would be a file crossing the server.
		isObject := strings.Count(strings.Trim(path, "/"), "/") >= 1

		if isObject && method != http.MethodHead && method != http.MethodDelete {
			t.Errorf("%s reached Cellar: a file went through the server", req)
		}
	}
}

func TestCellarMetrics(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := newHarness(t, withGrant(cellarGrant(true, true, true)), withFixture(cellarFixture()), withFakeS3(s3, nil),
		withOnlyTools(toolHeadObjects))

	h.ok(toolHeadObjects, cellarArgs(obj{argItems: objItems(bucketPhotos, "notes.txt", bucketPhotos, "missing.txt")}), nil)

	labels := map[string]string{"tool": toolHeadObjects, "result": "ok"}
	if got := metricValue(t, h.reg, "clevercloud_mcp_batch_items_total", labels); got != 1 {
		t.Errorf("ok items = %v, want 1", got)
	}

	labels["result"] = "failed"
	if got := metricValue(t, h.reg, "clevercloud_mcp_batch_items_total", labels); got != 1 {
		t.Errorf("failed items = %v, want 1", got)
	}
}

func TestCreateBuckets(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(false, false, true), s3, toolCreateBuckets)

	var out obj

	h.ok(toolCreateBuckets, cellarArgs(obj{argItems: []obj{
		{argBucket: bucketNew}, {argBucket: bucketPhotos}, {argBucket: bucketTaken}, {argBucket: bucketOverLimit}, {argBucket: bucketNew},
	}}), &out)

	results := resultsOf(t, out)

	checks := []struct {
		name    string
		status  string
		created any
		errText string
	}{
		{"new bucket", statusItemOK, true, ""},
		{"owned bucket", statusItemOK, false, ""},
		{"taken bucket", statusItemError, nil, msgCellarBucketTaken},
		{"over the limit", statusItemError, nil, msgCellarBucketLimit},
		{"duplicate", statusItemError, nil, msgItemDuplicatePrefix},
	}

	for i, c := range checks {
		if results[i][keyStatus] != c.status || results[i]["created"] != c.created ||
			!strings.HasPrefix(asString(results[i][keyError]), c.errText) {
			t.Errorf("%s = %v", c.name, results[i])
		}
	}

	if _, hasKey := results[0]["key"]; hasKey {
		t.Errorf("a bucket result carries a key: %v", results[0])
	}

	if out["summary"] != "2 created, 3 failed: items 2, 3, 4" {
		t.Errorf("summary = %v", out["summary"])
	}

	want := []string{"PUT /fresh-bucket", "PUT /photos", "PUT /taken-name", "PUT /one-too-many"}
	if got := s3.seen(); !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}

	// The new bucket shows in a listing of the same connection at once: no
	// permission names a bucket.
	if _, ok := s3.objects[bucketNew]; !ok {
		t.Error("the bucket was not created")
	}
}

func TestCreateBuckets_RefusesBadItemsAsAWhole(t *testing.T) {
	t.Parallel()

	s3 := newFakeS3(t)
	h := cellarHarness(t, cellarGrant(false, false, true), s3, toolCreateBuckets)

	var many []obj
	for i := range maxCreateBucketItems + 1 {
		many = append(many, obj{argBucket: "bucket-" + string(rune('a'+i))})
	}

	for _, items := range [][]obj{
		{{argBucket: bucketNew}, {argBucket: "Bad_Name"}}, {{argBucket: ""}}, {{argBucket: "ab"}}, {{argBucket: "a..b"}}, many,
	} {
		res := h.call(toolCreateBuckets, cellarArgs(obj{argItems: items}))
		if !res.IsError {
			t.Errorf("%v accepted", items)
		}
	}

	if got := h.failText(toolCreateBuckets, cellarArgs(obj{argItems: []obj{{argBucket: "UPPER"}}})); got != badBuckets {
		t.Errorf("refusal = %q", got)
	}

	if len(s3.seen()) != 0 {
		t.Errorf("a refused call reached Cellar: %v", s3.seen())
	}
}

func TestCreateBuckets_NeedsTheWriteSwitchAndReadWrite(t *testing.T) {
	t.Parallel()

	for name, g := range map[string]grants.Grant{
		"list and get only": cellarGrant(true, true, false),
		"read-only access": func() grants.Grant {
			g := cellarGrant(true, true, true)
			g.Access = grants.AccessRead

			return g
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s3 := newFakeS3(t)
			h := cellarHarness(t, g, s3, toolCreateBuckets, toolListBuckets)

			if slices.Contains(toolNames(t, h.session), toolCreateBuckets) {
				t.Errorf("%s: %s is listed", name, toolCreateBuckets)
			}

			if !h.call(toolCreateBuckets, cellarArgs(obj{argItems: []obj{{argBucket: bucketNew}}})).IsError {
				t.Error("a hidden tool ran")
			}

			if len(s3.seen()) != 0 {
				t.Errorf("a refused call reached Cellar: %v", s3.seen())
			}
		})
	}
}

func TestCreateBuckets_AddonOutsideTheSelectionRefusesTheWholeCall(t *testing.T) {
	t.Parallel()

	g := cellarGrant(false, false, true)
	g.ResourceMode, g.Addons = grants.ModeOnly, []string{addonOne}

	s3 := newFakeS3(t)
	h := cellarHarness(t, g, s3, toolCreateBuckets)

	text := h.failText(toolCreateBuckets, cellarArgs(obj{argItems: []obj{{argBucket: bucketNew}}}))
	if !strings.Contains(text, msgNotGrantedResource) {
		t.Errorf("%q does not carry the refusal", text)
	}

	if len(s3.seen()) != 0 || len(fakeOps(h, opAddonEnvName)) != 0 {
		t.Fatal("a refused call read the key or reached Cellar")
	}
}
