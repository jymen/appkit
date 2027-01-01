// Package ident holds the schema-name rule shared by pgcore and migrate.
package ident

import "fmt"

// MaxLen is Postgres's identifier limit. A longer name is silently truncated
// by the server, so two long names could become one schema.
const MaxLen = 63

// ValidSchemaName accepts what an email address needs (letters, digits,
// . _ - + @), at most MaxLen bytes, and nothing that could affect SQL parsing.
func ValidSchemaName(name string) error {
	if name == "" {
		return fmt.Errorf("schema name is empty")
	}
	if len(name) > MaxLen {
		return fmt.Errorf("schema name exceeds %d bytes: %d", MaxLen, len(name))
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
