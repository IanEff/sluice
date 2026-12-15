package agent_test

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/orchestrator"
)

var _ orchestrator.VendorCLI = (*agent.LiveCLI)(nil)

func TestBuildVendorArgv_Success(t *testing.T) {
	t.Parallel()

	type argvResult struct {
		Binary string
		Args   []string
		Stdin  string
	}

	relOverride := filepath.Join("bin", "custom-agy")
	absOverride, err := filepath.Abs(relOverride)
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		spec orchestrator.TurnSpec
		want argvResult
	}{
		"BuildVendorArgv when claude runs as writer emits print and model flags": {
			spec: orchestrator.TurnSpec{
				Role:   orchestrator.RoleWriter,
				Pin:    orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6"},
				Prompt: "implement feature",
			},
			want: argvResult{
				Binary: "claude",
				Args:   []string{"-p", "--model", "claude-sonnet-4-6"},
				Stdin:  "implement feature",
			},
		},
		"BuildVendorArgv when claude runs as reviewer restricts allowedTools to Read,Glob,Grep": {
			spec: orchestrator.TurnSpec{
				Role:   orchestrator.RoleReviewer,
				Pin:    orchestrator.AgentPin{Vendor: "  CLAUDE ", Model: "claude-opus-4-6"},
				Prompt: "review diff",
			},
			want: argvResult{
				Binary: "claude",
				Args:   []string{"-p", "--model", "claude-opus-4-6", "--allowedTools", "Read,Glob,Grep"},
				Stdin:  "review diff",
			},
		},
		"BuildVendorArgv when claude has empty role fails closed to read-only allowedTools": {
			spec: orchestrator.TurnSpec{
				Pin:    orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6"},
				Prompt: "inspect repo",
			},
			want: argvResult{
				Binary: "claude",
				Args:   []string{"-p", "--model", "claude-sonnet-4-6", "--allowedTools", "Read,Glob,Grep"},
				Stdin:  "inspect repo",
			},
		},
		"BuildVendorArgv when codex runs as writer sets workspace-write sandbox and stdin dash": {
			spec: orchestrator.TurnSpec{
				Role:   orchestrator.RoleWriter,
				Pin:    orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.4"},
				Prompt: "fix bug",
			},
			want: argvResult{
				Binary: "codex",
				Args:   []string{"exec", "--model", "gpt-5.4", "--sandbox", "workspace-write", "-"},
				Stdin:  "fix bug",
			},
		},
		"BuildVendorArgv when codex runs as reviewer sets read-only sandbox and stdin dash": {
			spec: orchestrator.TurnSpec{
				Role:   orchestrator.RoleReviewer,
				Pin:    orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.4"},
				Prompt: "audit changes",
			},
			want: argvResult{
				Binary: "codex",
				Args:   []string{"exec", "--model", "gpt-5.4", "--sandbox", "read-only", "-"},
				Stdin:  "audit changes",
			},
		},
		"BuildVendorArgv when agy runs as writer sets accept-edits mode with sandbox and slash commands disabled": {
			spec: orchestrator.TurnSpec{
				Role:   orchestrator.RoleWriter,
				Pin:    orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro"},
				Prompt: "write parser",
			},
			want: argvResult{
				Binary: "agy",
				Args: []string{
					"-p",
					"--disable-slash-commands",
					"--sandbox",
					"--mode", "accept-edits",
					"--model", "gemini-2.5-pro",
				},
				Stdin: "write parser",
			},
		},
		"BuildVendorArgv when agy runs as reviewer sets plan mode": {
			spec: orchestrator.TurnSpec{
				Role:   orchestrator.RoleReviewer,
				Pin:    orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro"},
				Prompt: "review parser",
			},
			want: argvResult{
				Binary: "agy",
				Args: []string{
					"-p",
					"--disable-slash-commands",
					"--sandbox",
					"--mode", "plan",
					"--model", "gemini-2.5-pro",
				},
				Stdin: "review parser",
			},
		},
		"BuildVendorArgv when Pin.Binary is a bare command name overrides default vendor binary": {
			spec: orchestrator.TurnSpec{
				Role:   orchestrator.RoleWriter,
				Pin:    orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.4", Binary: "  codex-nightly "},
				Prompt: "hello",
			},
			want: argvResult{
				Binary: "codex-nightly",
				Args:   []string{"exec", "--model", "gpt-5.4", "--sandbox", "workspace-write", "-"},
				Stdin:  "hello",
			},
		},
		"BuildVendorArgv when Pin.Binary is a relative path resolves to an absolute path": {
			spec: orchestrator.TurnSpec{
				Role:   orchestrator.RoleReviewer,
				Pin:    orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro", Binary: relOverride},
				Prompt: "check",
			},
			want: argvResult{
				Binary: absOverride,
				Args: []string{
					"-p",
					"--disable-slash-commands",
					"--sandbox",
					"--mode", "plan",
					"--model", "gemini-2.5-pro",
				},
				Stdin: "check",
			},
		},
	}

	forbiddenFlags := []string{
		"--dangerously-skip-permissions",
		"--dangerously-bypass-approvals-and-sandbox",
		"--yolo",
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bin, args, stdin, err := agent.BuildVendorArgv(tc.spec)
			if err != nil {
				t.Fatalf("BuildVendorArgv() unexpected err: %v", err)
			}

			for _, bad := range forbiddenFlags {
				if slices.Contains(args, bad) {
					t.Errorf("BuildVendorArgv() emitted forbidden bypass flag %q in %v", bad, args)
				}
			}

			got := argvResult{Binary: bin, Args: args, Stdin: stdin}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("BuildVendorArgv() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildVendorArgv_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		spec    orchestrator.TurnSpec
		wantErr error
	}{
		"BuildVendorArgv when model is empty returns ErrUnpinnedModel": {
			spec: orchestrator.TurnSpec{
				Role: orchestrator.RoleWriter,
				Pin:  orchestrator.AgentPin{Vendor: "claude", Model: "   "},
			},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"BuildVendorArgv when vendor is fake returns ErrInvalidConfig": {
			spec: orchestrator.TurnSpec{
				Role: orchestrator.RoleWriter,
				Pin:  orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1"},
			},
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"BuildVendorArgv when vendor is deprecated gemini slug returns ErrInvalidConfig": {
			spec: orchestrator.TurnSpec{
				Role: orchestrator.RoleWriter,
				Pin:  orchestrator.AgentPin{Vendor: "gemini", Model: "gemini-2.5-pro"},
			},
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"BuildVendorArgv when vendor is unknown returns ErrInvalidConfig": {
			spec: orchestrator.TurnSpec{
				Role: orchestrator.RoleReviewer,
				Pin:  orchestrator.AgentPin{Vendor: "aider", Model: "v1"},
			},
			wantErr: orchestrator.ErrInvalidConfig,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, _, _, err := agent.BuildVendorArgv(tc.spec)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("BuildVendorArgv() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestRouterInvoke_LiveVendorsOfflineStub(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-live")
	t.Setenv("OPENAI_API_KEY", "sk-oai-live")
	t.Setenv("GEMINI_API_KEY", "AIza-agy-live")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/ssh-should-not-leak.sock")

	stub := writeScript(t, `
prompt="$(cat)"
printf 'args=%s\nprompt=%s\nant=%s oai=%s agy=%s ssh=%s\n' \
  "$*" \
  "$prompt" \
  "${ANTHROPIC_API_KEY:-}" \
  "${OPENAI_API_KEY:-}" \
  "${GEMINI_API_KEY:-}" \
  "${SSH_AUTH_SOCK:-}"
`)

	cases := map[string]struct {
		vendor     string
		model      string
		role       orchestrator.TurnRole
		wantStdout string
	}{
		"Invoke when router dispatches claude reviewer passes allowedTools and isolates Anthropic key": {
			vendor: "claude",
			model:  "claude-opus-4-6",
			role:   orchestrator.RoleReviewer,
			wantStdout: "args=-p --model claude-opus-4-6 --allowedTools Read,Glob,Grep\n" +
				"prompt=check wiring\n" +
				"ant=sk-ant-live oai= agy= ssh=\n",
		},
		"Invoke when router dispatches codex writer passes workspace-write and isolates OpenAI key": {
			vendor: "codex",
			model:  "gpt-5.4",
			role:   orchestrator.RoleWriter,
			wantStdout: "args=exec --model gpt-5.4 --sandbox workspace-write -\n" +
				"prompt=check wiring\n" +
				"ant= oai=sk-oai-live agy= ssh=\n",
		},
		"Invoke when router dispatches agy reviewer passes plan mode and isolates Google key": {
			vendor: "agy",
			model:  "gemini-2.5-pro",
			role:   orchestrator.RoleReviewer,
			wantStdout: "args=-p --disable-slash-commands --sandbox --mode plan --model gemini-2.5-pro\n" +
				"prompt=check wiring\n" +
				"ant= oai= agy=AIza-agy-live ssh=\n",
		},
	}

	router := agent.NewRouter()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := router.Invoke(t.Context(), orchestrator.TurnSpec{
				Role:        tc.role,
				Pin:         orchestrator.AgentPin{Vendor: tc.vendor, Model: tc.model, Binary: stub},
				WorktreeDir: t.TempDir(),
				Attempt:     1,
				Prompt:      "check wiring",
				Timeout:     5 * time.Second,
			})
			if err != nil {
				t.Fatalf("Invoke() unexpected err: %v", err)
			}
			if got.ExitCode != 0 {
				t.Fatalf("Invoke() ExitCode = %d, stderr = %q", got.ExitCode, got.Stderr)
			}
			if diff := cmp.Diff(tc.wantStdout, got.Stdout); diff != "" {
				t.Errorf("Invoke() stdout mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestNewRouterWithWrapper(t *testing.T) {
	t.Parallel()

	stub := writeScript(t, `printf 'tmpdir=%s args=%s\n' "${TMPDIR:-}" "$*"`)

	t.Run("Invoke when live vendor runs with CommandWrapper injects extraEnv records NotChecked and runs cleanup", func(t *testing.T) {
		t.Parallel()

		cleaned := false
		scratch := t.TempDir()
		wrap := func(_ orchestrator.TurnSpec, bin string, args []string) (string, []string, []string, []string, func() error, error) {
			return bin, append([]string{"--wrapped"}, args...), []string{"TMPDIR=" + scratch}, []string{"sandbox-note"}, func() error {
				cleaned = true
				return nil
			}, nil
		}

		router := agent.NewRouterWithWrapper(wrap)
		got, err := router.Invoke(t.Context(), orchestrator.TurnSpec{
			Role:        orchestrator.RoleReviewer,
			Pin:         orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro", Binary: stub},
			WorktreeDir: t.TempDir(),
			Timeout:     5 * time.Second,
		})
		if err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		if !cleaned {
			t.Error("expected CommandWrapper cleanup closure to be called")
		}
		if diff := cmp.Diff([]string{"sandbox-note"}, got.NotChecked); diff != "" {
			t.Errorf("NotChecked mismatch (-want +got):\n%s", diff)
		}
		wantOut := "tmpdir=" + scratch + " args=--wrapped -p --disable-slash-commands --sandbox --mode plan --model gemini-2.5-pro\n"
		if diff := cmp.Diff(wantOut, got.Stdout); diff != "" {
			t.Errorf("Stdout mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("Invoke when fake vendor runs with CommandWrapper bypasses live wrapper", func(t *testing.T) {
		t.Parallel()

		called := false
		router := agent.NewRouterWithWrapper(func(_ orchestrator.TurnSpec, bin string, args []string) (string, []string, []string, []string, func() error, error) {
			called = true
			return bin, args, nil, nil, func() error { return nil }, nil
		})

		_, err := router.Invoke(t.Context(), orchestrator.TurnSpec{
			Role:        orchestrator.RoleWriter,
			Pin:         orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: stub},
			WorktreeDir: t.TempDir(),
			Timeout:     5 * time.Second,
		})
		if err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		if called {
			t.Error("expected FakeCLI to bypass CommandWrapper")
		}
	})

	t.Run("Invoke when CommandWrapper fails returns error without launching subprocess", func(t *testing.T) {
		t.Parallel()

		router := agent.NewRouterWithWrapper(func(_ orchestrator.TurnSpec, _ string, _ []string) (string, []string, []string, []string, func() error, error) {
			return "", nil, nil, nil, nil, orchestrator.ErrInvalidConfig
		})

		_, err := router.Invoke(t.Context(), orchestrator.TurnSpec{
			Role:        orchestrator.RoleWriter,
			Pin:         orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6", Binary: stub},
			WorktreeDir: t.TempDir(),
			Timeout:     5 * time.Second,
		})
		if !errors.Is(err, orchestrator.ErrInvalidConfig) {
			t.Errorf("Invoke() err = %v, want ErrInvalidConfig", err)
		}
	})
}
