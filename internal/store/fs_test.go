package store_test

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

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
)

var _ orchestrator.RunStore = (*store.Store)(nil)

func TestStoreSaveLoad_Success(t *testing.T) {
	created := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	updated := created.Add(2 * time.Minute)

	richRun := orchestrator.Run{
		SchemaVersion: orchestrator.CurrentSchemaVersion,
		ID:            "add-store",
		CreatedAt:     created,
		UpdatedAt:     updated,
		Status:        orchestrator.StatusNeedsHuman,
		Config: orchestrator.Config{
			BaseBranch: "main",
			Verify:     [][]string{{"go", "test", "-race", "./..."}},
			Writer:     orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6"},
			Reviewer:   orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro"},
		}.WithDefaults(),
		Task: orchestrator.Task{
			ID:           "add-store",
			Goal:         "Implement atomic filesystem RunStore.",
			AllowedPaths: []string{"internal/store/**"},
		},
		Branch:      "sluice/add-store",
		WorktreeDir: "/tmp/wt/add-store",
		BaseSHA:     "aaa1111",
		HeadSHA:     "bbb2222",
		Attempt:     1,
		Attempts: []orchestrator.AttemptRecord{
			{
				Number:       1,
				CommitSHA:    "bbb2222",
				ChangedFiles: []string{"internal/store/fs.go"},
				Verify: &orchestrator.VerifyResult{
					Green: true,
					Commands: []orchestrator.CommandResult{
						{Argv: []string{"go", "test", "-race", "./..."}, ExitCode: 0, DurationMS: 42},
					},
				},
				Review: &orchestrator.ReviewResult{
					Vendor:   "agy",
					Model:    "gemini-2.5-pro",
					Decision: orchestrator.VerdictApprove,
					Dropped: []orchestrator.DroppedFinding{
						{
							Finding: orchestrator.Finding{
								Path:     "internal/store/fs.go",
								Line:     999,
								Quote:    "missing",
								Claim:    "hallucinated line",
								Blocking: false,
							},
							Reason: orchestrator.DropLineOOB,
						},
					},
					DurationMS: 1200,
				},
			},
		},
		NotChecked: []string{},
	}

	t.Run("Save then Load when run is populated round-trips all fields and leaves no temp files", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "runs")
		s := store.New(root)

		if err := s.Save(t.Context(), richRun); err != nil {
			t.Fatalf("Save() unexpected err: %v", err)
		}

		got, err := s.Load(t.Context(), richRun.ID)
		if err != nil {
			t.Fatalf("Load(%q) unexpected err: %v", richRun.ID, err)
		}
		if diff := cmp.Diff(richRun, got); diff != "" {
			t.Errorf("Load(%q) mismatch (-want +got):\n%s", richRun.ID, diff)
		}

		entries, err := os.ReadDir(filepath.Join(root, richRun.ID))
		if err != nil {
			t.Fatalf("ReadDir(run dir) unexpected err: %v", err)
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".tmp") {
				t.Errorf("Save() left temporary file behind: %q", entry.Name())
			}
		}
	})

	t.Run("Save when called twice for same ID overwrites prior state atomically", func(t *testing.T) {
		s := store.New(t.TempDir())
		initial := orchestrator.Run{
			SchemaVersion: orchestrator.CurrentSchemaVersion,
			ID:            "retry-run",
			CreatedAt:     created,
			UpdatedAt:     created,
			Status:        orchestrator.StatusQueued,
			NotChecked:    []string{},
		}
		if err := s.Save(t.Context(), initial); err != nil {
			t.Fatalf("Save(initial) unexpected err: %v", err)
		}

		next := initial
		next.Status = orchestrator.StatusWriting
		next.Attempt = 1
		next.HeadSHA = "ccc3333"
		next.UpdatedAt = updated
		if err := s.Save(t.Context(), next); err != nil {
			t.Fatalf("Save(next) unexpected err: %v", err)
		}

		got, err := s.Load(t.Context(), next.ID)
		if err != nil {
			t.Fatalf("Load(%q) unexpected err: %v", next.ID, err)
		}
		if diff := cmp.Diff(next, got); diff != "" {
			t.Errorf("Load(%q) mismatch after overwrite (-want +got):\n%s", next.ID, diff)
		}
	})
}

func TestStoreSave_Error(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	cases := map[string]struct {
		ctx     context.Context
		id      string
		wantErr error
	}{
		"Save when context is canceled returns context.Canceled": {
			ctx:     canceledCtx,
			id:      "valid-id",
			wantErr: context.Canceled,
		},
		"Save when run ID is empty returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      "",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Save when run ID is dot returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      ".",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Save when run ID is dot-dot returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      "..",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Save when run ID contains parent traversal returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      "../escape",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Save when run ID contains slash returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      "nested/id",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Save when run ID contains backslash returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      `nested\id`,
			wantErr: orchestrator.ErrInvalidTask,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := store.New(t.TempDir())
			err := s.Save(tc.ctx, orchestrator.Run{ID: tc.id})
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("Save(id=%q) err = %v, want %v", tc.id, err, tc.wantErr)
			}
		})
	}
}

