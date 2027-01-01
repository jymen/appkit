package scheduler_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/jymen/appkit/scheduler"
	"sync"
	"testing"
	"time"
)

// ── FakeClock ────────────────────────────────────────────────────────────────

type fakeClock struct {
	mu      sync.Mutex
	current time.Time
	waiters []fakeWaiter
}

type fakeWaiter struct {
	deadline time.Time
	ch       chan time.Time
}

func newFakeClock(t time.Time) *fakeClock {
	return &fakeClock{current: t}
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current
}

func (f *fakeClock) After(d time.Duration) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan time.Time, 1)
	deadline := f.current.Add(d)
	if !deadline.After(f.current) {
		ch <- f.current
		return ch
	}
	f.waiters = append(f.waiters, fakeWaiter{deadline: deadline, ch: ch})
	return ch
}

// Advance moves the clock forward and fires any waiters whose deadline has passed.
func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	f.current = f.current.Add(d)
	cur := f.current
	var remaining []fakeWaiter
	var fired []fakeWaiter
	for _, w := range f.waiters {
		if !w.deadline.After(cur) {
			fired = append(fired, w)
		} else {
			remaining = append(remaining, w)
		}
	}
	f.waiters = remaining
	f.mu.Unlock()
	for _, w := range fired {
		w.ch <- cur
	}
}

// ── MockStore ────────────────────────────────────────────────────────────────

type mockStore struct {
	mu           sync.Mutex
	cfg          scheduler.Config
	lastRun      scheduler.LastRun
	cfgErr       error
	lastRunErr   error
	saveErr      error
	savedRuns    []scheduler.LastRun
	configLoaded chan struct{} // notified on each LoadConfig call
}

func newMockStore(cfg scheduler.Config) *mockStore {
	return &mockStore{
		cfg:          cfg,
		configLoaded: make(chan struct{}, 16),
	}
}

func (m *mockStore) LoadConfig(_ context.Context) (scheduler.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case m.configLoaded <- struct{}{}:
	default:
	}
	return m.cfg, m.cfgErr
}

func (m *mockStore) LoadLastRun(_ context.Context) (scheduler.LastRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastRun, m.lastRunErr
}

func (m *mockStore) SaveLastRun(_ context.Context, run scheduler.LastRun) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	m.savedRuns = append(m.savedRuns, run)
	m.lastRun = run
	return nil
}

func (m *mockStore) setConfig(cfg scheduler.Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg = cfg
}

func (m *mockStore) savedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.savedRuns)
}

func (m *mockStore) lastSaved() scheduler.LastRun {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.savedRuns) == 0 {
		return scheduler.LastRun{}
	}
	return m.savedRuns[len(m.savedRuns)-1]
}

// waitForConfigLoad blocks until LoadConfig has been called at least once.
func (m *mockStore) waitForConfigLoad(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-m.configLoaded:
	case <-time.After(timeout):
		t.Fatal("timed out waiting for LoadConfig to be called")
	}
}

// ── MockRunner ───────────────────────────────────────────────────────────────

type mockRunner struct {
	mu       sync.Mutex
	count    int
	err      error
	filename string
	ran      chan struct{}
}

func newMockRunner() *mockRunner {
	return &mockRunner{
		filename: "backup.json",
		ran:      make(chan struct{}, 16),
	}
}

func (r *mockRunner) Run(_ context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.count++
	select {
	case r.ran <- struct{}{}:
	default:
	}
	return r.filename, r.err
}

func (r *mockRunner) runCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

// waitForRun blocks until Run has been called at least once.
func (r *mockRunner) waitForRun(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-r.ran:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for backup to run (timeout=%s)", timeout)
	}
}

// ── panicRunner fires a panic on first call, then succeeds ───────────────────

type panicRunner struct {
	mu      sync.Mutex
	paniced bool
	ran     chan struct{}
}

func newPanicRunner() *panicRunner {
	return &panicRunner{ran: make(chan struct{}, 1)}
}

func (r *panicRunner) Run(_ context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.paniced {
		r.paniced = true
		panic("injected panic for testing")
	}
	select {
	case r.ran <- struct{}{}:
	default:
	}
	return "backup-after-recovery.json", nil
}

// ── Helpers ───────────────────────────────────────────────────────────────────

