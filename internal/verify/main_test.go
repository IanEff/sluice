package verify_test

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/sandbox"
)

// TestMain lets this test binary serve as the executor's trampoline, the way
// cmd/sluice does in production.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == executor.TrampolineArg {
		os.Exit(executor.RunTrampoline(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// newHost returns a real [executor.Host] confining with sb (nil: none).
func newHost(t *testing.T, sb *sandbox.Sandbox) *executor.Host {
	t.Helper()
	h, err := executor.New(sb)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// recordingExecutor claims to confine, records every request, and either
// returns a scripted outcome or runs the request unconfined on a real host,
// so tests can check confinement wiring without a kernel sandbox.
type recordingExecutor struct {
	host *executor.Host
	// script, when non-nil, is returned for every request instead of running it.
	script *executor.Outcome

	mu   sync.Mutex
	reqs []executor.Request
}

func newRecordingExecutor(t *testing.T) *recordingExecutor {
	t.Helper()
	return &recordingExecutor{host: newHost(t, nil)}
}

func (r *recordingExecutor) Mode(bool) (executor.Mode, error) { return executor.Confined, nil }

func (r *recordingExecutor) Run(ctx context.Context, req executor.Request) executor.Outcome {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	if r.script != nil {
		return *r.script
	}
	req.Mode = executor.Unconfined
	out := r.host.Run(ctx, req)
	out.Mode = executor.Confined
	return out
}

func (r *recordingExecutor) policies() []sandbox.Policy {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]sandbox.Policy, 0, len(r.reqs))
	for _, req := range r.reqs {
		out = append(out, req.Policy)
	}
	return out
}
