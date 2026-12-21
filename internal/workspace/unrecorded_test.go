package workspace_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ianeff/sluice/internal/workspace"
)

// Each case starts from what a sluice killed after provisioning, and before
// saving that it had, leaves behind; the run record names no checkout.
func TestGitRemoveUnrecorded_Success(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		leave func(t *testing.T, ws *workspace.Git, dir string)
	}{
		"RemoveUnrecorded when an untouched checkout and its branch were left removes both": {
			leave: func(*testing.T, *workspace.Git, string) {},
		},
		"RemoveUnrecorded when only the branch was left at the base commit deletes it": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				gitRun(t, ws.RepoRoot(), "worktree", "remove", dir)
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			repoDir, ws, _ := initRepo(t)
			other, _, _, err := ws.Provision(t.Context(), "other", "main")
			if err != nil {
				t.Fatal(err)
			}
			dir, _, _, err := ws.Provision(t.Context(), "fix", "main")
			if err != nil {
				t.Fatal(err)
			}
			tc.leave(t, ws, dir)

			left, err := ws.RemoveUnrecorded(t.Context(), "fix", "main")
			if err != nil {
				t.Fatalf("RemoveUnrecorded() unexpected err: %v", err)
			}
			if left != nil {
				t.Errorf("RemoveUnrecorded() left %+v, want nothing left", *left)
			}
			assertNoBranch(t, repoDir, "sluice/fix")
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Errorf("checkout %s survived: stat err = %v", dir, err)
			}
			gitRun(t, repoDir, "rev-parse", "--verify", "refs/heads/sluice/other")
			if _, err := os.Stat(filepath.Join(other, "internal", "app.go")); err != nil {
				t.Errorf("another run's checkout was disturbed: %v", err)
			}
		})
	}

	t.Run("RemoveUnrecorded when nothing was provisioned for the id leaves nothing and changes nothing", func(t *testing.T) {
		t.Parallel()

		repoDir, ws, _ := initRepo(t)
		other, _, _, err := ws.Provision(t.Context(), "other", "main")
		if err != nil {
			t.Fatal(err)
		}

		left, err := ws.RemoveUnrecorded(t.Context(), "fix", "main")
		if err != nil {
			t.Fatalf("RemoveUnrecorded() unexpected err: %v", err)
		}
		if left != nil {
			t.Errorf("RemoveUnrecorded() left %+v, want nothing left", *left)
		}
		gitRun(t, repoDir, "rev-parse", "--verify", "refs/heads/sluice/other")
		if _, err := os.Stat(other); err != nil {
			t.Errorf("another run's checkout was disturbed: %v", err)
		}
	})
}

