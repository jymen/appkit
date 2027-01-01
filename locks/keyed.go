// Package locks serializes work on one key: within a process (Keyed), and
// across processes sharing a Postgres database (Advisory) or a directory
// (File), such as a primary and a secondary instance of the same server.
//
// Copied from abcgodb (commit 77a801f): LockForEmail and LockAccountBilling
// in abcsql/postgres/email_locks.go, lockRepo in abcsql/gitrepo.go. The
// advisory lock's SQL and the lock file's name are kept exactly, so the kit
// and abcgodb lock the same key the same way.
package locks

import "sync"

// Keyed holds one mutex per key, created on first use and never removed: fine
// for keys that are accounts or schemas, not for unbounded keys.
type Keyed struct {
	mutexes sync.Map
}

// Mutex returns the key's mutex.
func (k *Keyed) Mutex(key string) *sync.Mutex {
	m, _ := k.mutexes.LoadOrStore(key, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// Lock takes the key's mutex and returns its unlock.
func (k *Keyed) Lock(key string) (unlock func()) {
	m := k.Mutex(key)
	m.Lock()
	return m.Unlock
}
