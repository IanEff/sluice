package store_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
)

// seedFixture copies testdata/<fixture> to <root>/<id>/run.json, the layout
// [store.Store] reads, and returns the destination path.
func seedFixture(t *testing.T, root, fixture, id string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "run.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func legacyRequiredRun() orchestrator.Run {
	return orchestrator.Run{
		SchemaVersion: 1,
		ID:            "legacy-required",
		CreatedAt:     time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		UpdatedAt:     time.Date(2026, 12, 10, 9, 5, 0, 0, time.UTC),
		Status:        orchestrator.StatusHalted,
		LastStage:     orchestrator.StatusVerifying,
		HaltKind:      orchestrator.HaltInfra,
		HaltReason:    `exec "go": executable file not found in $PATH`,
		Config: orchestrator.Config{
			BaseBranch:     "main",
			Verify:         [][]string{{"go", "test", "./..."}},
			Writer:         orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.1-codex"},
			Reviewer:       orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6"},
			SteeringFiles:  []string{"AGENTS.md", "docs/rejected.md"},
			ProtectedPaths: []string{".git/**", ".github/**", "sluice.toml"},
			MaxAttempts:    2,
			MaxNeedsHuman:  2,
			TurnTimeoutSec: 600,
		},
		Task: orchestrator.Task{
			ID:           "legacy-required",
			Goal:         "Fix the off-by-one in Add.",
			AllowedPaths: []string{"calc.go"},
		},
		Branch:      "sluice/legacy-required",
		WorktreeDir: "/repo/.git/sluice/worktrees/legacy-required",
		BaseSHA:     "1111111111111111111111111111111111111111",
		HeadSHA:     "2222222222222222222222222222222222222222",
		Attempt:     1,
		Attempts: []orchestrator.AttemptRecord{{
			Number:       1,
			CommitSHA:    "2222222222222222222222222222222222222222",
			ChangedFiles: []string{"calc.go"},
		}},
		NotChecked: []string{},
	}
}

func legacyOmittedRun() orchestrator.Run {
	return orchestrator.Run{
		SchemaVersion: 1,
		ID:            "legacy-omitted",
		CreatedAt:     time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC),
		UpdatedAt:     time.Date(2026, 12, 9, 14, 20, 0, 0, time.UTC),
		Status:        orchestrator.StatusNeedsHuman,
		Config: orchestrator.Config{
			BaseBranch:     "main",
			Verify:         [][]string{{"go", "test", "./..."}},
			Writer:         orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6"},
			Reviewer:       orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.1-codex"},
			SteeringFiles:  []string{"AGENTS.md", "docs/rejected.md"},
			ProtectedPaths: []string{".git/**", ".github/**", "sluice.toml"},
			MaxAttempts:    2,
			MaxNeedsHuman:  2,
			TurnTimeoutSec: 600,
		},
		Task: orchestrator.Task{
			ID:           "legacy-omitted",
			Goal:         "Add a Sub function.",
			AllowedPaths: []string{"**"},
		},
		Branch:      "sluice/legacy-omitted",
		WorktreeDir: "/repo/.git/sluice/worktrees/legacy-omitted",
		BaseSHA:     "3333333333333333333333333333333333333333",
		HeadSHA:     "4444444444444444444444444444444444444444",
		Attempt:     1,
		Attempts: []orchestrator.AttemptRecord{{
			Number:       1,
			CommitSHA:    "4444444444444444444444444444444444444444",
			ChangedFiles: []string{"calc.go"},
			Verify: &orchestrator.VerifyResult{
				Green:    true,
				Commands: []orchestrator.CommandResult{{Argv: []string{"go", "test", "./..."}, ExitCode: 0, DurationMS: 812}},
			},
			Review: &orchestrator.ReviewResult{
				Vendor:     "codex",
				Model:      "gpt-5.1-codex",
				Decision:   orchestrator.VerdictApprove,
				DurationMS: 41000,
			},
		}},
		NotChecked: []string{"os_kernel_sandbox (unavailable; vendor --sandbox flags and post-turn git FileMask only)"},
	}
}

