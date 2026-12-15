package agent

import (
	"context"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// LiveCLI invokes pinned claude/codex/gemini CLIs in non-interactive mode inside TurnSpec.WorktreeDir with a scrubbed environment.
type LiveCLI struct{}

func (l *LiveCLI) Invoke(ctx context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	if err := ctx.Err(); err != nil {
		return orchestrator.TurnOutput{}, err
	}

	bin, args, stdin, err := BuildVendorArgv(spec)
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}

	return execTurn(ctx, spec, bin, args, nil, stdin)
}

func BuildVendorArgv(spec orchestrator.TurnSpec) (binary string, args []string, stdin string, err
error) {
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
        defaultBin = "agy"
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
        return defaultBin, nil
    }
    if strings.ContainsRune(bin, filepath.Separator) && !filepath.IsAbs(bin) {
        return filepath.Abs(bin)
    }
    return bin, nil
}
