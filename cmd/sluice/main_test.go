package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
)

func TestCLIHelp_Success(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		args       []string
		wantSubstr string
	}{
		"run when invoked with -h writes top-level help and exits 0": {
			args:       []string{"-h"},
			wantSubstr: "sluice — vendor-neutral coding-agent orchestrator",
		},
		"run when invoked with help command writes top-level exit code table and exits 0": {
			args:       []string{"help"},
			wantSubstr: "Exit Codes:",
		},
		"run when invoked with help run documents -task flag and exits 0": {
			args:       []string{"help", "run"},
			wantSubstr: "-task <path>",
		},
		"run when help run is requested shows the hashed checkout directory": {
			args:       []string{"help", "run"},
			wantSubstr: "sluice/worktrees/<repo>-<hash>/<id>",
		},
		"run when subcommand run receives -h writes run help to stdout and exits 0": {
			args:       []string{"run", "-h"},
			wantSubstr: "sluice run -task <task.toml>",
		},
		"run when subcommand status receives --help writes status help and exits 0": {
			args:       []string{"status", "--help"},
			wantSubstr: "sluice status [<id>]",
		},
		"run when subcommand resume receives -h writes resume help and exits 0": {
			args:       []string{"resume", "-h"},
			wantSubstr: "sluice resume <id>",
		},
		"run when subcommand land receives -h writes land help and exits 0": {
			args:       []string{"land", "-h"},
			wantSubstr: "sluice land <id>",
		},
		"run when subcommand drop receives -h writes drop help and exits 0": {
			args:       []string{"drop", "-h"},
			wantSubstr: "sluice drop <id>",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tc.args, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("run(%v) code = %d, want 0 (stderr=%s)", tc.args, code, stderr.String())
			}
			if stderr.Len() != 0 {
				t.Errorf("run(%v) unexpected stderr: %s", tc.args, stderr.String())
			}
			if !strings.Contains(stdout.String(), tc.wantSubstr) {
				t.Errorf("run(%v) stdout missing %q:\n%s", tc.args, tc.wantSubstr, stdout.String())
			}
		})
	}
}

func TestCLIUsage_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		args       []string
		wantStderr string
	}{
		"run when invoked with zero arguments writes usage to stderr and exits 2": {
			args:       nil,
			wantStderr: "Usage:",
		},
		"run when subcommand is unknown reports unknown subcommand and exits 2": {
			args:       []string{"check"},
			wantStderr: `unknown subcommand "check"`,
		},
		"run when help topic is unknown reports unknown command and exits 2": {
			args:       []string{"help", "check"},
			wantStderr: `unknown command "check"`,
		},
		"run when sluice run omits -task writes error and exits 2": {
			args:       []string{"run"},
			wantStderr: "-task <task.toml> is required",
		},
		"run when sluice land omits run ID writes land usage and exits 2": {
			args:       []string{"land"},
			wantStderr: "sluice land <id>",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tc.args, &stdout, &stderr)
			if code != 2 {
				t.Fatalf("run(%v) code = %d, want 2", tc.args, code)
			}
			if !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("run(%v) stderr missing %q:\n%s", tc.args, tc.wantStderr, stderr.String())
			}
		})
	}
}

