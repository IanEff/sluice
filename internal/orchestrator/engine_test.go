package orchestrator_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestEngineOnStepTransitions(t *testing.T) {
	type stepSnapshot struct {
		Status          orchestrator.RunStatus
		Attempt         int
		HeadSHA         string
		AttemptVerified bool
		AttemptReviewed bool
		HaltKind        orchestrator.HaltKind
	}

	cases := map[string]struct {
		verifyResults []orchestrator.VerifyResult
		reviewOutputs []string
		keptFindings  [][]orchestrator.Finding
		violations    map[int][]string
		wantSteps     []stepSnapshot
		wantTerminal  orchestrator.RunStatus
	}{
		"StartNew when verify fails once then passes and reviewer approves emits each persisted transition": {
			verifyResults: []orchestrator.VerifyResult{
				{Green: false, OutputTail: "--- FAIL: TestParser"},
				{Green: true},
			},
			reviewOutputs: []string{
				`{"verdict":"approve","access":"sufficient","findings":[],"not_checked":["network"]}`,
			},
			wantSteps: []stepSnapshot{
				{Status: orchestrator.StatusQueued, Attempt: 0},
				{Status: orchestrator.StatusBaselining, Attempt: 1, HeadSHA: "base-sha"},
				{Status: orchestrator.StatusWriting, Attempt: 1, HeadSHA: "base-sha"},
				{Status: orchestrator.StatusVerifying, Attempt: 1, HeadSHA: "commit-1"},
				{Status: orchestrator.StatusWriting, Attempt: 2, HeadSHA: "commit-1", AttemptVerified: true},
				{Status: orchestrator.StatusVerifying, Attempt: 2, HeadSHA: "commit-2"},
				{Status: orchestrator.StatusReviewing, Attempt: 2, HeadSHA: "commit-2", AttemptVerified: true},
				{Status: orchestrator.StatusNeedsHuman, Attempt: 2, HeadSHA: "commit-2", AttemptVerified: true, AttemptReviewed: true},
			},
			wantTerminal: orchestrator.StatusNeedsHuman,
		},
		"StartNew when writer violates FileMask emits halted transition with code HaltKind": {
			violations: map[int][]string{
				1: {".github/workflows/ci.yml"},
			},
			wantSteps: []stepSnapshot{
				{Status: orchestrator.StatusQueued, Attempt: 0},
				{Status: orchestrator.StatusBaselining, Attempt: 1, HeadSHA: "base-sha"},
				{Status: orchestrator.StatusWriting, Attempt: 1, HeadSHA: "base-sha"},
				{Status: orchestrator.StatusHalted, Attempt: 1, HeadSHA: "base-sha", HaltKind: orchestrator.HaltCode},
			},
			wantTerminal: orchestrator.StatusHalted,
		},
		"StartNew when reviewer emits malformed JSON fails closed and emits halted transition with infra HaltKind": {
			verifyResults: []orchestrator.VerifyResult{
				{Green: true},
			},
			reviewOutputs: []string{
				"looks fine to me, no json here",
			},
			wantSteps: []stepSnapshot{
				{Status: orchestrator.StatusQueued, Attempt: 0},
				{Status: orchestrator.StatusBaselining, Attempt: 1, HeadSHA: "base-sha"},
				{Status: orchestrator.StatusWriting, Attempt: 1, HeadSHA: "base-sha"},
				{Status: orchestrator.StatusVerifying, Attempt: 1, HeadSHA: "commit-1"},
				{Status: orchestrator.StatusReviewing, Attempt: 1, HeadSHA: "commit-1", AttemptVerified: true},
				{Status: orchestrator.StatusHalted, Attempt: 1, HeadSHA: "commit-1", AttemptVerified: true, HaltKind: orchestrator.HaltInfra},
			},
			wantTerminal: orchestrator.StatusHalted,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			store := newMemStore()
			ws := &stubWorkspace{
				files:        fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}},
				violations:   tc.violations,
				keptFindings: tc.keptFindings,
			}
			verifier := &stubVerifier{results: tc.verifyResults}
			agents := &stubAgents{reviewOutputs: tc.reviewOutputs}

			var captured []orchestrator.Run
			tick := 0
			baseTime := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)

			eng := &orchestrator.Engine{
				Store:     store,
				Workspace: ws,
				Verifier:  verifier,
				Agents:    agents,
				Now: func() time.Time {
					tick++
					return baseTime.Add(time.Duration(tick) * time.Second)
				},
				OnStep: func(r orchestrator.Run) {
					persisted, err := store.Load(context.Background(), r.ID)
					if err != nil {
						t.Errorf("OnStep fired before run %q was persisted: %v", r.ID, err)
						return
					}
					if persisted.Status != r.Status {
						t.Errorf("persisted status = %q, OnStep status = %q", persisted.Status, r.Status)
					}
					captured = append(captured, r)
				},
			}

			gotRun, err := eng.StartNew(context.Background(), validTestConfig(), validTestTask("fix-parser"))
			if err != nil {
				t.Fatalf("StartNew() unexpected err: %v", err)
			}
			if gotRun.Status != tc.wantTerminal {
				t.Fatalf("StartNew() terminal status = %q, want %q (halt reason: %q)", gotRun.Status, tc.wantTerminal, gotRun.HaltReason)
			}

			var gotSteps []stepSnapshot
			for _, r := range captured {
				snap := stepSnapshot{
					Status:   r.Status,
					Attempt:  r.Attempt,
					HeadSHA:  r.HeadSHA,
					HaltKind: r.HaltKind,
				}
				if len(r.Attempts) > 0 {
					last := r.Attempts[len(r.Attempts)-1]
					snap.AttemptVerified = last.Verify != nil
					snap.AttemptReviewed = last.Review != nil
				}
				gotSteps = append(gotSteps, snap)
			}

			if diff := cmp.Diff(tc.wantSteps, gotSteps); diff != "" {
				t.Errorf("OnStep snapshots mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestEngineOnStepNilAndResume(t *testing.T) {
	store := newMemStore()
	ws := &stubWorkspace{
		files: fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}},
	}
	verifier := &stubVerifier{
		results: []orchestrator.VerifyResult{{Green: true}},
	}
	agents := &stubAgents{
		reviewOutputs: []string{
			"malformed reviewer output on first try",
			`{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}`,
		},
	}

	// First run with OnStep == nil halts fail-closed on malformed reviewer output.
	eng := &orchestrator.Engine{
		Store:     store,
		Workspace: ws,
		Verifier:  verifier,
		Agents:    agents,
	}
	halted, err := eng.StartNew(context.Background(), validTestConfig(), validTestTask("resume-demo"))
	if err != nil {
		t.Fatalf("StartNew() unexpected err: %v", err)
	}
	if halted.Status != orchestrator.StatusHalted || halted.LastStage != orchestrator.StatusReviewing {
		t.Fatalf("StartNew() = (%q, last=%q), want (%q, last=%q)", halted.Status, halted.LastStage, orchestrator.StatusHalted, orchestrator.StatusReviewing)
	}

	// Resume from StatusReviewing with OnStep attached; only the resumed transition fires.
	if err := eng.PrepareResume(&halted); err != nil {
		t.Fatalf("PrepareResume() unexpected err: %v", err)
	}
	var resumedStatuses []orchestrator.RunStatus
	eng.OnStep = func(r orchestrator.Run) {
		resumedStatuses = append(resumedStatuses, r.Status)
	}
	resumed, err := eng.RunUntilStop(context.Background(), halted)
	if err != nil {
		t.Fatalf("RunUntilStop() unexpected err: %v", err)
	}
	if resumed.Status != orchestrator.StatusNeedsHuman {
		t.Fatalf("RunUntilStop() status = %q, want %q", resumed.Status, orchestrator.StatusNeedsHuman)
	}
	want := []orchestrator.RunStatus{orchestrator.StatusNeedsHuman}
	if diff := cmp.Diff(want, resumedStatuses); diff != "" {
		t.Errorf("resumed OnStep statuses mismatch (-want +got):\n%s", diff)
	}
}

