package auth

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultCost is the bcrypt cost Set uses when Passwords.Cost is zero.
// pgcrypto's own default (gen_salt('bf') alone) is 6, too cheap today.
const DefaultCost = 12

// MinCost is the lowest cost Set accepts.
const MinCost = 10

// dummyHash is a bcrypt hash of a random string, cost 12, checked against
// when the user does not exist, so that answer takes as long as a wrong
// password and the timing does not tell which addresses have accounts.
const dummyHash = "$2a$12$ae8VfYgJzgeUVHPVLl.I.u5QHnQzoB5Vm/LhCn3AC9hlRNVFgG.ry"

// Passwords checks and sets bcrypt passwords kept in a users table, hashed by
// Postgres itself (pgcrypto: CREATE EXTENSION IF NOT EXISTS pgcrypto).
type Passwords struct {
	Pool           *pgxpool.Pool
	Table          string // schema-qualified, e.g. "public.abcuser"
	EmailColumn    string // e.g. "email"
	PasswordColumn string // e.g. "password"
	Cost           int    // bcrypt cost for Set; 0 means DefaultCost
}

func (p Passwords) names() (table, email, password string) {
	return quoteQualified(p.Table), quoteQualified(p.EmailColumn), quoteQualified(p.PasswordColumn)
}

// Set stores a new bcrypt hash of plain for email. An unknown email is an
// error.
func (p Passwords) Set(ctx context.Context, email, plain string) error {
	cost := p.Cost
	if cost == 0 {
		cost = DefaultCost
	}
	if cost < MinCost || cost > 31 {
		return fmt.Errorf("auth: bcrypt cost %d outside %d..31", cost, MinCost)
	}
	table, emailCol, pwCol := p.names()
	tag, err := p.Pool.Exec(ctx, `UPDATE `+table+` SET `+pwCol+` = crypt($2, gen_salt('bf', $3::int)) WHERE `+emailCol+` = $1`,
		email, plain, cost)
	if err != nil {
		return fmt.Errorf("auth: set password: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("auth: no user %q", email)
	}
	return nil
}

// Check reports whether plain is email's password. An unknown email, or a
// user with no password, is false and not an error, and costs one bcrypt
// computation like any other answer, so neither the result nor its timing
// tells whether the account exists. Hashes made at another cost still check.
func (p Passwords) Check(ctx context.Context, email, plain string) (bool, error) {
	table, emailCol, pwCol := p.names()
	var ok bool
	// The stored hash, or the dummy one, goes through crypt either way; found
	// alone decides the answer.
	err := p.Pool.QueryRow(ctx, `SELECT (h.hash = crypt($2, h.hash)) AND h.found FROM (
			SELECT COALESCE(u.hash, $3) AS hash, u.hash IS NOT NULL AS found
			FROM (SELECT 1) one
			LEFT JOIN (SELECT `+pwCol+` AS hash FROM `+table+` WHERE `+emailCol+` = $1 AND `+pwCol+` IS NOT NULL LIMIT 1) u ON true
		) h`, email, plain, dummyHash).Scan(&ok)
	return ok, err
}
