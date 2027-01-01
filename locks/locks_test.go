package locks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestKeyedSerializesOneKeyAndNotOthers(t *testing.T) {
	var k Keyed
	unlock := k.Lock("a")
	other := make(chan struct{})
	go func() { k.Lock("b")(); close(other) }()
	select {
	case <-other:
	case <-time.After(time.Second):
		t.Fatal("key b waited on key a")
	}
	same := make(chan struct{})
	go func() { k.Lock("a")(); close(same) }()
	select {
	case <-same:
		t.Fatal("key a taken twice")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	<-same
}

func TestFileLockIsHeldAcrossProcesses(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock command to play the other process")
	}
	dir := t.TempDir()
	var k Keyed
	unlock, err := File(dir, &k, "schema@example.com")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".schema@example.com.lock")
	if err := exec.Command("flock", "-n", path, "true").Run(); err == nil {
		t.Fatal("another process took the lock while it was held")
	}
	unlock()
	if err := exec.Command("flock", "-n", path, "true").Run(); err != nil {
		t.Fatalf("lock not released: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("the lock file must stay")
	}
}

// Needs a database: APPKIT_TEST_DATABASE_URL=postgres://… go test ./locks/
func TestAdvisoryExcludesAnotherConnection(t *testing.T) {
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
	var k Keyed
	key := "billing:locks-test@example.com"
	unlock := Advisory(ctx, pool, &k, key, nil)
	other, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	var got bool
	if err := other.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", key).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got {
		t.Fatal("another connection took the key while it was held")
	}
	unlock()
	if err := other.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", key).Scan(&got); err != nil || !got {
		t.Fatalf("not released: %v %v", got, err)
	}
	other.Exec(ctx, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", key)
}

type recorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *recorder) Errorf(format string, _ ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, format)
}

func TestAdvisoryFallsBackToTheMutexWhenTheDatabaseIsDown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var k Keyed
	log := &recorder{}
	unlock := Advisory(ctx, pool, &k, "billing:x", log)
	if len(log.lines) != 1 || !strings.Contains(log.lines[0], "in-process lock only") {
		t.Fatalf("logged %v", log.lines)
	}
	unlock()
}
