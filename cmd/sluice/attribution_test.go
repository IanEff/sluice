package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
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
printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
`
	// removesCheck deletes the committed check script, so a check that ran on
	// the base cannot start after the writer's turn.
	removesCheck := `#!/bin/sh
set -eu
if [ "$SLUICE_ROLE" = "writer" ]; then
  printf 'attempt %s\n' "$SLUICE_ATTEMPT" > answer.txt
  rm -f check.sh
  exit 0
fi
printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
`
	cases := map[string]struct {
		verify     string
		writer     string // empty means the shared writer
		wantCode   int
		wantStatus []string
		wantAbsent []string
	}{
		"sluice run when the verify command cannot start on the base exits 2 before any writer turn": {
			verify:     `[["sluice-no-such-check"]]`,
			wantCode:   2,
			wantStatus: []string{"Attempt:  1/2", "Halted:   infra at baselining", `"sluice-no-such-check" not found`, "(baseline_none)"},
			wantAbsent: []string{"writer:"},
		},
		"sluice run when the check ran on the base but cannot start after the writer exits 2 halted at verifying with attempt 1 kept": {
			verify:     `[["./check.sh"]]`,
			writer:     removesCheck,
			wantCode:   2,
			wantStatus: []string{"Attempt:  1/2", "Halted:   infra at verifying", "Baseline on the unmodified base", "green=true", "(not_started)"},
		},
		"sluice run when the verify command runs and exits 71 repairs once then exits 1": {
			verify:     `[["sh", "-c", "grep -q initial answer.txt || exit 71"]]`, // green on the base, exit 71 once the writer changed it
			wantCode:   1,
			wantStatus: []string{"Attempt:  2/2", "Halted:   code at verifying", "verification floor failed after max_attempts"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repoDir, scratchDir := initCLITestRepo(t)
			agent := filepath.Join(scratchDir, "agent.sh")
			script := writer
			if tc.writer != "" {
				script = tc.writer
			}
			writeExec(t, agent, script)
			writeExec(t, filepath.Join(repoDir, "check.sh"), "#!/bin/sh\nexit 0\n")
			runGitCmd(t, repoDir, "add", "check.sh")
			runGitCmd(t, repoDir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "add check")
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
			for _, absent := range tc.wantAbsent {
				if strings.Contains(status, absent) {
					t.Errorf("status contains %q although no writer should have run:\n%s", absent, status)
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
printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
`)
		// turn_timeout_sec also bounds the verify floor and the reviewer. Both
		// finish well inside it here, and the checks below pin that attempt 2's
		// floor and review ran to completion, so only the writer can account
		// for the deadline recorded on attempt 1.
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

		r, err := store.New(filepath.Join(repoDir, ".git", "sluice", "runs")).Load(t.Context(), "slow")
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Attempts) != 2 {
			t.Fatalf("run has %d attempts, want 2: the timed-out one and its retry", len(r.Attempts))
		}
		first, second := r.Attempts[0], r.Attempts[1]
		if !first.WriterTimedOut || first.CommitSHA != "" {
			t.Errorf("Attempts[0] WriterTimedOut = %v, CommitSHA = %q, want a timed-out writer with no checkpoint", first.WriterTimedOut, first.CommitSHA)
		}
		if first.Writer == nil || first.Writer.Execution == nil {
			t.Fatalf("Attempts[0].Writer = %+v, want the killed writer's execution", first.Writer)
		}
		if x := first.Writer.Execution; !x.Started || x.Outcome != orchestrator.ExecDeadline {
			t.Errorf("Attempts[0] writer execution = %+v, want a started process killed at the deadline", x)
		}
		if first.Verify != nil || first.Reviewer != nil {
			t.Errorf("Attempts[0] Verify = %+v, Reviewer = %+v, want neither after the writer timed out", first.Verify, first.Reviewer)
		}
		if second.WriterTimedOut || second.Verify == nil || !second.Verify.Green || len(second.Verify.Commands) != 1 || second.Verify.Commands[0].TimedOut {
			t.Errorf("Attempts[1] = %+v, want a writer that finished and a green floor that did not time out", second)
		}
		if second.Reviewer == nil || second.Reviewer.Execution == nil || second.Reviewer.Execution.Outcome != orchestrator.ExecExited {
			t.Errorf("Attempts[1].Reviewer = %+v, want a reviewer that exited on its own", second.Reviewer)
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
printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
`
	cases := map[string]struct {
		verify     string
		writerTail string
		wantCode   int
		want       []string
	}{
		"sluice status after a second baseline command fails to start shows the first check ran and the second never started": {
			verify:     `[["true"], ["sluice-no-such-check"]]`,
			writerTail: "exit 0",
			wantCode:   2,
			want: []string{
				"Halted:   infra at baselining",
				"Cause:    the checks could not run on the unmodified base; fix the environment, then resume to rerun the baseline (baseline_none)",
				"Baseline on the unmodified base",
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

// TestCLIRedBase pins the baseline rule at the CLI: a base that already fails
// stops the run before the writer unless the task allows it.
func TestCLIRedBase(t *testing.T) {
	t.Parallel()

	repoDir, scratchDir := initCLITestRepo(t)
	agent := filepath.Join(scratchDir, "agent.sh")
	writeExec(t, agent, "#!/bin/sh\necho writer-ran >> \"$(git rev-parse --git-common-dir)/writer-ran\"\nexit 1\n")
	writeText(t, filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf(`
verify            = [["sh", "-c", "echo base is broken; exit 1"]]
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
	writeText(t, taskPath, `id = "red"`+"\n"+`goal = "Change answer.txt."`+"\n")

	code, out := cliRun(t, "run", "-task", taskPath, "-repo", repoDir)
	if code != 2 {
		t.Fatalf("sluice run exit = %d, want 2\n%s", code, out)
	}
	_, status := cliRun(t, "status", "red", "-repo", repoDir)
	for _, want := range []string{
		"Halted:   infra at baselining", "(baseline_red)", "Baseline on the unmodified base", "green=false",
		"- sh -c echo base is broken; exit 1: exited 1", "baseline-verify-1.out",
	} {
		if !strings.Contains(status, want) {
			t.Errorf("status missing %q:\n%s", want, status)
		}
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".git", "writer-ran")); err == nil {
		t.Error("the writer ran although the base was red")
	}
	kept, err := os.ReadFile(filepath.Join(repoDir, ".git", "sluice", "runs", "red", "transcripts", "baseline-verify-1.out"))
	if err != nil || !strings.Contains(string(kept), "base is broken") {
		t.Errorf("baseline transcript = %q (err %v), want the failing output", kept, err)
	}
}