func TestCLIRepairBackpressureLandAndDrop(t *testing.T) {
	t.Parallel()

	repoDir, scratchDir := initCLITestRepo(t)

	agentScript := filepath.Join(scratchDir, "repair-agent.sh")
	writeExec(t, agentScript, `#!/bin/sh
set -eu
prompt="$(cat)"
if [ "$SLUICE_ROLE" = "writer" ]; then
  if [ "$SLUICE_ATTEMPT" = "1" ]; then
    printf 'wrong\n' > answer.txt
  else
    printf '%s' "$prompt" | grep -q "REPAIR REQUIRED"
    printf 'fixed\n' > answer.txt
  fi
elif [ "$SLUICE_ROLE" = "reviewer" ]; then
  printf '{"verdict":"approve","access":"sufficient","findings":[{"path":"answer.txt","line":1,"quote":"fixed","claim":"verified output","blocking":false},{"path":"answer.txt","line":99,"quote":"ghost","claim":"hallucinated line","blocking":false}],"not_checked":["live network"]}\n'
fi
`)

	cfgPath := filepath.Join(repoDir, "sluice.toml")
	writeText(t, cfgPath, fmt.Sprintf(`
base_branch       = "main"
verify            = [["sh", "-c", "grep -q '^fixed$' answer.txt"]]
allow_unsandboxed = true
allow_same_vendor = true
max_attempts      = 2
max_needs_human   = 1

[writer]
vendor = "fake"
model  = "fake-v1"
binary = %q

[reviewer]
vendor = "fake"
model  = "fake-v1"
binary = %q
`, agentScript, agentScript))

	task1 := filepath.Join(scratchDir, "task1.toml")
	writeText(t, task1, `
id            = "fix-answer"
goal          = "Write fixed into answer.txt."
allowed_paths = ["answer.txt"]
allow_red_base = true
`)

	task2 := filepath.Join(scratchDir, "task2.toml")
	writeText(t, task2, `
id            = "second-task"
goal          = "Second run gated by max_needs_human=1."
allowed_paths = ["answer.txt"]
allow_red_base = true
`)

	// 1. Run task1: attempt 1 fails verify, attempt 2 repairs, reviewer approves -> exit 0.
	var out, errBuf bytes.Buffer
	if code := run(t.Context(), []string{"run", "-task", task1, "-repo", repoDir}, &out, &errBuf); code != 0 {
		t.Fatalf("sluice run task1 code = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, out.String(), errBuf.String())
	}
	for _, wantLine := range []string{
		"[fix-answer] queued",
		"verify failed -> retrying writer",
		"needs_human ready on branch sluice/fix-answer",
	} {
		if !strings.Contains(out.String(), wantLine) {
			t.Errorf("sluice run stdout missing %q:\n%s", wantLine, out.String())
		}
	}

	// 2. Inspect summary table and single-run detail (with positional <id> before -repo).
	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"status", "-repo", repoDir}, &out, &errBuf); code != 0 {
		t.Fatalf("sluice status code = %d, want 0: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "fix-answer") || !strings.Contains(out.String(), "needs_human") {
		t.Errorf("sluice status table missing run row:\n%s", out.String())
	}

	out.Reset()
	if code := run(t.Context(), []string{"status", "fix-answer", "-repo", repoDir}, &out, &errBuf); code != 0 {
		t.Fatalf("sluice status <id> code = %d, want 0: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "(1 kept, 1 dropped)") {
		t.Errorf("sluice status detail missing citation counts:\n%s", out.String())
	}

	// 3. Backpressure refuses task2 while fix-answer occupies 1/1 needs_human slot -> exit 2.
	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"run", "-task", task2, "-repo", repoDir}, &out, &errBuf); code != 2 {
		t.Fatalf("backpressure run code = %d, want 2", code)
	}
	if !strings.Contains(errBuf.String(), "human review queue at capacity") {
		t.Errorf("backpressure stderr = %q, want capacity message", errBuf.String())
	}

	// 4. Confirm the provisioned worktree lives under XDG_STATE_HOME (outside .git),
	// then land fix-answer: removes worktree, preserves branch sluice/fix-answer, frees slot.
	rec, err := store.New(filepath.Join(repoDir, ".git", "sluice", "runs")).Load(t.Context(), "fix-answer")
	if err != nil {
		t.Fatalf("load fix-answer run record: %v", err)
	}
	if strings.Contains(filepath.ToSlash(rec.WorktreeDir), "/.git/") {
		t.Errorf("WorktreeDir %q sits under .git", rec.WorktreeDir)
	}
	if _, err := os.Stat(rec.WorktreeDir); err != nil {
		t.Errorf("WorktreeDir %q missing before land: %v", rec.WorktreeDir, err)
	}

	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"land", "fix-answer", "-repo", repoDir}, &out, &errBuf); code != 0 {
		t.Fatalf("sluice land code = %d, want 0: %s", code, errBuf.String())
	}
	if _, err := os.Stat(rec.WorktreeDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("WorktreeDir %q survived land: err = %v", rec.WorktreeDir, err)
	}
	if err := exec.Command("git", "-C", repoDir, "rev-parse", "--verify", "sluice/fix-answer").Run(); err != nil {
		t.Errorf("branch sluice/fix-answer missing after land: %v", err)
	}

	// 5. Run task2 now succeeds; drop task2 deletes branch sluice/second-task.
	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"run", "-task", task2, "-repo", repoDir}, &out, &errBuf); code != 0 {
		t.Fatalf("sluice run task2 after land code = %d, want 0: %s", code, errBuf.String())
	}
	out.Reset()
	if code := run(t.Context(), []string{"drop", "second-task", "-repo", repoDir}, &out, &errBuf); code != 0 {
		t.Fatalf("sluice drop code = %d, want 0: %s", code, errBuf.String())
	}
	if err := exec.Command("git", "-C", repoDir, "rev-parse", "--verify", "sluice/second-task").Run(); err == nil {
		t.Errorf("branch sluice/second-task survived drop; want deleted")
	}
}

