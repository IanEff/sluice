package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestCLIDropStoppedDuringSetup_Success(t *testing.T) {
	t.Parallel()

	t.Run("drop when sluice stopped before saving the provision removes the clean branch and checkout", func(t *testing.T) {
		t.Parallel()

		f := interruptRun(t, saveProvisioned)
		if got := f.load(t).WorktreeDir; got != "" {
			t.Fatalf("record names checkout %q, want none", got)
		}
		dir := linkedCheckout(t, f.repo)

		code, out := f.sluice(t, "drop", "job")
		if code != 0 {
			t.Fatalf("drop code = %d, want 0:\n%s", code, out)
		}
		if strings.Contains(out, "Left in place") {
			t.Errorf("drop reported a leftover:\n%s", out)
		}
		if got := f.load(t).Status; got != orchestrator.StatusDropped {
			t.Errorf("status = %s, want dropped", got)
		}
		if got := gitOutput(t, f.repo, "branch", "--list", "sluice/job"); got != "" {
			t.Errorf("branch survived: %q", got)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Errorf("checkout %s survived: stat err = %v", dir, err)
		}
	})

	t.Run("drop when the run's checkout is recorded removes it even with an untracked file, as before", func(t *testing.T) {
		t.Parallel()

		f := interruptRun(t, 0)
		dir := f.load(t).WorktreeDir
		writeText(t, filepath.Join(dir, "note.txt"), "work\n")

		code, out := f.sluice(t, "drop", "job")
		if code != 0 {
			t.Fatalf("drop code = %d, want 0:\n%s", code, out)
		}
		if strings.Contains(out, "Left in place") {
			t.Errorf("drop reported a leftover:\n%s", out)
		}
		if got := gitOutput(t, f.repo, "branch", "--list", "sluice/job"); got != "" {
			t.Errorf("branch survived: %q", got)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Errorf("checkout %s survived: stat err = %v", dir, err)
		}
	})
}

func TestCLIDropStoppedDuringSetup_Leftover(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		leave func(t *testing.T, repo, dir string)
	}{
		"drop when the left branch has a commit of its own keeps it and reports it": {
			leave: func(t *testing.T, _, dir string) {
				runGitCmd(t, dir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "--allow-empty", "-m", "work")
			},
		},
		"drop when the left checkout has an untracked file keeps it and reports it": {
			leave: func(t *testing.T, _, dir string) {
				writeText(t, filepath.Join(dir, "note.txt"), "work\n")
			},
		},
		"drop when the left checkout is locked keeps it and reports it": {
			leave: func(t *testing.T, repo, dir string) {
				runGitCmd(t, repo, "worktree", "lock", dir)
			},
		},
		"drop when the left checkout is on another branch keeps it and reports it": {
			leave: func(t *testing.T, _, dir string) {
				runGitCmd(t, dir, "switch", "-q", "-c", "elsewhere")
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := interruptRun(t, saveProvisioned)
			dir := linkedCheckout(t, f.repo)
			tc.leave(t, f.repo, dir)
			branchBefore := gitOutput(t, f.repo, "for-each-ref", "--format=%(objectname)", "refs/heads/sluice/job")

			code, out := f.sluice(t, "drop", "job")
			if code != 0 {
				t.Fatalf("drop code = %d, want 0:\n%s", code, out)
			}
			if got := f.load(t).Status; got != orchestrator.StatusDropped {
				t.Errorf("status = %s, want dropped", got)
			}
			for _, want := range []string{"[job] dropped", "Left in place:", "git -C " + f.repo + " branch -D sluice/job"} {
				if !strings.Contains(out, want) {
					t.Errorf("drop output lacks %q:\n%s", want, out)
				}
			}
			if got := gitOutput(t, f.repo, "for-each-ref", "--format=%(objectname)", "refs/heads/sluice/job"); got != branchBefore {
				t.Errorf("branch sluice/job = %q after drop, want %q", got, branchBefore)
			}
			if _, err := os.Stat(filepath.Join(dir, "answer.txt")); err != nil {
				t.Errorf("drop disturbed the checkout it left: %v", err)
			}
		})
	}
}

// linkedCheckout returns the one checkout of repo besides repo itself.
func linkedCheckout(t *testing.T, repo string) string {
	t.Helper()
	var dirs []string
	for line := range strings.SplitSeq(gitOutput(t, repo, "worktree", "list", "--porcelain"), "\n") {
		if dir, ok := strings.CutPrefix(line, "worktree "); ok && dir != repo {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) != 1 {
		t.Fatalf("linked checkouts = %q, want exactly one", dirs)
	}
	return dirs[0]
}
