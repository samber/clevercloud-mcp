package dbquery

import (
	"strings"
	"unicode"
)

// readKeywords are the first keywords a read-mode MySQL statement may start with.
// PostgreSQL does not use them: its read-only user and READ ONLY transaction are
// the guard, and a keyword list would only refuse harmless forms.
var readKeywords = map[string]bool{
	"SELECT": true, "SHOW": true, "DESCRIBE": true, "DESC": true, "EXPLAIN": true,
	"WITH": true, "VALUES": true, "TABLE": true,
}

// fileKeywords never appear in a read-mode statement: they write or read server files.
var fileKeywords = map[string]bool{"OUTFILE": true, "DUMPFILE": true, "LOAD_FILE": true}

// sqlTokens splits a statement into its words, with quoted text, quoted names and
// comments left out, and reports whether a semicolon stands outside them before
// the end. The scan never fails: an unterminated quote ends the statement.
func sqlTokens(q string) (words []string, extraSemicolon bool) {
	var cur strings.Builder

	flush := func() {
		if cur.Len() > 0 {
			words = append(words, strings.ToUpper(cur.String()))
			cur.Reset()
		}
	}

	rs := []rune(q)

	for i := 0; i < len(rs); i++ {
		if next, skipped := skipNonCode(rs, i); skipped {
			flush()

			i = next

			continue
		}

		r := rs[i]

		switch {
		case r == ';':
			flush()

			if restHasStatement(rs[i+1:]) {
				extraSemicolon = true
			}

			return words, extraSemicolon
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			cur.WriteRune(r)
		default:
			flush()
		}
	}

	flush()

	return words, false
}

// skipNonCode returns the index of the last rune of the quoted text or comment
// that starts at i, and true; false when rs[i] starts neither.
func skipNonCode(rs []rune, i int) (int, bool) {
	r := rs[i]

	switch {
	case r == '\'' || r == '"' || r == '`':
		return skipQuoted(rs, i), true
	case r == '#':
		return skipLine(rs, i), true
	case r == '-' && i+1 < len(rs) && rs[i+1] == '-' && (i+2 >= len(rs) || unicode.IsSpace(rs[i+2])):
		return skipLine(rs, i), true
	case r == '/' && i+1 < len(rs) && rs[i+1] == '*':
		return skipBlockComment(rs, i), true
	default:
		return i, false
	}
}

// skipQuoted returns the index of the closing quote of the text opened at i,
// honouring a doubled quote and a backslash escape; or the end of the text.
func skipQuoted(rs []rune, i int) int {
	q := rs[i]

	for j := i + 1; j < len(rs); j++ {
		switch {
		case rs[j] == '\\' && q != '`':
			j++
		case rs[j] == q && j+1 < len(rs) && rs[j+1] == q:
			j++
		case rs[j] == q:
			return j
		}
	}

	return len(rs)
}

func skipLine(rs []rune, i int) int {
	for j := i; j < len(rs); j++ {
		if rs[j] == '\n' {
			return j
		}
	}

	return len(rs)
}

func skipBlockComment(rs []rune, i int) int {
	for j := i + 2; j+1 < len(rs); j++ {
		if rs[j] == '*' && rs[j+1] == '/' {
			return j + 1
		}
	}

	return len(rs)
}

// restHasStatement reports whether anything but space, comments and semicolons
// follows: a second statement.
func restHasStatement(rs []rune) bool {
	words, extra := sqlTokens(string(rs))

	return len(words) > 0 || extra
}

// checkSQLText refuses text that cannot be one statement: empty, too long, with a
// second statement or a NUL byte.
func checkSQLText(q string) error {
	switch {
	case strings.TrimSpace(q) == "":
		return invalid("the statement is empty; pass one SQL statement, for example: {\"sql\":\"SELECT 1\"}")
	case len(q) > maxQueryBytes:
		return invalid("the statement is longer than %d bytes", maxQueryBytes)
	case strings.ContainsRune(q, 0):
		return invalid("the statement contains a NUL byte")
	}

	if _, extra := sqlTokens(q); extra {
		return invalid("send one statement per call: a second statement follows a semicolon")
	}

	return nil
}

// checkMySQLRead is the keyword guard of a read-mode MySQL statement, on top of
// the read-only user and the READ ONLY transaction.
func checkMySQLRead(q string) error {
	words, _ := sqlTokens(q)
	if len(words) == 0 {
		return invalid("the statement is empty; pass one SQL statement, for example: {\"sql\":\"SELECT 1\"}")
	}

	if !readKeywords[words[0]] {
		return invalid("read mode runs SELECT, SHOW, DESCRIBE, EXPLAIN and WITH statements; for a change, ask the user, then call again with mode \"write\"")
	}

	for _, w := range words {
		if fileKeywords[w] {
			return invalid("read mode does not read or write server files")
		}
	}

	return nil
}

// returnsRows reports whether a MySQL statement is one that answers with rows.
func returnsRows(q string) bool {
	words, _ := sqlTokens(q)
	if len(words) == 0 {
		return false
	}

	switch words[0] {
	case "SELECT", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "WITH", "VALUES", "TABLE", "CALL", "ANALYZE", "CHECK", "OPTIMIZE", "REPAIR":
		return true
	default:
		return false
	}
}