func TestStoreLoad_Error(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	cases := map[string]struct {
		ctx     context.Context
		id      string
		setup   func(t *testing.T, root string)
		wantErr error
	}{
		"Load when context is canceled returns context.Canceled": {
			ctx:     canceledCtx,
			id:      "valid-id",
			wantErr: context.Canceled,
		},
		"Load when run ID is empty returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      "",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Load when run ID is dot returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      ".",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Load when run ID is dot-dot returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      "..",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Load when run ID contains parent traversal returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      "../escape",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Load when run ID contains slash returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      "nested/id",
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Load when run ID contains backslash returns ErrInvalidTask": {
			ctx:     t.Context(),
			id:      `nested\id`,
			wantErr: orchestrator.ErrInvalidTask,
		},
		"Load when run file does not exist returns fs.ErrNotExist": {
			ctx:     t.Context(),
			id:      "missing-run",
			wantErr: fs.ErrNotExist,
		},
		"Load when run file contains invalid JSON returns error": {
			ctx: t.Context(),
			id:  "corrupt-run",
			setup: func(t *testing.T, root string) {
				t.Helper()
				dir := filepath.Join(root, "corrupt-run")
				if err := os.MkdirAll(dir, 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte("{not-json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		"Load when run file contains unknown field returns error": {
			ctx: t.Context(),
			id:  "unknown-field",
			setup: func(t *testing.T, root string) {
				t.Helper()
				dir := filepath.Join(root, "unknown-field")
				if err := os.MkdirAll(dir, 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte(`{"id":"unknown-field","bogus":true}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, root)
			}
			s := store.New(root)
			got, err := s.Load(tc.ctx, tc.id)
			if err == nil {
				t.Fatalf("Load(%q) = (%+v, nil), want error", tc.id, got)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("Load(%q) err = %v, want %v", tc.id, err, tc.wantErr)
			}
		})
	}
}

func TestStoreList_Success(t *testing.T) {
	t1 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	makeRun := func(id string, created time.Time) orchestrator.Run {
		return orchestrator.Run{
			SchemaVersion: orchestrator.CurrentSchemaVersion,
			ID:            id,
			CreatedAt:     created,
			UpdatedAt:     created,
			Status:        orchestrator.StatusQueued,
			NotChecked:    []string{},
		}
	}

	t.Run("List when root directory does not exist returns nil slice and nil error", func(t *testing.T) {
		s := store.New(filepath.Join(t.TempDir(), "does-not-exist"))
		got, err := s.List(t.Context())
		if err != nil {
			t.Fatalf("List() unexpected err: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("List() = %+v, want empty", got)
		}
	})

	t.Run("List when root directory is empty returns nil slice and nil error", func(t *testing.T) {
		s := store.New(t.TempDir())
		got, err := s.List(t.Context())
		if err != nil {
			t.Fatalf("List() unexpected err: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("List() = %+v, want empty", got)
		}
	})

	t.Run("List when multiple runs exist sorts by CreatedAt ascending and tie-breaks by ID", func(t *testing.T) {
		s := store.New(t.TempDir())
		rLate := makeRun("a-late", t2)
		rEarlyB := makeRun("b-early", t1)
		rEarlyA := makeRun("a-early", t1)

		for _, r := range []orchestrator.Run{rLate, rEarlyB, rEarlyA} {
			if err := s.Save(t.Context(), r); err != nil {
				t.Fatalf("Save(%q) unexpected err: %v", r.ID, err)
			}
		}

		got, err := s.List(t.Context())
		if err != nil {
			t.Fatalf("List() unexpected err: %v", err)
		}
		want := []orchestrator.Run{rEarlyA, rEarlyB, rLate}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("List() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("List when root contains stray files and empty subdirectories ignores them", func(t *testing.T) {
		root := t.TempDir()
		s := store.New(root)
		valid := makeRun("valid-run", t1)
		if err := s.Save(t.Context(), valid); err != nil {
			t.Fatalf("Save() unexpected err: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root, ".DS_Store"), []byte("junk"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "incomplete-dir"), 0o750); err != nil {
			t.Fatal(err)
		}

		got, err := s.List(t.Context())
		if err != nil {
			t.Fatalf("List() unexpected err: %v", err)
		}
		want := []orchestrator.Run{valid}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("List() mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestStoreList_Error(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	t.Run("List when context is canceled returns context.Canceled", func(t *testing.T) {
		s := store.New(t.TempDir())
		_, err := s.List(canceledCtx)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("List(canceled) err = %v, want %v", err, context.Canceled)
		}
	})

	t.Run("List when a run directory contains corrupt JSON returns error", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "broken-run")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}

		s := store.New(root)
		got, err := s.List(t.Context())
		if err == nil {
			t.Fatalf("List() = (%+v, nil), want error", got)
		}
	})
}
