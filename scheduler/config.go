package scheduler

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Config is the job's schedule, read from the Store before every wait.
type Config struct {
	Enabled bool   `json:"enabled"`
	Cron    string `json:"cron"` // 5-field cron: "M H * * [W]"
}

// LastRun is the outcome of the job's last run, kept by the Store.
type LastRun struct {
	At       *time.Time `json:"at"`
	Status   string     `json:"status"` // "ok" | "error"
	Filename string     `json:"filename"`
	Error    string     `json:"error,omitempty"`
}

// cronFields holds the parsed, relevant fields of a 5-field cron expression.
// Only minute, hour, and weekday are used; dom and month are ignored.
type cronFields struct {
	minute  int
	hour    int
	weekday *int // nil = daily; 0=Sunday … 6=Saturday
}

// parseCron parses a standard 5-field cron expression (minute hour dom month weekday).
// Wildcards (*) are accepted for dom and month. Weekday * means daily.
func parseCron(expr string) (cronFields, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return cronFields{}, fmt.Errorf("cron must have 5 fields, got %d in %q", len(fields), expr)
	}
	minute, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return cronFields{}, fmt.Errorf("invalid minute %q: %w", fields[0], err)
	}
	hour, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return cronFields{}, fmt.Errorf("invalid hour %q: %w", fields[1], err)
	}
	cf := cronFields{minute: minute, hour: hour}
	if fields[4] != "*" {
		wd, err := parseCronField(fields[4], 0, 6)
		if err != nil {
			return cronFields{}, fmt.Errorf("invalid weekday %q: %w", fields[4], err)
		}
		cf.weekday = &wd
	}
	return cf, nil
}

func parseCronField(s string, min, max int) (int, error) {
	if s == "*" {
		return min, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("expected integer or *, got %q", s)
	}
	if v < min || v > max {
		return 0, fmt.Errorf("%d out of range [%d, %d]", v, min, max)
	}
	return v, nil
}

// NextFireAfter returns the next time cfg.Cron should fire, strictly after ref.
// For daily crons (weekday=*) it returns the next HH:MM today or tomorrow.
// For weekly crons it returns the next matching weekday+HH:MM within the next 8 days.
// Exported so startup code and tests can call it directly.
func NextFireAfter(ref time.Time, cfg Config) (time.Time, error) {
	cf, err := parseCron(cfg.Cron)
	if err != nil {
		return time.Time{}, err
	}
	// Truncate to minute to avoid sub-minute drift accumulation.
	base := ref.Truncate(time.Minute)

	if cf.weekday == nil {
		candidate := time.Date(base.Year(), base.Month(), base.Day(),
			cf.hour, cf.minute, 0, 0, base.Location())
		if !candidate.After(base) {
			candidate = candidate.Add(24 * time.Hour)
		}
		return candidate, nil
	}

	target := time.Weekday(*cf.weekday)
	for i := range 8 {
		day := base.AddDate(0, 0, i)
		candidate := time.Date(day.Year(), day.Month(), day.Day(),
			cf.hour, cf.minute, 0, 0, base.Location())
		if candidate.Weekday() == target && candidate.After(base) {
			return candidate, nil
		}
	}
	return time.Time{}, fmt.Errorf("could not find next fire time for %q after %s", cfg.Cron, ref)
}
