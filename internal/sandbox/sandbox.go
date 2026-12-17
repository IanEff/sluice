// Package sandbox confines a child process inside an OS kernel boundary
// (macOS Seatbelt or Linux bubblewrap) described by a vendor-neutral [Policy],
// and stages the throwaway [Scratch] runtime directories that keep the child
// off the operator's real home directory. It knows nothing about git, agent
// vendors, or run state.
package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// ErrUnavailable reports that the host has no runnable kernel sandbox, either
// because the wrapper binary is missing or because the current process already
// runs inside a sandbox that forbids nesting one.
var ErrUnavailable = errors.New("kernel sandbox unavailable")

// ErrInvalidPolicy reports a [Policy] path or command that cannot be rendered
// into a sandbox profile.
var ErrInvalidPolicy = errors.New("invalid sandbox policy")

// Backend identifies the OS kernel sandbox wrapper.
type Backend string

const (
	// BackendNone means no runnable kernel sandbox is configured.
	BackendNone Backend = ""
	// BackendSeatbelt wraps commands with macOS sandbox-exec.
	BackendSeatbelt Backend = "sandbox-exec"
	// BackendBwrap wraps commands with Linux bubblewrap.
	BackendBwrap Backend = "bwrap"
)

// Policy describes what a confined process may touch. Every path is an
// absolute host path; symlinks in it, or in its nearest existing ancestor,
// are resolved before rendering. A path listed in none of the fields is
// readable but not writable.
type Policy struct {
	// WritablePaths are subtrees the child may create, modify, and delete in.
	WritablePaths []string
	// ReadOnlyPaths are carve-outs inside WritablePaths that stay read-only.
	// Under [BackendBwrap], a carve-out that does not exist when the command
	// starts is not enforced, because bubblewrap can only mount over existing
	// paths.
	ReadOnlyPaths []string
	// HiddenPaths are files or subtrees the child may neither read nor write.
	// Under [BackendBwrap], entries missing at start are skipped.
	HiddenPaths []string
	// Network permits connections beyond loopback when true. When false the
	// child can reach only localhost.
	Network bool
}

// Sandbox wraps commands in the host's kernel sandbox. Beyond the [Policy]
// passed to [Sandbox.Wrap], every wrapped command is also denied the user
// keychains (Seatbelt) and the ability to signal processes outside the
// sandbox — keychain items written through /usr/bin/security are readable by
// any process of the same user, so leaving them open would hand every
// vendor's stored login to whichever agent runs.
type Sandbox struct {
	backend Backend
	binary  string
}

var detectHost = sync.OnceValue(probeHost)

// Detect probes the host once per process and returns a [Sandbox] bound to
// sandbox-exec on macOS or bwrap on Linux, or an unavailable [Sandbox] when
// the wrapper is missing or cannot start (for example, when nested inside
// another Seatbelt sandbox).
func Detect() *Sandbox {
	return detectHost()
}

// New returns a [Sandbox] for an explicit backend and wrapper binary. Passing
// [BackendNone] or an empty binary yields an unavailable [Sandbox].
func New(backend Backend, binary string) *Sandbox {
	bin := strings.TrimSpace(binary)
	if backend == BackendNone || bin == "" {
		return &Sandbox{}
	}
	return &Sandbox{backend: backend, binary: bin}
}

// Available reports whether s can wrap commands.
func (s *Sandbox) Available() bool {
	return s != nil && s.backend != BackendNone && s.binary != ""
}

// Backend reports which wrapper s uses, or [BackendNone].
func (s *Sandbox) Backend() Backend {
	if !s.Available() {
		return BackendNone
	}
	return s.backend
}

// Wrap rewrites bin and args to run under s enforcing p. The caller must run
// cleanup after the child exits; it removes any profile file Wrap wrote. Wrap
// fails with [ErrUnavailable] when s is unavailable and with
// [ErrInvalidPolicy] when p or bin cannot be rendered. It never falls back to
// running the command unconfined.
func (s *Sandbox) Wrap(p Policy, bin string, args []string) (wrappedBin string, wrappedArgs []string, cleanup func() error, err error) {
	if !s.Available() {
		return "", nil, nil, ErrUnavailable
	}
	if strings.TrimSpace(bin) == "" {
		return "", nil, nil, fmt.Errorf("empty target binary: %w", ErrInvalidPolicy)
	}

	switch s.backend {
	case BackendSeatbelt:
		profile, err := BuildSeatbeltProfile(p)
		if err != nil {
			return "", nil, nil, err
		}
		pf, err := os.CreateTemp("", "sluice-*.sb")
		if err != nil {
			return "", nil, nil, fmt.Errorf("create seatbelt profile: %w", err)
		}
		profilePath := pf.Name()
		_, writeErr := pf.WriteString(profile)
		if err := errors.Join(writeErr, pf.Close()); err != nil {
			if rmErr := os.Remove(profilePath); rmErr != nil {
				slog.Warn("remove seatbelt profile", "path", profilePath, "err", rmErr)
			}
			return "", nil, nil, fmt.Errorf("write seatbelt profile: %w", err)
		}
		wrapped := append([]string{"-f", profilePath, "--", bin}, args...)
		return s.binary, wrapped, func() error { return os.Remove(profilePath) }, nil

	case BackendBwrap:
		bwrapArgs, err := BuildBwrapArgs(p, bin, args)
		if err != nil {
			return "", nil, nil, err
		}
		return s.binary, bwrapArgs, func() error { return nil }, nil

	default:
		return "", nil, nil, fmt.Errorf("unsupported backend %q: %w", s.backend, ErrInvalidPolicy)
	}
}

