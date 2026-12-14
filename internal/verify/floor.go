package verify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ianeff/sluice/internal/orchestrator"
)

const (
	defaultTailBytes = 16384
	killWaitDelay    = 2 * time.Second
)

// Floor runs a repository's deterministic verification commands sequentially
// inside isolated Unix process groups, satisfying [orchestrator.Verifier].
type Floor struct {
	TailBytes int // max trailing stdout+stderr bytes retained; <= 0 uses 16384
}

// New returns a [Floor] retaining the last 16384 bytes of combined output.
func New() *Floor {
	return &Floor{TailBytes: defaultTailBytes}
}

// RunFloor executes cmds one by one in worktreeDir under a shared timeout,
// short-circuiting on the first non-zero exit or timeout.
func (f *Floor) RunFloor(ctx context.Context, worktreeDir string, cmds [][]string, timeout time.Duration) (orchestrator.VerifyResult, error) {
	if err := ctx.Err(); err != nil {
		return orchestrator.VerifyResult{}, err
	}
	if len(cmds) == 0 {
		return orchestrator.VerifyResult{}, fmt.Errorf("verify commands empty: %w", orchestrator.ErrInvalidConfig)
	}
	if timeout <= 0 {
		return orchestrator.VerifyResult{}, fmt.Errorf("verify timeout %s must be > 0: %w", timeout, orchestrator.ErrInvalidConfig)
	}

	limit := f.TailBytes
	if limit <= 0 {
		limit = defaultTailBytes
	}
	tail := &tailBuffer{cap: limit}
	deadline := time.Now().Add(timeout)

	results := make([]orchestrator.CommandResult, 0, len(cmds))
	for _, argv := range cmds {
		if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
			return orchestrator.VerifyResult{}, fmt.Errorf("empty verify command: %w", orchestrator.ErrInvalidConfig)
		}

		res, err := runCommand(ctx, worktreeDir, argv, deadline, tail)
		if err != nil {
			return orchestrator.VerifyResult{}, err
		}
		results = append(results, res)

		if res.ExitCode != 0 || res.TimedOut {
			out := tail.String()
			if res.TimedOut {
				out += "\n[sluice: verify timed out]"
			}
			return orchestrator.VerifyResult{
				Green:      false,
				Commands:   results,
				OutputTail: out,
			}, nil
		}
	}

	return orchestrator.VerifyResult{
		Green:      true,
		Commands:   results,
		OutputTail: tail.String(),
	}, nil
}

func runCommand(ctx context.Context, worktreeDir string, argv []string, deadline time.Time, tail *tailBuffer) (orchestrator.CommandResult, error) {
	runCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...) //nolint:gosec // G204: operator-configured verify argv from sluice.toml, executed without a shell
	cmd.Dir = worktreeDir
	cmd.Stdout = tail
	cmd.Stderr = tail
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = killWaitDelay

	// Run the command.
	start := time.Now()
	err := cmd.Run()
	dur := time.Since(start).Milliseconds()

	// 1. Command passed.
	if err == nil {
		return orchestrator.CommandResult{
			Argv:       slices.Clone(argv),
			ExitCode:   0,
			DurationMS: dur,
		}, nil
	}

	// 2. Operator hit Ctrl-C (parent ctx cancelled) -> propagate error.
	if ctx.Err() != nil {
		return orchestrator.CommandResult{}, ctx.Err()
	}

	// 3. Floor deadline expired -> normal verify failure with TimedOut: true.
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return orchestrator.CommandResult{
			Argv:       slices.Clone(argv),
			ExitCode:   -1,
			DurationMS: dur,
			TimedOut:   true,
		}, nil
	}

	// 4. Process ran and exited non-zero (e.g. failing go test) -> normal verify failure.
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return orchestrator.CommandResult{
			Argv:       slices.Clone(argv),
			ExitCode:   exitErr.ExitCode(),
			DurationMS: dur,
		}, nil
	}

	// 5. Could not even start (e.g. binary not installed) -> infra halt (exit 2).
	return orchestrator.CommandResult{}, fmt.Errorf("exec %q: %w", argv[0], err)
}
