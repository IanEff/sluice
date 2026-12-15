package workspace

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// UnavailableSandboxNote is recorded in [orchestrator.Run.NotChecked] when the
// host OS kernel sandbox cannot run and post-turn git FileMask checks remain the
// sole enforcement layer.
const UnavailableSandboxNote = "os_kernel_sandbox (unavailable; git FileMask enforced post-turn)"

// SandboxBackend identifies the OS kernel filesystem sandbox wrapper.
type SandboxBackend string

const (
	// SandboxNone indicates no runnable OS kernel sandbox is available.
	SandboxNone SandboxBackend = ""
	// SandboxSeatbelt wraps turns with macOS sandbox-exec.
	SandboxSeatbelt SandboxBackend = "sandbox-exec"
	// SandboxBwrap wraps turns with Linux bubblewrap (bwrap).
	SandboxBwrap SandboxBackend = "bwrap"
)

var detectHostSandbox = sync.OnceValue(probeHostSandbox)

// Sandbox wraps agent subprocess commands in an OS kernel filesystem boundary
// derived from [orchestrator.TurnSpec].
type Sandbox struct {
	backend SandboxBackend
	binary  string
}

// DetectSandbox probes the host once and returns a [Sandbox] bound to macOS
// sandbox-exec or Linux bwrap when runnable, or an unavailable [Sandbox] when
// missing or blocked by an outer sandbox.
func DetectSandbox() *Sandbox {
	return detectHostSandbox()
}

// NewSandbox constructs a [Sandbox] for an explicit backend and wrapper binary.
// Passing [SandboxNone] or an empty binary yields an unavailable [Sandbox].
func NewSandbox(backend SandboxBackend, binary string) *Sandbox {
	bin := strings.TrimSpace(binary)
	if backend == SandboxNone || bin == "" {
		return &Sandbox{}
	}
	return &Sandbox{backend: backend, binary: bin}
}

// Available reports whether s has a runnable kernel sandbox backend configured.
func (s *Sandbox) Available() bool {
	return s != nil && s.backend != SandboxNone && s.binary != ""
}

// WrapCommand wraps bin and args in the configured OS kernel sandbox for spec,
// allocating an isolated scratch TMPDIR outside spec.WorktreeDir. When s is
// unavailable, it fails with [orchestrator.ErrInvalidConfig] if
// spec.RequireKernelSandbox is true, or returns bin and args unchanged with
// [UnavailableSandboxNote] in notChecked. Callers must invoke cleanup after the
// child process exits.
func (s *Sandbox) WrapCommand(
	spec orchestrator.TurnSpec,
	bin string,
	args []string,
) (wrappedBin string, wrappedArgs, extraEnv, notChecked []string, cleanup func() error, err error) {
	noop := func() error { return nil }
	if !s.Available() {
		if spec.RequireKernelSandbox {
			return "", nil, nil, nil, nil, fmt.Errorf("kernel sandbox unavailable: %w", orchestrator.ErrInvalidConfig)
		}
		return bin, slices.Clone(args), nil, []string{UnavailableSandboxNote}, noop, nil
	}

	switch s.backend {
	case SandboxSeatbelt, SandboxBwrap:
	default:
		return "", nil, nil, nil, nil, fmt.Errorf("unsupported sandbox backend %q: %w", s.backend, orchestrator.ErrInvalidConfig)
	}

	rawScratch, err := os.MkdirTemp("", "sluice-tmp-*")
	if err != nil {
		return "", nil, nil, nil, nil, fmt.Errorf("create sandbox scratch dir: %w", err)
	}
	removeScratch := func() {
		if rmErr := os.RemoveAll(rawScratch); rmErr != nil {
			slog.Warn("remove sandbox scratch dir", "path", rawScratch, "err", rmErr)
		}
	}

	scratch, err := canonicalPath(rawScratch)
	if err != nil {
		removeScratch()
		return "", nil, nil, nil, nil, err
	}

	switch s.backend {
	case SandboxSeatbelt:
		profile, err := BuildSeatbeltProfile(spec.WorktreeDir, scratch, spec.Mask)
		if err != nil {
			removeScratch()
			return "", nil, nil, nil, nil, err
		}
		pf, err := os.CreateTemp("", "sluice-*.sb")
		if err != nil {
			removeScratch()
			return "", nil, nil, nil, nil, fmt.Errorf("create seatbelt profile: %w", err)
		}
		profilePath := pf.Name()
		_, writeErr := pf.WriteString(profile)
		closeErr := pf.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			if rmErr := os.Remove(profilePath); rmErr != nil {
				slog.Warn("remove seatbelt profile", "path", profilePath, "err", rmErr)
			}
			removeScratch()
			return "", nil, nil, nil, nil, fmt.Errorf("write seatbelt profile: %w", err)
		}

		wrapped := append([]string{"-f", profilePath, "--", bin}, args...)
		cleanup = func() error {
			return errors.Join(os.Remove(profilePath), os.RemoveAll(rawScratch))
		}
		return s.binary, wrapped, []string{"TMPDIR=" + scratch}, nil, cleanup, nil

	case SandboxBwrap:
		bwrapArgs, err := BuildBwrapArgs(spec.WorktreeDir, scratch, spec.Mask, bin, args)
		if err != nil {
			removeScratch()
			return "", nil, nil, nil, nil, err
		}
		cleanup = func() error {
			return os.RemoveAll(rawScratch)
		}
		return s.binary, bwrapArgs, []string{"TMPDIR=" + scratch}, nil, cleanup, nil

	default:
		removeScratch()
		return "", nil, nil, nil, nil, fmt.Errorf("unsupported sandbox backend %q: %w", s.backend, orchestrator.ErrInvalidConfig)
	}
}

