// Package verify runs a repository's deterministic checks over a worktree
// and decides, from what actually ran, whether they passed.
package verify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/sandbox"
)

const defaultTailBytes = 16384

// UnconfinedNote is recorded in [orchestrator.Run.NotChecked] when the verify
// floor ran without the OS kernel sandbox, so writer-produced code executed
// on the host with only a scrubbed environment between it and the operator.
const UnconfinedNote = "verify_sandbox (unavailable; verify commands ran on the host with a scrubbed environment)"

// ErrCheckNotRun reports that a verify command did not run to completion
// because its execution environment failed, so its absence says nothing about
// the code under test.
var ErrCheckNotRun = errors.New("verify command did not run")

// Executor runs one command and reports what happened to it;
// [*executor.Host] satisfies it.
type Executor interface {
	Mode(requireSandbox bool) (executor.Mode, error)
	Run(ctx context.Context, req executor.Request) executor.Outcome
}

// Floor runs a repository's deterministic verification commands in order
// through an [Executor], satisfying [orchestrator.Verifier]. It owns the
// command order, the shared deadline, the bounded output tail for the next
// writer prompt, and each command's whole output in
// [orchestrator.CommandResult.Output]; the
// Executor owns starting, confining, and supervising each process.
//
// Every command gets an environment reduced to [sandbox.BaseEnv], so no
// credential or agent socket reaches code the writer produced. When the
// Executor confines, every command additionally runs with the worktree and
// the rest of the host read-only, [sandbox.DefaultHiddenPaths] unreadable,
// network access limited to loopback, and HOME, TMPDIR, and GOCACHE pointed
// into a [sandbox.Scratch] created fresh for each RunFloor call and removed
// afterwards. Go commands therefore need every module already in the host
// module cache.
//
// A command that exits non-zero, dies by signal, or runs past the deadline
// after starting is a failed check, and so is a floor whose earlier commands
// used up the deadline. A command that otherwise never started is not a check
// result at all: RunFloor returns [ErrCheckNotRun] instead.
type Floor struct {
	TailBytes int      // max trailing stdout+stderr bytes retained; <= 0 uses 16384
	Exec      Executor // required; runs every command
}

// New returns a [Floor] that runs commands through x and retains the last
// 16384 bytes of combined output.
func New(x Executor) *Floor {
	return &Floor{TailBytes: defaultTailBytes, Exec: x}
}

// RunFloor executes spec.Commands one by one in spec.WorktreeDir under a
// shared spec.Timeout, short-circuiting on the first failed check. It fails
// with [orchestrator.ErrInvalidConfig] when the command list or timeout is
// invalid or when spec.RequireKernelSandbox is set and the Executor cannot
// confine; with [orchestrator.ErrSetupFailed] and [ErrCheckNotRun] when the
// home or scratch directory could not be prepared; with [ErrCheckNotRun] when a command could not be set up or
// started; and with the context's error when ctx is canceled. After either of
// the last two, the result still lists every command attempted, the failing
// one last. Running unconfined reports [UnconfinedNote].
func (f *Floor) RunFloor(ctx context.Context, spec orchestrator.VerifySpec) (orchestrator.VerifyResult, error) {
	if err := ctx.Err(); err != nil {
		return orchestrator.VerifyResult{}, err
	}
	cmds, timeout := spec.Commands, spec.Timeout
	if len(cmds) == 0 {
		return orchestrator.VerifyResult{}, fmt.Errorf("verify commands empty: %w", orchestrator.ErrInvalidConfig)
	}
	if timeout <= 0 {
		return orchestrator.VerifyResult{}, fmt.Errorf("verify timeout %s must be > 0: %w", timeout, orchestrator.ErrInvalidConfig)
	}
	for _, argv := range cmds {
		if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
			return orchestrator.VerifyResult{}, fmt.Errorf("empty verify command: %w", orchestrator.ErrInvalidConfig)
		}
	}

	mode, err := f.Exec.Mode(spec.RequireKernelSandbox)
	if err != nil {
		return orchestrator.VerifyResult{}, fmt.Errorf("verify floor: %w: %w", err, orchestrator.ErrInvalidConfig)
	}
	tmpl, notChecked, cleanup, err := prepare(mode, spec.WorktreeDir)
	if err != nil {
		return orchestrator.VerifyResult{}, fmt.Errorf("prepare verify environment: %w: %w: %w", err, orchestrator.ErrSetupFailed, ErrCheckNotRun)
	}
	defer func() {
		if err := cleanup(); err != nil {
			slog.Warn("clean up verify scratch", "err", err)
		}
	}()

	res, err := f.runAll(ctx, tmpl, cmds, timeout)
	res.NotChecked = notChecked
	return res, err
}

