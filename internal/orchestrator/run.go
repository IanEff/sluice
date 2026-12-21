package orchestrator

import "time"

// RunStatus names the current lifecycle state of a [Run].
type RunStatus string

const (
	StatusQueued     RunStatus = "queued"
	StatusBaselining RunStatus = "baselining"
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
	HaltCode  HaltKind = "code"  // maps to CLI exit 1 (attempts used up, mask violation, empty diff)
	HaltInfra HaltKind = "infra" // maps to CLI exit 2 (CLI binary error, reviewer timeout, malformed reviewer JSON)
)

// HaltCategory says what kind of failure stopped a run in [StatusHalted], so
// an operator can tell whether to change the code, fix the environment, or
// decide about spending more attempts.
type HaltCategory string

const (
	HaltWorkspace    HaltCategory = "workspace"           // a git or worktree operation failed
	HaltPrerequisite HaltCategory = "prerequisite"        // no process was started: a missing login, executable or sandbox, or invalid config
	HaltSetup        HaltCategory = "setup"               // no process was started: sluice could not prepare its environment
	HaltRefused      HaltCategory = "edit_refused"        // the writer changed nothing and its CLI refused at least one of its edits
	HaltNotStarted   HaltCategory = "not_started"         // a process was attempted but the command itself never ran
	HaltAgentFailed  HaltCategory = "agent_failed"        // an agent CLI ran and exited non-zero or was killed
	HaltBadVerdict   HaltCategory = "invalid_verdict"     // the reviewer's output was not a usable verdict
	HaltInconclusive HaltCategory = "inconclusive_review" // the reviewer declared [AccessInsufficient], so the code was not judged
	HaltScope        HaltCategory = "scope"               // a turn changed paths outside its FileMask
	HaltNoChange     HaltCategory = "no_change"           // a writer turn left the checkpoint unchanged
	HaltBaselineRed  HaltCategory = "baseline_red"        // the checks already fail on the unmodified base and the task did not allow that
	HaltBaselineNone HaltCategory = "baseline_none"       // the checks could not run on the unmodified base, so nothing was learned
	HaltBudget       HaltCategory = "budget"              // [Config.MaxAttempts] was used up
	HaltCanceled     HaltCategory = "canceled"            // the operator interrupted sluice (Ctrl-C, SIGTERM, SIGHUP) while the stage ran
	HaltInterrupted  HaltCategory = "interrupted"         // sluice died mid-stage (killed or crashed) and nothing recorded how far it got; set on resume
)

// ExecOutcome is how a process sluice started for a turn or check ended.
type ExecOutcome string

const (
	ExecSetupFailed ExecOutcome = "setup_failed"      // the execution environment failed before the command ran
	ExecStartFailed ExecOutcome = "start_failed"      // the environment was ready but the command could not start in it
	ExecExited      ExecOutcome = "exited"            // the command ran to its own end, including death by a signal
	ExecDeadline    ExecOutcome = "deadline_exceeded" // the deadline passed and the process group was killed
	ExecCanceled    ExecOutcome = "canceled"          // the operator canceled and the process group was killed
)

// Execution records what happened to one process sluice started. It never
// holds the process's output or environment.
type Execution struct {
	Mode    string `json:"mode"`              // "confined" or "unconfined"
	Backend string `json:"backend,omitempty"` // sandbox wrapper of a confined run: "sandbox-exec" or "bwrap"
	// Started is true only when the command itself began running, as opposed
	// to a sandbox wrapper or other setup that failed first.
	Started  bool        `json:"started"`
	Outcome  ExecOutcome `json:"outcome"`
	ExitCode *int        `json:"exit_code,omitempty"` // set only when Outcome is [ExecExited]
	// DurationMS covers setup as well as the command, in milliseconds.
	DurationMS int64 `json:"duration_ms"`
	// Reason is sluice's explanation for a signal death or any Outcome other
	// than [ExecExited].
	Reason string `json:"reason,omitempty"`
}

// TurnRecord records one writer or reviewer turn the engine asked for.
type TurnRecord struct {
	Vendor string `json:"vendor"`
	Model  string `json:"model"`
	// Execution is nil when the adapter refused before starting a process,
	// for example for a missing login.
	Execution *Execution `json:"execution,omitempty"`
	// Transcript names the files kept for this turn in the run's transcript
	// store: the prompt sent and the turn's stdout and stderr, when it
	// produced any. Empty when no [TranscriptStore] was configured.
	Transcript []string `json:"transcript,omitempty"`
}

