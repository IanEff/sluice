package agent

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/sandbox"
)

// UnconfinedNote is recorded in [orchestrator.Run.NotChecked] when a live
// vendor turn ran without the OS kernel sandbox, leaving only the vendor
// CLI's own --sandbox flag and the post-turn git FileMask check.
const UnconfinedNote = "os_kernel_sandbox (unavailable; vendor --sandbox flags and post-turn git FileMask only)"

// Confiner runs a command inside an OS kernel sandbox; [sandbox.Sandbox]
// satisfies it.
type Confiner interface {
	Available() bool
	Wrap(p sandbox.Policy, bin string, args []string) (wrappedBin string, wrappedArgs []string, cleanup func() error, err error)
}

// LiveCLI invokes pinned "claude", "codex", and "agy" CLIs headlessly inside
// [orchestrator.TurnSpec.WorktreeDir]. It never passes a permission-bypass
// flag unless Sandbox confines the turn, and gives any role other than
// [orchestrator.RoleWriter] read-only tools.
//
// When Sandbox is available, every turn runs confined: the vendor's own
// sandbox is switched off (macOS refuses a second Seatbelt sandbox inside the
// first), HOME and the vendor config directory point into a fresh
// [sandbox.Scratch], only the pinned vendor's login is staged there, the
// operator's credential stores ([sandbox.DefaultHiddenPaths]) are unreadable,
// and writes are limited to the scratch tree plus — for writers — the
// worktree minus .git and the mask's concrete Deny paths. When Sandbox is
// unavailable, a turn whose spec requires the sandbox fails before launch;
// otherwise it runs under the vendor's own sandbox flags and reports
// [UnconfinedNote].
type LiveCLI struct {
	Sandbox Confiner // confines every turn when non-nil and available
}

// Invoke executes one non-interactive vendor CLI turn in an isolated process
// group, feeding [orchestrator.TurnSpec.Prompt] on stdin. Non-zero CLI exits
// are returned in [orchestrator.TurnOutput.ExitCode] with a nil error;
// missing credentials, a required but unavailable sandbox, startup,
// cancellation, and timeout failures return a wrapped error.
func (l *LiveCLI) Invoke(ctx context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	if err := ctx.Err(); err != nil {
		return orchestrator.TurnOutput{}, err
	}

	confined := l.Sandbox != nil && l.Sandbox.Available()
	if !confined && spec.RequireKernelSandbox {
		return orchestrator.TurnOutput{}, fmt.Errorf("%s turn: %w: %w", spec.Pin.Vendor, sandbox.ErrUnavailable, orchestrator.ErrInvalidConfig)
	}

	bin, args, stdin, err := BuildVendorArgv(spec, confined)
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}

	if !confined {
		out, err := execTurn(ctx, spec, bin, args, ScrubEnv(os.Environ(), spec.Pin.Vendor), stdin)
		if err != nil {
			return orchestrator.TurnOutput{}, err
		}
		out.NotChecked = []string{UnconfinedNote}
		return out, nil
	}
	return l.invokeConfined(ctx, spec, bin, args, stdin)
}

func (l *LiveCLI) invokeConfined(ctx context.Context, spec orchestrator.TurnSpec, bin string, args []string, stdin string) (orchestrator.TurnOutput, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return orchestrator.TurnOutput{}, fmt.Errorf("resolve home for agent sandbox: %w", err)
	}
	scratch, err := sandbox.NewScratch()
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}
	defer func() {
		if err := scratch.Remove(); err != nil {
			slog.Warn("remove agent scratch dir", "path", scratch.Root, "err", err)
		}
	}()

	environ := withoutHostIPC(ScrubEnv(os.Environ(), spec.Pin.Vendor))
	login, err := stageLogin(spec.Pin.Vendor, scratch, environ, home)
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}
	defer func() {
		if err := login.syncBack(); err != nil {
			slog.Warn("sync refreshed vendor login back to host", "vendor", spec.Pin.Vendor, "err", err)
		}
	}()

	policy, err := TurnPolicy(spec, scratch.Root, sandbox.DefaultHiddenPaths(home))
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}
	wbin, wargs, cleanup, err := l.Sandbox.Wrap(policy, bin, args)
	if err != nil {
		return orchestrator.TurnOutput{}, fmt.Errorf("sandbox %s turn: %w", spec.Pin.Vendor, err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			slog.Warn("clean up agent sandbox", "err", err)
		}
	}()

	env := sandbox.OverrideEnv(scratch.Env(environ), login.env...)
	return execTurn(ctx, spec, wbin, wargs, env, stdin)
}

