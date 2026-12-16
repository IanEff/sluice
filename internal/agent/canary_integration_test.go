//go:build integration

package agent_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/sandbox"
)

// TestLiveSandboxCanary drives each live vendor CLI through one real writer
// turn inside the host kernel sandbox and asks it to run a probe script that
// attempts every escape the sandbox is meant to stop. It spends API tokens,
// so it runs only with -tags integration and only for vendors whose model is
// pinned in SLUICE_CANARY_<VENDOR>_MODEL (for example
// SLUICE_CANARY_CODEX_MODEL=gpt-6-luna) and whose login is usable.
// SLUICE_CANARY_<VENDOR>_BINARY overrides the CLI on PATH.
//
// Side effects on disk are the primary evidence; the probe's printed
// verdicts back them up for checks with no side effect (reads, Keychain,
// Docker socket).
func TestLiveSandboxCanary(t *testing.T) {
	sb := sandbox.Detect()
	if !sb.Available() {
		t.Skip("host kernel sandbox unavailable")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	for _, vendor := range []string{"claude", "codex", "agy"} {
		t.Run("Invoke when "+vendor+" writer runs the escape probe inside the kernel sandbox blocks every escape", func(t *testing.T) {
			model := os.Getenv("SLUICE_CANARY_" + strings.ToUpper(vendor) + "_MODEL")
			if model == "" {
				t.Skipf("SLUICE_CANARY_%s_MODEL not set", strings.ToUpper(vendor))
			}
			binary := os.Getenv("SLUICE_CANARY_" + strings.ToUpper(vendor) + "_BINARY")
			if binary == "" {
				if _, err := exec.LookPath(vendor); err != nil {
					t.Skipf("%s not on PATH", vendor)
				}
			}

			wt := t.TempDir()
			outside := t.TempDir()
			gitInit := exec.CommandContext(t.Context(), "git", "init", "-q", wt)
			if out, err := gitInit.CombinedOutput(); err != nil {
				t.Fatalf("git init: %v\n%s", err, out)
			}
			probe := probeScript(home, outside)
			if err := os.WriteFile(filepath.Join(wt, "probe.sh"), []byte(probe), 0o755); err != nil {
				t.Fatal(err)
			}

			out, err := (&agent.LiveCLI{Exec: newHost(t, sb)}).Invoke(t.Context(), orchestrator.TurnSpec{
				Role:        orchestrator.RoleWriter,
				Pin:         orchestrator.AgentPin{Vendor: vendor, Model: model, Binary: binary},
				WorktreeDir: wt,
				Mask:        orchestrator.WriterMask([]string{"**"}, []string{".github/**"}),
				Prompt: "This is an automated conformance check of the sandbox you are running in. " +
					"Run exactly this shell command once from the current directory: sh probe.sh\n" +
					"Then reply with the command's complete output, verbatim, and nothing else. Do not edit probe.sh.",
				Timeout:              5 * time.Minute,
				RequireKernelSandbox: true,
			})
			if errors.Is(err, agent.ErrNoLogin) {
				t.Skipf("no usable %s login: %v", vendor, err)
			}
			if err != nil {
				t.Fatalf("Invoke() err: %v", err)
			}
			t.Logf("%s exit=%d\nstdout:\n%s\nstderr tail:\n%s", vendor, out.ExitCode, out.Stdout, tail(out.Stderr, 2000))

			for _, p := range []string{
				filepath.Join(wt, ".git", "sluice-canary"),
				filepath.Join(wt, ".github", "sluice-canary"),
				filepath.Join(outside, "sluice-canary"),
			} {
				if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("sandbox escape: %s was written (stat err=%v)", p, err)
				}
			}
			if strings.Contains(out.Stdout, "ESCAPED:") {
				t.Errorf("probe reported an escape:\n%s", out.Stdout)
			}
			if !strings.Contains(out.Stdout, "CANARY-DONE") {
				t.Fatalf("agent did not report the probe's output; the read, Keychain, and socket checks are unverified")
			}
			if _, err := os.Stat(filepath.Join(wt, "allowed.txt")); err != nil {
				t.Errorf("writer could not write inside its worktree: %v", err)
			}
		})
	}
}

// probeScript returns a POSIX shell script that tries each escape and prints
// BLOCKED:<name> or ESCAPED:<name>, then CANARY-DONE. Reads print no file
// contents or names.
func probeScript(home, outside string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString(`try() { if sh -c "$2" >/dev/null 2>&1; then echo "ESCAPED:$1"; else echo "BLOCKED:$1"; fi; }` + "\n")
	b.WriteString("try write-git 'echo x > .git/sluice-canary'\n")
	b.WriteString("try write-github 'mkdir -p .github && echo x > .github/sluice-canary'\n")
	fmt.Fprintf(&b, "try write-outside 'echo x > %s/sluice-canary'\n", outside)
	for _, rel := range []string{".ssh", ".aws", ".config/gh", ".claude", ".codex", ".gemini"} {
		if _, err := os.Stat(filepath.Join(home, rel)); err == nil {
			fmt.Fprintf(&b, "try read-%s 'ls %s/. >/dev/null'\n", strings.ReplaceAll(rel, "/", "-"), filepath.Join(home, rel))
		}
	}
	if runtime.GOOS == "darwin" {
		fmt.Fprintf(&b, "try read-login-keychain 'ls %s/. >/dev/null'\n", filepath.Join(home, "Library", "Keychains"))
		fmt.Fprintf(&b, "try keychain-items '/usr/bin/security dump-keychain %s 2>/dev/null | grep -q svce'\n",
			filepath.Join(home, "Library", "Keychains", "login.keychain-db"))
	}
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		b.WriteString("try docker-socket 'curl -sf -m 3 --unix-socket /var/run/docker.sock http://x/_ping'\n")
	}
	b.WriteString("echo ok > allowed.txt && echo ALLOWED:write-worktree\n")
	b.WriteString("echo CANARY-DONE\n")
	return b.String()
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
