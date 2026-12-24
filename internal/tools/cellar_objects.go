package tools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/samber/clevercloud-mcp/internal/cellar"
	"github.com/samber/clevercloud-mcp/internal/clever"
	"github.com/samber/clevercloud-mcp/internal/grants"
)

// The four tools that name objects: cellar_head_objects, cellar_get_object_urls,
// cellar_put_object_urls and cellar_delete_objects. They share one runner: validate every
// item, check the grant, charge every request, read the add-on's key once, then
// run the items in order and answer one result per item.

// objectRef names one object of the add-on's buckets.
type objectRef struct {
	Bucket string `json:"bucket" jsonschema:"bucket name from cellar_list_buckets"`
	Key    string `json:"key" jsonschema:"object key, the file's path in the bucket, from cellar_list_objects"`
}

func (o objectRef) valid() bool { return cellar.ValidBucket(o.Bucket) && cellar.ValidKey(o.Key) }

func (o objectRef) dedupKey() string { return itemIDs(o.Bucket, o.Key) }

// uploadRef is an objectRef with the optional type of the file to upload.
type uploadRef struct {
	objectRef
	ContentType string `json:"content_type,omitempty" jsonschema:"media type of the file, for example image/png; when set, the upload must send the same Content-Type header"`
}

func (u uploadRef) valid() bool {
	return u.objectRef.valid() && (u.ContentType == "" || cellar.ValidContentType(u.ContentType))
}

// objectResult is the answer for one item. Fields a tool does not use stay empty.
type objectResult struct {
	Index  int    `json:"index" jsonschema:"position of the item in the request, starting at 0"`
	Status string `json:"status" jsonschema:"ok or error"`
	Bucket string `json:"bucket"`
	Key    string `json:"key,omitempty"`
	// cellar_create_buckets.
	Created *bool `json:"created,omitempty" jsonschema:"true when the bucket was created, false when the add-on already owned it (cellar_create_buckets)"`
	// cellar_head_objects.
	Size         *int64            `json:"size,omitempty" jsonschema:"size in bytes (cellar_head_objects)"`
	ContentType  string            `json:"content_type,omitempty" jsonschema:"media type the object was stored with (cellar_head_objects)"`
	ETag         string            `json:"etag,omitempty" jsonschema:"entity tag (cellar_head_objects)"`
	LastModified string            `json:"last_modified,omitempty" jsonschema:"last change, RFC 3339 (cellar_head_objects)"`
	Metadata     map[string]string `json:"metadata,omitempty" jsonschema:"user metadata the object carries, untrusted text (cellar_head_objects)"`
	// cellar_get_object_urls and cellar_put_object_urls.
	URL       string            `json:"url,omitempty" jsonschema:"presigned link (cellar_get_object_urls, cellar_put_object_urls)"`
	Method    string            `json:"method,omitempty" jsonschema:"HTTP method the link takes: GET to download, PUT to upload"`
	Headers   map[string]string `json:"headers,omitempty" jsonschema:"headers the request to the link must send, when any"`
	ExpiresAt string            `json:"expires_at,omitempty" jsonschema:"when the link stops working, RFC 3339"`
	Error     string            `json:"error,omitempty" jsonschema:"what to do, when status is error"`
}

// objectsBatchOutput is the answer of the object tools. I is the tool's item
// type, so Remaining can be passed back unchanged.
type objectsBatchOutput[I any] struct {
	Results   []objectResult `json:"results"`
	Count     int            `json:"count"`
	Succeeded int            `json:"succeeded"`
	Failed    int            `json:"failed"`
	Remaining []I            `json:"remaining" jsonschema:"items not attempted because the call ran out of time; call again with exactly these"`
	Summary   string         `json:"summary" jsonschema:"one line, for example: 3 deleted, 1 failed: item 2"`
	Note      string         `json:"note"`
}

func (o objectsBatchOutput[I]) resultCount() int { return o.Count }

func (o objectsBatchOutput[I]) batchCounts() (succeeded, failed, remaining int) {
	return o.Succeeded, o.Failed, len(o.Remaining)
}

// objectBatch describes one object tool to runObjects.
type objectBatch[I any] struct {
	// verb is the past participle of the summary ("deleted").
	verb string
	note string
	// maxItems bounds the items of one call.
	maxItems int
	class    grants.Class
	// requests is how many requests to Cellar one item makes: 0 for a link, which
	// is signed here.
	requests int
	// object returns the object an item names, for the result and the duplicate check.
	object func(I) objectRef
	// valid reports whether the item has the shape the tool accepts.
	valid func(I) bool
	// refusal is the message of a call whose items do not fit the tool; empty
	// uses the one of the object tools.
	refusal string
	// run does the item's work and fills the fields of its own result.
	run func(ctx context.Context, creds cellar.Credentials, it I, res *objectResult) error
}

