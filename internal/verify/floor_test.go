package verify_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/sandbox"
	"github.com/ianeff/sluice/internal/verify"
)

var _ orchestrator.Verifier = (*verify.Floor)(nil)

// requireSandbox returns the host's kernel sandbox, skipping the test when
// none can start. With SLUICE_REQUIRE_SANDBOX=1, as the CI lanes set it, a
// missing sandbox fails the test instead, so a lane cannot go green on skips.
func requireSandbox(t *testing.T) *sandbox.Sandbox {
	t.Helper()
	sb := sandbox.Detect()
	if sb.Available() {
		return sb
	}
	if os.Getenv("SLUICE_REQUIRE_SANDBOX") == "1" {
		t.Fatal("SLUICE_REQUIRE_SANDBOX=1 but no kernel sandbox can start on this host")
	}
	t.Skip("host kernel sandbox unavailable in this process")
	return nil
}

func TestFloorRunFloor_Success(t *testing.T) {
	t.Parallel()

	ignoreDuration := cmpopts.IgnoreFields(orchestrator.CommandResult{}, "DurationMS", "Execution", "Output")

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

		got, err := verify.New(newHost(t, nil)).RunFloor(t.Context(), orchestrator.VerifySpec{WorktreeDir: dir, Commands: cmds, Timeout: 5 * time.Second})
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}

		want := orchestrator.VerifyResult{
			NotChecked: []string{verify.UnconfinedNote},
			Green:      true,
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

		got, err := verify.New(newHost(t, nil)).RunFloor(t.Context(), orchestrator.VerifySpec{WorktreeDir: dir, Commands: cmds, Timeout: 5 * time.Second})
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}

		want := orchestrator.VerifyResult{
			NotChecked: []string{verify.UnconfinedNote},
			Green:      false,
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

		floor := &verify.Floor{TailBytes: 10, Exec: newHost(t, nil)}
		cmds := [][]string{
			{"sh", "-c", "printf '0123456789abcdef'"},
			{"sh", "-c", "printf 'XYZ'"},
		}

		got, err := floor.RunFloor(t.Context(), orchestrator.VerifySpec{WorktreeDir: t.TempDir(), Commands: cmds, Timeout: 5 * time.Second})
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
		got, err := verify.New(newHost(t, nil)).RunFloor(t.Context(), orchestrator.VerifySpec{WorktreeDir: dir, Commands: cmds, Timeout: time.Second})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}

		// The background sleep runs 30s; finishing well inside that proves
		// the whole process group was killed at the 1s deadline.
		if elapsed >= 5*time.Second {
			t.Errorf("RunFloor() took %s, want < 5s (process group leak)", elapsed)
		}

		want := orchestrator.VerifyResult{
			NotChecked: []string{verify.UnconfinedNote},
			Green:      false,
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
		"RunFloor when executable does not exist returns ErrCheckNotRun": {
			ctx:     t.Context(),
			cmds:    [][]string{{"sluice-nonexistent-binary-xyz"}},
			timeout: time.Second,
			wantErr: verify.ErrCheckNotRun,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := verify.New(newHost(t, nil)).RunFloor(tc.ctx, orchestrator.VerifySpec{WorktreeDir: t.TempDir(), Commands: tc.cmds, Timeout: tc.timeout})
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
		_, err := verify.New(newHost(t, nil)).RunFloor(ctx, orchestrator.VerifySpec{WorktreeDir: t.TempDir(), Commands: cmds, Timeout: 5 * time.Second})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("RunFloor() err = %v, want %v", err, context.Canceled)
		}
	})
}

