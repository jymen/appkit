//go:build unix

package locks

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// File serializes one key across every process sharing dir: the key's mutex
// in local, then an exclusive flock on dir/.<key>.lock. The lock file is never
// deleted: removing a file another process holds or waits on would hand both
// of them the lock. Keep it outside anything the section may delete.
func File(dir string, local *Keyed, key string) (unlock func(), err error) {
	release := local.Lock(key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		release()
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	path := filepath.Join(dir, "."+key+".lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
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
