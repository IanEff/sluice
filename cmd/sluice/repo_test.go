package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
)

func TestCLIUnknownRun_Error(t *testing.T) {
	t.Parallel()

	for _, sub := range []string{"status", "resume", "land", "drop"} {
		t.Run("sluice "+sub+" when no run has the id exits 2 naming the id and the repository searched", func(t *testing.T) {
			t.Parallel()
			repoDir, _ := initCLITestRepo(t)

			code, out := cliRun(t, sub, "no-such-run", "-repo", repoDir)

			if code != 2 {
				t.Errorf("sluice %s exit = %d, want 2\n%s", sub, code, out)
			}
			for _, want := range []string{`no run named "no-such-run" in `, repoDir, "pass -repo"} {
				if !strings.Contains(out, want) {
					t.Errorf("sluice %s output missing %q:\n%s", sub, want, out)
				}
			}
			if strings.Contains(out, "run.json") {
				t.Errorf("sluice %s output leaks a file path:\n%s", sub, out)
			}
		})
	}
}

func TestCLIRepoAnnounced_Success(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"status"}, {"status", "x"}, {"resume", "x"}, {"land", "x"}, {"drop", "x"}} {
		t.Run("sluice "+strings.Join(args, " ")+" prints the resolved repository first", func(t *testing.T) {
			t.Parallel()
			repoDir, _ := initCLITestRepo(t)
			var out, errBuf bytes.Buffer

			run(t.Context(), append(args, "-repo", repoDir), &out, &errBuf)

			if want := "repo: " + repoDir + "\n"; !strings.HasPrefix(out.String(), want) {
				t.Errorf("sluice %v stdout = %q, want prefix %q", args, out.String(), want)
			}
		})
	}
}

func TestCLIStatusUnreadableRecord(t *testing.T) {
	t.Parallel()
	repoDir, _ := initCLITestRepo(t)
	runsDir := filepath.Join(repoDir, ".git", "sluice", "runs")
	good := orchestrator.Run{
		ID:        "good-run",
		Status:    orchestrator.StatusQueued,
		CreatedAt: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC),
		Branch:    "sluice/good-run",
	}
	if err := store.New(runsDir).Save(t.Context(), good); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(runsDir, "bad-run", "run.json")
	writeText(t, badPath, `{"schema_version": 99}`)

	var out, errBuf bytes.Buffer
	code := run(t.Context(), []string{"status", "-repo", repoDir}, &out, &errBuf)

	if code != 2 {
		t.Errorf("sluice status exit = %d, want 2 while a record is unreadable", code)
	}
	if !strings.Contains(out.String(), "good-run") {
		t.Errorf("sluice status stdout lacks the readable run:\n%s", out.String())
	}
	for _, want := range []string{`"bad-run"`, badPath} {
		if !strings.Contains(errBuf.String(), want) {
			t.Errorf("sluice status stderr missing %q:\n%s", want, errBuf.String())
		}
	}
	if _, err := os.Stat(badPath); err != nil {
		t.Errorf("status touched the bad record: %v", err)
	}
}

func TestPrintStepWritingReason_Success(t *testing.T) {
	t.Parallel()

	revised := orchestrator.AttemptRecord{Number: 1, Review: &orchestrator.ReviewResult{Decision: orchestrator.VerdictRevise}}
	failedVerify := orchestrator.AttemptRecord{Number: 1, Verify: &orchestrator.VerifyResult{}}
	timedOut := orchestrator.AttemptRecord{Number: 1, WriterTimedOut: true}
	cases := map[string]struct {
		attempts []orchestrator.AttemptRecord
		want     string
	}{
		"printStep when the previous attempt was revised by the reviewer says so": {
			attempts: []orchestrator.AttemptRecord{revised},
			want:     "reviewer requested revision",
		},
		"printStep when a resume finds a record for the current attempt after a reviewer revision still says so": {
			attempts: []orchestrator.AttemptRecord{revised, {Number: 2}},
			want:     "reviewer requested revision",
		},
		"printStep when the previous attempt failed verify says so": {
			attempts: []orchestrator.AttemptRecord{failedVerify, {Number: 2}},
			want:     "verify failed -> retrying writer",
		},
		"printStep when the previous attempt timed out says so": {
			attempts: []orchestrator.AttemptRecord{timedOut},
			want:     "writer timed out -> retrying writer",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			r := orchestrator.Run{ID: "x", Status: orchestrator.StatusWriting, Attempt: 2, Attempts: tc.attempts, Config: orchestrator.Config{MaxAttempts: 3}}

			printStep(&out, r)

			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("printStep() = %q, want it to contain %q", out.String(), tc.want)
			}
		})
	}
}
