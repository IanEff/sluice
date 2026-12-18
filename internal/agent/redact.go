package agent

import (
	"encoding/json"
	"slices"
	"strings"
)

// redactedMark replaces a secret wherever it appears in saved turn output.
const redactedMark = "[redacted]"

const (
	// minEnvSecretLen and minLoginSecretLen are the shortest values treated
	// as secrets, so words like "chatgpt" in a login file are left readable.
	minEnvSecretLen   = 8
	minLoginSecretLen = 24
)

// redactor returns a function that blanks every secret a turn could print:
// the values of credential variables in env, and whatever extra reports once
// the turn is over (a login file the CLI may have refreshed). A nil extra is
// allowed.
func redactor(env []string, extra func() []string) func(string) string {
	return func(s string) string {
		secrets := envSecrets(env)
		if extra != nil {
			secrets = append(secrets, extra()...)
		}
		// Longest first, so a token that contains a shorter one is blanked whole.
		slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
		for _, secret := range secrets {
			s = strings.ReplaceAll(s, secret, redactedMark)
		}
		return s
	}
}

// envSecrets returns the values of variables named like credentials.
func envSecrets(env []string) []string {
	var out []string
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || len(value) < minEnvSecretLen {
			continue
		}
		if strings.HasSuffix(key, "_KEY") || strings.HasSuffix(key, "_TOKEN") || strings.HasSuffix(key, "_SECRET") {
			out = append(out, value)
		}
	}
	return out
}

// loginSecrets returns every long string value in a JSON login file. A file
// that is not JSON yields nothing.
func loginSecrets(data []byte) []string {
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			if len(v) >= minLoginSecretLen {
				out = append(out, v)
			}
		case map[string]any:
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(doc)
	return out
}
