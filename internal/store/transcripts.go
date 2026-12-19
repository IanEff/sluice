package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// transcriptName limits transcript files to plain names, so a name can never
// reach outside a run's transcript directory.
var transcriptName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// TranscriptDir returns the directory holding run id's transcripts,
// <root>/<id>/transcripts. The directory exists only once something was saved.
func (s *Store) TranscriptDir(id string) string {
	return filepath.Join(s.rootDir, id, "transcripts")
}

// SaveTranscript atomically writes data to <root>/<id>/transcripts/<name>
// with mode 0600, replacing any earlier file of that name. It satisfies
// [orchestrator.TranscriptStore]. A run id that fails the same check as
// [Store.Save], or a name that is not a plain file name, wraps
// [orchestrator.ErrInvalidTask]. Nothing deletes a transcript: a dropped run
// keeps its files, which are the record of what happened, and
// [Store.Archive] moves them aside before the ID is used again.
func (s *Store) SaveTranscript(ctx context.Context, id, name string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateID(id); err != nil {
		return err
	}
	if !transcriptName.MatchString(name) {
		return fmt.Errorf("transcript name %q is not a plain file name: %w", name, orchestrator.ErrInvalidTask)
	}
	dir := s.TranscriptDir(id)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".transcript-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Chmod(0o600)
	if err := errors.Join(werr, cerr, tmp.Close()); err != nil {
		return errors.Join(err, removeLogged(tmpName))
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		return errors.Join(err, removeLogged(tmpName))
	}
	return nil
}

// removeLogged removes a leftover temporary file and returns any failure.
func removeLogged(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