// legacyFalseRun is the run loaded from a record that sets
// require_kernel_sandbox to false, which still requires the sandbox.
func legacyFalseRun() orchestrator.Run {
	r := legacyOmittedRun()
	r.ID = "legacy-false"
	r.Task.ID = "legacy-false"
	r.Branch = "sluice/legacy-false"
	r.WorktreeDir = "/repo/.git/sluice/worktrees/legacy-false"
	return r
}

func currentUnsandboxedRun() orchestrator.Run {
	return orchestrator.Run{
		SchemaVersion: 1,
		ID:            "current-unsandboxed",
		CreatedAt:     time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC),
		UpdatedAt:     time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC),
		Status:        orchestrator.StatusQueued,
		Config: orchestrator.Config{
			BaseBranch:       "main",
			Verify:           [][]string{{"go", "test", "./..."}},
			Writer:           orchestrator.AgentPin{Vendor: "fake", Model: "fake-1"},
			Reviewer:         orchestrator.AgentPin{Vendor: "fake", Model: "fake-1"},
			AllowSameVendor:  true,
			AllowUnsandboxed: true,
			SteeringFiles:    []string{"AGENTS.md"},
			ProtectedPaths:   []string{".git/**"},
			MaxAttempts:      3,
			MaxNeedsHuman:    1,
			TurnTimeoutSec:   120,
		},
		Task: orchestrator.Task{
			ID:           "current-unsandboxed",
			Goal:         "Rename Add to Sum.",
			AllowedPaths: []string{"**"},
		},
		NotChecked: []string{},
	}
}

func TestStoreLoadSchema1_Success(t *testing.T) {
	cases := map[string]struct {
		fixture string
		id      string
		want    orchestrator.Run
	}{
		"Load when a pre-allow_unsandboxed record sets require_kernel_sandbox true returns the run with the sandbox required": {
			fixture: "v1-legacy-require-true.json",
			id:      "legacy-required",
			want:    legacyRequiredRun(),
		},
		"Load when a pre-allow_unsandboxed record omits require_kernel_sandbox returns the run with the sandbox required": {
			fixture: "v1-legacy-omitted.json",
			id:      "legacy-omitted",
			want:    legacyOmittedRun(),
		},
		"Load when a pre-allow_unsandboxed record sets require_kernel_sandbox false returns the run with the sandbox required": {
			fixture: "v1-legacy-require-false.json",
			id:      "legacy-false",
			want:    legacyFalseRun(),
		},
		"Load when a current record sets allow_unsandboxed returns the run with the opt-out preserved": {
			fixture: "v1-current.json",
			id:      "current-unsandboxed",
			want:    currentUnsandboxedRun(),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			seedFixture(t, root, tc.fixture, tc.id)

			got, err := store.New(root).Load(t.Context(), tc.id)
			if err != nil {
				t.Fatalf("Load(%q) unexpected err: %v", tc.id, err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("Load(%q) mismatch (-want +got):\n%s", tc.id, diff)
			}
		})
	}
}

