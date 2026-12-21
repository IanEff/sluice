package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ianeff/sluice/internal/config"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
)

// Saves of an approved one-attempt run, in order. A sluice that stops at save N
// has done the work leading to it and recorded none of it.
const (
	saveProvisioned = iota + 2
	saveBaselined
	saveCheckpoint
	saveVerified
	saveReviewed
)

func TestCLIResumeAfterLostSave_Success(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		lost        int
		wantResumes int
		wantReviews int
	}{
		"resume when the provision was not saved adopts it":                        {saveProvisioned, 1, 1},
		"resume when the baseline was not saved runs it again":                     {saveBaselined, 1, 1},
		"resume when the checkpoint was not saved adopts it without a writer turn": {saveCheckpoint, 1, 1},
		"resume when the verify result was not saved runs the floor again":         {saveVerified, 1, 1},
		"resume when the verdict was not saved asks before reviewing again":        {saveReviewed, 2, 2},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := interruptRun(t, tc.lost)
			var out string
			for i := range tc.wantResumes {
				var code int
				code, out = f.sluice(t, "resume", "job")
				want := 2
				if i == tc.wantResumes-1 {
					want = 0
				}
				if code != want {
					t.Fatalf("resume %d code = %d, want %d:\n%s", i+1, code, want, out)
				}
				if got := f.turns(t, "reviewer"); want == 2 && got != 1 {
					t.Fatalf("reviewer turns after the first resume = %d, want 1:\n%s", got, out)
				}
			}
			if got := f.turns(t, "writer"); got != 1 {
				t.Errorf("writer turns = %d, want 1:\n%s", got, out)
			}
			if got := f.turns(t, "reviewer"); got != tc.wantReviews {
				t.Errorf("reviewer turns = %d, want %d", got, tc.wantReviews)
			}
			r := f.load(t)
			if got := gitOutput(t, f.repo, "rev-list", "--count", "main..sluice/job"); got != "1" {
				t.Errorf("commits on the branch = %s, want 1", got)
			}
			if tip := gitOutput(t, f.repo, "rev-parse", "sluice/job"); r.HeadSHA != tip {
				t.Errorf("HeadSHA = %s, want branch tip %s", r.HeadSHA, tip)
			}
			if len(r.Attempts) != 1 || r.Attempts[0].CommitSHA != r.HeadSHA {
				t.Errorf("attempts = %+v, want one holding the checkpoint", r.Attempts)
			}
		})
	}
}

func TestCLIResumeDivergedCheckpoint_Error(t *testing.T) {
	t.Parallel()

	const message = "sluice(job): attempt 1"
	commit := func(t *testing.T, dir, path, msg string) {
		writeText(t, filepath.Join(dir, path), "by hand\n")
		runGitCmd(t, dir, "add", "-A")
		runGitCmd(t, dir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", msg)
	}

	cases := map[string]struct {
		diverge func(t *testing.T, dir string)
		keep    string
	}{
		"resume when a further commit sits on the checkpoint stops and keeps it": {
			diverge: func(t *testing.T, dir string) { commit(t, dir, "mine.txt", "my own work") },
			keep:    "mine.txt",
		},
		"resume when the only commit is not the attempt's stops and keeps it": {
			diverge: func(t *testing.T, dir string) {
				runGitCmd(t, dir, "reset", "--hard", "main")
				commit(t, dir, "mine.txt", "my own work")
			},
			keep: "mine.txt",
		},
		"resume when the matching commit changes a protected path stops and keeps it": {
			diverge: func(t *testing.T, dir string) {
				runGitCmd(t, dir, "reset", "--hard", "main")
				commit(t, dir, ".github/ci.yml", message)
			},
			keep: ".github/ci.yml",
		},
		"resume when the checkpoint has an uncommitted file on top stops and keeps it": {
			diverge: func(t *testing.T, dir string) { writeText(t, filepath.Join(dir, "mine.txt"), "by hand\n") },
			keep:    "mine.txt",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := interruptRun(t, saveCheckpoint)
			dir := f.load(t).WorktreeDir
			tc.diverge(t, dir)
			tip := gitOutput(t, f.repo, "rev-parse", "sluice/job")

			// A second resume must not discard what the first one refused to.
			for range 2 {
				if code, out := f.sluice(t, "resume", "job"); code != 2 {
					t.Fatalf("resume code = %d, want 2:\n%s", code, out)
				}
			}
			if got := gitOutput(t, f.repo, "rev-parse", "sluice/job"); got != tip {
				t.Errorf("branch moved from %s to %s", tip, got)
			}
			if _, err := os.Stat(filepath.Join(dir, tc.keep)); err != nil {
				t.Errorf("%s was not kept: %v", tc.keep, err)
			}
			if r := f.load(t); r.Status != orchestrator.StatusHalted || r.HaltCategory != orchestrator.HaltWorkspace {
				t.Errorf("run = %s/%s, want halted/workspace", r.Status, r.HaltCategory)
			}
			if got := f.turns(t, "writer"); got != 1 {
				t.Errorf("writer turns = %d, want 1", got)
			}
		})
	}
}

