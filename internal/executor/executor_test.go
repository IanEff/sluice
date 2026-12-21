package executor_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/sandbox"
)

// TestMain lets this test binary serve as the trampoline, the way cmd/sluice
// does in production.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == executor.TrampolineArg {
		os.Exit(executor.RunTrampoline(os.Args[2:]))
	}
	os.Exit(m.Run())
}

const hostPath = "PATH=/usr/bin:/bin"

// requireSandbox returns the host's kernel sandbox, skipping the test when
// none can start. With SLUICE_REQUIRE_SANDBOX=1, as the CI lanes set it, a
// missing sandbox fails the test instead, so a lane cannot go green on skips.
func requireSandbox(t *testing.T) *sandbox.Sandbox {
	t.Helper()
	sb := sandbox.Detect()
	if sb.Available() {
		return sb
	}
	if os.Getenv("SLUICE_REQUIRE_SANDBOX") == "1" {
		t.Fatal("SLUICE_REQUIRE_SANDBOX=1 but no kernel sandbox can start on this host")
	}
	t.Skip("host kernel sandbox unavailable in this process")
	return nil
}

var ignoreTiming = cmpopts.IgnoreFields(executor.Outcome{}, "Duration", "Reason")

func newHost(t *testing.T, sb *sandbox.Sandbox) *executor.Host {
	t.Helper()
	h, err := executor.New(sb)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func writeExec(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// fakeWrapper returns a [sandbox.Sandbox] whose wrapper binary is a shell
// script, so a backend's own behaviour can be scripted on any OS. Seatbelt
// rendering only writes a profile file; the script decides what runs.
func fakeWrapper(t *testing.T, body string) *sandbox.Sandbox {
	t.Helper()
	return sandbox.New(sandbox.BackendSeatbelt, writeExec(t, filepath.Join(t.TempDir(), "wrapper"), body))
}

// passThrough is a wrapper that skips its own flags and runs the trampoline,
// standing in for a backend whose setup succeeds.
const passThrough = `while [ "$1" != "--" ]; do shift; done; shift; exec "$@"` + "\n"

func TestHostMode_Success(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		sb      *sandbox.Sandbox
		require bool
		want    executor.Mode
	}{
		"Mode with a sandbox available returns Confined": {
			sb: sandbox.New(sandbox.BackendSeatbelt, "/bin/sh"), require: true, want: executor.Confined,
		},
		"Mode without a sandbox and not required returns Unconfined": {
			sb: sandbox.New(sandbox.BackendNone, ""), want: executor.Unconfined,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := newHost(t, tc.sb).Mode(tc.require)
			if err != nil {
				t.Fatalf("Mode() unexpected err: %v", err)
			}
			if got != tc.want {
				t.Errorf("Mode() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHostMode_Error(t *testing.T) {
	t.Parallel()

	tests := map[string]*sandbox.Sandbox{
		"Mode with no sandbox when required fails with ErrSandboxRequired":             nil,
		"Mode with an unavailable sandbox when required fails with ErrSandboxRequired": sandbox.New(sandbox.BackendNone, ""),
	}
	for name, sb := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := newHost(t, sb).Mode(true)
			if !errors.Is(err, executor.ErrSandboxRequired) {
				t.Fatalf("Mode() err = %v, want ErrSandboxRequired", err)
			}
			if got != "" {
				t.Errorf("Mode() = %q, want no mode alongside the error", got)
			}
		})
	}
}

func TestHostRun_CommandRan(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeExec(t, filepath.Join(dir, "check.sh"), "exit 4\n")

	tests := map[string]struct {
		sb   *sandbox.Sandbox
		mode executor.Mode
		argv []string
		want executor.Outcome
	}{
		"Run unconfined with a passing command reports Exited 0 and Started": {
			mode: executor.Unconfined, argv: []string{"true"},
			want: executor.Outcome{Mode: executor.Unconfined, Phase: executor.Exited, Started: true, ExitCode: 0},
		},
		"Run unconfined with a failing command reports its exit code": {
			mode: executor.Unconfined, argv: []string{"sh", "-c", "exit 3"},
			want: executor.Outcome{Mode: executor.Unconfined, Phase: executor.Exited, Started: true, ExitCode: 3},
		},
		"Run with a relative path resolves it against Dir": {
			mode: executor.Unconfined, argv: []string{"./check.sh"},
			want: executor.Outcome{Mode: executor.Unconfined, Phase: executor.Exited, Started: true, ExitCode: 4},
		},
		"Run confined through a working backend reports the command's own exit code 71": {
			sb: fakeWrapper(t, passThrough), mode: executor.Confined, argv: []string{"sh", "-c", "exit 71"},
			want: executor.Outcome{Mode: executor.Confined, Backend: sandbox.BackendSeatbelt, Phase: executor.Exited, Started: true, ExitCode: 71},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := newHost(t, tc.sb).Run(t.Context(), executor.Request{
				Mode: tc.mode, Argv: tc.argv, Dir: dir, Env: []string{hostPath},
			})
			if diff := cmp.Diff(tc.want, got, ignoreTiming); diff != "" {
				t.Errorf("Run() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestHostRun_CommandDidNotRun(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tests := map[string]struct {
		sb         *sandbox.Sandbox
		mode       executor.Mode
		argv       []string
		wantPhase  executor.Phase
		wantReason string
	}{
		"Run when the sandbox wrapper exits 71 during setup reports SetupFailed, not exit 71": {
			sb: fakeWrapper(t, "exit 71\n"), mode: executor.Confined, argv: []string{"true"},
			wantPhase: executor.SetupFailed, wantReason: "before starting the command",
		},
		"Run with a missing executable reports StartFailed": {
			mode: executor.Unconfined, argv: []string{"sluice-no-such-binary"},
			wantPhase: executor.StartFailed, wantReason: `"sluice-no-such-binary" not found`,
		},
		"Run confined without a sandbox reports SetupFailed": {
			mode: executor.Confined, argv: []string{"true"},
			wantPhase: executor.SetupFailed, wantReason: "prepare sandbox",
		},
		"Run with an empty argv reports SetupFailed": {
			mode: executor.Unconfined, argv: nil,
			wantPhase: executor.SetupFailed, wantReason: "empty command",
		},
		"Run with an unknown mode reports SetupFailed": {
			mode: "vm", argv: []string{"true"},
			wantPhase: executor.SetupFailed, wantReason: "unknown execution mode",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := newHost(t, tc.sb).Run(t.Context(), executor.Request{
				Mode: tc.mode, Argv: tc.argv, Dir: dir, Env: []string{hostPath},
			})
			if got.Phase != tc.wantPhase || got.Started || got.ExitCode != -1 {
				t.Errorf("Run() = phase %q started %v exit %d, want phase %q, not started, exit -1", got.Phase, got.Started, got.ExitCode, tc.wantPhase)
			}
			if !strings.Contains(got.Reason, tc.wantReason) {
				t.Errorf("Run() reason = %q, want it to contain %q", got.Reason, tc.wantReason)
			}
		})
	}
}

func TestHostRun_EndedAfterStart(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		script     string
		deadline   time.Duration
		wantCode   int
		wantReason string
	}{
		"Run when the command dies by signal reports an exit of 128 plus the signal": {
			script: "kill -SEGV $$", wantCode: 139, wantReason: "killed by signal: segmentation fault",
		},
		"Run when a background child holds the output pipe reports the command's own exit": {
			script: "sleep 5 & exit 0", wantCode: 0,
		},
		"Run when the deadline passes after the command exited reports the exit": {
			script: "sleep 5 & exit 3", deadline: time.Second, wantCode: 3,
		},
		"Run when the deadline passes after the command crashed reports the signal": {
			script: "sleep 5 & kill -SEGV $$", deadline: time.Second, wantCode: 139, wantReason: "killed by signal: segmentation fault",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var stdout bytes.Buffer
			req := executor.Request{
				Mode: executor.Unconfined, Argv: []string{"sh", "-c", tc.script},
				Dir: t.TempDir(), Env: []string{"PATH=/usr/bin:/bin"}, Stdout: &stdout,
			}
			if tc.deadline > 0 {
				req.Deadline = time.Now().Add(tc.deadline)
			}
			got := newHost(t, nil).Run(t.Context(), req)
			if got.Phase != executor.Exited || !got.Started || got.ExitCode != tc.wantCode || got.Reason != tc.wantReason {
				t.Errorf("Run() = %+v, want exited %d with reason %q", got, tc.wantCode, tc.wantReason)
			}
		})
	}
}

func TestHostRun_LeftoverProcess(t *testing.T) {
	t.Parallel()

	t.Run("Run when the command leaves a background child kills it", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		got := newHost(t, nil).Run(t.Context(), executor.Request{
			Mode: executor.Unconfined, Argv: []string{"sh", "-c", "(sleep 1; : > late) >/dev/null 2>&1 & exit 0"},
			Dir: dir, Env: []string{"PATH=/usr/bin:/bin"},
		})
		if got.Phase != executor.Exited || got.ExitCode != 0 {
			t.Fatalf("Run() = %+v, want exited 0", got)
		}
		time.Sleep(1500 * time.Millisecond) // the child would write at 1s
		if _, err := os.Stat(filepath.Join(dir, "late")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("background child outlived Run: stat err = %v", err)
		}
	})
}

func TestHostRun_BeforeStart(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		dir      string
		deadline time.Time
		want     executor.Phase
	}{
		"Run when the working directory is missing reports a start failure": {
			dir: "/nonexistent/sluice-dir", want: executor.StartFailed,
		},
		"Run when the deadline already passed reports the deadline without starting": {
			deadline: time.Now().Add(-time.Second), want: executor.DeadlineExceeded,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := tc.dir
			if dir == "" {
				dir = t.TempDir()
			}
			got := newHost(t, nil).Run(t.Context(), executor.Request{
				Mode: executor.Unconfined, Argv: []string{"true"}, Dir: dir, Deadline: tc.deadline,
			})
			if got.Phase != tc.want || got.Started {
				t.Errorf("Run() = %+v, want phase %q and not started", got, tc.want)
			}
		})
	}
}

