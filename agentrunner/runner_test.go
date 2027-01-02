package agentrunner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fake(t *testing.T, body string) *Runner {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX test fixture")
	}
	path := filepath.Join(t.TempDir(), "fake codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return &Runner{Executable: path, Timeout: 5 * time.Second}
}
func request() Request {
	return Request{Instructions: "Profile", Task: "Test", Schema: json.RawMessage(`{"type":"object"}`)}
}

func TestRun(t *testing.T) {
	t.Setenv("PGPASSWORD", "sentinel")
	t.Setenv("OPENAI_API_KEY", "sentinel")
	for _, live := range []bool{false, true} {
		mode := "disabled"
		if live {
			mode = "live"
		}
		r := fake(t, `
test -z "${PGPASSWORD-}${OPENAI_API_KEY-}"
test "$(cat)" = "Profile

Test"
case "$*" in *"--sandbox read-only --web-search `+mode+` "*) ;; *) exit 2;; esac
while [ "$1" != "--output-last-message" ]; do shift; done
test -f "$TMPDIR/schema.json"
printf '{"dir":"%s"}' "$TMPDIR" > "$2"
echo '{"type":"item.completed","item":{"type":"web_search"}}'
`)
		q := request()
		q.LiveSearch = live
		result, err := r.Run(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		var response struct{ Dir string }
		if json.Unmarshal(result.Message, &response) != nil || response.Dir == "" || result.Searches != 1 {
			t.Fatal(result)
		}
		if _, err = os.Stat(response.Dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("temporary directory retained")
		}
	}
}

func TestFailures(t *testing.T) {
	for _, tc := range []struct {
		script string
		want   error
	}{
		{"exit 0", ErrOutput},
		{"echo '[]' > \"$TMPDIR/result.json\"", ErrOutput},
		{"echo invalid", ErrOutput},
		{"echo '{}' > \"$TMPDIR/result.json\"", ErrNoSearch},
	} {
		q := request()
		q.LiveSearch = tc.want == ErrNoSearch
		if _, err := fake(t, tc.script).Run(t.Context(), q); !errors.Is(err, tc.want) {
			t.Fatal(tc.script, err)
		}
	}
	r := fake(t, "echo private-data >&2; exit 9")
	if _, err := r.Run(t.Context(), request()); err == nil || strings.Contains(err.Error(), "private-data") {
		t.Fatal(err)
	}
	if _, err := r.Run(t.Context(), Request{}); err == nil {
		t.Fatal("empty request")
	}
	var log eventLog
	if _, err := log.Write(make([]byte, maxEvents+1)); !errors.Is(err, ErrOutput) {
		t.Fatal(err)
	}
}

func TestCancellationAndBusy(t *testing.T) {
	r := fake(t, "exec sleep 5")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := r.Run(ctx, request()); done <- err }()
	until := time.Now().Add(time.Second)
	for !r.busy.Load() {
		if time.Now().After(until) {
			t.Fatal("runner did not start")
		}
		runtime.Gosched()
	}
	if _, err := r.Run(t.Context(), request()); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	r.Timeout = 50 * time.Millisecond
	if _, err := r.Run(t.Context(), request()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
