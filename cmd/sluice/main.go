// Command sluice orchestrates coding-agent tasks inside isolated git worktrees,
// enforces FileMask write boundaries and deterministic verification commands,
// runs read-only cross-vendor review, and manages persisted run lifecycles.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/config"
	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/sandbox"
	"github.com/ianeff/sluice/internal/store"
	"github.com/ianeff/sluice/internal/verify"
	"github.com/ianeff/sluice/internal/workspace"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	// After the first signal, restore default handling so a second one ends
	// the process at once if cleanup hangs.
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run parses CLI arguments, executes the requested subcommand, and returns an
// exit code matching the documented contract: 0 on completion or needs_human,
// 1 on code or FileMask vetoes, and 2 on usage, config, backpressure, or
// infrastructure failures.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printMainHelp(stderr)
		return 2
	}

	switch args[0] {
	case executor.TrampolineArg:
		return executor.RunTrampoline(args[1:])
	case "-h", "--help", "help":
		return cmdHelp(args[1:], stdout, stderr)
	case "run":
		return cmdRun(ctx, args[1:], stdout, stderr)
	case "status":
		return cmdStatus(ctx, args[1:], stdout, stderr)
	case "resume":
		return cmdResume(ctx, args[1:], stdout, stderr)
	case "land":
		return cmdLand(ctx, args[1:], stdout, stderr)
	case "drop":
		return cmdDrop(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "sluice: unknown subcommand %q\n\n", args[0])
		printMainHelp(stderr)
		return 2
	}
}

func cmdHelp(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printMainHelp(stdout)
		return 0
	}
	if len(args) > 1 {
		fmt.Fprintln(stderr, "usage: sluice help [<command>]")
		return 2
	}
	if !printCommandHelp(stdout, args[0]) {
		fmt.Fprintf(stderr, "sluice help: unknown command %q\n", args[0])
		return 2
	}
	return 0
}

func cmdRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	taskPath := fs.String("task", "", "path to task TOML file (required)")
	cfgOverride := fs.String("config", "", "path to sluice.toml override")
	repoDir := fs.String("repo", ".", "target git repository path")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printCommandHelp(stdout, "run")
			return 0
		}
		fmt.Fprintf(stderr, "sluice run: %v\n\n", err)
		printCommandHelp(stderr, "run")
		return 2
	}
	if strings.TrimSpace(*taskPath) == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "sluice run: -task <task.toml> is required and no positional arguments are accepted")
		fmt.Fprintln(stderr)
		printCommandHelp(stderr, "run")
		return 2
	}

	ws, st, err := openEnv(ctx, *repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice run: %v\n", err)
		return 2
	}
	announceRepo(stdout, ws)
	cfgPath, err := config.ResolveConfigPath(ws.RepoRoot(), ws.CommonDir(), *cfgOverride)
	if err != nil {
		fmt.Fprintf(stderr, "sluice run: %v\n", err)
		return 2
	}
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "sluice run: %v\n", err)
		return 2
	}
	task, err := config.LoadTask(*taskPath)
	if err != nil {
		fmt.Fprintf(stderr, "sluice run: %v\n", err)
		return 2
	}

	held, release, err := st.Lock(task.ID)
	if err != nil {
		fmt.Fprintf(stderr, "sluice run: %v\n", err)
		return 2
	}
	defer release()

	eng, err := newEngine(ws, st, stdout, held)
	if err != nil {
		fmt.Fprintf(stderr, "sluice run: %v\n", err)
		return 2
	}
	r, err := eng.StartNew(ctx, cfg, task)
	return exitCodeForRun(r, err, stderr)
}

