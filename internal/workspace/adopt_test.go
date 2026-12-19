package workspace_test

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/ianeff/sluice/internal/workspace"
)

// Each case starts from what a sluice killed between provisioning and saving
// the run could leave behind, then provisions the same id again.
func TestGitProvisionRecover_Success(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		leave func(t *testing.T, ws *workspace.Git, dir string)
	}{
		"Provision when an untouched checkout already matches adopts it": {
			leave: func(*testing.T, *workspace.Git, string) {},
		},
		"Provision when only the branch was created adds the missing checkout": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				gitRun(t, ws.RepoRoot(), "worktree", "remove", dir)
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, ws, baseSHA := initRepo(t)
			dir, _, _, err := ws.Provision(t.Context(), "fix", "main")
			if err != nil {
				t.Fatal(err)
			}
			tc.leave(t, ws, dir)

			gotDir, branch, gotSHA, err := ws.Provision(t.Context(), "fix", "main")
			if err != nil {
				t.Fatalf("Provision() unexpected err: %v", err)
			}
			if gotDir != dir || branch != "sluice/fix" || gotSHA != baseSHA {
				t.Errorf("Provision() = (%q, %q, %q), want (%q, sluice/fix, %q)", gotDir, branch, gotSHA, dir, baseSHA)
			}
			if _, err := os.Stat(filepath.Join(gotDir, "internal", "app.go")); err != nil {
				t.Errorf("checkout is incomplete: %v", err)
			}
		})
	}
}

func TestGitProvisionRecover_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		leave func(t *testing.T, ws *workspace.Git, dir string)
		// keep is a path, relative to the checkout, that must survive.
		keep string
	}{
		"Provision when the checkout has an untracked file refuses and keeps it": {
			leave: func(t *testing.T, _ *workspace.Git, dir string) {
				writeFile(t, filepath.Join(dir, "note.txt"), "work\n")
			},
			keep: "note.txt",
		},
		"Provision when the checkout has an ignored file refuses and keeps it": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				writeFile(t, filepath.Join(ws.CommonDir(), "info", "exclude"), "*.log\n")
				writeFile(t, filepath.Join(dir, "run.log"), "work\n")
			},
			keep: "run.log",
		},
		"Provision when the checkout has a modified file refuses and keeps it": {
			leave: func(t *testing.T, _ *workspace.Git, dir string) {
				writeFile(t, filepath.Join(dir, "internal", "app.go"), "package app\n")
			},
			keep: "internal/app.go",
		},
		"Provision when the branch has a commit of its own refuses": {
			leave: func(t *testing.T, _ *workspace.Git, dir string) {
				gitRun(t, dir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "--allow-empty", "-m", "work")
			},
			keep: "internal/app.go",
		},
		"Provision when the base branch has moved on refuses": {
			leave: func(t *testing.T, ws *workspace.Git, _ string) {
				gitRun(t, ws.RepoRoot(), "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "--allow-empty", "-m", "newer")
			},
			keep: "internal/app.go",
		},
		"Provision when the checkout is locked refuses": {
			leave: func(t *testing.T, ws *workspace.Git, dir string) {
				gitRun(t, ws.RepoRoot(), "worktree", "lock", dir)
			},
			keep: "internal/app.go",
		},
		"Provision when the checkout is on another branch refuses": {
			leave: func(t *testing.T, _ *workspace.Git, dir string) {
				gitRun(t, dir, "switch", "-q", "-c", "elsewhere")
			},
			keep: "internal/app.go",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, ws, _ := initRepo(t)
			dir, _, _, err := ws.Provision(t.Context(), "fix", "main")
			if err != nil {
				t.Fatal(err)
			}
			tc.leave(t, ws, dir)

			if _, _, _, err := ws.Provision(t.Context(), "fix", "main"); err == nil {
				t.Fatal("Provision() err = nil, want a refusal")
			}
			if _, err := os.Stat(filepath.Join(dir, tc.keep)); err != nil {
				t.Errorf("refusal disturbed the checkout: %v", err)
			}
			gitRun(t, ws.RepoRoot(), "rev-parse", "--verify", "refs/heads/sluice/fix")
		})
	}
}

func TestGitProvisionCanceled_Error(t *testing.T) {
	t.Parallel()

	t.Run("Provision when canceled during checkout leaves no branch or checkout", func(t *testing.T) {
		t.Parallel()

		repoDir, ws, _ := initRepo(t)
		started := filepath.Join(t.TempDir(), "started")
		if err := syscall.Mkfifo(started, 0o600); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(repoDir, ".gitattributes"), "*.go filter=slow\n")
		gitRun(t, repoDir, "add", "-A")
		gitRun(t, repoDir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "slow")
		probe, _, _, err := ws.Provision(t.Context(), "probe", "main")
		if err != nil {
			t.Fatal(err)
		}
		// The filter blocks on the FIFO until the test reads it, so the
		// cancel lands while git is checking out.
		gitRun(t, repoDir, "config", "filter.slow.smudge", "echo >'"+started+"'; sleep 1; cat")

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, _, _, err := ws.Provision(ctx, "stopped", "main")
			done <- err
		}()
		if _, err := os.ReadFile(started); err != nil {
			t.Fatal(err)
		}
		cancel()

		if err := <-done; err == nil {
			t.Fatal("Provision() err = nil, want cancellation")
		}
		assertNoBranch(t, repoDir, "sluice/stopped")
		if _, err := os.Stat(filepath.Join(filepath.Dir(probe), "stopped")); !os.IsNotExist(err) {
			t.Errorf("canceled checkout survived: stat err = %v", err)
		}
	})
}
