package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrBackPressureFull is returned by [Engine.StartNew] when the count of runs
// in [StatusNeedsHuman] has reached [Config.MaxNeedsHuman].
var ErrBackPressureFull = errors.New("human review queue at capacity")

// ErrResumeRefused is returned by [Engine.PrepareResume] for a halted run that
// needs an operator's decision rather than a retry.
var ErrResumeRefused = errors.New("resume refused")

// Engine advances a [Run] through its write-verify-review state machine,
// persisting state after every transition until [RunStatus.IsTerminalForRun]
// is true. It performs no git, subprocess, or disk I/O itself — all external
// work goes through its four ports.
type Engine struct {
	Store     RunStore  // required; persists run.json after each transition
	Workspace Workspace // required; owns git worktrees, FileMask enforcement, and citations
	Verifier  Verifier  // required; runs the deterministic verify floor
	Agents    VendorCLI // required; invokes pinned writer and reviewer CLIs
	// Transcripts, when set, keeps each turn's prompt, stdout and stderr and
	// each verify command's output, and a live transcript of each turn's
	// stdout and stderr while the turn runs. A failed save, open, write or
	// removal is recorded in [Run.NotChecked] and never stops the run.
	Transcripts TranscriptStore
	// Prerequisites, when set, is asked before provisioning whether both
	// roles' agents could start. Nil skips the check.
	Prerequisites PrerequisiteChecker
	Now           func() time.Time // clock for CreatedAt and UpdatedAt; nil falls back to time.Now
	OnStep        func(Run)        // optional observer invoked synchronously after each persisted transition; nil disables notifications
}

// StartNew validates cfg and task (after applying defaults), persists a new
// [Run] in [StatusQueued], and drives it via [Engine.RunUntilStop] until it
// stops in [StatusNeedsHuman] or [StatusHalted].
//
// When a landed or dropped run already has task.ID, it is first moved aside
// with [RunStore.Archive], so the two runs' records never mix.
//
// Refuses before provisioning a worktree when:
//   - cfg or task fails validation (returns the validation error),
//   - runs currently in [StatusNeedsHuman] number at least cfg.MaxNeedsHuman
//     (wraps [ErrBackPressureFull]), or
//   - an active run with task.ID already exists (wraps [ErrInvalidTask]).
//
// Returns a non-nil error only for refusals, [RunStore] failures, or ctx
// cancellation. Writer, verify, mask, and reviewer failures are recorded as
// [StatusHalted] on the returned [Run] with a nil error.
func (e *Engine) StartNew(ctx context.Context, cfg Config, task Task) (Run, error) {
	cfg = cfg.WithDefaults()
	err := cfg.Validate()
	if err != nil {
		return Run{}, err
	}

	task = task.WithDefaults()
	if err := task.Validate(); err != nil {
		return Run{}, err
	}

	runs, err := e.Store.List(ctx)
	if err != nil {
		return Run{}, err
	}

	needsHuman := 0
	reused := false
	for _, existing := range runs {
		if existing.Task.ID == task.ID {
			if existing.Status != StatusLanded && existing.Status != StatusDropped {
				return Run{}, fmt.Errorf("run %q already active: %w", task.ID, ErrInvalidTask)
			}
			reused = true
		}
		if existing.Status == StatusNeedsHuman {
			needsHuman++
		}
	}

	if needsHuman >= cfg.MaxNeedsHuman {
		return Run{}, fmt.Errorf("%w: %d/%d runs awaiting review", ErrBackPressureFull, needsHuman, cfg.MaxNeedsHuman)
	}

	if reused {
		if err := e.Store.Archive(ctx, task.ID); err != nil {
			return Run{}, err
		}
	}

	now := e.now()
	run := Run{
		SchemaVersion: CurrentSchemaVersion,
		ID:            task.ID,
		CreatedAt:     now,
		UpdatedAt:     now,
		Status:        StatusQueued,
		Config:        cfg,
		Task:          task,
		NotChecked:    []string{},
	}
	if err := e.Store.Save(ctx, run); err != nil {
		return Run{}, err
	}
	e.notifyStep(run)
	return e.RunUntilStop(ctx, run)
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) notifyStep(r Run) {
	if e.OnStep == nil {
		return
	}
	r.Attempts = slices.Clone(r.Attempts)
	r.NotChecked = slices.Clone(r.NotChecked)
	r.PriorHalts = slices.Clone(r.PriorHalts)
	e.OnStep(r)
}