// fakeWrapper stands in for the kernel sandbox wrapper on the PATH, under the
// name of either backend. It answers the host probe with exit 0 and passes
// every wrapped command through unconfined, except one whose working directory
// no longer holds the initial answer.txt: there it exits 71 before the
// trampoline runs, the way a wrapper that fails during setup does.
const fakeWrapper = `#!/bin/sh
case " $* " in *" -- "*) ;; *) exit 0 ;; esac
while [ "$1" != "--" ]; do shift; done
shift
if [ "$2" = "__sluice-trampoline" ] && ! grep -q initial "$3/answer.txt" 2>/dev/null; then
  exit 71
fi
exec "$@"
`

// TestCompiledBinarySandboxWrapperAttribution runs the compiled binary,
// because the sandbox is detected once per process: the test process has
// already probed the real one.
func TestCompiledBinarySandboxWrapperAttribution(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("no kernel sandbox backend on %s", runtime.GOOS)
	}

	t.Run("sluice run when the sandbox wrapper exits 71 on a check that would also exit 71 halts not_started without a repair or a review", func(t *testing.T) {
		t.Parallel()
		binPath, _ := buildSluiceBinaryForTest(t)
		repoDir, scratchDir := initCLITestRepo(t)
		wrapperDir := filepath.Join(scratchDir, "bin")
		for _, name := range []string{"sandbox-exec", "bwrap"} {
			writeExec(t, filepath.Join(wrapperDir, name), fakeWrapper)
		}
		reviewed := filepath.Join(scratchDir, "reviewer-ran")
		agent := filepath.Join(scratchDir, "agent.sh")
		writeExec(t, agent, fmt.Sprintf(`#!/bin/sh
set -eu
if [ "$SLUICE_ROLE" = "writer" ]; then
  printf 'attempt %%s\n' "$SLUICE_ATTEMPT" > answer.txt
  exit 0
fi
: > %q
printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
`, reviewed))
		// The check is green on the base and exits 71 once the writer changed
		// answer.txt, the same status the wrapper exits with.
		writeText(t, filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf(`
verify            = [["sh", "-c", "grep -q initial answer.txt || exit 71"]]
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
		writeText(t, taskPath, `id = "wrapper71"`+"\n"+`goal = "Change answer.txt."`+"\n")

		cmd := exec.CommandContext(t.Context(), binPath, "run", "-task", taskPath, "-repo", repoDir)
		cmd.Env = append(os.Environ(), "PATH="+wrapperDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if code := exitCodeOf(err); code != 2 {
			t.Fatalf("sluice run exit = %d (err %v), want 2\n%s", code, err, out)
		}

		r, err := store.New(filepath.Join(repoDir, ".git", "sluice", "runs")).Load(t.Context(), "wrapper71")
		if err != nil {
			t.Fatal(err)
		}
		if r.LastStage != orchestrator.StatusVerifying || r.HaltKind != orchestrator.HaltInfra || r.HaltCategory != orchestrator.HaltNotStarted {
			t.Errorf("halt = %s/%s/%s, want infra/not_started at verifying", r.LastStage, r.HaltKind, r.HaltCategory)
		}
		if r.Attempt != 1 || len(r.Attempts) != 1 {
			t.Fatalf("Attempt = %d with %d records, want 1 and 1: no repair attempt", r.Attempt, len(r.Attempts))
		}
		att := r.Attempts[0]
		if att.CommitSHA == "" || r.HeadSHA != att.CommitSHA {
			t.Errorf("HeadSHA = %q, want the first writer checkpoint %q", r.HeadSHA, att.CommitSHA)
		}
		if att.Verify == nil || len(att.Verify.Commands) != 1 {
			t.Fatalf("Attempts[0].Verify = %+v, want the one command attempted", att.Verify)
		}
		x := att.Verify.Commands[0].Execution
		if x == nil || x.Mode != "confined" || x.Started || x.Outcome != orchestrator.ExecSetupFailed ||
			!strings.Contains(x.Reason, "exited (exit status 71) before starting the command") {
			t.Errorf("verify execution = %+v, want a setup failure of the wrapper with exit status 71 before the check started", x)
		}
		if att.Reviewer != nil {
			t.Errorf("Attempts[0].Reviewer = %+v, want no reviewer turn", att.Reviewer)
		}
		if _, err := os.Stat(reviewed); err == nil {
			t.Error("the reviewer ran although the check never started")
		}
	})
}
