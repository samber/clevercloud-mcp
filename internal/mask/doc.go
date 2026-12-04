// Package mask decides which environment values and log text an assistant
// may see.
//
// It guarantees that:
//   - an env value whose name contains one of the fragments in secretNameFragments
//     (case-insensitive) is replaced by [Masked];
//   - a value containing a credential URL (scheme://user:password@host, a raw
//     `/` or space in the password included), a scheme-less Go MySQL DSN
//     (user:pass@tcp(...)), a password, passwd, pwd, secret or token key=value
//     pair (JDBC query, libpq string), a PEM block or a JWT is replaced by
//     [Masked] whatever its name;
//   - every add-on env value is replaced by [Masked];
//   - a [Scrubber] removes every value noted into it, and its URL-escaped,
//     path-escaped and JSON-escaped forms (HTML-escaped or not), from the text
//     it scrubs, plus the password embedded in a noted credential URL, DSN or
//     key=value string, raw and unescaped; overlapping occurrences are masked
//     as one run, so no tail of either value is left;
//   - a [Scrubber] also removes the whitespace-trimmed form of a noted value
//     and each trimmed line of a multi-line value (\n, \r\n or \r breaks),
//     each with the same four forms; a value with more than maxLinesPerValue
//     lines registers the first ones and sets [Scrubber.Overflowed];
//   - nothing here logs or returns a value in an error: the package has no
//     logger and returns no errors.
//
// It does NOT guarantee that every secret is hidden. This is best effort:
//   - name matching misses secrets stored under a name with none of the
//     fragments (for example a variable called SESSION_DATA), and over-masks
//     a few harmless names (AUTH matches AUTHOR, SIGN matches DESIGN);
//   - the value shapes miss secrets that have none of those shapes, and mask
//     a URL holding a colon and then an @ before any slash (https://h?a=b:c@d);
//   - a [Scrubber] only knows the values it was given and ignores values
//     shorter than minScrubLen bytes, so a short secret can survive in logs;
//   - a secret re-encoded in a form not listed above (base64, hex), re-wrapped
//     at a different line width, or logged with different letter case is not
//     recognized.
//
// Callers must check [Scrubber.Overflowed] and fail closed when it is true.
package mask
