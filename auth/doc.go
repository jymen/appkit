// Package auth holds the account pieces an app with passwords needs:
//
//   - Encryptor: an RSA key pair; the browser encrypts the password with the
//     public key (RSA-OAEP, SHA-256) so it never crosses the wire in clear,
//     even behind TLS-terminating proxies.
//   - NewToken and Tokens: one-shot links (password reset, signup
//     confirmation), stored with an expiry and consumed once.
//   - Passwords: bcrypt hashes kept by Postgres (pgcrypto's crypt and
//     gen_salt('bf')), checked in SQL.
//
// Copied from abcgodb (commit 77a801f): utils/encryption.go,
// server/tokens.go, abcsql/postgres/password_reset.go and
// signup_confirmation.go. Table and column names are the app's, passed in;
// the login flow itself (what a user row holds, roles, activation) stays in
// each app.
package auth
