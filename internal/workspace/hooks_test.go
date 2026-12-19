package workspace_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestGitRepositoryHooks_Success(t *testing.T) {
	t.Parallel()

	t.Run("Workspace operations when the repository has hooks and an fsmonitor command run none of them", func(t *testing.T) {
		t.Parallel()

		repoDir, ws, _ := initRepo(t)
		ran := filepath.Join(t.TempDir(), "ran")
		hooks := t.TempDir()
		script := "#!/bin/sh\necho \"$0 $*\" >>'" + ran + "'\n"
		for _, name := range []string{
			"pre-commit", "prepare-commit-msg", "commit-msg", "post-commit",
			"post-checkout", "post-index-change", "reference-transaction", "pre-auto-gc",
			"fsmonitor",
		} {
			path := filepath.Join(hooks, name)
			writeFile(t, path, script)
			if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // G302: a test hook must be executable
				t.Fatal(err)
			}
		}
		gitRun(t, repoDir, "config", "core.hooksPath", hooks)
		gitRun(t, repoDir, "config", "core.fsmonitor", filepath.Join(hooks, "fsmonitor"))

		mask := orchestrator.WriterMask([]string{"internal/**"}, nil)
		dir, branch, _, err := ws.Provision(t.Context(), "fix", "main")
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "internal", "app.go"), "package app\n")
		sha, _, _, err := ws.FinalizeTurn(t.Context(), dir, mask, "checkpoint")
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "outside.txt"), "no\n")
		if _, _, _, err := ws.FinalizeTurn(t.Context(), dir, mask, "checkpoint"); err != nil {
			t.Fatal(err)
		}
		if err := ws.ResetTo(t.Context(), dir, sha); err != nil {
			t.Fatal(err)
		}
		if err := ws.Remove(t.Context(), dir, true, branch); err != nil {
			t.Fatal(err)
		}

		got, err := os.ReadFile(ran) //nolint:gosec // G304: test-owned path
		if !os.IsNotExist(err) {
			t.Errorf("repository hooks ran (err = %v):\n%s", err, got)
		}
	})
}
