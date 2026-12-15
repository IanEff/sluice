package orchestrator

import (
	"context"
	"io/fs"
	"time"
)

type TurnRole string

const (
	RoleWriter   TurnRole = "writer"
	RoleReviewer TurnRole = "reviewer"
)

type TurnSpec struct {
	Role                 TurnRole
	Pin                  AgentPin
	WorktreeDir          string
	Attempt              int
	Prompt               string
	Mask                 FileMask
	Timeout              time.Duration
	RequireKernelSandbox bool
}

type TurnOutput struct {
	Stdout     string
	Stderr     string
	ExitCode   int
	DurationMS int64
	NotChecked []string
}

type RunStore interface {
	Save(ctx context.Context, r Run) error
	Load(ctx context.Context, id string) (Run, error)
	List(ctx context.Context) ([]Run, error)
}

type Workspace interface {
	Provision(ctx context.Context, id, baseBranch string) (worktreeDir, branch, baseSHA string, err error)
	OpenDirFS(worktreeDir string) (fs.FS, error)
	ResetTo(ctx context.Context, worktreeDir, sha string) error
	FinalizeTurn(ctx context.Context, worktreeDir string, mask FileMask, commitMsg string) (newSHA string, changed, violations []string, err error)
	VerifyFindings(ctx context.Context, worktreeDir string, raw []Finding) (kept []Finding, dropped []DroppedFinding, err error)
	Remove(ctx context.Context, worktreeDir string, deleteBranch bool, branch string) error
}

type Verifier interface {
	RunFloor(ctx context.Context, worktreeDir string, cmds [][]string, timeout time.Duration) (VerifyResult, error)
}

type VendorCLI interface {
	Invoke(ctx context.Context, spec TurnSpec) (TurnOutput, error)
}
