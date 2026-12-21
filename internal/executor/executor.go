// Package executor runs one command for an agent turn or a verify check and
// reports what happened to it: whether the command itself started, how it
// ended, and how long it took. It owns process supervision and the kernel
// sandbox wrapper; it knows nothing about vendors, git, or run state.
package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ianeff/sluice/internal/sandbox"
)

// killWaitDelay bounds how long Run waits for output pipes to drain after the
// process group has been killed.
const killWaitDelay = 2 * time.Second

// ErrSandboxRequired reports that a caller required the kernel sandbox and the
// host has none.
var ErrSandboxRequired = errors.New("kernel sandbox required but unavailable")

// Mode says whether a command runs inside the kernel sandbox.
type Mode string

const (
	// Confined runs the command inside the [sandbox.Sandbox] under
	// [Request.Policy].
	Confined Mode = "confined"
	// Unconfined runs the command directly on the host.
	Unconfined Mode = "unconfined"
)

// Phase is how a [Run] call ended.
type Phase string

const (
	// SetupFailed means the requested command never ran because the
	// execution environment could not be prepared or the sandbox wrapper
	// exited before handing control to the command.
	SetupFailed Phase = "setup_failed"
	// StartFailed means the environment was ready but the command could not
	// be started inside it: a missing executable, a bad working directory,
	// or an exec error.
	StartFailed Phase = "start_failed"
	// Exited means the command started and ran to its own end;
	// [Outcome.ExitCode] is its status. A command killed by a signal sluice
	// did not send counts, as 128 plus the signal number — the status bwrap
	// reports for it — with the signal named in [Outcome.Reason].
	Exited Phase = "exited"
	// DeadlineExceeded means [Request.Deadline] passed and the process group
	// was killed. [Outcome.Started] says whether the command had started.
	DeadlineExceeded Phase = "deadline_exceeded"
	// Canceled means the caller's context was canceled and the process group
	// was killed.
	Canceled Phase = "canceled"
)

// Outcome is what [Host.Run] observed about one command.
type Outcome struct {
	Mode Mode
	// Backend is the sandbox wrapper of a [Confined] request, or
	// [sandbox.BackendNone].
	Backend sandbox.Backend
	Phase   Phase
	// Started is true only when the trampoline reported that it handed
	// control to the requested command. A wrapper exit status never sets it.
	Started bool
	// ExitCode is the command's exit status. It is meaningful only when
	// Phase is [Exited]; otherwise it is -1.
	ExitCode int
	Duration time.Duration
	// Reason explains a signal death or a non-[Exited] phase in words sluice
	// wrote. It never
	// contains the command's own output or environment.
	Reason string
}

// Request is one command for [Host.Run].
type Request struct {
	Mode Mode
	// Argv is the command and its arguments. A bare name is looked up on the
	// PATH in Env from inside the execution environment; a name containing a
	// slash is resolved against Dir.
	Argv []string
	// Dir is the absolute working directory for the command.
	Dir string
	// Env is the command's complete environment; nothing from the sluice
	// process is added.
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Policy is what the command may touch when Mode is [Confined]. It is
	// ignored when Mode is [Unconfined].
	Policy sandbox.Policy
	// Deadline kills the process group when reached. The zero value means no
	// deadline.
	Deadline time.Time
}

// Host runs commands on this machine, confined by an optional
// [sandbox.Sandbox]. Every command is started through the sluice binary's
// trampoline (see [RunTrampoline]) so that a failure of the sandbox wrapper
// is never mistaken for the command's own exit status. Host never runs a
// [Confined] request unconfined.
type Host struct {
	sandbox *sandbox.Sandbox
	// self is the absolute path of a binary whose entry point dispatches
	// [TrampolineArg] to [RunTrampoline].
	self string
	// held is inherited by every command; nil adds nothing.
	held *os.File
}

// New returns a [Host] that confines with sb (nil means no sandbox) and
// starts commands through the trampoline in the running executable, which
// must dispatch [TrampolineArg] to [RunTrampoline] before anything else.
func New(sb *sandbox.Sandbox) (*Host, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate sluice executable for trampoline: %w", err)
	}
	return &Host{sandbox: sb, self: self}, nil
}

// Holding returns a copy of h whose commands each inherit f's descriptor, so
// that a lock taken on f stays held after the caller closes it or dies, until
// every process that kept the descriptor has exited. h itself is unchanged, and
// a nil f adds nothing. f must stay open while the returned Host runs commands.
func (h *Host) Holding(f *os.File) *Host {
	c := *h
	c.held = f
	return &c
}

// Mode returns the mode a command must use: [Confined] when the sandbox is
// available, otherwise [Unconfined] unless requireSandbox is set, in which
// case it fails with [ErrSandboxRequired]. Callers choose vendor arguments
// from this answer before building a [Request].
func (h *Host) Mode(requireSandbox bool) (Mode, error) {
	if h.sandbox.Available() {
		return Confined, nil
	}
	if requireSandbox {
		return "", ErrSandboxRequired
	}
	return Unconfined, nil
}

// Backend reports which sandbox wrapper confines [Confined] requests, or
// [sandbox.BackendNone].
func (h *Host) Backend() sandbox.Backend {
	return h.sandbox.Backend()
}

