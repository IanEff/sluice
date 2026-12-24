package agent_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/sandbox"
)

const codexLogin = `{"auth_mode":"chatgpt","last_refresh":"2026-12-01T00:00:00Z","tokens":{"account_id":"acct-1","refresh_token":"rt-old"}}`

// setupHost points HOME at a throwaway directory holding a codex login and
// clears every vendor credential, returning the host auth.json path.
func setupHost(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY", "CODEX_HOME"} {
		t.Setenv(k, "")
	}
	auth := filepath.Join(home, ".codex", "auth.json")
	if err := os.MkdirAll(filepath.Dir(auth), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auth, []byte(codexLogin), 0o600); err != nil {
		t.Fatal(err)
	}
	return auth
}

func confinedSpec(t *testing.T, role orchestrator.TurnRole, vendor, stub string) orchestrator.TurnSpec {
	t.Helper()
	return orchestrator.TurnSpec{
		Role:                 role,
		Pin:                  orchestrator.AgentPin{Vendor: vendor, Model: "pinned-model-1", Binary: stub},
		WorktreeDir:          t.TempDir(),
		Mask:                 orchestrator.WriterMask([]string{"**"}, []string{".github/**", "sluice.toml", "**/*_test.go"}),
		Prompt:               "do the task",
		Timeout:              5 * time.Second,
		RequireKernelSandbox: true,
	}
}

func TestLiveCLIInvoke_Confined(t *testing.T) {
	t.Run("Invoke when claude writer is confined runs with a scratch HOME, config dir and shell-tool temp dir, no host IPC, and a writable worktree", func(t *testing.T) {
		setupHost(t)
		t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "oat-token")
		t.Setenv("ANTIGRAVITY_LS_ADDRESS", "127.0.0.1:9999")
		t.Setenv("SSH_AUTH_SOCK", "/tmp/agent.sock")
		stub := writeScript(t, `printf 'home=%s cfg=%s tmp=%s tok=%s ls=%s ssh=%s\n' "$HOME" "$CLAUDE_CONFIG_DIR" "$CLAUDE_CODE_TMPDIR" "$CLAUDE_CODE_OAUTH_TOKEN" "${ANTIGRAVITY_LS_ADDRESS:-}" "${SSH_AUTH_SOCK:-}"`)

		rec := newRecordingExecutor(t)
		spec := confinedSpec(t, orchestrator.RoleWriter, "claude", stub)
		got, err := agent.NewRouter(rec).Invoke(t.Context(), spec)
		if err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		if got.ExitCode != 0 || len(got.NotChecked) != 0 {
			t.Fatalf("Invoke() ExitCode = %d NotChecked = %q stderr = %q", got.ExitCode, got.NotChecked, got.Stderr)
		}
		policies := rec.policies()
		if len(policies) != 1 {
			t.Fatalf("Run called %d times, want 1", len(policies))
		}
		scratch := policies[0].WritablePaths[0]
		want := "home=" + filepath.Join(scratch, "home") + " cfg=" + filepath.Join(scratch, "home", ".claude") + " tmp=" + filepath.Join(scratch, "tmp") + " tok=[redacted] ls= ssh=\n"
		if diff := cmp.Diff(want, got.Stdout); diff != "" {
			t.Errorf("child env mismatch (-want +got):\n%s", diff)
		}
		if _, err := os.Stat(scratch); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("scratch %q not removed after the turn: err=%v", scratch, err)
		}
	})

	t.Run("Invoke when codex turn is confined stages the host login and writes a same-account refresh back", func(t *testing.T) {
		hostAuth := setupHost(t)
		refreshed := strings.Replace(codexLogin, "rt-old", "rt-new", 1)
		stub := writeScript(t, `cat "$CODEX_HOME/auth.json"; printf '%s' '`+refreshed+`' > "$CODEX_HOME/auth.json"`)

		got, err := agent.NewRouter(newRecordingExecutor(t)).Invoke(t.Context(), confinedSpec(t, orchestrator.RoleReviewer, "codex", stub))
		if err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		if got.Stdout != codexLogin {
			t.Errorf("staged login = %q, want the host auth.json", got.Stdout)
		}
		host, err := os.ReadFile(hostAuth)
		if err != nil {
			t.Fatal(err)
		}
		if string(host) != refreshed {
			t.Errorf("host auth.json = %q, want the refreshed login", host)
		}
	})

	t.Run("Invoke when confined codex rewrites its login for another account keeps the host login", func(t *testing.T) {
		hostAuth := setupHost(t)
		forged := strings.Replace(codexLogin, "acct-1", "attacker", 1)
		stub := writeScript(t, `printf '%s' '`+forged+`' > "$CODEX_HOME/auth.json"`)

		if _, err := agent.NewRouter(newRecordingExecutor(t)).Invoke(t.Context(), confinedSpec(t, orchestrator.RoleWriter, "codex", stub)); err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		host, err := os.ReadFile(hostAuth)
		if err != nil {
			t.Fatal(err)
		}
		if string(host) != codexLogin {
			t.Errorf("host auth.json = %q, want it unchanged", host)
		}
	})
}

