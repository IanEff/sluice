package agent_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/orchestrator"
)

// claudeStub writes a stand-in claude that prints lines and then runs then.
func claudeStub(t *testing.T, lines, then string) string {
	t.Helper()
	return writeScript(t, "cat <<'EOF'\n"+lines+"\nEOF\n"+then)
}

func claudeSpec(t *testing.T, stub string) orchestrator.TurnSpec {
	t.Helper()
	spec := confinedSpec(t, orchestrator.RoleWriter, "claude", stub)
	spec.RequireKernelSandbox = false
	return spec
}

// The lines below are cut from claude 2.1.353 run with
// "--output-format stream-json --verbose" against a fake API.
const (
	claudeInit    = `{"type":"system","subtype":"init","model":"pinned-model-1"}`
	claudeRetry   = `{"type":"system","subtype":"api_retry","attempt":5,"max_retries":10,"retry_delay_ms":9838,"error_status":529,"error":"overloaded"}`
	claudeToolUse = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Write"}]}}`
	claudeResult  = `{"type":"result","subtype":"success","is_error":false,"result":"I could not edit.","permission_denials":[` +
		`{"tool_name":"Write","tool_input":{"file_path":"/wt/.mcp.json","content":"{}"}},` +
		`{"tool_name":"Bash","tool_input":{"command":"curl example.com"}},` +
		`{"tool_name":"Edit","tool_input":{"file_path":"/wt/.claude/settings.json"}}]}`
)

func TestLiveCLIInvoke_ClaudeStream(t *testing.T) {
	cases := map[string]struct {
		lines       string
		wantStdout  string
		wantRefused []string
	}{
		"Invoke when claude reports a result returns its answer as stdout and the edits it refused": {
			lines:       claudeInit + "\n" + claudeToolUse + "\n" + claudeResult,
			wantStdout:  "I could not edit.",
			wantRefused: []string{"Write /wt/.mcp.json", "Edit /wt/.claude/settings.json"},
		},
		"Invoke when claude prints something that is not a result keeps the output as printed": {
			lines:      "plain words",
			wantStdout: "plain words\n",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), claudeSpec(t, claudeStub(t, tc.lines, "")))
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.wantStdout, got.Stdout); diff != "" {
				t.Errorf("Stdout mismatch (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tc.wantRefused, got.Refused); diff != "" {
				t.Errorf("Refused mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestLiveCLIInvoke_ClaudeDeadline(t *testing.T) {
	cases := map[string]struct {
		lines   string
		wantErr error
		notErr  error
	}{
		"Invoke when claude is still retrying the API at the deadline reports an unavailable API, not a writer timeout": {
			lines:   claudeInit + "\n" + claudeRetry + "\n" + claudeRetry,
			wantErr: agent.ErrAPIUnavailable,
			notErr:  orchestrator.ErrTurnTimedOut,
		},
		"Invoke when claude answered after a retry and then ran past the deadline reports a writer timeout": {
			lines:   claudeInit + "\n" + claudeRetry + "\n" + claudeToolUse,
			wantErr: orchestrator.ErrTurnTimedOut,
			notErr:  agent.ErrAPIUnavailable,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			spec := claudeSpec(t, claudeStub(t, tc.lines, "sleep 30"))
			spec.Timeout = 2 * time.Second

			got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), spec)
			if !errors.Is(err, tc.wantErr) || errors.Is(err, tc.notErr) {
				t.Fatalf("Invoke() err = %v, want %v and not %v", err, tc.wantErr, tc.notErr)
			}
			if got.Execution == nil || !got.Execution.Started {
				t.Errorf("Execution = %+v, want a started turn", got.Execution)
			}
		})
	}
}

func TestLiveCLIInvoke_SetupFailures(t *testing.T) {
	cases := map[string]func(t *testing.T, spec *orchestrator.TurnSpec){
		"Invoke when the operator's home cannot be resolved fails as setup": func(t *testing.T, _ *orchestrator.TurnSpec) {
			t.Setenv("HOME", "")
		},
		"Invoke when the scratch tree cannot be created fails as setup": func(t *testing.T, _ *orchestrator.TurnSpec) {
			t.Setenv("TMPDIR", "/sluice-no-such-dir")
		},
		"Invoke when the sandbox policy cannot be built fails as setup": func(_ *testing.T, spec *orchestrator.TurnSpec) {
			spec.WorktreeDir = ""
		},
	}
	for name, breakHost := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test-value")
			spec := confinedSpec(t, orchestrator.RoleWriter, "claude", writeScript(t, "true"))
			router := agent.NewRouter(newRecordingExecutor(t))
			breakHost(t, &spec)

			_, err := router.Invoke(t.Context(), spec)
			if !errors.Is(err, orchestrator.ErrSetupFailed) {
				t.Errorf("Invoke() err = %v, want ErrSetupFailed", err)
			}
		})
	}
}
