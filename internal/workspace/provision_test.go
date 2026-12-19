package workspace_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/workspace"
)

func TestGitProvisionCheckoutDir_Success(t *testing.T) {
	t.Parallel()

	t.Run("Provision when the repository was deleted and recreated at the same path uses a new checkout directory", func(t *testing.T) {
		t.Parallel()

		repoDir := filepath.Join(resolvedTempDir(t), "repo")
		first, _, _, err := initRepoAt(t, repoDir).Provision(t.Context(), "fix-add", "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(repoDir); err != nil {
			t.Fatal(err)
		}

		second, _, _, err := initRepoAt(t, repoDir).Provision(t.Context(), "fix-add", "main")
		if err != nil {
			t.Fatalf("Provision() in the recreated repository unexpected err: %v", err)
		}
		if first == second {
			t.Errorf("recreated repository reused checkout directory %q", first)
		}
	})

	t.Run("Provision when a repository directory is copied with its .git keeps the copy in its own checkout directory", func(t *testing.T) {
		t.Parallel()

		root := resolvedTempDir(t)
		original := initRepoAt(t, filepath.Join(root, "a", "repo"))
		first, _, _, err := original.Provision(t.Context(), "one", "main")
		if err != nil {
			t.Fatal(err)
		}
		copyDir := filepath.Join(root, "b", "repo")
		if err := os.CopyFS(copyDir, os.DirFS(original.RepoRoot())); err != nil {
			t.Fatal(err)
		}
		copied, err := workspace.Open(t.Context(), copyDir)
		if err != nil {
			t.Fatal(err)
		}

		second, _, _, err := copied.Provision(t.Context(), "two", "main")
		if err != nil {
			t.Fatalf("Provision() in the copy unexpected err: %v", err)
		}
		if filepath.Dir(first) == filepath.Dir(second) {
			t.Errorf("copy shares checkout directory %q with its original", filepath.Dir(first))
		}
	})

	t.Run("Provision when several first runs race puts every checkout under one repository directory", func(t *testing.T) {
		t.Parallel()

		_, ws, _ := initRepo(t)
		ids := []string{"a", "b", "c", "d", "e", "f"}
		dirs := make([]string, len(ids))
		errs := make([]error, len(ids))
		var wg sync.WaitGroup
		for i, id := range ids {
			wg.Go(func() {
				dirs[i], _, _, errs[i] = workspace.New(ws.RepoRoot(), ws.CommonDir()).Provision(t.Context(), id, "main")
			})
		}
		wg.Wait()

		if err := errors.Join(errs...); err != nil {
			t.Fatalf("Provision() unexpected err: %v", err)
		}
		for _, dir := range dirs[1:] {
			if filepath.Dir(dir) != filepath.Dir(dirs[0]) {
				t.Errorf("checkouts split across %q and %q", filepath.Dir(dirs[0]), filepath.Dir(dir))
			}
		}
	})
}

func TestGitProvisionCleanup_Error(t *testing.T) {
	t.Parallel()

	t.Run("Provision when the checkout directory is occupied leaves the directory and no branch", func(t *testing.T) {
		t.Parallel()

		_, ws, _ := initRepo(t)
		probe, _, _, err := ws.Provision(t.Context(), "probe", "main")
		if err != nil {
			t.Fatal(err)
		}
		occupant := filepath.Join(filepath.Dir(probe), "taken", "keep.txt")
		writeFile(t, occupant, "keep\n")

		if _, _, _, err := ws.Provision(t.Context(), "taken", "main"); err == nil {
			t.Fatal("Provision() err = nil, want an occupied-directory error")
		}
		assertNoBranch(t, ws.RepoRoot(), "sluice/taken")
		if _, err := os.Stat(occupant); err != nil {
			t.Errorf("Provision() disturbed the existing directory: %v", err)
		}
	})

	t.Run("Provision when a post-checkout hook fails leaves no branch or checkout and can be retried", func(t *testing.T) {
		t.Parallel()

		_, ws, _ := initRepo(t)
		probe, _, _, err := ws.Provision(t.Context(), "probe", "main")
		if err != nil {
			t.Fatal(err)
		}
		hooks := t.TempDir()
		hook := filepath.Join(hooks, "post-checkout")
		writeFile(t, hook, "#!/bin/sh\nexit 1\n")
		if err := os.Chmod(hook, 0o700); err != nil { //nolint:gosec // G302: a test hook must be executable
			t.Fatal(err)
		}
		gitRun(t, ws.RepoRoot(), "config", "core.hooksPath", hooks)

		if _, _, _, err := ws.Provision(t.Context(), "hooked", "main"); err == nil {
			t.Fatal("Provision() err = nil, want the hook failure")
		}
		assertNoBranch(t, ws.RepoRoot(), "sluice/hooked")
		if _, err := os.Stat(filepath.Join(filepath.Dir(probe), "hooked")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("failed checkout survived: stat err = %v", err)
		}

		if err := os.Remove(hook); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := ws.Provision(t.Context(), "hooked", "main"); err != nil {
			t.Errorf("Provision() retry unexpected err: %v", err)
		}
	})

	t.Run("Provision when the branch already exists leaves that branch in place", func(t *testing.T) {
		t.Parallel()

		repoDir, ws, _ := initRepo(t)
		gitRun(t, repoDir, "branch", "sluice/mine")

		if _, _, _, err := ws.Provision(t.Context(), "mine", "main"); err == nil {
			t.Fatal("Provision() err = nil, want a branch-exists error")
		}
		gitRun(t, repoDir, "rev-parse", "--verify", "refs/heads/sluice/mine")
	})

	t.Run("Provision when the stored repository ID is malformed returns ErrInvalidConfig", func(t *testing.T) {
		t.Parallel()

		_, ws, _ := initRepo(t)
		writeFile(t, filepath.Join(ws.CommonDir(), "sluice", "repo-id"), "\n")

		_, _, _, err := ws.Provision(t.Context(), "fix-add", "main")
		if !errors.Is(err, orchestrator.ErrInvalidConfig) {
			t.Errorf("Provision() err = %v, want ErrInvalidConfig", err)
		}
		assertNoBranch(t, ws.RepoRoot(), "sluice/fix-add")
	})
}

func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func assertNoBranch(t *testing.T, repoDir, branch string) {
	t.Helper()
	if err := exec.Command("git", "-C", repoDir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run(); err == nil {
		t.Errorf("branch %s was left behind", branch)
	}
}
