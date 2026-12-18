package dbquery

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// maxSafeInt is the largest integer a JSON number carries exactly in the
	// double-precision numbers most clients read: 2^53.
	maxSafeInt = 1 << 53
	// maxBytesCell cuts the base64 of a binary cell: raw bytes are rarely
	// readable, and a few hundred show what the value is.
	maxBytesCell = 1 << 10
	// keyBase64 and keyBytes are the keys of a binary cell.
	keyBase64 = "base64"
	keyBytes  = "bytes"
	keyCut    = "cut"
)

// builder collects the rows of one result under the limits of a call.
type builder struct {
	lim      Limits
	maxRows  int
	rows     [][]any
	size     int
	cellsCut int

	truncated   bool
	truncatedBy string
}

func newBuilder(req Request) *builder {
	maxRows := req.Rows
	if maxRows <= 0 {
		maxRows = DefaultMaxRows
	}

	if maxRows > req.Limits.MaxRows {
		maxRows = req.Limits.MaxRows
	}

	return &builder{lim: req.Limits, maxRows: maxRows, rows: [][]any{}}
}

// full reports whether the row limit is reached: the caller reads one row more to
// know whether the result is truncated, and stops.
func (b *builder) full() bool { return len(b.rows) >= b.maxRows }

// add keeps a row; it reports false when the result is complete: the row limit
// was reached before this row, or the byte limit would be.
func (b *builder) add(row []any, size int) bool {
	if b.full() {
		b.truncated, b.truncatedBy = true, "rows"

		return false
	}

	if b.size+size > b.lim.MaxBytes {
		b.truncated, b.truncatedBy = true, "bytes"

		return false
	}

	b.size += size
	b.rows = append(b.rows, row)

	return true
}

func (b *builder) notices() []string {
	out := []string{}

	if b.cellsCut > 0 {
		out = append(out, fmt.Sprintf("%d values were cut at %d bytes; select a part of them (substring, left) to read the rest", b.cellsCut, b.lim.MaxCellBytes))
	}

	switch b.truncatedBy {
	case "rows":
		out = append(out, "more rows exist: add a LIMIT and OFFSET, or a WHERE, to read the next ones")
	case "bytes":
		out = append(out, fmt.Sprintf("the result reached %d bytes: select fewer columns or rows", b.lim.MaxBytes))
	}

	return out
}

// text returns s as a cell, cut at the limit on a character boundary.
func (b *builder) text(s string) (cell any, size int) {
	if len(s) <= b.lim.MaxCellBytes {
		return s, len(s)
	}

	cut := b.lim.MaxCellBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	b.cellsCut++

	return s[:cut] + fmt.Sprintf(cutMarkerFormat, len(s)-cut), cut + len(cutMarkerFormat)
}

// binary returns raw bytes as a cell: base64 with the byte count.
func (b *builder) binary(raw []byte) (cell any, size int) {
	shown := raw
	cutHere := false

	if len(shown) > maxBytesCell {
		shown, cutHere = shown[:maxBytesCell], true
	}

	enc := base64.StdEncoding.EncodeToString(shown)
	m := map[string]any{keyBase64: enc, keyBytes: len(raw)}

	if cutHere {
		m[keyCut] = true
	}

	return m, len(enc) + len(keyBase64) + len(keyBytes)
}

// integer returns a decimal integer given as text: a number when a JSON number
// carries it exactly, else the text.
func integer(s string, unsigned bool) any {
	if unsigned {
		if n, err := strconv.ParseUint(s, 10, 64); err == nil && n <= maxSafeInt {
			return n
		}

		return s
	}

	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= -maxSafeInt && n <= maxSafeInt {
		return n
	}

	return s
}

// float returns a floating-point value given as text: a number, or the text for
// NaN and the infinities, which JSON cannot hold.
func float(s string) any {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return s
	}

	return f
}

// jsonValue returns a JSON document given as text, nested; text that does not parse stays text.
func (b *builder) jsonValue(s string) (cell any, size int) {
	if len(s) > b.lim.MaxCellBytes {
		return b.text(s)
	}

	dec := json.NewDecoder(bytes.NewReader([]byte(s)))
	dec.UseNumber()

	var v any
	if err := dec.Decode(&v); err != nil {
		return b.text(s)
	}

	return v, len(s)
}
