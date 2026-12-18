package dbquery

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func testBuilder() *builder {
	lim := DefaultLimits()
	lim.MaxCellBytes = 16

	return newBuilder(Request{Limits: lim})
}

func TestBuilderTextCutsOnACharacterBoundary(t *testing.T) {
	t.Parallel()

	b := testBuilder()
	cell, _ := b.text(strings.Repeat("é", 20)) // 2 bytes each

	s, _ := cell.(string)
	head, _, found := strings.Cut(s, "...[cut ")

	if !found || !utf8.ValidString(head) || len(head) > 16 {
		t.Fatalf("cell = %q", s)
	}

	if len(b.notices()) == 0 {
		t.Fatal("a cut must raise a notice")
	}
}

func TestBuilderRowAndByteLimits(t *testing.T) {
	t.Parallel()

	lim := DefaultLimits()
	lim.MaxBytes = 25

	b := newBuilder(Request{Limits: lim, Rows: 3})
	if !b.add([]any{"a"}, 10) || !b.add([]any{"b"}, 10) {
		t.Fatal("two small rows must fit")
	}

	if b.add([]any{"c"}, 10) || b.truncatedBy != "bytes" {
		t.Fatalf("third row must hit the byte limit, truncatedBy = %q", b.truncatedBy)
	}

	rows := newBuilder(Request{Limits: DefaultLimits(), Rows: 1})
	rows.add([]any{1}, 1)

	if rows.add([]any{2}, 1) || rows.truncatedBy != "rows" {
		t.Fatal("the row limit must truncate")
	}
}

func TestRowsAskedNeverExceedsTheHardLimit(t *testing.T) {
	t.Parallel()

	b := newBuilder(Request{Limits: DefaultLimits(), Rows: 1_000_000})
	if b.maxRows != HardMaxRows {
		t.Fatalf("maxRows = %d, want %d", b.maxRows, HardMaxRows)
	}

	if d := newBuilder(Request{Limits: DefaultLimits()}); d.maxRows != DefaultMaxRows {
		t.Fatalf("default maxRows = %d", d.maxRows)
	}
}

func TestIntegerAndFloat(t *testing.T) {
	t.Parallel()

	if integer("42", false) != int64(42) {
		t.Error("a small integer must be a number")
	}

	if integer("9007199254740993", false) != "9007199254740993" {
		t.Error("an integer beyond 2^53 must stay text")
	}

	if integer("18446744073709551615", true) != "18446744073709551615" {
		t.Error("a large unsigned integer must stay text")
	}

	if float("1.5") != 1.5 || float("NaN") != "NaN" || float("Inf") != "Inf" {
		t.Error("floats: numbers stay numbers, NaN and Inf stay text")
	}
}

func TestJSONValueKeepsInvalidTextAsText(t *testing.T) {
	t.Parallel()

	b := testBuilder()
	if c, _ := b.jsonValue("{nope"); c != "{nope" {
		t.Errorf("invalid JSON = %#v", c)
	}
}

func TestBinaryCell(t *testing.T) {
	t.Parallel()

	b := testBuilder()
	c, _ := b.binary([]byte{0xde, 0xad})

	m, ok := c.(map[string]any)
	if !ok || m["base64"] != "3q0=" || m["bytes"] != 2 {
		t.Fatalf("cell = %#v", c)
	}
}
