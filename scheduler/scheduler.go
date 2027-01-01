// Package scheduler runs one job on a cron schedule (daily or weekly, at a
// minute), with the schedule and the last run kept by a Store the app
// provides: a table row, a file, anything.
//
// Copied from abcgodb's scheduler package (commit 77a801f), where the job is
// the nightly backup; the backup-only parts (the schemas to back up, the
// retention count, the provider) stay in the app.
//
// Risk mitigations built in:
//   - Missed-run detection: if the server was down at the scheduled time,
//     the run fires immediately on restart.
//   - Next-fire-time calculation: the goroutine always computes the absolute
//     next fire instant, never sleeps for a fixed interval, so there is no drift.
//   - Panic recovery: a deferred recover catches any panic, logs it, and
//     restarts the goroutine after a brief delay.
//   - Clean shutdown: the goroutine exits when ctx is cancelled, allowing
//     an in-progress run to finish before the context deadline.
package scheduler

import (
	"context"
	"time"
)

// Logger receives the scheduler's progress. Nil logs nothing.
type Logger interface {
	Infof(format string, args ...any)
	Warnf(format string, args ...any)
	Errorf(format string, args ...any)
}

type nopLogger struct{}

func (nopLogger) Infof(string, ...any)  {}
func (nopLogger) Warnf(string, ...any)  {}
func (nopLogger) Errorf(string, ...any) {}

const (
	retryDelay        = 30 * time.Second
	idleCheckInterval = 5 * time.Minute
	panicRestartDelay = 30 * time.Second
)

// Scheduler runs the job's goroutine.
// Create one with New; start it with Start; signal config changes with Reconfigure.
type Scheduler struct {
	store Store
	clock Clock
	job   Job
	log   Logger
	wake  chan struct{} // buffered(1): signals the goroutine to re-read config
}

// New creates a Scheduler. All dependencies are injected for testability.
// A nil log logs nothing.
func New(store Store, clock Clock, job Job, log Logger) *Scheduler {
	if log == nil {
		log = nopLogger{}
	}
	return &Scheduler{
		store: store,
		clock: clock,
		job:   job,
		log:   log,
		wake:  make(chan struct{}, 1),
	}
}

// Start launches the scheduler goroutine and returns immediately.
// The goroutine runs until ctx is cancelled.
func (s *Scheduler) Start(ctx context.Context) {
	go s.loop(ctx)
}

// Reconfigure signals the goroutine to re-read config from the store immediately.
// Non-blocking: if the goroutine is already processing a signal, this call is a no-op.
func (s *Scheduler) Reconfigure() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// loop is the main goroutine body. All risk mitigations live here.
func (s *Scheduler) loop(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Errorf("scheduler: panic recovered: %v — restarting in %s", r, panicRestartDelay)
			select {
			case <-ctx.Done():
				return
			case <-s.clock.After(panicRestartDelay):
				go s.loop(ctx) // restart
			}
		}
	}()

	for {
		if ctx.Err() != nil {
			s.log.Infof("scheduler: shutting down")
			return
		}

		// Load config — retry on transient errors.
		cfg, err := s.store.LoadConfig(ctx)
		if err != nil {
			s.log.Errorf("scheduler: load config failed: %v — retrying in %s", err, retryDelay)
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-s.clock.After(retryDelay):
			}
			continue
		}

		if !cfg.Enabled {
			select {
			case <-ctx.Done():
				return
			case <-s.wake:
			case <-s.clock.After(idleCheckInterval):
			}
			continue
		}

		// Missed-run detection: if the next scheduled time after the last run
		// has already passed, the server was down at that time — fire now.
		lastRun, err := s.store.LoadLastRun(ctx)
		if err != nil {
			s.log.Warnf("scheduler: load last_run failed: %v — treating as no previous run", err)
		}
		if lastRun.At != nil {
			missedNext, err := NextFireAfter(*lastRun.At, cfg)
			if err == nil && !missedNext.After(s.clock.Now()) {
				s.log.Infof("scheduler: missed run at %s (server was down) — running immediately", missedNext.Format(time.RFC3339))
				s.runJob(ctx)
				continue
			}
		}

		// Compute next fire time using the injected clock (not time.Now).
		next, err := NextFireAfter(s.clock.Now(), cfg)
		if err != nil {
			s.log.Errorf("scheduler: invalid cron %q: %v — retrying in %s", cfg.Cron, err, retryDelay)
			select {
			case <-ctx.Done():
				return
			case <-s.clock.After(retryDelay):
			}
			continue
		}
		s.log.Infof("scheduler: next run at %s", next.Format(time.RFC3339))

		delay := next.Sub(s.clock.Now())
		select {
		case <-ctx.Done():
			s.log.Infof("scheduler: shutting down")
			return
		case <-s.wake:
			// Config may have changed — loop back to re-read.
		case <-s.clock.After(delay):
			s.runJob(ctx)
		}
	}
}

func (s *Scheduler) runJob(ctx context.Context) {
	s.log.Infof("scheduler: starting run run")
	filename, err := s.job.Run(ctx)

	now := s.clock.Now()
	run := LastRun{At: &now, Filename: filename}
	if err != nil {
		run.Status = "error"
		run.Error = err.Error()
		s.log.Errorf("scheduler: run failed: %v", err)
	} else {
		run.Status = "ok"
		s.log.Infof("scheduler: run completed: %s", filename)
	}

	if saveErr := s.store.SaveLastRun(ctx, run); saveErr != nil {
		s.log.Errorf("scheduler: failed to persist last_run: %v", saveErr)
	}
}