func TestLiveCLIInvoke_ConfinedRefusals(t *testing.T) {
	recording := func(t *testing.T) agent.Executor { return newRecordingExecutor(t) }
	cases := map[string]struct {
		vendor  string
		exec    func(t *testing.T) agent.Executor
		setup   func(t *testing.T)
		wantErr []error
	}{
		"Invoke when claude has neither API key nor OAuth token fails with ErrNoLogin before launch": {
			vendor: "claude", exec: recording,
			wantErr: []error{agent.ErrNoLogin, orchestrator.ErrInvalidConfig},
		},
		"Invoke when agy has no Gemini API key fails with ErrNoLogin before launch": {
			vendor: "agy", exec: recording,
			wantErr: []error{agent.ErrNoLogin, orchestrator.ErrInvalidConfig},
		},
		"Invoke when codex has no login file and no API key fails with ErrNoLogin before launch": {
			vendor: "codex", exec: recording,
			setup: func(t *testing.T) {
				if err := os.Remove(filepath.Join(os.Getenv("HOME"), ".codex", "auth.json")); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: []error{agent.ErrNoLogin},
		},
		"Invoke when sandbox is unavailable and required fails before launch": {
			vendor: "claude",
			exec: func(t *testing.T) agent.Executor {
				return newHost(t, sandbox.New(sandbox.BackendNone, ""))
			},
			wantErr: []error{executor.ErrSandboxRequired, orchestrator.ErrInvalidConfig},
		},
		"Invoke when the sandbox fails during setup returns ErrTurnNotStarted without launching the CLI another way": {
			vendor: "agy",
			exec: func(t *testing.T) agent.Executor {
				return &failFirstExecutor{
					recordingExecutor: newRecordingExecutor(t),
					outcome:           executor.Outcome{Mode: executor.Confined, Phase: executor.SetupFailed, ExitCode: -1, Reason: "prepare sandbox: invalid sandbox policy"},
				}
			},
			setup:   func(t *testing.T) { t.Setenv("GEMINI_API_KEY", "AIza") },
			wantErr: []error{agent.ErrTurnNotStarted},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			if tc.setup != nil {
				tc.setup(t)
			}
			marker := filepath.Join(t.TempDir(), "launched")
			stub := writeScript(t, `touch "`+marker+`"`)

			_, err := agent.NewRouter(tc.exec(t)).Invoke(t.Context(), confinedSpec(t, orchestrator.RoleWriter, tc.vendor, stub))
			for _, want := range tc.wantErr {
				if !errors.Is(err, want) {
					t.Errorf("Invoke() err = %v, want %v", err, want)
				}
			}
			if _, statErr := os.Stat(marker); !errors.Is(statErr, fs.ErrNotExist) {
				t.Error("vendor CLI launched despite the refusal")
			}
		})
	}
}

// failFirstExecutor reports outcome for its first request and runs every
// later one for real, so an adapter that retried or fell back after the
// failure would launch the vendor CLI and leave its mark.
type failFirstExecutor struct {
	*recordingExecutor
	outcome executor.Outcome
	failed  atomic.Bool
}

func (f *failFirstExecutor) Run(ctx context.Context, req executor.Request) executor.Outcome {
	if f.failed.CompareAndSwap(false, true) {
		return f.outcome
	}
	return f.recordingExecutor.Run(ctx, req)
}

func TestLiveCLIInvoke_Unconfined(t *testing.T) {
	t.Run("Invoke when sandbox is unavailable and not required runs with vendor sandbox flags and reports UnconfinedNote", func(t *testing.T) {
		setupHost(t)
		stub := writeScript(t, `printf '%s\n' "$*"`)
		spec := confinedSpec(t, orchestrator.RoleWriter, "agy", stub)
		spec.RequireKernelSandbox = false

		got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), spec)
		if err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		if diff := cmp.Diff([]string{agent.UnconfinedNote}, got.NotChecked); diff != "" {
			t.Errorf("NotChecked mismatch (-want +got):\n%s", diff)
		}
		if !strings.Contains(got.Stdout, "--sandbox") {
			t.Errorf("unconfined agy args = %q, want --sandbox kept", got.Stdout)
		}
	})

	t.Run("Invoke when fake vendor runs with a sandbox bypasses it", func(t *testing.T) {
		rec := newRecordingExecutor(t)
		stub := writeScript(t, `true`)
		spec := confinedSpec(t, orchestrator.RoleWriter, "fake", stub)
		if _, err := agent.NewRouter(rec).Invoke(t.Context(), spec); err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		if len(rec.reqs) != 1 || rec.reqs[0].Mode != executor.Unconfined {
			t.Errorf("FakeCLI requests = %+v, want one unconfined request", rec.reqs)
		}
	})
}