// BuildSeatbeltProfile renders p as a macOS Seatbelt (.sb) profile. The
// profile starts from (allow default), denies every file write outside
// p.WritablePaths and a few /dev character devices, re-denies
// p.ReadOnlyPaths, denies reads of p.HiddenPaths, and always denies the
// user keychains, signals to processes outside the sandbox, and unix-socket connects
// other than system DNS and sockets inside p.WritablePaths — hiding a socket's
// directory does not stop a connect, and the Docker and ssh-agent sockets
// each hand out host-level authority. Without p.Network, outbound IP
// connections are limited to localhost; listening stays allowed so tests can
// serve on loopback. Later Seatbelt rules take precedence over earlier ones,
// so the order is load-bearing.
func BuildSeatbeltProfile(p Policy) (string, error) {
	writable, err := canonicalPaths(p.WritablePaths)
	if err != nil {
		return "", err
	}
	readOnly, err := canonicalPaths(p.ReadOnlyPaths)
	if err != nil {
		return "", err
	}
	hidden, err := canonicalPaths(p.HiddenPaths)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n")

	b.WriteString("(deny file-write*)\n(allow file-write*\n")
	for _, dev := range []string{"/dev/null", "/dev/zero", "/dev/tty", "/dev/stdout", "/dev/stderr", "/dev/dtracehelper"} {
		fmt.Fprintf(&b, "  (literal %q)\n", dev)
	}
	for _, w := range writable {
		fmt.Fprintf(&b, "  (subpath %q)\n", w)
	}
	b.WriteString(")\n")

	writeRule(&b, "(deny file-write*", readOnly)
	writeRule(&b, "(deny file-read* file-write*", hidden)

	b.WriteString(keychainRules)
	b.WriteString("(deny signal (target others))\n(allow signal (target same-sandbox))\n")

	if !p.Network {
		b.WriteString("(deny network-outbound (remote ip))\n" +
			"(allow network-outbound (remote ip \"localhost:*\"))\n")
	}

	b.WriteString("(deny network-outbound (remote unix-socket))\n" +
		"(allow network-outbound\n" +
		"  (remote unix-socket (path-literal \"/private/var/run/mDNSResponder\"))\n")
	for _, w := range writable {
		fmt.Fprintf(&b, "  (remote unix-socket (subpath %q))\n", w)
	}
	b.WriteString(")\n")
	return b.String(), nil
}

// keychainRules hide every user's file-based keychains and the
// data-protection keychain daemon from the child. The legacy SecurityServer
// stays reachable because TLS stacks that load native root certificates
// (rustls in codex, for one) read trust settings through it; with the keychain
// files unreadable it serves no user secrets.
const keychainRules = "(deny file-read* file-write* (regex #\"^/Users/[^/]+/Library/Keychains(/|$)\"))\n" +
	"(deny mach-lookup\n" +
	"  (global-name \"com.apple.securityd.xpc\")\n" +
	"  (global-name \"com.apple.security.agent\"))\n"

// writeRule appends one Seatbelt rule opening with head that matches each path
// both as a literal and as a subtree, or nothing when paths is empty.
func writeRule(b *strings.Builder, head string, paths []string) {
	if len(paths) == 0 {
		return
	}
	b.WriteString(head + "\n")
	for _, p := range paths {
		fmt.Fprintf(b, "  (literal %q)\n  (subpath %q)\n", p, p)
	}
	b.WriteString(")\n")
}