// RunUntilStop advances run one transition at a time via [Engine.Step],
// saving to [Engine.Store] and invoking [Engine.OnStep] after each transition
// until [RunStatus.IsTerminalForRun] reports true.
//
// When ctx is canceled it stops, records the run as halted with
// [HaltCanceled] at the stage that was running, saves that record even though
// ctx is done (bounded by [cancelSaveTimeout]), and returns the run with
// ctx's error. A canceled run can be resumed; the stage that was running is
// repeated from its checkpoint.
func (e *Engine) RunUntilStop(ctx context.Context, run Run) (Run, error) {
	for !run.Status.IsTerminalForRun() {
		err := ctx.Err()
		if err == nil {
			err = e.Step(ctx, &run)
		}
		if err != nil {
			if ctx.Err() != nil {
				return e.saveCanceled(ctx, run, err)
			}
			return run, err
		}
		run.UpdatedAt = e.now()
		if err := e.Store.Save(ctx, run); err != nil {
			return run, err
		}
		e.notifyStep(run)
	}
	return run, nil
}

// cancelSaveTimeout bounds how long a canceled run may spend saving its
// halted record after its context is already done.
const cancelSaveTimeout = 10 * time.Second

// saveCanceled halts run as [HaltCanceled] and persists it with a context
// that survives the operator's cancellation, then returns cause joined with
// any save failure.
func (e *Engine) saveCanceled(ctx context.Context, run Run, cause error) (Run, error) {
	markHalted(&run, run.Status, HaltInfra, HaltCanceled, "canceled by the operator while this stage was running")
	run.UpdatedAt = e.now()
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), cancelSaveTimeout)
	defer stop()
	if err := e.Store.Save(saveCtx, run); err != nil {
		return run, errors.Join(cause, fmt.Errorf("save canceled run: %w", err))
	}
	e.notifyStep(run)
	return run, cause
}

// Step executes a single state transition on r in memory without persisting it.
// Expected writer, verify, mask, and reviewer failures transition r to
// [StatusHalted] and return nil; non-nil errors are returned only when ctx is
// canceled or r is already in a terminal or unknown [RunStatus].
func (e *Engine) Step(ctx context.Context, r *Run) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch r.Status {
	case StatusQueued:
		return e.stepQueued(ctx, r)
	case StatusBaselining:
		return e.stepBaselining(ctx, r)
	case StatusWriting:
		return e.stepWriting(ctx, r)
	case StatusVerifying:
		return e.stepVerifying(ctx, r)
	case StatusReviewing:
		return e.stepReviewing(ctx, r)
	default:
		return fmt.Errorf("cannot step terminal or unknown status %q", r.Status)
	}
}

// stepQueued checks both roles' prerequisites, then provisions the worktree.
// Nothing is provisioned, and no paid turn runs, if a prerequisite is missing.
func (e *Engine) stepQueued(ctx context.Context, r *Run) error {
	if e.Prerequisites != nil {
		r.Preflight = r.Preflight[:0]
		for _, role := range []struct {
			role TurnRole
			pin  AgentPin
		}{{RoleWriter, r.Config.Writer}, {RoleReviewer, r.Config.Reviewer}} {
			report, err := e.Prerequisites.CheckPrerequisites(ctx, role.role, role.pin, !r.Config.AllowUnsandboxed)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return halt(r, StatusQueued, HaltInfra, unstarted(err), fmt.Sprintf("%s (%s/%s): %v", role.role, role.pin.Vendor, role.pin.Model, err))
			}
			r.Preflight = append(r.Preflight, PreflightRecord{
				Role: role.role, Vendor: role.pin.Vendor, Model: role.pin.Model,
				Binary: report.Binary, Version: report.Version,
			})
		}
	}

	dir, branch, baseSHA, err := e.Workspace.Provision(ctx, r.ID, r.Config.BaseBranch)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return halt(r, StatusQueued, HaltInfra, HaltWorkspace, err.Error())
	}
	r.WorktreeDir = dir
	r.Branch = branch
	r.BaseSHA = baseSHA
	r.HeadSHA = baseSHA
	r.Attempt = 1
	r.Status = StatusBaselining
	return nil
}

