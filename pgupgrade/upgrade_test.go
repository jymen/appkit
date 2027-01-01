package pgupgrade

import (
	"os"
	"testing"
	"testing/fstest"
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