func TestCLIMaskVetoFailClosedAndResume(t *testing.T) {
	t.Parallel()

	t.Run("sluice run when writer violates FileMask reverts worktree and exits 1", func(t *testing.T) {
		t.Parallel()

		repoDir, scratchDir := initCLITestRepo(t)
		rogueScript := filepath.Join(scratchDir, "rogue.sh")
		writeExec(t, rogueScript, `#!/bin/sh
set -eu
mkdir -p .github
printf 'pwned\n' > .github/ci.yml
`)
		writeText(t, filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf(`
verify            = [["true"]]
allow_unsandboxed = true
allow_same_vendor = true
[writer]
vendor = "fake"
model  = "fake-v1"
binary = %q
[reviewer]
vendor = "fake"
model  = "fake-v1"
binary = %q
`, rogueScript, rogueScript))

		taskPath := filepath.Join(scratchDir, "rogue.toml")
		writeText(t, taskPath, `id = "rogue-run"`+"\n"+`goal = "Attempt protected write."`+"\n")

		var out, errBuf bytes.Buffer
		if code := run(t.Context(), []string{"run", "-task", taskPath, "-repo", repoDir}, &out, &errBuf); code != 1 {
			t.Fatalf("mask violation exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, out.String(), errBuf.String())
		}
		if !strings.Contains(out.String(), "writer violated FileMask") {
			t.Errorf("stdout missing FileMask halt reason:\n%s", out.String())
		}
	})

	t.Run("sluice run when reviewer emits malformed JSON fails closed with exit 2 and sluice resume recovers", func(t *testing.T) {
		t.Parallel()

		repoDir, scratchDir := initCLITestRepo(t)
		flagFile := filepath.Join(scratchDir, "reviewer-failed-once")
		flakyReviewer := filepath.Join(scratchDir, "flaky-reviewer.sh")
		writeExec(t, flakyReviewer, fmt.Sprintf(`#!/bin/sh
set -eu
if [ "$SLUICE_ROLE" = "writer" ]; then
  printf 'fixed\n' > answer.txt
  exit 0
fi
if [ ! -f %q ]; then
  touch %q
  printf 'not valid json at all\n'
  exit 0
fi
printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
`, flagFile, flagFile))

		writeText(t, filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf(`
verify            = [["true"]]
allow_unsandboxed = true
allow_same_vendor = true
[writer]
vendor = "fake"
model  = "fake-v1"
binary = %q
[reviewer]
vendor = "fake"
model  = "fake-v1"
binary = %q
`, flakyReviewer, flakyReviewer))

		taskPath := filepath.Join(scratchDir, "resume.toml")
		writeText(t, taskPath, `id = "resume-me"`+"\n"+`goal = "Test fail-closed reviewer recovery."`+"\n")

		var out, errBuf bytes.Buffer
		if code := run(t.Context(), []string{"run", "-task", taskPath, "-repo", repoDir}, &out, &errBuf); code != 2 {
			t.Fatalf("malformed reviewer exit code = %d, want 2\nstdout:\n%s", code, out.String())
		}

		out.Reset()
		errBuf.Reset()
		if code := run(t.Context(), []string{"resume", "resume-me", "-repo", repoDir}, &out, &errBuf); code != 0 {
			t.Fatalf("sluice resume exit code = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, out.String(), errBuf.String())
		}
		if !strings.Contains(out.String(), "needs_human ready on branch sluice/resume-me") {
			t.Errorf("resume stdout missing needs_human:\n%s", out.String())
		}

		out.Reset()
		if code := run(t.Context(), []string{"status", "resume-me", "-repo", repoDir}, &out, &errBuf); code != 0 {
			t.Fatalf("sluice status exit code = %d, want 0\nstderr:\n%s", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "Resumed after a halt at reviewing") {
			t.Errorf("status lost the halt that was resumed:\n%s", out.String())
		}
		for _, want := range []string{"Transcripts: ", "attempt-01-reviewer.out", "attempt-01-reviewer-resume-1.out"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("status output missing %q:\n%s", want, out.String())
			}
		}
		dir := filepath.Join(repoDir, ".git", "sluice", "runs", "resume-me", "transcripts")
		kept, err := os.ReadFile(filepath.Join(dir, "attempt-01-reviewer.out"))
		if err != nil || !strings.Contains(string(kept), "not valid json at all") {
			t.Errorf("first reviewer transcript = %q (err %v), want the chatter that halted the run", kept, err)
		}
	})
}

func TestCLIRun_RefusesAgy(t *testing.T) {
	t.Parallel()

	for _, role := range []string{"writer", "reviewer"} {
		t.Run("sluice run when "+role+" names agy exits 2 before provisioning", func(t *testing.T) {
			t.Parallel()

			repoDir, scratchDir := initCLITestRepo(t)
			agy := "[%s]\nvendor = \"agy\"\nmodel  = \"gemini-2.5-pro\"\n"
			otherPin := "[%s]\nvendor = \"claude\"\nmodel  = \"claude-sonnet-4-6\"\n"
			otherRole := "reviewer"
			if role == "reviewer" {
				otherRole = "writer"
			}
			writeText(t, filepath.Join(repoDir, "sluice.toml"),
				"verify = [[\"true\"]]\n"+fmt.Sprintf(agy, role)+fmt.Sprintf(otherPin, otherRole))
			task := filepath.Join(scratchDir, "task.toml")
			writeText(t, task, "id = \"no-agy\"\ngoal = \"anything\"\nallowed_paths = [\"answer.txt\"]\n")

			var out, errBuf bytes.Buffer
			if code := run(t.Context(), []string{"run", "-task", task, "-repo", repoDir}, &out, &errBuf); code != 2 {
				t.Fatalf("run code = %d, want 2\nstderr: %s", code, errBuf.String())
			}
			if !strings.Contains(errBuf.String(), "agy") || !strings.Contains(errBuf.String(), "not supported in this version") {
				t.Errorf("stderr = %q, want it to name agy as unsupported in this version", errBuf.String())
			}
			if err := exec.Command("git", "-C", repoDir, "rev-parse", "--verify", "sluice/no-agy").Run(); err == nil {
				t.Errorf("branch sluice/no-agy exists; want nothing provisioned")
			}
		})
	}
}

func TestCLIStatus_ShowsRunNamingAgy(t *testing.T) {
	t.Parallel()

	repoDir, _ := initCLITestRepo(t)
	rec := orchestrator.Run{
		SchemaVersion: orchestrator.CurrentSchemaVersion,
		ID:            "old-agy",
		Status:        orchestrator.StatusHalted,
		Config: orchestrator.Config{
			Writer:   orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-4-6"},
			Reviewer: orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro"},
		}.WithDefaults(),
		Task: orchestrator.Task{ID: "old-agy", Goal: "old", AllowedPaths: []string{"**"}},
	}
	if err := store.New(filepath.Join(repoDir, ".git", "sluice", "runs")).Save(t.Context(), rec); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := run(t.Context(), []string{"status", "-repo", repoDir}, &out, &errBuf); code != 0 {
		t.Fatalf("status code = %d, want 0: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "old-agy") {
		t.Errorf("status output missing the agy run:\n%s", out.String())
	}
}

func initCLITestRepo(t *testing.T) (repoDir, scratchDir string) {
	t.Helper()

	resolved, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoDir = filepath.Join(resolved, "repo")
	scratchDir = filepath.Join(resolved, "scratch")
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scratchDir, 0o750); err != nil {
		t.Fatal(err)
	}

	runGitCmd(t, repoDir, "init", "-b", "main")
	writeText(t, filepath.Join(repoDir, "AGENTS.md"), "# Test Repo Rules\n")
	writeText(t, filepath.Join(repoDir, "answer.txt"), "initial\n")
	writeText(t, filepath.Join(repoDir, ".github", "ci.yml"), "name: ci\n")
	runGitCmd(t, repoDir, "add", "-A")
	runGitCmd(t, repoDir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "initial")
	return repoDir, scratchDir
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func writeText(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeExec(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}
