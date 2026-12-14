package verify_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/verify"
)

var _ orchestrator.Verifier = (*verify.Floor)(nil)

func TestFloorRunFloor_Success(t *testing.T) {
	t.Parallel()

	ignoreDuration := cmpopts.IgnoreFields(orchestrator.CommandResult{}, "DurationMS")

	t.Run("RunFloor when all commands exit zero runs in worktreeDir and captures stdout and stderr", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "probe.txt"), []byte("from-worktree"), 0o600); err != nil {
			t.Fatal(err)
		}

		cmds := [][]string{
			{"sh", "-c", "cat probe.txt && printf ' out\n'"},
			{"sh", "-c", "printf 'err\n' >&2"},
		}

		got, err := verify.New().RunFloor(t.Context(), dir, cmds, 5*time.Second)
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}

		want := orchestrator.VerifyResult{
			Green: true,
			Commands: []orchestrator.CommandResult{
				{Argv: cmds[0], ExitCode: 0},
				{Argv: cmds[1], ExitCode: 0},
			},
			OutputTail: "from-worktree out\nerr\n",
		}
		if diff := cmp.Diff(want, got, ignoreDuration); diff != "" {
			t.Errorf("RunFloor() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("RunFloor when first command exits non-zero short-circuits without running subsequent commands", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		cmds := [][]string{
			{"sh", "-c", "printf 'vet failed' >&2; exit 7"},
			{"sh", "-c", "touch should-not-exist"},
		}

		got, err := verify.New().RunFloor(t.Context(), dir, cmds, 5*time.Second)
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}

		want := orchestrator.VerifyResult{
			Green: false,
			Commands: []orchestrator.CommandResult{
				{Argv: cmds[0], ExitCode: 7},
			},
			OutputTail: "vet failed",
		}
		if diff := cmp.Diff(want, got, ignoreDuration); diff != "" {
			t.Errorf("RunFloor() mismatch (-want +got):\n%s", diff)
		}

		if _, statErr := os.Stat(filepath.Join(dir, "should-not-exist")); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("second command ran after failure: stat err = %v, want fs.ErrNotExist", statErr)
		}
	})

	t.Run("RunFloor when combined output exceeds TailBytes retains only the trailing bytes", func(t *testing.T) {
		t.Parallel()

		floor := &verify.Floor{TailBytes: 10}
		cmds := [][]string{
			{"sh", "-c", "printf '0123456789abcdef'"},
			{"sh", "-c", "printf 'XYZ'"},
		}

		got, err := floor.RunFloor(t.Context(), t.TempDir(), cmds, 5*time.Second)
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}

		if want := "9abcdefXYZ"; got.OutputTail != want {
			t.Errorf("OutputTail = %q, want %q", got.OutputTail, want)
		}
	})

	t.Run("RunFloor when command spawns background child and exceeds timeout kills entire process group", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		cmds := [][]string{
			{"sh", "-c", "printf 'before-hang'; sleep 30 & wait"},
			{"sh", "-c", "touch after-timeout"},
		}

		start := time.Now()
		got, err := verify.New().RunFloor(t.Context(), dir, cmds, 100*time.Millisecond)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}

		if elapsed >= time.Second {
			t.Errorf("RunFloor() took %s, want < 1s (process group leak)", elapsed)
		}

		want := orchestrator.VerifyResult{
			Green: false,
			Commands: []orchestrator.CommandResult{
				{Argv: cmds[0], ExitCode: -1, TimedOut: true},
			},
			OutputTail: "before-hang\n[sluice: verify timed out]",
		}
		if diff := cmp.Diff(want, got, ignoreDuration); diff != "" {
			t.Errorf("RunFloor() mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestFloorRunFloor_Error(t *testing.T) {
	t.Parallel()

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	cases := map[string]struct {
		ctx     context.Context
		cmds    [][]string
		timeout time.Duration
		wantErr error
	}{
		"RunFloor when context is already canceled returns context.Canceled": {
			ctx:     canceledCtx,
			cmds:    [][]string{{"true"}},
			timeout: time.Second,
			wantErr: context.Canceled,
		},
		"RunFloor when command list is empty returns ErrInvalidConfig": {
			ctx:     t.Context(),
			cmds:    nil,
			timeout: time.Second,
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"RunFloor when command argv is empty returns ErrInvalidConfig": {
			ctx:     t.Context(),
			cmds:    [][]string{{}},
			timeout: time.Second,
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"RunFloor when command binary name is blank returns ErrInvalidConfig": {
			ctx:     t.Context(),
			cmds:    [][]string{{"   "}},
			timeout: time.Second,
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"RunFloor when timeout is zero returns ErrInvalidConfig": {
			ctx:     t.Context(),
			cmds:    [][]string{{"true"}},
			timeout: 0,
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"RunFloor when executable does not exist returns exec.ErrNotFound": {
			ctx:     t.Context(),
			cmds:    [][]string{{"sluice-nonexistent-binary-xyz"}},
			timeout: time.Second,
			wantErr: exec.ErrNotFound,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := verify.New().RunFloor(tc.ctx, t.TempDir(), tc.cmds, tc.timeout)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("RunFloor() err = %v, want %v", err, tc.wantErr)
			}
		})
	}

	t.Run("RunFloor when parent context cancels mid-command kills process group and returns context.Canceled", func(t *testing.T) {
		t.Parallel()

		ctx, cancelMidRun := context.WithCancel(t.Context())
		time.AfterFunc(80*time.Millisecond, cancelMidRun)

		cmds := [][]string{{"sh", "-c", "sleep 30 & wait"}}
		_, err := verify.New().RunFloor(ctx, t.TempDir(), cmds, 5*time.Second)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("RunFloor() err = %v, want %v", err, context.Canceled)
		}
	})
}