// stepBaselining runs the verify floor on the unmodified base before any
// writer turn. A floor that could not run, or a red base the task did not
// allow, stops the run without spending an attempt; neither says anything
// about the writer's code.
func (e *Engine) stepBaselining(ctx context.Context, r *Run) error {
	res, err := e.Verifier.RunFloor(ctx, VerifySpec{
		WorktreeDir:          r.WorktreeDir,
		Commands:             r.Config.Verify,
		Timeout:              time.Duration(r.Config.TurnTimeoutSec) * time.Second,
		RequireKernelSandbox: !r.Config.AllowUnsandboxed,
		Baseline:             true,
	})
	recordNotChecked(r, res.NotChecked)
	res.SHA = r.BaseSHA
	e.saveBaselineChecks(context.WithoutCancel(ctx), r, &res)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		category := unstarted(err)
		if len(res.Commands) > 0 {
			category = HaltBaselineNone
			r.Baseline = &BaselineRecord{SHA: r.BaseSHA, Verify: res}
		}
		return halt(r, StatusBaselining, HaltInfra, category, "checks could not run on the unmodified base: "+err.Error())
	}
	r.Baseline = &BaselineRecord{SHA: r.BaseSHA, Verify: res}
	if !res.Green && !r.Task.AllowRedBase {
		return halt(r, StatusBaselining, HaltInfra, HaltBaselineRed,
			"the checks already fail on the unmodified base, so a failure later would not show the writer broke anything; fix the base, or set allow_red_base in the task if fixing it is the task")
	}
	r.Status = StatusWriting
	return nil
}

// saveBaselineChecks is [Engine.saveChecks] for the baseline run, whose files
// are named baseline-verify-N and belong to no attempt.
func (e *Engine) saveBaselineChecks(ctx context.Context, r *Run, res *VerifyResult) {
	res.Commands = slices.Clone(res.Commands)
	for i := range res.Commands {
		c := &res.Commands[i]
		data := c.Output
		c.Output = ""
		if e.Transcripts == nil || data == "" {
			continue
		}
		name := fmt.Sprintf("baseline-verify-%d", i+1)
		if n := len(r.PriorHalts); n > 0 {
			name += fmt.Sprintf("-resume-%d", n)
		}
		name += ".out"
		if e.keep(ctx, r, name, data) {
			c.Transcript = name
		}
	}
}

func halt(r *Run, stage RunStatus, kind HaltKind, category HaltCategory, reason string) error {
	markHalted(r, stage, kind, category, reason)
	return nil
}

// markHalted records a halt on r without the error return that lets a step
// return it directly.
func markHalted(r *Run, stage RunStatus, kind HaltKind, category HaltCategory, reason string) {
	r.Status = StatusHalted
	r.LastStage = stage
	r.HaltKind = kind
	r.HaltCategory = category
	r.HaltReason = reason
}

// unstarted classifies an error from a step that started no process.
func unstarted(err error) HaltCategory {
	if errors.Is(err, ErrSetupFailed) {
		return HaltSetup
	}
	return HaltPrerequisite
}

// turnFailure classifies an agent turn that returned err, from what its
// adapter reported about the process.
func turnFailure(x *Execution, err error) HaltCategory {
	switch {
	case x == nil:
		return unstarted(err)
	case !x.Started:
		return HaltNotStarted
	default:
		return HaltAgentFailed
	}
}

