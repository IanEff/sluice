package agent_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestScrubEnv(t *testing.T) {
	t.Parallel()

	sampleEnv := []string{
		"PATH=/usr/local/bin:/usr/bin",
		"HOME=/Users/dev",
		"TMPDIR=/tmp/scratch",
		"USER=dev",
		"TERM=xterm-256color",
		"LANG=en_US.UTF-8",
		"LC_ALL=C",
		"XDG_CONFIG_HOME=/Users/dev/.config",
		"GOPATH=/Users/dev/go",
		"GOMODCACHE=/Users/dev/go/pkg/mod",
		"GOCACHE=/Users/dev/.cache/go-build",
		"SSH_AUTH_SOCK=/tmp/ssh-agent.sock",
		"GITHUB_TOKEN=ghp_secret",
		"AWS_SECRET_ACCESS_KEY=aws_secret",
		"ANTHROPIC_API_KEY=sk-ant-123",
		"CLAUDE_CODE_USE_BEDROCK=1",
		"OPENAI_API_KEY=sk-proj-456",
		"CODEX_HOME=/Users/dev/.codex",
		"GEMINI_API_KEY=AIza-789",
		"GOOGLE_API_KEY=AIza-google",
		"GEMINI_MODEL_HINT=ignore",
		"AGY_TOKEN=agy-secret",
		"GIT_CONFIG_NOSYSTEM=0",
		"GIT_TERMINAL_PROMPT=1",
	}

	baseWant := []string{
		"PATH=/usr/local/bin:/usr/bin",
		"HOME=/Users/dev",
		"TMPDIR=/tmp/scratch",
		"USER=dev",
		"TERM=xterm-256color",
		"LANG=en_US.UTF-8",
		"LC_ALL=C",
		"XDG_CONFIG_HOME=/Users/dev/.config",
		"GOPATH=/Users/dev/go",
		"GOMODCACHE=/Users/dev/go/pkg/mod",
		"GOCACHE=/Users/dev/.cache/go-build",
	}

	cases := map[string]struct {
		environ []string
		vendor  string
		want    []string
	}{
		"ScrubEnv when vendor is claude keeps base and Claude keys while stripping foreign keys and SSH_AUTH_SOCK": {
			environ: sampleEnv,
			vendor:  "claude",
			want: append(append([]string{}, baseWant...),
				"ANTHROPIC_API_KEY=sk-ant-123",
				"CLAUDE_CODE_USE_BEDROCK=1",
				"GIT_CONFIG_NOSYSTEM=1",
				"GIT_TERMINAL_PROMPT=0",
			),
		},
		"ScrubEnv when vendor is codex with mixed-case whitespace keeps OpenAI and Codex keys only": {
			environ: sampleEnv,
			vendor:  "  CoDeX ",
			want: append(append([]string{}, baseWant...),
				"OPENAI_API_KEY=sk-proj-456",
				"CODEX_HOME=/Users/dev/.codex",
				"GIT_CONFIG_NOSYSTEM=1",
				"GIT_TERMINAL_PROMPT=0",
			),
		},
		"ScrubEnv when vendor is agy keeps Antigravity and Google keys while stripping Claude and OpenAI keys": {
			environ: sampleEnv,
			vendor:  "agy",
			want: append(append([]string{}, baseWant...),
				"GEMINI_API_KEY=AIza-789",
				"GOOGLE_API_KEY=AIza-google",
				"GEMINI_MODEL_HINT=ignore",
				"AGY_TOKEN=agy-secret",
				"GIT_CONFIG_NOSYSTEM=1",
				"GIT_TERMINAL_PROMPT=0",
			),
		},
		"ScrubEnv when vendor is fake strips all vendor credentials and enforces git non-interactive overrides": {
			environ: sampleEnv,
			vendor:  "fake",
			want: append(append([]string{}, baseWant...),
				"GIT_CONFIG_NOSYSTEM=1",
				"GIT_TERMINAL_PROMPT=0",
			),
		},
		"ScrubEnv when input contains malformed entries or values with equals signs preserves valid entries intact": {
			environ: []string{
				"NO_EQUALS_SIGN",
				"=EMPTY_KEY",
				"GOCACHE=/tmp/cache=v2",
				"UNLISTED_SECRET=drop=me",
			},
			vendor: "fake",
			want: []string{
				"GOCACHE=/tmp/cache=v2",
				"GIT_CONFIG_NOSYSTEM=1",
				"GIT_TERMINAL_PROMPT=0",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := agent.ScrubEnv(tc.environ, tc.vendor)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("ScrubEnv() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFakeCLIInvoke_EnvScrubbing(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/tmp/leaked-ssh.sock")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-leaked")

	script := writeScript(t, `
printf 'has_path=%s ssh=%s ant=%s nosys=%s prompt=%s\n' \
  "${PATH:+yes}" \
  "${SSH_AUTH_SOCK:-}" \
  "${ANTHROPIC_API_KEY:-}" \
  "${GIT_CONFIG_NOSYSTEM:-}" \
  "${GIT_TERMINAL_PROMPT:-}"
`)

	got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), orchestrator.TurnSpec{
		Role:        orchestrator.RoleWriter,
		Pin:         orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: filepath.Clean(script)},
		WorktreeDir: t.TempDir(),
		Attempt:     1,
		Timeout:     5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Invoke() unexpected err: %v", err)
	}

	wantLine := "has_path=yes ssh= ant= nosys=1 prompt=0"
	if strings.TrimSpace(got.Stdout) != wantLine {
		t.Errorf("child env = %q, want %q", strings.TrimSpace(got.Stdout), wantLine)
	}
}