// startScheduler creates and starts a scheduler, returning it along with its
// context cancel function. The caller must defer cancel().
func startScheduler(store scheduler.Store, clock scheduler.Clock, runner scheduler.Job) (*scheduler.Scheduler, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	sched := scheduler.New(store, clock, runner, nil)
	sched.Start(ctx)
	return sched, cancel
}

// ── Config / cron unit tests ──────────────────────────────────────────────────

func TestNextFireAfter_Daily_SameDay(t *testing.T) {
	ref := time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC) // 02:00
	cfg := scheduler.Config{Cron: "0 3 * * *"}         // daily at 03:00
	got, err := scheduler.NextFireAfter(ref, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2024, 1, 1, 3, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("want %s, got %s", want, got)
	}
}

func TestNextFireAfter_Daily_NextDay(t *testing.T) {
	ref := time.Date(2024, 1, 1, 4, 0, 0, 0, time.UTC) // 04:00, already past 03:00
	cfg := scheduler.Config{Cron: "0 3 * * *"}
	got, err := scheduler.NextFireAfter(ref, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2024, 1, 2, 3, 0, 0, 0, time.UTC) // tomorrow
	if !got.Equal(want) {
		t.Errorf("want %s, got %s", want, got)
	}
}

func TestNextFireAfter_Daily_ExactMatch(t *testing.T) {
	// ref is exactly at the scheduled time — next fire must be strictly after
	ref := time.Date(2024, 1, 1, 3, 0, 0, 0, time.UTC)
	cfg := scheduler.Config{Cron: "0 3 * * *"}
	got, err := scheduler.NextFireAfter(ref, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !got.After(ref) {
		t.Errorf("want result strictly after %s, got %s", ref, got)
	}
}

func TestNextFireAfter_Weekly(t *testing.T) {
	// ref is Monday 2024-01-01 02:00; target is Wednesday (3) at 03:00
	ref := time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC)
	cfg := scheduler.Config{Cron: "0 3 * * 3"} // Wednesday
	got, err := scheduler.NextFireAfter(ref, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// 2024-01-03 is a Wednesday
	want := time.Date(2024, 1, 3, 3, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("want %s, got %s", want, got)
	}
}

func TestNextFireAfter_Weekly_SameDay_BeforeTime(t *testing.T) {
	// ref is Wednesday 02:00, target is Wednesday 03:00 — should fire today
	ref := time.Date(2024, 1, 3, 2, 0, 0, 0, time.UTC) // Wednesday
	cfg := scheduler.Config{Cron: "0 3 * * 3"}
	got, err := scheduler.NextFireAfter(ref, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2024, 1, 3, 3, 0, 0, 0, time.UTC) // same day
	if !got.Equal(want) {
		t.Errorf("want %s, got %s", want, got)
	}
}

func TestNextFireAfter_Weekly_SameDay_AfterTime(t *testing.T) {
	// ref is Wednesday 04:00, target is Wednesday 03:00 — should fire next Wednesday
	ref := time.Date(2024, 1, 3, 4, 0, 0, 0, time.UTC)
	cfg := scheduler.Config{Cron: "0 3 * * 3"}
	got, err := scheduler.NextFireAfter(ref, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2024, 1, 10, 3, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Errorf("want %s, got %s", want, got)
	}
}

func TestParseCron_InvalidFieldCount(t *testing.T) {
	cfg := scheduler.Config{Cron: "0 3 * *"} // only 4 fields
	_, err := scheduler.NextFireAfter(time.Now(), cfg)
	if err == nil {
		t.Fatal("want error for invalid cron, got nil")
	}
}

func TestParseCron_InvalidMinute(t *testing.T) {
	cfg := scheduler.Config{Cron: "99 3 * * *"}
	_, err := scheduler.NextFireAfter(time.Now(), cfg)
	if err == nil {
		t.Fatal("want error for minute=99")
	}
}

func TestParseCron_InvalidWeekday(t *testing.T) {
	cfg := scheduler.Config{Cron: "0 3 * * 7"} // 7 is out of range
	_, err := scheduler.NextFireAfter(time.Now(), cfg)
	if err == nil {
		t.Fatal("want error for weekday=7")
	}
}

// ── Scheduler goroutine tests ─────────────────────────────────────────────────

func TestScheduler_DisabledDoesNotRun(t *testing.T) {
	clock := newFakeClock(time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC))
	store := newMockStore(scheduler.Config{Enabled: false, Cron: "0 3 * * *"})
	runner := newMockRunner()

	_, cancel := startScheduler(store, clock, runner)
	defer cancel()

	store.waitForConfigLoad(t, time.Second)
	clock.Advance(2 * time.Hour) // advance past the scheduled time

	time.Sleep(20 * time.Millisecond)
	if runner.runCount() != 0 {
		t.Errorf("want 0 backup runs when disabled, got %d", runner.runCount())
	}
}