func (e *Engine) stepWriting(ctx context.Context, r *Run) error {
	startSHA := r.HeadSHA
	if err := e.Workspace.ResetTo(ctx, r.WorktreeDir, startSHA); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return halt(r, StatusWriting, HaltInfra, HaltWorkspace, err.Error())
	}

	docs, err := e.loadSteering(r)
	if err != nil {
		return halt(r, StatusWriting, HaltInfra, HaltWorkspace, err.Error())
	}

	mask := WriterMask(r.Task.AllowedPaths, r.Config.ProtectedPaths)
	prompt := BuildWriterPrompt(r.Task, mask, docs, r.Attempt, repairContext(r))

	live := e.openLive(ctx, r, RoleWriter)
	out, err := e.Agents.Invoke(ctx, TurnSpec{
		Role:                 RoleWriter,
		Pin:                  r.Config.Writer,
		WorktreeDir:          r.WorktreeDir,
		Attempt:              r.Attempt,
		Prompt:               prompt,
		Mask:                 mask,
		Timeout:              time.Duration(r.Config.TurnTimeoutSec) * time.Second,
		RequireKernelSandbox: !r.Config.AllowUnsandboxed,
		LiveStdout:           live.stdout.writer(),
		LiveStderr:           live.stderr.writer(),
	})
	// A canceled turn is still recorded, with what it printed, so resume
	// does not lose it; saving must not depend on the canceled ctx.
	saveCtx := context.WithoutCancel(ctx)
	files := e.saveTurn(saveCtx, r, RoleWriter, prompt, out)
	e.endLive(saveCtx, r, live, out, files)
	upsertAttempt(r, AttemptRecord{
		Number:   r.Attempt,
		StartSHA: startSHA,
		Writer: &TurnRecord{
			Vendor: r.Config.Writer.Vendor, Model: r.Config.Writer.Model, Execution: out.Execution,
			Transcript: files,
		},
	})
	recordNotChecked(r, out.NotChecked)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if errors.Is(err, ErrTurnTimedOut) {
			currentAttempt(r).WriterTimedOut = true
			return spendAttempt(r, StatusWriting, "writer timed out after max_attempts")
		}
		return halt(r, StatusWriting, HaltInfra, turnFailure(out.Execution, err), err.Error())
	}

	if out.ExitCode != 0 {
		return halt(r, StatusWriting, HaltInfra, HaltAgentFailed, fmt.Sprintf("writer exited with code %d", out.ExitCode))
	}

	newSHA, changed, violations, err := e.Workspace.FinalizeTurn(ctx, r.WorktreeDir, mask, checkpointMessage(r))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return halt(r, StatusWriting, HaltInfra, HaltWorkspace, err.Error())
	}
	att := currentAttempt(r)
	if len(violations) > 0 {
		att.MaskViolations = violations
		return halt(r, StatusWriting, HaltCode, HaltScope, "writer violated FileMask")
	}
	if newSHA == startSHA && len(out.Refused) > 0 {
		return halt(r, StatusWriting, HaltInfra, HaltRefused, "writer changed nothing and its CLI refused: "+strings.Join(out.Refused, ", "))
	}
	if newSHA == startSHA {
		return halt(r, StatusWriting, HaltCode, HaltNoChange, "writer produced no changes")
	}

	r.HeadSHA = newSHA
	att.CommitSHA = newSHA
	att.ChangedFiles = changed
	r.Status = StatusVerifying
	return nil
}

// repairContext returns what the writer is told about earlier work: the
// latest attempt before the current one, or nil. A timed-out attempt produced
// no checkpoint to judge, so it borrows the failure that was still being
// repaired.
func repairContext(r *Run) *AttemptRecord {
	var earlier []AttemptRecord
	for _, att := range r.Attempts {
		if att.Number < r.Attempt {
			earlier = append(earlier, att)
		}
	}
	if len(earlier) == 0 {
		return nil
	}
	slices.SortFunc(earlier, func(a, b AttemptRecord) int { return cmp.Compare(a.Number, b.Number) })
	prev := earlier[len(earlier)-1]
	if prev.WriterTimedOut {
		for _, att := range slices.Backward(earlier) {
			if att.Verify != nil || att.Review != nil {
				prev.Verify, prev.Review = att.Verify, att.Review
				break
			}
		}
	}
	return &prev
}

// transcriptName builds the file name for one piece of a turn or check. After
// a resume the name carries the resume count so the earlier files stay.
func transcriptName(r *Run, what, ext string) string {
	name := fmt.Sprintf("attempt-%02d-%s", r.Attempt, what)
	if n := len(r.PriorHalts); n > 0 {
		name += fmt.Sprintf("-resume-%d", n)
	}
	return name + "." + ext
}