// BuildBwrapArgs renders p as bubblewrap arguments followed by bin and args.
// The host root is mounted read-only with fresh /dev and /proc, the child gets
// its own PID and IPC namespaces and dies with its parent, p.WritablePaths are
// bound read-write, existing p.ReadOnlyPaths are re-bound read-only, existing
// p.HiddenPaths are covered by an empty tmpfs (directories) or /dev/null
// (files), and the network namespace is unshared unless p.Network is true.
func BuildBwrapArgs(p Policy, bin string, args []string) ([]string, error) {
	target := strings.TrimSpace(bin)
	if target == "" {
		return nil, fmt.Errorf("empty target binary: %w", ErrInvalidPolicy)
	}
	writable, err := canonicalPaths(p.WritablePaths)
	if err != nil {
		return nil, err
	}
	readOnly, err := canonicalPaths(p.ReadOnlyPaths)
	if err != nil {
		return nil, err
	}
	hidden, err := canonicalPaths(p.HiddenPaths)
	if err != nil {
		return nil, err
	}

	out := []string{
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--unshare-pid",
		"--unshare-ipc",
		"--die-with-parent",
	}
	if !p.Network {
		out = append(out, "--unshare-net")
	}
	for _, w := range writable {
		out = append(out, "--bind", w, w)
	}
	for _, r := range readOnly {
		if _, err := os.Lstat(r); err == nil {
			out = append(out, "--ro-bind", r, r)
		}
	}
	for _, h := range hidden {
		info, err := os.Lstat(h)
		switch {
		case err != nil:
			continue
		case info.IsDir():
			out = append(out, "--tmpfs", h)
		default:
			out = append(out, "--ro-bind", "/dev/null", h)
		}
	}
	out = append(out, "--", target)
	return append(out, args...), nil
}

// DefaultHiddenPaths lists the credential stores under home that no confined
// process may read: SSH, cloud, and package-registry credentials, the GitHub
// CLI and gcloud configs, the login state of the agent CLIs sluice drives, and
// the Keychain database files. On Linux, where bubblewrap cannot filter
// unix-socket connects the way Seatbelt does, it adds the sockets that hand
// out host authority: the per-user runtime directory (D-Bus and the secret
// service), container-engine sockets, and OpenSSH agent directories under
// /tmp. Abstract-namespace sockets stay reachable unless the network is
// unshared.
func DefaultHiddenPaths(home string) []string {
	rels := []string{
		".ssh", ".aws", ".azure", ".gnupg", ".kube", ".docker",
		".netrc", ".git-credentials", ".npmrc", ".pypirc",
		".config/gh", ".config/gcloud",
		".claude", ".claude.json", ".codex", ".gemini",
		".antigravity", ".antigravitycli",
		"Library/Keychains",
	}
	out := make([]string, 0, len(rels)+1)
	for _, r := range rels {
		out = append(out, filepath.Join(home, filepath.FromSlash(r)))
	}
	if runtime.GOOS == "linux" {
		out = append(out,
			fmt.Sprintf("/run/user/%d", os.Getuid()),
			"/run/docker.sock",
			"/run/containerd",
			"/run/podman",
		)
		if agents, err := filepath.Glob("/tmp/ssh-*"); err == nil {
			out = append(out, agents...)
		}
	}
	return out
}

func probeHost() *Sandbox {
	switch runtime.GOOS {
	case "darwin":
		bin, err := exec.LookPath("sandbox-exec")
		if err != nil {
			return &Sandbox{}
		}
		//nolint:gosec // G204: fixed probe arguments against LookPath-resolved OS sandbox binary
		if err := exec.Command(bin, "-p", "(version 1)(allow default)", "/usr/bin/true").Run(); err != nil {
			return &Sandbox{}
		}
		return New(BackendSeatbelt, bin)

	case "linux":
		bin, err := exec.LookPath("bwrap")
		if err != nil {
			return &Sandbox{}
		}
		trueBin, err := exec.LookPath("true")
		if err != nil {
			return &Sandbox{}
		}
		//nolint:gosec // G204: fixed probe arguments against LookPath-resolved bwrap binary
		if err := exec.Command(bin, "--ro-bind", "/", "/", "--unshare-pid", "--dev", "/dev", "--proc", "/proc", "--", trueBin).Run(); err != nil {
			return &Sandbox{}
		}
		return New(BackendBwrap, bin)

	default:
		return &Sandbox{}
	}
}

func canonicalPaths(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		c, err := canonicalPath(p)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// canonicalPath resolves symlinks in p, or in its nearest existing ancestor
// when p does not exist yet, so that a rule for /var/x/new matches the
// /private/var/x/new path the macOS kernel actually checks.
func canonicalPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	switch {
	case trimmed == "":
		return "", fmt.Errorf("empty path: %w", ErrInvalidPolicy)
	case strings.ContainsAny(trimmed, "\x00\n\r\""):
		return "", fmt.Errorf("path %q contains a control or quote character: %w", trimmed, ErrInvalidPolicy)
	case !filepath.IsAbs(trimmed):
		return "", fmt.Errorf("path %q is not absolute: %w", trimmed, ErrInvalidPolicy)
	}

	clean := filepath.Clean(trimmed)
	var missing []string
	for dir := clean; ; dir = filepath.Dir(dir) {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Join(append([]string{resolved}, missing...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("resolve %q: %w", dir, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return clean, nil
		}
		missing = append([]string{filepath.Base(dir)}, missing...)
	}
}
