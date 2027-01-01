package pgcore

import (
	"strings"

	"github.com/jymen/appkit/internal/ident"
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
const MaxIdentLen = ident.MaxLen

// ValidSchemaName reports whether name may be a per-tenant schema. The set is
// what an email address needs (letters, digits, . _ - + @) and nothing that
// could affect SQL parsing, so a schema can be named after an account. It does
// not validate email syntax: that belongs at signup.
//
// Quoting alone is safe at any one call site, but a schema name travels far
// from where it enters; refusing a hostile name at creation is what keeps the
// other call sites honest.
func ValidSchemaName(name string) error { return ident.ValidSchemaName(name) }
