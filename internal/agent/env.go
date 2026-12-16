package agent

import (
	"strings"

	"github.com/ianeff/sluice/internal/sandbox"
)

// ScrubEnv filters environ (in "KEY=VALUE" form) down to the [sandbox.BaseEnv] allowlist plus the named vendor's credentials, then appends non-interactive git overrides. Entries without a key are dropped, and any inherited git override is replaced by the appended one.
func ScrubEnv(environ []string, vendor string) []string {
	v := strings.ToLower(strings.TrimSpace(vendor))

	out := make([]string, 0, len(environ)+2)
	for _, entry := range environ {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			continue
		}

		if key == "GIT_CONFIG_NOSYSTEM" || key == "GIT_TERMINAL_PROMPT" {
			continue
		}
		if keepBaseEnv(key) || keepVendorEnv(key, v) {
			out = append(out, entry)
		}
	}

	return append(out, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
}

func keepBaseEnv(key string) bool {
	return sandbox.KeepBaseEnvKey(key)
}

func keepVendorEnv(key, vendor string) bool {
	switch vendor {
	case "claude":
		return key == "ANTHROPIC_API_KEY" || strings.HasPrefix(key, "CLAUDE_")
	case "codex":
		return key == "OPENAI_API_KEY" || strings.HasPrefix(key, "CODEX_")
	case "agy":
		return key == "GEMINI_API_KEY" || key == "GOOGLE_API_KEY" ||
			strings.HasPrefix(key, "GEMINI_") || strings.HasPrefix(key, "AGY_") ||
			strings.HasPrefix(key, "ANTIGRAVITY_")
	default:
		return false
	}
}
