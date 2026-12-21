package orchestrator_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

var errLiveSink = errors.New("live sink failed")

// liveSink is an in-memory [orchestrator.TranscriptStore] that keeps live
// transcripts too and fails what it is told to.
type liveSink struct {
	mu    sync.Mutex
	saved map[string]string
	// live holds every live transcript that exists, open or left behind.
	live map[string]string
	// failSave names saved transcripts whose save fails.
	failSave                     map[string]bool
	openErr, writeErr, removeErr error
}

func newLiveSink() *liveSink {
	return &liveSink{saved: map[string]string{}, live: map[string]string{}}
}

func (s *liveSink) SaveTranscript(_ context.Context, _, name string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSave[name] {
		return errLiveSink
	}
	s.saved[name] = string(data)
	return nil
}

func (s *liveSink) OpenLiveTranscript(_ context.Context, _, name string) (io.WriteCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.openErr != nil {
		return nil, s.openErr
	}
	s.live[name] = ""
	return &liveSinkFile{sink: s, name: name}, nil
}

func (s *liveSink) RemoveLiveTranscript(_ context.Context, _, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removeErr != nil {
		return s.removeErr
	}
	delete(s.live, name)
	return nil
}

func (s *liveSink) liveFiles() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.live)
}

type liveSinkFile struct {
	sink *liveSink
	name string
}

func (f *liveSinkFile) Write(p []byte) (int, error) {
	f.sink.mu.Lock()
	defer f.sink.mu.Unlock()
	if f.sink.writeErr != nil {
		return 0, f.sink.writeErr
	}
	f.sink.live[f.name] += string(p)
	return len(p), nil
}

func (f *liveSinkFile) Close() error { return nil }

// streamingAgents prints "<role> streamed" to each live copy it is given,
// ignoring write errors as a real adapter does, and records which live files
// existed while each turn ran.
type streamingAgents struct {
	sink *liveSink
	// during maps each turn, as "<role>-<n>" counting from 1, to the live files
	// present while it ran.
	during map[string]map[string]string
	turns  map[orchestrator.TurnRole]int
	specs  []orchestrator.TurnSpec
	// writeErrs counts live writes that failed and were carried on past.
	writeErrs int
	// dieOnWriter names writer turns, counting from 1, that end their
	// goroutine once they have printed, as a killed sluice stops: nothing after
	// Invoke runs.
	dieOnWriter map[int]bool
}

func newStreamingAgents(sink *liveSink) *streamingAgents {
	return &streamingAgents{sink: sink, during: map[string]map[string]string{}, turns: map[orchestrator.TurnRole]int{}}
}

func (a *streamingAgents) Invoke(_ context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	a.specs = append(a.specs, spec)
	a.turns[spec.Role]++
	for _, w := range []io.Writer{spec.LiveStdout, spec.LiveStderr} {
		if w == nil {
			continue
		}
		if _, err := w.Write([]byte(string(spec.Role) + " streamed")); err != nil {
			a.writeErrs++
		}
	}
	a.during[fmt.Sprintf("%s-%d", spec.Role, a.turns[spec.Role])] = a.sink.liveFiles()
	if spec.Role == orchestrator.RoleWriter && a.dieOnWriter[a.turns[spec.Role]] {
		runtime.Goexit()
	}
	if spec.Role == orchestrator.RoleWriter {
		return orchestrator.TurnOutput{Stdout: "writer said hi", Stderr: "writer warned"}, nil
	}
	return orchestrator.TurnOutput{Stdout: approve, Stderr: "reviewer warned"}, nil
}

func liveEngine(sink *liveSink, agents orchestrator.VendorCLI) *orchestrator.Engine {
	return &orchestrator.Engine{
		Store:       newMemStore(),
		Workspace:   &stubWorkspace{files: fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}},
		Verifier:    &stubVerifier{},
		Agents:      agents,
		Transcripts: sink,
	}
}

// liveNotes returns the notes in r that mention a live transcript.
func liveNotes(r orchestrator.Run) []string {
	var out []string
	for _, n := range r.NotChecked {
		if strings.Contains(n, orchestrator.LiveTranscriptSuffix) {
			out = append(out, n)
		}
	}
	return out
}