// CommandResult records the exit status and timing of one verify command.
type CommandResult struct {
	Argv       []string `json:"argv"`
	ExitCode   int      `json:"exit_code"` // -1 when the command did not run to its own end
	DurationMS int64    `json:"duration_ms"`
	TimedOut   bool     `json:"timed_out,omitempty"`
	// Execution is nil only in records written before schema 2.
	Execution *Execution `json:"execution,omitempty"`
	// Transcript names the file holding the command's combined stdout and
	// stderr in the run's transcript store; empty when none was kept.
	Transcript string `json:"transcript,omitempty"`
	// Output is the command's combined stdout and stderr as captured. The
	// engine moves it into the transcript store and it is never persisted in
	// run.json.
	Output string `json:"-"`
}

// VerifyResult records the deterministic verification floor outcome for one attempt.
type VerifyResult struct {
	// SHA is the commit the commands ran on. Empty in records written before
	// it was kept.
	SHA        string          `json:"sha,omitempty"`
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
	// SHA is the commit the reviewer was told to review (the attempt's
	// checkpoint). Empty in records written before it was kept.
	SHA        string           `json:"sha,omitempty"`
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
	Number int `json:"number"`
	// StartSHA is the checkpoint the writer started from: the base on the
	// first attempt, the previous attempt's commit after that. Empty in
	// records written before it was kept.
	StartSHA       string   `json:"start_sha,omitempty"`
	CommitSHA      string   `json:"commit_sha,omitempty"`
	ChangedFiles   []string `json:"changed_files,omitempty"`
	MaskViolations []string `json:"mask_violations,omitempty"`
	// WriterTimedOut is true when the writer started and was killed at
	// [Config.TurnTimeoutSec]. Its partial edits were discarded and the
	// attempt has no checkpoint.
	WriterTimedOut bool          `json:"writer_timed_out,omitempty"`
	Writer         *TurnRecord   `json:"writer,omitempty"`
	Verify         *VerifyResult `json:"verify,omitempty"`
	Reviewer       *TurnRecord   `json:"reviewer,omitempty"`
	Review         *ReviewResult `json:"review,omitempty"`
}

// PriorHalt is what a run recorded when it stopped, kept after a resume moved
// it on.
type PriorHalt struct {
	Stage    RunStatus    `json:"stage"`
	Category HaltCategory `json:"category,omitempty"`
	Reason   string       `json:"reason"`
	// Attempt is the current attempt as it stood at the halt; nil when the run
	// had not started one. A resumed stage may replace the live record.
	Attempt *AttemptRecord `json:"attempt,omitempty"`
}

// PreflightRecord records what the pre-run check found for one role.
type PreflightRecord struct {
	Role    TurnRole `json:"role"`
	Vendor  string   `json:"vendor"`
	Model   string   `json:"model"`
	Binary  string   `json:"binary,omitempty"`
	Version string   `json:"version,omitempty"`
}

// BaselineRecord is the verify floor run on the unmodified base, kept apart
// from every attempt. A green or allowed-red baseline is a comparison point
// for later failures, not proof that the writer caused them.
type BaselineRecord struct {
	// SHA is the commit the floor ran on.
	SHA    string       `json:"sha"`
	Verify VerifyResult `json:"verify"`
}

// CurrentSchemaVersion is the [Run.SchemaVersion] every newly written run.json
// carries. Readers dispatch on it, so a change to the persisted shape that an
// older reader would misread or reject must raise it.
const CurrentSchemaVersion = 2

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
	HaltCategory  HaltCategory    `json:"halt_category,omitempty"`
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
	// PriorHalts holds one entry per resume, oldest first.
	PriorHalts []PriorHalt `json:"prior_halts,omitempty"`
	// Preflight holds what the pre-run check found for the writer and the
	// reviewer. Empty for runs begun before the check existed.
	Preflight []PreflightRecord `json:"preflight,omitempty"`
	// Baseline is the floor on the unmodified base; nil until the run has
	// been through [StatusBaselining] and for older runs.
	Baseline *BaselineRecord `json:"baseline,omitempty"`
}
