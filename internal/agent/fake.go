package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ianeff/sluice/internal/orchestrator"
)

const killWaitDelay = 2 * time.Second

// CommandWrapper wraps a resolved live-vendor command in an outer execution
// boundary (such as an OS kernel filesystem sandbox) before launch.
type CommandWrapper func(
	spec orchestrator.TurnSpec,
	bin string,
	args []string,
) (wrappedBin string, wrappedArgs, extraEnv, notChecked []string, cleanup func() error, err error)

// Router dispatches agent turns to the adapter registered for [orchestrator.TurnSpec.Pin.Vendor].
type Router struct {
	adapters map[string]orchestrator.VendorCLI
}

// NewRouter returns a [Router] pre-configured with "fake", "claude", "codex", and "agy".
func NewRouter() *Router {
	return NewRouterWithWrapper(nil)
}

// NewRouterWithWrapper returns a [Router] whose live vendor adapters ("claude",
// "codex", and "agy") pass every command through wrap when non-nil.
func NewRouterWithWrapper(wrap CommandWrapper) *Router {
	live := &LiveCLI{Wrap: wrap}
	return &Router{
		adapters: map[string]orchestrator.VendorCLI{
			"fake":   &FakeCLI{},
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

// FakeCLI executes TurnSpec.Pin.Binary inside TurnSpec.WorktreeDir with the steering prompt on stdin and SLUICE_ROLE, SLUICE_ATTEMPT and SLUICE_MODEL set in the environment.
type FakeCLI struct{}

// Invoke runs the configured script or binary inside an isolated process group.
func (f *FakeCLI) Invoke(ctx context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	if err := ctx.Err(); err != nil {
		return orchestrator.TurnOutput{}, err
	}

	bin, err := resolveBinary(spec.Pin.Binary, "")
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}

	extraEnv := []string{
		"SLUICE_ROLE=" + string(spec.Role),
		"SLUICE_ATTEMPT=" + strconv.Itoa(spec.Attempt),
		"SLUICE_MODEL=" + spec.Pin.Model,
	}

	return execTurn(ctx, spec, bin, nil, extraEnv, spec.Prompt)
}

func execTurn(ctx context.Context, spec orchestrator.TurnSpec, bin string, args, extraEnv []string,
	stdin string,
) (orchestrator.TurnOutput, error) {
	runCtx := ctx
	cancel := func() {}
	if spec.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, spec.Timeout)
	}
	defer cancel()

	//nolint:gosec // G204: pinned vendor CLI or operator-configured binary from sluice.toml
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = spec.WorktreeDir
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(ScrubEnv(os.Environ(), spec.Pin.Vendor), extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = killWaitDelay

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	dur := time.Since(start).Milliseconds()

	if err == nil {
		return orchestrator.TurnOutput{
			Stdout:     stdout.String(),
			Stderr:     stderr.String(),
			ExitCode:   0,
			DurationMS: dur,
		}, nil
	}
	if ctx.Err() != nil {
		return orchestrator.TurnOutput{}, ctx.Err()
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return orchestrator.TurnOutput{}, fmt.Errorf("agent turn timed out after %s: %w",
			spec.Timeout, context.DeadlineExceeded)
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return orchestrator.TurnOutput{
			Stdout:     stdout.String(),
			Stderr:     stderr.String(),
			ExitCode:   exitErr.ExitCode(),
			DurationMS: dur,
		}, nil
	}
	return orchestrator.TurnOutput{}, fmt.Errorf("invoke %q: %w", bin, err)
}
