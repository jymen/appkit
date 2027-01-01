package locks

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"

	"github.com/jackc/pgx/v5"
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

// unreachable reports a connection that failed before any server answered:
// every attempt (a connection string may name several hosts) ended in a
// definite network failure. Anything else, a timeout included, is not
// proof that no other process holds or could take the lock.
func unreachable(err error) bool {
	var connectErr *pgconn.ConnectError
	if !errors.As(err, &connectErr) {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return false
	}
	return definite(err)
}

// definite walks the error tree: a joined error is definite only if each of
// its parts is, and a chain only if it reaches a refused connection, an
// unreachable host or network, or an unknown host name.
func definite(err error) bool {
	if err == nil {
		return false
	}
	if errno, ok := err.(syscall.Errno); ok {
		return errno == syscall.ECONNREFUSED || errno == syscall.EHOSTUNREACH || errno == syscall.ENETUNREACH
	}
	if dnsErr, ok := err.(*net.DNSError); ok {
		return dnsErr.IsNotFound && !dnsErr.IsTimeout
	}
	if timeout, ok := err.(interface{ Timeout() bool }); ok && timeout.Timeout() {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts := joined.Unwrap()
		if len(parts) == 0 {
			return false
		}
		for _, part := range parts {
			if !definite(part) {
				return false
			}
		}
		return true
	}
	return definite(errors.Unwrap(err))
}

// AdvisoryXact takes the key's advisory lock inside tx, held until tx
// commits or rolls back (pg_advisory_xact_lock). It hashes the key exactly
// as Advisory does, so the two exclude each other on the same key: a
// session lock taken with Advisory and a transaction lock taken here on one
// key never both hold at once.
//
// Name keys <app or package>:<purpose>:<id> (for example
// "appkit:migrate:alice@example.com"), so that two programs meaning the
// same resource spell it the same way, and two meaning different ones
// cannot collide by accident.
func AdvisoryXact(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", key); err != nil {
		return fmt.Errorf("locks: advisory transaction lock %q: %w", key, err)
	}
	return nil
}
