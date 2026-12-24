package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
)

func TestStoreLiveTranscript_Success(t *testing.T) {
	t.Parallel()

	t.Run("OpenLiveTranscript when written to puts each write in the file before it is closed", func(t *testing.T) {
		t.Parallel()
		st := store.New(t.TempDir())
		path := filepath.Join(st.TranscriptDir("run-1"), "attempt-01-writer.out.live")
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("left by an earlier sluice"), 0o600); err != nil {
			t.Fatal(err)
		}

		w, err := st.OpenLiveTranscript(t.Context(), "run-1", "attempt-01-writer.out.live")
		if err != nil {
			t.Fatalf("OpenLiveTranscript() unexpected err: %v", err)
		}
		defer func() {
			if err := w.Close(); err != nil {
				t.Error(err)
			}
		}()
		for _, chunk := range []string{"first ", "second"} {
			if _, err := w.Write([]byte(chunk)); err != nil {
				t.Fatal(err)
			}
		}

		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "first second" {
			t.Errorf("file while open = %q, want %q", got, "first second")
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("mode = %v (err %v), want 0600", info.Mode().Perm(), err)
		}
	})

	t.Run("RemoveLiveTranscript when the file exists deletes it and keeps the saved transcripts", func(t *testing.T) {
		t.Parallel()
		st := store.New(t.TempDir())
		if err := st.SaveTranscript(t.Context(), "run-1", "attempt-01-writer.out", []byte("final")); err != nil {
			t.Fatal(err)
		}
		w, err := st.OpenLiveTranscript(t.Context(), "run-1", "attempt-01-writer.out.live")
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}

		if err := st.RemoveLiveTranscript(t.Context(), "run-1", "attempt-01-writer.out.live"); err != nil {
			t.Fatalf("RemoveLiveTranscript() unexpected err: %v", err)
		}
		entries, err := os.ReadDir(st.TranscriptDir("run-1"))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if diff := cmp.Diff([]string{"attempt-01-writer.out"}, names); diff != "" {
			t.Errorf("transcripts mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("RemoveLiveTranscript when the file does not exist succeeds", func(t *testing.T) {
		t.Parallel()
		if err := store.New(t.TempDir()).RemoveLiveTranscript(t.Context(), "run-1", "attempt-01-writer.out.live"); err != nil {
			t.Errorf("RemoveLiveTranscript() unexpected err: %v", err)
		}
	})

	t.Run("LiveTranscripts when live and saved transcripts exist lists only the live ones, sorted", func(t *testing.T) {
		t.Parallel()
		st := store.New(t.TempDir())
		if err := st.SaveTranscript(t.Context(), "run-1", "attempt-01-writer.out", []byte("final")); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"attempt-01-writer.out.live", "attempt-01-writer.err.live"} {
			w, err := st.OpenLiveTranscript(t.Context(), "run-1", name)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
		}

		got, err := st.LiveTranscripts("run-1")
		if err != nil {
			t.Fatalf("LiveTranscripts() unexpected err: %v", err)
		}
		if diff := cmp.Diff([]string{"attempt-01-writer.err.live", "attempt-01-writer.out.live"}, got); diff != "" {
			t.Errorf("LiveTranscripts() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("LiveTranscripts when the run has no transcript directory returns none", func(t *testing.T) {
		t.Parallel()
		got, err := store.New(t.TempDir()).LiveTranscripts("run-1")
		if err != nil || len(got) != 0 {
			t.Errorf("LiveTranscripts() = %q, %v; want none and no error", got, err)
		}
	})
}

func TestStoreLiveTranscript_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		call func(t *testing.T, st *store.Store) error
	}{
		"OpenLiveTranscript when the name lacks the live suffix is refused": {
			call: func(t *testing.T, st *store.Store) error {
				_, err := st.OpenLiveTranscript(t.Context(), "run-1", "attempt-01-writer.out")
				return err
			},
		},
		"OpenLiveTranscript when the name has a path separator is refused": {
			call: func(t *testing.T, st *store.Store) error {
				_, err := st.OpenLiveTranscript(t.Context(), "run-1", "../run.json.live")
				return err
			},
		},
		"OpenLiveTranscript when the run id escapes the store root is refused": {
			call: func(t *testing.T, st *store.Store) error {
				_, err := st.OpenLiveTranscript(t.Context(), "../x", "a.out.live")
				return err
			},
		},
		"RemoveLiveTranscript when the name is a saved transcript is refused": {
			call: func(t *testing.T, st *store.Store) error {
				return st.RemoveLiveTranscript(t.Context(), "run-1", "attempt-01-writer.out")
			},
		},
		"SaveTranscript when the name has the live suffix is refused": {
			call: func(t *testing.T, st *store.Store) error {
				return st.SaveTranscript(t.Context(), "run-1", "attempt-01-writer.out.live", []byte("x"))
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := tc.call(t, store.New(t.TempDir())); !errors.Is(err, orchestrator.ErrInvalidTask) {
				t.Errorf("err = %v, want ErrInvalidTask", err)
			}
		})
	}
}
