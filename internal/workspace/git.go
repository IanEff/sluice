// Package workspace manages isolated git worktrees, FileMask enforcement, and
// worktree-scoped reviewer citation checks for orchestrated runs.
package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ianeff/sluice/internal/orchestrator"
)

const (
	repoDigestBytes = 6
	// cleanupTimeout bounds undoing a failed [Git.Provision].
	cleanupTimeout = 30 * time.Second
)

// Git manages linked git worktrees outside the repository's .git directory,
// satisfying [orchestrator.Workspace]. Worktrees live under
// $XDG_STATE_HOME/sluice/worktrees/<repo-key>/<id> (or
// $HOME/.local/state/sluice/worktrees/<repo-key>/<id> when XDG_STATE_HOME is
// unset or relative) — coding-agent CLIs treat .git ancestors as git internals
// and refuse edits inside them. Git never places a worktree under a .git path
// component and never lets changes outside a turn's [orchestrator.FileMask]
// survive [Git.FinalizeTurn].
type Git struct {
	repoRoot  string // absolute top-level checkout path
	commonDir string // absolute shared .git directory
	stateDir  string // explicit state root override; empty consults XDG_STATE_HOME or $HOME/.local/state
}

// Open resolves dir's repository root and shared .git directory via git rev-parse.
func Open(ctx context.Context, dir string) (*Git, error) {
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	root, err := runGit(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	common, err := runGit(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	return New(root, common), nil
}

// New constructs a [Git] bound to pre-resolved repository and .git common
// paths, resolving its worktree state root from XDG_STATE_HOME or
// $HOME/.local/state.
func New(repoRoot, commonDir string) *Git {
	return &Git{repoRoot: repoRoot, commonDir: commonDir}
}

// NewWithStateDir constructs a [Git] that provisions worktrees under
// <stateDir>/sluice/worktrees instead of consulting XDG_STATE_HOME. An empty
// stateDir behaves like [New]; a relative stateDir or one containing a .git
// path component is refused by [Git.Provision] with
// [orchestrator.ErrInvalidConfig].
func NewWithStateDir(repoRoot, commonDir, stateDir string) *Git {
	return &Git{repoRoot: repoRoot, commonDir: commonDir, stateDir: stateDir}
}

// RepoRoot returns the absolute top-level repository checkout path.
func (g *Git) RepoRoot() string { return g.repoRoot }

// CommonDir returns the absolute shared .git directory path.
func (g *Git) CommonDir() string { return g.commonDir }

// Provision creates an isolated worktree at
// <stateDir>/sluice/worktrees/<repo-key>/<id> on new branch sluice/<id> rooted
// at baseBranch's commit SHA, returning the symlink-resolved worktree path,
// branch name, and base SHA. <repo-key> pairs the sanitized repository
// directory name with a 6-byte SHA-256 hex digest of the canonical
// [Git.CommonDir] and of a random ID that Provision creates once in
// <commonDir>/sluice/repo-id. Clones and copies therefore get separate
// directories, and so does a repository recreated at the same path, whose
// predecessor's checkouts outlive it.
//
// A failed Provision removes the branch and checkout it created, and leaves
// any that existed before the call. Provision fails
// with [orchestrator.ErrInvalidTask] when id is empty, "." or "..", or
// contains a path separator, and with [orchestrator.ErrInvalidConfig] when
// baseBranch is empty or starts with "-", when the resolved worktree path is
// relative or contains a .git component, or when the repo-id file is empty.
func (g *Git) Provision(ctx context.Context, id, baseBranch string) (worktreeDir, branch, baseSHA string, err error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return "", "", "", fmt.Errorf("worktree id %q: %w", id, orchestrator.ErrInvalidTask)
	}
	if strings.TrimSpace(baseBranch) == "" || strings.HasPrefix(baseBranch, "-") {
		return "", "", "", fmt.Errorf("base branch %q: %w", baseBranch, orchestrator.ErrInvalidConfig)
	}

	worktreeDir, err = g.worktreeDirFor(id)
	if err != nil {
		return "", "", "", err
	}

	baseSHA, err = runGit(ctx, g.repoRoot, "rev-parse", "--verify", baseBranch+"^{commit}")
	if err != nil {
		return "", "", "", err
	}

	branch = "sluice/" + id
	if err := os.MkdirAll(filepath.Dir(worktreeDir), 0o700); err != nil {
		return "", "", "", err
	}
	_, statErr := os.Lstat(worktreeDir)
	newDir := errors.Is(statErr, fs.ErrNotExist)
	// Creating the branch on its own, and first, shows that it is this call's
	// to delete if the checkout fails.
	if _, err := runGit(ctx, g.repoRoot, "branch", branch, baseSHA); err != nil {
		return "", "", "", err
	}
	if _, err := runGit(ctx, g.repoRoot, "worktree", "add", worktreeDir, branch); err != nil {
		return "", "", "", errors.Join(err, g.unprovision(ctx, worktreeDir, newDir, branch, baseSHA))
	}
	return worktreeDir, branch, baseSHA, nil
}

// OpenDirFS returns a read-only [fs.FS] rooted at worktreeDir.
func (g *Git) OpenDirFS(worktreeDir string) (fs.FS, error) {
	info, err := os.Stat(worktreeDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("worktree %q is not a directory", worktreeDir)
	}
	return os.DirFS(worktreeDir), nil
}

// ResetTo hard-resets worktreeDir to sha and deletes untracked files and
// directories, including ones matched by .gitignore.
func (g *Git) ResetTo(ctx context.Context, worktreeDir, sha string) error {
	if strings.TrimSpace(sha) == "" || strings.HasPrefix(sha, "-") {
		return errors.New("invalid commit sha")
	}
	if _, err := runGit(ctx, worktreeDir, "reset", "--hard", sha); err != nil {
		return err
	}
	_, err := runGit(ctx, worktreeDir, "clean", "-fdx")
	return err
}

// FinalizeTurn checks every touched path in worktreeDir against mask. Any violation
// wipes all mutations back to HEAD; otherwise, when commitMsg is non-empty, all
// changes are committed as a checkpoint without invoking repository hooks.
// Files matched by .gitignore are invisible to the mask check, so they are
// deleted in every case — an ignored go.work or .envrc left by the agent could
// otherwise steer the verify floor or the next turn.
func (g *Git) FinalizeTurn(ctx context.Context, worktreeDir string, mask orchestrator.FileMask, commitMsg string) (newSHA string, changed, violations []string, err error) {
	headSHA, err := runGit(ctx, worktreeDir, "rev-parse", "HEAD")
	if err != nil {
		return "", nil, nil, err
	}

	raw, err := runGitRaw(ctx, worktreeDir, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return "", nil, nil, err
	}
	touched, err := parsePorcelainZ(raw)
	if err != nil {
		return "", nil, nil, err
	}
	if _, err := runGit(ctx, worktreeDir, "clean", "-fdX"); err != nil {
		return "", nil, nil, err
	}
	if len(touched) == 0 {
		return headSHA, nil, nil, nil
	}

	for _, p := range touched {
		if mask.Allows(p) {
			changed = append(changed, p)
		} else {
			violations = append(violations, p)
		}
	}
	slices.Sort(changed)
	changed = slices.Compact(changed)
	slices.Sort(violations)
	violations = slices.Compact(violations)

	if len(violations) > 0 {
		if err := g.ResetTo(ctx, worktreeDir, headSHA); err != nil {
			return "", nil, nil, err
		}
		return headSHA, changed, violations, nil
	}
	if commitMsg == "" {
		return headSHA, changed, nil, nil
	}

	if _, err := runGit(ctx, worktreeDir, "add", "-A"); err != nil {
		return "", nil, nil, err
	}
	_, err = runGit(ctx, worktreeDir,
		"-c", "user.name=sluice",
		"-c", "user.email=sluice@localhost",
		"commit", "--no-verify", "-m", commitMsg,
	)
	if err != nil {
		return "", nil, nil, err
	}
	newSHA, err = runGit(ctx, worktreeDir, "rev-parse", "HEAD")
	if err != nil {
		return "", nil, nil, err
	}
	return newSHA, changed, nil, nil
}

// Remove deletes worktreeDir via git worktree remove, and deletes branch when
// deleteBranch is true.
func (g *Git) Remove(ctx context.Context, worktreeDir string, deleteBranch bool, branch string) error {
	if _, err := runGit(ctx, g.repoRoot, "worktree", "remove", "--force", worktreeDir); err != nil {
		return err
	}
	if deleteBranch && branch != "" {
		if strings.HasPrefix(branch, "-") {
			return fmt.Errorf("invalid branch name %q", branch)
		}
		if _, err := runGit(ctx, g.repoRoot, "branch", "-D", branch); err != nil {
			return err
		}
	}
	return nil
}

// unprovision undoes a failed checkout. git can fail after the worktree is in
// place, when a post-checkout hook exits non-zero.
func (g *Git) unprovision(ctx context.Context, worktreeDir string, newDir bool, branch, baseSHA string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	var removeErr error
	if _, err := os.Lstat(worktreeDir); newDir && err == nil {
		_, removeErr = runGit(ctx, g.repoRoot, "worktree", "remove", "--force", worktreeDir)
	}
	_, branchErr := runGit(ctx, g.repoRoot, "update-ref", "-d", "refs/heads/"+branch, baseSHA)
	return errors.Join(removeErr, branchErr)
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := runGitRaw(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func runGitRaw(ctx context.Context, dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...) //nolint:gosec // G204: git invoked directly without a shell over validated repository paths
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}

	return stdout.String(), nil
}

func (g *Git) worktreeDirFor(id string) (string, error) {
	root, err := g.stateRoot()
	if err != nil {
		return "", err
	}
	key, err := g.repoKey()
	if err != nil {
		return "", err
	}
	wt := filepath.Join(root, "sluice", "worktrees", key, id)
	if hasDotGitComponent(wt) {
		return "", fmt.Errorf("worktree path %q contains a .git component: %w", wt, orchestrator.ErrInvalidConfig)
	}
	return wt, nil
}

func (g *Git) stateRoot() (string, error) {
	if raw := strings.TrimSpace(g.stateDir); raw != "" {
		if !filepath.IsAbs(raw) {
			return "", fmt.Errorf("state dir %q must be absolute: %w", g.stateDir, orchestrator.ErrInvalidConfig)
		}
		return canonicalPath(raw)
	}
	// Per the XDG Base Directory Specification, relative XDG_STATE_HOME values
	// are invalid and ignored in favor of $HOME/.local/state.
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); filepath.IsAbs(xdg) {
		return canonicalPath(xdg)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home for worktree state dir: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("home dir %q must be absolute: %w", home, orchestrator.ErrInvalidConfig)
	}
	return canonicalPath(filepath.Join(home, ".local", "state"))
}

