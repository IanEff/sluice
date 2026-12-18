package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
)

var _ orchestrator.TranscriptStore = (*store.Store)(nil)

func TestStoreSaveTranscript_Success(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	st := store.New(root)
	if err := st.SaveTranscript(t.Context(), "run-1", "attempt-01-writer.out", []byte("first")); err != nil {
		t.Fatalf("SaveTranscript() unexpected err: %v", err)
	}
	if err := st.SaveTranscript(t.Context(), "run-1", "attempt-01-writer.out", []byte("second")); err != nil {
		t.Fatalf("SaveTranscript() again unexpected err: %v", err)
	}

	path := filepath.Join(st.TranscriptDir("run-1"), "attempt-01-writer.out")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second" {
		t.Errorf("file = %q, want the later write to replace the earlier", got)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v (err %v), want 0600", info.Mode().Perm(), err)
	}
	if entries, _ := os.ReadDir(st.TranscriptDir("run-1")); len(entries) != 1 {
		t.Errorf("directory holds %d entries, want only the transcript", len(entries))
	}
}

func TestStoreSaveTranscript_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct{ id, name string }{
		"SaveTranscript when the name has a path separator is refused":     {"run-1", "../run.json"},
		"SaveTranscript when the name is empty is refused":                 {"run-1", ""},
		"SaveTranscript when the name starts with a dot is refused":        {"run-1", ".hidden"},
		"SaveTranscript when the run id escapes the store root is refused": {"../x", "a.out"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := store.New(t.TempDir()).SaveTranscript(t.Context(), tc.id, tc.name, []byte("x"))
			if !errors.Is(err, orchestrator.ErrInvalidTask) {
				t.Errorf("SaveTranscript() err = %v, want ErrInvalidTask", err)
			}
		})
	}
}
