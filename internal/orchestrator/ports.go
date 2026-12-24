package orchestrator

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"time"
)

// LiveTranscriptSuffix ends the name of a live transcript: the copy of one
// stream of a turn written while the turn runs, named after that stream's
// transcript. One still there after its turn holds the output of a turn
// whose sluice died before the turn ended, or whose transcript could not be
// saved, and sluice leaves it in place.
const LiveTranscriptSuffix = ".live"

// ErrTurnTimedOut is wrapped by a [VendorCLI] error when the turn started and
// was killed at [TurnSpec.Timeout]. The engine spends a repair attempt on a
// writer that times out; any other Invoke error halts the run as
// [HaltInfra].
var ErrTurnTimedOut = errors.New("agent turn timed out")

// ErrSetupFailed is wrapped by a [VendorCLI], [Verifier] or
// [PrerequisiteChecker] error when sluice could not prepare the environment —
// home directory, scratch tree, staged login or sandbox policy — so nothing
// was started. The engine halts such a run as [HaltSetup].
var ErrSetupFailed = errors.New("sluice setup failed")

type TurnRole string

const (
	RoleWriter   TurnRole = "writer"
	RoleReviewer TurnRole = "reviewer"
)

type TurnSpec struct {
	Role        TurnRole
	Pin         AgentPin
	WorktreeDir string
	Attempt     int
	Prompt      string
	Mask        FileMask
	Timeout     time.Duration
	// RequireKernelSandbox makes a live vendor turn fail before launch when
	// the host has no OS kernel sandbox, instead of running unconfined.
	RequireKernelSandbox bool
	// LiveStdout and LiveStderr, when non-nil, receive a copy of each stream
	// as the agent prints it, with the credentials known before the turn
	// blanked; a token the CLI refreshes during the turn is known only once
	// it ends, so only [TurnOutput] blanks it. Output that could be the start
	// of such a credential is held back until more output shows it is not, or
	// until the turn ends. Each copy stops after the same number of bytes the
	// adapter keeps of a stream in memory, with one marker line saying so. A
	// write error stops the copy to that writer and never fails the turn. The
	// adapter writes to them only during Invoke and never closes them; nil
	// means no copy.
	LiveStdout io.Writer
	LiveStderr io.Writer
}

type TurnOutput struct {
	Stdout     string
	Stderr     string
	ExitCode   int
	DurationMS int64
	NotChecked []string
	// Execution describes the process the adapter started. A [VendorCLI]
	// returns it alongside a non-nil error too, and leaves it nil only when
	// it refused before starting anything.
	Execution *Execution
	// Refused names each file edit the agent CLI reported refusing to make, as
	// tool and path; nil when it reported none or cannot report them.
	Refused []string
}

type RunStore interface {
	Save(ctx context.Context, r Run) error
	Load(ctx context.Context, id string) (Run, error)
	List(ctx context.Context) ([]Run, error)
	// Archive moves the record and transcripts of run id out of the way of a
	// new run with the same ID, keeping them. After it, Load and List no longer
	// report that run.
	Archive(ctx context.Context, id string) error
}

// BranchTip is what a run's checkout holds, as [Workspace.Tip] found it.
type BranchTip struct {
	// SHA is the commit checked out.
	SHA string
	// OnBranch is true when the checkout is on the run's branch, rather than
	// detached or on another one.
	OnBranch bool
	// Parents, Message and Changed describe the commit, and Clean the checkout.
	// All four are zero when SHA is the commit it was compared with.
	Parents []string
	Message string
	// Changed lists the paths that differ from the compared commit, both names
	// of a rename included.
	Changed []string
	// Clean is true when no file is modified, staged, untracked or ignored.
	Clean bool
}

type Workspace interface {
	// Tip reports what worktreeDir holds compared with commit since, without
	// changing it.
	Tip(ctx context.Context, worktreeDir, branch, since string) (BranchTip, error)
	Provision(ctx context.Context, id, baseBranch string) (worktreeDir, branch, baseSHA string, err error)
	OpenDirFS(worktreeDir string) (fs.FS, error)
	ResetTo(ctx context.Context, worktreeDir, sha string) error
	FinalizeTurn(ctx context.Context, worktreeDir string, mask FileMask, commitMsg string) (newSHA string, changed, violations []string, err error)
	VerifyFindings(ctx context.Context, worktreeDir string, raw []Finding) (kept []Finding, dropped []DroppedFinding, err error)
	Remove(ctx context.Context, worktreeDir string, deleteBranch bool, branch string) error
}

// VerifySpec is one run of the deterministic verify floor.
type VerifySpec struct {
	WorktreeDir string
	Commands    [][]string
	// Timeout bounds all Commands together.
	Timeout time.Duration
	// RequireKernelSandbox makes the floor fail before running anything when
	// the host has no OS kernel sandbox. The floor executes code the writer
	// produced, so it is confined like an agent turn.
	RequireKernelSandbox bool
	// Baseline marks a run of the floor on the unmodified base, before any
	// writer turn. It changes nothing about how the commands run.
	Baseline bool
}

// Verifier runs the deterministic verify floor over a worktree. When RunFloor
// fails after attempting a command, its result still lists every command
// attempted, the failing one last with its [Execution].
type Verifier interface {
	RunFloor(ctx context.Context, spec VerifySpec) (VerifyResult, error)
}

type VendorCLI interface {
	Invoke(ctx context.Context, spec TurnSpec) (TurnOutput, error)
}

// TranscriptStore keeps what a turn or check printed, and what a turn was
// told, next to its run record so an operator can read it after the fact.
// While a turn runs it also keeps live transcripts, which the engine removes
// once the turn has ended and its transcripts are saved.
type TranscriptStore interface {
	// SaveTranscript stores data under name for run runID, replacing any file
	// of that name. Names are plain file names without separators, and never
	// end in [LiveTranscriptSuffix].
	SaveTranscript(ctx context.Context, runID, name string, data []byte) error
	// OpenLiveTranscript creates the empty file name, which ends in
	// [LiveTranscriptSuffix], for run runID, replacing any file of that name,
	// and returns it open for writing. Each Write has reached the file when it
	// returns, so the file holds it even if sluice is then killed. The caller
	// closes it.
	OpenLiveTranscript(ctx context.Context, runID, name string) (io.WriteCloser, error)
	// RemoveLiveTranscript deletes the file name, which ends in
	// [LiveTranscriptSuffix], of run runID. A missing file is not an error.
	RemoveLiveTranscript(ctx context.Context, runID, name string) error
}

// PrerequisiteReport is what [PrerequisiteChecker.CheckPrerequisites] learned
// about one role's pinned agent without starting a paid turn.
type PrerequisiteReport struct {
	// Binary is the executable the role would run, as resolved on the host.
	Binary string
	// Version is the first line the executable printed for --version; empty
	// when it printed none.
	Version string
}

// PrerequisiteChecker verifies, before any paid turn, that a role's pinned
// agent could start: its executable exists and runs, its login is usable
// under the sandbox, and a required sandbox is available. It never sends the
// model a prompt, so it cannot tell whether the pinned model name is valid.
type PrerequisiteChecker interface {
	// CheckPrerequisites returns a non-nil error describing what is missing
	// in words an operator can act on.
	CheckPrerequisites(ctx context.Context, role TurnRole, pin AgentPin, requireSandbox bool) (PrerequisiteReport, error)
}