func TestHostRun_Deadline(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		sb          *sandbox.Sandbox
		mode        executor.Mode
		argv        []string
		wantStarted bool
	}{
		"Run when the deadline passes during the command reports DeadlineExceeded after start": {
			mode: executor.Unconfined, argv: []string{"sh", "-c", "sleep 30 & wait"}, wantStarted: true,
		},
		"Run when the deadline passes during wrapper setup reports DeadlineExceeded before start": {
			sb: fakeWrapper(t, "sleep 30\n"), mode: executor.Confined, argv: []string{"true"}, wantStarted: false,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			begin := time.Now()
			got := newHost(t, tc.sb).Run(t.Context(), executor.Request{
				Mode: tc.mode, Argv: tc.argv, Dir: t.TempDir(), Env: []string{hostPath},
				Deadline: time.Now().Add(2 * time.Second),
			})
			if got.Phase != executor.DeadlineExceeded || got.Started != tc.wantStarted {
				t.Errorf("Run() = phase %q started %v, want %q started %v", got.Phase, got.Started, executor.DeadlineExceeded, tc.wantStarted)
			}
			if elapsed := time.Since(begin); elapsed > 5*time.Second {
				t.Errorf("Run() took %s after the deadline; the process group was not killed", elapsed)
			}
		})
	}
}