func TestFloorRunFloor_Confinement(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-leak")
	t.Setenv("GITHUB_TOKEN", "ghp-leak")

	t.Run("RunFloor when sandbox is available confines every command read-only with loopback-only network and a scratch HOME", func(t *testing.T) {
		rec := newRecordingExecutor(t)
		dir := t.TempDir()
		cmds := [][]string{
			{"sh", "-c", `printf 'home=%s ssh=%s ant=%s gh=%s\n' "$HOME" "${SSH_AUTH_SOCK:-}" "${ANTHROPIC_API_KEY:-}" "${GITHUB_TOKEN:-}"`},
			{"true"},
		}
		got, err := verify.New(rec).RunFloor(t.Context(), orchestrator.VerifySpec{
			WorktreeDir: dir, Commands: cmds, Timeout: 5 * time.Second, RequireKernelSandbox: true,
		})
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}
		if !got.Green || len(got.NotChecked) != 0 {
			t.Fatalf("RunFloor() Green = %v, NotChecked = %q; want green with nothing unchecked", got.Green, got.NotChecked)
		}
		policies := rec.policies()
		if len(policies) != 2 {
			t.Fatalf("Run called %d times, want once per command (2)", len(policies))
		}
		p := policies[0]
		if p.Network || len(p.WritablePaths) != 1 || len(p.HiddenPaths) == 0 {
			t.Errorf("policy = %+v, want no network, only scratch writable, hidden credential paths", p)
		}
		scratchRoot := p.WritablePaths[0]
		if want := "home=" + filepath.Join(scratchRoot, "home") + " ssh= ant= gh=\n"; got.OutputTail != want {
			t.Errorf("OutputTail = %q, want %q", got.OutputTail, want)
		}
		if _, err := os.Stat(scratchRoot); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("scratch %q not removed after RunFloor: err=%v", scratchRoot, err)
		}
	})

	t.Run("RunFloor when sandbox is unavailable and not required runs unconfined with a scrubbed environment", func(t *testing.T) {
		cmds := [][]string{{"sh", "-c", `printf 'ssh=%s ant=%s\n' "${SSH_AUTH_SOCK:-}" "${ANTHROPIC_API_KEY:-}"`}}
		got, err := verify.New(newHost(t, nil)).RunFloor(t.Context(), orchestrator.VerifySpec{WorktreeDir: t.TempDir(), Commands: cmds, Timeout: 5 * time.Second})
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}
		if got.OutputTail != "ssh= ant=\n" {
			t.Errorf("OutputTail = %q, want credentials stripped", got.OutputTail)
		}
		if diff := cmp.Diff([]string{verify.UnconfinedNote}, got.NotChecked); diff != "" {
			t.Errorf("NotChecked mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("RunFloor when sandbox is unavailable and required fails before running any command", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "ran")
		_, err := verify.New(newHost(t, sandbox.New(sandbox.BackendNone, ""))).RunFloor(t.Context(), orchestrator.VerifySpec{
			WorktreeDir: dir, Commands: [][]string{{"touch", marker}}, Timeout: 5 * time.Second, RequireKernelSandbox: true,
		})
		if !errors.Is(err, orchestrator.ErrInvalidConfig) || !errors.Is(err, executor.ErrSandboxRequired) {
			t.Errorf("RunFloor() err = %v, want ErrInvalidConfig wrapping executor.ErrSandboxRequired", err)
		}
		if _, statErr := os.Stat(marker); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("verify command ran despite missing sandbox: stat err=%v", statErr)
		}
	})
}