// saveTurn keeps a turn's prompt, stdout and stderr and returns the names of
// the files it wrote. Empty streams are skipped.
func (e *Engine) saveTurn(ctx context.Context, r *Run, role TurnRole, prompt string, out TurnOutput) []string {
	if e.Transcripts == nil {
		return nil
	}
	var names []string
	for _, part := range []struct{ ext, data string }{{"prompt", prompt}, {"out", out.Stdout}, {"err", out.Stderr}} {
		if part.data == "" {
			continue
		}
		name := transcriptName(r, string(role), part.ext)
		if e.keep(ctx, r, name, part.data) {
			names = append(names, name)
		}
	}
	return names
}

// liveTurn is the live transcripts of one turn's stdout and stderr. Either is
// nil when it could not be opened.
type liveTurn struct {
	stdout, stderr *liveCopy
}

// openLive opens the live transcripts of the turn role is about to take on r.
// A stream whose file cannot be opened gets none, and the failure becomes a
// note in [Run.NotChecked]. Without [Engine.Transcripts] it opens nothing.
func (e *Engine) openLive(ctx context.Context, r *Run, role TurnRole) liveTurn {
	if e.Transcripts == nil {
		return liveTurn{}
	}
	open := func(ext string) *liveCopy {
		name := transcriptName(r, string(role), ext)
		file, err := e.Transcripts.OpenLiveTranscript(ctx, r.ID, name+LiveTranscriptSuffix)
		if err != nil {
			recordNotChecked(r, []string{fmt.Sprintf("live transcript %s%s not written: %v", name, LiveTranscriptSuffix, err)})
			return nil
		}
		return &liveCopy{name: name, file: file}
	}
	return liveTurn{stdout: open("out"), stderr: open("err")}
}

// endLive closes the live transcripts of a turn that has ended with out, and
// removes each one whose stream was empty or is among saved, the transcripts
// [Engine.saveTurn] stored. One whose transcript was not saved is kept, since
// it is then the only copy of that output. Every failure becomes a note in
// [Run.NotChecked].
func (e *Engine) endLive(ctx context.Context, r *Run, live liveTurn, out TurnOutput, saved []string) {
	for _, stream := range []struct {
		live *liveCopy
		data string
	}{{live.stdout, out.Stdout}, {live.stderr, out.Stderr}} {
		c := stream.live
		if c == nil {
			continue
		}
		name := c.name + LiveTranscriptSuffix
		if err := errors.Join(c.failure(), c.file.Close()); err != nil {
			recordNotChecked(r, []string{fmt.Sprintf("live transcript %s not written: %v", name, err)})
		}
		if stream.data != "" && !slices.Contains(saved, c.name) {
			recordNotChecked(r, []string{fmt.Sprintf("live transcript %s kept: its transcript was not saved", name)})
			continue
		}
		if err := e.Transcripts.RemoveLiveTranscript(ctx, r.ID, name); err != nil {
			recordNotChecked(r, []string{fmt.Sprintf("live transcript %s not removed: %v", name, err)})
		}
	}
}

// liveCopy is one open live transcript. After its first failed write it
// refuses every later one, so a turn's copy stops at the failure.
type liveCopy struct {
	// name is the transcript the copy stands in for while the turn runs; the
	// file is name plus [LiveTranscriptSuffix].
	name string
	file io.WriteCloser
	mu   sync.Mutex // guards err
	err  error      // first write failure; nil while every write succeeded
}

func (c *liveCopy) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.file.Write(p)
	if err != nil {
		c.err = err
	}
	return n, err
}

// writer returns c for [TurnSpec.LiveStdout] or [TurnSpec.LiveStderr]: a nil
// interface, not a nil pointer in one, when c is nil.
func (c *liveCopy) writer() io.Writer {
	if c == nil {
		return nil
	}
	return c
}

// failure returns the first write failure, or nil.
func (c *liveCopy) failure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// saveChecks keeps each verify command's combined output and records the
// file name on the command's result.
func (e *Engine) saveChecks(ctx context.Context, r *Run, res *VerifyResult) {
	res.Commands = slices.Clone(res.Commands) // the verifier's slice may be shared
	for i := range res.Commands {
		c := &res.Commands[i]
		data := c.Output
		c.Output = ""
		if e.Transcripts == nil || data == "" {
			continue
		}
		name := transcriptName(r, fmt.Sprintf("verify-%d", i+1), "out")
		if e.keep(ctx, r, name, data) {
			c.Transcript = name
		}
	}
}