func TestScheduler_EnabledRunsAtScheduledTime(t *testing.T) {
	// 02:00 → scheduled at 03:00 → advance 2h → backup runs
	clock := newFakeClock(time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC))
	store := newMockStore(scheduler.Config{Enabled: true, Cron: "0 3 * * *"})
	runner := newMockRunner()

	_, cancel := startScheduler(store, clock, runner)
	defer cancel()

	store.waitForConfigLoad(t, time.Second)
	time.Sleep(10 * time.Millisecond) // let goroutine reach select
	clock.Advance(2 * time.Hour)

	runner.waitForRun(t, time.Second)
	if runner.runCount() != 1 {
		t.Errorf("want 1 backup run, got %d", runner.runCount())
	}
}

func TestScheduler_SavesLastRunOnSuccess(t *testing.T) {
	clock := newFakeClock(time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC))
	store := newMockStore(scheduler.Config{Enabled: true, Cron: "0 3 * * *"})
	runner := newMockRunner()

	_, cancel := startScheduler(store, clock, runner)
	defer cancel()

	store.waitForConfigLoad(t, time.Second)
	time.Sleep(10 * time.Millisecond)
	clock.Advance(2 * time.Hour)
	runner.waitForRun(t, time.Second)

	time.Sleep(20 * time.Millisecond) // let SaveLastRun complete
	if store.savedCount() == 0 {
		t.Fatal("want last_run saved after backup, got 0 saves")
	}
	saved := store.lastSaved()
	if saved.Status != "ok" {
		t.Errorf("want status=ok, got %q", saved.Status)
	}
	if saved.At == nil {
		t.Error("want non-nil At in last_run")
	}
}

func TestScheduler_SavesLastRunOnError(t *testing.T) {
	clock := newFakeClock(time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC))
	store := newMockStore(scheduler.Config{Enabled: true, Cron: "0 3 * * *"})
	runner := newMockRunner()
	runner.err = errors.New("drive connection refused")

	_, cancel := startScheduler(store, clock, runner)
	defer cancel()

	store.waitForConfigLoad(t, time.Second)
	time.Sleep(10 * time.Millisecond)
	clock.Advance(2 * time.Hour)
	runner.waitForRun(t, time.Second)

	time.Sleep(20 * time.Millisecond)
	saved := store.lastSaved()
	if saved.Status != "error" {
		t.Errorf("want status=error, got %q", saved.Status)
	}
	if saved.Error == "" {
		t.Error("want non-empty Error in last_run")
	}
}

func TestScheduler_MissedRunFiresImmediately(t *testing.T) {
	// Simulate a server restart: last run was at 01:00, next scheduled was 03:00,
	// but now it is 04:00 — the backup should fire without waiting.
	lastAt := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	clock := newFakeClock(time.Date(2024, 1, 1, 4, 0, 0, 0, time.UTC))

	store := newMockStore(scheduler.Config{Enabled: true, Cron: "0 3 * * *"})
	store.lastRun = scheduler.LastRun{At: &lastAt, Status: "ok"}
	runner := newMockRunner()

	_, cancel := startScheduler(store, clock, runner)
	defer cancel()

	runner.waitForRun(t, time.Second)
	if runner.runCount() != 1 {
		t.Errorf("want 1 immediate backup for missed run, got %d", runner.runCount())
	}
}