// TestFloorRunFloor_KernelSandbox runs verify commands under the real host
// sandbox and skips when none can start in this process. Each command would
// succeed unconfined; confined, it must start, exit non-zero with the
// backend's refusal in its output, and leave no trace of what it tried.
func TestFloorRunFloor_KernelSandbox(t *testing.T) {
	sb := requireSandbox(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	cases := map[string]struct {
		argv []string
		// refusal is what each backend's refusal prints: Seatbelt denies the
		// call outright, bwrap mounts the worktree read-only and a tmpfs over
		// the hidden directory.
		refusal map[sandbox.Backend]string
		// leaked reports, from the worktree and the output, whether the
		// command got what it was refused.
		leaked func(worktree, output string) bool
	}{
		"RunFloor when confined blocks writer-produced code from modifying the worktree": {
			argv: []string{"sh", "-c", "echo x > tampered.txt"},
			refusal: map[sandbox.Backend]string{
				sandbox.BackendSeatbelt: "Operation not permitted",
				sandbox.BackendBwrap:    "Read-only file system",
			},
			leaked: func(worktree, _ string) bool {
				_, err := os.Stat(filepath.Join(worktree, "tampered.txt"))
				return err == nil
			},
		},
		"RunFloor when confined blocks reading credentials under the operator HOME": {
			argv: []string{"cat", filepath.Join(home, ".ssh", "id_ed25519")},
			refusal: map[sandbox.Backend]string{
				sandbox.BackendSeatbelt: "Operation not permitted",
				sandbox.BackendBwrap:    "No such file or directory",
			},
			leaked: func(_, output string) bool { return strings.Contains(output, "secret") },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := func(worktree string) orchestrator.VerifySpec {
				return orchestrator.VerifySpec{WorktreeDir: worktree, Commands: [][]string{tc.argv}, Timeout: 10 * time.Second}
			}
			open, err := verify.New(newHost(t, nil)).RunFloor(t.Context(), spec(t.TempDir()))
			if err != nil || !open.Green {
				t.Fatalf("unconfined RunFloor() = %+v, %v; want green, so only the sandbox can fail it", open, err)
			}

			worktree := t.TempDir()
			confined := spec(worktree)
			confined.RequireKernelSandbox = true
			got, err := verify.New(newHost(t, sb)).RunFloor(t.Context(), confined)
			if err != nil {
				t.Fatalf("RunFloor() unexpected err: %v", err)
			}
			if got.Green || len(got.Commands) != 1 {
				t.Fatalf("RunFloor() = %+v, want one red check", got)
			}
			cmd := got.Commands[0]
			if x := cmd.Execution; x == nil || x.Mode != string(executor.Confined) || !x.Started || x.Outcome != orchestrator.ExecExited || cmd.ExitCode == 0 {
				t.Errorf("command = exit %d, execution %+v; want a confined command that started and exited non-zero", cmd.ExitCode, cmd.Execution)
			}
			if want := tc.refusal[sb.Backend()]; !strings.Contains(cmd.Output, want) {
				t.Errorf("output = %q, want the %s refusal %q", cmd.Output, sb.Backend(), want)
			}
			if tc.leaked(worktree, cmd.Output) {
				t.Errorf("the confined command did what it was refused; output: %q", cmd.Output)
			}
		})
	}
}

// TestFloorRunFloor_NotRun pins the difference between a failed check and a
// check that never ran: only the first may send the writer back to repair.
func TestFloorRunFloor_NotRun(t *testing.T) {
	t.Parallel()

	cases := map[string]executor.Outcome{
		"RunFloor when the sandbox wrapper exits 71 during setup returns ErrCheckNotRun instead of a red check": {
			Mode: executor.Confined, Phase: executor.SetupFailed, ExitCode: -1, Reason: "sandbox wrapper exited (exit status 71) before starting the command",
		},
		"RunFloor when the command cannot be found inside the sandbox returns ErrCheckNotRun": {
			Mode: executor.Confined, Phase: executor.StartFailed, ExitCode: -1, Reason: "executable not found",
		},
		"RunFloor when the deadline passes before the command starts returns ErrCheckNotRun instead of a timeout": {
			Mode: executor.Confined, Phase: executor.DeadlineExceeded, ExitCode: -1, Reason: "deadline exceeded before the command started",
		},
	}
	for name, outcome := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := newRecordingExecutor(t)
			rec.script = &outcome
			_, err := verify.New(rec).RunFloor(t.Context(), orchestrator.VerifySpec{
				WorktreeDir: t.TempDir(), Commands: [][]string{{"go", "test", "./..."}}, Timeout: 5 * time.Second, RequireKernelSandbox: true,
			})
			if !errors.Is(err, verify.ErrCheckNotRun) {
				t.Errorf("RunFloor() err = %v, want ErrCheckNotRun", err)
			}
		})
	}

	t.Run("RunFloor when a command exits 71 on its own reports a red check, not an error", func(t *testing.T) {
		t.Parallel()
		rec := newRecordingExecutor(t)
		rec.script = &executor.Outcome{Mode: executor.Confined, Phase: executor.Exited, Started: true, ExitCode: 71}
		got, err := verify.New(rec).RunFloor(t.Context(), orchestrator.VerifySpec{
			WorktreeDir: t.TempDir(), Commands: [][]string{{"go", "test", "./..."}}, Timeout: 5 * time.Second, RequireKernelSandbox: true,
		})
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}
		if got.Green || len(got.Commands) != 1 || got.Commands[0].ExitCode != 71 {
			t.Errorf("RunFloor() = %+v, want one red check with exit code 71", got)
		}
	})
}

