package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/sandbox"
)

// ErrNoLogin reports that the pinned vendor has no login a confined turn can
// use. Interactive logins that live in the OS keyring do not count: the
// sandbox blocks the keyring, because any process of the same user can read
// every item stored through /usr/bin/security.
var ErrNoLogin = errors.New("no vendor login usable inside the sandbox")

// stagedLogin is the pinned vendor's login, copied into a [sandbox.Scratch].
type stagedLogin struct {
	// env holds the overrides that point the vendor CLI at its scratch config
	// directory.
	env []string
	// syncBack copies a login the CLI refreshed during the turn back to the
	// host. It is a no-op unless a host login file was staged.
	syncBack func() error
	// secrets reports the login's secret values for redacting turn output,
	// read after the turn so a refreshed token is included. Nil when the
	// login is only environment variables, which redaction already covers.
	secrets func() []string
}

// stageLogin prepares the pinned vendor's login inside scratch, reading only
// environ (already reduced by [ScrubEnv]) and the vendor's own host files
// under home. Each vendor's requirement:
//
//   - claude: ANTHROPIC_API_KEY or CLAUDE_CODE_OAUTH_TOKEN (from
//     "claude setup-token") in the environment; the config directory starts
//     empty.
//   - codex: the host auth.json (from "codex login") copied into a scratch
//     CODEX_HOME, or OPENAI_API_KEY. A copy the CLI refreshed is written back
//     to the host so token rotation does not log the operator out.
//   - agy: GEMINI_API_KEY or GOOGLE_API_KEY; its interactive login lives only
//     in the OS keyring.
func stageLogin(vendor string, scratch *sandbox.Scratch, environ []string, home string) (stagedLogin, error) {
	env := envMap(environ)
	noSync := func() error { return nil }

	switch strings.ToLower(strings.TrimSpace(vendor)) {
	case "claude":
		if env["ANTHROPIC_API_KEY"] == "" && env["CLAUDE_CODE_OAUTH_TOKEN"] == "" {
			return stagedLogin{}, fmt.Errorf(`claude: set ANTHROPIC_API_KEY, or run "claude setup-token" and export CLAUDE_CODE_OAUTH_TOKEN: %w: %w`,
				ErrNoLogin, orchestrator.ErrInvalidConfig)
		}
		dir, err := scratchConfigDir(scratch, ".claude")
		if err != nil {
			return stagedLogin{}, err
		}
		// Claude's shell tool makes its working files under /tmp/claude-<uid>
		// unless told otherwise, a path the sandbox rightly refuses; without
		// this setting no Bash command can run in a confined claude turn.
		return stagedLogin{env: []string{"CLAUDE_CONFIG_DIR=" + dir, "CLAUDE_CODE_TMPDIR=" + scratch.Tmp}, syncBack: noSync}, nil

	case "codex":
		dir, err := scratchConfigDir(scratch, ".codex")
		if err != nil {
			return stagedLogin{}, err
		}
		loginEnv := []string{"CODEX_HOME=" + dir}
		hostDir := env["CODEX_HOME"]
		if hostDir == "" {
			hostDir = filepath.Join(home, ".codex")
		}
		hostAuth := filepath.Join(hostDir, "auth.json")
		original, err := os.ReadFile(hostAuth) //nolint:gosec // G304: the operator's own codex login file, read on the host before the turn
		switch {
		case errors.Is(err, fs.ErrNotExist) && env["OPENAI_API_KEY"] != "":
			return stagedLogin{env: loginEnv, syncBack: noSync}, nil
		case errors.Is(err, fs.ErrNotExist):
			return stagedLogin{}, fmt.Errorf(`codex: run "codex login" or set OPENAI_API_KEY: %w: %w`, ErrNoLogin, orchestrator.ErrInvalidConfig)
		case err != nil:
			return stagedLogin{}, fmt.Errorf("read codex login: %w", err)
		}
		staged := filepath.Join(dir, "auth.json")
		if err := os.WriteFile(staged, original, 0o600); err != nil { //nolint:gosec // G703: staged is inside sluice's own scratch tree, never agent-chosen
			return stagedLogin{}, fmt.Errorf("stage codex login: %w: %w", err, orchestrator.ErrSetupFailed)
		}
		return stagedLogin{env: loginEnv, syncBack: func() error {
			return syncCodexLogin(staged, hostAuth, original)
		}, secrets: func() []string {
			refreshed, err := os.ReadFile(staged) //nolint:gosec // G304: staged is inside sluice's own scratch tree
			if err != nil {
				return loginSecrets(original)
			}
			return append(loginSecrets(original), loginSecrets(refreshed)...)
		}}, nil

	case "agy":
		if env["GEMINI_API_KEY"] == "" && env["GOOGLE_API_KEY"] == "" {
			return stagedLogin{}, fmt.Errorf("agy: set GEMINI_API_KEY; its interactive login is kept in the OS keyring: %w: %w",
				ErrNoLogin, orchestrator.ErrInvalidConfig)
		}
		return stagedLogin{syncBack: noSync}, nil

	default:
		return stagedLogin{}, fmt.Errorf("unsupported live vendor %q: %w", vendor, orchestrator.ErrInvalidConfig)
	}
}

