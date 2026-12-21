package config_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/config"
	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestDecodeConfig_Success(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		toml string
		want orchestrator.Config
	}{
		"DecodeConfig when minimal required fields are given fills defaults": {
			toml: `
verify = [["go", "test", "./..."]]

[writer]
vendor = "claude"
model  = "claude-sonnet-4-6"

[reviewer]
vendor = "codex"
model  = "gpt-5.2-codex"
`,
			want: orchestrator.Config{
				BaseBranch:     "main",
				Verify:         [][]string{{"go", "test", "./..."}},
				Writer:         orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6"},
				Reviewer:       orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.2-codex"},
				SteeringFiles:  []string{"AGENTS.md"},
				ProtectedPaths: []string{".git/**", ".github/**", "sluice.toml"},
				MaxAttempts:    2,
				MaxNeedsHuman:  2,
				TurnTimeoutSec: 600,
			},
		},
		"DecodeConfig when explicit overrides and fake same-vendor flag are set preserves all values": {
			toml: `
base_branch       = "develop"
verify            = [["go", "vet", "./..."], ["go", "test", "-race", "./..."]]
allow_same_vendor = true
steering_files    = ["AGENTS.md"]
protected_paths   = ["sluice.toml"]
max_attempts      = 3
max_needs_human   = 1
turn_timeout_sec  = 120

[writer]
vendor = "fake"
model  = "fake-v1"
binary = "./testdata/fake-agent.sh"

[reviewer]
vendor = "fake"
model  = "fake-v1"
binary = "./testdata/fake-agent.sh"
`,
			want: orchestrator.Config{
				BaseBranch:      "develop",
				Verify:          [][]string{{"go", "vet", "./..."}, {"go", "test", "-race", "./..."}},
				Writer:          orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: "./testdata/fake-agent.sh"},
				Reviewer:        orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: "./testdata/fake-agent.sh"},
				AllowSameVendor: true,
				SteeringFiles:   []string{"AGENTS.md"},
				ProtectedPaths:  []string{"sluice.toml", ".git/**"},
				MaxAttempts:     3,
				MaxNeedsHuman:   1,
				TurnTimeoutSec:  120,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := config.DecodeConfig(strings.NewReader(tc.toml))
			if err != nil {
				t.Fatalf("DecodeConfig() unexpected err: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("DecodeConfig() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestDecodeConfig_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		toml    string
		wantErr error
	}{
		"DecodeConfig when TOML syntax is malformed returns ErrInvalidConfig": {
			toml:    `verify = [unclosed`,
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"DecodeConfig when unknown key is present returns ErrInvalidConfig": {
			toml: `
verify = [["go", "test", "./..."]]
max_attemps = 4

[writer]
vendor = "claude"
model  = "claude-sonnet-4-6"

[reviewer]
vendor = "codex"
model  = "gpt-5.2-codex"
`,
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"DecodeConfig when model uses floating latest alias returns ErrUnpinnedModel": {
			toml: `
verify = [["go", "test", "./..."]]

[writer]
vendor = "claude"
model  = "claude-sonnet-latest"

[reviewer]
vendor = "codex"
model  = "gpt-5.2-codex"
`,
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"DecodeConfig when reviewer names agy returns ErrVendorUnsupported": {
			toml: `
verify = [["go", "test", "./..."]]

[writer]
vendor = "claude"
model  = "claude-sonnet-4-6"

[reviewer]
vendor = "agy"
model  = "gemini-2.5-pro"
`,
			wantErr: orchestrator.ErrVendorUnsupported,
		},
		"DecodeConfig when writer names agy returns ErrVendorUnsupported": {
			toml: `
verify = [["go", "test", "./..."]]

[writer]
vendor = "agy"
model  = "gemini-2.5-pro"

[reviewer]
vendor = "codex"
model  = "gpt-5.2-codex"
`,
			wantErr: orchestrator.ErrVendorUnsupported,
		},
		"DecodeConfig when writer and reviewer share vendor without override returns ErrSameVendor": {
			toml: `
verify = [["go", "test", "./..."]]

[writer]
vendor = "claude"
model  = "claude-sonnet-4-6"

[reviewer]
vendor = "claude"
model  = "claude-opus-4-6"
`,
			wantErr: orchestrator.ErrSameVendor,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := config.DecodeConfig(strings.NewReader(tc.toml))
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("DecodeConfig() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestDecodeConfig_RetiredKey(t *testing.T) {
	t.Parallel()

	for name, value := range map[string]string{
		"DecodeConfig when the retired require_kernel_sandbox key is true names allow_unsandboxed":  "true",
		"DecodeConfig when the retired require_kernel_sandbox key is false names allow_unsandboxed": "false",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			raw := "verify = [[\"go\", \"test\"]]\nrequire_kernel_sandbox = " + value + "\n" + `
[writer]
vendor = "claude"
model  = "claude-sonnet-4-6"

[reviewer]
vendor = "codex"
model  = "gpt-5.2-codex"
`
			_, err := config.DecodeConfig(strings.NewReader(raw))
			if !errors.Is(err, orchestrator.ErrInvalidConfig) {
				t.Fatalf("DecodeConfig() err = %v, want %v", err, orchestrator.ErrInvalidConfig)
			}
			if !strings.Contains(err.Error(), "allow_unsandboxed") || strings.Contains(err.Error(), "unknown config key") {
				t.Errorf("DecodeConfig() err = %q, want it to name allow_unsandboxed and not call the key unknown", err)
			}
		})
	}
}

func TestDecodeTask_Success(t *testing.T) {
	t.Parallel()

	raw := `
id   = "fix-parser"
goal = "Reject trailing tokens after JSON verdict."
`
	got, err := config.DecodeTask(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeTask() unexpected err: %v", err)
	}
	want := orchestrator.Task{
		ID:           "fix-parser",
		Goal:         "Reject trailing tokens after JSON verdict.",
		AllowedPaths: []string{"**"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("DecodeTask() mismatch (-want +got):\n%s", diff)
	}
}

func TestDecodeTask_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		toml    string
		wantErr error
	}{
		"DecodeTask when unknown key is present returns ErrInvalidTask": {
			toml: `
id     = "fix-parser"
goal   = "Fix parser."
allwed = ["internal/**"]
`,
			wantErr: orchestrator.ErrInvalidTask,
		},
		"DecodeTask when task ID contains slash returns ErrInvalidTask": {
			toml: `
id   = "bad/id"
goal = "Fix parser."
`,
			wantErr: orchestrator.ErrInvalidTask,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := config.DecodeTask(strings.NewReader(tc.toml))
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("DecodeTask() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestResolveAndLoadFiles(t *testing.T) {
	t.Parallel()

	t.Run("ResolveConfigPath probes override then repoRoot then gitCommonDir and LoadConfig reads file", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		repoRoot := filepath.Join(dir, "repo")
		commonDir := filepath.Join(dir, "common")
		if err := os.MkdirAll(filepath.Join(commonDir, "sluice"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(repoRoot, 0o750); err != nil {
			t.Fatal(err)
		}

		validConfig := `
verify = [["true"]]
[writer]
vendor = "claude"
model  = "claude-sonnet-4-6"
[reviewer]
vendor = "codex"
model  = "gpt-5.2-codex"
`
		commonCfg := filepath.Join(commonDir, "sluice", "sluice.toml")
		if err := os.WriteFile(commonCfg, []byte(validConfig), 0o600); err != nil {
			t.Fatal(err)
		}

		// Falls back to <gitCommonDir>/sluice/sluice.toml when repoRoot has none.
		gotPath, err := config.ResolveConfigPath(repoRoot, commonDir, "")
		if err != nil {
			t.Fatalf("ResolveConfigPath(common fallback) err: %v", err)
		}
		if gotPath != commonCfg {
			t.Errorf("ResolveConfigPath() = %q, want %q", gotPath, commonCfg)
		}

		// Prefers <repoRoot>/sluice.toml when present.
		repoCfg := filepath.Join(repoRoot, "sluice.toml")
		if err := os.WriteFile(repoCfg, []byte(validConfig), 0o600); err != nil {
			t.Fatal(err)
		}
		gotPath, err = config.ResolveConfigPath(repoRoot, commonDir, "")
		if err != nil {
			t.Fatalf("ResolveConfigPath(repoRoot) err: %v", err)
		}
		if gotPath != repoCfg {
			t.Errorf("ResolveConfigPath() = %q, want %q", gotPath, repoCfg)
		}

		if _, err := config.LoadConfig(gotPath); err != nil {
			t.Errorf("LoadConfig(%q) unexpected err: %v", gotPath, err)
		}

		taskPath := filepath.Join(dir, "task.toml")
		if err := os.WriteFile(taskPath, []byte("id = \"t1\"\ngoal = \"ship\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := config.LoadTask(taskPath); err != nil {
			t.Errorf("LoadTask(%q) unexpected err: %v", taskPath, err)
		}
	})

	t.Run("ResolveConfigPath and LoadTask when files do not exist wrap sentinel and fs.ErrNotExist", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		if _, err := config.ResolveConfigPath(dir, dir, ""); !errors.Is(err, orchestrator.ErrInvalidConfig) {
			t.Errorf("ResolveConfigPath(empty) err = %v, want ErrInvalidConfig", err)
		}
		if _, err := config.ResolveConfigPath(dir, dir, filepath.Join(dir, "missing.toml")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ResolveConfigPath(missing override) err = %v, want fs.ErrNotExist", err)
		}
		if _, err := config.LoadTask(filepath.Join(dir, "missing-task.toml")); !errors.Is(err, orchestrator.ErrInvalidTask) {
			t.Errorf("LoadTask(missing) err = %v, want ErrInvalidTask", err)
		}
	})
}
