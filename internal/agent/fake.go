package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/orchestrator"
)

// ErrTurnNotStarted reports that an agent CLI never started because its
// execution environment failed, so the turn produced no work to judge.
var ErrTurnNotStarted = errors.New("agent turn did not start")

// Executor runs one command and reports what happened to it;
// [*executor.Host] satisfies it.
type Executor interface {
	Mode(requireSandbox bool) (executor.Mode, error)
	Run(ctx context.Context, req executor.Request) executor.Outcome
}

// Router dispatches agent turns to the adapter registered for [orchestrator.TurnSpec.Pin.Vendor].
type Router struct {
	adapters map[string]orchestrator.VendorCLI
	exec     Executor
}

// NewRouter returns a [Router] with "fake", "claude", "codex", and "agy"
// registered, all running through x. The live vendors confine every turn as
// described on [LiveCLI]; "fake" is never confined.
func NewRouter(x Executor) *Router {
	live := &LiveCLI{Exec: x}
	return &Router{
		exec: x,
		adapters: map[string]orchestrator.VendorCLI{
			"fake":   &FakeCLI{Exec: x},
			"claude": live,
			"codex":  live,
			"agy":    live,
		},
	}
}

// Invoke routes spec to the matching vendor adapter, failing closed when the vendor has no registered runner.
func (r *Router) Invoke(ctx context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	key := strings.ToLower(strings.TrimSpace(spec.Pin.Vendor))

	adapter, ok := r.adapters[key]
	if !ok {
		return orchestrator.TurnOutput{}, fmt.Errorf("vendor adaptor %q not registered: %w", spec.Pin.Vendor, orchestrator.ErrInvalidConfig)
	}

	return adapter.Invoke(ctx, spec)
}

// FakeCLI executes TurnSpec.Pin.Binary unconfined inside
// TurnSpec.WorktreeDir with the steering prompt on stdin and SLUICE_ROLE,
// SLUICE_ATTEMPT and SLUICE_MODEL set in the environment. It exists for
// offline tests and the demo, and ignores TurnSpec.RequireKernelSandbox.
type FakeCLI struct {
	Exec Executor // required; runs every turn
}

// Invoke runs the configured script or binary inside an isolated process
// group, with the same result contract as [LiveCLI.Invoke].
func (f *FakeCLI) Invoke(ctx context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	if err := ctx.Err(); err != nil {
		return orchestrator.TurnOutput{}, err
	}

	bin, err := resolveBinary(spec.Pin.Binary, "")
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}

	env := append(ScrubEnv(os.Environ(), spec.Pin.Vendor),
		"SLUICE_ROLE="+string(spec.Role),
		"SLUICE_ATTEMPT="+strconv.Itoa(spec.Attempt),
		"SLUICE_MODEL="+spec.Pin.Model,
	)
	return runTurn(ctx, f.Exec, spec, nil, executor.Request{
		Mode:  executor.Unconfined,
		Argv:  []string{bin},
		Dir:   spec.WorktreeDir,
		Env:   env,
		Stdin: strings.NewReader(spec.Prompt),
	})
}

// runTurn runs req through x under spec.Timeout and maps the
// [executor.Outcome] to the turn contract described on [LiveCLI.Invoke]. Every
// outcome carries what the command printed, so a turn that timed out can still
// be read; credentials are blanked from it first. extraSecrets, which may be
// nil, reports secrets as of when it is called, including any that only exist
// once the turn is over. While the turn runs, its output is also copied to
// [orchestrator.TurnSpec.LiveStdout] and [orchestrator.TurnSpec.LiveStderr]
// with the secrets known before it started blanked.
func runTurn(ctx context.Context, x Executor, spec orchestrator.TurnSpec, extraSecrets func() []string, req executor.Request) (orchestrator.TurnOutput, error) {
	if spec.Timeout > 0 {
		req.Deadline = time.Now().Add(spec.Timeout)
	}
	stdout, stderr := executor.NewCapture(0), executor.NewCapture(0)
	before := knownSecrets(req.Env, extraSecrets)
	liveOut := newLiveRedactor(spec.LiveStdout, before, executor.DefaultCaptureBytes)
	liveErr := newLiveRedactor(spec.LiveStderr, before, executor.DefaultCaptureBytes)
	req.Stdout, req.Stderr = tee(stdout, liveOut), tee(stderr, liveErr)

	out := x.Run(ctx, req)
	liveOut.Flush()
	liveErr.Flush()
	hide := redactor(req.Env, extraSecrets)
	answer, stream := stdout.String(), claudeStream{}
	if strings.EqualFold(strings.TrimSpace(spec.Pin.Vendor), "claude") {
		stream = readClaudeStream(answer)
		if stream.answer != nil {
			answer = *stream.answer
		}
	}
	facts := orchestrator.TurnOutput{
		Execution: execution(out),
		Stdout:    hide(answer),
		Stderr:    hide(stderr.String()),
	}
	for _, edit := range stream.refused {
		facts.Refused = append(facts.Refused, hide(edit))
	}
	switch out.Phase {
	case executor.Exited:
		facts.ExitCode = out.ExitCode
		facts.DurationMS = out.Duration.Milliseconds()
		return facts, nil
	case executor.Canceled:
		if err := ctx.Err(); err != nil {
			return facts, err
		}
		return facts, context.Canceled
	case executor.DeadlineExceeded:
		if !out.Started {
			return facts, fmt.Errorf("%s turn: %s: %w", spec.Pin.Vendor, out.Reason, ErrTurnNotStarted)
		}
		if stream.retrying != "" {
			return facts, fmt.Errorf("%s turn ran past %s while retrying its API (%s): %w: %w", spec.Pin.Vendor, spec.Timeout, stream.retrying, ErrAPIUnavailable, context.DeadlineExceeded)
		}
		return facts, fmt.Errorf("%s turn ran past %s: %w: %w", spec.Pin.Vendor, spec.Timeout, orchestrator.ErrTurnTimedOut, context.DeadlineExceeded)
	default:
		return facts, fmt.Errorf("%s turn: %s: %w", spec.Pin.Vendor, out.Reason, ErrTurnNotStarted)
	}
}

// tee returns a writer to c that also copies to live, or c alone when live is
// nil.
func tee(c *executor.Capture, live *liveRedactor) io.Writer {
	if live == nil {
		return c
	}
	return io.MultiWriter(c, live)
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
