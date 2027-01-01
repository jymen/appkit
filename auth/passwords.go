package auth

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultCost is the bcrypt cost Set uses when Passwords.Cost is zero.
// pgcrypto's own default (gen_salt('bf') alone) is 6, too cheap today.
const DefaultCost = 12

// MinCost is the lowest cost Set accepts.
const MinCost = 10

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
	cost, err := p.cost()
	if err != nil {
		return err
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

func (p Passwords) cost() (int, error) {
	cost := p.Cost
	if cost == 0 {
		cost = DefaultCost
	}
	if cost < MinCost || cost > 31 {
		return 0, fmt.Errorf("auth: bcrypt cost %d outside %d..31", cost, MinCost)
	}
	return cost, nil
}

// Check reports whether plain is email's password. An unknown email, or a
// user with no password, is false and not an error, and costs one bcrypt
// computation at the configured cost, checked against a fresh salt, so
// neither the result nor its timing tells whether the account exists.
//
// A stored hash made at a lower cost than the configured one (an older
// pgcrypto default, say) still checks, and is rehashed at the configured
// cost on that successful check, so old cheap hashes disappear as users
// log in. Until they have, such an account answers faster than an unknown
// one: rate-limit logins.
func (p Passwords) Check(ctx context.Context, email, plain string) (bool, error) {
	cost, err := p.cost()
	if err != nil {
		return false, err
	}
	table, emailCol, pwCol := p.names()
	var ok bool
	var stored *string
	// The stored hash, or a fresh salt at the configured cost, goes through
	// crypt either way; found alone decides the answer.
	err = p.Pool.QueryRow(ctx, `SELECT (h.hash = crypt($2, h.hash)) AND h.found, CASE WHEN h.found THEN h.hash END FROM (
			SELECT COALESCE(u.hash, gen_salt('bf', $3::int)) AS hash, u.hash IS NOT NULL AS found
			FROM (SELECT 1) one
			LEFT JOIN (SELECT `+pwCol+` AS hash FROM `+table+` WHERE `+emailCol+` = $1 AND `+pwCol+` IS NOT NULL LIMIT 1) u ON true
		) h`, email, plain, cost).Scan(&ok, &stored)
	if err != nil || !ok {
		return false, err
	}
	if stored != nil && hashCost(*stored) < cost {
		// Only if the hash is still the one just checked: a password changed
		// in between must not be overwritten with the old one. No row
		// updated, or a failed update, leaves a hash that still works.
		_, _ = p.Pool.Exec(ctx, `UPDATE `+table+` SET `+pwCol+` = crypt($2, gen_salt('bf', $3::int))
			WHERE `+emailCol+` = $1 AND `+pwCol+` = $4`, email, plain, cost, *stored)
	}
	return true, nil
}

// hashCost reads the cost of a bcrypt hash ($2a$12$…), 0 if unreadable.
func hashCost(hash string) int {
	if len(hash) < 7 || hash[0] != '$' || hash[3] != '$' || hash[6] != '$' {
		return 0
	}
	cost, err := strconv.Atoi(hash[4:6])
	if err != nil {
		return 0
	}
	return cost
}
