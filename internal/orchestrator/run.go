package orchestrator

import "time"

// RunStatus names the current lifecycle state of a [Run].
type RunStatus string

const (
	StatusQueued     RunStatus = "queued"
	StatusWriting    RunStatus = "writing"
	StatusVerifying  RunStatus = "verifying"
	StatusReviewing  RunStatus = "reviewing"
	StatusNeedsHuman RunStatus = "needs_human"
	StatusHalted     RunStatus = "halted"
	StatusLanded     RunStatus = "landed"
	StatusDropped    RunStatus = "dropped"
)

// IsTerminalForRun reports whether s stops an Engine run loop.
func (s RunStatus) IsTerminalForRun() bool {
	return s == StatusNeedsHuman || s == StatusHalted || s == StatusLanded || s == StatusDropped
}

// HaltKind classifies why a run stopped in [StatusHalted] so the CLI can map
// code or policy vetoes to exit 1 and infrastructure failures to exit 2.
type HaltKind string

const (
	HaltCode  HaltKind = "code"  // maps to CLI exit 1 (verify/review exhausted, mask violation, empty diff)
	HaltInfra HaltKind = "infra" // maps to CLI exit 2 (CLI binary error, timeout, malformed reviewer JSON)
)

// CommandResult records the exit status and timing of one verify command.
type CommandResult struct {
	Argv       []string `json:"argv"`
	ExitCode   int      `json:"exit_code"`
	DurationMS int64    `json:"duration_ms"`
	TimedOut   bool     `json:"timed_out,omitempty"`
}

// VerifyResult records the deterministic verification floor outcome for one attempt.
type VerifyResult struct {
	Green      bool            `json:"green"`
	Commands   []CommandResult `json:"commands"`
	OutputTail string          `json:"output_tail,omitempty"`
	// NotChecked names verification layers that did not run, such as the
	// kernel sandbox. The engine copies them into [Run.NotChecked].
	NotChecked []string `json:"-"`
}

// DropReason names why a reviewer finding failed worktree citation verification.
type DropReason string

const (
	DropMissingFile   DropReason = "missing_file"
	DropLineOOB       DropReason = "line_oob"
	DropQuoteMismatch DropReason = "quote_mismatch"
)

// DroppedFinding pairs an unverified reviewer finding with the reason it was discarded.
type DroppedFinding struct {
	Finding Finding    `json:"finding"`
	Reason  DropReason `json:"reason"`
}

// ReviewResult records the citation-checked outcome of one cross-vendor review turn.
type ReviewResult struct {
	Vendor     string           `json:"vendor"`
	Model      string           `json:"model"`
	Decision   VerdictDecision  `json:"decision"`
	Kept       []Finding        `json:"kept,omitempty"`
	Dropped    []DroppedFinding `json:"dropped,omitempty"`
	DurationMS int64            `json:"duration_ms"`
}

// AttemptRecord captures the checkpoint and verification outcomes of one
// write-verify-review cycle inside a [Run].
type AttemptRecord struct {
	Number         int      `json:"number"`
	CommitSHA      string   `json:"commit_sha,omitempty"`
	ChangedFiles   []string `json:"changed_files,omitempty"`
	MaskViolations []string `json:"mask_violations,omitempty"`
	// WriterTimedOut is true when the writer started and was killed at
	// [Config.TurnTimeoutSec]. Its partial edits were discarded and the
	// attempt has no checkpoint.
	WriterTimedOut bool          `json:"writer_timed_out,omitempty"`
	Verify         *VerifyResult `json:"verify,omitempty"`
	Review         *ReviewResult `json:"review,omitempty"`
}

// CurrentSchemaVersion is the [Run.SchemaVersion] every newly written run.json
// carries. Readers dispatch on it, so a change to the persisted shape that an
// older reader would misread or reject must raise it.
const CurrentSchemaVersion = 1

// Run is the canonical persisted state of one orchestrated task, written
// atomically to run.json after every state transition.
type Run struct {
	// SchemaVersion names the persisted shape of this record; new runs get
	// [CurrentSchemaVersion].
	SchemaVersion int             `json:"schema_version"`
	ID            string          `json:"id"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	Status        RunStatus       `json:"status"`
	LastStage     RunStatus       `json:"last_stage,omitempty"` // stage active when StatusHalted occurred (for Resume)
	HaltKind      HaltKind        `json:"halt_kind,omitempty"`
	HaltReason    string          `json:"halt_reason,omitempty"`
	Config        Config          `json:"config"`
	Task          Task            `json:"task"`
	Branch        string          `json:"branch"`
	WorktreeDir   string          `json:"worktree_dir"`
	BaseSHA       string          `json:"base_sha"`
	HeadSHA       string          `json:"head_sha"`
	Attempt       int             `json:"attempt"`
	Attempts      []AttemptRecord `json:"attempts"`
	NotChecked    []string        `json:"not_checked"` // initialized to []string{} so JSON encodes [] rather than null
}
