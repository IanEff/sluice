package agent_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	writer := func(vendor, model string) orchestrator.TurnSpec {
		return orchestrator.TurnSpec{Role: orchestrator.RoleWriter, Pin: orchestrator.AgentPin{Vendor: vendor, Model: model}, Prompt: "task"}
	}
	reviewer := func(vendor, model string) orchestrator.TurnSpec {
		return orchestrator.TurnSpec{Role: orchestrator.RoleReviewer, Pin: orchestrator.AgentPin{Vendor: vendor, Model: model}, Prompt: "task"}
	}

	cases := map[string]struct {
		spec     orchestrator.TurnSpec
		confined bool
		want     argvResult
	}{
		"BuildVendorArgv when claude writer is confined allows edits and Bash": {
			spec: writer("claude", "claude-sonnet-4-6"), confined: true,
			want: argvResult{"claude", []string{"-p", "--model", "claude-sonnet-4-6", "--setting-sources", "user", "--strict-mcp-config", "--output-format", "stream-json", "--verbose", "--allowedTools", "Read,Edit,Write,Glob,Grep,Bash"}, "task"},
		},
		"BuildVendorArgv when claude writer is unconfined allows edits but no shell": {
			spec: writer("claude", "claude-sonnet-4-6"),
			want: argvResult{"claude", []string{"-p", "--model", "claude-sonnet-4-6", "--setting-sources", "user", "--strict-mcp-config", "--output-format", "stream-json", "--verbose", "--allowedTools", "Read,Edit,Write,Glob,Grep"}, "task"},
		},
		"BuildVendorArgv when claude reviewer is confined may also run git diff, log and show and nothing else": {
			spec: reviewer("  CLAUDE ", "claude-opus-4-6"), confined: true,
			want: argvResult{"claude", []string{"-p", "--model", "claude-opus-4-6", "--setting-sources", "user", "--strict-mcp-config", "--output-format", "stream-json", "--verbose", "--allowedTools", "Read,Glob,Grep,Bash(git diff:*),Bash(git log:*),Bash(git show:*)"}, "task"},
		},
		"BuildVendorArgv when claude reviewer is unconfined gets no shell at all": {
			spec: reviewer("claude", "claude-opus-4-6"),
			want: argvResult{"claude", []string{"-p", "--model", "claude-opus-4-6", "--setting-sources", "user", "--strict-mcp-config", "--output-format", "stream-json", "--verbose", "--allowedTools", "Read,Glob,Grep"}, "task"},
		},
		"BuildVendorArgv when claude has empty role fails closed to read-only allowedTools": {
			spec: orchestrator.TurnSpec{Pin: orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6"}, Prompt: "task"}, confined: true,
			want: argvResult{"claude", []string{"-p", "--model", "claude-sonnet-4-6", "--setting-sources", "user", "--strict-mcp-config", "--output-format", "stream-json", "--verbose", "--allowedTools", "Read,Glob,Grep"}, "task"},
		},
		"BuildVendorArgv when codex writer is confined turns off codex's own sandbox": {
			spec: writer("codex", "gpt-5.4"), confined: true,
			want: argvResult{"codex", []string{"exec", "--ephemeral", "--model", "gpt-5.4", "--sandbox", "danger-full-access", "-c", `approval_policy="never"`, "-c", "project_doc_max_bytes=0", "-"}, "task"},
		},
		"BuildVendorArgv when codex reviewer is confined turns off codex's own sandbox": {
			spec: reviewer("codex", "gpt-5.4"), confined: true,
			want: argvResult{"codex", []string{"exec", "--ephemeral", "--model", "gpt-5.4", "--sandbox", "danger-full-access", "-c", `approval_policy="never"`, "-c", "project_doc_max_bytes=0", "-"}, "task"},
		},
		"BuildVendorArgv when codex writer is unconfined keeps workspace-write": {
			spec: writer("codex", "gpt-5.4"),
			want: argvResult{"codex", []string{"exec", "--ephemeral", "--model", "gpt-5.4", "--sandbox", "workspace-write", "-c", `approval_policy="never"`, "-c", "project_doc_max_bytes=0", "-"}, "task"},
		},
		"BuildVendorArgv when codex reviewer is unconfined keeps read-only": {
			spec: reviewer("codex", "gpt-5.4"),
			want: argvResult{"codex", []string{"exec", "--ephemeral", "--model", "gpt-5.4", "--sandbox", "read-only", "-c", `approval_policy="never"`, "-c", "project_doc_max_bytes=0", "-"}, "task"},
		},
		"BuildVendorArgv when agy writer is confined drops --sandbox and sets accept-edits": {
			spec: writer("agy", "gemini-2.5-pro"), confined: true,
			want: argvResult{"agy", []string{"-p", "--disable-slash-commands", "--mode", "accept-edits", "--model", "gemini-2.5-pro"}, "task"},
		},
		"BuildVendorArgv when agy reviewer is unconfined keeps --sandbox and sets plan mode": {
			spec: reviewer("agy", "gemini-2.5-pro"),
			want: argvResult{"agy", []string{"-p", "--disable-slash-commands", "--sandbox", "--mode", "plan", "--model", "gemini-2.5-pro"}, "task"},
		},
		"BuildVendorArgv when Pin.Binary is a bare command name overrides default vendor binary": {
			spec: orchestrator.TurnSpec{Role: orchestrator.RoleWriter, Pin: orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.4", Binary: "  codex-nightly "}, Prompt: "task"},
			want: argvResult{"codex-nightly", []string{"exec", "--ephemeral", "--model", "gpt-5.4", "--sandbox", "workspace-write", "-c", `approval_policy="never"`, "-c", "project_doc_max_bytes=0", "-"}, "task"},
		},
		"BuildVendorArgv when Pin.Binary is a relative path resolves to an absolute path": {
			spec: orchestrator.TurnSpec{Role: orchestrator.RoleReviewer, Pin: orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro", Binary: relOverride}, Prompt: "task"}, confined: true,
			want: argvResult{absOverride, []string{"-p", "--disable-slash-commands", "--mode", "plan", "--model", "gemini-2.5-pro"}, "task"},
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

			bin, args, stdin, err := agent.BuildVendorArgv(tc.spec, tc.confined)
			if err != nil {
				t.Fatalf("BuildVendorArgv() unexpected err: %v", err)
			}
			for _, bad := range forbiddenFlags {
				if slices.Contains(args, bad) {
					t.Errorf("BuildVendorArgv() emitted forbidden bypass flag %q in %v", bad, args)
				}
			}
			if !tc.confined && slices.Contains(args, "danger-full-access") {
				t.Errorf("BuildVendorArgv() disabled the vendor sandbox on an unconfined turn: %v", args)
			}
			got := argvResult{Binary: bin, Args: args, Stdin: stdin}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("BuildVendorArgv() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// A worktree the operator's codex config trusts would otherwise start its MCP
// servers. codex keys trust by resolved path, and only an inline table carries
// a path holding dots or quotes through -c.
func TestBuildVendorArgv_CodexWorktreeTrust(t *testing.T) {
	t.Parallel()

	resolved := filepath.Join(canonicalTempDir(t), `.claude "wt" v0.1`)
	if err := os.Mkdir(resolved, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(resolved, link); err != nil {
		t.Fatal(err)
	}
	quoted := `"` + strings.ReplaceAll(resolved, `"`, `\"`) + `"`
	want := "projects={" + quoted + `={trust_level="untrusted"}}`

	for name, dir := range map[string]string{
		"BuildVendorArgv when the codex worktree is a resolved path marks it untrusted":      resolved,
		"BuildVendorArgv when the codex worktree is a symlink marks its target as untrusted": link,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, args, _, err := agent.BuildVendorArgv(orchestrator.TurnSpec{
				Role: orchestrator.RoleReviewer, Pin: orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.4"}, WorktreeDir: dir,
			}, true)
			if err != nil {
				t.Fatalf("BuildVendorArgv() unexpected err: %v", err)
			}
			if !slices.Contains(args, want) {
				t.Errorf("BuildVendorArgv() args = %q, want %q among them", args, want)
			}
		})
	}
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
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

			_, _, _, err := agent.BuildVendorArgv(tc.spec, true)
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

	wt := canonicalTempDir(t)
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
			wantStdout: "args=-p --model claude-opus-4-6 --setting-sources user --strict-mcp-config --output-format stream-json --verbose --allowedTools Read,Glob,Grep\n" +
				"prompt=check wiring\n" +
				"ant=[redacted] oai= agy= ssh=\n",
		},
		"Invoke when router dispatches codex writer passes workspace-write and isolates OpenAI key": {
			vendor: "codex",
			model:  "gpt-5.4",
			role:   orchestrator.RoleWriter,
			wantStdout: `args=exec --ephemeral --model gpt-5.4 --sandbox workspace-write -c approval_policy="never" -c project_doc_max_bytes=0 -c projects={"` + wt + `"={trust_level="untrusted"}} -` + "\n" +
				"prompt=check wiring\n" +
				"ant= oai=[redacted] agy= ssh=\n",
		},
		"Invoke when router dispatches agy reviewer passes plan mode and isolates Google key": {
			vendor: "agy",
			model:  "gemini-2.5-pro",
			role:   orchestrator.RoleReviewer,
			wantStdout: "args=-p --disable-slash-commands --sandbox --mode plan --model gemini-2.5-pro\n" +
				"prompt=check wiring\n" +
				"ant= oai= agy=[redacted] ssh=\n",
		},
	}

	router := agent.NewRouter(newHost(t, nil))
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := router.Invoke(t.Context(), orchestrator.TurnSpec{
				Role:        tc.role,
				Pin:         orchestrator.AgentPin{Vendor: tc.vendor, Model: tc.model, Binary: stub},
				WorktreeDir: wt,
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