func TestGitRemoveUnrecorded_Leftover(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		leave func(t *testing.T, ws *workspace.Git, dir string)
		// keep is a path, relative to the checkout, that must survive.
		keep string
	}{
		"RemoveUnrecorded when the branch has a commit of its own leaves both and says why": {
			leave: func(t *testing.T, _ *workspace.Git, dir string) {
				gitRun(t, dir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "--allow-empty", "-m", "work")
			},
			keep: "internal/app.go",
		},
		"RemoveUnrecorded when the branch alone has a commit of its own leaves it and says why": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				gitRun(t, dir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "--allow-empty", "-m", "work")
				gitRun(t, ws.RepoRoot(), "worktree", "remove", dir)
			},
		},
		"RemoveUnrecorded when the checkout has an untracked file leaves both and says why": {
			leave: func(t *testing.T, _ *workspace.Git, dir string) {
				writeFile(t, filepath.Join(dir, "note.txt"), "work\n")
			},
			keep: "note.txt",
		},
		"RemoveUnrecorded when the checkout has an ignored file leaves both and says why": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				writeFile(t, filepath.Join(ws.CommonDir(), "info", "exclude"), "*.log\n")
				writeFile(t, filepath.Join(dir, "run.log"), "work\n")
			},
			keep: "run.log",
		},
		"RemoveUnrecorded when the checkout has a modified file leaves both and says why": {
			leave: func(t *testing.T, _ *workspace.Git, dir string) {
				writeFile(t, filepath.Join(dir, "internal", "app.go"), "package app\n")
			},
			keep: "internal/app.go",
		},
		"RemoveUnrecorded when the checkout is locked leaves both and says why": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				gitRun(t, ws.RepoRoot(), "worktree", "lock", dir)
			},
			keep: "internal/app.go",
		},
		"RemoveUnrecorded when the checkout is on another branch leaves both and says why": {
			leave: func(t *testing.T, _ *workspace.Git, dir string) {
				gitRun(t, dir, "switch", "-q", "-c", "elsewhere")
			},
			keep: "internal/app.go",
		},
		"RemoveUnrecorded when the base branch moved on and no base commit is recorded leaves both and says why": {
			leave: func(t *testing.T, ws *workspace.Git, _ string) {
				gitRun(t, ws.RepoRoot(), "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "--allow-empty", "-m", "newer")
			},
			keep: "internal/app.go",
		},
		"RemoveUnrecorded when the branch is checked out at another path leaves both and says why": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				gitRun(t, ws.RepoRoot(), "worktree", "remove", dir)
				gitRun(t, ws.RepoRoot(), "worktree", "add", "-q", filepath.Join(t.TempDir(), "elsewhere"), "sluice/fix")
			},
		},
		"RemoveUnrecorded when the main checkout has the branch checked out leaves both and says why": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				gitRun(t, ws.RepoRoot(), "worktree", "remove", dir)
				gitRun(t, ws.RepoRoot(), "switch", "-q", "sluice/fix")
			},
		},
		"RemoveUnrecorded when the checkout path holds a directory that is not a checkout leaves it and says why": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				gitRun(t, ws.RepoRoot(), "worktree", "remove", dir)
				writeFile(t, filepath.Join(dir, "keep.txt"), "keep\n")
			},
			keep: "keep.txt",
		},
		"RemoveUnrecorded when the checkout path holds a directory and there is no branch leaves it and says why": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				gitRun(t, ws.RepoRoot(), "worktree", "remove", dir)
				gitRun(t, ws.RepoRoot(), "branch", "-D", "sluice/fix")
				writeFile(t, filepath.Join(dir, "keep.txt"), "keep\n")
			},
			keep: "keep.txt",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			repoDir, ws, _ := initRepo(t)
			dir, _, _, err := ws.Provision(t.Context(), "fix", "main")
			if err != nil {
				t.Fatal(err)
			}
			tc.leave(t, ws, dir)
			branchBefore := gitOutputOrEmpty(repoDir, "for-each-ref", "--format=%(objectname)", "refs/heads/sluice/fix")

			left, err := ws.RemoveUnrecorded(t.Context(), "fix", "main")
			if err != nil {
				t.Fatalf("RemoveUnrecorded() unexpected err: %v", err)
			}
			if left == nil || left.Why == "" || len(left.Commands) == 0 {
				t.Fatalf("RemoveUnrecorded() left = %+v, want a reason and the commands that remove it", left)
			}
			if tc.keep != "" {
				if _, err := os.Stat(filepath.Join(dir, tc.keep)); err != nil {
					t.Errorf("RemoveUnrecorded() disturbed what it left: %v", err)
				}
			}
			if got := gitOutputOrEmpty(repoDir, "for-each-ref", "--format=%(objectname)", "refs/heads/sluice/fix"); got != branchBefore {
				t.Errorf("branch sluice/fix = %q after RemoveUnrecorded, want %q", got, branchBefore)
			}

			// The commands it reports must be the ones that finish the job.
			for _, c := range left.Commands {
				if out, err := exec.Command("sh", "-c", c).CombinedOutput(); err != nil { //nolint:gosec // G204: command lines built by the code under test over test-owned paths
					t.Fatalf("reported command %q failed: %v\n%s", c, err, out)
				}
			}
			assertNoBranch(t, repoDir, "sluice/fix")
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Errorf("reported commands left %s behind: stat err = %v", dir, err)
			}
		})
	}
}

func gitOutputOrEmpty(dir string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
