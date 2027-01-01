package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jymen/appkit/pgcore"
)

// NewToken returns 32 random bytes as 64 hex characters: the secret of a
// one-shot link.
func NewToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("auth: token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ErrInvalidToken is returned for a token that is unknown, used or expired.
// The three are not told apart, so a link cannot be probed.
var ErrInvalidToken = errors.New("invalid or expired token")

// Tokens keeps one kind of one-shot link in its own table, with
// abcgodb's columns: token (primary key), email, expires_at, used_at.
//
// The token column holds the SHA-256 of the token, in hex, never the token
// itself: someone who reads the table (a backup, a replica) cannot use the
// links in it. The link carries the token; Consume hashes what it is given.
// (abcgodb stores the token itself; its links are short-lived, so switching
// to appkit only invalidates the links already mailed.)
type Tokens struct {
	Pool  *pgxpool.Pool
	Table string        // schema-qualified, e.g. "public.password_reset_tokens"
	TTL   time.Duration // how long a link works
}

func (t Tokens) table() string {
	return quoteQualified(t.Table)
}

// EnsureTable creates the table if it is missing.
func (t Tokens) EnsureTable(ctx context.Context) error {
	_, err := t.Pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+t.table()+` (
		token      TEXT        PRIMARY KEY,
		email      TEXT        NOT NULL,
		expires_at TIMESTAMPTZ NOT NULL,
		used_at    TIMESTAMPTZ
	)`)
	return err
}

// Issue makes a token for email, stores it, and returns it.
func (t Tokens) Issue(ctx context.Context, email string) (string, error) {
	token, err := NewToken()
	if err != nil {
		return "", err
	}
	_, err = t.Pool.Exec(ctx, `INSERT INTO `+t.table()+` (token, email, expires_at) VALUES ($1, $2, $3)`,
		hashToken(token), email, time.Now().UTC().Add(t.TTL))
	if err != nil {
		return "", fmt.Errorf("auth: issue token: %w", err)
	}
	return token, nil
}

// Consume marks a valid token used and returns its email; ErrInvalidToken
// otherwise. A token works once.
func (t Tokens) Consume(ctx context.Context, token string) (string, error) {
	var email string
	err := t.Pool.QueryRow(ctx, t.consumeSQL(), hashToken(token)).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalidToken
	}
	return email, err
}

// ConsumeThen marks a valid token used and runs then in the same
// transaction, so the two cannot come apart: a token spent against an
// account left inactive would lock its owner out with a dead link.
func (t Tokens) ConsumeThen(ctx context.Context, token string, then func(tx pgx.Tx, email string) error) (string, error) {
	var email string
	err := (&pgcore.DB{Pool: t.Pool}).InTx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, t.consumeSQL(), hashToken(token)).Scan(&email); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrInvalidToken
			}
			return err
		}
		return then(tx, email)
	})
	return email, err
}

func (t Tokens) consumeSQL() string {
	return `UPDATE ` + t.table() + ` SET used_at = NOW()
		WHERE token = $1 AND used_at IS NULL AND expires_at > NOW()
		RETURNING email`
}

// Issued counts the tokens ever issued for email and says when the last one
// was, so an app can cap and space resends (abcgodb: at most 3 confirmation
// links, 10 minutes apart). Zero time when none.
func (t Tokens) Issued(ctx context.Context, email string) (count int, last time.Time, err error) {
	var lastExpiry *time.Time
	err = t.Pool.QueryRow(ctx, `SELECT COUNT(*), MAX(expires_at) FROM `+t.table()+` WHERE email = $1`,
		email).Scan(&count, &lastExpiry)
	if err != nil || lastExpiry == nil {
		return count, time.Time{}, err
	}
	return count, lastExpiry.Add(-t.TTL), nil
}

// hashToken is what the table stores for a token. 32 random bytes need no
// salt and no slow hash.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// quoteQualified quotes "schema.table" as "schema"."table".
func quoteQualified(name string) string {
	for i := 0; i < len(name); i++ {
		if name[i] == '.' {
			return pgcore.QuoteIdent(name[:i]) + "." + pgcore.QuoteIdent(name[i+1:])
		}
	}
	return pgcore.QuoteIdent(name)
}
