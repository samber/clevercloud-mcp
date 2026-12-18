package cellar

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxKeyBytes is S3's limit on the length of an object key.
	MaxKeyBytes = 1024
	// MaxContinuationTokenBytes bounds the opaque cursor of a listing.
	MaxContinuationTokenBytes = 2048
	// maxContentTypeBytes bounds the Content-Type an upload link signs.
	maxContentTypeBytes = 255
)

// bucketPattern is a Cellar bucket name: 3 to 63 lower-case letters, digits,
// hyphens and dots, starting and ending with a letter or a digit. Cellar refuses
// underscores.
var bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

var (
	errBucket      = errors.New("bucket name must be 3 to 63 lower-case letters, digits, hyphens or dots")
	errKey         = errors.New("object key must be 1 to 1024 bytes of valid text without control characters or . and .. segments")
	errPrefix      = errors.New("prefix must be at most 1024 bytes of valid text without control characters")
	errToken       = errors.New("cursor is not one this server returned")
	errContentType = errors.New("content type must be a plain media type such as image/png")
	errExpiry      = errors.New("link lifetime out of range")
)

// ValidBucket reports whether name can be a bucket name.
func ValidBucket(name string) bool {
	return bucketPattern.MatchString(name) && !strings.Contains(name, "..")
}

// cleanText reports whether s is valid UTF-8 without control characters.
func cleanText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}

	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}

	return true
}

// ValidKey reports whether key can be an object key this server will sign: 1 to
// 1024 bytes of valid text, no control character, and no "." or ".." path
// segment (a proxy may fold one and sign a different object than the link names).
func ValidKey(key string) bool {
	if key == "" || len(key) > MaxKeyBytes || !cleanText(key) {
		return false
	}

	for seg := range strings.SplitSeq(key, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}

	return true
}

// ValidPrefix reports whether p can be a listing prefix or delimiter; empty is fine.
func ValidPrefix(p string) bool { return len(p) <= MaxKeyBytes && cleanText(p) }

// validToken reports whether t can be an S3 continuation token.
func validToken(t string) bool {
	return len(t) <= MaxContinuationTokenBytes && cleanText(t)
}

// ValidContentType accepts type/subtype with optional parameters made of plain
// token characters; it keeps header injection and odd characters out of a signed header.
func ValidContentType(ct string) bool {
	if ct == "" || len(ct) > maxContentTypeBytes {
		return false
	}

	for i := range len(ct) {
		c := ct[i]
		if c < ' ' || c > '~' {
			return false
		}
	}

	return strings.Contains(ct, "/") && !strings.ContainsAny(ct, "\r\n")
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
