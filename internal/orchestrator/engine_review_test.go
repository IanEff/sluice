package orchestrator_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestEngineReviewerEarlierFindings(t *testing.T) {
	t.Parallel()

	const (
		firstReview = `{"verdict":"revise","access":"sufficient","findings":[` +
			`{"path":"a.go","line":1,"quote":"q1","claim":"kept-first","blocking":true},` +
			`{"path":"a.go","line":2,"quote":"q2","claim":"dropped-first","blocking":true}],"not_checked":[]}`
		secondReview = `{"verdict":"revise","access":"sufficient","findings":[{"path":"b.go","line":1,"quote":"q3","claim":"kept-second","blocking":true}],"not_checked":[]}`
	)
	kept := []orchestrator.Finding{{Path: "a.go", Line: 1, Quote: "q1", Claim: "kept-first", Blocking: true}}

	// start runs a task whose first review keeps one of two findings and whose
	// second reviewer turn prints second.
	start := func(t *testing.T, second string, secondKept []orchestrator.Finding) (*orchestrator.Engine, *stubAgents, orchestrator.Run) {
		t.Helper()
		agents := &stubAgents{reviewOutputs: []string{firstReview, second, approve}}
		ws := &stubWorkspace{
			files:        fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}},
			keptFindings: [][]orchestrator.Finding{kept, secondKept},
		}
		eng := &orchestrator.Engine{Store: newMemStore(), Workspace: ws, Verifier: &stubVerifier{}, Agents: agents}
		got, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("earlier"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		return eng, agents, got
	}
	reviewerPrompts := func(agents *stubAgents) []string {
		var prompts []string
		for _, spec := range agents.specs {
			if spec.Role == orchestrator.RoleReviewer {
				prompts = append(prompts, spec.Prompt)
			}
		}
		return prompts
	}
	resume := func(t *testing.T, eng *orchestrator.Engine, r orchestrator.Run) {
		t.Helper()
		if err := eng.PrepareResume(&r); err != nil {
			t.Fatalf("PrepareResume() unexpected err: %v", err)
		}
		if _, err := eng.RunUntilStop(t.Context(), r); err != nil {
			t.Fatalf("RunUntilStop() unexpected err: %v", err)
		}
	}
	checkRepairPrompt := func(t *testing.T, prompt string) {
		t.Helper()
		if !strings.Contains(prompt, `"claim":"kept-first"`) {
			t.Errorf("repair review prompt lacks the earlier kept finding:\n%s", prompt)
		}
		for _, absent := range []string{"dropped-first", "kept-second"} {
			if strings.Contains(prompt, absent) {
				t.Errorf("repair review prompt contains %q:\n%s", absent, prompt)
			}
		}
	}

	t.Run("StartNew when the reviewer is asked again after a repair shows only the earlier kept findings", func(t *testing.T) {
		t.Parallel()
		_, agents, _ := start(t, approve, nil)
		prompts := reviewerPrompts(agents)
		if len(prompts) != 2 {
			t.Fatalf("got %d reviewer turns, want 2", len(prompts))
		}
		if strings.Contains(prompts[0], "<earlier-findings>") {
			t.Errorf("first review prompt has earlier findings:\n%s", prompts[0])
		}
		checkRepairPrompt(t, prompts[1])
	})

	// A revise verdict whose citations are all dropped halts as infrastructure
	// after recording a review on the attempt that is then reviewed again.
	halting := map[string]struct {
		second     string
		secondKept []orchestrator.Finding
	}{
		"Resume when the repair review gave no usable verdict repeats the same prompt": {
			second: "not json",
		},
		"Resume when the repair review recorded a verdict before halting repeats the same prompt": {
			second:     secondReview,
			secondKept: []orchestrator.Finding{{Path: "b.go", Line: 1, Quote: "q3", Claim: "kept-second"}},
		},
	}
	for name, tc := range halting {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eng, agents, halted := start(t, tc.second, tc.secondKept)
			if halted.Status != orchestrator.StatusHalted || halted.HaltKind != orchestrator.HaltInfra {
				t.Fatalf("StartNew() = (%q, %q), want halted as infra", halted.Status, halted.HaltKind)
			}
			resume(t, eng, halted)
			prompts := reviewerPrompts(agents)
			if len(prompts) != 3 {
				t.Fatalf("got %d reviewer turns, want 3", len(prompts))
			}
			checkRepairPrompt(t, prompts[2])
			if diff := cmp.Diff(prompts[1], prompts[2]); diff != "" {
				t.Errorf("resumed review prompt mismatch (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("Resume when sluice stopped during the repair review shows the same earlier findings", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{reviewOutputs: []string{firstReview, approve, approve}}
		ws := &stubWorkspace{
			files:        fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}},
			keptFindings: [][]orchestrator.Finding{kept},
		}
		eng := &orchestrator.Engine{Store: newMemStore(), Workspace: ws, Verifier: &stubVerifier{}, Agents: agents}
		var stuck orchestrator.Run
		eng.OnStep = func(r orchestrator.Run) {
			if r.Status == orchestrator.StatusReviewing && r.Attempt == 2 {
				stuck = r
			}
		}
		if _, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("earlier")); err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		eng.OnStep = nil
		if err := eng.RecoverInterrupted(&stuck); err != nil {
			t.Fatalf("RecoverInterrupted() unexpected err: %v", err)
		}
		resume(t, eng, stuck)
		prompts := reviewerPrompts(agents)
		if len(prompts) != 3 {
			t.Fatalf("got %d reviewer turns, want 3", len(prompts))
		}
		checkRepairPrompt(t, prompts[2])
		if diff := cmp.Diff(prompts[1], prompts[2]); diff != "" {
			t.Errorf("resumed review prompt mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("StartNew when a verify failure separates two reviews still shows the older findings", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{reviewOutputs: []string{firstReview, approve}}
		ws := &stubWorkspace{
			files:        fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}},
			keptFindings: [][]orchestrator.Finding{kept},
		}
		verifier := &stubVerifier{results: []orchestrator.VerifyResult{{Green: true}, red(1), {Green: true}}}
		eng := &orchestrator.Engine{Store: newMemStore(), Workspace: ws, Verifier: verifier, Agents: agents}
		cfg := validTestConfig()
		cfg.MaxAttempts = 3
		if _, err := eng.StartNew(t.Context(), cfg, validTestTask("earlier")); err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		prompts := reviewerPrompts(agents)
		if len(prompts) != 2 {
			t.Fatalf("got %d reviewer turns, want 2", len(prompts))
		}
		checkRepairPrompt(t, prompts[1])
	})
}
