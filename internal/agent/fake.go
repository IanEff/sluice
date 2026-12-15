package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ianeff/sluice/internal/orchestrator"
)

const killWaitDelay = 2 * time.Second

// Router dispatches agent turns to the adapter registered for [TurnSpec.Pin.Vendor].
type Router struct {
	adapters map[string]orchestrator.VendorCLI
}

// NewRouter returns a [Router] pre-configured with our "fake" adapter.
func NewRouter() *Router {
	return &Router{
		adapters: map[string]orchestrator.VendorCLI{
			"fake": &FakeCLI{},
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

	bin := strings.TrimSpace(spec.Pin.Binary)
	if bin == "" {
		return orchestrator.TurnOutput{}, fmt.Errorf("fake vendor requires binary path: %w", orchestrator.ErrInvalidConfig)
	}
	if strings.ContainsRune(bin, filepath.Separator) && !filepath.IsAbs(bin) {
		abs, err := filepath.Abs(bin)
		if err != nil {
			return orchestrator.TurnOutput{}, err
		}
		bin = abs
	}

	runCtx := ctx
	cancel := func() {}
	if spec.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, spec.Timeout)
	}
	defer cancel()

	//nolint:gosec // G204: operator-configured fake agent binary from sluice.toml
	cmd := exec.CommandContext(runCtx, bin)
	cmd.Dir = spec.WorktreeDir
	cmd.Stdin = strings.NewReader(spec.Prompt)
	cmd.Env = append(ScrubEnv(os.Environ(), spec.Pin.Vendor),
		"SLUICE_ROLE="+string(spec.Role),
		"SLUICE_ATTEMPT="+strconv.Itoa(spec.Attempt),
		"SLUICE_MODEL="+spec.Pin.Model,
	)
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
		return orchestrator.TurnOutput{}, fmt.Errorf("agent turn timed out after %s: %w", spec.Timeout, context.DeadlineExceeded)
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