func TestEngineLiveTranscripts_Success(t *testing.T) {
	t.Parallel()

	t.Run("StartNew when turns finish streams each into live files, then saves the same transcripts as without them and leaves no live file", func(t *testing.T) {
		t.Parallel()
		sink := newLiveSink()
		agents := newStreamingAgents(sink)
		got, err := liveEngine(sink, agents).StartNew(t.Context(), validTestConfig(), validTestTask("live"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if got.Status != orchestrator.StatusNeedsHuman {
			t.Fatalf("Status = %s (%s), want needs_human", got.Status, got.HaltReason)
		}

		wantDuring := map[string]map[string]string{
			"writer-1": {
				"attempt-01-writer.out.live": "writer streamed",
				"attempt-01-writer.err.live": "writer streamed",
			},
			"reviewer-1": {
				"attempt-01-reviewer.out.live": "reviewer streamed",
				"attempt-01-reviewer.err.live": "reviewer streamed",
			},
		}
		if diff := cmp.Diff(wantDuring, agents.during); diff != "" {
			t.Errorf("live files during each turn mismatch (-want +got):\n%s", diff)
		}
		if left := sink.liveFiles(); len(left) != 0 {
			t.Errorf("live files left after the run = %v, want none", slices.Sorted(maps.Keys(left)))
		}
		for name, data := range sink.saved {
			if strings.HasSuffix(name, orchestrator.LiveTranscriptSuffix) || strings.Contains(data, "streamed") {
				t.Errorf("saved transcript %s = %q, want only what the turn returned", name, data)
			}
		}
		wantSaved := []string{
			"attempt-01-reviewer.err", "attempt-01-reviewer.out", "attempt-01-reviewer.prompt",
			"attempt-01-writer.err", "attempt-01-writer.out", "attempt-01-writer.prompt",
		}
		if diff := cmp.Diff(wantSaved, slices.Sorted(maps.Keys(sink.saved))); diff != "" {
			t.Errorf("saved transcripts mismatch (-want +got):\n%s", diff)
		}
		if sink.saved["attempt-01-writer.out"] != "writer said hi" || sink.saved["attempt-01-writer.err"] != "writer warned" {
			t.Errorf("writer transcripts = %q, %q; want what the turn returned", sink.saved["attempt-01-writer.out"], sink.saved["attempt-01-writer.err"])
		}
		if diff := cmp.Diff([]string{"attempt-01-writer.prompt", "attempt-01-writer.out", "attempt-01-writer.err"}, got.Attempts[0].Writer.Transcript); diff != "" {
			t.Errorf("writer Transcript mismatch (-want +got):\n%s", diff)
		}
		if notes := liveNotes(got); len(notes) != 0 {
			t.Errorf("live notes = %q, want none", notes)
		}
	})

	t.Run("StartNew without a transcript store gives the agent no live copies", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{reviewOutputs: []string{approve}}
		eng := transcriptEngine(nil, agents, &stubVerifier{})
		if _, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("no-live")); err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		for _, spec := range agents.specs {
			if spec.LiveStdout != nil || spec.LiveStderr != nil {
				t.Errorf("%s turn got live copies %v, %v; want nil", spec.Role, spec.LiveStdout, spec.LiveStderr)
			}
		}
	})

	t.Run("RunUntilStop when a killed turn left live files keeps them and gives the repeated turn its own", func(t *testing.T) {
		t.Parallel()
		sink := newLiveSink()
		agents := newStreamingAgents(sink)
		eng := liveEngine(sink, agents)
		var killed orchestrator.Run
		eng.OnStep = func(r orchestrator.Run) {
			if r.Status == orchestrator.StatusWriting && killed.ID == "" {
				killed = r
			}
		}
		if _, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("killed")); err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		// As a sluice killed mid-turn leaves them: never closed, never removed.
		sink.live["attempt-01-writer.out.live"] = "cut off mid-"
		sink.live["attempt-01-writer.err.live"] = ""

		if err := eng.RecoverInterrupted(&killed); err != nil {
			t.Fatalf("RecoverInterrupted() unexpected err: %v", err)
		}
		got, err := eng.RunUntilStop(t.Context(), killed)
		if err != nil {
			t.Fatalf("RunUntilStop() unexpected err: %v", err)
		}
		if got.Status != orchestrator.StatusNeedsHuman {
			t.Fatalf("Status = %s (%s), want needs_human", got.Status, got.HaltReason)
		}
		want := map[string]string{"attempt-01-writer.out.live": "cut off mid-", "attempt-01-writer.err.live": ""}
		if diff := cmp.Diff(want, sink.liveFiles()); diff != "" {
			t.Errorf("live files after resume mismatch (-want +got):\n%s", diff)
		}
		if _, ok := agents.during["writer-2"]["attempt-01-writer-resume-1.out.live"]; !ok {
			t.Errorf("live files during the repeated writer turn = %v, want attempt-01-writer-resume-1.out.live among them", agents.during["writer-2"])
		}
	})
}

