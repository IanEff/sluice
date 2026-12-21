package orchestrator_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func validConfig() orchestrator.Config {
	return orchestrator.Config{
		Verify: [][]string{{"go", "test", "./..."}},
		Writer: orchestrator.AgentPin{
			Vendor: "claude",
			Model:  "claude-sonnet-4-20250514",
		},
		Reviewer: orchestrator.AgentPin{
			Vendor: "codex",
			Model:  "gpt-5.2-codex",
		},
	}.WithDefaults()
}

func TestAgentPinValidate_Success(t *testing.T) {
	cases := map[string]struct {
		pin orchestrator.AgentPin
	}{
		"Validate when vendor is claude with pinned model returns nil": {
			pin: orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-20250514"},
		},
		"Validate when vendor is codex with pinned model returns nil": {
			pin: orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.2-codex"},
		},
		"Validate when vendor is fake with pinned model returns nil": {
			pin: orchestrator.AgentPin{Vendor: "fake", Model: "fake-v1", Binary: "/tmp/fake-cli"},
		},
		"Validate when vendor has surrounding whitespace and uppercase returns nil": {
			pin: orchestrator.AgentPin{Vendor: "  Claude  ", Model: "claude-sonnet-4-20250514"},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := tc.pin.Validate("writer"); err != nil {
				t.Errorf("AgentPin(%+v).Validate(%q) = %v, want nil", tc.pin, "writer", err)
			}
		})
	}
}

func TestAgentPinValidate_Error(t *testing.T) {
	cases := map[string]struct {
		pin     orchestrator.AgentPin
		wantErr error
	}{
		"Validate when vendor is empty returns ErrInvalidConfig": {
			pin:     orchestrator.AgentPin{Vendor: "", Model: "claude-sonnet-4-20250514"},
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"Validate when vendor is unknown returns ErrInvalidConfig": {
			pin:     orchestrator.AgentPin{Vendor: "mystery", Model: "mystery-v1"},
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"Validate when model is empty returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "claude", Model: ""},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model is whitespace only returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "claude", Model: "   "},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model is latest returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "claude", Model: "latest"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model has -latest suffix returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-latest"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model has :latest suffix returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5:LATEST"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model is floating alias opus returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "claude", Model: "opus"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model is floating alias sonnet returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "claude", Model: "Sonnet"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model is floating alias haiku returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "claude", Model: "haiku"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model is floating alias pro returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "codex", Model: "pro"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model is floating alias flash returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "codex", Model: "flash"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model is floating alias default returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "codex", Model: "default"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when model is floating alias auto returns ErrUnpinnedModel": {
			pin:     orchestrator.AgentPin{Vendor: "codex", Model: "auto"},
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when vendor is agy returns ErrVendorUnsupported": {
			pin:     orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro-001"},
			wantErr: orchestrator.ErrVendorUnsupported,
		},
		"Validate when vendor is agy with unpinned model returns ErrVendorUnsupported": {
			pin:     orchestrator.AgentPin{Vendor: " AGY ", Model: "pro"},
			wantErr: orchestrator.ErrVendorUnsupported,
		},
		"Validate when vendor is agy returns ErrInvalidConfig": {
			pin:     orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro-001"},
			wantErr: orchestrator.ErrInvalidConfig,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := tc.pin.Validate("reviewer")
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("AgentPin(%+v).Validate(%q) err = %v, want %v", tc.pin, "reviewer", err, tc.wantErr)
			}
		})
	}
}

func TestAgentPinValidate_AgyMessage(t *testing.T) {
	err := orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro-001"}.Validate("reviewer")
	if err == nil {
		t.Fatal("Validate(agy) = nil, want error")
	}
	for _, want := range []string{"reviewer", "agy", "not supported in this version", "claude", "codex", "fake"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Validate(agy) = %q, want it to contain %q", err, want)
		}
	}
}

