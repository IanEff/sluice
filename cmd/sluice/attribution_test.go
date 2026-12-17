package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cliRun runs one sluice subcommand in-process and returns its exit code and
// stdout.
func cliRun(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := run(t.Context(), args, &out, &errBuf)
	return code, out.String() + errBuf.String()
}

// TestCLIVerifyAttribution runs the real executor end to end: a check that
// never starts is an infrastructure refusal, while a check that runs and
// fails with the same kind of nonzero status is code to repair.
func TestCLIVerifyAttribution(t *testing.T) {
	t.Parallel()

	writer := `#!/bin/sh
set -eu
if [ "$SLUICE_ROLE" = "writer" ]; then
  printf 'attempt %s\n' "$SLUICE_ATTEMPT" > answer.txt
  exit 0
fi
printf '{"verdict":"approve","findings":[],"not_checked":[]}\n'
`
	cases := map[string]struct {
		verify     string
		wantCode   int
		wantStatus []string
	}{
		"sluice run when the verify command cannot start exits 2 halted at verifying with attempt 1 kept": {
			verify:     `[["sluice-no-such-check"]]`,
			wantCode:   2,
			wantStatus: []string{"Attempt:  1/2", "Halted:   infra at verifying", `"sluice-no-such-check" not found`},
		},
		"sluice run when the verify command runs and exits 71 repairs once then exits 1": {
			verify:     `[["sh", "-c", "exit 71"]]`,
			wantCode:   1,
			wantStatus: []string{"Attempt:  2/2", "Halted:   code at verifying", "verification floor failed after max_attempts"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repoDir, scratchDir := initCLITestRepo(t)
			agent := filepath.Join(scratchDir, "agent.sh")
			writeExec(t, agent, writer)
			writeText(t, filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf(`
verify            = %s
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
`, tc.verify, agent, agent))
			taskPath := filepath.Join(scratchDir, "task.toml")
			writeText(t, taskPath, `id = "attrib"`+"\n"+`goal = "Change answer.txt."`+"\n")

			code, out := cliRun(t, "run", "-task", taskPath, "-repo", repoDir)
			if code != tc.wantCode {
				t.Fatalf("sluice run exit = %d, want %d\n%s", code, tc.wantCode, out)
			}
			code, status := cliRun(t, "status", "attrib", "-repo", repoDir)
			if code != 0 {
				t.Fatalf("sluice status exit = %d\n%s", code, status)
			}
			for _, want := range tc.wantStatus {
				if !strings.Contains(status, want) {
					t.Errorf("status missing %q:\n%s", want, status)
				}
			}
		})
	}
}

func TestCLIWriterTimeout(t *testing.T) {
	t.Parallel()

	t.Run("sluice run when the first writer turn times out retries the writer and reaches needs_human", func(t *testing.T) {
		t.Parallel()
		repoDir, scratchDir := initCLITestRepo(t)
		agent := filepath.Join(scratchDir, "agent.sh")
		writeExec(t, agent, `#!/bin/sh
set -eu
if [ "$SLUICE_ROLE" = "writer" ]; then
  if [ "$SLUICE_ATTEMPT" = "1" ]; then
    printf 'partial\n' > answer.txt
    sleep 30
  fi
  printf 'done\n' > answer.txt
  exit 0
fi
printf '{"verdict":"approve","findings":[],"not_checked":[]}\n'
`)
		writeText(t, filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf(`
verify            = [["true"]]
turn_timeout_sec  = 1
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
`, agent, agent))
		taskPath := filepath.Join(scratchDir, "task.toml")
		writeText(t, taskPath, `id = "slow"`+"\n"+`goal = "Change answer.txt."`+"\n")

		code, out := cliRun(t, "run", "-task", taskPath, "-repo", repoDir)
		if code != 0 {
			t.Fatalf("sluice run exit = %d, want 0\n%s", code, out)
		}
		if !strings.Contains(out, "writer timed out -> retrying writer") {
			t.Errorf("progress output does not report the timeout:\n%s", out)
		}
	})
}

// TestCLIStatusEvidence reopens the store through `sluice status` and checks
// that a halted run explains itself without leaking what the agent printed.
func TestCLIStatusEvidence(t *testing.T) {
	t.Parallel()

	agentScript := `#!/bin/sh
set -eu
if [ "$SLUICE_ROLE" = "writer" ]; then
  printf 'changed\n' > answer.txt
  %s
fi
printf '{"verdict":"approve","findings":[],"not_checked":[]}\n'
`
	cases := map[string]struct {
		verify     string
		writerTail string
		wantCode   int
		want       []string
	}{
		"sluice status after a second verify command fails to start shows the first check ran and the second never started": {
			verify:     `[["true"], ["sluice-no-such-check"]]`,
			writerTail: "exit 0",
			wantCode:   2,
			want: []string{
				"Cause:    a command never ran, so the code was not evaluated; fix the environment (not_started)",
				"writer:     fake/fake-v1 — exited 0",
				"- true: exited 0",
				`- sluice-no-such-check: never started: executable "sluice-no-such-check" not found`,
			},
		},
		"sluice status after the writer exits non-zero names the exit code and omits the writer's output": {
			verify:     `[["true"]]`,
			writerTail: "printf 'TOKEN=sk-leak-me\\n' >&2; exit 3",
			wantCode:   2,
			want: []string{
				"Halted:   infra at writing — writer exited with code 3",
				"Cause:    an agent CLI ran and failed (agent_failed)",
				"writer:     fake/fake-v1 — exited 3",
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repoDir, scratchDir := initCLITestRepo(t)
			agent := filepath.Join(scratchDir, "agent.sh")
			writeExec(t, agent, fmt.Sprintf(agentScript, tc.writerTail))
			writeText(t, filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf(`
verify            = %s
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
`, tc.verify, agent, agent))
			taskPath := filepath.Join(scratchDir, "task.toml")
			writeText(t, taskPath, `id = "evidence"`+"\n"+`goal = "Change answer.txt."`+"\n")

			if code, out := cliRun(t, "run", "-task", taskPath, "-repo", repoDir); code != tc.wantCode {
				t.Fatalf("sluice run exit = %d, want %d\n%s", code, tc.wantCode, out)
			}
			_, status := cliRun(t, "status", "evidence", "-repo", repoDir)
			for _, want := range tc.want {
				if !strings.Contains(status, want) {
					t.Errorf("status missing %q:\n%s", want, status)
				}
			}
			record, err := os.ReadFile(filepath.Join(repoDir, ".git", "sluice", "runs", "evidence", "run.json"))
			if err != nil {
				t.Fatal(err)
			}
			for _, leak := range []string{"sk-leak-me", "TOKEN="} {
				if strings.Contains(string(record), leak) || strings.Contains(status, leak) {
					t.Errorf("agent output %q leaked into run.json or status", leak)
				}
			}
			if !strings.Contains(string(record), `"schema_version": 2`) {
				t.Errorf("run.json is not schema 2:\n%s", record)
			}
		})
	}
}
