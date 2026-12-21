package workspace_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/workspace"
)

// githooksEvents is every hook event githooks(5) documents, in its order.
var githooksEvents = []string{
	"applypatch-msg", "pre-applypatch", "post-applypatch",
	"pre-commit", "pre-merge-commit", "prepare-commit-msg", "commit-msg", "post-commit",
	"pre-rebase", "post-checkout", "post-merge", "pre-push",
	"pre-receive", "update", "proc-receive", "post-receive", "post-update",
	"reference-transaction", "receive-report", "push-to-checkout",
	"pre-auto-gc", "post-rewrite", "sendemail-validate", "fsmonitor-watchman",
	"p4-changelist", "p4-prepare-changelist", "p4-post-changelist", "p4-pre-submit",
	"post-index-change",
}

func TestGitHookEvents(t *testing.T) {
	t.Parallel()

	t.Run("Git commands when run by sluice disable every hook event githooks(5) documents", func(t *testing.T) {
		t.Parallel()
		if diff := cmp.Diff(githooksEvents, workspace.HookEventsForTest()); diff != "" {
			t.Errorf("disabled hook events (-want +got):\n%s", diff)
		}
	})
}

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
		for _, event := range githooksEvents {
			gitRun(t, repoDir, "config", "--add", "hook.sluice-test.event", event)
		}
		// Git before 2.54 has no config hooks and cannot find this one, and git
		// before 2.36 has no git hook at all; on such a git there is nothing for
		// sluice to suppress. The C locale keeps the messages matched in English.
		probe := exec.Command("git", "-C", repoDir, "hook", "run", "post-commit")
		probe.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
		if out, err := probe.CombinedOutput(); err != nil {
			if strings.Contains(string(out), "cannot find a hook named") || strings.Contains(string(out), "'hook' is not a git command") {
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
