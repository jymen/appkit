package pgcore

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jymen/appkit/migrate"
)

func TestQuoteIdentAndLiteral(t *testing.T) {
	if got := QuoteIdent(`a"b` + "\x00"); got != `"a""b"` {
		t.Fatalf("QuoteIdent = %s", got)
	}
	if got := QuoteLiteral(`it's`); got != `'it''s'` {
		t.Fatalf("QuoteLiteral = %s", got)
	}
}

func TestDropSchemaRefusesSystemAndHostileNames(t *testing.T) {
	db := &DB{} // refused before any query, so no pool is needed
	for _, name := range []string{"public", "PUBLIC", "information_schema", "pg_catalog", "pg_toast", `x"; --`, strings.Repeat("a", 64)} {
		if err := db.DropSchema(context.Background(), name); err == nil {
			t.Errorf("DropSchema(%q) accepted", name)
		}
	}
}

func TestValidSchemaName(t *testing.T) {
	for _, ok := range []string{"user@example.com", "first.last+tag@x-y.org", "a_b"} {
		if err := ValidSchemaName(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", `x"; DROP SCHEMA public; --`, "a b", "é@x.fr", strings.Repeat("a", 64)} {
		if ValidSchemaName(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Needs a database where the user may create schemas:
// APPKIT_TEST_DATABASE_URL=postgres://… go test ./pgcore/
func TestSchemaLifecycleAndMigrations(t *testing.T) {
	url := os.Getenv("APPKIT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("APPKIT_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	db, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema := "appkit-test+pgcore@example.com"
	_ = db.DropSchema(ctx, schema)
	defer db.DropSchema(ctx, schema)

	if created, err := db.CreateSchema(ctx, schema); err != nil || !created {
		t.Fatalf("first create: %v %v", created, err)
	}
	if created, err := db.CreateSchema(ctx, schema); err != nil || created {
		t.Fatalf("second create: %v %v", created, err)
	}
	if _, err := db.CreateSchema(ctx, `bad"name`); err == nil {
		t.Fatal("hostile name accepted")
	}

	dir := t.TempDir()
	os.WriteFile(dir+"/001_t.sql", []byte(`CREATE TABLE "%SCHEMA%".things (id int);`), 0o600)
	os.WriteFile(dir+"/002_col.sql", []byte(`ALTER TABLE "%SCHEMA%".things ADD COLUMN name text;`), 0o600)
	m := db.Migrations(ctx, schema)
	if pending, _ := migrate.Pending(m, dir); len(pending) != 2 {
		t.Fatalf("pending before %v", pending)
	}
	if res, err := migrate.Run(m, dir, nil); err != nil || len(res.Applied) != 2 {
		t.Fatalf("run %+v %v", res, err)
	}
	if res, err := migrate.Run(m, dir, nil); err != nil || len(res.Applied) != 0 || res.Skipped != 2 {
		t.Fatalf("second run %+v %v", res, err)
	}
	if ok, err := db.TableExists(ctx, schema, "Things"); err != nil || !ok {
		t.Fatalf("table: %v %v", ok, err)
	}
	if n, _ := db.TableCount(ctx, schema); n != 2 {
		t.Fatalf("tables %d, want things + db_upgrades", n)
	}
	schemas, err := db.Schemas(ctx)
	if err != nil || !contains(schemas, schema) || contains(schemas, "pg_catalog") {
		t.Fatalf("schemas %v %v", schemas, err)
	}
	if err := db.DropSchema(ctx, schema); err != nil {
		t.Fatal(err)
	}
	if ok, _ := db.SchemaExists(ctx, schema); ok {
		t.Fatal("still there")
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
