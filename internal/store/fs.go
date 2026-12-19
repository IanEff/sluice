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
	"time"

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

// Archive moves run id's run.json and transcripts into
// <root>/<id>/previous/<created>/, where <created> is the run's CreatedAt in
// UTC, leaving the run's lock in place. It satisfies [orchestrator.RunStore].
// run.json moves last, so a call interrupted partway finishes into the same
// directory when repeated. It fails as [Store.Load] does when the record is
// missing or unreadable.
func (s *Store) Archive(ctx context.Context, id string) error {
	r, err := s.Load(ctx, id)
	if err != nil {
		return err
	}
	dir := filepath.Join(s.rootDir, id)
	dest := filepath.Join(dir, "previous", r.CreatedAt.UTC().Format("20060102T150405.000000000Z"))
	if err := os.MkdirAll(dest, 0o750); err != nil {
		return err
	}
	err = os.Rename(s.TranscriptDir(id), filepath.Join(dest, "transcripts"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("archive transcripts of run %q: %w", id, err)
	}
	if err := os.Rename(filepath.Join(dir, "run.json"), filepath.Join(dest, "run.json")); err != nil {
		return fmt.Errorf("archive record of run %q: %w", id, err)
	}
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

// runV1 is the frozen schema-1 persisted shape. It lists every field a
// schema-1 writer produced and nothing else, so a schema-1 record carrying a
// field schema 2 added (halt_category, prior_halts, a turn record, a command's
// execution) fails to decode instead of loading silently. It does not embed
// [orchestrator.Run], so later changes to that type cannot widen schema 1.
type runV1 struct {
	SchemaVersion int                    `json:"schema_version"`
	ID            string                 `json:"id"`
	CreatedAt     time.Time              `json:"created_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
	Status        orchestrator.RunStatus `json:"status"`
	LastStage     orchestrator.RunStatus `json:"last_stage,omitempty"`
	HaltKind      orchestrator.HaltKind  `json:"halt_kind,omitempty"`
	HaltReason    string                 `json:"halt_reason,omitempty"`
	Config        configV1               `json:"config"`
	Task          orchestrator.Task      `json:"task"`
	Branch        string                 `json:"branch"`
	WorktreeDir   string                 `json:"worktree_dir"`
	BaseSHA       string                 `json:"base_sha"`
	HeadSHA       string                 `json:"head_sha"`
	Attempt       int                    `json:"attempt"`
	Attempts      []attemptV1            `json:"attempts"`
	NotChecked    []string               `json:"not_checked"`
}

type configV1 struct {
	orchestrator.Config
	// RequireKernelSandbox is nil when the record omits the field, which a
	// pre-allow_unsandboxed sluice did whenever it was false.
	RequireKernelSandbox *bool `json:"require_kernel_sandbox"`
}

type attemptV1 struct {
	Number         int                        `json:"number"`
	CommitSHA      string                     `json:"commit_sha,omitempty"`
	ChangedFiles   []string                   `json:"changed_files,omitempty"`
	MaskViolations []string                   `json:"mask_violations,omitempty"`
	WriterTimedOut bool                       `json:"writer_timed_out,omitempty"`
	Verify         *verifyV1                  `json:"verify,omitempty"`
	Review         *orchestrator.ReviewResult `json:"review,omitempty"`
}

type verifyV1 struct {
	Green      bool        `json:"green"`
	Commands   []commandV1 `json:"commands"`
	OutputTail string      `json:"output_tail,omitempty"`
}

type commandV1 struct {
	Argv       []string `json:"argv"`
	ExitCode   int      `json:"exit_code"`
	DurationMS int64    `json:"duration_ms"`
	TimedOut   bool     `json:"timed_out,omitempty"`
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
	r := orchestrator.Run{
		SchemaVersion: v.SchemaVersion,
		ID:            v.ID,
		CreatedAt:     v.CreatedAt,
		UpdatedAt:     v.UpdatedAt,
		Status:        v.Status,
		LastStage:     v.LastStage,
		HaltKind:      v.HaltKind,
		HaltReason:    v.HaltReason,
		Config:        v.Config.Config,
		Task:          v.Task,
		Branch:        v.Branch,
		WorktreeDir:   v.WorktreeDir,
		BaseSHA:       v.BaseSHA,
		HeadSHA:       v.HeadSHA,
		Attempt:       v.Attempt,
		NotChecked:    v.NotChecked,
	}
	if v.Attempts != nil {
		r.Attempts = make([]orchestrator.AttemptRecord, 0, len(v.Attempts))
	}
	for _, a := range v.Attempts {
		rec := orchestrator.AttemptRecord{
			Number:         a.Number,
			CommitSHA:      a.CommitSHA,
			ChangedFiles:   a.ChangedFiles,
			MaskViolations: a.MaskViolations,
			WriterTimedOut: a.WriterTimedOut,
			Review:         a.Review,
		}
		if a.Verify != nil {
			vr := &orchestrator.VerifyResult{Green: a.Verify.Green, OutputTail: a.Verify.OutputTail}
			if a.Verify.Commands != nil {
				vr.Commands = make([]orchestrator.CommandResult, 0, len(a.Verify.Commands))
			}
			for _, c := range a.Verify.Commands {
				vr.Commands = append(vr.Commands, orchestrator.CommandResult{
					Argv: c.Argv, ExitCode: c.ExitCode, DurationMS: c.DurationMS, TimedOut: c.TimedOut,
				})
			}
			rec.Verify = vr
		}
		r.Attempts = append(r.Attempts, rec)
	}
	return r, nil
}

// List loads every run under the root, sorted by CreatedAt then ID. Directories
// without a run.json are skipped. Any unreadable record fails the whole call,
// naming its path — callers count runs for admission, and a count that skips
// a record could admit past capacity. Use [Store.ListReadable] for display.
func (s *Store) List(ctx context.Context) ([]orchestrator.Run, error) {
	runs, bad, err := s.ListReadable(ctx)
	if err != nil {
		return nil, err
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("list runs: %w", bad[0].Err)
	}
	return runs, nil
}

// UnreadableRun names a run directory whose run.json could not be loaded.
type UnreadableRun struct {
	// ID is the run directory name.
	ID string
	// Err is the [Store.Load] error, which names the run.json path.
	Err error
}

// ListReadable loads every readable run under the root, sorted like
// [Store.List], and reports each record that failed to load instead of
// failing the call. It is for display only: admission must use [Store.List],
// because a count that skips an unreadable record could admit past capacity.
// The error is non-nil only when the root itself cannot be read or ctx ends.
func (s *Store) ListReadable(ctx context.Context) ([]orchestrator.Run, []UnreadableRun, error) {
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}

	entries, err := os.ReadDir(s.rootDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}

	var runs []orchestrator.Run
	var bad []UnreadableRun
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		r, err := s.Load(ctx, entry.Name())
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			bad = append(bad, UnreadableRun{ID: entry.Name(), Err: err})
			continue
		}
		runs = append(runs, r)
	}

	slices.SortFunc(runs, func(a, b orchestrator.Run) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	return runs, bad, nil
}

func validateID(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return fmt.Errorf("run id %q: %w", id, orchestrator.ErrInvalidTask)
	}
	return nil
}