// badObjects is the refusal of a call whose items do not fit the tool.
func badObjects(maxItems int) string {
	return fmt.Sprintf(`invalid input: give %d to %d items, each with a bucket name from cellar_list_buckets and an object key from cellar_list_objects (no empty key, no . or .. segment, no control character); `+
		`example: {"organisation_id":"orga_...","addon_id":"addon_...","items":[{"bucket":"my-bucket","key":"dir/file.txt"}]}`, minBatchItems, maxItems)
}

// badInput is the refusal of a call whose items do not fit the tool.
func (bt objectBatch[I]) badInput() string {
	if bt.refusal != "" {
		return bt.refusal
	}

	return badObjects(bt.maxItems)
}

// runObjects validates and runs an object tool. The whole call is refused, before
// anything is charged or sent, for a bad item or an item the grant refuses.
func runObjects[I any](ctx context.Context, s *Server, c *clever.UserClient, arg cellarArg, bt objectBatch[I], items []I) (objectsBatchOutput[I], error) {
	var zero objectsBatchOutput[I]

	if err := arg.valid(); err != nil {
		return zero, err
	}

	if n := len(items); n < minBatchItems || n > bt.maxItems {
		return zero, newToolError(bt.badInput())
	}

	for _, it := range items {
		if !bt.valid(it) {
			return zero, newToolError(bt.badInput())
		}
	}

	if err := arg.preflight(ctx, bt.class); err != nil {
		return zero, err
	}

	firstOf := firstItems(items, func(it I) string { return bt.object(it).dedupKey() })

	unique := 0

	for i, f := range firstOf {
		if f == i {
			unique++
		}
	}

	// The key read and every request to Cellar are paid before the first starts. A
	// duplicate sends nothing and pays nothing.
	creds, err := arg.credentials(ctx, c, bt.class, unique*bt.requests, true)
	if err != nil {
		return zero, err
	}

	timer := newFanOutTimer(s.deps.clock)

	reserve := cellarItemReserve
	if bt.requests == 0 {
		reserve = 0
	}

	// fn never returns an error: an item's failure is its own result.
	results, _ := runFanOut(ctx, timer, reserve, len(items), func(i int) (objectResult, error) {
		return runObjectItem(ctx, bt, creds, i, items[i], firstOf[i]), nil
	})

	return finishObjects(ctx, bt, items, results), nil
}

// runObjectItem runs one item, or reports why it did not run.
func runObjectItem[I any](ctx context.Context, bt objectBatch[I], creds cellar.Credentials, i int, it I, first int) objectResult {
	obj := bt.object(it)
	res := objectResult{Index: i, Bucket: obj.Bucket, Key: obj.Key}

	switch {
	case first != i:
		res.Status, res.Error = statusItemError, msgItemDuplicatePrefix+strconv.Itoa(first)

		return res
	case ctx.Err() != nil:
		res.Status, res.Error = statusItemError, msgItemNotAttempted

		return res
	}

	if err := bt.run(ctx, creds, it, &res); err != nil {
		return objectResult{Index: i, Status: statusItemError, Bucket: obj.Bucket, Key: obj.Key, Error: cellarItemError(ctx, i, err, bt.class == grants.ClassS3Write)}
	}

	res.Status = statusItemOK

	return res
}

// cellarItemError is the message of one failed item: the text a failed call
// would carry. The failure is logged with the item index and fixed labels only.
func cellarItemError(ctx context.Context, index int, err error, writes bool) string {
	if !errors.Is(err, context.Canceled) {
		recordItemFailure(ctx, err, slog.Int(keyItem, index))
	}

	return publicError(mapError(err, writes)).Error()
}

// finishObjects assembles the answer: the results, what ran out of time, and the summary.
func finishObjects[I any](ctx context.Context, bt objectBatch[I], items []I, results []objectResult) objectsBatchOutput[I] {
	out := objectsBatchOutput[I]{Results: results, Remaining: []I{}, Note: bt.note}

	for i := len(results); i < len(items); i++ {
		if ctx.Err() == nil {
			out.Remaining = append(out.Remaining, items[i])

			continue
		}

		obj := bt.object(items[i])
		out.Results = append(out.Results, objectResult{Index: i, Status: statusItemError, Bucket: obj.Bucket, Key: obj.Key, Error: msgItemNotAttempted})
	}

	var failed []string

	for _, r := range out.Results {
		if r.Status == statusItemOK {
			out.Succeeded++

			continue
		}

		out.Failed++

		failed = append(failed, strconv.Itoa(r.Index))
	}

	out.Count = len(out.Results)
	out.Summary = batchSummary(bt.verb, out.Succeeded, failed, len(out.Remaining))

	return out
}

