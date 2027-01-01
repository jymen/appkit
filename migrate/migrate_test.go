package migrate

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fakeDB records statements and answers Exists from the files it was told
// are applied, read from the query's quoted literal.
type fakeDB struct {
	schema  string
	applied map[string]bool
	execs   []string
	failOn  string
}

var literal = regexp.MustCompile(`'((?:[^']|'')*)'`)
var insertInto = regexp.MustCompile(`INSERT INTO .*db_upgrades \(filename\) VALUES`)

func newFakeDB(schema string, applied ...string) *fakeDB {
	db := &fakeDB{schema: schema, applied: map[string]bool{}}
	for _, name := range applied {
		db.applied[name] = true
	}
	return db
}

func (db *fakeDB) Exec(stmt string) error {
	if db.failOn != "" && strings.Contains(stmt, db.failOn) {
		return errors.New("boom")
	}
	db.execs = append(db.execs, stmt)
	if insertInto.MatchString(stmt) {
		name := strings.ReplaceAll(literal.FindStringSubmatch(stmt)[1], "''", "'")
		db.applied[name] = true
	}
	return nil
}

func (db *fakeDB) Exists(query string) bool {
	match := literal.FindStringSubmatch(query)
	return match != nil && db.applied[strings.ReplaceAll(match[1], "''", "'")]
}

func (db *fakeDB) Schema() string { return db.schema }

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRunAppliesInNameOrderAndReplacesSchema(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"002_b.sql": `ALTER TABLE "%SCHEMA%".t ADD COLUMN b int;`,
		"001_a.sql": `CREATE TABLE "%SCHEMA%".t (a int);`,
		"notes.txt": "not sql",
		"010_c.sql": "SELECT 1;",
	})
	db := newFakeDB("user@example.com")
	result, err := Run(db, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(result.Applied, ",") != "001_a.sql,002_b.sql,010_c.sql" {
		t.Fatalf("applied %v", result.Applied)
	}
	if !strings.Contains(db.execs[1], `CREATE TABLE "user@example.com".t`) {
		t.Fatalf("schema not replaced: %q", db.execs[1])
	}
}

func TestRunSkipsWhatIsAppliedAndASecondRunAppliesNothing(t *testing.T) {
	dir := writeFiles(t, map[string]string{"001_a.sql": "SELECT 1;", "002_b.sql": "SELECT 2;"})
	db := newFakeDB("s", "001_a.sql")
	first, err := Run(db, dir, nil)
	if err != nil || len(first.Applied) != 1 || first.Skipped != 1 {
		t.Fatalf("first run %+v %v", first, err)
	}
	second, err := Run(db, dir, nil)
	if err != nil || len(second.Applied) != 0 || second.Skipped != 2 {
		t.Fatalf("second run %+v %v", second, err)
	}
}

func TestRunStopsAtTheFirstFailureAndKeepsWhatWentBefore(t *testing.T) {
	dir := writeFiles(t, map[string]string{"001_a.sql": "SELECT 1;", "002_b.sql": "BROKEN;", "003_c.sql": "SELECT 3;"})
	db := newFakeDB("s")
	db.failOn = "BROKEN"
	result, err := Run(db, dir, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Join(result.Applied, ",") != "001_a.sql" || !db.applied["001_a.sql"] || db.applied["003_c.sql"] {
		t.Fatalf("applied %v, recorded %v", result.Applied, db.applied)
	}
}

func TestAMissingDirectoryAppliesNothing(t *testing.T) {
	result, err := Run(newFakeDB("s"), "/nonexistent/dir", nil)
	if err != nil || len(result.Applied) != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	pending, err := Pending(newFakeDB("s"), "/nonexistent/dir")
	if err != nil || len(pending) != 0 {
		t.Fatalf("%v %v", pending, err)
	}
}

func TestPendingListsOnlyUnappliedAndWritesNothing(t *testing.T) {
	dir := writeFiles(t, map[string]string{"001_a.sql": "x", "002_b.sql": "y", "003_c.sql": "z"})
	db := newFakeDB("s", "002_b.sql")
	pending, err := Pending(db, dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(pending, ",") != "001_a.sql,003_c.sql" {
		t.Fatalf("pending %v", pending)
	}
	if len(db.execs) != 0 {
		t.Fatalf("Pending wrote %v", db.execs)
	}
}

// The tracking table must stay the one abcgodb creates: a difference would
// re-run, on a shared database, files the other side already applied.
func TestTheTrackingTableIsAbcgodbs(t *testing.T) {
	db := newFakeDB("user@example.com")
	if _, err := Run(db, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	create := strings.Join(strings.Fields(db.execs[0]), " ")
	want := `CREATE TABLE IF NOT EXISTS "user@example.com".db_upgrades ( filename VARCHAR(255) PRIMARY KEY, applied_at TIMESTAMP DEFAULT NOW() )`
	if create != want {
		t.Fatalf("tracking table\n got %s\nwant %s", create, want)
	}
}

func TestFileNamesAreQuotedAndUnsafeSchemasRefused(t *testing.T) {
	dir := writeFiles(t, map[string]string{"001_it's.sql": "SELECT 1;"})
	db := newFakeDB("a@example.com")
	if _, err := Run(db, dir, nil); err != nil {
		t.Fatal(err)
	}
	last := db.execs[len(db.execs)-1]
	if !strings.Contains(last, `"a@example.com".db_upgrades`) || !strings.Contains(last, `'001_it''s.sql'`) {
		t.Fatalf("not quoted: %s", last)
	}
	for _, bad := range []string{"", `we"ird`, "x'y", "a;b", "a\\b", "a\nb", "a b", "é", "a--b", strings.Repeat("s", 64)} {
		if _, err := Run(newFakeDB(bad), dir, nil); err == nil {
			t.Errorf("Run accepted schema %q", bad)
		}
		if _, err := Pending(newFakeDB(bad), dir); err == nil {
			t.Errorf("Pending accepted schema %q", bad)
		}
	}
}

func TestFuncsAdaptsPlainFunctions(t *testing.T) {
	var ran []string
	db := Funcs{
		ExecFunc:   func(stmt string) error { ran = append(ran, stmt); return nil },
		ExistsFunc: func(string) bool { return false },
		SchemaName: "public",
	}
	if _, err := Run(db, writeFiles(t, map[string]string{"001_a.sql": "SELECT 1;"}), nil); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 3 {
		t.Fatalf("ran %d statements", len(ran))
	}
}
