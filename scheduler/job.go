package scheduler

import "context"

// Job is the work the scheduler runs. Run returns a short description of
// what it produced (a file name, a count), kept in LastRun.Filename.
type Job interface {
	Run(ctx context.Context) (result string, err error)
}

// JobFunc adapts a function to Job.
type JobFunc func(ctx context.Context) (string, error)

func (f JobFunc) Run(ctx context.Context) (string, error) { return f(ctx) }
