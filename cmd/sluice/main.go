package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/config"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
	"github.com/ianeff/sluice/internal/verify"
	"github.com/ianeff/sluice/internal/workspace"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: sluice <run|status|resume|land|drop> [flags]")
		return 2
	}

	switch args[0] {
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
		fmt.Fprintf(stderr, "sluice: unknown subcommand %q\n", args[0])
		return 2
	}
}

func cmdRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	taskPath := fs.String("task", "", "path to task TOML file (required)")
	cfgOverride := fs.String("config", "", "path to sluice.toml (optional)")
	repoDir := fs.String("repo", ".", "repository path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*taskPath) == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: sluice run -task <task.toml> [-config <sluice.toml>] [-repo <dir>]")
		return 2
	}

	ws, st, err := openEnv(ctx, *repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice run: %v\n", err)
		return 2
	}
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

	eng := newEngine(ws, st, stdout)
	r, err := eng.StartNew(ctx, cfg, task)
	return exitCodeForRun(r, err, stderr)
}

func cmdResume(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	id, repoDir, ok := parseIDFlag("resume", args, true, stderr)
	if !ok {
		return 2
	}
	ws, st, err := openEnv(ctx, repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice resume: %v\n", err)
		return 2
	}
	r, err := st.Load(ctx, id)
	if err != nil {
		fmt.Fprintf(stderr, "sluice resume: %v\n", err)
		return 2
	}

	eng := newEngine(ws, st, stdout)
	if err := eng.PrepareResume(&r); err != nil {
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

func openEnv(ctx context.Context, repoDir string) (*workspace.Git, *store.Store, error) {
	ws, err := workspace.Open(ctx, repoDir)
	if err != nil {
		return nil, nil, err
	}
	st := store.New(filepath.Join(ws.CommonDir(), "sluice", "runs"))
	return ws, st, nil
}

func newEngine(ws *workspace.Git, st *store.Store, stdout io.Writer) *orchestrator.Engine {
	return &orchestrator.Engine{
		Store:     st,
		Workspace: ws,
		Verifier:  verify.New(),
		Agents:    agent.NewRouter(),
		OnStep: func(r orchestrator.Run) {
			printStep(stdout, r)
		},
	}
}

func exitCodeForRun(r orchestrator.Run, err error, stderr io.Writer) int {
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

func cmdStatus(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	id, repoDir, ok := parseIDFlag("status", args, false, stderr)
	if !ok {
		return 2
	}
	_, st, err := openEnv(ctx, repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice status: %v\n", err)
		return 2
	}

	if id != "" {
		r, err := st.Load(ctx, id)
		if err != nil {
			fmt.Fprintf(stderr, "sluice status: %v\n", err)
			return 2
		}
		printRunDetail(stdout, r)
		return 0
	}

	runs, err := st.List(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "sluice status: %v\n", err)
		return 2
	}
	printRunTable(stdout, runs)
	return 0
}

func cmdLand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	id, repoDir, ok := parseIDFlag("land", args, true, stderr)
	if !ok {
		return 2
	}
	ws, st, err := openEnv(ctx, repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice land: %v\n", err)
		return 2
	}
	r, err := st.Load(ctx, id)
	if err != nil {
		fmt.Fprintf(stderr, "sluice land: %v\n", err)
		return 2
	}
	if r.Status != orchestrator.StatusNeedsHuman {
		fmt.Fprintf(stderr, "sluice land: run %q has status %q, must be %q\n", id, r.Status, orchestrator.StatusNeedsHuman)
		return 2
	}
	if r.WorktreeDir != "" {
		if err := ws.Remove(ctx, r.WorktreeDir, false, r.Branch); err != nil {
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
	id, repoDir, ok := parseIDFlag("drop", args, true, stderr)
	if !ok {
		return 2
	}
	ws, st, err := openEnv(ctx, repoDir)
	if err != nil {
		fmt.Fprintf(stderr, "sluice drop: %v\n", err)
		return 2
	}
	r, err := st.Load(ctx, id)
	if err != nil {
		fmt.Fprintf(stderr, "sluice drop: %v\n", err)
		return 2
	}
	if r.Status == orchestrator.StatusLanded || r.Status == orchestrator.StatusDropped {
		fmt.Fprintf(stderr, "sluice drop: run %q is already %q\n", id, r.Status)
		return 2
	}
	if r.WorktreeDir != "" {
		if err := ws.Remove(ctx, r.WorktreeDir, true, r.Branch); err != nil {
			fmt.Fprintf(stderr, "sluice drop: %v\n", err)
			return 2
		}
	}
	r.Status = orchestrator.StatusDropped
	r.UpdatedAt = time.Now().UTC()
	if err := st.Save(ctx, r); err != nil {
		fmt.Fprintf(stderr, "sluice drop: %v\n", err)
		return 2
	}
	fmt.Fprintf(stdout, "[%s] dropped\n", r.ID)
	return 0
}

func parseIDFlag(sub string, args []string, requireID bool, stderr io.Writer) (id, repoDir string, ok bool) {
	fs := flag.NewFlagSet(sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", ".", "repository path")
	if err := fs.Parse(reorderFlags(args)); err != nil {
		return "", "", false
	}
	if (requireID && fs.NArg() != 1) || (!requireID && fs.NArg() > 1) {
		if requireID {
			fmt.Fprintf(stderr, "usage: sluice %s <id> [-repo <dir>]\n", sub)
		} else {
			fmt.Fprintf(stderr, "usage: sluice %s [<id>] [-repo <dir>]\n", sub)
		}
		return "", "", false
	}
	if fs.NArg() == 1 {
		id = fs.Arg(0)
	}
	return id, *repo, true
}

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

func printStep(w io.Writer, r orchestrator.Run) {
	maxAtt := r.Config.MaxAttempts
	switch r.Status {
	case orchestrator.StatusQueued:
		fmt.Fprintf(w, "[%s] queued\n", r.ID)
	case orchestrator.StatusWriting:
		detail := fmt.Sprintf("branch %s", r.Branch)
		if r.Attempt > 1 && len(r.Attempts) > 0 {
			prev := r.Attempts[len(r.Attempts)-1]
			if prev.Review != nil {
				detail = "reviewer requested revision"
			} else {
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
	_ = tw.Flush()
}

func printRunDetail(w io.Writer, r orchestrator.Run) {
	fmt.Fprintf(w, "Run:      %s\nStatus:   %s\nBranch:   %s (%s..%s)\nAttempt:  %d/%d\nGoal:     %s\n",
		r.ID, r.Status, r.Branch, shortSHA(r.BaseSHA), shortSHA(r.HeadSHA), r.Attempt, r.Config.MaxAttempts, r.Task.Goal)
	if r.Status == orchestrator.StatusHalted {
		fmt.Fprintf(w, "Halted:   %s at %s — %s\n", r.HaltKind, r.LastStage, r.HaltReason)
	}
	for _, att := range r.Attempts {
		fmt.Fprintf(w, "\nAttempt %d (commit %s):\n", att.Number, shortSHA(att.CommitSHA))
		if len(att.ChangedFiles) > 0 {
			fmt.Fprintf(w, "  changed:    %s\n", strings.Join(att.ChangedFiles, ", "))
		}
		if len(att.MaskViolations) > 0 {
			fmt.Fprintf(w, "  violations: %s\n", strings.Join(att.MaskViolations, ", "))
		}
		if att.Verify != nil {
			fmt.Fprintf(w, "  verify:     green=%t (%d command(s))\n", att.Verify.Green, len(att.Verify.Commands))
		}
		if att.Review != nil {
			fmt.Fprintf(w, "  review:     %s by %s/%s (%d kept, %d dropped)\n",
				att.Review.Decision, att.Review.Vendor, att.Review.Model, len(att.Review.Kept), len(att.Review.Dropped))
			for _, f := range att.Review.Kept {
				fmt.Fprintf(w, "    - %s:%d %s\n", f.Path, f.Line, f.Claim)
			}
		}
	}
	if len(r.NotChecked) > 0 {
		fmt.Fprintf(w, "\nNot checked: %s\n", strings.Join(r.NotChecked, "; "))
	}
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