func cmdStatus(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	id, repoDir, code, done := parseIDFlag("status", args, false, stdout, stderr)
	if done {
		return code
	}
	ws, st, err := openEnv(ctx, repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice status: %v\n", err)
		return 2
	}
	announceRepo(stdout, ws)

	if id != "" {
		r, err := loadRun(ctx, ws, st, id)
		if err != nil {
			fmt.Fprintf(stderr, "sluice status: %v\n", err)
			return 2
		}
		printRunDetail(stdout, r)
		if !r.Status.IsTerminalForRun() && !st.InUse(id) {
			fmt.Fprintf(stdout, "\nNo sluice process is working on this run; it was interrupted in %s. `sluice resume %s` recovers it.\n", r.Status, id)
		}
		if _, err := os.Stat(st.TranscriptDir(id)); err == nil {
			fmt.Fprintf(stdout, "\nTranscripts: %s\n", st.TranscriptDir(id))
		}
		live, err := st.LiveTranscripts(id)
		if err != nil {
			fmt.Fprintf(stderr, "sluice status: %v\n", err)
			return 2
		}
		if len(live) > 0 {
			fmt.Fprintf(stdout, "Output of a turn still running, or of one that never finished: %s\n", strings.Join(live, ", "))
		}
		return 0
	}

	runs, unreadable, err := st.ListReadable(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "sluice status: %v\n", err)
		return 2
	}
	printRunTable(stdout, runs)
	for _, u := range unreadable {
		fmt.Fprintf(stderr, "sluice status: run %q is unreadable: %v\n", u.ID, u.Err)
	}
	if len(unreadable) > 0 {
		return 2
	}
	return 0
}

func cmdResume(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	id, repoDir, code, done := parseIDFlag("resume", args, true, stdout, stderr)
	if done {
		return code
	}
	ws, st, err := openEnv(ctx, repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice resume: %v\n", err)
		return 2
	}
	announceRepo(stdout, ws)
	held, release, err := st.Lock(id)
	if err != nil {
		fmt.Fprintf(stderr, "sluice resume: %v\n", err)
		return 2
	}
	defer release()
	r, err := loadRun(ctx, ws, st, id)
	if err != nil {
		fmt.Fprintf(stderr, "sluice resume: %v\n", err)
		return 2
	}

	eng, err := newEngine(ws, st, stdout, held)
	if err != nil {
		fmt.Fprintf(stderr, "sluice resume: %v\n", err)
		return 2
	}
	// Holding the lock proves that no sluice, and no agent process that kept the
	// lock, is left, so a run still in a working stage belongs to a sluice that
	// died. A command that did not inherit it, such as an agent's shell tool,
	// may still be running.
	prepare := eng.PrepareResume
	if !r.Status.IsTerminalForRun() {
		prepare = eng.RecoverInterrupted
	}
	if err := prepare(&r); err != nil {
		fmt.Fprintf(stderr, "sluice resume: %v\n", err)
		return 2
	}
	if err := eng.Reconcile(ctx, &r); err != nil {
		fmt.Fprintf(stderr, "sluice resume: %v\n", err)
		return 2
	}
	r.UpdatedAt = time.Now().UTC()
	if err := st.Save(ctx, r); err != nil {
		fmt.Fprintf(stderr, "sluice resume: %v\n", err)
		return 2
	}
	printStep(stdout, r)

	r, err = eng.RunUntilStop(ctx, r)
	return exitCodeForRun(r, err, stderr)
}

func cmdLand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	id, repoDir, code, done := parseIDFlag("land", args, true, stdout, stderr)
	if done {
		return code
	}
	ws, st, err := openEnv(ctx, repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice land: %v\n", err)
		return 2
	}
	announceRepo(stdout, ws)
	_, release, err := st.Lock(id)
	if err != nil {
		fmt.Fprintf(stderr, "sluice land: %v\n", err)
		return 2
	}
	defer release()
	r, err := loadRun(ctx, ws, st, id)
	if err != nil {
		fmt.Fprintf(stderr, "sluice land: %v\n", err)
		return 2
	}
	if r.Status != orchestrator.StatusNeedsHuman {
		fmt.Fprintf(stderr, "sluice land: run %q has status %q, must be %q\n", id, r.Status, orchestrator.StatusNeedsHuman)
		return 2
	}
	if r.WorktreeDir != "" {
		err := ws.CheckLeftover(ctx, r.WorktreeDir, r.Branch, r.HeadSHA, true)
		if err == nil {
			err = ws.Remove(ctx, r.WorktreeDir, false, r.Branch)
		}
		if err != nil {
			fmt.Fprintf(stderr, "sluice land: %v\n", err)
			return 2
		}
	}
	r.Status = orchestrator.StatusLanded
	r.UpdatedAt = time.Now().UTC()
	if err := st.Save(ctx, r); err != nil {
		fmt.Fprintf(stderr, "sluice land: %v\n", err)
		return 2
	}
	fmt.Fprintf(stdout, "[%s] landed — branch %s @ %s ready to merge\n", r.ID, r.Branch, shortSHA(r.HeadSHA))
	return 0
}