func TestEngineBackpressureRefusesBeforeOnStep(t *testing.T) {
	store := newMemStore()
	_ = store.Save(context.Background(), orchestrator.Run{
		ID:     "waiting-1",
		Status: orchestrator.StatusNeedsHuman,
		Task:   orchestrator.Task{ID: "waiting-1"},
	})

	called := false
	cfg := validTestConfig()
	cfg.MaxNeedsHuman = 1

	eng := &orchestrator.Engine{
		Store: store,
		OnStep: func(orchestrator.Run) {
			called = true
		},
	}

	_, err := eng.StartNew(context.Background(), cfg, validTestTask("blocked-2"))
	if !errors.Is(err, orchestrator.ErrBackPressureFull) {
		t.Fatalf("StartNew() err = %v, want %v", err, orchestrator.ErrBackPressureFull)
	}
	if called {
		t.Error("OnStep was called despite backpressure refusal")
	}
}

func validTestConfig() orchestrator.Config {
	return orchestrator.Config{
		BaseBranch: "main",
		Verify:     [][]string{{"go", "test", "./..."}},
		Writer: orchestrator.AgentPin{
			Vendor: "claude",
			Model:  "claude-sonnet-4-5-20250929",
		},
		Reviewer: orchestrator.AgentPin{
			Vendor: "codex",
			Model:  "gpt-5.1-codex-2025-11-13",
		},
		MaxAttempts:    2,
		MaxNeedsHuman:  2,
		TurnTimeoutSec: 60,
	}
}

