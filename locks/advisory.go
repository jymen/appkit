package locks

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Logger receives what a lock could not do. Nil logs nothing.
type Logger interface {
	Errorf(format string, args ...any)
}

// Advisory serializes one key across every process using the same Postgres
// database: it takes the key's mutex in local (so this process's callers do
// not each hold a pooled connection while they wait), then a session advisory
// lock on hashtextextended(key, 0), held on one connection until unlock runs.
//
// If the advisory lock cannot be taken (the database is unreachable), the
// section still runs under the mutex alone and the failure is logged: the
// writes inside would fail the same way. A failed unlock closes the
// connection, which is what releases a session lock.
func Advisory(ctx context.Context, pool *pgxpool.Pool, local *Keyed, key string, log Logger) (unlock func()) {
	release := local.Lock(key)
	conn, err := pool.Acquire(ctx)
	if err == nil {
		if _, err = conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended($1, 0))", key); err != nil {
			conn.Release()
		}
	}
	if err != nil {
		if log != nil {
			log.Errorf("advisory lock %q not taken, in-process lock only: %v", key, err)
		}
		return release
	}
	return func() {
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", key); err != nil {
			if log != nil {
				log.Errorf("advisory unlock %q failed, dropping the connection: %v", key, err)
			}
			_ = conn.Conn().Close(ctx)
		}
		conn.Release()
		release()
	}
}