func cmdDrop(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	id, repoDir, code, done := parseIDFlag("drop", args, true, stdout, stderr)
	if done {
		return code
	}
	ws, st, err := openEnv(ctx, repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice drop: %v\n", err)
		return 2
	}
	announceRepo(stdout, ws)
	_, release, err := st.Lock(id)
	if err != nil {
		fmt.Fprintf(stderr, "sluice drop: %v\n", err)
		return 2
	}
	defer release()
	r, err := loadRun(ctx, ws, st, id)
	if err != nil {
		fmt.Fprintf(stderr, "sluice drop: %v\n", err)
		return 2
	}
	if r.Status == orchestrator.StatusLanded || r.Status == orchestrator.StatusDropped {
		fmt.Fprintf(stderr, "sluice drop: run %q is already %q\n", id, r.Status)
		return 2
	}
	var left *workspace.Leftover
	if r.WorktreeDir != "" {
		err = ws.CheckLeftover(ctx, r.WorktreeDir, r.Branch, r.HeadSHA, false)
		if err == nil {
			err = ws.Remove(ctx, r.WorktreeDir, true, r.Branch)
		}
	} else {
		// A run stopped during setup may have a branch and checkout its
		// record never named.
		left, err = ws.RemoveUnrecorded(ctx, r.ID, r.Config.BaseBranch)
	}
	if err != nil {
		fmt.Fprintf(stderr, "sluice drop: %v\n", err)
		return 2
	}
	r.Status = orchestrator.StatusDropped
	r.UpdatedAt = time.Now().UTC()
	if err := st.Save(ctx, r); err != nil {
		fmt.Fprintf(stderr, "sluice drop: %v\n", err)
		return 2
	}
	fmt.Fprintf(stdout, "[%s] dropped\n", r.ID)
	if left != nil {
		fmt.Fprintf(stdout, "Left in place: %s.\nTo remove it by hand, deleting whatever it holds:\n", left.Why)
		for _, c := range left.Commands {
			fmt.Fprintf(stdout, "  %s\n", c)
		}
	}
	return 0
}

// announceRepo tells the operator which repository a command resolved, since
// -repo defaults to the current directory and a run id means nothing without it.
func announceRepo(w io.Writer, ws *workspace.Git) {
	fmt.Fprintf(w, "repo: %s\n", ws.RepoRoot())
}

// loadRun loads run id, naming the repository searched when no such run
// exists instead of surfacing the missing file path.
func loadRun(ctx context.Context, ws *workspace.Git, st *store.Store, id string) (orchestrator.Run, error) {
	r, err := st.Load(ctx, id)
	if errors.Is(err, fs.ErrNotExist) {
		return orchestrator.Run{}, fmt.Errorf("no run named %q in %s; pass -repo to name another repository", id, ws.RepoRoot())
	}
	return r, err
}

func openEnv(ctx context.Context, repoDir string) (*workspace.Git, *store.Store, error) {
	ws, err := workspace.Open(ctx, repoDir)
	if err != nil {
		return nil, nil, err
	}
	st := store.New(filepath.Join(ws.CommonDir(), "sluice", "runs"))
	return ws, st, nil
}

