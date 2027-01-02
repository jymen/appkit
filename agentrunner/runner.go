// Package agentrunner runs one non-interactive Codex CLI task at a time.
// The caller owns scheduling, trusted instructions and domain validation.
package agentrunner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

var (
	ErrBusy     = errors.New("agentrunner: runner busy")
	ErrOutput   = errors.New("agentrunner: invalid or oversized output")
	ErrNoSearch = errors.New("agentrunner: no completed web search")
)

// Runner must not be copied after first use. Its zero value uses codex on PATH
// and a two minute deadline. Configure before sharing between goroutines.
type Runner struct {
	Executable string
	Timeout    time.Duration
	busy       atomic.Bool
}

// Request contains trusted profile instructions and a JSON object schema.
// LiveSearch requires a completed search event before returning a result.
type Request struct {
	Instructions, Task string
	Schema             json.RawMessage
	LiveSearch         bool
}

type Result struct {
	Message  json.RawMessage
	Searches int
}

// Run passes instructions via stdin, never through a shell or command arguments.
// The schema guides Codex. Validate the returned JSON object's fields separately.
func (r *Runner) Run(ctx context.Context, q Request) (Result, error) {
	if !r.busy.CompareAndSwap(false, true) {
		return Result{}, ErrBusy
	}
	defer r.busy.Store(false)
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	var schema struct{ Type string }
	if r.Timeout < 0 || strings.TrimSpace(q.Instructions) == "" || strings.TrimSpace(q.Task) == "" || json.Unmarshal(q.Schema, &schema) != nil || schema.Type != "object" {
		return Result{}, errors.New("agentrunner: expected instructions, task, object schema and nonnegative timeout")
	}
	timeout := r.Timeout
	if timeout == 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	binary := r.Executable
	if binary == "" {
		binary = "codex"
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return Result{}, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return Result{}, err
	}
	dir, err := os.MkdirTemp("", "agentrunner-*")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(dir)
	schemaPath, out := filepath.Join(dir, "schema.json"), filepath.Join(dir, "result.json")
	if err = os.WriteFile(schemaPath, q.Schema, 0600); err != nil {
		return Result{}, err
	}
	search := "disabled"
	if q.LiveSearch {
		search = "live"
	}
	cmd := exec.CommandContext(ctx, path, "exec", "--ephemeral", "--ignore-user-config", "--no-read-memories", "--no-subagents", "--sandbox", "read-only", "--web-search", search, "--skip-git-repo-check", "--json", "--output-schema", schemaPath, "--output-last-message", out, "-")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"), "TMPDIR=" + dir}
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = strings.NewReader(q.Instructions + "\n\n" + q.Task)
	var events eventLog
	cmd.Stdout = &events
	err = cmd.Run()
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	if events.over {
		return Result{}, ErrOutput
	}
	if err != nil {
		return Result{}, fmt.Errorf("agentrunner: codex exec: %w", err)
	}
	var result Result
	scan := bufio.NewScanner(bytes.NewReader(events.buf.Bytes()))
	scan.Buffer(nil, maxEvents)
	for scan.Scan() {
		var e struct {
			Type string
			Item struct{ Type string }
		}
		if json.Unmarshal(scan.Bytes(), &e) != nil {
			return Result{}, ErrOutput
		}
		if e.Type == "item.completed" && e.Item.Type == "web_search" {
			result.Searches++
		}
	}
	if scan.Err() != nil {
		return Result{}, ErrOutput
	}
	if q.LiveSearch && result.Searches == 0 {
		return Result{}, ErrNoSearch
	}
	file, err := os.Open(out)
	if err != nil {
		return Result{}, fmt.Errorf("%w: missing result", ErrOutput)
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxResult+1))
	if err != nil || len(raw) > maxResult || !json.Valid(raw) || bytes.TrimSpace(raw)[0] != '{' {
		return Result{}, ErrOutput
	}
	result.Message = raw
	return result, nil
}

const maxEvents = 8 << 20
const maxResult = 1 << 20

type eventLog struct {
	buf  bytes.Buffer
	over bool
}

func (l *eventLog) Write(b []byte) (int, error) {
	if l.buf.Len()+len(b) > maxEvents {
		l.over = true
		return 0, ErrOutput
	}
	return l.buf.Write(b)
}