// syncCodexLogin writes the staged auth.json back to hostAuth when codex
// refreshed it during the turn. It refuses when the host file changed in the
// meantime (another codex process refreshed it) and when the staged file is
// not a refresh of the same ChatGPT account — the staged copy sat in a
// directory the agent could write, so it is checked before it replaces the
// operator's login.
func syncCodexLogin(staged, hostAuth string, original []byte) error {
	refreshed, err := os.ReadFile(staged) //nolint:gosec // G304: path inside sluice's own scratch tree
	if errors.Is(err, fs.ErrNotExist) || (err == nil && bytes.Equal(refreshed, original)) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read refreshed codex login: %w", err)
	}
	if err := sameCodexAccount(original, refreshed); err != nil {
		return err
	}
	current, err := os.ReadFile(hostAuth) //nolint:gosec // G304: the operator's own codex login file
	if err != nil {
		return fmt.Errorf("re-read host codex login: %w", err)
	}
	if !bytes.Equal(current, original) {
		return fmt.Errorf("%s changed on the host during the turn; keeping the host copy", hostAuth)
	}
	return writeFileAtomic(hostAuth, refreshed, 0o600)
}

// codexAuth is the subset of codex's auth.json that identifies the login.
type codexAuth struct {
	AuthMode string `json:"auth_mode"`
	Tokens   struct {
		AccountID    string `json:"account_id"`
		RefreshToken string `json:"refresh_token"`
	} `json:"tokens"`
}

func sameCodexAccount(original, refreshed []byte) error {
	var before, after codexAuth
	if err := json.Unmarshal(original, &before); err != nil {
		return fmt.Errorf("parse staged codex login: %w", err)
	}
	if err := json.Unmarshal(refreshed, &after); err != nil {
		return fmt.Errorf("refreshed codex login is not valid JSON: %w", err)
	}
	if after.AuthMode != before.AuthMode || after.Tokens.AccountID != before.Tokens.AccountID || after.Tokens.RefreshToken == "" {
		return errors.New("refreshed codex login names a different account or mode; keeping the host copy")
	}
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sluice-*")
	if err != nil {
		return err
	}
	_, writeErr := tmp.Write(data)
	err = errors.Join(writeErr, tmp.Chmod(perm), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}

func scratchConfigDir(scratch *sandbox.Scratch, name string) (string, error) {
	dir := filepath.Join(scratch.Home, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create scratch vendor config: %w: %w", err, orchestrator.ErrSetupFailed)
	}
	return dir, nil
}

// withoutHostIPC drops every variable that points a vendor CLI at a server
// running on the host — the Antigravity IDE's language server and sidecar,
// and Claude Code's IDE bridge — because that server would run tools outside
// the sandbox.
func withoutHostIPC(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(key, "ANTIGRAVITY_") && key != "CLAUDE_CODE_SSE_PORT" {
			out = append(out, entry)
		}
	}
	return out
}

func envMap(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, entry := range environ {
		if key, val, ok := strings.Cut(entry, "="); ok {
			m[key] = val
		}
	}
	return m
}

// checkLogin reports, without copying anything, whether stageLogin would find
// the pinned vendor's login: the same variables and files, the same
// [ErrNoLogin] failure. environ is already reduced by [ScrubEnv].
func checkLogin(vendor string, environ []string, home string) error {
	env := envMap(environ)
	switch strings.ToLower(strings.TrimSpace(vendor)) {
	case "claude":
		if env["ANTHROPIC_API_KEY"] == "" && env["CLAUDE_CODE_OAUTH_TOKEN"] == "" {
			return fmt.Errorf(`claude: set ANTHROPIC_API_KEY, or run "claude setup-token" and export CLAUDE_CODE_OAUTH_TOKEN: %w: %w`,
				ErrNoLogin, orchestrator.ErrInvalidConfig)
		}
	case "codex":
		hostDir := env["CODEX_HOME"]
		if hostDir == "" {
			hostDir = filepath.Join(home, ".codex")
		}
		if _, err := os.Stat(filepath.Join(hostDir, "auth.json")); err != nil && env["OPENAI_API_KEY"] == "" {
			return fmt.Errorf(`codex: run "codex login" or set OPENAI_API_KEY: %w: %w`, ErrNoLogin, orchestrator.ErrInvalidConfig)
		}
	case "agy":
		if env["GEMINI_API_KEY"] == "" && env["GOOGLE_API_KEY"] == "" {
			return fmt.Errorf("agy: set GEMINI_API_KEY; its interactive login is kept in the OS keyring: %w: %w",
				ErrNoLogin, orchestrator.ErrInvalidConfig)
		}
	}
	return nil
}