// TestFloorRunFloor_Evidence pins what a floor result keeps about execution,
// including when a later command never starts after an earlier one ran.
func TestFloorRunFloor_Evidence(t *testing.T) {
	t.Parallel()

	t.Run("RunFloor when the second command cannot start returns both commands with their execution facts and ErrCheckNotRun", func(t *testing.T) {
		t.Parallel()
		cmds := [][]string{{"true"}, {"sluice-nonexistent-binary-xyz"}}
		got, err := verify.New(newHost(t, nil)).RunFloor(t.Context(), orchestrator.VerifySpec{
			WorktreeDir: t.TempDir(), Commands: cmds, Timeout: 5 * time.Second,
		})
		if !errors.Is(err, verify.ErrCheckNotRun) {
			t.Fatalf("RunFloor() err = %v, want ErrCheckNotRun", err)
		}
		zero := 0
		want := []orchestrator.CommandResult{
			{Argv: cmds[0], ExitCode: 0, Execution: &orchestrator.Execution{
				Mode: "unconfined", Started: true, Outcome: orchestrator.ExecExited, ExitCode: &zero,
			}},
			{Argv: cmds[1], ExitCode: -1, Execution: &orchestrator.Execution{
				Mode: "unconfined", Started: false, Outcome: orchestrator.ExecStartFailed,
			}},
		}
		ignore := cmpopts.IgnoreFields(orchestrator.CommandResult{}, "DurationMS", "Output")
		ignoreExec := cmpopts.IgnoreFields(orchestrator.Execution{}, "DurationMS", "Reason")
		if diff := cmp.Diff(want, got.Commands, ignore, ignoreExec); diff != "" {
			t.Errorf("RunFloor() commands mismatch (-want +got):\n%s", diff)
		}
		if got.Green {
			t.Error("RunFloor() Green = true for a floor whose second command never started")
		}
		if reason := got.Commands[1].Execution.Reason; !strings.Contains(reason, "not found") {
			t.Errorf("not-started reason = %q, want it to say the executable was not found", reason)
		}
	})
}

// sequenceExecutor replays one scripted outcome per command.
type sequenceExecutor struct{ outcomes []executor.Outcome }

func (s *sequenceExecutor) Mode(bool) (executor.Mode, error) { return executor.Unconfined, nil }

func (s *sequenceExecutor) Run(context.Context, executor.Request) executor.Outcome {
	out := s.outcomes[0]
	s.outcomes = s.outcomes[1:]
	return out
}

func TestFloorRunFloor_SharedDeadline(t *testing.T) {
	t.Parallel()

	t.Run("RunFloor when earlier commands used up the deadline reports a timed out check", func(t *testing.T) {
		t.Parallel()
		x := &sequenceExecutor{outcomes: []executor.Outcome{
			{Phase: executor.Exited, Started: true},
			{Phase: executor.DeadlineExceeded, ExitCode: -1},
		}}
		got, err := verify.New(x).RunFloor(t.Context(), orchestrator.VerifySpec{
			WorktreeDir: t.TempDir(), Commands: [][]string{{"one"}, {"two"}}, Timeout: time.Minute,
		})
		if err != nil {
			t.Fatalf("RunFloor() unexpected err: %v", err)
		}
		if got.Green || len(got.Commands) != 2 || !got.Commands[1].TimedOut {
			t.Errorf("RunFloor() = %+v, want a red floor whose second command timed out", got)
		}
	})
}

func TestFloorRunFloor_KeepsWholeOutput(t *testing.T) {
	t.Parallel()

	f := verify.New(newHost(t, nil))
	f.TailBytes = 16
	got, err := f.RunFloor(t.Context(), orchestrator.VerifySpec{
		WorktreeDir: t.TempDir(), Timeout: 30 * time.Second,
		Commands: [][]string{{"sh", "-c", "seq 1 200; echo done >&2"}},
	})
	if err != nil {
		t.Fatalf("RunFloor() unexpected err: %v", err)
	}
	out := got.Commands[0].Output
	if !strings.HasPrefix(out, "1\n2\n3\n") || !strings.Contains(out, "\n200\n") || !strings.Contains(out, "done") {
		t.Errorf("Output = %q..., want the whole run although the prompt tail is 16 bytes", out[:min(len(out), 20)])
	}
	if len(got.OutputTail) > 16 {
		t.Errorf("OutputTail = %d bytes, want it still bounded at 16", len(got.OutputTail))
	}
}