// BuildSeatbeltProfile renders a macOS Seatbelt (.sb) profile that restricts
// filesystem writes to scratchDir for read-only masks, or to worktreeDir minus
// .git and concrete mask.Deny paths for writer masks.
func BuildSeatbeltProfile(worktreeDir, scratchDir string, mask orchestrator.FileMask) (string, error) {
	wt, err := canonicalPath(worktreeDir)
	if err != nil {
		return "", err
	}
	scratch, err := canonicalPath(scratchDir)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")
	b.WriteString("(deny file-write*)\n")
	b.WriteString("(allow file-write*\n")
	b.WriteString("  (literal \"/dev/null\")\n")
	b.WriteString("  (literal \"/dev/tty\")\n")
	b.WriteString("  (literal \"/dev/dtracehelper\")\n")
	fmt.Fprintf(&b, "  (subpath %q))\n", scratch)

	if len(mask.Allow) == 0 {
		return b.String(), nil
	}

	b.WriteString("(allow file-write*\n")
	fmt.Fprintf(&b, "  (subpath %q))\n", wt)

	protected := protectedRelPaths(mask.Deny)
	b.WriteString("(deny file-write*\n")
	for i, rel := range protected {
		target := filepath.Join(wt, filepath.FromSlash(rel))
		fmt.Fprintf(&b, "  (literal %q)\n", target)
		suffix := "\n"
		if i == len(protected)-1 {
			suffix = ")\n"
		}
		fmt.Fprintf(&b, "  (subpath %q)%s", target, suffix)
	}
	return b.String(), nil
}

// BuildBwrapArgs constructs Linux bubblewrap arguments mounting / read-only,
// scratchDir writable, and worktreeDir either read-only (when mask.Allow is
// empty) or writable with read-only overlays over existing protected paths.
func BuildBwrapArgs(worktreeDir, scratchDir string, mask orchestrator.FileMask, bin string, args []string) ([]string, error) {
	wt, err := canonicalPath(worktreeDir)
	if err != nil {
		return nil, err
	}
	scratch, err := canonicalPath(scratchDir)
	if err != nil {
		return nil, err
	}
	targetBin := strings.TrimSpace(bin)
	if targetBin == "" {
		return nil, fmt.Errorf("empty target binary: %w", orchestrator.ErrInvalidConfig)
	}

	out := []string{
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--bind", scratch, scratch,
	}
	if len(mask.Allow) == 0 {
		out = append(out, "--ro-bind", wt, wt)
	} else {
		out = append(out, "--bind", wt, wt)
		for _, rel := range protectedRelPaths(mask.Deny) {
			target := filepath.Join(wt, filepath.FromSlash(rel))
			if _, statErr := os.Lstat(target); statErr == nil {
				out = append(out, "--ro-bind", target, target)
			}
		}
	}
	out = append(out, "--", targetBin)
	out = append(out, args...)
	return out, nil
}

func probeHostSandbox() *Sandbox {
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
		return NewSandbox(SandboxSeatbelt, bin)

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
		if err := exec.Command(bin, "--ro-bind", "/", "/", "--", trueBin).Run(); err != nil {
			return &Sandbox{}
		}
		return NewSandbox(SandboxBwrap, bin)

	default:
		return &Sandbox{}
	}
}

func canonicalPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", fmt.Errorf("sandbox path must not be empty: %w", orchestrator.ErrInvalidConfig)
	}
	if strings.ContainsAny(trimmed, "\x00\n\r") {
		return "", fmt.Errorf("sandbox path contains control character: %w", orchestrator.ErrInvalidConfig)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return filepath.Clean(abs), nil
}

func protectedRelPaths(deny []string) []string {
	rels := []string{".git"}
	for _, raw := range deny {
		p := strings.TrimSpace(raw)
		p = strings.TrimSuffix(p, "/**")
		if p == "" || strings.ContainsAny(p, "*?[") {
			continue
		}
		clean := path.Clean(p)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") {
			continue
		}
		rels = append(rels, clean)
	}
	slices.Sort(rels)
	return slices.Compact(rels)
}