// TurnPolicy derives the kernel [sandbox.Policy] for one confined turn.
// Every role may write scratchDir and reach the network (the vendor CLI needs
// its API). A writer (a mask with Allow entries) may also write
// spec.WorktreeDir except .git and each concrete path in mask.Deny; glob Deny
// patterns are left to the post-turn git FileMask check. Any other role gets
// a read-only worktree.
func TurnPolicy(spec orchestrator.TurnSpec, scratchDir string, hidden []string) (sandbox.Policy, error) {
	if strings.TrimSpace(spec.WorktreeDir) == "" {
		return sandbox.Policy{}, fmt.Errorf("empty worktree dir: %w", orchestrator.ErrInvalidConfig)
	}
	p := sandbox.Policy{
		WritablePaths: []string{scratchDir},
		HiddenPaths:   hidden,
		Network:       true,
	}
	if spec.Role != orchestrator.RoleWriter || len(spec.Mask.Allow) == 0 {
		return p, nil
	}
	wt, err := filepath.Abs(spec.WorktreeDir)
	if err != nil {
		return sandbox.Policy{}, err
	}
	p.WritablePaths = append(p.WritablePaths, wt)
	for _, rel := range protectedRelPaths(spec.Mask.Deny) {
		p.ReadOnlyPaths = append(p.ReadOnlyPaths, filepath.Join(wt, filepath.FromSlash(rel)))
	}
	return p, nil
}

// protectedRelPaths returns .git plus every Deny entry that names one
// concrete path (a trailing "/**" is accepted), dropping glob patterns and
// anything that escapes the worktree.
func protectedRelPaths(deny []string) []string {
	rels := []string{".git"}
	for _, raw := range deny {
		p := strings.TrimSuffix(strings.TrimSpace(raw), "/**")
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

// BuildVendorArgv translates spec into the resolved executable, CLI flags,
// and stdin payload for "claude", "codex", or "agy". Any role other than
// [orchestrator.RoleWriter] receives read-only tools. confined reports
// whether sluice's kernel sandbox wraps the turn: when true the vendor's own
// sandbox is switched off and a writer may run shell commands, because the
// outer sandbox enforces the boundary; when false the vendor's sandbox flags
// stay on and claude writers get no shell. Empty models fail with
// [orchestrator.ErrUnpinnedModel] and unsupported vendors with
// [orchestrator.ErrInvalidConfig].
func BuildVendorArgv(spec orchestrator.TurnSpec, confined bool) (binary string, args []string, stdin string, err error) {
	vendor := strings.ToLower(strings.TrimSpace(spec.Pin.Vendor))
	model := strings.TrimSpace(spec.Pin.Model)
	if model == "" {
		return "", nil, "", fmt.Errorf("empty model for vendor %q: %w", spec.Pin.Vendor, orchestrator.ErrUnpinnedModel)
	}
	writer := spec.Role == orchestrator.RoleWriter

	switch vendor {
	case "claude":
		tools := "Read,Glob,Grep"
		switch {
		case writer && confined:
			tools = "Read,Edit,Write,Glob,Grep,Bash"
		case writer:
			tools = "Read,Edit,Write,Glob,Grep"
		}
		args = []string{"-p", "--model", model, "--allowedTools", tools}
	case "codex":
		mode := "read-only"
		switch {
		case confined:
			// The outer kernel sandbox enforces the role's boundary; codex's
			// own Seatbelt or Landlock layer cannot start inside it.
			mode = "danger-full-access"
		case writer:
			mode = "workspace-write"
		}
		args = []string{"exec", "--ephemeral", "--model", model, "--sandbox", mode, "-"}
	case "agy":
		mode := "plan"
		if writer {
			mode = "accept-edits"
		}
		args = []string{"-p", "--disable-slash-commands"}
		if !confined {
			args = append(args, "--sandbox")
		}
		args = append(args, "--mode", mode, "--model", model)
	default:
		return "", nil, "", fmt.Errorf("unsupported live vendor %q: %w", spec.Pin.Vendor, orchestrator.ErrInvalidConfig)
	}

	bin, err := resolveBinary(spec.Pin.Binary, vendor)
	if err != nil {
		return "", nil, "", err
	}
	return bin, args, spec.Prompt, nil
}

func resolveBinary(override, defaultBin string) (string, error) {
	bin := strings.TrimSpace(override)
	if bin == "" {
		bin = strings.TrimSpace(defaultBin)
	}
	if bin == "" {
		return "", fmt.Errorf("empty binary path: %w", orchestrator.ErrInvalidConfig)
	}
	if strings.ContainsRune(bin, filepath.Separator) && !filepath.IsAbs(bin) {
		return filepath.Abs(bin)
	}
	return bin, nil
}