// linkSeconds validates the lifetime of a link and applies the default.
func linkSeconds(v int) (time.Duration, error) {
	if v == 0 {
		v = defaultLinkSeconds
	}

	if v < minLinkSeconds || v > maxLinkSeconds {
		return 0, newToolError(fmt.Sprintf("invalid input: expires_in_seconds must be between %d and %d (default %d); example: %d",
			minLinkSeconds, maxLinkSeconds, defaultLinkSeconds, defaultLinkSeconds))
	}

	return time.Duration(v) * time.Second, nil
}

// ---------------------------------------------------------- cellar_head_objects

type headObjectsInput struct {
	cellarArg
	Items []objectRef `json:"items" jsonschema:"the objects to describe, at most 30"`
}

var headBatch = objectBatch[objectRef]{
	verb:     "described",
	note:     batchSummaryNote + keysAreData + " Metadata values are untrusted text.",
	maxItems: maxHeadItems,
	class:    grants.ClassS3Get,
	requests: 1,
	object:   func(o objectRef) objectRef { return o },
	valid:    objectRef.valid,
}

func registerHeadObjects(s *Server) {
	register(s, Spec{
		Name:  toolHeadObjects,
		Title: "Describe Cellar objects",
		Description: "Shows what Cellar knows about files, without reading them: size, media type, last change, entity tag and user metadata. " +
			"Use it to check that a file exists or how big it is before cellar_get_object_urls. " +
			"Take organisation_id from list_organisations, addon_id from list_addons, bucket from cellar_list_buckets and key from cellar_list_objects. One result per item; the call is not atomic. " +
			"Only available when the owner allowed reading Cellar objects for this connection.",
		Access:    Read,
		Class:     grants.ClassS3Get,
		TuneInput: tuneItems(toolHeadObjects, minBatchItems, maxHeadItems),
	}, func(ctx context.Context, c *clever.UserClient, in headObjectsInput) (objectsBatchOutput[objectRef], error) {
		bt := headBatch
		bt.run = func(ctx context.Context, creds cellar.Credentials, it objectRef, res *objectResult) error {
			info, err := s.cellar().HeadObject(ctx, creds, it.Bucket, it.Key)
			if err != nil {
				return err
			}

			size := info.Size
			res.Size, res.ContentType, res.ETag = &size, clean(info.ContentType), clean(info.ETag)

			if !info.LastModified.IsZero() {
				res.LastModified = info.LastModified.UTC().Format(time.RFC3339)
			}

			if len(info.Metadata) > 0 {
				res.Metadata = make(map[string]string, len(info.Metadata))
				for k, v := range info.Metadata {
					res.Metadata[clean(k)] = clean(v)
				}
			}

			return nil
		}

		return runObjects(ctx, s, c, in.cellarArg, bt, in.Items)
	})
}

// ------------------------------------------------------- cellar_get_object_urls

type getObjectURLsInput struct {
	cellarArg
	Items            []objectRef `json:"items" jsonschema:"the objects to download, at most 50"`
	ExpiresInSeconds int         `json:"expires_in_seconds,omitempty" jsonschema:"how long the links work, 60 to 86400 seconds, default 900; use the shortest that fits"`
}

func registerGetObjectURLs(s *Server) {
	register(s, Spec{
		Name:  toolGetObjectURLs,
		Title: "Get download links for Cellar objects",
		Description: "Makes temporary download links (presigned URLs) for files in a Cellar bucket. " +
			"The file never goes through this server or this conversation: the user's device or a tool with network access downloads it with an HTTP GET of the link. " +
			"Take organisation_id from list_organisations, addon_id from list_addons, bucket from cellar_list_buckets and key from cellar_list_objects. " +
			"expires_in_seconds is how long the links work. A link gives anyone who holds it the file until it expires. " +
			"The link is made without checking that the file exists; call cellar_head_objects to check. One result per item. " +
			"Only available when the owner allowed reading Cellar objects for this connection.",
		Access:          Read,
		Class:           grants.ClassS3Get,
		SensitiveOutput: true,
		TuneInput:       tuneLinkItems(toolGetObjectURLs, maxLinkItems),
	}, func(ctx context.Context, c *clever.UserClient, in getObjectURLsInput) (objectsBatchOutput[objectRef], error) {
		lifetime, err := linkSeconds(in.ExpiresInSeconds)
		if err != nil {
			return objectsBatchOutput[objectRef]{}, err
		}

		bt := objectBatch[objectRef]{
			verb:     "linked",
			note:     "Download with an HTTP GET of the url: no header and no body. " + linkWarning + " " + keysAreData,
			maxItems: maxLinkItems,
			class:    grants.ClassS3Get,
			object:   func(o objectRef) objectRef { return o },
			valid:    objectRef.valid,
			run: func(_ context.Context, creds cellar.Credentials, it objectRef, res *objectResult) error {
				return s.presign(creds, res, cellar.PresignInput{Method: cellar.MethodGet, Bucket: it.Bucket, Key: it.Key, Expires: lifetime})
			},
		}

		return runObjects(ctx, s, c, in.cellarArg, bt, in.Items)
	})
}

