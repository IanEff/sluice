package agent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/orchestrator"
)

var (
	_ orchestrator.VendorCLI = (*agent.Router)(nil)
	_ orchestrator.VendorCLI = (*agent.FakeCLI)(nil)
)

func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-agent.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRouterInvoke_Success(t *testing.T) {
	t.Parallel()

	ignoreDuration := cmpopts.IgnoreFields(orchestrator.TurnOutput{}, "DurationMS", "Execution.DurationMS")

	t.Run("Invoke when fake script runs in worktree passes stdin prompt and SLUICE env vars", func(t *testing.T) {
		t.Parallel()

		script := writeScript(t, `
cat > prompt.txt
printf 'role=%s attempt=%s model=%s\n' "$SLUICE_ROLE" "$SLUICE_ATTEMPT" "$SLUICE_MODEL"
printf 'warn-line' >&2
`)
		wtDir := t.TempDir()
		spec := orchestrator.TurnSpec{
			Role:        orchestrator.RoleWriter,
			Pin:         orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: script},
			WorktreeDir: wtDir,
			Attempt:     2,
			Prompt:      "fix parser edge case",
			Timeout:     5 * time.Second,
		}

		got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), spec)
		if err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}

		exitZero := 0
		want := orchestrator.TurnOutput{
			Stdout:    "role=writer attempt=2 model=fake-v1\n",
			Stderr:    "warn-line",
			ExitCode:  0,
			Execution: &orchestrator.Execution{Mode: "unconfined", Started: true, Outcome: orchestrator.ExecExited, ExitCode: &exitZero},
		}
		if diff := cmp.Diff(want, got, ignoreDuration); diff != "" {
			t.Errorf("Invoke() mismatch (-want +got):\n%s", diff)
		}

		promptBytes, err := os.ReadFile(filepath.Join(wtDir, "prompt.txt"))
		if err != nil {
			t.Fatalf("ReadFile(prompt.txt) err: %v", err)
		}
		if string(promptBytes) != "fix parser edge case" {
			t.Errorf("stdin prompt = %q, want %q", promptBytes, "fix parser edge case")
		}
	})

	t.Run("Invoke when fake script exits non-zero returns ExitCode with nil error", func(t *testing.T) {
		t.Parallel()

		script := writeScript(t, `
printf 'agent error' >&2
exit 3
`)
		got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), orchestrator.TurnSpec{
			Role:        orchestrator.RoleReviewer,
			Pin:         orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: script},
			WorktreeDir: t.TempDir(),
			Attempt:     1,
			Timeout:     5 * time.Second,
		})
		if err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		if got.ExitCode != 3 {
			t.Errorf("ExitCode = %d, want 3", got.ExitCode)
		}
	})
}

func TestRouterInvoke_Error(t *testing.T) {
	t.Parallel()

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	hangScript := writeScript(t, `sleep 30 & wait`)

	cases := map[string]struct {
		ctx     context.Context
		spec    orchestrator.TurnSpec
		wantErr []error // every one must match with errors.Is
	}{
		"Invoke when vendor is unregistered returns ErrInvalidConfig": {
			ctx: t.Context(),
			spec: orchestrator.TurnSpec{
				Pin: orchestrator.AgentPin{Vendor: "unknown", Model: "m1"},
			},
			wantErr: []error{orchestrator.ErrInvalidConfig},
		},
		"Invoke when fake binary path is empty returns ErrInvalidConfig": {
			ctx: t.Context(),
			spec: orchestrator.TurnSpec{
				Pin: orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: ""},
			},
			wantErr: []error{orchestrator.ErrInvalidConfig},
		},
		"Invoke when context is already canceled returns context.Canceled": {
			ctx: canceledCtx,
			spec: orchestrator.TurnSpec{
				Pin: orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: hangScript},
			},
			wantErr: []error{context.Canceled},
		},
		"Invoke when fake script exceeds timeout kills process group and returns ErrTurnTimedOut and DeadlineExceeded": {
			ctx: t.Context(),
			spec: orchestrator.TurnSpec{
				Pin:         orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: hangScript},
				WorktreeDir: t.TempDir(),
				Timeout:     2 * time.Second,
			},
			wantErr: []error{orchestrator.ErrTurnTimedOut, context.DeadlineExceeded},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			start := time.Now()
			_, err := agent.NewRouter(newHost(t, nil)).Invoke(tc.ctx, tc.spec)
			for _, want := range tc.wantErr {
				if !errors.Is(err, want) {
					t.Errorf("Invoke() err = %v, want %v", err, want)
				}
			}
			if elapsed := time.Since(start); elapsed >= 3500*time.Millisecond {
				t.Errorf("Invoke() took %s (process group leak)", elapsed)
			}
		})
	}
}
