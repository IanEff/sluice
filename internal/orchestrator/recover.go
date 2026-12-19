package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Reconcile compares a run that is about to resume writing with what its branch
// holds, because a sluice can stop after committing a checkpoint and before
// saving it. Call it after [Engine.PrepareResume] or
// [Engine.RecoverInterrupted], and save r afterwards. It does nothing to a run
// in any other status.
//
// A branch still at [Run.HeadSHA] leaves r unchanged. A commit that is provably
// the current attempt's checkpoint is adopted and r moves to [StatusVerifying]
// without another writer turn: it is checked out on [Run.Branch] with no
// uncommitted or ignored file, its only parent is [Run.HeadSHA], its message is
// the attempt's, and every path it changes is allowed by the writer's
// [FileMask]. Anything else halts r as [HaltWorkspace], and Reconcile itself
// never changes the branch or checkout. The only errors returned are ctx's.
func (e *Engine) Reconcile(ctx context.Context, r *Run) error {
	if r.Status != StatusWriting {
		return nil
	}
	tip, err := e.Workspace.Tip(ctx, r.WorktreeDir, r.Branch, r.HeadSHA)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return halt(r, StatusWriting, HaltInfra, HaltWorkspace, err.Error())
	}
	if tip.OnBranch && tip.SHA == r.HeadSHA {
		return nil
	}

	mask := WriterMask(r.Task.AllowedPaths, r.Config.ProtectedPaths)
	var why string
	switch {
	case !tip.OnBranch:
		why = "the checkout is not on branch " + r.Branch
	case !slices.Equal(tip.Parents, []string{r.HeadSHA}) || strings.TrimSpace(tip.Message) != checkpointMessage(r):
		why = fmt.Sprintf("commit %s is not the checkpoint of attempt %d", tip.SHA, r.Attempt)
	case len(tip.Changed) == 0 || slices.ContainsFunc(tip.Changed, func(p string) bool { return !mask.Allows(p) }):
		why = fmt.Sprintf("commit %s changes nothing, or a path the writer may not change", tip.SHA)
	case !tip.Clean:
		why = "the checkout holds files that are not committed"
	default:
		att := currentAttempt(r)
		att.StartSHA = r.HeadSHA
		att.CommitSHA = tip.SHA
		att.ChangedFiles = tip.Changed
		r.HeadSHA = tip.SHA
		r.Status = StatusVerifying
		recordNotChecked(r, []string{fmt.Sprintf("attempt %d: adopted commit %s, which was committed but not saved", r.Attempt, tip.SHA)})
		return nil
	}
	return halt(r, StatusWriting, HaltInfra, HaltWorkspace, fmt.Sprintf(
		"the branch does not match the run, which expects %s: %s; sluice changed nothing, so keep what you need and reset the checkout to that commit, or drop the run",
		r.HeadSHA, why))
}

// checkpointMessage is the commit message of the current attempt's checkpoint,
// which [Engine.Reconcile] later recognizes it by.
func checkpointMessage(r *Run) string {
	return fmt.Sprintf("sluice(%s): attempt %d", r.ID, r.Attempt)
}