func TestHostRun_Canceled(t *testing.T) {
	t.Parallel()

	t.Run("Run when the caller cancels mid-command reports Canceled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		got := newHost(t, nil).Run(ctx, executor.Request{
			Mode: executor.Unconfined, Argv: []string{"sleep", "30"}, Dir: t.TempDir(), Env: []string{hostPath},
		})
		if got.Phase != executor.Canceled {
			t.Errorf("Run() phase = %q, want %q", got.Phase, executor.Canceled)
		}
	})

	t.Run("Run with an already canceled context starts nothing", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		marker := filepath.Join(t.TempDir(), "ran")
		got := newHost(t, nil).Run(ctx, executor.Request{
			Mode: executor.Unconfined, Argv: []string{"touch", marker}, Dir: t.TempDir(), Env: []string{hostPath},
		})
		if got.Phase != executor.Canceled || got.Started {
			t.Errorf("Run() = phase %q started %v, want %q not started", got.Phase, got.Started, executor.Canceled)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("command ran after cancellation: stat err = %v", err)
		}
	})
}

func TestHostRun_Streams(t *testing.T) {
	t.Parallel()

	t.Run("Run passes Stdin through and captures Stdout and Stderr separately", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		got := newHost(t, nil).Run(t.Context(), executor.Request{
			Mode: executor.Unconfined, Argv: []string{"sh", "-c", "cat; echo oops >&2"},
			Dir: t.TempDir(), Env: []string{hostPath},
			Stdin: strings.NewReader("prompt"), Stdout: &stdout, Stderr: &stderr,
		})
		if got.Phase != executor.Exited || got.ExitCode != 0 {
			t.Fatalf("Run() = %+v, want Exited 0", got)
		}
		if stdout.String() != "prompt" || stderr.String() != "oops\n" {
			t.Errorf("Run() stdout %q stderr %q, want %q and %q", stdout.String(), stderr.String(), "prompt", "oops\n")
		}
	})

	t.Run("Run gives the command exactly Env", func(t *testing.T) {
		t.Parallel()
		var stdout bytes.Buffer
		newHost(t, nil).Run(t.Context(), executor.Request{
			Mode: executor.Unconfined, Argv: []string{"env"}, Dir: t.TempDir(),
			Env: []string{hostPath, "ONLY=this"}, Stdout: &stdout,
		})
		if diff := cmp.Diff("ONLY=this\nPATH=/usr/bin:/bin\n", sortedLines(stdout.String())); diff != "" {
			t.Errorf("command environment mismatch (-want +got):\n%s", diff)
		}
	})
}