// prepare builds the request template every verify command shares: a fresh
// scratch tree and a read-only policy when confined, the scrubbed host
// environment otherwise.
func prepare(mode executor.Mode, worktreeDir string) (executor.Request, []string, func() error, error) {
	tmpl := executor.Request{Mode: mode, Dir: worktreeDir, Env: sandbox.BaseEnv(os.Environ())}
	if mode == executor.Unconfined {
		return tmpl, []string{UnconfinedNote}, func() error { return nil }, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return executor.Request{}, nil, nil, fmt.Errorf("resolve home for verify sandbox: %w", err)
	}
	scratch, err := sandbox.NewScratch()
	if err != nil {
		return executor.Request{}, nil, nil, err
	}
	tmpl.Env = scratch.Env(tmpl.Env)
	tmpl.Policy = sandbox.Policy{
		WritablePaths: []string{scratch.Root},
		HiddenPaths:   sandbox.DefaultHiddenPaths(home),
	}
	return tmpl, nil, scratch.Remove, nil
}

func (f *Floor) runAll(ctx context.Context, tmpl executor.Request, cmds [][]string, timeout time.Duration) (orchestrator.VerifyResult, error) {
	limit := f.TailBytes
	if limit <= 0 {
		limit = defaultTailBytes
	}
	tail := &tailBuffer{cap: limit}
	deadline := time.Now().Add(timeout)

	results := make([]orchestrator.CommandResult, 0, len(cmds))
	for i, argv := range cmds {
		req := tmpl
		whole := executor.NewCapture(0)
		both := io.MultiWriter(tail, whole)
		req.Argv, req.Stdout, req.Stderr, req.Deadline = argv, both, both, deadline
		out := f.Exec.Run(ctx, req)
		res, err := checkResult(ctx, argv, out)
		res.Output = whole.String()
		// Earlier commands spent the shared deadline, so the floor itself
		// ran out of time.
		if i > 0 && out.Phase == executor.DeadlineExceeded && !out.Started {
			res.TimedOut, err = true, nil
		}
		results = append(results, res)
		if err != nil {
			return orchestrator.VerifyResult{Commands: results, OutputTail: tail.String()}, err
		}

		if res.ExitCode != 0 || res.TimedOut {
			output := tail.String()
			if res.TimedOut {
				output += "\n[sluice: verify timed out]"
			}
			return orchestrator.VerifyResult{
				Green:      false,
				Commands:   results,
				OutputTail: output,
			}, nil
		}
	}

	return orchestrator.VerifyResult{
		Green:      true,
		Commands:   results,
		OutputTail: tail.String(),
	}, nil
}

// checkResult turns one command's [executor.Outcome] into a check result. It
// also returns an error when the outcome says nothing about the code under
// test; the result then still records what was attempted.
func checkResult(ctx context.Context, argv []string, out executor.Outcome) (orchestrator.CommandResult, error) {
	res := orchestrator.CommandResult{
		Argv:       slices.Clone(argv),
		ExitCode:   -1,
		DurationMS: out.Duration.Milliseconds(),
		Execution:  execution(out),
	}
	switch out.Phase {
	case executor.Exited:
		res.ExitCode = out.ExitCode
		return res, nil
	case executor.DeadlineExceeded:
		if !out.Started {
			return res, fmt.Errorf("verify command %q: %s: %w", argv[0], out.Reason, ErrCheckNotRun)
		}
		res.TimedOut = true
		return res, nil
	case executor.Canceled:
		if err := ctx.Err(); err != nil {
			return res, err
		}
		return res, context.Canceled
	default:
		return res, fmt.Errorf("verify command %q: %s: %w", argv[0], out.Reason, ErrCheckNotRun)
	}
}

// execution converts what the executor observed into the record the run
// keeps. It copies no output and no environment.
func execution(out executor.Outcome) *orchestrator.Execution {
	x := &orchestrator.Execution{
		Mode:       string(out.Mode),
		Backend:    string(out.Backend),
		Started:    out.Started,
		Outcome:    orchestrator.ExecOutcome(out.Phase),
		DurationMS: out.Duration.Milliseconds(),
		Reason:     out.Reason,
	}
	if out.Phase == executor.Exited {
		x.ExitCode = &out.ExitCode
	}
	return x
}