func TestConfigWithDefaults(t *testing.T) {
	cases := map[string]struct {
		in   orchestrator.Config
		want orchestrator.Config
	}{
		"WithDefaults when optional fields are zero fills all defaults": {
			in: orchestrator.Config{},
			want: orchestrator.Config{
				BaseBranch:     "main",
				SteeringFiles:  []string{"AGENTS.md"},
				ProtectedPaths: []string{".git/**", ".github/**", "sluice.toml"},
				MaxAttempts:    2,
				MaxNeedsHuman:  2,
				TurnTimeoutSec: 600,
			},
		},
		"WithDefaults when custom values are provided preserves them and appends .git/**": {
			in: orchestrator.Config{
				BaseBranch:     "trunk",
				SteeringFiles:  []string{"RULES.md"},
				ProtectedPaths: []string{".github/**"},
				MaxAttempts:    4,
				MaxNeedsHuman:  5,
				TurnTimeoutSec: 900,
			},
			want: orchestrator.Config{
				BaseBranch:     "trunk",
				SteeringFiles:  []string{"RULES.md"},
				ProtectedPaths: []string{".github/**", ".git/**"},
				MaxAttempts:    4,
				MaxNeedsHuman:  5,
				TurnTimeoutSec: 900,
			},
		},
		"WithDefaults when custom ProtectedPaths already includes .git/** does not duplicate it": {
			in: orchestrator.Config{
				ProtectedPaths: []string{".git/**", "go.mod"},
			},
			want: orchestrator.Config{
				BaseBranch:     "main",
				SteeringFiles:  []string{"AGENTS.md"},
				ProtectedPaths: []string{".git/**", "go.mod"},
				MaxAttempts:    2,
				MaxNeedsHuman:  2,
				TurnTimeoutSec: 600,
			},
		},
		"WithDefaults when numeric limits are negative leaves them untouched for Validate": {
			in: orchestrator.Config{
				MaxAttempts:    -1,
				MaxNeedsHuman:  -2,
				TurnTimeoutSec: -3,
			},
			want: orchestrator.Config{
				BaseBranch:     "main",
				SteeringFiles:  []string{"AGENTS.md"},
				ProtectedPaths: []string{".git/**", ".github/**", "sluice.toml"},
				MaxAttempts:    -1,
				MaxNeedsHuman:  -2,
				TurnTimeoutSec: -3,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := tc.in.WithDefaults()
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("Config.WithDefaults() mismatch (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("WithDefaults when caller mutates input slices does not alias returned config", func(t *testing.T) {
		steering := []string{"AGENTS.md"}
		protected := []string{".github/**"}
		got := orchestrator.Config{
			SteeringFiles:  steering,
			ProtectedPaths: protected,
		}.WithDefaults()

		steering[0] = "MUTATED.md"
		protected[0] = "MUTATED/**"

		wantSteering := []string{"AGENTS.md"}
		if diff := cmp.Diff(wantSteering, got.SteeringFiles); diff != "" {
			t.Errorf("SteeringFiles aliased caller slice (-want +got):\n%s", diff)
		}
		wantProtected := []string{".github/**", ".git/**"}
		if diff := cmp.Diff(wantProtected, got.ProtectedPaths); diff != "" {
			t.Errorf("ProtectedPaths aliased caller slice (-want +got):\n%s", diff)
		}
	})
}

func TestConfigValidate_Success(t *testing.T) {
	cases := map[string]struct {
		mutate func(*orchestrator.Config)
	}{
		"Validate when config uses distinct pinned vendors and valid verify commands returns nil": {
			mutate: func(*orchestrator.Config) {},
		},
		"Validate when same vendor is explicitly allowed via AllowSameVendor returns nil": {
			mutate: func(c *orchestrator.Config) {
				c.AllowSameVendor = true
				c.Reviewer = orchestrator.AgentPin{Vendor: "claude", Model: "claude-opus-4-20250514"}
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(&cfg)
			if err := cfg.Validate(); err != nil {
				t.Errorf("Config.Validate() = %v, want nil", err)
			}
		})
	}
}

func TestConfigValidate_Error(t *testing.T) {
	cases := map[string]struct {
		mutate   func(*orchestrator.Config)
		wantErrs []error
	}{
		"Validate when writer vendor is unknown returns ErrInvalidConfig": {
			mutate:   func(c *orchestrator.Config) { c.Writer.Vendor = "bogus" },
			wantErrs: []error{orchestrator.ErrInvalidConfig},
		},
		"Validate when writer model is floating returns ErrUnpinnedModel": {
			mutate:   func(c *orchestrator.Config) { c.Writer.Model = "sonnet" },
			wantErrs: []error{orchestrator.ErrUnpinnedModel},
		},
		"Validate when reviewer vendor is unknown returns ErrInvalidConfig": {
			mutate:   func(c *orchestrator.Config) { c.Reviewer.Vendor = "" },
			wantErrs: []error{orchestrator.ErrInvalidConfig},
		},
		"Validate when reviewer model is floating returns ErrUnpinnedModel": {
			mutate:   func(c *orchestrator.Config) { c.Reviewer.Model = "gemini-latest" },
			wantErrs: []error{orchestrator.ErrUnpinnedModel},
		},
		"Validate when writer and reviewer share vendor without override returns ErrInvalidConfig and ErrSameVendor": {
			mutate: func(c *orchestrator.Config) {
				c.Reviewer = orchestrator.AgentPin{Vendor: "CLAUDE", Model: "claude-opus-4-20250514"}
			},
			wantErrs: []error{orchestrator.ErrInvalidConfig, orchestrator.ErrSameVendor},
		},
		"Validate when verify list is empty returns ErrInvalidConfig": {
			mutate:   func(c *orchestrator.Config) { c.Verify = nil },
			wantErrs: []error{orchestrator.ErrInvalidConfig},
		},
		"Validate when verify contains empty command slice returns ErrInvalidConfig": {
			mutate:   func(c *orchestrator.Config) { c.Verify = [][]string{{}} },
			wantErrs: []error{orchestrator.ErrInvalidConfig},
		},
		"Validate when verify command binary is whitespace returns ErrInvalidConfig": {
			mutate:   func(c *orchestrator.Config) { c.Verify = [][]string{{"   ", "./..."}} },
			wantErrs: []error{orchestrator.ErrInvalidConfig},
		},
		"Validate when MaxAttempts is less than 1 returns ErrInvalidConfig": {
			mutate:   func(c *orchestrator.Config) { c.MaxAttempts = 0 },
			wantErrs: []error{orchestrator.ErrInvalidConfig},
		},
		"Validate when MaxNeedsHuman is less than 1 returns ErrInvalidConfig": {
			mutate:   func(c *orchestrator.Config) { c.MaxNeedsHuman = -1 },
			wantErrs: []error{orchestrator.ErrInvalidConfig},
		},
		"Validate when TurnTimeoutSec is less than 1 returns ErrInvalidConfig": {
			mutate:   func(c *orchestrator.Config) { c.TurnTimeoutSec = 0 },
			wantErrs: []error{orchestrator.ErrInvalidConfig},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			tc.mutate(&cfg)
			err := cfg.Validate()
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Errorf("Config.Validate() err = %v, want match for %v", err, want)
				}
			}
		})
	}
}