func TestCLILandAndDropAfterFailedSave_Success(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		command    string
		wantStatus orchestrator.RunStatus
		wantBranch bool
	}{
		"land when its save failed finishes on the next call": {"land", orchestrator.StatusLanded, true},
		"drop when its save failed finishes on the next call": {"drop", orchestrator.StatusDropped, false},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := interruptRun(t, 0)
			dir := f.load(t).WorktreeDir
			f.failSaveOf(t, tc.command)
			if _, err := os.Stat(dir); err == nil {
				t.Fatalf("%s left the checkout behind", tc.command)
			}

			if code, out := f.sluice(t, tc.command, "job"); code != 0 {
				t.Fatalf("second %s code = %d, want 0:\n%s", tc.command, code, out)
			}
			if got := f.load(t).Status; got != tc.wantStatus {
				t.Errorf("status = %s, want %s", got, tc.wantStatus)
			}
			if got := gitOutput(t, f.repo, "branch", "--list", "sluice/job") != ""; got != tc.wantBranch {
				t.Errorf("branch exists = %t, want %t", got, tc.wantBranch)
			}
		})
	}
}

func TestCLILandAndDropAfterFailedSave_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		first  string
		change func(t *testing.T, repo string)
		then   string
	}{
		"land when a failed drop already deleted the branch refuses": {
			first:  "drop",
			change: func(*testing.T, string) {},
			then:   "land",
		},
		"drop when the branch was moved after a failed land refuses and keeps it": {
			first: "land",
			change: func(t *testing.T, repo string) {
				runGitCmd(t, repo, "branch", "-f", "sluice/job", "main")
			},
			then: "drop",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := interruptRun(t, 0)
			f.failSaveOf(t, tc.first)
			tc.change(t, f.repo)
			before := gitOutput(t, f.repo, "branch", "--list", "sluice/job")

			if code, out := f.sluice(t, tc.then, "job"); code != 2 {
				t.Fatalf("%s code = %d, want 2:\n%s", tc.then, code, out)
			}
			if got := gitOutput(t, f.repo, "branch", "--list", "sluice/job"); got != before {
				t.Errorf("branch list = %q, want %q", got, before)
			}
			if got := f.load(t).Status; got != orchestrator.StatusNeedsHuman {
				t.Errorf("status = %s, want needs_human", got)
			}
		})
	}
}

type interrupted struct{ repo, scratch string }

// interruptRun runs a task with a scripted agent on an engine whose store
// stops saving at save number lost, then leaves the run as a killed sluice
// would. Zero loses nothing.
func interruptRun(t *testing.T, lost int) interrupted {
	t.Helper()

	repo, scratch := initCLITestRepo(t)
	f := interrupted{repo: repo, scratch: scratch}
	agent := filepath.Join(scratch, "agent.sh")
	writeExec(t, agent, fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
echo turn >>"%s/$SLUICE_ROLE.turns"
if [ "$SLUICE_ROLE" = "writer" ]; then
  printf 'fixed\n' > answer.txt
else
  printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
fi
`, scratch))
	writeText(t, filepath.Join(repo, "sluice.toml"), fmt.Sprintf(`
verify            = [["true"]]
allow_unsandboxed = true
allow_same_vendor = true
[writer]
vendor = "fake"
model  = "fake-v1"
binary = %[1]q
[reviewer]
vendor = "fake"
model  = "fake-v1"
binary = %[1]q
`, agent))
	taskPath := filepath.Join(scratch, "job.toml")
	writeText(t, taskPath, `id = "job"`+"\n"+`goal = "Fix the answer."`+"\n")

	cfg, err := config.LoadConfig(filepath.Join(repo, "sluice.toml"))
	if err != nil {
		t.Fatal(err)
	}
	task, err := config.LoadTask(taskPath)
	if err != nil {
		t.Fatal(err)
	}
	ws, st, err := openEnv(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	eng, err := newEngine(ws, st, &out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if lost > 0 {
		eng.Store = &dyingStore{Store: st, lost: lost}
	}
	_, err = eng.StartNew(t.Context(), cfg, task)
	if lost == 0 && err != nil || lost > 0 && !errors.Is(err, errSaveLost) {
		t.Fatalf("StartNew() err = %v\n%s", err, out.String())
	}
	return f
}

var errSaveLost = errors.New("save lost")

type dyingStore struct {
	*store.Store
	saves, lost int
}

func (s *dyingStore) Save(ctx context.Context, r orchestrator.Run) error {
	s.saves++
	if s.saves >= s.lost {
		return errSaveLost
	}
	return s.Store.Save(ctx, r)
}

func (f interrupted) sluice(t *testing.T, command, id string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := run(t.Context(), []string{command, id, "-repo", f.repo}, &out, &out)
	return code, out.String()
}

// failSaveOf runs command with the run directory read-only, so its effects
// happen and the save that records them does not.
func (f interrupted) failSaveOf(t *testing.T, command string) {
	t.Helper()
	runs := filepath.Join(f.repo, ".git", "sluice", "runs")
	// The lock file must exist before the directory stops accepting new files.
	_, release, err := store.New(runs).Lock("job")
	if err != nil {
		t.Fatal(err)
	}
	release()
	dir := filepath.Join(runs, "job")
	chmod := func(mode os.FileMode) {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	chmod(0o500)
	code, out := f.sluice(t, command, "job")
	chmod(0o750)
	if code != 2 || !strings.Contains(out, "permission denied") {
		t.Fatalf("%s with a failing save: code = %d, want 2 and permission denied:\n%s", command, code, out)
	}
}

func (f interrupted) turns(t *testing.T, role string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.scratch, role+".turns"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "turn")
}

func (f interrupted) load(t *testing.T) orchestrator.Run {
	t.Helper()
	r, err := store.New(filepath.Join(f.repo, ".git", "sluice", "runs")).Load(t.Context(), "job")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v failed: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}