func TestEngineLiveTranscripts_Failure(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		setup     func(*liveSink)
		wantNotes []string
		wantLeft  []string
	}{
		"StartNew when live transcripts cannot be opened notes each and still reaches needs_human": {
			setup: func(s *liveSink) { s.openErr = errLiveSink },
			wantNotes: []string{
				"live transcript attempt-01-writer.out.live not written: live sink failed",
				"live transcript attempt-01-writer.err.live not written: live sink failed",
				"live transcript attempt-01-reviewer.out.live not written: live sink failed",
				"live transcript attempt-01-reviewer.err.live not written: live sink failed",
			},
		},
		"StartNew when writing live transcripts fails notes each and still reaches needs_human": {
			setup: func(s *liveSink) { s.writeErr = errLiveSink },
			wantNotes: []string{
				"live transcript attempt-01-writer.out.live not written: live sink failed",
				"live transcript attempt-01-writer.err.live not written: live sink failed",
				"live transcript attempt-01-reviewer.out.live not written: live sink failed",
				"live transcript attempt-01-reviewer.err.live not written: live sink failed",
			},
		},
		"StartNew when live transcripts cannot be removed notes each and still reaches needs_human": {
			setup: func(s *liveSink) { s.removeErr = errLiveSink },
			wantNotes: []string{
				"live transcript attempt-01-writer.out.live not removed: live sink failed",
				"live transcript attempt-01-writer.err.live not removed: live sink failed",
				"live transcript attempt-01-reviewer.out.live not removed: live sink failed",
				"live transcript attempt-01-reviewer.err.live not removed: live sink failed",
			},
			wantLeft: []string{
				"attempt-01-reviewer.err.live", "attempt-01-reviewer.out.live",
				"attempt-01-writer.err.live", "attempt-01-writer.out.live",
			},
		},
		"StartNew when a turn's stdout transcript is not saved keeps its live copy": {
			setup: func(s *liveSink) { s.failSave = map[string]bool{"attempt-01-writer.out": true} },
			wantNotes: []string{
				"live transcript attempt-01-writer.out.live kept: its transcript was not saved",
			},
			wantLeft: []string{"attempt-01-writer.out.live"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sink := newLiveSink()
			tc.setup(sink)
			got, err := liveEngine(sink, newStreamingAgents(sink)).StartNew(t.Context(), validTestConfig(), validTestTask("live-fail"))
			if err != nil {
				t.Fatalf("StartNew() unexpected err: %v", err)
			}
			if got.Status != orchestrator.StatusNeedsHuman {
				t.Fatalf("Status = %s (%s), want needs_human", got.Status, got.HaltReason)
			}
			if diff := cmp.Diff(tc.wantNotes, liveNotes(got)); diff != "" {
				t.Errorf("live notes mismatch (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tc.wantLeft, slices.Sorted(maps.Keys(sink.liveFiles()))); diff != "" {
				t.Errorf("live files left mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestEngineLiveTranscripts_KilledTwice(t *testing.T) {
	t.Parallel()

	t.Run("RunUntilStop when the writer is killed, resumed, killed again and resumed keeps both killed turns' live files and gives the third turn its own", func(t *testing.T) {
		t.Parallel()
		sink := newLiveSink()
		agents := newStreamingAgents(sink)
		agents.dieOnWriter = map[int]bool{1: true, 2: true}
		eng := liveEngine(sink, agents)
		runs := eng.Store

		// dies runs fn on a goroutine that a dying writer turn ends, and waits.
		dies := func(fn func()) {
			done := make(chan struct{})
			go func() {
				defer close(done)
				fn()
			}()
			<-done
		}
		// recoverKilled loads the record a killed sluice left, recovers it as resume
		// does, and saves it.
		recoverKilled := func() orchestrator.Run {
			r, err := runs.Load(t.Context(), "twice")
			if err != nil {
				t.Fatal(err)
			}
			if r.Status != orchestrator.StatusWriting {
				t.Fatalf("stored status = %s, want writing as a killed writer turn leaves it", r.Status)
			}
			if err := eng.RecoverInterrupted(&r); err != nil {
				t.Fatalf("RecoverInterrupted() unexpected err: %v", err)
			}
			if err := runs.Save(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			return r
		}

		dies(func() {
			_, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("twice"))
			t.Errorf("StartNew() returned (err %v), want its writer turn to die", err)
		})
		first := sink.liveFiles()
		r := recoverKilled()
		dies(func() {
			_, err := eng.RunUntilStop(t.Context(), r)
			t.Errorf("RunUntilStop() returned (err %v), want its writer turn to die", err)
		})
		second := sink.liveFiles()
		got, err := eng.RunUntilStop(t.Context(), recoverKilled())
		if err != nil {
			t.Fatalf("RunUntilStop() unexpected err: %v", err)
		}
		if got.Status != orchestrator.StatusNeedsHuman {
			t.Fatalf("Status = %s (%s), want needs_human", got.Status, got.HaltReason)
		}

		wantFirst := map[string]string{
			"attempt-01-writer.out.live": "writer streamed",
			"attempt-01-writer.err.live": "writer streamed",
		}
		if diff := cmp.Diff(wantFirst, first); diff != "" {
			t.Fatalf("live files after the first kill mismatch (-want +got):\n%s", diff)
		}
		wantSecond := maps.Clone(wantFirst)
		wantSecond["attempt-01-writer-resume-1.out.live"] = "writer streamed"
		wantSecond["attempt-01-writer-resume-1.err.live"] = "writer streamed"
		if diff := cmp.Diff(wantSecond, second); diff != "" {
			t.Fatalf("live files after the second kill mismatch (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff(wantSecond, sink.liveFiles()); diff != "" {
			t.Errorf("live files after the third turn mismatch, want both killed turns' kept as they were (-want +got):\n%s", diff)
		}
		third := agents.during["writer-3"]
		for _, name := range []string{"attempt-01-writer-resume-2.out.live", "attempt-01-writer-resume-2.err.live"} {
			if third[name] != "writer streamed" {
				t.Errorf("during the third writer turn %s = %q, want its own live file holding its output", name, third[name])
			}
		}
	})
}
