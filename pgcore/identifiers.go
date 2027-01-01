package pgcore

import (
	"fmt"
	"strings"
)

// QuoteIdent renders name as a quoted SQL identifier, doubling any embedded
// double quote (as lib/pq's QuoteIdentifier does). NUL bytes cannot appear in
// an identifier and are stripped.
func QuoteIdent(name string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(name, "\x00", ""), `"`, `""`) + `"`
}

// QuoteLiteral renders text as a SQL string literal, doubling any embedded
// single quote. Prefer query parameters; this is for DDL, which takes none.
func QuoteLiteral(text string) string {
	return `'` + strings.ReplaceAll(strings.ReplaceAll(text, "\x00", ""), `'`, `''`) + `'`
}

// MaxIdentLen is Postgres's identifier limit. A longer name is silently
// truncated by the server, so two long names could become one schema.
const MaxIdentLen = 63

// ValidSchemaName reports whether name may be a per-tenant schema. The set is
// what an email address needs (letters, digits, . _ - + @) and nothing that
// could affect SQL parsing, so a schema can be named after an account. It does
// not validate email syntax: that belongs at signup.
//
// Quoting alone is safe at any one call site, but a schema name travels far
// from where it enters; refusing a hostile name at creation is what keeps the
// other call sites honest.
func ValidSchemaName(name string) error {
	if name == "" {
		return fmt.Errorf("schema name is empty")
	}
	if len(name) > MaxIdentLen {
		return fmt.Errorf("schema name exceeds %d bytes: %d", MaxIdentLen, len(name))
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '.', r == '_', r == '-', r == '+', r == '@':
		default:
			return fmt.Errorf("schema name contains a disallowed character %q", r)
		}
	}
	return nil
}
