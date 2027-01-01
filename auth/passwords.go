package auth

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Passwords checks and sets bcrypt passwords kept in a users table, hashed by
// Postgres itself (pgcrypto: CREATE EXTENSION IF NOT EXISTS pgcrypto).
type Passwords struct {
	Pool           *pgxpool.Pool
	Table          string // schema-qualified, e.g. "public.abcuser"
	EmailColumn    string // e.g. "email"
	PasswordColumn string // e.g. "password"
}

func (p Passwords) names() (table, email, password string) {
	return quoteQualified(p.Table), quoteQualified(p.EmailColumn), quoteQualified(p.PasswordColumn)
}

// Set stores a new bcrypt hash of plain for email. An unknown email is an
// error.
func (p Passwords) Set(ctx context.Context, email, plain string) error {
	table, emailCol, pwCol := p.names()
	tag, err := p.Pool.Exec(ctx, `UPDATE `+table+` SET `+pwCol+` = crypt($2, gen_salt('bf')) WHERE `+emailCol+` = $1`,
		email, plain)
	if err != nil {
		return fmt.Errorf("auth: set password: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("auth: no user %q", email)
	}
	return nil
}

// Check reports whether plain is email's password. An unknown email is
// false, not an error, so callers answer both the same way.
func (p Passwords) Check(ctx context.Context, email, plain string) (bool, error) {
	table, emailCol, pwCol := p.names()
	var ok bool
	err := p.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE `+emailCol+` = $1 AND `+pwCol+` = crypt($2, `+pwCol+`))`,
		email, plain).Scan(&ok)
	return ok, err
}