// Run starts req in its own process group, waits for it, and reports the
// [Outcome]. It kills the whole group when req.Deadline passes, ctx is
// canceled, or the command ends leaving processes behind, and removes any sandbox profile it wrote on every path. Run
// reports every failure through the Outcome; it returns no error.
func (h *Host) Run(ctx context.Context, req Request) Outcome {
	start := time.Now()
	out := Outcome{Mode: req.Mode, ExitCode: -1}
	if req.Mode == Confined {
		out.Backend = h.Backend()
	}
	finish := func(phase Phase, reason string) Outcome {
		out.Phase, out.Reason, out.Duration = phase, reason, time.Since(start)
		return out
	}
	if err := ctx.Err(); err != nil {
		return finish(Canceled, "canceled before start")
	}
	if len(req.Argv) == 0 || strings.TrimSpace(req.Argv[0]) == "" {
		return finish(SetupFailed, "empty command")
	}
	if req.Dir != "" {
		if info, err := os.Stat(req.Dir); err != nil {
			return finish(StartFailed, fmt.Sprintf("working directory: %v", err))
		} else if !info.IsDir() {
			return finish(StartFailed, "working directory is not a directory: "+req.Dir)
		}
	}

	bin, args := h.self, trampolineArgs(req)
	cleanup := func() error { return nil }
	switch req.Mode {
	case Unconfined:
	case Confined:
		wbin, wargs, wcleanup, err := h.sandbox.Wrap(req.Policy, bin, args)
		if err != nil {
			return finish(SetupFailed, fmt.Sprintf("prepare sandbox: %v", err))
		}
		bin, args, cleanup = wbin, wargs, wcleanup
	default:
		return finish(SetupFailed, fmt.Sprintf("unknown execution mode %q", req.Mode))
	}
	defer func() {
		if err := cleanup(); err != nil {
			slog.Warn("remove sandbox profile", "err", err)
		}
	}()

	statusR, statusW, err := os.Pipe()
	if err != nil {
		return finish(SetupFailed, fmt.Sprintf("create status pipe: %v", err))
	}
	defer closeLogged(statusR, "status pipe")

	runCtx, cancel := ctx, context.CancelFunc(func() {})
	if !req.Deadline.IsZero() {
		runCtx, cancel = context.WithDeadline(ctx, req.Deadline)
	}
	defer cancel()

	//nolint:gosec // G204: bin is the sluice executable or the detected sandbox wrapper; the requested argv is passed through to the trampoline without a shell
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = req.Dir
	cmd.Env = req.Env
	cmd.Stdin = req.Stdin
	cmd.Stdout = req.Stdout
	cmd.Stderr = req.Stderr
	// The status pipe comes first, so that it is descriptor 3 (see [statusFD]).
	cmd.ExtraFiles = []*os.File{statusW}
	if h.held != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, h.held)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := killGroup(cmd.Process.Pid)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = killWaitDelay

	if err := cmd.Start(); err != nil {
		closeLogged(statusW, "status pipe writer")
		if errors.Is(err, context.DeadlineExceeded) {
			return finish(DeadlineExceeded, "deadline exceeded before the command started")
		}
		return finish(SetupFailed, fmt.Sprintf("start %s: %v", describeLauncher(req.Mode, h.Backend()), err))
	}
	closeLogged(statusW, "status pipe writer")

	var status bytes.Buffer
	var reader sync.WaitGroup
	reader.Go(func() {
		if _, err := io.Copy(&status, statusR); err != nil {
			slog.Warn("read trampoline status", "err", err)
		}
	})
	waitErr := cmd.Wait()
	reader.Wait()

	started, startErr := parseStatus(status.Bytes())
	out.Started = started
	state := cmd.ProcessState
	// A command that ended any way but sluice's SIGKILL beat the deadline,
	// even if the deadline passed while its output pipes were still draining.
	endedFirst := false
	if started && state != nil {
		ws, ok := state.Sys().(syscall.WaitStatus)
		endedFirst = state.Exited() || (ok && ws.Signaled() && ws.Signal() != syscall.SIGKILL)
	}
	// Nothing the command left behind may keep touching the worktree. A
	// process that left the group (setsid) is not reached.
	if err := killGroup(cmd.Process.Pid); err != nil && !errors.Is(err, syscall.ESRCH) {
		slog.Debug("kill leftover process group", "err", err)
	}

	switch {
	case ctx.Err() != nil:
		return finish(Canceled, "canceled by caller")
	case errors.Is(runCtx.Err(), context.DeadlineExceeded) && !endedFirst:
		if started {
			return finish(DeadlineExceeded, "deadline exceeded while the command ran")
		}
		return finish(DeadlineExceeded, "deadline exceeded before the command started")
	case startErr != "":
		return finish(StartFailed, startErr)
	case !started:
		return finish(SetupFailed, fmt.Sprintf("%s exited (%s) before starting the command", describeLauncher(req.Mode, h.Backend()), describeWait(waitErr)))
	}

	// ProcessState, not waitErr, says how the command ended: waitErr is
	// [exec.ErrWaitDelay] when a background child kept an output pipe open.
	if state != nil && state.Exited() {
		out.ExitCode = state.ExitCode()
		return finish(Exited, "")
	}
	if state != nil {
		if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			out.ExitCode = 128 + int(ws.Signal())
			return finish(Exited, "killed by signal: "+ws.Signal().String())
		}
	}
	return finish(SetupFailed, fmt.Sprintf("wait for command: %s", describeWait(waitErr)))
}

// killGroup sends SIGKILL to every process in the group led by pid.
func killGroup(pid int) error {
	return syscall.Kill(-pid, syscall.SIGKILL)
}

// describeLauncher names the process sluice started directly, for reasons.
func describeLauncher(mode Mode, backend sandbox.Backend) string {
	if mode == Confined && backend != sandbox.BackendNone {
		return "sandbox wrapper " + string(backend)
	}
	return "trampoline"
}

// describeWait renders a wait error without any of the child's output.
func describeWait(err error) string {
	if err == nil {
		return "exit status 0"
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.String()
	}
	return err.Error()
}

func closeLogged(f *os.File, what string) {
	if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		slog.Warn("close "+what, "err", err)
	}
}
