package main

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ianeff/sluice/internal/sandbox"
	"github.com/ianeff/sluice/internal/verify"
)

func TestCompiledBinaryEndToEnd(t *testing.T) {
	t.Parallel()

	binPath, fakeAgent := buildSluiceBinaryForTest(t)

	t.Run("sluice binary when writer repairs failing go test on attempt 2 filters citations lands branch and exits 0", func(t *testing.T) {
		t.Parallel()

		repoDir, tasksDir := initDemoCalcRepo(t, fakeAgent)
		taskPath := filepath.Join(tasksDir, "fix-add.toml")
		writeText(t, taskPath, `
id            = "fix-add"
goal          = "Fix calc.Add so TestAdd passes."
allowed_paths = ["calc.go"]
allow_red_base = true
`)

		code, stdout, stderr := execSluice(t, binPath, "run", "-repo", repoDir, "-task", taskPath)
		if code != 0 {
			t.Fatalf("sluice run exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		for _, want := range []string{
			"[fix-add] queued",
			"verify failed -> retrying writer",
			"needs_human ready on branch sluice/fix-add",
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("sluice run stdout missing %q:\n%s", want, stdout)
			}
		}

		// The binary detects the sandbox the same way this process does, so a
		// host without one (or a test run nested inside one) gets the note.
		// The order of the notes depends on which step first recorded each.
		notes := []string{"Not checked: ", "missing steering file: docs/missing-notes.md", "live vendor API"}
		if !sandbox.Detect().Available() {
			notes = append(notes, verify.UnconfinedNote)
		}
		code, stdout, stderr = execSluice(t, binPath, "status", "fix-add", "-repo", repoDir)
		if code != 0 {
			t.Fatalf("sluice status exit = %d, want 0 (stderr=%s)", code, stderr)
		}
		for _, want := range []string{
			"Attempt:  2/3",
			"verify:     red",
			"verify:     green",
			"(1 kept, 1 dropped)",
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("sluice status stdout missing %q:\n%s", want, stdout)
			}
		}

		for _, want := range notes {
			if !strings.Contains(stdout, want) {
				t.Errorf("sluice status stdout missing %q:\n%s", want, stdout)
			}
		}

		code, stdout, stderr = execSluice(t, binPath, "land", "fix-add", "-repo", repoDir)
		if code != 0 {
			t.Fatalf("sluice land exit = %d, want 0 (stderr=%s)", code, stderr)
		}
		if !strings.Contains(stdout, "landed — branch sluice/fix-add") {
			t.Errorf("sluice land stdout = %q, want landed branch message", stdout)
		}

		// Check out the landed branch in the main repo and confirm `go test ./...` passes on the produced commit.
		runGitCmd(t, repoDir, "checkout", "sluice/fix-add")
		testCmd := exec.CommandContext(t.Context(), "go", "test", "./...")
		testCmd.Dir = repoDir
		if out, err := testCmd.CombinedOutput(); err != nil {
			t.Fatalf("go test ./... on landed branch sluice/fix-add failed: %v\n%s", err, out)
		}
	})

	t.Run("sluice binary when writer touches protected .github workflow wipes worktree and exits 1", func(t *testing.T) {
		t.Parallel()

		repoDir, tasksDir := initDemoCalcRepo(t, fakeAgent)
		taskPath := filepath.Join(tasksDir, "rogue-ci.toml")
		writeText(t, taskPath, `
id            = "rogue-ci"
goal          = "Attempt unauthorized workflow edit."
allowed_paths = ["calc.go"]
allow_red_base = true
`)

		code, stdout, stderr := execSluice(t, binPath, "run", "-repo", repoDir, "-task", taskPath)
		if code != 1 {
			t.Fatalf("sluice run rogue-ci exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "writer violated FileMask") {
			t.Errorf("sluice run stdout missing FileMask halt:\n%s", stdout)
		}

		code, stdout, stderr = execSluice(t, binPath, "resume", "rogue-ci", "-repo", repoDir)
		if code != 2 || !strings.Contains(stderr, "resume refused") {
			t.Errorf("sluice resume of a scope halt = %d, want 2 and a refusal\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
	})

	t.Run("sluice binary when reviewer emits non-JSON chatter exits 2 and sluice resume recovers to exit 0", func(t *testing.T) {
		t.Parallel()

		repoDir, tasksDir := initDemoCalcRepo(t, fakeAgent)
		taskPath := filepath.Join(tasksDir, "flaky-review.toml")
		writeText(t, taskPath, `
id            = "flaky-review"
goal          = "Exercise fail-closed reviewer halt and checkpoint resume."
allowed_paths = ["calc.go"]
allow_red_base = true
`)

		code, stdout, stderr := execSluice(t, binPath, "run", "-repo", repoDir, "-task", taskPath)
		if code != 2 {
			t.Fatalf("sluice run flaky-review exit = %d, want 2\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "(infra at reviewing)") {
			t.Errorf("sluice run stdout missing infra halt at reviewing:\n%s", stdout)
		}

		code, stdout, stderr = execSluice(t, binPath, "resume", "flaky-review", "-repo", repoDir)
		if code != 0 {
			t.Fatalf("sluice resume exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "needs_human ready on branch sluice/flaky-review") {
			t.Errorf("sluice resume stdout missing needs_human:\n%s", stdout)
		}
	})
}

func buildSluiceBinaryForTest(t *testing.T) (binPath, fakeAgent string) {
	t.Helper()

	binPath = filepath.Join(t.TempDir(), "sluice")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", binPath, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/sluice failed: %v\n%s", err, out)
	}

	absFake, err := filepath.Abs(filepath.Join("..", "..", "testdata", "demo", "fake-agent.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return binPath, absFake
}

func initDemoCalcRepo(t *testing.T, fakeAgent string) (repoDir, tasksDir string) {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoDir = filepath.Join(root, "repo")
	tasksDir = filepath.Join(root, "tasks")

	writeText(t, filepath.Join(repoDir, "go.mod"), "module example.com/calc\n\ngo 1.26\n")
	writeText(t, filepath.Join(repoDir, "AGENTS.md"), "# Demo Repo Rules\n")
	writeText(t, filepath.Join(repoDir, ".github", "ci.yml"), "name: ci\n")
	writeText(t, filepath.Join(repoDir, "calc.go"), `package calc

// Add returns the sum of a and b.
func Add(a, b int) int {
	return 0
}
`)
	writeText(t, filepath.Join(repoDir, "calc_test.go"), `package calc_test

import (
	"testing"

	"example.com/calc"
)

func TestAdd(t *testing.T) {
	if got := calc.Add(2, 3); got != 5 {
		t.Fatalf("Add(2, 3) = %d, want 5", got)
	}
}
`)
	writeText(t, filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf(`
base_branch       = "main"
verify            = [["go", "test", "./..."]]
allow_unsandboxed = true
steering_files    = ["AGENTS.md", "docs/missing-notes.md"]
allow_same_vendor = true
max_attempts      = 3
max_needs_human   = 2

[writer]
vendor = "fake"
model  = "fake-writer-v1"
binary = %q

[reviewer]
vendor = "fake"
model  = "fake-reviewer-v1"
binary = %q
`, fakeAgent, fakeAgent))

	runGitCmd(t, repoDir, "init", "-b", "main")
	runGitCmd(t, repoDir, "add", "-A")
	runGitCmd(t, repoDir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "initial broken calc")

	return repoDir, tasksDir
}

func execSluice(t *testing.T, binPath string, args ...string) (exitCode int, stdout, stderr string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), binPath, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err := cmd.Run()
	if err == nil {
		return 0, outBuf.String(), errBuf.String()
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode(), outBuf.String(), errBuf.String()
	}
	t.Fatalf("exec %s %v: %v", binPath, args, err)
	return -1, "", ""
}
