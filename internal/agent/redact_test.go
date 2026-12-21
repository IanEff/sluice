package agent_test

import (
	"os"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/orchestrator"
)

// None of these values is a real credential. Each is shaped like its vendor's
// own so a failure shows which variable printed it.
const (
	fixtureAnthropicKey = "sk-ant-api03-fixture-anthropic"
	fixtureClaudeOAuth  = "sk-ant-oat01-fixture-claude-oauth"
	fixtureOpenAIKey    = "sk-proj-fixture-openai-key"
	fixtureGeminiKey    = "AIzaSy-fixture-gemini-key"
	fixtureGoogleKey    = "AIzaSy-fixture-google-key"
)

// keptOutput is the part of a turn that is saved as its transcript.
type keptOutput struct {
	Stdout  string
	Stderr  string
	Refused []string
}

func TestLiveCLIInvoke_RedactsCredentialVariables(t *testing.T) {
	cases := map[string]struct {
		vendor   string
		variable string
		value    string
	}{
		"Invoke when a claude turn prints ANTHROPIC_API_KEY blanks it on stdout and stderr": {
			vendor: "claude", variable: "ANTHROPIC_API_KEY", value: fixtureAnthropicKey,
		},
		"Invoke when a claude turn prints CLAUDE_CODE_OAUTH_TOKEN blanks it on stdout and stderr": {
			vendor: "claude", variable: "CLAUDE_CODE_OAUTH_TOKEN", value: fixtureClaudeOAuth,
		},
		"Invoke when a codex turn prints OPENAI_API_KEY blanks it on stdout and stderr": {
			vendor: "codex", variable: "OPENAI_API_KEY", value: fixtureOpenAIKey,
		},
		"Invoke when an agy turn prints GEMINI_API_KEY blanks it on stdout and stderr": {
			vendor: "agy", variable: "GEMINI_API_KEY", value: fixtureGeminiKey,
		},
		"Invoke when an agy turn prints GOOGLE_API_KEY blanks it on stdout and stderr": {
			vendor: "agy", variable: "GOOGLE_API_KEY", value: fixtureGoogleKey,
		},
		"Invoke when a claude turn prints a variable ending in _SECRET blanks it on stdout and stderr": {
			vendor: "claude", variable: "CLAUDE_CLIENT_SECRET", value: "fixture-client-secret",
		},
		"Invoke when a credential value is exactly 8 bytes long blanks it on stdout and stderr": {
			vendor: "codex", variable: "OPENAI_API_KEY", value: "sk-12345",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			t.Setenv(tc.variable, tc.value)
			script := `printf 'out %s\n' "$` + tc.variable + `"; printf 'err %s\n' "$` + tc.variable + `" >&2`

			got := runUnconfined(t, tc.vendor, script)
			want := keptOutput{Stdout: "out [redacted]\n", Stderr: "err [redacted]\n"}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("kept output mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// runUnconfined runs script as an unconfined turn of vendor and returns what
// the turn kept.
func runUnconfined(t *testing.T, vendor, script string) keptOutput {
	t.Helper()
	spec := confinedSpec(t, orchestrator.RoleWriter, vendor, writeScript(t, script))
	spec.RequireKernelSandbox = false
	got, err := agent.NewRouter(newHost(t, nil)).Invoke(t.Context(), spec)
	if err != nil {
		t.Fatalf("Invoke() unexpected err: %v", err)
	}
	if got.ExitCode != 0 {
		t.Fatalf("Invoke() ExitCode = %d, stderr = %q", got.ExitCode, got.Stderr)
	}
	return keptOutput{Stdout: got.Stdout, Stderr: got.Stderr, Refused: got.Refused}
}

func TestLiveCLIInvoke_RedactionNearMisses(t *testing.T) {
	cases := map[string]struct {
		vendor   string
		variable string
		value    string
	}{
		"Invoke when a credential value is 7 bytes long keeps it": {
			vendor: "codex", variable: "OPENAI_API_KEY", value: "sk-1234",
		},
		"Invoke when a long value sits in a variable not ending in _KEY, _TOKEN or _SECRET keeps it": {
			vendor: "claude", variable: "CLAUDE_CODE_ENTRYPOINT", value: "fixture-entrypoint-value",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			t.Setenv(tc.variable, tc.value)

			got := runUnconfined(t, tc.vendor, `printf 'out %s\n' "$`+tc.variable+`"`)
			want := keptOutput{Stdout: "out " + tc.value + "\n"}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("kept output mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestLiveCLIInvoke_RedactsSplitAndNestedSecrets(t *testing.T) {
	cases := map[string]struct {
		vendor string
		env    map[string]string
		script string
		want   keptOutput
	}{
		// The pause sends the key as two separate writes; it must still be
		// blanked whole, which matters once output is saved as it streams.
		"Invoke when a key is printed in two writes blanks the joined key": {
			vendor: "codex",
			env:    map[string]string{"OPENAI_API_KEY": fixtureOpenAIKey},
			script: `printf 'key=sk-proj-fix'; sleep 0.2; printf 'ture-openai-key\n'`,
			want:   keptOutput{Stdout: "key=[redacted]\n"},
		},
		"Invoke when one credential contains another blanks the longer one whole": {
			vendor: "claude",
			env: map[string]string{
				"ANTHROPIC_API_KEY":       fixtureAnthropicKey,
				"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-" + fixtureAnthropicKey + "-tail",
			},
			script: `printf 'tok=%s key=%s\n' "$CLAUDE_CODE_OAUTH_TOKEN" "$ANTHROPIC_API_KEY"`,
			want:   keptOutput{Stdout: "tok=[redacted] key=[redacted]\n"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}

			got := runUnconfined(t, tc.vendor, tc.script)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("kept output mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestLiveCLIInvoke_LeaksKeyWrappedAcrossLines pins a known gap: redaction
// matches each secret byte for byte, so a key a tool wrapped onto two lines
// is saved in the clear.
func TestLiveCLIInvoke_LeaksKeyWrappedAcrossLines(t *testing.T) {
	t.Run("Invoke when a tool wraps a key across two lines keeps both pieces unredacted", func(t *testing.T) {
		setupHost(t)
		t.Setenv("OPENAI_API_KEY", fixtureOpenAIKey)

		got := runUnconfined(t, "codex", `printf '%s\n' "$OPENAI_API_KEY" | fold -w 16`)
		want := keptOutput{Stdout: "sk-proj-fixture-\nopenai-key\n"}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("kept output mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestLiveCLIInvoke_RedactsClaudeStream(t *testing.T) {
	cases := map[string]struct {
		result string
		want   keptOutput
	}{
		"Invoke when claude's answer contains its API key blanks the key in the kept answer": {
			result: `{"type":"result","subtype":"success","is_error":false,"result":"the key is ` + fixtureAnthropicKey + `"}`,
			want:   keptOutput{Stdout: "the key is [redacted]"},
		},
		"Invoke when claude refused an edit to a path naming its API key blanks the key in the refused edit": {
			result: `{"type":"result","subtype":"success","is_error":false,"result":"done","permission_denials":[` +
				`{"tool_name":"Write","tool_input":{"file_path":"/wt/` + fixtureAnthropicKey + `.txt"}}]}`,
			want: keptOutput{Stdout: "done", Refused: []string{"Write /wt/[redacted].txt"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			setupHost(t)
			t.Setenv("ANTHROPIC_API_KEY", fixtureAnthropicKey)

			got := runUnconfined(t, "claude", "cat <<'EOF'\n"+claudeInit+"\n"+tc.result+"\nEOF")
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("kept output mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// stagedCodexLogin is shaped like the auth.json "codex login" writes for a
// ChatGPT account, plus organization_id (23 bytes) and project_id (24 bytes)
// on either side of the login-file threshold; refreshedCodexLogin is the same
// account after codex rotated its access and refresh tokens.
const (
	stagedCodexLogin = `{
  "OPENAI_API_KEY": null,
  "auth_mode": "chatgpt",
  "last_refresh": "2026-12-01T00:00:00.000000Z",
  "tokens": {
    "id_token": "eyJhbGciOiJSUzI1NiJ9.fixture-id-token.sig",
    "access_token": "eyJhbGciOiJSUzI1NiJ9.fixture-access-old.sig",
    "refresh_token": "rt_fixture-refresh-token-old-0001",
    "organization_id": "org-fixture-kept-23byte",
    "project_id": "proj-fixture-blanked-24b",
    "account_id": "acct-1"
  }
}`
	refreshedCodexLogin = `{"OPENAI_API_KEY":null,"auth_mode":"chatgpt","last_refresh":"2026-12-21T00:00:00.000000Z",` +
		`"tokens":{"id_token":"eyJhbGciOiJSUzI1NiJ9.fixture-id-token.sig",` +
		`"access_token":"eyJhbGciOiJSUzI1NiJ9.fixture-access-new.sig",` +
		`"refresh_token":"rt_fixture-refresh-token-new-0002","account_id":"acct-1"}}`
)

func TestLiveCLIInvoke_RedactsStagedCodexLogin(t *testing.T) {
	cases := map[string]struct {
		script string
		want   keptOutput
	}{
		"Invoke when a confined codex turn prints its staged login blanks every string of 24 bytes or more and keeps a 23-byte one": {
			script: `cat "$CODEX_HOME/auth.json"`,
			want: keptOutput{Stdout: `{
  "OPENAI_API_KEY": null,
  "auth_mode": "chatgpt",
  "last_refresh": "[redacted]",
  "tokens": {
    "id_token": "[redacted]",
    "access_token": "[redacted]",
    "refresh_token": "[redacted]",
    "organization_id": "org-fixture-kept-23byte",
    "project_id": "[redacted]",
    "account_id": "acct-1"
  }
}`},
		},
		"Invoke when a confined codex turn refreshes its login and prints old and new tokens blanks all of them": {
			script: `printf '%s' '` + refreshedCodexLogin + `' > "$CODEX_HOME/auth.json"
echo "old eyJhbGciOiJSUzI1NiJ9.fixture-access-old.sig rt_fixture-refresh-token-old-0001"
echo "new eyJhbGciOiJSUzI1NiJ9.fixture-access-new.sig rt_fixture-refresh-token-new-0002"`,
			want: keptOutput{Stdout: "old [redacted] [redacted]\nnew [redacted] [redacted]\n"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			hostAuth := setupHost(t)
			if err := os.WriteFile(hostAuth, []byte(stagedCodexLogin), 0o600); err != nil {
				t.Fatal(err)
			}

			spec := confinedSpec(t, orchestrator.RoleWriter, "codex", writeScript(t, tc.script))
			got, err := agent.NewRouter(newRecordingExecutor(t)).Invoke(t.Context(), spec)
			if err != nil {
				t.Fatalf("Invoke() unexpected err: %v", err)
			}
			if got.ExitCode != 0 {
				t.Fatalf("Invoke() ExitCode = %d, stderr = %q", got.ExitCode, got.Stderr)
			}
			kept := keptOutput{Stdout: got.Stdout, Stderr: got.Stderr, Refused: got.Refused}
			if diff := cmp.Diff(tc.want, kept); diff != "" {
				t.Errorf("kept output mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
