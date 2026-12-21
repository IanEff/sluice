package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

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
// [Store.Save], or a name that is not a plain file name or that ends in
// [orchestrator.LiveTranscriptSuffix], wraps [orchestrator.ErrInvalidTask].
// Nothing deletes a saved transcript: a dropped run keeps its files, which are
// the record of what happened, and [Store.Archive] moves them aside before the
// ID is used again. Only live transcripts are removed, by
// [Store.RemoveLiveTranscript].
func (s *Store) SaveTranscript(ctx context.Context, id, name string, data []byte) error {
	if err := checkTranscript(ctx, id, name, false); err != nil {
		return err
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

// OpenLiveTranscript creates <root>/<id>/transcripts/<name> empty with mode
// 0600, replacing any file of that name, and returns it open for writing. It
// does not buffer, so each Write is in the file once it returns and survives
// sluice being killed; nothing syncs it to disk, so a power loss can drop the
// newest writes. name must end in [orchestrator.LiveTranscriptSuffix] and
// otherwise pass the checks of [Store.SaveTranscript]; a name or id that does
// not wraps [orchestrator.ErrInvalidTask].
func (s *Store) OpenLiveTranscript(ctx context.Context, id, name string) (io.WriteCloser, error) {
	if err := checkTranscript(ctx, id, name, true); err != nil {
		return nil, err
	}
	dir := s.TranscriptDir(id)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	//nolint:gosec // G304: name passed transcriptName and the run id validateID, so path stays in the run's transcript directory
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	// O_CREATE's mode does not apply to a file that already existed.
	if err := f.Chmod(0o600); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// RemoveLiveTranscript deletes the live transcript <root>/<id>/transcripts/<name>;
// a missing file is not an error. It refuses, wrapping
// [orchestrator.ErrInvalidTask], a name that does not end in
// [orchestrator.LiveTranscriptSuffix], so it never deletes a saved transcript.
func (s *Store) RemoveLiveTranscript(ctx context.Context, id, name string) error {
	if err := checkTranscript(ctx, id, name, true); err != nil {
		return err
	}
	return removeLogged(filepath.Join(s.TranscriptDir(id), name))
}

// LiveTranscripts lists the names of run id's live transcripts, sorted: the
// output of a turn still running, or of one whose sluice died before the turn
// ended. A run with no transcript directory has none.
func (s *Store) LiveTranscripts(id string) ([]string, error) {
	if err := validateID(id); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.TranscriptDir(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), orchestrator.LiveTranscriptSuffix) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

// checkTranscript refuses a canceled ctx, an invalid run id, and a name that
// is not a plain file name or whose [orchestrator.LiveTranscriptSuffix] is not
// as live says.
func checkTranscript(ctx context.Context, id, name string, live bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateID(id); err != nil {
		return err
	}
	if !transcriptName.MatchString(name) {
		return fmt.Errorf("transcript name %q is not a plain file name: %w", name, orchestrator.ErrInvalidTask)
	}
	if strings.HasSuffix(name, orchestrator.LiveTranscriptSuffix) != live {
		return fmt.Errorf("transcript name %q: only a live transcript ends in %q: %w", name, orchestrator.LiveTranscriptSuffix, orchestrator.ErrInvalidTask)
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
