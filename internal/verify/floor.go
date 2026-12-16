package verify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/sandbox"
)

const (
	defaultTailBytes = 16384
	killWaitDelay    = 2 * time.Second
)

// UnconfinedNote is recorded in [orchestrator.Run.NotChecked] when the verify
// floor ran without the OS kernel sandbox, so writer-produced code executed
// on the host with only a scrubbed environment between it and the operator.
const UnconfinedNote = "verify_sandbox (unavailable; verify commands ran on the host with a scrubbed environment)"

// Confiner runs a command inside an OS kernel sandbox; [sandbox.Sandbox]
// satisfies it.
type Confiner interface {
	Available() bool
	Wrap(p sandbox.Policy, bin string, args []string) (wrappedBin string, wrappedArgs []string, cleanup func() error, err error)
}

// Floor runs a repository's deterministic verification commands sequentially
// inside isolated Unix process groups, satisfying [orchestrator.Verifier].
//
// Every command gets an environment reduced to [sandbox.BaseEnv], so no
// credential or agent socket reaches code the writer produced. When Sandbox
// is available, every command additionally runs confined: the worktree and
// the rest of the host are read-only, [sandbox.DefaultHiddenPaths] are
// unreadable, network access is limited to loopback, and HOME, TMPDIR, and
// GOCACHE point into a [sandbox.Scratch] created fresh for each RunFloor call
// and removed afterwards. Go commands therefore need every module already in
// the host module cache.
type Floor struct {
	TailBytes int      // max trailing stdout+stderr bytes retained; <= 0 uses 16384
	Sandbox   Confiner // confines each command when non-nil and available
}

// New returns an unconfined [Floor] retaining the last 16384 bytes of
// combined output.
func New() *Floor {
	return &Floor{TailBytes: defaultTailBytes}
}

// NewConfined returns a [Floor] like [New] that confines commands with c.
func NewConfined(c Confiner) *Floor {
	return &Floor{TailBytes: defaultTailBytes, Sandbox: c}
}

// RunFloor executes spec.Commands one by one in spec.WorktreeDir under a
// shared spec.Timeout, short-circuiting on the first non-zero exit or
// timeout. When f has no available sandbox it fails with
// [orchestrator.ErrInvalidConfig] if spec.RequireKernelSandbox is set, and
// otherwise runs unconfined and reports [UnconfinedNote].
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

	run, notChecked, cleanup, err := f.launcher(spec)
	if err != nil {
		return orchestrator.VerifyResult{}, err
	}
	defer func() {
		if err := cleanup(); err != nil {
			slog.Warn("clean up verify scratch", "err", err)
		}
	}()

	res, err := f.runAll(ctx, spec.WorktreeDir, cmds, timeout, run)
	if err != nil {
		return orchestrator.VerifyResult{}, err
	}
	res.NotChecked = notChecked
	return res, nil
}

// launcher prepares how each verify command is started: confined under a
// fresh scratch tree when f.Sandbox is available, unconfined otherwise.
func (f *Floor) launcher(spec orchestrator.VerifySpec) (launch, []string, func() error, error) {
	baseEnv := sandbox.BaseEnv(os.Environ())
	if f.Sandbox == nil || !f.Sandbox.Available() {
		if spec.RequireKernelSandbox {
			return nil, nil, nil, fmt.Errorf("verify floor: %w: %w", sandbox.ErrUnavailable, orchestrator.ErrInvalidConfig)
		}
		direct := func(bin string, args []string) (string, []string, []string, func() error, error) {
			return bin, args, baseEnv, func() error { return nil }, nil
		}
		return direct, []string{UnconfinedNote}, func() error { return nil }, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("resolve home for verify sandbox: %w", err)
	}
	scratch, err := sandbox.NewScratch()
	if err != nil {
		return nil, nil, nil, err
	}
	env := scratch.Env(baseEnv)
	policy := sandbox.Policy{
		WritablePaths: []string{scratch.Root},
		HiddenPaths:   sandbox.DefaultHiddenPaths(home),
	}
	confined := func(bin string, args []string) (string, []string, []string, func() error, error) {
		wbin, wargs, cleanup, err := f.Sandbox.Wrap(policy, bin, args)
		return wbin, wargs, env, cleanup, err
	}
	return confined, nil, scratch.Remove, nil
}

// launch maps a resolved command to the binary, arguments, and environment
// to execute, plus a cleanup to run after it exits.
type launch func(bin string, args []string) (wrappedBin string, wrappedArgs, env []string, cleanup func() error, err error)

func (f *Floor) runAll(ctx context.Context, worktreeDir string, cmds [][]string, timeout time.Duration, run launch) (orchestrator.VerifyResult, error) {
	limit := f.TailBytes
	if limit <= 0 {
		limit = defaultTailBytes
	}
	tail := &tailBuffer{cap: limit}
	deadline := time.Now().Add(timeout)

	results := make([]orchestrator.CommandResult, 0, len(cmds))
	for _, argv := range cmds {
		res, err := runCommand(ctx, worktreeDir, argv, deadline, tail, run)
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

func runCommand(ctx context.Context, worktreeDir string, argv []string, deadline time.Time, tail *tailBuffer, run launch) (orchestrator.CommandResult, error) {
	runCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	bin, err := resolveCommand(worktreeDir, argv[0])
	if err != nil {
		return orchestrator.CommandResult{}, err
	}
	wbin, wargs, env, cleanup, err := run(bin, argv[1:])
	if err != nil {
		return orchestrator.CommandResult{}, fmt.Errorf("sandbox verify command %q: %w", argv[0], err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			slog.Warn("clean up verify sandbox profile", "err", err)
		}
	}()

	cmd := exec.CommandContext(runCtx, wbin, wargs...) //nolint:gosec // G204: operator-configured verify argv from sluice.toml, executed without a shell
	cmd.Dir = worktreeDir
	cmd.Env = env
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

	start := time.Now()
	err = cmd.Run()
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

// resolveCommand turns name into an absolute path before any sandbox wrapper
// sees it, so a missing binary surfaces as [exec.ErrNotFound] rather than as
// the wrapper's own non-zero exit. A name with a slash resolves against
// worktreeDir, matching where the command runs.
func resolveCommand(worktreeDir, name string) (string, error) {
	if !strings.ContainsRune(name, '/') {
		bin, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("exec %q: %w", name, err)
		}
		return filepath.Abs(bin)
	}
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(worktreeDir, path)
	}
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("exec %q: %w", name, err)
	}
	return path, nil
}