func TestStoreLoadSchema1_Error(t *testing.T) {
	cases := map[string]struct {
		fixture string
		id      string
		wantErr error // nil when the decoder's own error is the only signal
		wantMsg string
	}{
		"Load when a record sets both require_kernel_sandbox true and allow_unsandboxed returns ErrContradictoryRecord": {
			fixture: "v1-contradictory.json",
			id:      "contradictory",
			wantErr: store.ErrContradictoryRecord,
		},
		"Load when a schema-1 record has an unknown config field returns an error naming the field": {
			fixture: "v1-unknown-field.json",
			id:      "unknown-field",
			wantMsg: "sandbox_profile",
		},
		"Load when a schema-1 record carries halt_category returns an error naming the field": {
			fixture: "v1-with-halt-category.json",
			id:      "schema2-halt-category",
			wantMsg: "halt_category",
		},
		"Load when a schema-1 attempt carries a writer turn returns an error naming the field": {
			fixture: "v1-with-writer-turn.json",
			id:      "schema2-writer",
			wantMsg: "writer",
		},
		"Load when a schema-1 verify command carries execution returns an error naming the field": {
			fixture: "v1-with-command-execution.json",
			id:      "schema2-execution",
			wantMsg: "execution",
		},
		"Load when a record has a schema_version this build does not read returns ErrUnsupportedSchema": {
			fixture: "v99-future.json",
			id:      "future",
			wantErr: store.ErrUnsupportedSchema,
		},
		"Load when a record is truncated JSON returns a decode error": {
			fixture: "malformed.json",
			id:      "malformed",
			wantMsg: "decode",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := seedFixture(t, root, tc.fixture, tc.id)

			got, err := store.New(root).Load(t.Context(), tc.id)
			if err == nil {
				t.Fatalf("Load(%q) = (%+v, nil), want error", tc.id, got)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("Load(%q) err = %v, want %v", tc.id, err, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("Load(%q) err = %q, want it to mention %q", tc.id, err, tc.wantMsg)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("Load(%q) err = %q, want it to name %s", tc.id, err, path)
			}
		})
	}
}