func validTestTask(id string) orchestrator.Task {
	return orchestrator.Task{
		ID:           id,
		Goal:         "Fix parser edge case",
		AllowedPaths: []string{"internal/**"},
	}
}

type memStore struct {
	runs map[string]orchestrator.Run
}

func newMemStore() *memStore {
	return &memStore{runs: make(map[string]orchestrator.Run)}
}

func (m *memStore) Save(_ context.Context, r orchestrator.Run) error {
	r.Attempts = slices.Clone(r.Attempts)
	r.NotChecked = slices.Clone(r.NotChecked)
	m.runs[r.ID] = r
	return nil
}

func (m *memStore) Load(_ context.Context, id string) (orchestrator.Run, error) {
	r, ok := m.runs[id]
	if !ok {
		return orchestrator.Run{}, fs.ErrNotExist
	}
	return r, nil
}

func (m *memStore) List(_ context.Context) ([]orchestrator.Run, error) {
	return slices.Collect(maps.Values(m.runs)), nil
}

func (m *memStore) Archive(_ context.Context, id string) error {
	delete(m.runs, id)
	return nil
}

type stubWorkspace struct {
	files   fstest.MapFS
	commits int
	// noChange lists writer turns (1-based, counting every writer
	// FinalizeTurn) that leave the worktree as they found it.
	noChange     map[int]bool
	writerTurns  int
	violations   map[int][]string
	keptFindings [][]orchestrator.Finding
	verifyCalls  int
}

func (w *stubWorkspace) Provision(_ context.Context, id, _ string) (string, string, string, error) {
	return "/tmp/worktrees/" + id, "sluice/" + id, "base-sha", nil
}

func (w *stubWorkspace) OpenDirFS(_ string) (fs.FS, error) {
	return w.files, nil
}

func (w *stubWorkspace) Tip(_ context.Context, _, _, since string) (orchestrator.BranchTip, error) {
	return orchestrator.BranchTip{SHA: since, OnBranch: true}, nil
}

func (w *stubWorkspace) ResetTo(_ context.Context, _, _ string) error {
	return nil
}

func (w *stubWorkspace) FinalizeTurn(_ context.Context, _ string, _ orchestrator.FileMask, commitMsg string) (string, []string, []string, error) {
	if commitMsg == "" {
		return fmt.Sprintf("commit-%d", w.commits), nil, nil, nil
	}
	w.writerTurns++
	if w.noChange[w.writerTurns] {
		if w.commits == 0 {
			return "base-sha", nil, nil, nil
		}
		return fmt.Sprintf("commit-%d", w.commits), nil, nil, nil
	}
	next := w.commits + 1
	if viols := w.violations[next]; len(viols) > 0 {
		return "base-sha", nil, viols, nil
	}
	w.commits = next
	return fmt.Sprintf("commit-%d", w.commits), []string{"internal/parser.go"}, nil, nil
}

func (w *stubWorkspace) VerifyFindings(_ context.Context, _ string, raw []orchestrator.Finding) ([]orchestrator.Finding, []orchestrator.DroppedFinding, error) {
	idx := w.verifyCalls
	w.verifyCalls++
	if idx < len(w.keptFindings) {
		return w.keptFindings[idx], nil, nil
	}
	return raw, nil, nil
}

func (w *stubWorkspace) Remove(_ context.Context, _ string, _ bool, _ string) error {
	return nil
}

type stubVerifier struct {
	results []orchestrator.VerifyResult
	// errs, indexed by call, are returned when non-nil, together with the
	// result at the same index as the partial floor.
	errs  []error
	calls int
	specs []orchestrator.VerifySpec
	// baselines, indexed by baseline call, replace the default green result;
	// baselineErr is returned with every baseline call.
	baselines     []orchestrator.VerifyResult
	baselineErr   error
	baselineSpecs []orchestrator.VerifySpec
}

