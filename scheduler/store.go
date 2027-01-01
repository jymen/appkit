package scheduler

import "context"

// Store keeps the schedule and the last run, wherever the app wants.
type Store interface {
	// LoadConfig reads the schedule. Called before every wait, so a changed
	// schedule applies at the next Reconfigure or within five minutes.
	LoadConfig(ctx context.Context) (Config, error)
	// LoadLastRun reads the last run; a zero LastRun means never run.
	LoadLastRun(ctx context.Context) (LastRun, error)
	// SaveLastRun overwrites the last run.
	SaveLastRun(ctx context.Context, run LastRun) error
}
