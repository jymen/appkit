package locks

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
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
// If the advisory lock cannot be taken, Advisory releases the mutex and
// returns the error: the caller is not protected and must not go on as if it
// were. A failed unlock closes the connection, which is what releases a
// session lock.
func Advisory(ctx context.Context, pool *pgxpool.Pool, local *Keyed, key string, log Logger) (unlock func(), err error) {
	release := local.Lock(key)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		release()
		return nil, fmt.Errorf("locks: advisory lock %q: %w", key, err)
	}
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended($1, 0))", key); err != nil {
		conn.Release()
		release()
		return nil, fmt.Errorf("locks: advisory lock %q: %w", key, err)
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
	}, nil
}

// AdvisoryOrLocal is Advisory for work that may go on under this process's
// mutex alone when the database cannot be reached at all, because everything
// inside writes to that same database and would fail the same way
// (abcgodb's billing lock). Only a definite network failure falls back, and
// is logged: the connection refused, no route, an unknown host. Anything the
// server answered (a refused login, a refused lock, a deadlock), a timeout,
// a cancelled context or an exhausted pool is returned, with nothing locked.
// Use Advisory unless that holds.
func AdvisoryOrLocal(ctx context.Context, pool *pgxpool.Pool, local *Keyed, key string, log Logger) (unlock func(), err error) {
	unlock, err = Advisory(ctx, pool, local, key, log)
	if err == nil {
		return unlock, nil
	}
	if ctx.Err() != nil || !unreachable(err) {
		return nil, err
	}
	if log != nil {
		log.Errorf("%v; database unreachable, in-process lock only", err)
	}
	return local.Lock(key), nil
}

// unreachable reports a connection that failed before any server answered.
func unreachable(err error) bool {
	var connectErr *pgconn.ConnectError
	if !errors.As(err, &connectErr) {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return false
	}
	var dnsErr *net.DNSError
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		(errors.As(err, &dnsErr) && dnsErr.IsNotFound)
}
