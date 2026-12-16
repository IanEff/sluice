package main

import (
	"bytes"
	"fmt"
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
