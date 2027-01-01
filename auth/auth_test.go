package auth

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestEncryptorRoundTripAndPEM(t *testing.T) {
	var e Encryptor
	if _, err := e.Encrypt([]byte("x")); err == nil {
		t.Fatal("a zero Encryptor encrypted")
	}
	if err := e.Generate(); err != nil {
		t.Fatal(err)
	}
	cipher, err := e.Encrypt([]byte("mot de passe é"))
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := e.PrivateKeyPEM()
	var again Encryptor
	if err := again.LoadPEM(priv); err != nil {
		t.Fatal(err)
	}
	plain, err := again.Decrypt(cipher)
	if err != nil || plain != "mot de passe é" {
		t.Fatalf("%q %v", plain, err)
	}
	pub, _ := e.PublicKeyPEM()
	if !strings.HasPrefix(pub, "-----BEGIN RSA PUBLIC KEY-----") || strings.HasSuffix(pub, "\n") {
		t.Fatalf("public key PEM %q", pub)
	}
	if err := again.LoadPEM("nonsense"); err == nil {
		t.Fatal("bad PEM accepted")
	}
}

func TestNewTokenIsRandomHex(t *testing.T) {
	a, _ := NewToken()
	b, _ := NewToken()
	if len(a) != 64 || a == b || strings.Trim(a, "0123456789abcdef") != "" {
		t.Fatalf("%q %q", a, b)
	}
}

func TestQuoteQualified(t *testing.T) {
	if got := quoteQualified(`public.my"tokens`); got != `"public"."my""tokens"` {
		t.Fatal(got)
	}
}

// Needs a database with pgcrypto available:
// APPKIT_TEST_DATABASE_URL=postgres://… go test ./auth/
func TestTokensAndPasswordsOnPostgres(t *testing.T) {
	url := os.Getenv("APPKIT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("APPKIT_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	const schema = `"appkit-test-auth"`
	pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
	defer pool.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
	for _, stmt := range []string{
		`CREATE SCHEMA ` + schema,
		`CREATE TABLE ` + schema + `.users (email text PRIMARY KEY, password text, active bool DEFAULT false)`,
		`INSERT INTO ` + schema + `.users (email) VALUES ('a@example.com')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	pw := Passwords{Pool: pool, Table: "appkit-test-auth.users", EmailColumn: "email", PasswordColumn: "password"}
	if err := pw.Set(ctx, "a@example.com", "secret"); err != nil {
		t.Fatal(err)
	}
	if ok, err := pw.Check(ctx, "a@example.com", "secret"); err != nil || !ok {
		t.Fatalf("right password: %v %v", ok, err)
	}
	if ok, _ := pw.Check(ctx, "a@example.com", "wrong"); ok {
		t.Fatal("wrong password accepted")
	}
	if ok, err := pw.Check(ctx, "nobody@example.com", "secret"); ok || err != nil {
		t.Fatalf("unknown user: %v %v", ok, err)
	}
	var stored string
	pool.QueryRow(ctx, `SELECT password FROM `+schema+`.users WHERE email = 'a@example.com'`).Scan(&stored)
	if !strings.HasPrefix(stored, "$2a$12$") {
		t.Fatalf("hash %q is not bcrypt cost 12", stored)
	}
	if err := (Passwords{Pool: pool, Table: pw.Table, EmailColumn: "email", PasswordColumn: "password", Cost: 4}).Set(ctx, "a@example.com", "x"); err == nil {
		t.Fatal("cost 4 accepted")
	}
	// A legacy cost-6 hash (pgcrypto's default) checks, then is rehashed.
	pool.Exec(ctx, `UPDATE `+schema+`.users SET password = crypt('secret', gen_salt('bf')) WHERE email = 'a@example.com'`)
	if ok, err := pw.Check(ctx, "a@example.com", "secret"); err != nil || !ok {
		t.Fatalf("legacy hash: %v %v", ok, err)
	}
	pool.QueryRow(ctx, `SELECT password FROM `+schema+`.users WHERE email = 'a@example.com'`).Scan(&stored)
	if !strings.HasPrefix(stored, "$2a$12$") {
		t.Fatalf("not rehashed: %q", stored)
	}
	if ok, _ := pw.Check(ctx, "a@example.com", "secret"); !ok {
		t.Fatal("rehashed password no longer checks")
	}
	// An unknown user takes about as long as a wrong password (one bcrypt).
	start := time.Now()
	pw.Check(ctx, "a@example.com", "wrong")
	known := time.Since(start)
	start = time.Now()
	pw.Check(ctx, "nobody@example.com", "wrong")
	unknown := time.Since(start)
	if unknown < known/3 {
		t.Fatalf("unknown user answered in %v, a wrong password in %v", unknown, known)
	}
	if err := pw.Set(ctx, "nobody@example.com", "x"); err == nil {
		t.Fatal("set on an unknown user")
	}

	tokens := Tokens{Pool: pool, Table: "appkit-test-auth.tokens", TTL: time.Hour}
	if err := tokens.EnsureTable(ctx); err != nil {
		t.Fatal(err)
	}
	tok, err := tokens.Issue(ctx, "a@example.com")
	if err != nil {
		t.Fatal(err)
	}
	var inTable int
	pool.QueryRow(ctx, `SELECT COUNT(*) FROM `+schema+`.tokens WHERE token = $1`, tok).Scan(&inTable)
	if inTable != 0 {
		t.Fatal("the raw token is stored")
	}
	if email, err := tokens.Consume(ctx, tok); err != nil || email != "a@example.com" {
		t.Fatalf("consume: %q %v", email, err)
	}
	if _, err := tokens.Consume(ctx, tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("second consume: %v", err)
	}

	// ConsumeThen: activation and spending commit together, or neither does.
	tok2, _ := tokens.Issue(ctx, "a@example.com")
	_, err = tokens.ConsumeThen(ctx, tok2, func(pgx.Tx, string) error { return errors.New("mail down") })
	if err == nil {
		t.Fatal("then's error lost")
	}
	email, err := tokens.ConsumeThen(ctx, tok2, func(tx pgx.Tx, email string) error {
		_, err := tx.Exec(ctx, `UPDATE `+schema+`.users SET active = true WHERE email = $1`, email)
		return err
	})
	if err != nil || email != "a@example.com" {
		t.Fatalf("token not usable after a rolled-back try: %q %v", email, err)
	}
	var active bool
	pool.QueryRow(ctx, `SELECT active FROM `+schema+`.users WHERE email = 'a@example.com'`).Scan(&active)
	if !active {
		t.Fatal("not activated")
	}

	expired := Tokens{Pool: pool, Table: tokens.Table, TTL: -time.Minute}
	old, _ := expired.Issue(ctx, "a@example.com")
	if _, err := tokens.Consume(ctx, old); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired token: %v", err)
	}
	if n, last, err := tokens.Issued(ctx, "a@example.com"); err != nil || n != 3 || last.IsZero() {
		t.Fatalf("issued %d %v %v", n, last, err)
	}
}