// keep stores one transcript file and reports whether it was stored. A
// failure becomes a note in [Run.NotChecked].
func (e *Engine) keep(ctx context.Context, r *Run, name, data string) bool {
	if err := e.Transcripts.SaveTranscript(ctx, r.ID, name, []byte(data)); err != nil {
		recordNotChecked(r, []string{fmt.Sprintf("transcript %s not saved: %v", name, err)})
		return false
	}
	return true
}

func recordNotChecked(r *Run, notes []string) {
	for _, note := range notes {
		if !slices.Contains(r.NotChecked, note) {
			r.NotChecked = append(r.NotChecked, note)
		}
	}
}

func (e *Engine) loadSteering(r *Run) ([]SteeringDoc, error) {
	fsys, err := e.Workspace.OpenDirFS(r.WorktreeDir)
	if err != nil {
		return nil, err
	}
	docs, missing, err := LoadSteeringDocs(fsys, r.Config.SteeringFiles)
	if err != nil {
		return nil, err
	}
	for _, p := range missing {
		note := "missing steering file: " + p
		if !slices.Contains(r.NotChecked, note) {
			r.NotChecked = append(r.NotChecked, note)
		}
	}
	return docs, nil
}

func upsertAttempt(r *Run, rec AttemptRecord) {
	for i := range r.Attempts {
		if r.Attempts[i].Number == rec.Number {
			r.Attempts[i] = rec
			return
		}
	}
	r.Attempts = append(r.Attempts, rec)
}

func (e *Engine) stepVerifying(ctx context.Context, r *Run) error {
	res, err := e.Verifier.RunFloor(ctx, VerifySpec{
		WorktreeDir:          r.WorktreeDir,
		Commands:             r.Config.Verify,
		Timeout:              time.Duration(r.Config.TurnTimeoutSec) * time.Second,
		RequireKernelSandbox: !r.Config.AllowUnsandboxed,
	})
	recordNotChecked(r, res.NotChecked)
	res.SHA = r.HeadSHA
	e.saveChecks(context.WithoutCancel(ctx), r, &res)
	if err != nil && ctx.Err() != nil {
		if len(res.Commands) > 0 {
			currentAttempt(r).Verify = &res
		}
		return ctx.Err()
	}
	if err != nil {
		category := unstarted(err)
		if len(res.Commands) > 0 {
			currentAttempt(r).Verify = &res
			category = HaltNotStarted
		}
		return halt(r, StatusVerifying, HaltInfra, category, err.Error())
	}

	currentAttempt(r).Verify = &res
	if res.Green {
		r.Status = StatusReviewing
		return nil
	}
	return spendAttempt(r, StatusVerifying, "verification floor failed after max_attempts")
}

// spendAttempt sends r back to the writer for another attempt, or halts it at
// stage as [HaltCode] with reason once [Config.MaxAttempts] is used up.
func spendAttempt(r *Run, stage RunStatus, reason string) error {
	if r.Attempt < r.Config.MaxAttempts {
		r.Attempt++
		r.Status = StatusWriting
		return nil
	}
	return halt(r, stage, HaltCode, HaltBudget, reason)
}

func currentAttempt(r *Run) *AttemptRecord {
	for i := range r.Attempts {
		if r.Attempts[i].Number == r.Attempt {
			return &r.Attempts[i]
		}
	}
	r.Attempts = append(r.Attempts, AttemptRecord{Number: r.Attempt})
	return &r.Attempts[len(r.Attempts)-1]
}

