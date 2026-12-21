package agent

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"sync"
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
		for _, secret := range knownSecrets(env, extra) {
			s = strings.ReplaceAll(s, secret, redactedMark)
		}
		return s
	}
}

// knownSecrets returns the secrets [redactor] blanks as of now, longest first
// so a token that contains a shorter one is blanked whole.
func knownSecrets(env []string, extra func() []string) []string {
	secrets := envSecrets(env)
	if extra != nil {
		secrets = append(secrets, extra()...)
	}
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	return secrets
}

// liveRedactor copies one output stream to a writer as it arrives, with a
// fixed set of secrets blanked. A secret split across writes is still blanked
// whole: a tail that could be the start of a secret, at most the longest
// secret's length minus one byte, is held back until more output shows
// whether it is one, or until [liveRedactor.Flush]. Its Write never fails,
// so the stream it copies is never cut short; after the first failed write to
// w it drops everything.
type liveRedactor struct {
	mu sync.Mutex // guards every field below
	w  io.Writer
	// secrets is longest first, none empty.
	secrets [][]byte
	// pending is output not yet written to w: the held-back tail.
	pending []byte
	failed  bool
}

// newLiveRedactor returns a [liveRedactor] writing to w with secrets, which
// must be longest first, blanked; it returns nil when w is nil.
func newLiveRedactor(w io.Writer, secrets []string) *liveRedactor {
	if w == nil {
		return nil
	}
	l := &liveRedactor{w: w}
	for _, s := range secrets {
		if s != "" {
			l.secrets = append(l.secrets, []byte(s))
		}
	}
	return l
}

// Write takes p and writes to w every byte of it that can no longer be part
// of a secret. It always reports len(p) and no error.
func (l *liveRedactor) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.failed {
		l.pending = append(l.pending, p...)
		l.emit(false)
	}
	return len(p), nil
}

// Flush writes the held-back tail, for when the stream has ended. A nil l
// does nothing.
func (l *liveRedactor) Flush() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.failed {
		l.emit(true)
	}
}

// emit writes pending, redacted, up to the first position where a secret
// could begin but its rest has not arrived; at the end of the stream (final)
// it writes all of it. At each position the longest secret is tried first, so
// one that may still grow into a longer secret is held rather than blanked
// short.
func (l *liveRedactor) emit(final bool) {
	var out []byte
	i := 0
scan:
	for i < len(l.pending) {
		rest := l.pending[i:]
		for _, secret := range l.secrets {
			switch {
			case bytes.HasPrefix(rest, secret):
				out = append(out, redactedMark...)
				i += len(secret)
				continue scan
			case !final && len(rest) < len(secret) && bytes.HasPrefix(secret, rest):
				break scan
			}
		}
		out = append(out, rest[0])
		i++
	}
	l.pending = append(l.pending[:0], l.pending[i:]...)
	if len(out) == 0 {
		return
	}
	if _, err := l.w.Write(out); err != nil {
		l.failed = true
		l.pending = nil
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