// newEngine wires one [executor.Host] over the detected kernel sandbox into
// both the verify floor and the agent router, so every process a run starts
// goes through the same execution boundary. Agent processes also inherit held,
// the run's lock file, so an agent that outlives sluice keeps the run locked.
func newEngine(ws *workspace.Git, st *store.Store, stdout io.Writer, held *os.File) (*orchestrator.Engine, error) {
	x, err := executor.New(sandbox.Detect())
	if err != nil {
		return nil, err
	}
	router := agent.NewRouter(x.Holding(held))
	return &orchestrator.Engine{
		Store:         st,
		Workspace:     ws,
		Verifier:      verify.New(x),
		Agents:        router,
		Transcripts:   st,
		Prerequisites: router,
		OnStep: func(r orchestrator.Run) {
			printStep(stdout, r)
		},
	}, nil
}

func exitCodeForRun(r orchestrator.Run, err error, stderr io.Writer) int {
	if errors.Is(err, context.Canceled) && r.Status == orchestrator.StatusHalted {
		fmt.Fprintf(stderr, "sluice: canceled during %s; run %q is saved as halted, and `sluice resume %s` repeats that stage\n", r.LastStage, r.ID, r.ID)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "sluice: %v\n", err)
		return 2
	}
	switch r.Status {
	case orchestrator.StatusNeedsHuman:
		return 0
	case orchestrator.StatusHalted:
		if r.HaltKind == orchestrator.HaltCode {
			return 1
		}
		return 2
	default:
		return 2
	}
}

func parseIDFlag(sub string, args []string, requireID bool, stdout, stderr io.Writer) (id, repoDir string, exitCode int, done bool) {
	fs := flag.NewFlagSet(sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	repo := fs.String("repo", ".", "target git repository path")
	if err := fs.Parse(reorderFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printCommandHelp(stdout, sub)
			return "", "", 0, true
		}
		fmt.Fprintf(stderr, "sluice %s: %v\n\n", sub, err)
		printCommandHelp(stderr, sub)
		return "", "", 2, true
	}
	if (requireID && fs.NArg() != 1) || (!requireID && fs.NArg() > 1) {
		printCommandHelp(stderr, sub)
		return "", "", 2, true
	}
	if fs.NArg() == 1 {
		id = fs.Arg(0)
	}
	return id, *repo, 0, false
}

// reorderFlags moves -repo/--repo and standalone flags ahead of positional
// arguments so `sluice status <id> -repo <dir>` and `sluice status -repo <dir> <id>`
// parse identically under stdlib flag.FlagSet.
func reorderFlags(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") {
			flags = append(flags, arg)
			if (arg == "-repo" || arg == "--repo") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, arg)
	}
	return append(flags, pos...)
}

func printMainHelp(w io.Writer) {
	fmt.Fprint(w, `sluice — vendor-neutral coding-agent orchestrator

Usage:
  sluice <command> [flags]

Commands:
  run      Dispatch a task in an isolated git worktree through write, verify, and review
  status   List all recorded runs or inspect one run's attempt history
  resume   Retry a halted run from its last persisted checkpoint stage
  land     Mark a needs_human run landed, remove its worktree, and keep branch sluice/<id>
  drop     Discard a run, freeing its backpressure slot and deleting its worktree and branch
  help     Show help for sluice or one command

Configuration Lookup:
  -config <path>, else <repo>/sluice.toml, else <git-common-dir>/sluice/sluice.toml.
  Run records live at <git-common-dir>/sluice/runs/<id>/run.json.

Exit Codes:
  0  Run reached needs_human, or status / land / drop / help completed
  1  Code or policy veto (verify or review failed at max_attempts, empty diff, or FileMask violation)
  2  Harness or infrastructure refusal (bad flags/TOML, unpinned model, backpressure full, or CLI error)

Run "sluice help <command>" or "sluice <command> -h" for command flags and examples.
`)
}