func (v *stubVerifier) RunFloor(_ context.Context, spec orchestrator.VerifySpec) (orchestrator.VerifyResult, error) {
	if spec.Baseline {
		v.baselineSpecs = append(v.baselineSpecs, spec)
		if i := len(v.baselineSpecs) - 1; i < len(v.baselines) {
			return v.baselines[i], v.baselineErr
		}
		return orchestrator.VerifyResult{Green: true, Commands: []orchestrator.CommandResult{{Argv: []string{"go", "test"}}}}, v.baselineErr
	}
	v.specs = append(v.specs, spec)
	if i := len(v.specs) - 1; i < len(v.errs) && v.errs[i] != nil {
		var partial orchestrator.VerifyResult
		if i < len(v.results) {
			partial = v.results[i]
		}
		return partial, v.errs[i]
	}
	if v.calls >= len(v.results) {
		return orchestrator.VerifyResult{Green: true}, nil
	}
	res := v.results[v.calls]
	v.calls++
	return res, nil
}

type stubAgents struct {
	reviewOutputs []string
	reviewCalls   int
	// writerErrs, indexed by writer call, are returned when non-nil, along
	// with the writerExecs entry at the same index (nil when absent).
	writerErrs  []error
	writerExecs []*orchestrator.Execution
	// writerOutputs, indexed by writer call, replace the default success.
	writerOutputs []orchestrator.TurnOutput
	writerCalls   int
	// reviewErr, when non-nil, is returned for every reviewer call along with
	// reviewExec.
	reviewErr  error
	reviewExec *orchestrator.Execution
	specs      []orchestrator.TurnSpec
}

func (a *stubAgents) Invoke(_ context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	a.specs = append(a.specs, spec)
	if spec.Role == orchestrator.RoleWriter {
		i := a.writerCalls
		a.writerCalls++
		if i < len(a.writerErrs) && a.writerErrs[i] != nil {
			var out orchestrator.TurnOutput
			if i < len(a.writerExecs) {
				out.Execution = a.writerExecs[i]
			}
			return out, a.writerErrs[i]
		}
		if i < len(a.writerOutputs) {
			return a.writerOutputs[i], nil
		}
		return orchestrator.TurnOutput{ExitCode: 0, DurationMS: 10}, nil
	}
	if a.reviewErr != nil {
		a.reviewCalls++
		return orchestrator.TurnOutput{Execution: a.reviewExec}, a.reviewErr
	}
	var out string
	if a.reviewCalls < len(a.reviewOutputs) {
		out = a.reviewOutputs[a.reviewCalls]
	}
	a.reviewCalls++
	return orchestrator.TurnOutput{Stdout: out, ExitCode: 0, DurationMS: 12}, nil
}

func TestEngineSandboxRequirement(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		allowUnsandboxed bool
		wantRequire      bool
	}{
		"StartNew when allow_unsandboxed is unset requires the kernel sandbox for every turn and the verify floor": {
			allowUnsandboxed: false,
			wantRequire:      true,
		},
		"StartNew when allow_unsandboxed is true lets turns and the verify floor run unconfined": {
			allowUnsandboxed: true,
			wantRequire:      false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			verifier := &stubVerifier{results: []orchestrator.VerifyResult{
				{Green: true, NotChecked: []string{"verify-sandbox-note"}},
			}}
			agents := &stubAgents{reviewOutputs: []string{`{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}`}}
			eng := &orchestrator.Engine{
				Store:     newMemStore(),
				Workspace: &stubWorkspace{files: fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}},
				Verifier:  verifier,
				Agents:    agents,
			}
			cfg := validTestConfig()
			cfg.AllowUnsandboxed = tc.allowUnsandboxed

			got, err := eng.StartNew(context.Background(), cfg, validTestTask("sandboxed"))
			if err != nil {
				t.Fatalf("StartNew() unexpected err: %v", err)
			}
			if len(agents.specs) != 2 || len(verifier.specs) != 1 {
				t.Fatalf("got %d turns and %d verify runs, want 2 and 1", len(agents.specs), len(verifier.specs))
			}
			for _, spec := range agents.specs {
				if spec.RequireKernelSandbox != tc.wantRequire {
					t.Errorf("%s TurnSpec.RequireKernelSandbox = %v, want %v", spec.Role, spec.RequireKernelSandbox, tc.wantRequire)
				}
			}
			if verifier.specs[0].RequireKernelSandbox != tc.wantRequire {
				t.Errorf("VerifySpec.RequireKernelSandbox = %v, want %v", verifier.specs[0].RequireKernelSandbox, tc.wantRequire)
			}
			if !slices.Contains(got.NotChecked, "verify-sandbox-note") {
				t.Errorf("Run.NotChecked = %q, want it to include the verify floor note", got.NotChecked)
			}
		})
	}
}
