// Package migrate applies numbered SQL files to a Postgres schema, once each.
//
// Every schema holds a db_upgrades table listing the files already applied,
// by base name. Run applies the others in name order (number them: 001_,
// 002_…), replacing %SCHEMA% in each file with the schema's name. Pending
// lists them without applying anything: a second process sharing the
// database (a "secondary") uses it to refuse to start on a schema the
// primary has not upgraded yet.
//
// Copied from abcgodb's dbupgrade package (abcgodb commit 77a801f). The
// db_upgrades table is kept exactly as abcgodb creates it, so a database
// upgraded by one reads the same through the other.
package migrate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DB is what the runner needs from a database, for one schema.
type DB interface {
	// Exec runs a statement, or several separated by semicolons.
	Exec(stmt string) error
	// Exists reports whether a query returns at least one row.
	Exists(query string) bool
	// Schema is the schema the files are applied to.
	Schema() string
}

// Logger receives the runner's progress. Nil logs nothing.
type Logger interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// Funcs adapts two functions and a schema name to DB, for a caller whose
// database type the kit does not know.
type Funcs struct {
	ExecFunc   func(stmt string) error
	ExistsFunc func(query string) bool
	SchemaName string
}

func (f Funcs) Exec(stmt string) error   { return f.ExecFunc(stmt) }
func (f Funcs) Exists(query string) bool { return f.ExistsFunc(query) }
func (f Funcs) Schema() string           { return f.SchemaName }

// Result counts what Run did.
type Result struct {
	Applied []string
	Skipped int
}

// Run applies every file of dir that db has not applied yet, in name order,
// and records each in db_upgrades. A missing dir applies nothing. It stops at
// the first failure: the files before it stay applied and recorded.
func Run(db DB, dir string, log Logger) (Result, error) {
	var result Result
	if err := checkSchema(db.Schema()); err != nil {
		return result, err
	}
	if err := ensureTrackingTable(db); err != nil {
		return result, err
	}
	files, err := sqlFiles(dir)
	if err != nil {
		return result, err
	}
	for _, file := range files {
		name := filepath.Base(file)
		if isApplied(db, name) {
			result.Skipped++
			continue
		}
		infof(log, "migrate %s: applying %s", db.Schema(), name)
		content, err := os.ReadFile(file)
		if err != nil {
			errorf(log, "migrate %s: cannot read %s: %v", db.Schema(), name, err)
			return result, fmt.Errorf("read %s: %w", file, err)
		}
		sql := strings.ReplaceAll(string(content), "%SCHEMA%", db.Schema())
		if err := db.Exec(sql); err != nil {
			errorf(log, "migrate %s: %s failed: %v", db.Schema(), name, err)
			return result, fmt.Errorf("apply %s: %w", file, err)
		}
		if err := markApplied(db, name); err != nil {
			errorf(log, "migrate %s: %s applied but not recorded: %v", db.Schema(), name, err)
			return result, fmt.Errorf("record %s: %w", file, err)
		}
		result.Applied = append(result.Applied, name)
	}
	infof(log, "migrate %s: %d applied, %d already there", db.Schema(), len(result.Applied), result.Skipped)
	return result, nil
}

// Pending lists, in order, the base names of the files of dir that db has not
// applied, without applying or recording anything. A schema with no
// db_upgrades table reads as having applied nothing.
func Pending(db DB, dir string) ([]string, error) {
	if err := checkSchema(db.Schema()); err != nil {
		return nil, err
	}
	files, err := sqlFiles(dir)
	if err != nil {
		return nil, err
	}
	pending := []string{}
	for _, file := range files {
		name := filepath.Base(file)
		if !isApplied(db, name) {
			pending = append(pending, name)
		}
	}
	return pending, nil
}

// checkSchema refuses a schema name that %SCHEMA% could not hold safely:
// %SCHEMA% is replaced as is, inside the files' own quotes, so a quote,
// a backslash, NUL or a control character could end the identifier early.
// 63 bytes is Postgres's limit; a longer name would be truncated into
// another schema's.
func checkSchema(schema string) error {
	if schema == "" || len(schema) > 63 {
		return fmt.Errorf("migrate: schema name %q is empty or longer than 63 bytes", schema)
	}
	for _, r := range schema {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\'' || r == '\\' || r == ';' {
			return fmt.Errorf("migrate: schema name %q contains %q", schema, r)
		}
	}
	return nil
}

func sqlFiles(dir string) ([]string, error) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return []string{}, nil
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// The table abcgodb's dbupgrade creates, unchanged.
func ensureTrackingTable(db DB) error {
	return db.Exec(fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %s.db_upgrades (
			filename VARCHAR(255) PRIMARY KEY,
			applied_at TIMESTAMP DEFAULT NOW()
		)
	`, quoteIdent(db.Schema())))
}

func isApplied(db DB, name string) bool {
	return db.Exists(fmt.Sprintf(`SELECT filename FROM %s.db_upgrades WHERE filename = %s`,
		quoteIdent(db.Schema()), quoteLiteral(name)))
}

func markApplied(db DB, name string) error {
	return db.Exec(fmt.Sprintf(`INSERT INTO %s.db_upgrades (filename) VALUES (%s)`,
		quoteIdent(db.Schema()), quoteLiteral(name)))
}

// quoteIdent writes a Postgres identifier: "name", a quote inside doubled.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// quoteLiteral writes a Postgres string: 'text', a quote inside doubled.
func quoteLiteral(text string) string {
	return `'` + strings.ReplaceAll(text, `'`, `''`) + `'`
}

func infof(log Logger, format string, args ...any) {
	if log != nil {
		log.Infof(format, args...)
	}
}

func errorf(log Logger, format string, args ...any) {
	if log != nil {
		log.Errorf(format, args...)
	}
}