func printCommandHelp(w io.Writer, sub string) bool {
	switch sub {
	case "run":
		fmt.Fprint(w, `Usage:
  sluice run -task <task.toml> [-config <sluice.toml>] [-repo <dir>]

Dispatches a task in an isolated worktree ($XDG_STATE_HOME/sluice/worktrees/<repo>-<hash>/<id>,
default ~/.local/state/sluice/worktrees/<repo>-<hash>/<id>) on branch sluice/<id>.
Enforces FileMask write boundaries, runs Config.Verify commands sequentially,
and invokes a read-only cross-vendor reviewer when verify passes. Refuses with
exit 2 if runs in needs_human have reached max_needs_human.

Flags:
  -task <path>    Path to task TOML file defining id, goal, and allowed_paths (required)
  -config <path>  Explicit path to sluice.toml (optional)
  -repo <dir>     Path inside target git repository (default ".")

Examples:
  sluice run -task tasks/fix-parser.toml
  sluice run -task task.toml -config ./sluice.toml -repo ~/projects/app
`)
	case "status":
		fmt.Fprint(w, `Usage:
  sluice status [<id>] [-repo <dir>]

Prints a summary table of all recorded runs sorted by creation time, or prints
the per-attempt commit, verify, citation-checked review, and halt details for <id>.
Every command first prints the repository it resolved. An unreadable run record
is named on stderr (exit 2) while the readable runs are still listed.

Flags:
  -repo <dir>     Path inside target git repository (default ".")

Examples:
  sluice status
  sluice status fix-parser
`)
	case "resume":
		fmt.Fprint(w, `Usage:
  sluice resume <id> [-repo <dir>]

Resets a halted run back to the stage where it stopped (queued, writing,
verifying, or reviewing) and drives it until needs_human or halted. Worktrees
are hard-reset to the last clean checkpoint SHA before a writing retry.

If sluice was killed and the agent it started is still running, resume, land
and drop refuse until that process, and anything it left behind holding the run
lock, has exited.

A checkpoint committed but not saved is adopted without another writer turn. A
branch that holds anything else stops the run and is left as it is. A run whose
sluice died during a review halts on the first resume, because the review may
already have been paid for; resume again to pay for another.

A run that halted on a code or policy veto (attempts used up, a FileMask
violation, or a writer that changed nothing) is refused: drop it and run the
task again.

Flags:
  -repo <dir>     Path inside target git repository (default ".")

Examples:
  sluice resume fix-parser
`)
	case "land":
		fmt.Fprint(w, `Usage:
  sluice land <id> [-repo <dir>]

Transitions a run from needs_human to landed, freeing one review backpressure
slot and deleting the scratch worktree directory while leaving git branch
sluice/<id> intact for merging or opening a pull request.

Flags:
  -repo <dir>     Path inside target git repository (default ".")

Examples:
  sluice land fix-parser
`)
	case "drop":
		fmt.Fprint(w, `Usage:
  sluice drop <id> [-repo <dir>]

Transitions a run to dropped, freeing any occupied backpressure slot, removing
the scratch worktree directory, and deleting git branch sluice/<id>.

For a run stopped during setup, whose record names no checkout, drop removes
branch sluice/<id> and its checkout only when they are as provisioning left
them: at the base branch's current commit, unlocked, with nothing modified,
untracked or ignored. Anything else, including an untouched branch whose base
branch has moved on since, is left in place; drop names it, says why, prints
the commands that remove it, and still marks the run dropped.

Flags:
  -repo <dir>     Path inside target git repository (default ".")

Examples:
  sluice drop fix-parser
`)
	case "help":
		fmt.Fprint(w, `Usage:
  sluice help [<command>]

Displays top-level usage or detailed documentation for one subcommand.
`)
	default:
		return false
	}
	return true
}

