// Package cellar talks to Clever Cloud's Cellar object storage, the S3-compatible
// add-on, with credentials the caller read from the add-on's environment.
//
// It is the second egress of the server besides the Clever Cloud API (see
// internal/clever). It never moves a file: it lists buckets and objects, reads an
// object's metadata, deletes an object, and signs links (presigned URLs) that let
// the user's own device download or upload a file straight to Cellar. Nothing
// here checks a grant: the caller has already checked the connection's grant
// before it holds Credentials (clever.UserClient.CellarCredentials), and holds
// them for one tool call only.
//
// Requests use path-style addressing and AWS Signature Version 4 with the
// region name "default", as Clever Cloud's documentation shows for its SDK
// examples. Every host is checked against the Clever Cloud domains before a
// request is built, so an add-on environment cannot point the server elsewhere.
package cellar
