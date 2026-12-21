package orchestrator_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// errCheckNotRun stands in for an adapter's "the check never ran" error; the
// engine must treat any verify error as infrastructure, whatever wraps it.
var errCheckNotRun = errors.New("verify command did not run")

// wrapperExited71 is what the floor records for a check whose sandbox wrapper
// exited 71 before the command itself started.
var wrapperExited71 = orchestrator.VerifyResult{Commands: []orchestrator.CommandResult{{
	Argv: []string{"go", "test", "./..."}, ExitCode: -1,
	Execution: &orchestrator.Execution{
		Mode: "confined", Backend: "sandbox-exec", Outcome: orchestrator.ExecSetupFailed,
		Reason: "sandbox wrapper sandbox-exec exited (exit status 71) before starting the command",
	},
}}}

// attemptOutcome is the part of a stopped run these tests pin.
type attemptOutcome struct {
	Status       orchestrator.RunStatus
	LastStage    orchestrator.RunStatus
	HaltKind     orchestrator.HaltKind
	HaltCategory orchestrator.HaltCategory
	HaltReason   string
	Attempt      int
	HeadSHA      string
	WriterCalls  int
	VerifyCalls  int
	ReviewCalls  int
}

func runAttempts(t *testing.T, ws *stubWorkspace, verifier *stubVerifier, agents *stubAgents) attemptOutcome {
	t.Helper()
	ws.files = fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}
	eng := &orchestrator.Engine{Store: newMemStore(), Workspace: ws, Verifier: verifier, Agents: agents}
	got, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("attempts"))
	if err != nil {
		t.Fatalf("StartNew() unexpected err: %v", err)
	}
	return attemptOutcome{
		Status: got.Status, LastStage: got.LastStage, HaltKind: got.HaltKind, HaltCategory: got.HaltCategory, HaltReason: got.HaltReason,
		Attempt: got.Attempt, HeadSHA: got.HeadSHA,
		WriterCalls: agents.writerCalls, VerifyCalls: len(verifier.specs), ReviewCalls: agents.reviewCalls,
	}
}

const approve = `{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}`

func red(code int) orchestrator.VerifyResult {
	return orchestrator.VerifyResult{Commands: []orchestrator.CommandResult{{Argv: []string{"go", "test", "./..."}, ExitCode: code}}}
}

