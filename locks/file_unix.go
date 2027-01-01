//go:build unix

package locks

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// File serializes one key across every process sharing dir: the key's mutex
// in local, then an exclusive flock on dir/.<key>.lock. The lock file is never
// deleted: removing a file another process holds or waits on would hand both
// of them the lock. Keep it outside anything the section may delete.
//
// The key becomes a file name: it must not be empty, "." or "..", or hold a
// slash or NUL. The file is opened without following a symbolic link.
func File(dir string, local *Keyed, key string) (unlock func(), err error) {
	if key == "" || key == "." || key == ".." || strings.ContainsAny(key, "/\x00") || len(key) > 200 {
		return nil, fmt.Errorf("locks: unusable file lock key %q", key)
	}
	release := local.Lock(key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		release()
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	path := filepath.Join(dir, "."+key+".lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		release()
		return nil, fmt.Errorf("open lock %q: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		release()
		return nil, fmt.Errorf("lock %q: %w", path, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		release()
	}, nil
}