func TestScheduler_NoMissedRunWhenRecentlyRan(t *testing.T) {
	// Last run was at 03:05 (after the 03:00 scheduled time), current time is 03:10.
	// Next scheduled run is 03:00 tomorrow — no missed run.
	lastAt := time.Date(2024, 1, 1, 3, 5, 0, 0, time.UTC)
	clock := newFakeClock(time.Date(2024, 1, 1, 3, 10, 0, 0, time.UTC))

	store := newMockStore(scheduler.Config{Enabled: true, Cron: "0 3 * * *"})
	store.lastRun = scheduler.LastRun{At: &lastAt, Status: "ok"}
	runner := newMockRunner()

	_, cancel := startScheduler(store, clock, runner)
	defer cancel()

	store.waitForConfigLoad(t, time.Second)
	time.Sleep(30 * time.Millisecond) // let goroutine settle into the sleep
	if runner.runCount() != 0 {
		t.Errorf("want 0 immediate runs, got %d", runner.runCount())
	}
}

func TestScheduler_ReconfigureWakesGoroutine(t *testing.T) {
	// Scheduler starts disabled. Enable it via Reconfigure and verify it picks up the change.
	clock := newFakeClock(time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC))
	store := newMockStore(scheduler.Config{Enabled: false, Cron: "0 3 * * *"})
	runner := newMockRunner()

	sched, cancel := startScheduler(store, clock, runner)
	defer cancel()

	store.waitForConfigLoad(t, time.Second)

	// Enable the scheduler and signal a config change
	store.setConfig(scheduler.Config{Enabled: true, Cron: "0 3 * * *"})
	sched.Reconfigure()

	// Wait for the goroutine to re-read config, then advance time to trigger the backup
	store.waitForConfigLoad(t, time.Second)
	time.Sleep(10 * time.Millisecond)
	clock.Advance(2 * time.Hour)

	runner.waitForRun(t, time.Second)
}

func TestScheduler_PanicRecoversAndRestarts(t *testing.T) {
	// The first Run call panics. The goroutine should recover, restart,
	// and succeed on the second scheduled run.
	clock := newFakeClock(time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC))
	store := newMockStore(scheduler.Config{Enabled: true, Cron: "0 3 * * *"})
	runner := newPanicRunner()

	_, cancel := startScheduler(store, clock, runner)
	defer cancel()

	// First advance: goroutine fires, runner panics, goroutine recovers.
	store.waitForConfigLoad(t, time.Second)
	time.Sleep(10 * time.Millisecond)
	clock.Advance(2 * time.Hour)

	// The panicRestartDelay is 30s in production, but the fake clock lets us skip it.
	time.Sleep(20 * time.Millisecond) // let recovery path reach clock.After(panicRestartDelay)
	clock.Advance(30 * time.Second)   // fire the restart timer (matches panicRestartDelay)

	// Second advance: goroutine restarted, runs successfully at next 03:00 (tomorrow).
	store.waitForConfigLoad(t, time.Second)
	time.Sleep(10 * time.Millisecond)
	clock.Advance(25 * time.Hour)

	select {
	case <-runner.ran:
		// success
	case <-time.After(2 * time.Second):
		t.Fatal("goroutine did not recover and run backup after panic")
	}
}

func TestScheduler_ShutdownOnContextCancel(t *testing.T) {
	clock := newFakeClock(time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC))
	store := newMockStore(scheduler.Config{Enabled: true, Cron: "0 3 * * *"})
	runner := newMockRunner()

	_, cancel := startScheduler(store, clock, runner)
	store.waitForConfigLoad(t, time.Second)

	cancel() // signal shutdown
	time.Sleep(50 * time.Millisecond)
	// No assertion needed — the test passes if it doesn't deadlock or panic.
}

func TestScheduler_MultipleRunsOverTime(t *testing.T) {
	clock := newFakeClock(time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC))
	store := newMockStore(scheduler.Config{Enabled: true, Cron: "0 3 * * *"})
	runner := newMockRunner()

	_, cancel := startScheduler(store, clock, runner)
	defer cancel()

	for i := range 3 {
		store.waitForConfigLoad(t, time.Second)
		time.Sleep(10 * time.Millisecond)
		clock.Advance(25 * time.Hour)
		runner.waitForRun(t, time.Second)
		_ = fmt.Sprintf("run %d complete", i+1) // avoid unused var
	}
	if runner.runCount() != 3 {
		t.Errorf("want 3 backup runs over 3 days, got %d", runner.runCount())
	}
}