func (e *Engine) stepReviewing(ctx context.Context, r *Run) error {
	docs, err := e.loadSteering(r)
	if err != nil {
		return halt(r, StatusReviewing, HaltInfra, HaltWorkspace, err.Error())
	}

	mask := ReviewerMask()
	prompt := BuildReviewerPrompt(r.Task, r.BaseSHA, r.HeadSHA, docs, earlierFindings(r))

	live := e.openLive(ctx, r, RoleReviewer)
	out, invokeErr := e.Agents.Invoke(ctx, TurnSpec{
		Role:                 RoleReviewer,
		Pin:                  r.Config.Reviewer,
		WorktreeDir:          r.WorktreeDir,
		Attempt:              r.Attempt,
		Prompt:               prompt,
		Mask:                 mask,
		Timeout:              time.Duration(r.Config.TurnTimeoutSec) * time.Second,
		RequireKernelSandbox: !r.Config.AllowUnsandboxed,
		LiveStdout:           live.stdout.writer(),
		LiveStderr:           live.stderr.writer(),
	})
	recordNotChecked(r, out.NotChecked)
	saveCtx := context.WithoutCancel(ctx)
	files := e.saveTurn(saveCtx, r, RoleReviewer, prompt, out)
	e.endLive(saveCtx, r, live, out, files)
	att := currentAttempt(r)
	att.Reviewer = &TurnRecord{
		Vendor: r.Config.Reviewer.Vendor, Model: r.Config.Reviewer.Model, Execution: out.Execution,
		Transcript: files,
	}
	att.Review = nil // a verdict belongs to the turn that gave it
	if ctx.Err() != nil {
		return ctx.Err()
	}

	_, _, violations, err := e.Workspace.FinalizeTurn(ctx, r.WorktreeDir, mask, "")
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return halt(r, StatusReviewing, HaltInfra, HaltWorkspace, err.Error())
	}
	if len(violations) > 0 {
		currentAttempt(r).MaskViolations = violations
		return halt(r, StatusReviewing, HaltCode, HaltScope, "reviewer violated read-only FileMask")
	}

	if invokeErr != nil {
		return halt(r, StatusReviewing, HaltInfra, turnFailure(out.Execution, invokeErr), invokeErr.Error())
	}
	if out.ExitCode != 0 {
		return halt(r, StatusReviewing, HaltInfra, HaltAgentFailed, fmt.Sprintf("reviewer exited with code %d", out.ExitCode))
	}

	raw, err := ParseReviewVerdict(out.Stdout)
	if err != nil {
		return halt(r, StatusReviewing, HaltInfra, HaltBadVerdict, err.Error())
	}

	kept, dropped, err := e.Workspace.VerifyFindings(ctx, r.WorktreeDir, raw.Findings)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return halt(r, StatusReviewing, HaltInfra, HaltWorkspace, err.Error())
	}

	recordNotChecked(r, raw.NotChecked)

	currentAttempt(r).Review = &ReviewResult{
		SHA:        r.HeadSHA,
		Vendor:     r.Config.Reviewer.Vendor,
		Model:      r.Config.Reviewer.Model,
		Decision:   raw.Verdict,
		Kept:       kept,
		Dropped:    dropped,
		DurationMS: out.DurationMS,
	}

	if raw.Access != AccessSufficient {
		return halt(r, StatusReviewing, HaltInfra, HaltInconclusive, inconclusiveReason(r.ID, raw))
	}

	blockingKept := 0
	for _, f := range kept {
		if f.Blocking {
			blockingKept++
		}
	}

	if raw.Verdict == VerdictRevise && blockingKept == 0 {
		return halt(r, StatusReviewing, HaltInfra, HaltBadVerdict, "reviewer returned revise but all blocking citations failed verification")
	}
	if raw.Verdict == VerdictApprove && blockingKept == 0 {
		r.Status = StatusNeedsHuman
		return nil
	}
	return spendAttempt(r, StatusReviewing, "reviewer vetoed after max_attempts")
}

// earlierFindings returns the findings kept by reviews of attempts before the
// current one, oldest first. A review of the current attempt is left out, so a
// review repeated after a halt is asked the same thing.
func earlierFindings(r *Run) []Finding {
	var earlier []Finding
	for _, att := range r.Attempts {
		if att.Number < r.Attempt && att.Review != nil {
			earlier = append(earlier, att.Review.Kept...)
		}
	}
	return earlier
}

// inconclusiveReason tells the operator why the review of run id did not count
// and what to do, quoting the gaps the reviewer listed.
func inconclusiveReason(id string, raw RawReview) string {
	reason := fmt.Sprintf("reviewer said it could not see what it needed (the diff or callers), so its %q does not count; "+
		"check the reviewer transcript, restore that access, then `sluice resume %s` to pay for another review", raw.Verdict, id)
	if len(raw.NotChecked) > 0 {
		reason += "; reviewer did not check: " + strings.Join(raw.NotChecked, "; ")
	}
	return reason
}

