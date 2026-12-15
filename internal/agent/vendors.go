package agent

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// LiveCLI invokes pinned "claude", "codex", and "agy" CLIs headlessly inside
// [orchestrator.TurnSpec.WorktreeDir] with a [ScrubEnv]-filtered environment.
// It never passes permission-bypass flags and restricts any turn whose role is
// not [orchestrator.RoleWriter] to read-only flags.
type LiveCLI struct {
	// Wrap optionally wraps the vendor CLI in an OS kernel sandbox.
	Wrap CommandWrapper
}

// Invoke executes one non-interactive vendor CLI turn in an isolated process
// group, feeding [orchestrator.TurnSpec.Prompt] on stdin. Non-zero CLI exits
// are returned in [orchestrator.TurnOutput.ExitCode] with a nil error; startup,
// configuration, cancellation, and timeout failures return a wrapped error.
func (l *LiveCLI) Invoke(ctx context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	if err := ctx.Err(); err != nil {
		return orchestrator.TurnOutput{}, err
	}

	bin, args, stdin, err := BuildVendorArgv(spec)
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}

	var extraEnv, notChecked []string
	if l.Wrap != nil {
		var cleanup func() error
		bin, args, extraEnv, notChecked, cleanup, err = l.Wrap(spec, bin, args)
		if err != nil {
			return orchestrator.TurnOutput{}, err
		}
		defer func() {
			if cleanErr := cleanup(); cleanErr != nil {
				slog.Warn("clean up agent sandbox", "err", cleanErr)
			}
		}()
	}

	out, err := execTurn(ctx, spec, bin, args, extraEnv, stdin)
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}
	out.NotChecked = notChecked
	return out, nil
}

// BuildVendorArgv translates spec into the resolved executable, CLI flags, and
// stdin payload for "claude", "codex", or "agy". Any role other than
// [orchestrator.RoleWriter] receives read-only tool or sandbox flags; empty
// models fail with [orchestrator.ErrUnpinnedModel] and unsupported vendors fail
// with [orchestrator.ErrInvalidConfig].
func BuildVendorArgv(spec orchestrator.TurnSpec) (binary string, args []string, stdin string, err error) {
	vendor := strings.ToLower(strings.TrimSpace(spec.Pin.Vendor))
	model := strings.TrimSpace(spec.Pin.Model)
	if model == "" {
		return "", nil, "", fmt.Errorf("empty model for vendor %q: %w", spec.Pin.Vendor,
			orchestrator.ErrUnpinnedModel)
	}

	switch vendor {
	case "claude":
		args = []string{"-p", "--model", model}
		if spec.Role != orchestrator.RoleWriter {
			args = append(args, "--allowedTools", "Read,Glob,Grep")
		}
	case "codex":
		mode := "read-only"
		if spec.Role == orchestrator.RoleWriter {
			mode = "workspace-write"
		}
		args = []string{"exec", "--model", model, "--sandbox", mode, "-"}
	case "agy":
		mode := "plan"
		if spec.Role == orchestrator.RoleWriter {
			mode = "accept-edits"
		}
		args = []string{
			"-p",
			"--disable-slash-commands",
			"--sandbox",
			"--mode", mode,
			"--model", model,
		}

	default:
		return "", nil, "", fmt.Errorf("unsupported live vendor %q: %w", spec.Pin.Vendor,
			orchestrator.ErrInvalidConfig)
	}

	bin, err := resolveBinary(spec.Pin.Binary, vendor)
	if err != nil {
		return "", nil, "", err
	}
	return bin, args, spec.Prompt, nil
}

func resolveBinary(override, defaultBin string) (string, error) {
	bin := strings.TrimSpace(override)
	if bin == "" {
		bin = strings.TrimSpace(defaultBin)
	}
	if bin == "" {
		return "", fmt.Errorf("empty binary path: %w", orchestrator.ErrInvalidConfig)
	}
	if strings.ContainsRune(bin, filepath.Separator) && !filepath.IsAbs(bin) {
		return filepath.Abs(bin)
	}
	return bin, nil
}