func TestStoreSchema1Lifecycle_Success(t *testing.T) {
	t.Run("List when legacy and current records share the store returns all of them by CreatedAt", func(t *testing.T) {
		root := t.TempDir()
		seedFixture(t, root, "v1-current.json", "current-unsandboxed")
		seedFixture(t, root, "v1-legacy-require-true.json", "legacy-required")
		seedFixture(t, root, "v1-legacy-omitted.json", "legacy-omitted")

		got, err := store.New(root).List(t.Context())
		if err != nil {
			t.Fatalf("List() unexpected err: %v", err)
		}
		want := []orchestrator.Run{legacyOmittedRun(), legacyRequiredRun(), currentUnsandboxedRun()}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("List() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("Save after Load when the record carries require_kernel_sandbox rewrites it in the current shape and version", func(t *testing.T) {
		root := t.TempDir()
		path := seedFixture(t, root, "v1-legacy-require-true.json", "legacy-required")
		s := store.New(root)

		loaded, err := s.Load(t.Context(), "legacy-required")
		if err != nil {
			t.Fatalf("Load() unexpected err: %v", err)
		}
		if err := s.Save(t.Context(), loaded); err != nil {
			t.Fatalf("Save() unexpected err: %v", err)
		}

		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "require_kernel_sandbox") {
			t.Errorf("saved run.json still contains require_kernel_sandbox:\n%s", raw)
		}
		reloaded, err := s.Load(t.Context(), "legacy-required")
		if err != nil {
			t.Fatalf("Load(after save) unexpected err: %v", err)
		}
		want := loaded
		want.SchemaVersion = orchestrator.CurrentSchemaVersion
		if diff := cmp.Diff(want, reloaded); diff != "" {
			t.Errorf("Load(after save) mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("PrepareResume when a legacy record halted at verifying restarts it at verifying", func(t *testing.T) {
		root := t.TempDir()
		seedFixture(t, root, "v1-legacy-require-true.json", "legacy-required")

		r, err := store.New(root).Load(t.Context(), "legacy-required")
		if err != nil {
			t.Fatalf("Load() unexpected err: %v", err)
		}
		if err := (&orchestrator.Engine{}).PrepareResume(&r); err != nil {
			t.Fatalf("PrepareResume() unexpected err: %v", err)
		}
		if r.Status != orchestrator.StatusVerifying {
			t.Errorf("PrepareResume() status = %q, want %q", r.Status, orchestrator.StatusVerifying)
		}
	})

	t.Run("RunUntilStop when a legacy record halted at verifying is resumed carries it to needs_human and saves schema 2", func(t *testing.T) {
		root := t.TempDir()
		path := seedFixture(t, root, "v1-legacy-require-true.json", "legacy-required")
		s := store.New(root)
		r, err := s.Load(t.Context(), "legacy-required")
		if err != nil {
			t.Fatalf("Load() unexpected err: %v", err)
		}
		verifier := &greenVerifier{}
		eng := &orchestrator.Engine{
			Store:     s,
			Workspace: resumableWorkspace{},
			Verifier:  verifier,
			Agents:    approvingReviewer{},
		}
		if err := eng.PrepareResume(&r); err != nil {
			t.Fatalf("PrepareResume() unexpected err: %v", err)
		}

		got, err := eng.RunUntilStop(t.Context(), r)
		if err != nil {
			t.Fatalf("RunUntilStop() unexpected err: %v", err)
		}
		if got.Status != orchestrator.StatusNeedsHuman {
			t.Errorf("RunUntilStop() status = %q, want %q", got.Status, orchestrator.StatusNeedsHuman)
		}
		if !verifier.sawSandboxRequired {
			t.Error("RunFloor() RequireKernelSandbox = false, want true for a legacy record")
		}
		saved, err := s.Load(t.Context(), "legacy-required")
		if err != nil {
			t.Fatalf("Load(after resume) unexpected err: %v", err)
		}
		if saved.SchemaVersion != orchestrator.CurrentSchemaVersion || saved.Status != orchestrator.StatusNeedsHuman {
			t.Errorf("Load(after resume) = schema %d status %q, want schema %d status %q",
				saved.SchemaVersion, saved.Status, orchestrator.CurrentSchemaVersion, orchestrator.StatusNeedsHuman)
		}
		if raw, err := os.ReadFile(path); err != nil || strings.Contains(string(raw), "require_kernel_sandbox") {
			t.Errorf("run.json after resume: err=%v, still has require_kernel_sandbox:\n%s", err, raw)
		}
	})

	t.Run("StartNew when legacy records are in the store admits a new task and persists it beside them", func(t *testing.T) {
		root := t.TempDir()
		seedFixture(t, root, "v1-legacy-require-true.json", "legacy-required")
		seedFixture(t, root, "v1-legacy-omitted.json", "legacy-omitted")
		s := store.New(root)
		eng := &orchestrator.Engine{
			Store:     s,
			Workspace: unprovisionable{},
			Now:       func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) },
		}

		got, err := eng.StartNew(t.Context(), admissionConfig(), orchestrator.Task{ID: "fresh-task", Goal: "Add Mul."})
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if got.SchemaVersion != orchestrator.CurrentSchemaVersion {
			t.Errorf("StartNew() SchemaVersion = %d, want %d", got.SchemaVersion, orchestrator.CurrentSchemaVersion)
		}

		runs, err := s.List(t.Context())
		if err != nil {
			t.Fatalf("List() unexpected err: %v", err)
		}
		var ids []string
		for _, r := range runs {
			ids = append(ids, r.ID)
		}
		if diff := cmp.Diff([]string{"legacy-omitted", "legacy-required", "fresh-task"}, ids); diff != "" {
			t.Errorf("List() IDs mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("ListReadable when one record has an unsupported schema returns the readable runs and names the bad one", func(t *testing.T) {
		root := t.TempDir()
		seedFixture(t, root, "v1-legacy-omitted.json", "legacy-omitted")
		path := seedFixture(t, root, "v99-future.json", "future")

		got, bad, err := store.New(root).ListReadable(t.Context())
		if err != nil {
			t.Fatalf("ListReadable() unexpected err: %v", err)
		}
		if diff := cmp.Diff([]orchestrator.Run{legacyOmittedRun()}, got); diff != "" {
			t.Errorf("ListReadable() runs mismatch (-want +got):\n%s", diff)
		}
		if len(bad) != 1 || bad[0].ID != "future" || !errors.Is(bad[0].Err, store.ErrUnsupportedSchema) || !strings.Contains(bad[0].Err.Error(), path) {
			t.Errorf("ListReadable() unreadable = %+v, want one entry for %q wrapping %v naming %s", bad, "future", store.ErrUnsupportedSchema, path)
		}
	})
}

func TestStoreSchema1Lifecycle_Error(t *testing.T) {
	t.Run("List when one record has an unsupported schema returns ErrUnsupportedSchema naming that record", func(t *testing.T) {
		root := t.TempDir()
		seedFixture(t, root, "v1-legacy-omitted.json", "legacy-omitted")
		path := seedFixture(t, root, "v99-future.json", "future")

		got, err := store.New(root).List(t.Context())
		if !errors.Is(err, store.ErrUnsupportedSchema) {
			t.Fatalf("List() = (%d runs, %v), want %v", len(got), err, store.ErrUnsupportedSchema)
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("List() err = %q, want it to name %s", err, path)
		}
	})

	t.Run("StartNew when a halted legacy record holds the same task ID refuses with ErrInvalidTask", func(t *testing.T) {
		root := t.TempDir()
		seedFixture(t, root, "v1-legacy-require-true.json", "legacy-required")
		eng := &orchestrator.Engine{Store: store.New(root), Workspace: unprovisionable{}}

		_, err := eng.StartNew(t.Context(), admissionConfig(), orchestrator.Task{ID: "legacy-required", Goal: "Again."})
		if !errors.Is(err, orchestrator.ErrInvalidTask) {
			t.Errorf("StartNew() err = %v, want %v", err, orchestrator.ErrInvalidTask)
		}
	})
}

// greenVerifier passes every floor and notes whether the engine asked for the
// kernel sandbox.
type greenVerifier struct{ sawSandboxRequired bool }

func (v *greenVerifier) RunFloor(_ context.Context, spec orchestrator.VerifySpec) (orchestrator.VerifyResult, error) {
	v.sawSandboxRequired = spec.RequireKernelSandbox
	return orchestrator.VerifyResult{Green: true}, nil
}

// approvingReviewer answers every turn with an approve verdict.
type approvingReviewer struct{}

func (approvingReviewer) Invoke(context.Context, orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	return orchestrator.TurnOutput{Stdout: `{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}`}, nil
}

// resumableWorkspace is a [orchestrator.Workspace] over an empty worktree
// where every turn leaves the tree clean.
type resumableWorkspace struct{ unprovisionable }

func (resumableWorkspace) OpenDirFS(string) (fs.FS, error) { return fstest.MapFS{}, nil }

func (resumableWorkspace) FinalizeTurn(context.Context, string, orchestrator.FileMask, string) (string, []string, []string, error) {
	return "", nil, nil, nil
}

func (resumableWorkspace) VerifyFindings(_ context.Context, _ string, raw []orchestrator.Finding) ([]orchestrator.Finding, []orchestrator.DroppedFinding, error) {
	return raw, nil, nil
}

func admissionConfig() orchestrator.Config {
	return orchestrator.Config{
		Verify:   [][]string{{"go", "test", "./..."}},
		Writer:   orchestrator.AgentPin{Vendor: "codex", Model: "gpt-5.1-codex"},
		Reviewer: orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6"},
	}
}

// unprovisionable is a [orchestrator.Workspace] whose Provision always fails,
// so an admitted run halts at queued before any agent or verify port is used.
type unprovisionable struct{}

var errNoWorktree = errors.New("no worktree in this test")

func (unprovisionable) Provision(context.Context, string, string) (string, string, string, error) {
	return "", "", "", errNoWorktree
}

func (unprovisionable) Tip(context.Context, string, string, string) (orchestrator.BranchTip, error) {
	return orchestrator.BranchTip{}, errNoWorktree
}

func (unprovisionable) OpenDirFS(string) (fs.FS, error) { return nil, errNoWorktree }

func (unprovisionable) ResetTo(context.Context, string, string) error { return errNoWorktree }

func (unprovisionable) FinalizeTurn(context.Context, string, orchestrator.FileMask, string) (string, []string, []string, error) {
	return "", nil, nil, errNoWorktree
}

func (unprovisionable) VerifyFindings(context.Context, string, []orchestrator.Finding) ([]orchestrator.Finding, []orchestrator.DroppedFinding, error) {
	return nil, nil, errNoWorktree
}

func (unprovisionable) Remove(context.Context, string, bool, string) error { return errNoWorktree }
