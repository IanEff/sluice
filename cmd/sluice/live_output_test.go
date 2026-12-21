package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestCompiledBinaryKilledMidTurn kills sluice while its writer has printed
// and is blocked. What the writer printed must already be in the run's live
// transcripts, which status points at and resume leaves in place.
func TestCompiledBinaryKilledMidTurn(t *testing.T) {
	t.Parallel()

	binPath, _ := buildSluiceBinaryForTest(t)
	repo, scratch := initCLITestRepo(t)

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
  printf 'partial out\n'
  printf 'partial err\n' >&2
  read -r line <%[1]q || true
  exit 0
fi
printf 'fixed\n' > answer.txt
printf 'second turn\n'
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
	transcripts := filepath.Join(runDir, "transcripts")
	liveOut := filepath.Join(transcripts, "attempt-01-writer.out.live")
	liveErr := filepath.Join(transcripts, "attempt-01-writer.err.live")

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
	waitFor(t, "the writer's output to reach its live transcripts", func() bool {
		out, outErr := os.ReadFile(liveOut)
		errOut, errErr := os.ReadFile(liveErr)
		return outErr == nil && errErr == nil && string(out) == "partial out\n" && string(errOut) == "partial err\n"
	})

	if err := sluice.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := <-exited; err == nil {
		t.Fatalf("sluice run exited cleanly, want killed:\n%s", output.String())
	}
	if got := readFile(t, liveOut); got != "partial out\n" {
		t.Errorf("live stdout after the kill = %q, want what the writer printed", got)
	}

	f := interrupted{repo: repo, scratch: scratch}
	code, out := f.sluice(t, "status", "job")
	if code != 0 || !strings.Contains(out, "never finished: attempt-01-writer.err.live, attempt-01-writer.out.live") {
		t.Errorf("status after the kill: code = %d, want 0 and the live transcripts named:\n%s", code, out)
	}

	if err := release.Close(); err != nil {
		t.Fatal(err)
	}
	waitUnlocked(t, filepath.Join(runDir, "run.lock"))
	if code, out := f.sluice(t, "resume", "job"); code != 0 {
		t.Fatalf("resume after the writer exited: code = %d, want 0:\n%s", code, out)
	}

	if got := readFile(t, liveOut); got != "partial out\n" {
		t.Errorf("live stdout after resume = %q, want it kept as the killed turn left it", got)
	}
	if got := readFile(t, filepath.Join(transcripts, "attempt-01-writer-resume-1.out")); got != "second turn\n" {
		t.Errorf("resumed writer transcript = %q, want %q", got, "second turn\n")
	}
	live, err := filepath.Glob(filepath.Join(transcripts, "*.live"))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{liveErr, liveOut}, live); diff != "" {
		t.Errorf("live transcripts after resume, want only the killed turn's (-want +got):\n%s", diff)
	}
}