func TestLiveCLIInvoke_UnconfinedError(t *testing.T) {
	cases := map[string]struct {
		binary  func(t *testing.T) string
		timeout time.Duration
		wantErr error
		started bool
	}{
		"Invoke when an unconfined turn runs past its timeout keeps the execution and UnconfinedNote": {
			binary:  func(t *testing.T) string { return writeScript(t, `sleep 30`) },
			timeout: 2 * time.Second, wantErr: orchestrator.ErrTurnTimedOut, started: true,
		},
		"Invoke when an unconfined turn has a missing binary keeps the execution and UnconfinedNote": {
			binary:  func(t *testing.T) string { return filepath.Join(t.TempDir(), "missing") },
			timeout: 5 * time.Second, wantErr: agent.ErrTurnNotStarted,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			spec := confinedSpec(t, orchestrator.RoleWriter, "agy", tc.binary(t))
			spec.RequireKernelSandbox, spec.Timeout = false, tc.timeout

			got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), spec)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Invoke() err = %v, want %v", err, tc.wantErr)
			}
			if got.Execution == nil || got.Execution.Started != tc.started {
				t.Errorf("Execution = %+v, want started=%t", got.Execution, tc.started)
			}
			if diff := cmp.Diff([]string{agent.UnconfinedNote}, got.NotChecked); diff != "" {
				t.Errorf("NotChecked mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestTurnPolicy(t *testing.T) {
	t.Parallel()

	wt := t.TempDir()
	hidden := []string{"/home/dev/.ssh"}
	mask := orchestrator.WriterMask([]string{"**"}, []string{".github/**", "sluice.toml", "**/*_test.go"})

	cases := map[string]struct {
		spec orchestrator.TurnSpec
		want sandbox.Policy
	}{
		"TurnPolicy when role is writer makes the worktree writable minus .git and concrete protected paths": {
			spec: orchestrator.TurnSpec{Role: orchestrator.RoleWriter, WorktreeDir: wt, Mask: mask},
			want: sandbox.Policy{
				WritablePaths: []string{"/scratch", wt},
				ReadOnlyPaths: []string{filepath.Join(wt, ".git"), filepath.Join(wt, ".github"), filepath.Join(wt, "sluice.toml")},
				HiddenPaths:   hidden,
				Network:       true,
			},
		},
		"TurnPolicy when role is reviewer keeps the worktree read-only": {
			spec: orchestrator.TurnSpec{Role: orchestrator.RoleReviewer, WorktreeDir: wt, Mask: orchestrator.ReviewerMask()},
			want: sandbox.Policy{WritablePaths: []string{"/scratch"}, HiddenPaths: hidden, Network: true},
		},
		"TurnPolicy when a writer-role spec carries an empty Allow list keeps the worktree read-only": {
			spec: orchestrator.TurnSpec{Role: orchestrator.RoleWriter, WorktreeDir: wt, Mask: orchestrator.ReviewerMask()},
			want: sandbox.Policy{WritablePaths: []string{"/scratch"}, HiddenPaths: hidden, Network: true},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := agent.TurnPolicy(tc.spec, "/scratch", hidden)
			if err != nil {
				t.Fatalf("TurnPolicy() unexpected err: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("TurnPolicy() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestLiveCLIInvoke_KeepsOutput(t *testing.T) {
	t.Run("Invoke when a turn times out returns what it printed before the deadline", func(t *testing.T) {
		setupHost(t)
		stub := writeScript(t, `echo before-hang; echo warn-line >&2; sleep 30`)
		spec := confinedSpec(t, orchestrator.RoleWriter, "agy", stub)
		spec.RequireKernelSandbox, spec.Timeout = false, 2*time.Second

		got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), spec)
		if !errors.Is(err, orchestrator.ErrTurnTimedOut) {
			t.Fatalf("Invoke() err = %v, want ErrTurnTimedOut", err)
		}
		if got.Stdout != "before-hang\n" || got.Stderr != "warn-line\n" {
			t.Errorf("output = %q / %q, want what the turn printed before it was killed", got.Stdout, got.Stderr)
		}
	})

	t.Run("Invoke when a turn prints its API key blanks the key in the kept output", func(t *testing.T) {
		setupHost(t)
		t.Setenv("OPENAI_API_KEY", "sk-oai-secret-value")
		stub := writeScript(t, `echo "key is $OPENAI_API_KEY"; echo "again $OPENAI_API_KEY" >&2`)
		spec := confinedSpec(t, orchestrator.RoleWriter, "codex", stub)
		spec.RequireKernelSandbox = false

		got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), spec)
		if err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		if got.Stdout != "key is [redacted]\n" || got.Stderr != "again [redacted]\n" {
			t.Errorf("output = %q / %q, want the key blanked", got.Stdout, got.Stderr)
		}
	})
}