// PrepareResume resets a halted [Run] back to the stage where it stopped so
// [Engine.RunUntilStop] can retry from the last checkpoint, first copying the
// halt and the current attempt into [Run.PriorHalts].
//
// It refuses, leaving r unchanged, a run that is not halted and — wrapping
// [ErrResumeRefused] — a [HaltCode] halt: resuming grants no new work after a
// spent budget, a scope violation, or a writer that changed nothing. It also
// refuses, wrapping [ErrVendorUnsupported] too, a run that names a vendor this
// version does not run.
func (e *Engine) PrepareResume(r *Run) error {
	if r.Status != StatusHalted {
		return fmt.Errorf("run %q has status %q, must be %q to resume", r.ID, r.Status, StatusHalted)
	}
	if err := supportedVendors(r); err != nil {
		return err
	}
	if r.HaltKind == HaltCode {
		var why string
		switch r.HaltCategory {
		case HaltBudget:
			why = fmt.Sprintf("it used all %d attempts", r.Config.MaxAttempts)
		case HaltScope:
			why = "a turn changed paths outside its file mask"
		case HaltNoChange:
			why = "the writer changed nothing"
		default:
			why = "it ended in a code or policy veto"
		}
		return fmt.Errorf("%w: run %q halted because %s; to try again, drop it and start a new run", ErrResumeRefused, r.ID, why)
	}
	next := r.LastStage
	if next == "" {
		next = StatusWriting
	}
	halted := PriorHalt{Stage: r.LastStage, Category: r.HaltCategory, Reason: r.HaltReason}
	if i := slices.IndexFunc(r.Attempts, func(a AttemptRecord) bool { return a.Number == r.Attempt }); i >= 0 {
		att := r.Attempts[i]
		halted.Attempt = &att
	}
	r.PriorHalts = append(r.PriorHalts, halted)
	r.Status = next
	r.HaltKind = ""
	r.HaltCategory = ""
	r.HaltReason = ""
	return nil
}

// RecoverInterrupted prepares a run that is still in a working stage
// ([StatusQueued], [StatusWriting], [StatusVerifying] or [StatusReviewing])
// because the sluice process that owned it died. The caller must first have
// established that neither that process nor its agent still works on it. Taking
// the run's lock does so, except for a command that did not inherit the lock,
// such as an agent's shell tool or a verify command. The stage repeats from its checkpoint, and the interruption is
// recorded in [Run.PriorHalts] because a paid turn the dead process started may
// have left no trace. A review is the exception: whether it completed is
// unknown, so the run halts as [HaltInterrupted] and only a later
// [Engine.PrepareResume] pays for another. It refuses any other status, and a
// run naming an unsupported vendor as [Engine.PrepareResume] does, without
// changing r.
func (e *Engine) RecoverInterrupted(r *Run) error {
	if err := supportedVendors(r); err != nil {
		return err
	}
	switch r.Status {
	case StatusQueued, StatusBaselining, StatusWriting, StatusVerifying:
	case StatusReviewing:
		markHalted(r, StatusReviewing, HaltInfra, HaltInterrupted,
			"sluice stopped during the review, which may already have been paid for; resume again to pay for another")
		return nil
	default:
		return fmt.Errorf("run %q has status %q, which is not an interrupted stage: %w", r.ID, r.Status, ErrResumeRefused)
	}
	halted := PriorHalt{
		Stage:    r.Status,
		Category: HaltInterrupted,
		Reason:   "sluice stopped while this stage was running and did not record how it ended; paid work in it may be repeated",
	}
	if i := slices.IndexFunc(r.Attempts, func(a AttemptRecord) bool { return a.Number == r.Attempt }); i >= 0 {
		att := r.Attempts[i]
		halted.Attempt = &att
	}
	r.PriorHalts = append(r.PriorHalts, halted)
	return nil
}

// supportedVendors refuses a stored run that names a vendor new runs may not.
func supportedVendors(r *Run) error {
	for _, err := range []error{r.Config.Writer.Validate("writer"), r.Config.Reviewer.Validate("reviewer")} {
		if errors.Is(err, ErrVendorUnsupported) {
			return fmt.Errorf("%w: run %q cannot continue; drop it and start a new run: %w", ErrResumeRefused, r.ID, err)
		}
	}
	return nil
}
