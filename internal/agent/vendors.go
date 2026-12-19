package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/sandbox"
)

// UnconfinedNote is recorded in [orchestrator.Run.NotChecked] when a live
// vendor turn ran without the OS kernel sandbox, leaving only the vendor
// CLI's own --sandbox flag and the post-turn git FileMask check.
const UnconfinedNote = "os_kernel_sandbox (unavailable; vendor --sandbox flags and post-turn git FileMask only)"

// LiveCLI invokes pinned "claude", "codex", and "agy" CLIs headlessly inside
// [orchestrator.TurnSpec.WorktreeDir] through an [Executor]. It never passes a
// permission-bypass flag unless the Executor confines the turn, and gives any
// role other than [orchestrator.RoleWriter] read-only tools.
//
// When the Executor confines, every turn runs with the vendor's own sandbox
// switched off (macOS refuses a second Seatbelt sandbox inside the first),
// HOME and the vendor config directory pointed into a fresh
// [sandbox.Scratch], only the pinned vendor's login staged there, the
// operator's credential stores ([sandbox.DefaultHiddenPaths]) unreadable, and
// writes limited to the scratch tree plus — for writers — the worktree minus
// .git and the mask's concrete Deny paths. When the Executor cannot confine, a
// turn whose spec requires the sandbox fails before launch; otherwise it runs
// under the vendor's own sandbox flags and reports [UnconfinedNote].
type LiveCLI struct {
	Exec Executor // required; runs every turn
}

// Invoke executes one non-interactive vendor CLI turn in an isolated process
// group, feeding [orchestrator.TurnSpec.Prompt] on stdin. Non-zero CLI exits
// are returned in [orchestrator.TurnOutput.ExitCode] with a nil error.
// Missing credentials and a required but unavailable sandbox fail with
// [orchestrator.ErrInvalidConfig] before launch; a turn that never started
// fails with [ErrTurnNotStarted]; a turn that started and ran past
// spec.Timeout fails with [orchestrator.ErrTurnTimedOut], or with
// [ErrAPIUnavailable] when claude was still retrying its API; cancellation
// returns the context's error. A failure to prepare a confined turn also wraps
// [orchestrator.ErrSetupFailed].
//
// A claude turn's Stdout is its final answer, or everything it printed when it
// gave none, and its Refused lists the file edits claude denied.
func (l *LiveCLI) Invoke(ctx context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	if err := ctx.Err(); err != nil {
		return orchestrator.TurnOutput{}, err
	}

	mode, err := l.Exec.Mode(spec.RequireKernelSandbox)
	if err != nil {
		return orchestrator.TurnOutput{}, fmt.Errorf("%s turn: %w: %w", spec.Pin.Vendor, err, orchestrator.ErrInvalidConfig)
	}
	confined := mode == executor.Confined

	bin, args, stdin, err := BuildVendorArgv(spec, confined)
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}
	req := executor.Request{
		Mode:  mode,
		Argv:  append([]string{bin}, args...),
		Dir:   spec.WorktreeDir,
		Env:   ScrubEnv(os.Environ(), spec.Pin.Vendor),
		Stdin: strings.NewReader(stdin),
	}

	if !confined {
		out, err := runTurn(ctx, l.Exec, spec, nil, req)
		out.NotChecked = []string{UnconfinedNote}
		return out, err
	}
	return l.invokeConfined(ctx, spec, req)
}