func printStep(w io.Writer, r orchestrator.Run) {
	maxAtt := r.Config.MaxAttempts
	switch r.Status {
	case orchestrator.StatusQueued:
		fmt.Fprintf(w, "[%s] queued\n", r.ID)
	case orchestrator.StatusBaselining:
		fmt.Fprintf(w, "[%s] baselining   checks on the unmodified base %s (branch %s)\n", r.ID, shortSHA(r.BaseSHA), r.Branch)
	case orchestrator.StatusWriting:
		detail := fmt.Sprintf("branch %s", r.Branch)
		// The reason belongs to the attempt just before this one; on a resume the
		// current attempt may already have a record of its own.
		if i := slices.IndexFunc(r.Attempts, func(a orchestrator.AttemptRecord) bool { return a.Number == r.Attempt-1 }); r.Attempt > 1 && i >= 0 {
			prev := r.Attempts[i]
			switch {
			case prev.WriterTimedOut:
				detail = "writer timed out -> retrying writer"
			case prev.Review != nil:
				detail = "reviewer requested revision"
			default:
				detail = "verify failed -> retrying writer"
			}
		}
		fmt.Fprintf(w, "[%s] %-11s attempt %d/%d (%s)\n", r.ID, r.Status, r.Attempt, maxAtt, detail)
	case orchestrator.StatusVerifying:
		files := 0
		if n := len(r.Attempts); n > 0 {
			files = len(r.Attempts[n-1].ChangedFiles)
		}
		fmt.Fprintf(w, "[%s] %-11s attempt %d/%d (commit %s, %d file(s))\n", r.ID, r.Status, r.Attempt, maxAtt, shortSHA(r.HeadSHA), files)
	case orchestrator.StatusReviewing:
		fmt.Fprintf(w, "[%s] %-11s attempt %d/%d (verify green -> %s/%s)\n", r.ID, r.Status, r.Attempt, maxAtt, r.Config.Reviewer.Vendor, r.Config.Reviewer.Model)
	case orchestrator.StatusNeedsHuman:
		fmt.Fprintf(w, "[%s] %-11s ready on branch %s @ %s\n", r.ID, r.Status, r.Branch, shortSHA(r.HeadSHA))
	case orchestrator.StatusHalted:
		fmt.Fprintf(w, "[%s] %-11s (%s at %s) %s\n", r.ID, r.Status, r.HaltKind, r.LastStage, r.HaltReason)
	}
}

