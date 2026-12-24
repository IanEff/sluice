package orchestrator_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// recordingTranscripts is an in-memory [orchestrator.TranscriptStore].
type recordingTranscripts struct {
	files map[string]string
	err   error
}

func (r *recordingTranscripts) SaveTranscript(_ context.Context, _, name string, data []byte) error {
	if r.err != nil {
		return r.err
	}
	if r.files == nil {
		r.files = map[string]string{}
	}
	r.files[name] = string(data)
	return nil
}

// OpenLiveTranscript discards the live copy; engine_live_test.go checks live
// transcripts.
func (r *recordingTranscripts) OpenLiveTranscript(context.Context, string, string) (io.WriteCloser, error) {
	return nopWriteCloser{io.Discard}, nil
}

func (r *recordingTranscripts) RemoveLiveTranscript(context.Context, string, string) error {
	return nil
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func transcriptEngine(sink orchestrator.TranscriptStore, agents *stubAgents, verifier *stubVerifier) *orchestrator.Engine {
	return &orchestrator.Engine{
		Store:       newMemStore(),
		Workspace:   &stubWorkspace{files: fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}},
		Verifier:    verifier,
		Agents:      agents,
		Transcripts: sink,
	}
}

func TestEngineTranscripts(t *testing.T) {
	t.Parallel()

	t.Run("StartNew when a run succeeds keeps the prompts, outputs and check output and names them in the record", func(t *testing.T) {
		t.Parallel()
		sink := &recordingTranscripts{}
		agents := &stubAgents{
			writerOutputs: []orchestrator.TurnOutput{{Stdout: "writer said hi", Stderr: "writer warned"}},
			reviewOutputs: []string{approve},
		}
		verifier := &stubVerifier{results: []orchestrator.VerifyResult{{
			Green:    true,
			Commands: []orchestrator.CommandResult{{Argv: []string{"go", "test"}, Output: "ok example.com/calc"}},
		}}}
		got, err := transcriptEngine(sink, agents, verifier).StartNew(t.Context(), validTestConfig(), validTestTask("keep"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}

		att := got.Attempts[0]
		if diff := cmp.Diff([]string{"attempt-01-writer.prompt", "attempt-01-writer.out", "attempt-01-writer.err"}, att.Writer.Transcript); diff != "" {
			t.Errorf("writer Transcript mismatch (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]string{"attempt-01-reviewer.prompt", "attempt-01-reviewer.out"}, att.Reviewer.Transcript); diff != "" {
			t.Errorf("reviewer Transcript mismatch (-want +got):\n%s", diff)
		}
		if cmd := att.Verify.Commands[0]; cmd.Transcript != "attempt-01-verify-1.out" || cmd.Output != "" {
			t.Errorf("verify command = %+v, want its output moved to attempt-01-verify-1.out", cmd)
		}
		wantFiles := map[string]string{
			"attempt-01-writer.out":   "writer said hi",
			"attempt-01-writer.err":   "writer warned",
			"attempt-01-verify-1.out": "ok example.com/calc",
			"attempt-01-reviewer.out": approve,
		}
		for name, want := range wantFiles {
			if sink.files[name] != want {
				t.Errorf("file %s = %q, want %q", name, sink.files[name], want)
			}
		}
	})

	t.Run("Resume when a halted turn is retried keeps the first files and writes new ones beside them", func(t *testing.T) {
		t.Parallel()
		sink := &recordingTranscripts{}
		agents := &stubAgents{
			writerOutputs: []orchestrator.TurnOutput{{Stdout: "first"}, {Stdout: "second"}},
			writerErrs:    []error{errors.New("login expired"), nil},
			reviewOutputs: []string{approve},
		}
		eng := transcriptEngine(sink, agents, &stubVerifier{})
		halted, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("resume-files"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if err := eng.PrepareResume(&halted); err != nil {
			t.Fatalf("PrepareResume() unexpected err: %v", err)
		}
		if _, err := eng.RunUntilStop(t.Context(), halted); err != nil {
			t.Fatalf("RunUntilStop() unexpected err: %v", err)
		}
		for name, want := range map[string]bool{
			"attempt-01-writer.prompt":          true,
			"attempt-01-writer-resume-1.prompt": true,
			"attempt-01-writer-resume-1.out":    true,
		} {
			if _, ok := sink.files[name]; ok != want {
				t.Errorf("file %s present = %t, want %t (files: %v)", name, ok, want, slices.Sorted(mapKeys(sink.files)))
			}
		}
		if got := sink.files["attempt-01-writer-resume-1.out"]; got != "second" {
			t.Errorf("resume-1 writer output = %q, want %q", got, "second")
		}
	})

	t.Run("StartNew when saving fails still finishes the run and notes the missing transcript", func(t *testing.T) {
		t.Parallel()
		sink := &recordingTranscripts{err: errors.New("disk full")}
		agents := &stubAgents{writerOutputs: []orchestrator.TurnOutput{{Stdout: "x"}}, reviewOutputs: []string{approve}}
		got, err := transcriptEngine(sink, agents, &stubVerifier{}).StartNew(t.Context(), validTestConfig(), validTestTask("disk-full"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if got.Status != orchestrator.StatusNeedsHuman {
			t.Errorf("Status = %q, want the run to finish", got.Status)
		}
		if !slices.ContainsFunc(got.NotChecked, func(s string) bool { return s == "transcript attempt-01-writer.prompt not saved: disk full" }) {
			t.Errorf("NotChecked = %v, want a note naming the unsaved transcript", got.NotChecked)
		}
	})
}

func mapKeys(m map[string]string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
