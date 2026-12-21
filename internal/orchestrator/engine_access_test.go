package orchestrator_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestEngineInconclusiveReview(t *testing.T) {
	t.Parallel()

	const blocker = `{"path":"internal/parser.go","line":1,"quote":"x","claim":"bug","blocking":true}`
	cases := map[string]struct {
		verdict string
		kept    [][]orchestrator.Finding
	}{
		"StartNew when a blind reviewer approves halts as inconclusive": {
			verdict: `{"verdict":"approve","access":"insufficient","findings":[],"not_checked":["callers of Parse"]}`,
		},
		"StartNew when a blind reviewer asks for revision does not send the writer back": {
			verdict: `{"verdict":"revise","access":"insufficient","findings":[` + blocker + `],"not_checked":["callers of Parse"]}`,
		},
		"StartNew when a blind reviewer asks for revision without a blocker halts as inconclusive": {
			verdict: `{"verdict":"revise","access":"insufficient","findings":[],"not_checked":["callers of Parse"]}`,
		},
		"StartNew when a blind reviewer cites nothing that verifies halts as inconclusive": {
			verdict: `{"verdict":"revise","access":"insufficient","findings":[` + blocker + `],"not_checked":["callers of Parse"]}`,
			kept:    [][]orchestrator.Finding{{}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			agents := &stubAgents{reviewOutputs: []string{tc.verdict, approve}}
			ws := &stubWorkspace{files: fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}, keptFindings: tc.kept}
			eng := &orchestrator.Engine{Store: newMemStore(), Workspace: ws, Verifier: &stubVerifier{}, Agents: agents}

			got, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("blind"))
			if err != nil {
				t.Fatalf("StartNew() unexpected err: %v", err)
			}
			if got.Status != orchestrator.StatusHalted || got.LastStage != orchestrator.StatusReviewing ||
				got.HaltKind != orchestrator.HaltInfra || got.HaltCategory != orchestrator.HaltInconclusive {
				t.Fatalf("StartNew() = (%q, last=%q, %q, %q), want an infra inconclusive halt at reviewing",
					got.Status, got.LastStage, got.HaltKind, got.HaltCategory)
			}
			if got.Attempt != 1 || agents.writerCalls != 1 {
				t.Errorf("attempt = %d, writer calls = %d, want no attempt spent", got.Attempt, agents.writerCalls)
			}
			for _, want := range []string{"could not see", "sluice resume", "callers of Parse"} {
				if !strings.Contains(got.HaltReason, want) {
					t.Errorf("HaltReason = %q, want it to contain %q", got.HaltReason, want)
				}
			}

			if err := eng.PrepareResume(&got); err != nil {
				t.Fatalf("PrepareResume() unexpected err: %v", err)
			}
			resumed, err := eng.RunUntilStop(t.Context(), got)
			if err != nil {
				t.Fatalf("RunUntilStop() unexpected err: %v", err)
			}
			if resumed.Status != orchestrator.StatusNeedsHuman || agents.writerCalls != 1 {
				t.Errorf("resumed = %q with %d writer calls, want a second review only", resumed.Status, agents.writerCalls)
			}
		})
	}
}

func TestEngineVerdictAccess(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		verdict  string
		status   orchestrator.RunStatus
		category orchestrator.HaltCategory
	}{
		"StartNew when the verdict has no access field halts as an invalid verdict": {
			verdict: `{"verdict":"approve","findings":[],"not_checked":[]}`,
			status:  orchestrator.StatusHalted, category: orchestrator.HaltBadVerdict,
		},
		"StartNew when not_checked mentions the diff but access is sufficient is approved": {
			verdict: `{"verdict":"approve","access":"sufficient","findings":[],"not_checked":["callers outside the diff"]}`,
			status:  orchestrator.StatusNeedsHuman,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := &stubWorkspace{files: fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}}
			eng := &orchestrator.Engine{Store: newMemStore(), Workspace: ws, Verifier: &stubVerifier{}, Agents: &stubAgents{reviewOutputs: []string{tc.verdict}}}
			got, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("access"))
			if err != nil {
				t.Fatalf("StartNew() unexpected err: %v", err)
			}
			if got.Status != tc.status || got.HaltCategory != tc.category {
				t.Errorf("StartNew() = (%q, %q), want (%q, %q)", got.Status, got.HaltCategory, tc.status, tc.category)
			}
		})
	}
}
