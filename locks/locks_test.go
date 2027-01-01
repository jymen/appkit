package locks

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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
	unlock, err := Advisory(ctx, pool, &k, key, nil)
	if err != nil {
		t.Fatal(err)
	}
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

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

func TestAdvisoryFailsClosedAndOrLocalFallsBack(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var k Keyed
	if unlock, err := Advisory(ctx, pool, &k, "billing:x", nil); err == nil || unlock != nil {
		t.Fatal("Advisory went on without the lock")
	}
	// The mutex was released on failure.
	k.Lock("billing:x")()
	log := &recorder{}
	unlock, err := AdvisoryOrLocal(ctx, pool, &k, "billing:x", log)
	if err != nil || len(log.lines) != 1 || !strings.Contains(log.lines[0], "in-process lock only") {
		t.Fatalf("unreachable database: %v, logged %v", err, log.lines)
	}
	unlock()
	// The server answered (no such user or database): fail closed.
	if url := os.Getenv("APPKIT_TEST_DATABASE_URL"); url != "" {
		refusing, err := pgxpool.New(ctx, url+"&user=appkit_no_such_role")
		if err != nil {
			t.Fatal(err)
		}
		defer refusing.Close()
		if unlock, err := AdvisoryOrLocal(ctx, refusing, &k, "billing:x", nil); err == nil || unlock != nil {
			t.Fatal("a refused login fell back to the mutex")
		}
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if unlock, err := AdvisoryOrLocal(cancelled, pool, &k, "billing:x", nil); err == nil || unlock != nil {
		t.Fatal("a cancelled context fell back to the mutex")
	}
}

func TestFileLockRefusesKeysThatLeaveTheDirectory(t *testing.T) {
	var k Keyed
	for _, key := range []string{"", ".", "..", "../x", "a/b", "a\x00b"} {
		if _, err := File(t.TempDir(), &k, key); err == nil {
			t.Errorf("key %q accepted", key)
		}
	}
	dir := t.TempDir()
	os.Symlink(filepath.Join(t.TempDir(), "target"), filepath.Join(dir, ".linked.lock"))
	if _, err := File(dir, &k, "linked"); err == nil {
		t.Fatal("followed a symbolic link")
	}
}

func TestDefiniteNeedsEveryAttemptRefused(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	timedOut := &net.OpError{Op: "dial", Net: "tcp", Err: timeoutErr{}}
	unknownHost := &net.DNSError{Err: "no such host", Name: "db.invalid", IsNotFound: true}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"refused", fmt.Errorf("connect: %w", refused), true},
		{"unknown host", fmt.Errorf("connect: %w", unknownHost), true},
		{"timed out", fmt.Errorf("connect: %w", timedOut), false},
		{"both hosts refused", errors.Join(refused, refused), true},
		{"one refused, one timed out", fmt.Errorf("connect: %w", errors.Join(refused, timedOut)), false},
		{"unrecognised", errors.New("tls: handshake failure"), false},
		{"context", context.DeadlineExceeded, false},
	}
	for _, c := range cases {
		if got := definite(c.err); got != c.want {
			t.Errorf("%s: definite = %v, want %v", c.name, got, c.want)
		}
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// Needs a database: APPKIT_TEST_DATABASE_URL=postgres://… go test ./locks/
func TestAdvisoryXactSharesKeysWithAdvisory(t *testing.T) {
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
	key := "appkit:test:xact@example.com"
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := AdvisoryXact(ctx, tx, key); err != nil {
		t.Fatal(err)
	}
	// While the transaction holds it, Advisory on the same key must wait.
	var k Keyed
	waitCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if unlock, err := Advisory(waitCtx, pool, &k, key, nil); err == nil {
		unlock()
		t.Fatal("Advisory took a key held by AdvisoryXact")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// Committed: the lock is gone.
	unlock, err := Advisory(ctx, pool, &k, key, nil)
	if err != nil {
		t.Fatalf("not released at commit: %v", err)
	}
	// And the reverse: a transaction cannot take what Advisory holds.
	other, _ := pool.Begin(ctx)
	var got bool
	if err := other.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))", key).Scan(&got); err != nil || got {
		t.Fatalf("transaction took a key held by Advisory: %v %v", got, err)
	}
	other.Rollback(ctx)
	unlock()
}
