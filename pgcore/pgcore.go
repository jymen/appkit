// Package pgcore is the Postgres plumbing an app with one schema per tenant
// needs: a pool, identifier quoting, and creating, dropping and inspecting
// schemas and tables. Every call returns its own error; nothing is kept
// between calls.
//
// Copied from abcgodb (commit 77a801f): utils/identifiers.go and the schema
// helpers of abcsql/postgres/sql.go, without the ABC data model and without
// that file's shared error field, which made one failed call poison the next.
package pgcore

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/jymen/appkit/migrate"
)

// DB wraps a pgx pool.
type DB struct {
	Pool *pgxpool.Pool
}

// Open connects to url (postgres://user:pass@host/db?… or a key=value string)
// and checks the connection.
func Open(ctx context.Context, url string) (*DB, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("pgcore: open: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pgcore: ping: %w", err)
	}
	return &DB{Pool: pool}, nil
}

// Close releases every connection.
func (db *DB) Close() { db.Pool.Close() }

// Exec runs a statement.
func (db *DB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return db.Pool.Exec(ctx, sql, args...)
}

// Exists reports whether query returns at least one row.
func (db *DB) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := rows.Next()
	return found, rows.Err()
}

// SchemaExists reports whether the schema exists.
func (db *DB) SchemaExists(ctx context.Context, schema string) (bool, error) {
	return db.Exists(ctx, `SELECT 1 FROM information_schema.schemata WHERE schema_name = $1`, schema)
}

// CreateSchema creates the schema if it is missing, after ValidSchemaName,
// and reports whether it created it.
func (db *DB) CreateSchema(ctx context.Context, schema string) (created bool, err error) {
	if err := ValidSchemaName(schema); err != nil {
		return false, err
	}
	exists, err := db.SchemaExists(ctx, schema)
	if err != nil || exists {
		return false, err
	}
	// IF NOT EXISTS: another process may create it between the two calls.
	if _, err := db.Pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+QuoteIdent(schema)); err != nil {
		return false, fmt.Errorf("pgcore: create schema %q: %w", schema, err)
	}
	return true, nil
}

// DropSchema drops the schema and everything in it. A missing schema is not
// an error. The name must pass ValidSchemaName, and public, information_schema
// and pg_* are refused, so a wrong argument cannot take the database with it.
func (db *DB) DropSchema(ctx context.Context, schema string) error {
	if err := ValidSchemaName(schema); err != nil {
		return err
	}
	if isSystemSchema(schema) {
		return fmt.Errorf("pgcore: refusing to drop system schema %q", schema)
	}
	if _, err := db.Pool.Exec(ctx, "DROP SCHEMA IF EXISTS "+QuoteIdent(schema)+" CASCADE"); err != nil {
		return fmt.Errorf("pgcore: drop schema %q: %w", schema, err)
	}
	return nil
}

func isSystemSchema(schema string) bool {
	lower := strings.ToLower(schema)
	return lower == "public" || lower == "information_schema" || strings.HasPrefix(lower, "pg_")
}

// TableExists reports whether schema holds a base table named table
// (compared in lower case, as unquoted names are stored).
func (db *DB) TableExists(ctx context.Context, schema, table string) (bool, error) {
	return db.Exists(ctx, `SELECT 1 FROM information_schema.tables
		WHERE table_schema = $1 AND table_type = 'BASE TABLE' AND table_name = $2`,
		schema, strings.ToLower(table))
}

// TableCount counts the base tables of schema.
func (db *DB) TableCount(ctx context.Context, schema string) (int, error) {
	var n int
	err := db.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = $1 AND table_type = 'BASE TABLE'`, schema).Scan(&n)
	return n, err
}

// Schemas lists the schemas that are not Postgres's own (pg_*,
// information_schema), sorted.
func (db *DB) Schemas(ctx context.Context) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `SELECT schema_name FROM information_schema.schemata
		WHERE schema_name NOT LIKE 'pg\_%' AND schema_name <> 'information_schema'
		ORDER BY schema_name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// InTx runs fn in a transaction, committed if fn returns nil and rolled back
// otherwise.
func (db *DB) InTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			return fmt.Errorf("%w (rollback: %v)", err, rbErr)
		}
		return err
	}
	return tx.Commit(ctx)
}

// Migrations returns the migrate.DB of one schema, for migrate.Run and
// migrate.Pending. A failed Exists reads as "not applied", as in abcgodb.
func (db *DB) Migrations(ctx context.Context, schema string) migrate.DB {
	return migrate.Funcs{
		ExecFunc: func(stmt string) error {
			_, err := db.Pool.Exec(ctx, stmt)
			return err
		},
		ExistsFunc: func(query string) bool {
			found, err := db.Exists(ctx, query)
			return err == nil && found
		},
		SchemaName: schema,
	}
}
