package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestCompiledBinaryOrphanedWriter kills sluice outright while its writer is
// blocked, which leaves the writer alive in its own process group. Every
// command that would touch the worktree must refuse until the writer is gone.
func TestCompiledBinaryOrphanedWriter(t *testing.T) {
	t.Parallel()

	binPath, _ := buildSluiceBinaryForTest(t)
	repo, scratch := initCLITestRepo(t)

	// The first writer turn blocks reading gate, a FIFO, for as long as the test
	// holds it open to write. Later turns do not block, so a command that wrongly
	// goes ahead fails the test instead of hanging it.
	gate := filepath.Join(scratch, "gate")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatal(err)
	}
	agent := filepath.Join(scratch, "agent.sh")
	writeExec(t, agent, fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
if [ "$SLUICE_ROLE" = "reviewer" ]; then
  printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
  exit 0
fi
if [ ! -e %[2]q ]; then
  : > %[2]q
  printf 'half done\n' > answer.txt
  read -r line <%[1]q || true
  exit 0
fi
printf 'fixed\n' > answer.txt
`, gate, filepath.Join(scratch, "started")))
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
	runDir := filepath.Join(repo, ".git", "sluice", "runs", "job")

	sluice := exec.CommandContext(t.Context(), binPath, "run", "-repo", repo, "-task", taskPath)
	var output bytes.Buffer
	sluice.Stdout, sluice.Stderr = &output, &output
	if err := sluice.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() {
		err := sluice.Wait()
		// A sluice that ends before its writer starts must not leave the test
		// blocked opening the gate: opening it to read releases that open.
		if f, openErr := os.OpenFile(gate, os.O_RDONLY|syscall.O_NONBLOCK, 0); openErr == nil {
			if closeErr := f.Close(); closeErr != nil {
				t.Error(closeErr)
			}
		}
		exited <- err
	}()
	release := openGate(t, gate)

	if err := sluice.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := <-exited; err == nil {
		t.Fatalf("sluice run exited cleanly, want killed:\n%s", output.String())
	}

	record := readFile(t, filepath.Join(runDir, "run.json"))
	f := interrupted{repo: repo, scratch: scratch}
	worktree := f.load(t).WorktreeDir

	for _, command := range []string{"resume", "land", "drop"} {
		code, out := f.sluice(t, command, "job")
		if code != 2 {
			t.Fatalf("%s with the writer alive: code = %d, want 2:\n%s", command, code, out)
		}
		for _, want := range []string{"agent process", "stop it", filepath.Join(runDir, "run.lock")} {
			if !strings.Contains(out, want) {
				t.Errorf("%s refusal does not mention %q:\n%s", command, want, out)
			}
		}
	}
	if got := readFile(t, filepath.Join(runDir, "run.json")); got != record {
		t.Errorf("run record changed while refused:\n%s", got)
	}
	if got := readFile(t, filepath.Join(worktree, "answer.txt")); got != "half done\n" {
		t.Errorf("answer.txt = %q, want the writer's partial edit", got)
	}

	// Let the writer finish. The blocking flock returns when the last process
	// holding the lock exits.
	if err := release.Close(); err != nil {
		t.Fatal(err)
	}
	waitUnlocked(t, filepath.Join(runDir, "run.lock"))

	code, out := f.sluice(t, "resume", "job")
	if code != 0 {
		t.Fatalf("resume after the writer exited: code = %d, want 0:\n%s", code, out)
	}
	if got := readFile(t, filepath.Join(worktree, "answer.txt")); got != "fixed\n" {
		t.Errorf("answer.txt = %q, want the second writer turn's edit", got)
	}
}

// openGate opens the FIFO to write, which blocks until a process opens it to
// read. The returned file is closed when the test ends.
func openGate(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Log(err)
		}
	})
	return f
}

func waitUnlocked(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
