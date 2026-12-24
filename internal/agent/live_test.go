package agent_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/orchestrator"
)

// liveWait bounds how long a test waits for output to reach a live copy.
const liveWait = 20 * time.Second

// liveBuffer is a live copy a test can read while the turn still runs.
type liveBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	// changed receives after every write without blocking the writer.
	changed chan struct{}
}

func newLiveBuffer() *liveBuffer {
	return &liveBuffer{changed: make(chan struct{}, 1)}
}

func (b *liveBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Write(p)
	select {
	case b.changed <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (b *liveBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// waitFor blocks until the buffer holds exactly want, failing the test after
// [liveWait].
func (b *liveBuffer) waitFor(t *testing.T, want string) {
	t.Helper()
	timeout := time.After(liveWait)
	for b.String() != want {
		select {
		case <-b.changed:
		case <-timeout:
			t.Fatalf("live copy = %q after %s, want %q", b.String(), liveWait, want)
		}
	}
}

// failingWriter is a live copy whose every write fails.
type failingWriter struct{ writes int }

var errLiveDisk = errors.New("live disk full")

func (f *failingWriter) Write([]byte) (int, error) {
	f.writes++
	return 0, errLiveDisk
}

func TestInvokeLiveCopy_MidStream(t *testing.T) {
	t.Run("Invoke when a turn prints a key in two writes and then blocks has the output so far, redacted, in its live copies before the turn ends", func(t *testing.T) {
		setupHost(t)
		t.Setenv("OPENAI_API_KEY", fixtureOpenAIKey)
		script := `printf 'key=sk-proj-fix'; sleep 0.2; printf 'ture-openai-key\n'
printf 'warn %s\n' "$OPENAI_API_KEY" >&2
sleep 60`
		spec := confinedSpec(t, orchestrator.RoleWriter, "codex", writeScript(t, script))
		spec.RequireKernelSandbox = false
		spec.Timeout = 2 * time.Minute
		stdout, stderr := newLiveBuffer(), newLiveBuffer()
		spec.LiveStdout, spec.LiveStderr = stdout, stderr

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		type result struct {
			out orchestrator.TurnOutput
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := agent.NewRouter(newHost(t, nil)).Invoke(ctx, spec)
			done <- result{out, err}
		}()

		stdout.waitFor(t, "key=[redacted]\n")
		stderr.waitFor(t, "warn [redacted]\n")
		select {
		case res := <-done:
			t.Fatalf("turn ended (err %v) before its live copies were read; the test cannot show they were written as the turn ran", res.err)
		default:
		}

		cancel()
		res := <-done
		if !errors.Is(res.err, context.Canceled) {
			t.Errorf("Invoke() err = %v, want context.Canceled", res.err)
		}
		if got := stdout.String(); strings.Contains(got, "sk-proj") {
			t.Errorf("live stdout = %q, holds part of the key", got)
		}
	})
}

func TestInvokeLiveCopy_Success(t *testing.T) {
	cases := map[string]struct {
		vendor     string
		env        map[string]string
		script     string
		wantLive   keptOutput
		wantStdout string
	}{
		"Invoke when a turn ends on what could begin a key writes the held-back tail to its live copy": {
			vendor:     "codex",
			env:        map[string]string{"OPENAI_API_KEY": fixtureOpenAIKey},
			script:     `printf 'ends with sk-proj-fix'`,
			wantLive:   keptOutput{Stdout: "ends with sk-proj-fix"},
			wantStdout: "ends with sk-proj-fix",
		},
		"Invoke when one credential contains another blanks the longer one whole in the live copy": {
			vendor: "claude",
			env: map[string]string{
				"ANTHROPIC_API_KEY":       fixtureAnthropicKey,
				"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-" + fixtureAnthropicKey + "-tail",
			},
			script:     `printf 'tok=%s key=%s\n' "$CLAUDE_CODE_OAUTH_TOKEN" "$ANTHROPIC_API_KEY"`,
			wantLive:   keptOutput{Stdout: "tok=[redacted] key=[redacted]\n"},
			wantStdout: "tok=[redacted] key=[redacted]\n",
		},
		"Invoke when a claude turn streams JSON keeps the raw stream in the live copy and the answer in Stdout": {
			vendor: "claude",
			env:    map[string]string{"ANTHROPIC_API_KEY": fixtureAnthropicKey},
			script: "cat <<'EOF'\n" + claudeInit + "\n" +
				`{"type":"result","subtype":"success","is_error":false,"result":"key ` + fixtureAnthropicKey + `"}` + "\nEOF",
			wantLive: keptOutput{Stdout: claudeInit + "\n" +
				`{"type":"result","subtype":"success","is_error":false,"result":"key [redacted]"}` + "\n"},
			wantStdout: "key [redacted]",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			spec := confinedSpec(t, orchestrator.RoleWriter, tc.vendor, writeScript(t, tc.script))
			spec.RequireKernelSandbox = false
			stdout, stderr := newLiveBuffer(), newLiveBuffer()
			spec.LiveStdout, spec.LiveStderr = stdout, stderr

			got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), spec)
			if err != nil {
				t.Fatalf("Invoke() unexpected err: %v", err)
			}
			if got.Stdout != tc.wantStdout {
				t.Errorf("Stdout = %q, want %q", got.Stdout, tc.wantStdout)
			}
			live := keptOutput{Stdout: stdout.String(), Stderr: stderr.String()}
			if diff := cmp.Diff(tc.wantLive, live); diff != "" {
				t.Errorf("live copy mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInvokeLiveCopy_StagedCodexLogin(t *testing.T) {
	cases := map[string]struct {
		script   string
		wantLive string
		wantKept string
	}{
		"Invoke when a confined codex turn prints its staged login blanks the login's secrets in the live copy": {
			script:   `echo "old eyJhbGciOiJSUzI1NiJ9.fixture-access-old.sig rt_fixture-refresh-token-old-0001"`,
			wantLive: "old [redacted] [redacted]\n",
			wantKept: "old [redacted] [redacted]\n",
		},
		// A token codex refreshes during the turn is known only once the turn
		// is over, so only the saved transcript blanks it.
		"Invoke when a confined codex turn refreshes its login and prints the new token leaves it in the live copy and blanks it in Stdout": {
			script: `printf '%s' '` + refreshedCodexLogin + `' > "$CODEX_HOME/auth.json"
echo "new eyJhbGciOiJSUzI1NiJ9.fixture-access-new.sig"`,
			wantLive: "new eyJhbGciOiJSUzI1NiJ9.fixture-access-new.sig\n",
			wantKept: "new [redacted]\n",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			hostAuth := setupHost(t)
			if err := os.WriteFile(hostAuth, []byte(stagedCodexLogin), 0o600); err != nil {
				t.Fatal(err)
			}
			spec := confinedSpec(t, orchestrator.RoleWriter, "codex", writeScript(t, tc.script))
			stdout := newLiveBuffer()
			spec.LiveStdout = stdout

			got, err := agent.NewRouter(newRecordingExecutor(t)).Invoke(t.Context(), spec)
			if err != nil {
				t.Fatalf("Invoke() unexpected err: %v", err)
			}
			if got.Stdout != tc.wantKept {
				t.Errorf("Stdout = %q, want %q", got.Stdout, tc.wantKept)
			}
			if live := stdout.String(); live != tc.wantLive {
				t.Errorf("live copy = %q, want %q", live, tc.wantLive)
			}
		})
	}
}

func TestInvokeLiveCopy_WriteFails(t *testing.T) {
	t.Run("Invoke when a live copy fails to write completes the turn with its whole output and keeps the other live copy", func(t *testing.T) {
		setupHost(t)
		spec := confinedSpec(t, orchestrator.RoleWriter, "codex",
			writeScript(t, `printf 'one\n'; sleep 0.1; printf 'two\n'; printf 'warned\n' >&2`))
		spec.RequireKernelSandbox = false
		failing, stderr := &failingWriter{}, newLiveBuffer()
		spec.LiveStdout, spec.LiveStderr = failing, stderr

		got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), spec)
		if err != nil {
			t.Fatalf("Invoke() unexpected err: %v", err)
		}
		if got.ExitCode != 0 || got.Stdout != "one\ntwo\n" || got.Stderr != "warned\n" {
			t.Errorf("Invoke() = exit %d, Stdout %q, Stderr %q; want exit 0 and the whole output", got.ExitCode, got.Stdout, got.Stderr)
		}
		if failing.writes != 1 {
			t.Errorf("failing live copy got %d writes, want 1: writing stops at the first failure", failing.writes)
		}
		if live := stderr.String(); live != "warned\n" {
			t.Errorf("live stderr = %q, want %q", live, "warned\n")
		}
	})
}
