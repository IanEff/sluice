package workspace_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func TestGitConfigHooks_Success(t *testing.T) {
	t.Parallel()

	t.Run("Workspace operations when the repository configures hook.<name>.command hooks run none of them", func(t *testing.T) {
		t.Parallel()

		repoDir, ws, _ := initRepo(t)
		ran := filepath.Join(t.TempDir(), "ran")
		gitRun(t, repoDir, "config", "hook.sluice-test.command", "echo config-hook >>'"+ran+"'")
		for _, event := range []string{
			"pre-commit", "prepare-commit-msg", "commit-msg", "post-commit",
			"post-checkout", "post-index-change", "reference-transaction", "pre-auto-gc",
		} {
			gitRun(t, repoDir, "config", "--add", "hook.sluice-test.event", event)
		}
		// Git before 2.54 has no config hooks and cannot find this one; on
		// such a git there is nothing for sluice to suppress.
		if out, err := exec.Command("git", "-C", repoDir, "hook", "run", "post-commit").CombinedOutput(); err != nil {
			if strings.Contains(string(out), "cannot find a hook named") {
				t.Skipf("this git does not support hook.<name>.command config hooks: %s", strings.TrimSpace(string(out)))
			}
			t.Fatalf("git hook run post-commit: %v\n%s", err, out)
		}
		if _, err := os.Stat(ran); err != nil {
			t.Fatalf("git hook run post-commit did not run the configured hook: %v", err)
		}
		if err := os.Remove(ran); err != nil {
			t.Fatal(err)
		}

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
		if _, _, _, err := ws.Provision(t.Context(), "stopped", "main"); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.RemoveUnrecorded(t.Context(), "stopped", "main"); err != nil {
			t.Fatal(err)
		}

		got, err := os.ReadFile(ran) //nolint:gosec // G304: test-owned path
		if !os.IsNotExist(err) {
			t.Errorf("config hooks ran (err = %v):\n%s", err, got)
		}
	})
}
