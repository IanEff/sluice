package store

import (
	"bytes"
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

// ErrUnsupportedSchema reports a run.json whose schema_version this build
// cannot read, either because a newer sluice wrote it or because the field is
// missing.
var ErrUnsupportedSchema = errors.New("unsupported run record schema")

// ErrContradictoryRecord reports a run.json whose fields disagree about a
// setting, such as a pre-allow_unsandboxed record that both requires the
// kernel sandbox and allows running without it.
var ErrContradictoryRecord = errors.New("contradictory run record")

// Store persists one run.json per [orchestrator.Run] under <root>/<id>/,
// satisfying [orchestrator.RunStore]. Every save replaces the file atomically,
// and every load decodes strictly: an unknown field, an unsupported
// schema_version, or a contradictory record is an error, never a guess.
//
// Schema-1 records written before allow_unsandboxed existed may carry
// require_kernel_sandbox. Whatever its value, the loaded run requires the
// kernel sandbox unless the record also sets allow_unsandboxed, and true
// alongside allow_unsandboxed fails with [ErrContradictoryRecord]. Saving
// writes only the current shape, so the legacy field disappears on the next
// save.
type Store struct {
	rootDir string
}

// New returns a [Store] rooted at root, which is created on first save.
func New(root string) *Store {
	return &Store{rootDir: root}
}

// Save atomically replaces <root>/<r.ID>/run.json with r, written in the
// [orchestrator.CurrentSchemaVersion] shape whatever version r was loaded
// from. A failure leaves the previous file intact and no temporary file
// behind. An ID that is empty or
// contains a path separator or dot segment wraps [orchestrator.ErrInvalidTask].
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
	r.SchemaVersion = orchestrator.CurrentSchemaVersion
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

// Load reads the run with the given id. A missing record wraps
// [fs.ErrNotExist]; every other failure names the run.json path and wraps
// [ErrUnsupportedSchema], [ErrContradictoryRecord], or the decoding error.
func (s *Store) Load(ctx context.Context, id string) (orchestrator.Run, error) {
	if ctx.Err() != nil {
		return orchestrator.Run{}, ctx.Err()
	}
	if err := validateID(id); err != nil {
		return orchestrator.Run{}, err
	}

	path := filepath.Join(s.rootDir, id, "run.json")
	//nolint:gosec // G304: rootDir sits under the git common dir and validateID rejects separators and dot segments in id
	data, err := os.ReadFile(path)
	if err != nil {
		return orchestrator.Run{}, fmt.Errorf("read run record %s: %w", path, err)
	}
	r, err := decodeRun(data)
	if err != nil {
		return orchestrator.Run{}, fmt.Errorf("read run record %s: %w", path, err)
	}
	return r, nil
}

// decodeRun dispatches on schema_version to the decoder for that persisted
// shape. Supporting a new version means adding its case here.
func decodeRun(data []byte) (orchestrator.Run, error) {
	var head struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return orchestrator.Run{}, fmt.Errorf("decode: %w", err)
	}
	switch head.SchemaVersion {
	case 1:
		return decodeV1(data)
	case 2:
		return decodeV2(data)
	default:
		return orchestrator.Run{}, fmt.Errorf("schema_version %d, this build reads %d: %w",
			head.SchemaVersion, orchestrator.CurrentSchemaVersion, ErrUnsupportedSchema)
	}
}

// runV1 is the schema-1 persisted shape: the current [orchestrator.Run] plus
// the require_kernel_sandbox field that records written before
// allow_unsandboxed carried. Its Config shadows the embedded Run.Config.
// Because it embeds the current Run, it also accepts the evidence fields
// schema 2 added; no schema-1 writer produced them.
type runV1 struct {
	orchestrator.Run
	Config configV1 `json:"config"`
}

type configV1 struct {
	orchestrator.Config
	// RequireKernelSandbox is nil when the record omits the field, which a
	// pre-allow_unsandboxed sluice did whenever it was false.
	RequireKernelSandbox *bool `json:"require_kernel_sandbox"`
}

// decodeV2 reads the schema-2 shape, which is the current [orchestrator.Run]
// with no legacy fields.
func decodeV2(data []byte) (orchestrator.Run, error) {
	var r orchestrator.Run
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return orchestrator.Run{}, fmt.Errorf("decode schema 2: %w", err)
	}
	return r, nil
}

func decodeV1(data []byte) (orchestrator.Run, error) {
	var v runV1
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return orchestrator.Run{}, fmt.Errorf("decode schema 1: %w", err)
	}
	if legacy := v.Config.RequireKernelSandbox; legacy != nil && *legacy && v.Config.AllowUnsandboxed {
		return orchestrator.Run{}, fmt.Errorf("config sets both require_kernel_sandbox and allow_unsandboxed: %w", ErrContradictoryRecord)
	}
	r := v.Run
	r.Config = v.Config.Config
	return r, nil
}

// List loads every run under the root, sorted by CreatedAt then ID. Directories
// without a run.json are skipped. Any unreadable record fails the whole call,
// naming its path — callers count runs for admission, and a count that skips
// a record could admit past capacity.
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
			return nil, fmt.Errorf("list runs: %w", err)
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
