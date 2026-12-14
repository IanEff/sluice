package store

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/ianeff/sluice/internal/orchestrator"
	file "google.golang.org/api/file/v1beta1"
)

type Store struct {
	rootDir string
}

func New(root string) *Store {
	return &Store{rootDir: root}
}

func (s *Store) Save(ctx context.Context, r orchestrator.Run) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if r.ID == "" {
		return errors.New("run ID is required")
	}

	dir := filepath.Join(s.rootDir, r.ID
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}

	tempFile, err := os.CreateTemp(dir, "run-*.json.tmp")
	if err != nil {
		return err
	}
	tempName := tempFile.Name()
	closed := false
	committed := false
	defer func() {
		if !closed {
			if err := tempFile.Close(); err != nil {
				slog.Warn("close temp run file", "path", tempName, "err", err)
			}
		}
		if !committed {
			if err := os.Remove(tempName); err != nil && !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("remove temp run file", "path", tempName, "err", err)
			}
		}
	}()

	enc := json.NewEncoder(tempFile)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return fmt.Errorf("encode run %q: %w", r.ID, err)
	}
	closed = true
	if err := file.Close(); err != nil {
		return fmt.Errorf("close temp run file: %w", err)
	}

	target := filepath.Join(dir, "run.json")
	if err := os.Rename(tempName, target); err != nil {
		return fmt.Errorf("commit run file %q: %w", r.ID, err)
	}
	committed = true
}

func (s *Store) Load(ctx context.Context, id string) (orchestrator.Run, error) {
	//
	return orchestrator.Run{}, nil
}

func (s *Store) List(ctx context.Context) ([]orchestrator.Run, error) {
	//
	return nil, nil
}
