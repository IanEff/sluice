package orchestrator_test

import (
	"errors"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// haltEvidence is what a halted run must explain about itself.
type haltEvidence struct {
	LastStage orchestrator.RunStatus
	Kind      orchestrator.HaltKind
	Category  orchestrator.HaltCategory
	Reason    string
}

func startEvidenceRun(t *testing.T, verifier *stubVerifier, agents *stubAgents) orchestrator.Run {
	t.Helper()
	eng := &orchestrator.Engine{
		Store:     newMemStore(),
		Workspace: &stubWorkspace{files: fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}},
		Verifier:  verifier,
		Agents:    agents,
	}
	got, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("evidence"))
	if err != nil {
		t.Fatalf("StartNew() unexpected err: %v", err)
	}
	return got
}

func halted(r orchestrator.Run) haltEvidence {
	return haltEvidence{LastStage: r.LastStage, Kind: r.HaltKind, Category: r.HaltCategory, Reason: r.HaltReason}
}

func TestEngineHaltEvidence(t *testing.T) {
	t.Parallel()

	exit3 := 3
	ranWriter := &orchestrator.Execution{Mode: "confined", Backend: "sandbox-exec", Started: true, Outcome: orchestrator.ExecExited, ExitCode: &exit3, DurationMS: 40}

	t.Run("StartNew when the reviewer has no usable login keeps the adapter's reason and records no reviewer process", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{reviewErr: errors.New("codex turn: no vendor login usable inside the sandbox: set OPENAI_API_KEY or run codex login")}
		got := startEvidenceRun(t, &stubVerifier{}, agents)

		want := haltEvidence{
			LastStage: orchestrator.StatusReviewing, Kind: orchestrator.HaltInfra, Category: orchestrator.HaltPrerequisite,
			Reason: "codex turn: no vendor login usable inside the sandbox: set OPENAI_API_KEY or run codex login",
		}
		if diff := cmp.Diff(want, halted(got)); diff != "" {
			t.Errorf("halt mismatch (-want +got):\n%s", diff)
		}
		att := got.Attempts[0]
		if att.Verify == nil || !att.Verify.Green {
			t.Errorf("Attempts[0].Verify = %+v, want the green floor kept", att.Verify)
		}
		if diff := cmp.Diff(&orchestrator.TurnRecord{Vendor: "codex", Model: "gpt-5.1-codex-2025-11-13"}, att.Reviewer); diff != "" {
			t.Errorf("Attempts[0].Reviewer mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("StartNew when the reviewer process never starts records the attempt as not started", func(t *testing.T) {
		t.Parallel()
		notStarted := &orchestrator.Execution{Mode: "confined", Backend: "sandbox-exec", Outcome: orchestrator.ExecSetupFailed, Reason: "sandbox wrapper sandbox-exec exited (exit status 65) before starting the command"}
		got := startEvidenceRun(t, &stubVerifier{}, &stubAgents{reviewErr: errors.New("codex turn did not start"), reviewExec: notStarted})
		if got.HaltCategory != orchestrator.HaltNotStarted {
			t.Errorf("HaltCategory = %q, want %q", got.HaltCategory, orchestrator.HaltNotStarted)
		}
		if diff := cmp.Diff(notStarted, got.Attempts[0].Reviewer.Execution); diff != "" {
			t.Errorf("reviewer execution mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("StartNew when the writer exits non-zero records its execution and a specific reason", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{writerOutputs: []orchestrator.TurnOutput{{ExitCode: 3, Stderr: "SECRET=hunter2", Execution: ranWriter}}}
		got := startEvidenceRun(t, &stubVerifier{}, agents)

		want := haltEvidence{
			LastStage: orchestrator.StatusWriting, Kind: orchestrator.HaltInfra, Category: orchestrator.HaltAgentFailed,
			Reason: "writer exited with code 3",
		}
		if diff := cmp.Diff(want, halted(got)); diff != "" {
			t.Errorf("halt mismatch (-want +got):\n%s", diff)
		}
		wantTurn := &orchestrator.TurnRecord{Vendor: "claude", Model: "claude-sonnet-4-5-20250929", Execution: ranWriter}
		if diff := cmp.Diff(wantTurn, got.Attempts[0].Writer); diff != "" {
			t.Errorf("Attempts[0].Writer mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("StartNew when the second verify command never starts keeps the first command's result", func(t *testing.T) {
		t.Parallel()
		zero := 0
		partial := orchestrator.VerifyResult{Commands: []orchestrator.CommandResult{
			{Argv: []string{"go", "vet", "./..."}, ExitCode: 0, Execution: &orchestrator.Execution{Mode: "confined", Started: true, Outcome: orchestrator.ExecExited, ExitCode: &zero}},
			{Argv: []string{"golangci-lint", "run"}, ExitCode: -1, Execution: &orchestrator.Execution{Mode: "confined", Outcome: orchestrator.ExecStartFailed, Reason: `executable "golangci-lint" not found in the execution environment`}},
		}}
		verifier := &stubVerifier{results: []orchestrator.VerifyResult{partial}, errs: []error{errCheckNotRun}}
		got := startEvidenceRun(t, verifier, &stubAgents{})

		if got.HaltCategory != orchestrator.HaltNotStarted || got.LastStage != orchestrator.StatusVerifying {
			t.Errorf("halt = %+v, want not_started at verifying", halted(got))
		}
		want := partial
		want.SHA = "commit-1" // the commit the partial floor ran on
		if diff := cmp.Diff(&want, got.Attempts[0].Verify); diff != "" {
			t.Errorf("Attempts[0].Verify mismatch (-want +got):\n%s", diff)
		}
	})
}
