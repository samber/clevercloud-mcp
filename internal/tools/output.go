package tools

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxTextRunes bounds every free-text field copied from Clever Cloud (names,
	// domains, branches, env names and values): a name longer than this is noise
	// or an attempt to flood the assistant's context.
	maxTextRunes = 200
	// truncationMark ends a bounded text so the assistant knows it was cut.
	truncationMark = "…"
	// shortCommitLen is the commit length of a concise answer: enough to tell
	// commits apart, as Git itself abbreviates.
	shortCommitLen = 12
	// maxListItems caps one list of applications, add-ons or variables: a larger
	// list floods the model's context, and the truncated flag says so.
	maxListItems = 100
	// controlReplacement stands for a control character inside a bounded text, so
	// a newline cannot fake a new paragraph of instructions.
	controlReplacement = " "
	// maxCleanScanRunes bounds the runes clean reads, kept or dropped: a log
	// line can hold up to the stream's byte cap, and a run of characters clean
	// drops must not make it walk all of it for 200 shown runes.
	maxCleanScanRunes = 4096
)

// Response formats of every tool that has more to show.
const (
	formatConcise  = "concise"
	formatDetailed = "detailed"
)

// formatArg is embedded by the inputs of tools with a detailed form.
type formatArg struct {
	ResponseFormat string `json:"response_format,omitempty" jsonschema:"concise (default) or detailed"`
}

// detailed reports whether the caller asked for the detailed form. An empty
// value means concise; anything else is refused.
func (f formatArg) detailed() (bool, error) {
	switch f.ResponseFormat {
	case "", formatConcise:
		return false, nil
	case formatDetailed:
		return true, nil
	}

	return false, badInput()
}

// nonNil returns s, or an empty slice when s is nil, so a list is never JSON
// null in a tool output.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}

	return s
}

// clean returns s as valid UTF-8 without control or format characters (a
// newline, an escape sequence and a right-to-left override all become a space or
// vanish) and at most maxTextRunes runes, ending with truncationMark when cut.
// It is the only way free text from Clever Cloud reaches an output: the text is
// shown, never interpreted.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "")

	var b strings.Builder

	runes, scanned := 0, 0
	cut := false

	for _, r := range s {
		if scanned == maxCleanScanRunes {
			cut = true

			break
		}

		scanned++

		switch {
		case unicode.Is(unicode.Cf, r):
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Zl, r), unicode.Is(unicode.Zp, r):
			// Line and paragraph separators break lines in some renderers too.
			r = []rune(controlReplacement)[0]
		}

		if runes == maxTextRunes {
			cut = true

			break
		}

		b.WriteRune(r)

		runes++
	}

	out := strings.TrimSpace(b.String())
	if !cut {
		return out
	}

	// Leave room for the mark so the result never exceeds maxTextRunes.
	keep := []rune(out)
	if len(keep) >= maxTextRunes {
		keep = keep[:maxTextRunes-utf8.RuneCountInString(truncationMark)]
	}

	return strings.TrimSpace(string(keep)) + truncationMark
}

// cleanAll applies clean to each element of in.
func cleanAll(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, clean(s))
	}

	return out
}

// shortCommit abbreviates a commit id for the concise form.
func shortCommit(commit string) string {
	c := clean(commit)
	if utf8.RuneCountInString(c) <= shortCommitLen {
		return c
	}

	return string([]rune(c)[:shortCommitLen])
}

// listTrim keeps at most maxListItems of items and reports whether it cut.
func listTrim[T any](items []T) ([]T, bool) {
	if len(items) <= maxListItems {
		return nonNil(items), false
	}

	return items[:maxListItems], true
}
