package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// WriteFileAtomic replaces a file using a temporary file in the same directory.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp beside %q: %w", path, err)
	}
	tmpName := tmp.Name()

	cleanup := func(cause error) error {
		tmp.Close()
		os.Remove(tmpName)
		return cause
	}

	if _, err = tmp.Write(data); err != nil {
		return cleanup(fmt.Errorf("write temp for %q: %w", path, err))
	}
	if err = tmp.Sync(); err != nil {
		return cleanup(fmt.Errorf("flush temp for %q: %w", path, err))
	}
	if err = tmp.Chmod(perm); err != nil {
		return cleanup(fmt.Errorf("chmod temp for %q: %w", path, err))
	}
	if err = tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("close temp for %q: %w", path, err)
	}
	if err = os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("rename temp over %q: %w", path, err)
	}
	return nil
}
