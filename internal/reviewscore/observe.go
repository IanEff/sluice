package reviewscore

import (
	"context"
	"errors"
	"fmt"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// Observation is what one reviewer turn produced, ready to score.
type Observation struct {
	// Unavailable, when non-empty, says why no review happened: the
	// reviewer could not start, timed out, or exited non-zero.
	Unavailable string
	// ParseErr is set when the output was not a valid verdict.
	ParseErr error
	// Review is the parsed verdict; meaningful only when ParseErr is nil.
	Review orchestrator.RawReview
	// Kept holds the findings whose citations verified against the worktree.
	Kept []orchestrator.Finding
	// Dropped holds the findings whose citations did not verify.
	Dropped []orchestrator.DroppedFinding
}

// CitationChecker verifies reviewer findings against a worktree. The
// workspace package's Git type satisfies it.
type CitationChecker interface {
	VerifyFindings(ctx context.Context, worktreeDir string, raw []orchestrator.Finding) (kept []orchestrator.Finding, dropped []orchestrator.DroppedFinding, err error)
}

// Observe turns one reviewer turn's result into an [Observation]. A run
// error or non-zero exit is recorded as unavailable and an unparsable
// stdout as a parse error; neither is returned as an error, since both are
// outcomes to score. Only a failure of the citation check itself is returned.
func Observe(ctx context.Context, c CitationChecker, worktreeDir string, out orchestrator.TurnOutput, runErr error) (Observation, error) {
	if runErr != nil {
		return Observation{Unavailable: runErr.Error()}, nil
	}
	if out.ExitCode != 0 {
		return Observation{Unavailable: fmt.Sprintf("reviewer exited %d", out.ExitCode)}, nil
	}

	raw, err := orchestrator.ParseReviewVerdict(out.Stdout)
	if errors.Is(err, orchestrator.ErrInvalidVerdict) {
		return Observation{ParseErr: err}, nil
	}
	if err != nil {
		return Observation{}, err
	}

	kept, dropped, err := c.VerifyFindings(ctx, worktreeDir, raw.Findings)
	if err != nil {
		return Observation{}, fmt.Errorf("verify citations: %w", err)
	}
	return Observation{Review: raw, Kept: kept, Dropped: dropped}, nil
}