// TestEngineVerifyAttribution pins the regression from the review: the same
// exit code means repair only when the check actually ran.
func TestEngineVerifyAttribution(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		verifier *stubVerifier
		want     attemptOutcome
	}{
		"StartNew when the verify check never ran halts as infra not_started at verifying without spending an attempt": {
			verifier: &stubVerifier{
				results: []orchestrator.VerifyResult{wrapperExited71},
				errs:    []error{fmt.Errorf("sandbox wrapper exited (exit status 71) before starting the command: %w", errCheckNotRun)},
			},
			want: attemptOutcome{
				Status: orchestrator.StatusHalted, LastStage: orchestrator.StatusVerifying, HaltKind: orchestrator.HaltInfra,
				HaltCategory: orchestrator.HaltNotStarted,
				HaltReason:   "sandbox wrapper exited (exit status 71) before starting the command: verify command did not run",
				Attempt:      1, HeadSHA: "commit-1", WriterCalls: 1, VerifyCalls: 1, ReviewCalls: 0,
			},
		},
		"StartNew when a check ran and exited 71 repairs, then halts as code at max_attempts": {
			verifier: &stubVerifier{results: []orchestrator.VerifyResult{red(71), red(71)}},
			want: attemptOutcome{
				Status: orchestrator.StatusHalted, LastStage: orchestrator.StatusVerifying, HaltKind: orchestrator.HaltCode,
				HaltCategory: orchestrator.HaltBudget,
				HaltReason:   "verification floor failed after max_attempts",
				Attempt:      2, HeadSHA: "commit-2", WriterCalls: 2, VerifyCalls: 2, ReviewCalls: 0,
			},
		},
		"StartNew when a check ran and exited 71 once repairs and reaches review": {
			verifier: &stubVerifier{results: []orchestrator.VerifyResult{red(71), {Green: true}}},
			want: attemptOutcome{
				Status: orchestrator.StatusNeedsHuman, Attempt: 2, HeadSHA: "commit-2", WriterCalls: 2, VerifyCalls: 2, ReviewCalls: 1,
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := runAttempts(t, &stubWorkspace{}, tc.verifier, &stubAgents{reviewOutputs: []string{approve}})
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("run outcome mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestEngineWriterAttempts(t *testing.T) {
	t.Parallel()

	timedOut := fmt.Errorf("claude turn ran past 1m0s: %w", orchestrator.ErrTurnTimedOut)
	cases := map[string]struct {
		ws       *stubWorkspace
		agents   *stubAgents
		verifier *stubVerifier
		want     attemptOutcome
	}{
		"StartNew when the writer times out with budget left spends the attempt and writes again": {
			ws:       &stubWorkspace{},
			agents:   &stubAgents{writerErrs: []error{timedOut}, reviewOutputs: []string{approve}},
			verifier: &stubVerifier{},
			want: attemptOutcome{
				Status: orchestrator.StatusNeedsHuman, Attempt: 2, HeadSHA: "commit-1", WriterCalls: 2, VerifyCalls: 1, ReviewCalls: 1,
			},
		},
		"StartNew when the writer times out on every attempt halts as code at writing": {
			ws:       &stubWorkspace{},
			agents:   &stubAgents{writerErrs: []error{timedOut, timedOut}},
			verifier: &stubVerifier{results: []orchestrator.VerifyResult{red(1)}},
			want: attemptOutcome{
				Status: orchestrator.StatusHalted, LastStage: orchestrator.StatusWriting, HaltKind: orchestrator.HaltCode,
				HaltCategory: orchestrator.HaltBudget,
				HaltReason:   "writer timed out after max_attempts",
				Attempt:      2, HeadSHA: "base-sha", WriterCalls: 2,
			},
		},
		"StartNew when a repair attempt changes nothing halts as code without verifying again": {
			ws:       &stubWorkspace{noChange: map[int]bool{2: true}},
			agents:   &stubAgents{},
			verifier: &stubVerifier{results: []orchestrator.VerifyResult{red(1)}},
			want: attemptOutcome{
				Status: orchestrator.StatusHalted, LastStage: orchestrator.StatusWriting, HaltKind: orchestrator.HaltCode,
				HaltCategory: orchestrator.HaltNoChange,
				HaltReason:   "writer produced no changes",
				Attempt:      2, HeadSHA: "commit-1", WriterCalls: 2, VerifyCalls: 1,
			},
		},
		"StartNew when the writer fails to start halts as infra not_started without spending an attempt": {
			ws: &stubWorkspace{},
			agents: &stubAgents{
				writerErrs: []error{errors.New(`claude turn: executable "claude" not found in the execution environment: agent turn did not start`)},
				writerExecs: []*orchestrator.Execution{{
					Mode: "confined", Backend: "sandbox-exec", Outcome: orchestrator.ExecStartFailed,
					Reason: `executable "claude" not found in the execution environment`,
				}},
			},
			verifier: &stubVerifier{results: []orchestrator.VerifyResult{red(1)}},
			want: attemptOutcome{
				Status: orchestrator.StatusHalted, LastStage: orchestrator.StatusWriting, HaltKind: orchestrator.HaltInfra,
				HaltCategory: orchestrator.HaltNotStarted,
				HaltReason:   `claude turn: executable "claude" not found in the execution environment: agent turn did not start`,
				Attempt:      1, HeadSHA: "base-sha", WriterCalls: 1,
			},
		},
		"StartNew when the writer fails before launching any process halts as an infra prerequisite without spending an attempt": {
			ws:       &stubWorkspace{},
			agents:   &stubAgents{writerErrs: []error{errors.New(`claude turn: executable "claude" not found`)}},
			verifier: &stubVerifier{results: []orchestrator.VerifyResult{red(1)}},
			want: attemptOutcome{
				Status: orchestrator.StatusHalted, LastStage: orchestrator.StatusWriting, HaltKind: orchestrator.HaltInfra,
				HaltCategory: orchestrator.HaltPrerequisite,
				HaltReason:   `claude turn: executable "claude" not found`,
				Attempt:      1, HeadSHA: "base-sha", WriterCalls: 1,
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := runAttempts(t, tc.ws, tc.verifier, tc.agents)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("run outcome mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestEngineWriterTimeoutRecord(t *testing.T) {
	t.Parallel()

	t.Run("StartNew when the writer times out records it and tells the next attempt", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{writerErrs: []error{orchestrator.ErrTurnTimedOut}, reviewOutputs: []string{approve}}
		eng := &orchestrator.Engine{
			Store:     newMemStore(),
			Workspace: &stubWorkspace{files: fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}},
			Verifier:  &stubVerifier{},
			Agents:    agents,
		}
		got, err := eng.StartNew(context.Background(), validTestConfig(), validTestTask("timeout-record"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if len(got.Attempts) < 1 || !got.Attempts[0].WriterTimedOut || got.Attempts[0].CommitSHA != "" {
			t.Errorf("Attempts[0] = %+v, want a timed-out attempt with no checkpoint", got.Attempts)
		}
		second := agents.specs[1]
		if second.Role != orchestrator.RoleWriter || !strings.Contains(second.Prompt, "ran out of time") {
			t.Errorf("second writer prompt does not mention the timeout:\n%s", second.Prompt)
		}
	})
}

func TestEngineResume(t *testing.T) {
	t.Parallel()

	newEngine := func(ws *stubWorkspace, verifier *stubVerifier, agents *stubAgents) *orchestrator.Engine {
		ws.files = fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}
		return &orchestrator.Engine{Store: newMemStore(), Workspace: ws, Verifier: verifier, Agents: agents}
	}
	resume := func(t *testing.T, eng *orchestrator.Engine, r orchestrator.Run) orchestrator.Run {
		t.Helper()
		if err := eng.PrepareResume(&r); err != nil {
			t.Fatalf("PrepareResume() unexpected err: %v", err)
		}
		got, err := eng.RunUntilStop(t.Context(), r)
		if err != nil {
			t.Fatalf("RunUntilStop() unexpected err: %v", err)
		}
		return got
	}
	failing := red(1)
	failing.OutputTail = "--- FAIL: TestAdd"

	t.Run("Resume when a repair writer turn failed still tells the writer what failed", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{writerErrs: []error{nil, errors.New("login expired")}, reviewOutputs: []string{approve}}
		eng := newEngine(&stubWorkspace{}, &stubVerifier{results: []orchestrator.VerifyResult{failing}}, agents)
		halted, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("resume-context"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		got := resume(t, eng, halted)
		if prompt := agents.specs[2].Prompt; !strings.Contains(prompt, "--- FAIL: TestAdd") {
			t.Errorf("resumed writer prompt lost the failure:\n%s", prompt)
		}
		if len(got.PriorHalts) != 1 || got.PriorHalts[0].Reason != "login expired" {
			t.Errorf("PriorHalts = %+v, want the failed writer turn", got.PriorHalts)
		}
	})

	t.Run("Resume when the new reviewer turn fails drops the earlier verdict and keeps it in history", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{reviewOutputs: []string{"not json"}}
		eng := newEngine(&stubWorkspace{}, &stubVerifier{}, agents)
		halted, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("resume-review"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		halted.Attempts[0].Review = &orchestrator.ReviewResult{Decision: orchestrator.VerdictRevise}
		agents.reviewErr = errors.New("no login")
		got := resume(t, eng, halted)
		if got.Attempts[0].Review != nil {
			t.Errorf("Review = %+v, want none for a turn that gave no verdict", got.Attempts[0].Review)
		}
		if p := got.PriorHalts; len(p) != 1 || p[0].Attempt == nil || p[0].Attempt.Review == nil {
			t.Errorf("PriorHalts = %+v, want the earlier verdict", p)
		}
	})

	t.Run("StartNew when a repair writer times out still tells the next attempt what failed", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{writerErrs: []error{nil, orchestrator.ErrTurnTimedOut}, reviewOutputs: []string{approve}}
		eng := newEngine(&stubWorkspace{}, &stubVerifier{results: []orchestrator.VerifyResult{failing}}, agents)
		cfg := validTestConfig()
		cfg.MaxAttempts = 3
		if _, err := eng.StartNew(t.Context(), cfg, validTestTask("timeout-context")); err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if prompt := agents.specs[2].Prompt; !strings.Contains(prompt, "--- FAIL: TestAdd") || !strings.Contains(prompt, "ran out of time") {
			t.Errorf("third writer prompt = %s, want the timeout and the earlier failure", prompt)
		}
	})
}

func TestEnginePrepareResumeRefuses(t *testing.T) {
	t.Parallel()

	cases := map[string]orchestrator.HaltCategory{
		"PrepareResume when the budget is spent refuses":             orchestrator.HaltBudget,
		"PrepareResume when a turn left its file mask refuses":       orchestrator.HaltScope,
		"PrepareResume when the writer changed nothing refuses":      orchestrator.HaltNoChange,
		"PrepareResume when an older record has no category refuses": "",
	}
	for name, category := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := orchestrator.Run{Status: orchestrator.StatusHalted, LastStage: orchestrator.StatusWriting, HaltKind: orchestrator.HaltCode, HaltCategory: category}
			err := (&orchestrator.Engine{}).PrepareResume(&r)
			if !errors.Is(err, orchestrator.ErrResumeRefused) {
				t.Fatalf("PrepareResume() err = %v, want ErrResumeRefused", err)
			}
			if r.Status != orchestrator.StatusHalted {
				t.Errorf("Status = %q, want it left halted", r.Status)
			}
		})
	}
}
