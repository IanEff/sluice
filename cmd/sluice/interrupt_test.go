package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestCompiledBinaryInterrupted starts the real binary on a writer that sleeps
// and interrupts it three ways. Operator signals must leave a halted run that
// resumes; a kill leaves a run still marked as working, which resume must
// take over once nothing holds its lock: the writer outlives the killed sluice
// and holds it until it exits.
func TestCompiledBinaryInterrupted(t *testing.T) {
	t.Parallel()

	binPath, fakeAgent := buildSluiceBinaryForTest(t)

	cases := map[string]struct {
		signal     syscall.Signal
		wantHalted bool // the run is saved as halted before the process exits
	}{
		"sluice run when interrupted by Ctrl-C saves a halted run that resume finishes": {signal: syscall.SIGINT, wantHalted: true},
		"sluice run when sent SIGTERM saves a halted run that resume finishes":          {signal: syscall.SIGTERM, wantHalted: true},
		"sluice run when killed outright leaves a run that resume takes over":           {signal: syscall.SIGKILL},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			repoDir, tasksDir := initDemoCalcRepo(t, fakeAgent)
			taskPath := filepath.Join(tasksDir, "slow-cancel.toml")
			writeText(t, taskPath, "id = \"slow-cancel\"\ngoal = \"Fix calc.Add, slowly.\"\nallowed_paths = [\"calc.go\"]\nallow_red_base = true\n")
			sluiceDir := filepath.Join(repoDir, ".git", "sluice")

			cmd := exec.CommandContext(t.Context(), binPath, "run", "-repo", repoDir, "-task", taskPath)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the writer to start", func() bool {
				_, err := os.Stat(filepath.Join(sluiceDir, "slow-cancel.once"))
				return err == nil
			})

			signalled := time.Now()
			if err := cmd.Process.Signal(tc.signal); err != nil {
				t.Fatal(err)
			}
			waitErr := cmd.Wait()
			if !tc.wantHalted {
				waitUnlocked(t, filepath.Join(sluiceDir, "runs", "slow-cancel", "run.lock"))
			}

			wantStatus := "writing"
			if tc.wantHalted {
				wantStatus = "halted"
				if took := time.Since(signalled); took > 3*time.Second {
					t.Errorf("sluice took %s to stop after %s; it should kill the writer and exit at once", took, tc.signal)
				}
				if got := exitCodeOf(waitErr); got != 2 || !strings.Contains(stderr.String(), "canceled during writing") {
					t.Errorf("exit = %d, stderr = %q, want exit 2 saying it was canceled during writing", got, stderr.String())
				}
			}
			if got := readRunStatus(t, filepath.Join(sluiceDir, "runs", "slow-cancel", "run.json")); got != wantStatus {
				t.Fatalf("run.json status = %q, want %q", got, wantStatus)
			}

			code, stdout, errOut := execSluice(t, binPath, "status", "slow-cancel", "-repo", repoDir)
			wantHint := "(canceled)"
			if !tc.wantHalted {
				wantHint = "No sluice process is working on this run"
			}
			if code != 0 || !strings.Contains(stdout, wantHint) {
				t.Errorf("status exit = %d, want 0 and %q\nstdout:\n%s\nstderr:\n%s", code, wantHint, stdout, errOut)
			}

			code, stdout, errOut = execSluice(t, binPath, "resume", "slow-cancel", "-repo", repoDir)
			if code != 0 || !strings.Contains(stdout, "needs_human ready on branch sluice/slow-cancel") {
				t.Fatalf("resume exit = %d, want 0 and needs_human\nstdout:\n%s\nstderr:\n%s", code, stdout, errOut)
			}
			_, stdout, _ = execSluice(t, binPath, "status", "slow-cancel", "-repo", repoDir)
			if !strings.Contains(stdout, "Resumed after a halt at writing") {
				t.Errorf("status lost the interruption after resume:\n%s", stdout)
			}
			if tc.wantHalted {
				out, err := os.ReadFile(filepath.Join(sluiceDir, "runs", "slow-cancel", "transcripts", "attempt-01-writer.out"))
				if err != nil || !strings.Contains(string(out), "started slow work") {
					t.Errorf("canceled writer transcript = %q (err %v), want what it printed before the signal", out, err)
				}
			}
		})
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func readRunStatus(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	return rec.Status
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode()
	}
	return -1
}
