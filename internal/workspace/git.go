// Package workspace manages isolated git worktrees, FileMask enforcement, and
// worktree-scoped reviewer citation checks for orchestrated runs.
package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// Git manages linked git worktrees under <git-common-dir>/sluice/worktrees,
// satisfying [orchestrator.Workspace].
type Git struct {
	repoRoot  string // absolute top-level checkout path
	commonDir string // absolute shared .git directory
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

// New constructs a [Git] bound to pre-resolved repository and .git common paths.
func New(repoRoot, commonDir string) *Git {
	return &Git{repoRoot: repoRoot, commonDir: commonDir}
}

// RepoRoot returns the absolute top-level repository checkout path.
func (g *Git) RepoRoot() string { return g.repoRoot }

// CommonDir returns the absolute shared .git directory path.
func (g *Git) CommonDir() string { return g.commonDir }

// Provision creates an isolated worktree at <commonDir>/sluice/worktrees/<id>
// on new branch sluice/<id> rooted at baseBranch's commit SHA.
func (g *Git) Provision(ctx context.Context, id, baseBranch string) (worktreeDir, branch, baseSHA string, err error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return "", "", "", fmt.Errorf("worktree id %q: %w", id, orchestrator.ErrInvalidTask)
	}
	if strings.TrimSpace(baseBranch) == "" || strings.HasPrefix(baseBranch, "-") {
		return "", "", "", fmt.Errorf("base branch %q: %w", baseBranch, orchestrator.ErrInvalidConfig)
	}

	baseSHA, err = runGit(ctx, g.repoRoot, "rev-parse", "--verify", baseBranch+"^{commit}")
	if err != nil {
		return "", "", "", err
	}

	branch = "sluice/" + id
	worktreeDir = filepath.Join(g.commonDir, "sluice", "worktrees", id)
	if err := os.MkdirAll(filepath.Dir(worktreeDir), 0o750); err != nil {
		return "", "", "", err
	}
	if _, err := runGit(ctx, g.repoRoot, "worktree", "add", "-b", branch, worktreeDir, baseSHA); err != nil {
		return "", "", "", err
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