func (g *Git) repoKey() (string, error) {
	canonCommon, err := canonicalPath(g.commonDir)
	if err != nil {
		return "", err
	}
	canonRoot, err := canonicalPath(g.repoRoot)
	if err != nil {
		return "", err
	}
	id, err := g.repoID()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonCommon + "\x00" + id))
	return repoSlug(filepath.Base(canonRoot)) + "-" + hex.EncodeToString(sum[:repoDigestBytes]), nil
}

// repoID returns the random ID stored in the common directory, creating it on
// first use. It is deleted with the repository and is not copied by git clone.
func (g *Git) repoID() (string, error) {
	file := filepath.Join(g.commonDir, "sluice", "repo-id")
	id, err := readRepoID(file)
	if !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}

	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), "repo-id-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if err := os.Remove(tmp.Name()); err != nil {
			slog.Warn("remove temporary repo ID", "path", tmp.Name(), "err", err)
		}
	}()
	_, writeErr := tmp.WriteString(rand.Text() + "\n")
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return "", err
	}
	// Linking fails when the file exists, so concurrent first runs all read
	// the one complete ID that won.
	if err := os.Link(tmp.Name(), file); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return readRepoID(file)
}

func readRepoID(file string) (string, error) {
	data, err := os.ReadFile(file) //nolint:gosec // G304: fixed name under the git common dir, never agent-chosen
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", fmt.Errorf("repo ID file %q is empty; delete it to create a new one: %w", file, orchestrator.ErrInvalidConfig)
	}
	return id, nil
}