func (l *LiveCLI) invokeConfined(ctx context.Context, spec orchestrator.TurnSpec, req executor.Request) (orchestrator.TurnOutput, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return orchestrator.TurnOutput{}, fmt.Errorf("resolve home for agent sandbox: %w: %w", err, orchestrator.ErrSetupFailed)
	}
	scratch, err := sandbox.NewScratch()
	if err != nil {
		return orchestrator.TurnOutput{}, fmt.Errorf("%w: %w", err, orchestrator.ErrSetupFailed)
	}
	defer func() {
		if err := scratch.Remove(); err != nil {
			slog.Warn("remove agent scratch dir", "path", scratch.Root, "err", err)
		}
	}()

	environ := withoutHostIPC(req.Env)
	login, err := stageLogin(spec.Pin.Vendor, scratch, environ, home)
	if err != nil {
		return orchestrator.TurnOutput{}, err
	}
	defer func() {
		if err := login.syncBack(); err != nil {
			slog.Warn("sync refreshed vendor login back to host", "vendor", spec.Pin.Vendor, "err", err)
		}
	}()

	req.Policy, err = TurnPolicy(spec, scratch.Root, sandbox.DefaultHiddenPaths(home))
	if err != nil {
		return orchestrator.TurnOutput{}, fmt.Errorf("agent sandbox policy: %w: %w", err, orchestrator.ErrSetupFailed)
	}
	req.Env = sandbox.OverrideEnv(scratch.Env(environ), login.env...)
	return runTurn(ctx, l.Exec, spec, login.secrets, req)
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

// reviewerTools is what a confined claude reviewer may use: read and search
// tools, plus git's read-only inspection commands, so it can run the
// "git diff <base>..<head>" its prompt asks for. Without them it sees only the
// final files and never what the writer changed. Any other shell command stays
// off, and the kernel sandbox keeps the worktree read-only regardless.
const reviewerTools = "Read,Glob,Grep,Bash(git diff:*),Bash(git log:*),Bash(git show:*)"

// BuildVendorArgv translates spec into the executable, CLI flags,
// and stdin payload for "claude", "codex", or "agy". Any role other than
// [orchestrator.RoleWriter] receives read-only tools; a claude reviewer in a
// confined turn also gets git's read-only commands ([reviewerTools]). confined reports
// whether sluice's kernel sandbox wraps the turn: when true the vendor's own
// sandbox is switched off and a writer may run shell commands, because the
// outer sandbox enforces the boundary; when false the vendor's sandbox flags
// stay on and claude writers get no shell. claude turns load neither the
// worktree's settings, hooks and CLAUDE.md nor its MCP servers, and codex
// turns load neither its AGENTS.md nor, with [orchestrator.TurnSpec.WorktreeDir]
// set, its .codex directory — the writer may have edited them. codex never asks
// for approval, which an unattended turn cannot give. claude reports in
// "stream-json", which [LiveCLI.Invoke] reads back into plain output. Empty
// models fail with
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
		case confined && spec.Role == orchestrator.RoleReviewer:
			tools = reviewerTools
		}
		args = []string{"-p", "--model", model, "--setting-sources", "user", "--strict-mcp-config", "--output-format", "stream-json", "--verbose", "--allowedTools", tools}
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
		args = []string{
			"exec", "--ephemeral", "--model", model, "--sandbox", mode,
			// exec otherwise rejects whatever it decides needs approval.
			"-c", `approval_policy="never"`,
			// Steering files already arrive in the prompt.
			"-c", "project_doc_max_bytes=0",
		}
		if spec.WorktreeDir != "" {
			trust, err := untrustedProject(spec.WorktreeDir)
			if err != nil {
				return "", nil, "", err
			}
			args = append(args, "-c", trust)
		}
		args = append(args, "-")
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

// untrustedProject renders the codex config override that marks dir untrusted
// for one turn, so a trust entry in the operator's config, for dir or for the
// repository it is a worktree of, cannot start the project's MCP servers.
func untrustedProject(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve worktree dir: %w", err)
	}
	// codex looks trust up by resolved path. A directory that does not exist
	// keeps its absolute name, and the turn then fails to start.
	switch resolved, err := filepath.EvalSymlinks(abs); {
	case err == nil:
		abs = resolved
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("resolve worktree dir: %w", err)
	}
	// A JSON string is a valid TOML basic string. The inline table is needed:
	// -c splits a dotted key at every dot, including those in a path.
	key, err := json.Marshal(abs)
	if err != nil {
		return "", fmt.Errorf("quote worktree dir: %w", err)
	}
	return "projects={" + string(key) + `={trust_level="untrusted"}}`, nil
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