// TestHostRun_RemovesProfile cannot run in parallel: it points TMPDIR, where
// the Seatbelt profile is written, at a directory it then inspects.
func TestHostRun_RemovesProfile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	for name, body := range map[string]string{
		"Run after the command exits removes the sandbox profile":          passThrough,
		"Run after the wrapper fails in setup removes the sandbox profile": "exit 71\n",
	} {
		t.Run(name, func(t *testing.T) {
			newHost(t, fakeWrapper(t, body)).Run(t.Context(), executor.Request{
				Mode: executor.Confined, Argv: []string{"true"}, Dir: t.TempDir(), Env: []string{hostPath},
			})
			left, err := filepath.Glob(filepath.Join(tmp, "sluice-*.sb"))
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != 0 {
				t.Errorf("profiles left behind: %v", left)
			}
		})
	}
}

// TestHostRun_KernelSandbox runs the trampoline under the host's real
// sandbox, so the status pipe is shown to survive the actual wrapper.
func TestHostRun_KernelSandbox(t *testing.T) {
	t.Parallel()

	sb := requireSandbox(t)
	dir := t.TempDir()
	outside := t.TempDir()

	tests := map[string]struct {
		argv []string
		want executor.Outcome
	}{
		"Run confined with a passing command reports Exited 0 and Started": {
			argv: []string{"true"},
			want: executor.Outcome{Mode: executor.Confined, Phase: executor.Exited, Started: true, ExitCode: 0},
		},
		"Run confined writing outside the policy is refused by the kernel and reported as the command's exit": {
			// bash exits 1 on a refused redirect and dash exits 2; the
			// fallback pins one status for both.
			argv: []string{"sh", "-c", "echo x > " + filepath.Join(outside, "escape") + " || exit 9"},
			want: executor.Outcome{Mode: executor.Confined, Phase: executor.Exited, Started: true, ExitCode: 9},
		},
		"Run confined lets the command kill a process group it made": {
			argv: []string{"bash", "-c", "set -m; sleep 30 & kill -KILL -- -$!"},
			want: executor.Outcome{Mode: executor.Confined, Phase: executor.Exited, Started: true, ExitCode: 0},
		},
		"Run confined with a missing executable reports StartFailed from inside the sandbox": {
			argv: []string{"sluice-no-such-binary"},
			want: executor.Outcome{Mode: executor.Confined, Phase: executor.StartFailed, ExitCode: -1},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := newHost(t, sb).Run(t.Context(), executor.Request{
				Mode: executor.Confined, Argv: tc.argv, Dir: dir, Env: []string{hostPath},
				Policy: sandbox.Policy{WritablePaths: []string{dir}},
			})
			tc.want.Backend = sb.Backend()
			if diff := cmp.Diff(tc.want, got, ignoreTiming); diff != "" {
				t.Errorf("Run() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestHostRun_KernelSandboxStatusAndSignals pins two things about the real
// wrapper. The trampoline's status descriptor must reach the host through
// bubblewrap's --unshare-pid, or Started is lost and every command reads as a
// setup failure. And a command killed by a signal must come back as exit
// 128 plus the signal number, the status bwrap itself reports for it.
func TestHostRun_KernelSandboxStatusAndSignals(t *testing.T) {
	t.Parallel()

	sb := requireSandbox(t)
	dir := t.TempDir()

	tests := map[string]struct {
		script string
		want   executor.Outcome
	}{
		"Run confined with a nonzero exit carries Started and the code through the status descriptor": {
			script: "exit 7",
			want:   executor.Outcome{Mode: executor.Confined, Phase: executor.Exited, Started: true, ExitCode: 7},
		},
		"Run confined with a command killed by SEGV reports 128 plus the signal": {
			script: "kill -SEGV $$",
			want:   executor.Outcome{Mode: executor.Confined, Phase: executor.Exited, Started: true, ExitCode: 139},
		},
		"Run confined with a command killed by TERM reports 128 plus the signal": {
			script: "kill -TERM $$",
			want:   executor.Outcome{Mode: executor.Confined, Phase: executor.Exited, Started: true, ExitCode: 143},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := newHost(t, sb).Run(t.Context(), executor.Request{
				Mode: executor.Confined, Argv: []string{"sh", "-c", tc.script}, Dir: dir, Env: []string{hostPath},
				Policy: sandbox.Policy{WritablePaths: []string{dir}},
			})
			tc.want.Backend = sb.Backend()
			if diff := cmp.Diff(tc.want, got, ignoreTiming); diff != "" {
				t.Errorf("Run() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func sortedLines(s string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n") + "\n"
}

// A lock on the held file must outlive the caller's own descriptor for as long
// as the command runs, and end with it.
func TestHostHolding(t *testing.T) {
	t.Parallel()

	cases := map[string]executor.Mode{
		"Holding when the command runs unconfined keeps the file locked until it exits": executor.Unconfined,
		"Holding when the command runs confined keeps the file locked until it exits":   executor.Confined,
	}

	for name, mode := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var sb *sandbox.Sandbox
			if mode == executor.Confined {
				sb = requireSandbox(t)
			}
			dir := t.TempDir()
			lockPath, gate := filepath.Join(dir, "lock"), filepath.Join(dir, "gate")
			if err := syscall.Mkfifo(gate, 0o600); err != nil {
				t.Fatal(err)
			}
			held := openLock(t, lockPath)
			if err := flock(held, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}

			done := make(chan executor.Outcome, 1)
			go func() {
				done <- newHost(t, sb).Holding(held).Run(t.Context(), executor.Request{
					Mode: mode,
					Argv: []string{"/bin/sh", "-c", `read -r line <"$1" || true`, "sh", gate},
					Dir:  dir,
					Env:  []string{hostPath},
				})
			}()
			// Opening a FIFO to write blocks until the command opens it to read,
			// and closing it lets the command finish.
			release, err := os.OpenFile(gate, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			letGo(t, held)
			contender := openLock(t, lockPath)
			if err := flock(contender, syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
				t.Errorf("flock while the command runs: err = %v, want EWOULDBLOCK", err)
			}
			if err := release.Close(); err != nil {
				t.Fatal(err)
			}
			if out := <-done; out.Phase != executor.Exited || out.ExitCode != 0 {
				t.Fatalf("Run() = %s/%d %s, want exited 0", out.Phase, out.ExitCode, out.Reason)
			}
			if err := flock(contender, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Errorf("flock after the command exited: err = %v, want the lock free", err)
			}
		})
	}
}

// letGo drops this process's hold on f, as sluice's death would, without
// closing f: the executor may still be reading it.
func letGo(t *testing.T, f *os.File) {
	t.Helper()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Dup2(int(null.Fd()), int(f.Fd())); err != nil {
		t.Fatal(err)
	}
	if err := null.Close(); err != nil {
		t.Fatal(err)
	}
}

func openLock(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Log(err)
		}
	})
	return f
}

func flock(f *os.File, how int) error {
	return syscall.Flock(int(f.Fd()), how)
}