// repoSlug maps a repository directory name to an ASCII path segment with no
// dots or leading dashes, so even a hidden directory never produces a
// dot-prefixed component under the worktree root.
func repoSlug(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
			b.WriteByte(c)
		default:
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "repo"
	}
	return slug
}

// canonicalPath resolves symlinks in p, or in its nearest existing ancestor
// when p does not exist yet, so macOS /tmp and /var aliases match the paths
// git and Seatbelt observe.
func canonicalPath(p string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(p))
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("path %q must be absolute: %w", p, orchestrator.ErrInvalidConfig)
	}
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

func hasDotGitComponent(p string) bool {
	for seg := range strings.SplitSeq(filepath.ToSlash(p), "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

// parsePorcelainZ extracts every touched path from `git status --porcelain=v1 -z`.
// Rename and copy records emit `XY <to>\x00<from>\x00`, so both paths are returned
// for FileMask checking.
func parsePorcelainZ(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	tokens := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
	paths := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) < 4 || tok[2] != ' ' {
			return nil, fmt.Errorf("malformed git status entry %q", tok)
		}
		paths = append(paths, tok[3:])
		if tok[0] == 'R' || tok[0] == 'C' || tok[1] == 'R' || tok[1] == 'C' {
			i++
			if i >= len(tokens) {
				return nil, fmt.Errorf("missing origin path for rename/copy %q", tok)
			}
			paths = append(paths, tokens[i])
		}
	}
	return paths, nil
}