func printRunTable(w io.Writer, runs []orchestrator.Run) {
	if len(runs) == 0 {
		fmt.Fprintln(w, "no runs recorded")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATUS\tATTEMPT\tBRANCH\tHEAD\tDETAIL")
	for _, r := range runs {
		detail := "ready for review"
		if r.Status == orchestrator.StatusHalted {
			detail = string(r.HaltKind) + ": " + r.HaltReason
		} else if r.Status != orchestrator.StatusNeedsHuman {
			detail = string(r.Status)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d/%d\t%s\t%s\t%s\n",
			r.ID, r.Status, r.Attempt, r.Config.MaxAttempts, r.Branch, shortSHA(r.HeadSHA), detail)
	}
	if err := tw.Flush(); err != nil {
		slog.Warn("flush status table", "err", err)
	}
}

func printRunDetail(w io.Writer, r orchestrator.Run) {
	// A run killed during setup may have a branch the record never named.
	branch := "none recorded"
	if r.Branch != "" {
		branch = fmt.Sprintf("%s (%s..%s)", r.Branch, shortSHA(r.BaseSHA), shortSHA(r.HeadSHA))
	}
	fmt.Fprintf(w, "Run:      %s\nStatus:   %s\nBranch:   %s\nAttempt:  %d/%d\nGoal:     %s\n",
		r.ID, r.Status, branch, r.Attempt, r.Config.MaxAttempts, r.Task.Goal)
	if r.Status == orchestrator.StatusHalted {
		fmt.Fprintf(w, "Halted:   %s at %s — %s\n", r.HaltKind, r.LastStage, r.HaltReason)
		if cause, ok := haltCauses[r.HaltCategory]; ok {
			fmt.Fprintf(w, "Cause:    %s (%s)\n", cause, r.HaltCategory)
		}
	}
	for _, p := range r.Preflight {
		fmt.Fprintf(w, "Checked:   %s %s/%s — %s\n", p.Role, p.Vendor, p.Model, strings.TrimSpace(p.Binary+" "+p.Version))
	}
	if b := r.Baseline; b != nil {
		fmt.Fprintf(w, "\nBaseline on the unmodified base (%s): green=%t (%d command(s))\n", shortSHA(b.SHA), b.Verify.Green, len(b.Verify.Commands))
		for _, c := range b.Verify.Commands {
			fmt.Fprintf(w, "    - %s: %s\n", strings.Join(c.Argv, " "), describeCommand(c))
			if c.Transcript != "" {
				printFiles(w, []string{c.Transcript})
			}
		}
		switch {
		case b.Verify.Green:
		case r.Task.AllowRedBase:
			fmt.Fprintln(w, "  (the task allows a failing base; failures above existed before the writer started)")
		default:
			fmt.Fprintln(w, "  (the base fails these checks and the task does not allow that; no writer turn ran)")
		}
	}
	for _, halted := range r.PriorHalts {
		fmt.Fprintf(w, "\nResumed after a halt at %s (%s) — %s\n", halted.Stage, halted.Category, halted.Reason)
		if halted.Attempt != nil {
			printAttempt(w, *halted.Attempt, "as it stood at that halt")
		}
	}
	for _, att := range r.Attempts {
		printAttempt(w, att, "")
	}
	if len(r.NotChecked) > 0 {
		fmt.Fprintf(w, "\nNot checked: %s\n", strings.Join(r.NotChecked, "; "))
	}
}

// printAttempt prints one attempt's evidence; when asOf is not empty it
// labels the block as an earlier snapshot rather than the current record.
func printAttempt(w io.Writer, att orchestrator.AttemptRecord, asOf string) {
	started := ""
	if att.StartSHA != "" {
		started = ", started from " + shortSHA(att.StartSHA)
	}
	if asOf != "" {
		asOf = " " + asOf
	}
	fmt.Fprintf(w, "\nAttempt %d%s (commit %s%s):\n", att.Number, asOf, shortSHA(att.CommitSHA), started)
	if att.Writer != nil {
		fmt.Fprintf(w, "  writer:     %s/%s — %s\n", att.Writer.Vendor, att.Writer.Model, describeExecution(att.Writer.Execution))
		printFiles(w, att.Writer.Transcript)
	}
	if att.WriterTimedOut {
		fmt.Fprintln(w, "  timed out:  edits discarded, no checkpoint")
	}
	if len(att.ChangedFiles) > 0 {
		fmt.Fprintf(w, "  changed:    %s\n", strings.Join(att.ChangedFiles, ", "))
	}
	if len(att.MaskViolations) > 0 {
		fmt.Fprintf(w, "  violations: %s\n", strings.Join(att.MaskViolations, ", "))
	}
	if att.Verify != nil {
		fmt.Fprintf(w, "  verify:     %s (%d command(s))%s\n", verifyWord(att.Verify), len(att.Verify.Commands), evidenceNote(att.Verify.SHA, att.CommitSHA))
		for _, c := range att.Verify.Commands {
			fmt.Fprintf(w, "    - %s: %s\n", strings.Join(c.Argv, " "), describeCommand(c))
			if c.Transcript != "" {
				printFiles(w, []string{c.Transcript})
			}
		}
	}
	if att.Reviewer != nil {
		fmt.Fprintf(w, "  reviewer:   %s/%s — %s\n", att.Reviewer.Vendor, att.Reviewer.Model, describeExecution(att.Reviewer.Execution))
		printFiles(w, att.Reviewer.Transcript)
	}
	if att.Review != nil {
		fmt.Fprintf(w, "  review:     %s by %s/%s (%d kept, %d dropped)%s\n",
			att.Review.Decision, att.Review.Vendor, att.Review.Model, len(att.Review.Kept), len(att.Review.Dropped),
			evidenceNote(att.Review.SHA, att.CommitSHA))
		for _, f := range att.Review.Kept {
			fmt.Fprintf(w, "    - %s:%d %s\n", f.Path, f.Line, f.Claim)
		}
	}
}

// verifyWord says how a verify result ended. A floor that was cut short by a
// cancel or a failure to start did not finish, so it is not called red.
func verifyWord(v *orchestrator.VerifyResult) string {
	if v.Green {
		return "green"
	}
	for _, c := range v.Commands {
		if c.Execution != nil && c.Execution.Outcome == orchestrator.ExecCanceled {
			return "not finished (canceled)"
		}
	}
	return "red"
}

// evidenceNote says which commit a result covers, and flags a result that
// covers a different commit than the attempt's checkpoint or that predates
// the record of which commit it covered.
func evidenceNote(evaluated, checkpoint string) string {
	switch {
	case evaluated == "":
		return " [commit not recorded: older record]"
	case checkpoint != "" && evaluated != checkpoint:
		return fmt.Sprintf(" [STALE: covers %s, not this attempt's commit]", shortSHA(evaluated))
	}
	return " on " + shortSHA(evaluated)
}

// printFiles lists the transcript files kept for a turn or check.
func printFiles(w io.Writer, names []string) {
	if len(names) > 0 {
		fmt.Fprintf(w, "              files: %s\n", strings.Join(names, ", "))
	}
}

// haltCauses tells the operator, per [orchestrator.HaltCategory], whether the
// code, the environment, or a decision about more attempts needs attention.
var haltCauses = map[orchestrator.HaltCategory]string{
	orchestrator.HaltWorkspace:    "a git or worktree operation failed; check the repository",
	orchestrator.HaltBaselineRed:  "the checks fail on the unmodified base; fix the base (or set allow_red_base in the task), then resume to rerun the baseline",
	orchestrator.HaltBaselineNone: "the checks could not run on the unmodified base; fix the environment, then resume to rerun the baseline",
	orchestrator.HaltCanceled:     "you interrupted sluice; `sluice resume` repeats the stage that was running",
	orchestrator.HaltInterrupted:  "sluice died mid-stage; `sluice resume` continues it",
	orchestrator.HaltPrerequisite: "refused before anything started; fix the login, sandbox, or config",
	orchestrator.HaltSetup:        "sluice could not prepare the turn or check; fix what the reason names (home, temp space, permissions), then resume",
	orchestrator.HaltRefused:      "the agent CLI refused the writer's edits, so no code was judged; to change the task or its paths, `sluice drop` this run and start a new one",
	orchestrator.HaltNotStarted:   "a command never ran, so the code was not evaluated; fix the environment",
	orchestrator.HaltAgentFailed:  "an agent CLI ran and failed",
	orchestrator.HaltBadVerdict:   "the reviewer's output was not a usable verdict",
	orchestrator.HaltInconclusive: "the reviewer could not see what it needed, so the code was not judged; fix its access, then resume",
	orchestrator.HaltScope:        "a turn changed paths outside its FileMask",
	orchestrator.HaltNoChange:     "the writer made no change",
	orchestrator.HaltBudget:       "max_attempts is used up",
}

// describeExecution renders what happened to one process, or that none was
// started.
func describeExecution(x *orchestrator.Execution) string {
	if x == nil {
		return "refused before starting a process"
	}
	where := x.Mode
	if x.Backend != "" {
		where += " " + x.Backend
	}
	took := (time.Duration(x.DurationMS) * time.Millisecond).String()
	switch {
	case x.Outcome == orchestrator.ExecExited && x.ExitCode != nil:
		how := fmt.Sprintf("exited %d", *x.ExitCode)
		if x.Reason != "" {
			how += ", " + x.Reason
		}
		return fmt.Sprintf("%s (%s, %s)", how, where, took)
	case x.Outcome == orchestrator.ExecDeadline && x.Started:
		return fmt.Sprintf("ran past its deadline (%s, %s)", where, took)
	case x.Outcome == orchestrator.ExecCanceled:
		return fmt.Sprintf("canceled (%s, %s)", where, took)
	default:
		return fmt.Sprintf("never started: %s (%s)", x.Reason, where)
	}
}

// describeCommand renders one verify command, falling back to the exit code
// alone for records written before execution facts were kept.
func describeCommand(c orchestrator.CommandResult) string {
	if c.Execution != nil {
		return describeExecution(c.Execution)
	}
	if c.TimedOut {
		return "timed out"
	}
	return fmt.Sprintf("exit %d", c.ExitCode)
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	if sha == "" {
		return "-"
	}
	return sha
}
