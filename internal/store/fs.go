package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ianeff/sluice/internal/orchestrator"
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
		return fmt.Errorf("run id required: %w", orchestrator.ErrInvalidTask)
	}
	if err := validateID(r.ID); err != nil {
		return err
	}

	dir := filepath.Join(s.rootDir, r.ID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}

	// Create and hot swap the temporary file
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
	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("close temp run file: %w", err)
	}

	target := filepath.Join(dir, "run.json")
	if err := os.Rename(tempName, target); err != nil {
		return fmt.Errorf("commit run file %q: %w", r.ID, err)
	}
	committed = true

	return nil
}

func (s *Store) Load(ctx context.Context, id string) (orchestrator.Run, error) {
	if ctx.Err() != nil {
		return orchestrator.Run{}, ctx.Err()
	}
	if err := validateID(id); err != nil {
		return orchestrator.Run{}, err
	}

	//nolint:gosec // G304: rootDir sits under the git common dir and validateID rejects separators and dot segments in id
	f, err := os.Open(filepath.Join(s.rootDir, id, "run.json"))
	if err != nil {
		return orchestrator.Run{}, fmt.Errorf("open run file %q: %w", id, err)
	}
	defer func() {
		err := f.Close()
		if err != nil {
			slog.Warn("close run file", "id", id, "err", err)
		}
	}()

	var r orchestrator.Run
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return orchestrator.Run{}, fmt.Errorf("decode run %q: %w", id, err)
	}

	return r, nil
}

func (s *Store) List(ctx context.Context) ([]orchestrator.Run, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	entries, err := os.ReadDir(s.rootDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var runs []orchestrator.Run
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		r, err := s.Load(ctx, entry.Name())
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("read runs dir: %w", err)
		}
		runs = append(runs, r)

	}

	slices.SortFunc(runs, func(a, b orchestrator.Run) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return runs, nil
}

func validateID(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return fmt.Errorf("run id %q: %w", id, orchestrator.ErrInvalidTask)
	}
	return nil
}
