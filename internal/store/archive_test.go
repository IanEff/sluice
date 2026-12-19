package store_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
)

func TestStoreArchive_Success(t *testing.T) {
	t.Parallel()

	t.Run("Archive when an earlier call moved only the transcripts finishes into the same directory", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		st := store.New(root)
		created := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
		if err := st.Save(t.Context(), orchestrator.Run{ID: "a", CreatedAt: created}); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(root, "a", "previous", "20260102T030405.000000006Z")
		moved := filepath.Join(dest, "transcripts", "attempt-01-writer.out")
		if err := os.MkdirAll(filepath.Dir(moved), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(moved, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := st.Archive(t.Context(), "a"); err != nil {
			t.Fatalf("Archive() unexpected err: %v", err)
		}
		for _, path := range []string{moved, filepath.Join(dest, "run.json")} {
			if _, err := os.Stat(path); err != nil {
				t.Errorf("archive incomplete: %v", err)
			}
		}
		if _, err := st.Load(t.Context(), "a"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Load() after Archive() err = %v, want fs.ErrNotExist", err)
		}
	})
}

func TestStoreArchive_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		id      string
		wantErr error
	}{
		"Archive when the run has no record returns ErrNotExist": {id: "missing", wantErr: fs.ErrNotExist},
		"Archive when the id escapes the store is refused":       {id: "../x", wantErr: orchestrator.ErrInvalidTask},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := store.New(t.TempDir()).Archive(t.Context(), tc.id); !errors.Is(err, tc.wantErr) {
				t.Errorf("Archive(%q) err = %v, want %v", tc.id, err, tc.wantErr)
			}
		})
	}
}
