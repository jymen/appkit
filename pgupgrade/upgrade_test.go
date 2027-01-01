package pgupgrade

import (
	"context"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jymen/appkit/locks"
	"github.com/jymen/appkit/pgcore"
)

func TestDirectory(t *testing.T) {
	for _, name := range []string{"001_init.sql", "1_init.sql", "002_empty.sql"} {
		body := []byte("SELECT 1")
		if name == "002_empty.sql" {
			body = nil
		}
		dir, err := Directory(fstest.MapFS{name: {Data: body}})
		if err == nil {
			defer os.RemoveAll(dir)
		}
		if (err == nil) != (name == "001_init.sql") {
			t.Fatal(name, err)
		}
		if err == nil {
			if _, err = os.Stat(dir + "/" + name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Needs a database: APPKIT_TEST_DATABASE_URL=postgres://… go test ./...
func TestApplyWaitsForTheSchemaLockThenAppliesOnce(t *testing.T) {
	url := os.Getenv("APPKIT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("APPKIT_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	db, err := pgcore.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema := "appkit-test+pgupgrade@example.com"
	_ = db.DropSchema(ctx, schema)
	defer db.DropSchema(ctx, schema)
	if _, err := db.CreateSchema(ctx, schema); err != nil {
		t.Fatal(err)
	}
	dir, err := Directory(fstest.MapFS{
		"001_t.sql": {Data: []byte(`CREATE TABLE "%SCHEMA%".things (id int);`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)

	var k locks.Keyed
	unlock, err := locks.Advisory(ctx, db.Pool, &k, LockKey(schema), nil)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := Apply(short, db, schema, dir); err == nil {
		t.Fatal("Apply ran while the schema lock was held")
	}
	unlock()

	if err := Apply(ctx, db, schema, dir); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, db, schema, dir); err != nil {
		t.Fatalf("second Apply: %v", err)
	}
	pending, err := Pending(ctx, db, schema, dir)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending %v %v", pending, err)
	}
	if ok, err := db.TableExists(ctx, schema, "things"); err != nil || !ok {
		t.Fatalf("table %v %v", ok, err)
	}
}