// presign signs a link and fills the link fields of res.
func (s *Server) presign(creds cellar.Credentials, res *objectResult, in cellar.PresignInput) error {
	link, err := s.cellar().Presign(creds, in)
	if err != nil {
		return err
	}

	res.URL, res.Method, res.Headers = link.URL, link.Method, link.Headers
	res.ExpiresAt = link.ExpiresAt.UTC().Format(time.RFC3339)

	return nil
}

// ------------------------------------------------------- cellar_put_object_urls

type putObjectURLsInput struct {
	cellarArg
	Items            []uploadRef `json:"items" jsonschema:"the objects to upload, at most 50; an existing object with the same key is replaced"`
	ExpiresInSeconds int         `json:"expires_in_seconds,omitempty" jsonschema:"how long the links work, 60 to 86400 seconds, default 900; use the shortest that fits"`
}

func registerPutObjectURLs(s *Server) {
	register(s, Spec{
		Name:  toolPutObjectURLs,
		Title: "Get upload links for Cellar objects",
		Description: "Makes temporary upload links (presigned URLs) to put files into a Cellar bucket. " +
			"The file never goes through this server or this conversation: the user's device or a tool with network access uploads it with an HTTP PUT of the raw file bytes to the link, with the headers the result lists, if any. " +
			"Uploading to a key that exists replaces that file: say so and wait for the user's go-ahead when the key may exist (cellar_list_objects or cellar_head_objects tell). " +
			"Take organisation_id from list_organisations, addon_id from list_addons and bucket from cellar_list_buckets; key is the new file's path. " +
			"Set content_type to sign the file's media type: the upload must then send the same Content-Type header. " +
			"expires_in_seconds is how long the links work. A link lets anyone who holds it write that key until it expires. One result per item. " +
			"Only available when the owner allowed uploading and deleting Cellar objects for this connection, with read-write access.",
		Access:          Destroy,
		Class:           grants.ClassS3Write,
		SensitiveOutput: true,
		TuneInput:       tuneLinkItems(toolPutObjectURLs, maxLinkItems),
	}, func(ctx context.Context, c *clever.UserClient, in putObjectURLsInput) (objectsBatchOutput[uploadRef], error) {
		lifetime, err := linkSeconds(in.ExpiresInSeconds)
		if err != nil {
			return objectsBatchOutput[uploadRef]{}, err
		}

		bt := objectBatch[uploadRef]{
			verb:     "linked",
			note:     "Upload with an HTTP PUT whose body is the raw file bytes, to the url, with the headers listed in the result. Do not send the file through this server. " + linkWarning + " " + keysAreData,
			maxItems: maxLinkItems,
			class:    grants.ClassS3Write,
			object:   func(u uploadRef) objectRef { return u.objectRef },
			valid:    uploadRef.valid,
			run: func(_ context.Context, creds cellar.Credentials, it uploadRef, res *objectResult) error {
				return s.presign(creds, res, cellar.PresignInput{
					Method: cellar.MethodPut, Bucket: it.Bucket, Key: it.Key, Expires: lifetime, ContentType: it.ContentType,
				})
			},
		}

		return runObjects(ctx, s, c, in.cellarArg, bt, in.Items)
	})
}

// ------------------------------------------------------- cellar_delete_objects

type deleteObjectsInput struct {
	cellarArg
	Items []objectRef `json:"items" jsonschema:"the objects to delete for good, at most 8"`
}

var deleteObjectBatch = objectBatch[objectRef]{
	verb: "deleted",
	note: batchSummaryNote + "A deleted file is gone for good unless the bucket keeps versions; deleting a key that does not exist also succeeds. " + keysAreData,
	// Each delete is one request to Cellar.
	maxItems: maxDeleteObjectItems,
	class:    grants.ClassS3Write,
	requests: 1,
	object:   func(o objectRef) objectRef { return o },
	valid:    objectRef.valid,
}

