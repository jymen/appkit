// Package pgupgrade applies embedded SQL through Appkit in a single transaction.
package pgupgrade

import (
	"context"

	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jymen/appkit/locks"
	"github.com/jymen/appkit/migrate"
	"github.com/jymen/appkit/pgcore"
)

// Appkit reads a directory. Materialize only the trusted embedded scripts.
func Directory(files fs.FS) (string, error) {
	names, err := fs.Glob(files, "*.sql")
	if err != nil || len(names) == 0 {
		return "", errors.New("missing embedded migrations")
	}
	valid := regexp.MustCompile(`^[0-9]{3}_[A-Za-z0-9_-]+\.sql$`)
	for _, name := range names {
		body, err := fs.ReadFile(files, name)
		if err != nil || !valid.MatchString(name) || strings.TrimSpace(string(body)) == "" {
			return "", fmt.Errorf("invalid migration %q", name)
		}
	}
	dir, err := os.MkdirTemp("", "appkit-migrations-")
	if err != nil {
		return "", err
	}
	if err = os.CopyFS(dir, files); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func Pending(ctx context.Context, db *pgcore.DB, schema, dir string) ([]string, error) {
	return migrate.Pending(db.Migrations(ctx, schema), dir)
}

// LockKey is the advisory lock Apply holds while it upgrades schema. Any
// program that changes the schema's structure can take it with
// locks.Advisory or locks.AdvisoryXact to wait for an upgrade in progress.
func LockKey(schema string) string { return "appkit:migrate:" + schema }

func Apply(ctx context.Context, db *pgcore.DB, schema, dir string) error {
	if err := pgcore.ValidSchemaName(schema); err != nil {
		return err
	}
	return db.InTx(ctx, func(tx pgx.Tx) error {
		if err := locks.AdvisoryXact(ctx, tx, LockKey(schema)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SET LOCAL search_path TO "+pgcore.QuoteIdent(schema)); err != nil {
			return err
		}
		return RunTx(ctx, tx, schema, dir)
	})
}

// Bind both SQL and history writes to the same transaction. Appkit's Exists
// returns only a bool, so latch read errors before executing another script.
func RunTx(ctx context.Context, tx pgx.Tx, schema, dir string) error {
	var readErr error
	adapter := migrate.Funcs{SchemaName: schema,
		ExecFunc: func(stmt string) error {
			if readErr != nil {
				return readErr
			}
			_, err := tx.Exec(ctx, stmt)
			return err
		},
		ExistsFunc: func(query string) bool {
			var name string
			err := tx.QueryRow(ctx, query).Scan(&name)
			if errors.Is(err, pgx.ErrNoRows) {
				return false
			}
			readErr = err
			return err == nil
		}}
	_, err := migrate.Run(adapter, dir, nil)
	return err
}

// Ready checks every script in a flat filesystem against the schema history.
func Ready(ctx context.Context, db *pgcore.DB, schema string, files fs.FS) (bool, error) {
	if err := pgcore.ValidSchemaName(schema); err != nil {
		return false, err
	}
	names, err := fs.Glob(files, "*.sql")
	if err != nil || len(names) == 0 {
		return false, errors.New("missing migration files")
	}
	var ready bool
	err = db.Pool.QueryRow(ctx, "SELECT count(*)=$1 FROM "+pgcore.QuoteIdent(schema)+".db_upgrades WHERE filename=ANY($2::text[])", len(names), names).Scan(&ready)
	return ready, err
}