func TestTaskWithDefaults(t *testing.T) {
	cases := map[string]struct {
		in   orchestrator.Task
		want orchestrator.Task
	}{
		"WithDefaults when AllowedPaths is empty defaults to doublestar without setting ID or Goal": {
			in: orchestrator.Task{},
			want: orchestrator.Task{
				AllowedPaths: []string{"**"},
			},
		},
		"WithDefaults when AllowedPaths is provided preserves explicit patterns": {
			in: orchestrator.Task{
				ID:           "fix-mask",
				Goal:         "Tighten glob matching",
				AllowedPaths: []string{"internal/orchestrator/**"},
			},
			want: orchestrator.Task{
				ID:           "fix-mask",
				Goal:         "Tighten glob matching",
				AllowedPaths: []string{"internal/orchestrator/**"},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := tc.in.WithDefaults()
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("Task.WithDefaults() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestTaskValidate_Success(t *testing.T) {
	cases := map[string]struct {
		task orchestrator.Task
	}{
		"Validate when task has valid slug, goal, and default AllowedPaths returns nil": {
			task: orchestrator.Task{
				ID:   "step2-verdict_1",
				Goal: "Implement ParseReviewVerdict",
			}.WithDefaults(),
		},
		"Validate when task ID is 64 characters long returns nil": {
			task: orchestrator.Task{
				ID:           "a" + strings.Repeat("b", 63),
				Goal:         "Boundary length ID",
				AllowedPaths: []string{"internal/**"},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := tc.task.Validate(); err != nil {
				t.Errorf("Task(%+v).Validate() = %v, want nil", tc.task, err)
			}
		})
	}
}

func TestTaskValidate_Error(t *testing.T) {
	cases := map[string]struct {
		task orchestrator.Task
	}{
		"Validate when ID is empty returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "", Goal: "Do work", AllowedPaths: []string{"**"}},
		},
		"Validate when ID contains uppercase letters returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "FixBug", Goal: "Do work", AllowedPaths: []string{"**"}},
		},
		"Validate when ID starts with dash returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "-flag", Goal: "Do work", AllowedPaths: []string{"**"}},
		},
		"Validate when ID contains slash returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "a/b", Goal: "Do work", AllowedPaths: []string{"**"}},
		},
		"Validate when ID contains dot returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "v1.0", Goal: "Do work", AllowedPaths: []string{"**"}},
		},
		"Validate when ID exceeds 64 characters returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "a" + strings.Repeat("b", 64), Goal: "Do work", AllowedPaths: []string{"**"}},
		},
		"Validate when Goal is whitespace only returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "ok-id", Goal: "   \n\t ", AllowedPaths: []string{"**"}},
		},
		"Validate when AllowedPaths is empty returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "ok-id", Goal: "Do work", AllowedPaths: nil},
		},
		"Validate when AllowedPaths contains blank pattern returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "ok-id", Goal: "Do work", AllowedPaths: []string{"   "}},
		},
		"Validate when AllowedPaths contains malformed glob returns ErrInvalidTask": {
			task: orchestrator.Task{ID: "ok-id", Goal: "Do work", AllowedPaths: []string{"internal/[unclosed"}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := tc.task.Validate()
			if !errors.Is(err, orchestrator.ErrInvalidTask) {
				t.Errorf("Task(%+v).Validate() err = %v, want %v", tc.task, err, orchestrator.ErrInvalidTask)
			}
		})
	}
}