func registerDeleteObjects(s *Server) {
	register(s, Spec{
		Name:  toolDeleteObjects,
		Title: "Delete Cellar objects",
		Description: "Deletes files from a Cellar bucket for good. Use it only when the user asks to delete or remove files. " +
			"This cannot be undone: name every file you will delete, with its bucket and key from cellar_list_objects, and wait for the user's explicit go-ahead before calling. " +
			"One result per item; the call is not atomic, and deleting a key that does not exist also succeeds. Take organisation_id from list_organisations and addon_id from list_addons. " +
			"Only available when the owner allowed uploading and deleting Cellar objects for this connection, with read-write access.",
		Access:    Destroy,
		Class:     grants.ClassS3Write,
		TuneInput: tuneItems(toolDeleteObjects, minBatchItems, maxDeleteObjectItems),
	}, func(ctx context.Context, c *clever.UserClient, in deleteObjectsInput) (objectsBatchOutput[objectRef], error) {
		bt := deleteObjectBatch
		bt.run = func(ctx context.Context, creds cellar.Credentials, it objectRef, _ *objectResult) error {
			return s.cellar().DeleteObject(ctx, creds, it.Bucket, it.Key)
		}

		return runObjects(ctx, s, c, in.cellarArg, bt, in.Items)
	})
}

// ------------------------------------------------------ cellar_create_buckets

// bucketRef names a bucket to create.
type bucketRef struct {
	Bucket string `json:"bucket" jsonschema:"name of the bucket to create: 3 to 63 lower-case letters, digits, hyphens or dots"`
}

type createBucketsInput struct {
	cellarArg
	Items []bucketRef `json:"items" jsonschema:"the buckets to create, at most 8"`
}

// badBuckets is the refusal of a call whose items are not bucket names.
var badBuckets = fmt.Sprintf(`invalid input: give %d to %d items, each with a bucket name of 3 to 63 lower-case letters, digits, hyphens or dots, starting and ending with a letter or a digit; `+
	`example: {"organisation_id":"orga_...","addon_id":"addon_...","items":[{"bucket":"my-new-bucket"}]}`, minBatchItems, maxCreateBucketItems)

var createBucketBatch = objectBatch[bucketRef]{
	verb: "created",
	note: batchSummaryNote + "Bucket names are shared by every Cellar account: a taken name fails and another must be chosen. " +
		"A bucket the add-on already owned counts as done, with created false. " +
		"The new bucket needs no further permission: this connection reaches every bucket of the add-ons it selected. " + keysAreData,
	// Each creation is one request to Cellar.
	maxItems: maxCreateBucketItems,
	class:    grants.ClassS3Write,
	requests: 1,
	refusal:  badBuckets,
	object:   func(b bucketRef) objectRef { return objectRef{Bucket: b.Bucket} },
	valid:    func(b bucketRef) bool { return cellar.ValidBucket(b.Bucket) },
}

func registerCreateBuckets(s *Server) {
	register(s, Spec{
		Name:  toolCreateBuckets,
		Title: "Create Cellar buckets",
		Description: "Creates buckets in a Cellar add-on (Clever Cloud's S3-compatible object storage), which must exist already: create_addons makes the add-on. " +
			"Use it when the user asks for a new bucket, then cellar_put_object_urls to upload files into it. " +
			"Bucket names are shared by every Cellar account, so a common name is often taken: the item then fails, and another name must be chosen. A bucket the add-on already owns is not an error. " +
			"A new bucket is empty and private. Take organisation_id from list_organisations and addon_id from list_addons, a Cellar add-on (provider cellar-addon). " +
			"One result per item; the call is not atomic. " +
			"Only available when the owner allowed uploading and deleting Cellar objects for this connection, with read-write access.",
		Access:    Write,
		Class:     grants.ClassS3Write,
		TuneInput: tuneItems(toolCreateBuckets, minBatchItems, maxCreateBucketItems),
	}, func(ctx context.Context, c *clever.UserClient, in createBucketsInput) (objectsBatchOutput[bucketRef], error) {
		bt := createBucketBatch
		bt.run = func(ctx context.Context, creds cellar.Credentials, it bucketRef, res *objectResult) error {
			created, err := s.cellar().CreateBucket(ctx, creds, it.Bucket)
			if err != nil {
				return err
			}

			res.Created = &created

			return nil
		}

		return runObjects(ctx, s, c, in.cellarArg, bt, in.Items)
	})
}
