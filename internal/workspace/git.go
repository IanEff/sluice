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
	"syscall"
	"time"

	"github.com/ianeff/sluice/internal/orchestrator"
)

const (
	repoDigestBytes = 6
	// cleanupTimeout bounds undoing a failed [Git.Provision].
	cleanupTimeout = 30 * time.Second
	// lockPoll is how often a waiting [Git.Provision] retries the lock.
	lockPoll = 20 * time.Millisecond
)

// hookEvents is every hook event githooks(5) documents. Every git command Git
// runs passes hook.<event>.enabled=false for each, which per git-hook(1) stops
// hooks defined in config with hook.<name>.command and the hooks directory
// alike from firing for that event. git-hook(1) documents that key from git
// 2.55; the git 2.54 page documents config hooks without it. Older git ignores
// the key, core.hooksPath=/dev/null covers the hooks directory there, and on
// git 2.54 config hooks still run.
var hookEvents = []string{
	"applypatch-msg", "pre-applypatch", "post-applypatch",
	"pre-commit", "pre-merge-commit", "prepare-commit-msg", "commit-msg", "post-commit",
	"pre-rebase", "post-checkout", "post-merge", "pre-push",
	"pre-receive", "update", "proc-receive", "post-receive", "post-update",
	"reference-transaction", "receive-report", "push-to-checkout",
	"pre-auto-gc", "post-rewrite", "sendemail-validate", "fsmonitor-watchman",
	"p4-changelist", "p4-prepare-changelist", "p4-post-changelist", "p4-pre-submit",
	"post-index-change",
}

// Git manages linked git worktrees outside the repository's .git directory,
// satisfying [orchestrator.Workspace]. Worktrees live under
// $XDG_STATE_HOME/sluice/worktrees/<repo-key>/<id> (or
// $HOME/.local/state/sluice/worktrees/<repo-key>/<id> when XDG_STATE_HOME is
// unset or relative) — coding-agent CLIs treat .git ancestors as git internals
// and refuse edits inside them. Git never places a worktree under a .git path
// component and never lets changes outside a turn's [orchestrator.FileMask]
// survive [Git.FinalizeTurn]. None of its git commands runs an fsmonitor
// command or a repository hook from the hooks directory, nor, except on git
// 2.54, a hook defined in config with hook.<name>.command (see [hookEvents]);
// checkout filters still run.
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

// New constructs a [Git] bound to pre-resolved repository and .git common
// paths, resolving its worktree state root from XDG_STATE_HOME or
// $HOME/.local/state.
func New(repoRoot, commonDir string) *Git {
	return &Git{repoRoot: repoRoot, commonDir: commonDir}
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
// Provision also completes an earlier call for id whose result was lost. It
// returns an existing checkout when that is at the expected path, unlocked, on
// sluice/<id> at baseBranch's current commit, and holds no modified, untracked
// or ignored file; it adds the checkout when only the branch exists, at that
// commit. Any other existing branch or checkout is refused with
// [orchestrator.ErrInvalidTask] and left untouched.
//
// Calls for one repository run one at a time, because git fails when two
// worktrees are added at once; waiting ends when ctx does. A failed Provision
// removes the branch and checkout it created, and leaves any that existed
// before the call. Provision fails with [orchestrator.ErrInvalidTask] when id is empty, "." or "..", or
// contains a path separator, and with [orchestrator.ErrInvalidConfig] when
// baseBranch is empty or starts with "-", when the resolved worktree path is
// relative or contains a .git component, or when the repo-id file is empty.
func (g *Git) Provision(ctx context.Context, id, baseBranch string) (worktreeDir, branch, baseSHA string, err error) {
	if err := checkID(id); err != nil {
		return "", "", "", err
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
	unlock, err := g.lockProvision(ctx)
	if err != nil {
		return "", "", "", err
	}
	defer unlock()

	if err := g.checkout(ctx, worktreeDir, branch, baseSHA); err != nil {
		return "", "", "", err
	}
	return worktreeDir, branch, baseSHA, nil
}

// checkID refuses an id that cannot name one directory under the worktree
// root.
func checkID(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return fmt.Errorf("worktree id %q: %w", id, orchestrator.ErrInvalidTask)
	}
	return nil
}

// checkout puts branch at baseSHA into worktreeDir, creating whatever is
// missing.
func (g *Git) checkout(ctx context.Context, worktreeDir, branch, baseSHA string) error {
	ref := "refs/heads/" + branch
	tip, err := g.branchTip(ctx, branch)
	if err != nil {
		return err
	}
	_, statErr := os.Lstat(worktreeDir)
	newDir := errors.Is(statErr, fs.ErrNotExist)
	newBranch := tip == ""

	if newBranch {
		// Creating the branch on its own, and first, shows that it is this
		// call's to delete if the checkout fails.
		if _, err := runGit(ctx, g.repoRoot, "branch", branch, baseSHA); err != nil {
			return err
		}
	} else {
		present, why, err := g.inspect(ctx, worktreeDir, ref, tip, baseSHA)
		switch {
		case err != nil:
			return err
		case why != "":
			return fmt.Errorf("%s already exists and %s; sluice will not reuse or delete it, so remove it (git worktree remove, git branch -D) or choose another task id: %w",
				ref, why, orchestrator.ErrInvalidTask)
		case present:
			return nil
		}
	}

	if _, err := runGit(ctx, g.repoRoot, "worktree", "add", worktreeDir, branch); err != nil {
		return errors.Join(err, g.unprovision(ctx, worktreeDir, newDir, newBranch, ref, baseSHA))
	}
	return nil
}

// inspect decides what may be done with an existing branch. A non-empty why
// says how the branch or worktreeDir differs from what [Git.Provision] leaves,
// and that neither may be reused or deleted. Otherwise present reports an
// untouched checkout already at worktreeDir, and false means the branch has no
// checkout and worktreeDir is free.
func (g *Git) inspect(ctx context.Context, worktreeDir, ref, tip, baseSHA string) (present bool, why string, err error) {
	if tip != baseSHA {
		return false, "is at " + tip + ", not the base commit " + baseSHA, nil
	}

	list, err := runGitRaw(ctx, g.repoRoot, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, "", err
	}
	var atDir, holder *linkedWorktree
	for _, wt := range parseWorktrees(list) {
		if samePath(wt.path, worktreeDir) {
			atDir = &wt
		}
		if wt.branch == ref {
			holder = &wt
		}
	}

	_, statErr := os.Lstat(worktreeDir)
	switch {
	case atDir == nil && holder == nil && errors.Is(statErr, fs.ErrNotExist):
		return false, "", nil
	case holder != nil && (atDir == nil || atDir.path != holder.path):
		return false, "is checked out at " + holder.path + ", not " + worktreeDir, nil
	case atDir != nil && holder == nil:
		return false, "is not checked out, and the checkout at " + worktreeDir + " is on another branch", nil
	case atDir == nil:
		return false, "is not checked out, and " + worktreeDir + " exists but is not a checkout of this repository", nil
	case atDir.locked || atDir.prunable:
		return false, "its checkout at " + worktreeDir + " is locked or broken", nil
	}

	status, err := runGitRaw(ctx, worktreeDir, "status", "--porcelain=v1", "-z", "-uall", "--ignored")
	if err != nil {
		return false, "", err
	}
	if status != "" {
		return false, "its checkout at " + worktreeDir + " has modified, untracked or ignored files", nil
	}
	return true, "", nil
}

// lockProvision takes the repository-wide provisioning lock. The kernel
// releases it if the process dies.
func (g *Git) lockProvision(ctx context.Context) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(g.commonDir, "sluice", "provision.lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: fixed name under the git common dir
	if err != nil {
		return nil, err
	}
	unlock = func() {
		if err := f.Close(); err != nil {
			slog.Warn("release provisioning lock", "err", err)
		}
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // G115: file descriptors fit in int
		switch {
		case err == nil:
			return unlock, nil
		case !errors.Is(err, syscall.EWOULDBLOCK):
			unlock()
			return nil, err
		}
		select {
		case <-ctx.Done():
			unlock()
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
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

// Tip reports what worktreeDir holds compared with commit since. It satisfies
// [orchestrator.Workspace].
func (g *Git) Tip(ctx context.Context, worktreeDir, branch, since string) (orchestrator.BranchTip, error) {
	var tip orchestrator.BranchTip
	sha, err := runGit(ctx, worktreeDir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return tip, err
	}
	ref, err := runGit(ctx, worktreeDir, "rev-parse", "--symbolic-full-name", "HEAD")
	if err != nil {
		return tip, err
	}
	tip.SHA, tip.OnBranch = sha, ref == "refs/heads/"+branch
	if sha == since {
		return tip, nil
	}

	commit, err := runGitRaw(ctx, worktreeDir, "log", "-1", "--format=%P%x00%B", sha, "--")
	if err != nil {
		return tip, err
	}
	parents, message, _ := strings.Cut(commit, "\x00")
	tip.Parents, tip.Message = strings.Fields(parents), message

	changed, err := runGitRaw(ctx, worktreeDir, "diff", "--name-only", "-z", "--no-renames", since, sha, "--")
	if err != nil {
		return tip, err
	}
	for p := range strings.SplitSeq(changed, "\x00") {
		if p != "" {
			tip.Changed = append(tip.Changed, p)
		}
	}

	status, err := runGitRaw(ctx, worktreeDir, "status", "--porcelain=v1", "-z", "-uall", "--ignored")
	if err != nil {
		return tip, err
	}
	tip.Clean = status == ""
	return tip, nil
}

// CheckLeftover reports whether it is safe to finish removing a run whose
// checkout may already be gone, as after a land or drop that stopped before it
// was saved. With the checkout present it allows anything. Without it, branch
// must still be at headSHA, or be absent when needBranch is false.
func (g *Git) CheckLeftover(ctx context.Context, worktreeDir, branch, headSHA string, needBranch bool) error {
	if _, err := os.Lstat(worktreeDir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tip, err := g.branchTip(ctx, branch)
	switch {
	case err != nil:
		return err
	case tip == "" && needBranch:
		return fmt.Errorf("checkout %s and branch %s are both gone, so there is nothing to land; use drop", worktreeDir, branch)
	case tip != "" && tip != headSHA:
		return fmt.Errorf("checkout %s is gone and branch %s is at %s, not the run's %s; sluice will not delete or hand over commits it cannot account for", worktreeDir, branch, tip, headSHA)
	}
	return nil
}

// Remove deletes worktreeDir via git worktree remove, and deletes branch when
// deleteBranch is true. Either one already being gone is not an error.
func (g *Git) Remove(ctx context.Context, worktreeDir string, deleteBranch bool, branch string) error {
	registered, err := g.registered(ctx, worktreeDir)
	if err != nil {
		return err
	}
	// git reports the failure for a directory it does not know.
	if _, err := os.Lstat(worktreeDir); registered || !errors.Is(err, fs.ErrNotExist) {
		if _, err := runGit(ctx, g.repoRoot, "worktree", "remove", "--force", worktreeDir); err != nil {
			return err
		}
	}
	if !deleteBranch || branch == "" {
		return nil
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	tip, err := g.branchTip(ctx, branch)
	if err != nil || tip == "" {
		return err
	}
	_, err = runGit(ctx, g.repoRoot, "branch", "-D", branch)
	return err
}

// Leftover is a branch or checkout that [Git.RemoveUnrecorded] found and left
// in place.
type Leftover struct {
	// Why says how what was found differs from what [Git.Provision] leaves.
	Why string
	// Commands are shell command lines, each runnable from any directory, that
	// delete it by hand along with whatever it holds. A main checkout holding
	// the branch is detached from it rather than deleted.
	Commands []string
}

// RemoveUnrecorded removes what [Git.Provision] may have made for id when the
// run's record never saved it, as when sluice stopped during setup: branch
// sluice/<id> and the checkout at the path Provision uses for id. The base
// commit it checks against is baseBranch's current one, as Provision would use:
// a record that names no checkout names no base commit either, since the run
// saves the three together. So when baseBranch has moved on since the setup
// that stopped, even an untouched branch and checkout are left and reported.
//
// It removes them only in a state Provision adopts: the branch at that commit,
// with no checkout and nothing at the path, or checked out at the path,
// unlocked, with no modified, untracked or ignored file. Anything else (a
// branch with other commits, a dirty, locked or broken checkout, a checkout on
// another branch, a path that is not a checkout of this repository, a base
// branch that no longer resolves) is left untouched and described by the
// returned [Leftover]. A nil Leftover means nothing for id remains. It never
// looks at another id's branch or checkout. Like Provision, it waits for any
// other provisioning in the repository, until ctx ends. It fails with
// [orchestrator.ErrInvalidTask] for an id Provision refuses.
func (g *Git) RemoveUnrecorded(ctx context.Context, id, baseBranch string) (*Leftover, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	worktreeDir, err := g.worktreeDirFor(id)
	if err != nil {
		return nil, err
	}
	branch := "sluice/" + id
	ref := "refs/heads/" + branch
	unlock, err := g.lockProvision(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()

	tip, err := g.branchTip(ctx, branch)
	if err != nil {
		return nil, err
	}
	if tip == "" {
		occupied, err := g.occupied(ctx, worktreeDir)
		if err != nil || !occupied {
			return nil, err
		}
		return g.leftover(ctx, worktreeDir, "", worktreeDir+" exists but branch "+branch+" does not")
	}

	var baseSHA string
	unusable := strings.TrimSpace(baseBranch) == "" || strings.HasPrefix(baseBranch, "-")
	if !unusable {
		baseSHA, err = runGit(ctx, g.repoRoot, "rev-parse", "--verify", "--quiet", baseBranch+"^{commit}")
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if unusable || err != nil {
		return g.leftover(ctx, worktreeDir, branch, fmt.Sprintf("branch %s exists and base branch %q does not resolve to a commit, so whether it holds work is unknown", branch, baseBranch))
	}
	present, why, err := g.inspect(ctx, worktreeDir, ref, tip, baseSHA)
	switch {
	case err != nil:
		return nil, err
	case why != "":
		return g.leftover(ctx, worktreeDir, branch, "branch "+branch+" exists and "+why)
	}

	// Without --force, git itself refuses a checkout that changed since
	// inspect, and update-ref a branch that moved.
	if present {
		if _, err := runGit(ctx, g.repoRoot, "worktree", "remove", worktreeDir); err != nil {
			return nil, err
		}
	}
	if _, err := runGit(ctx, g.repoRoot, "update-ref", "-d", ref, baseSHA); err != nil {
		return nil, err
	}
	return nil, nil
}

// leftover describes what is at worktreeDir and, when branch is not empty,
// that branch, with the commands that delete them. git refuses to delete a
// branch while any checkout holds it, so the commands first free it from a
// checkout elsewhere too.
func (g *Git) leftover(ctx context.Context, worktreeDir, branch, why string) (*Leftover, error) {
	list, err := runGitRaw(ctx, g.repoRoot, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	worktrees := parseWorktrees(list)
	gitCmd := "git -C " + shellQuote(g.repoRoot) + " "
	// A second --force removes a locked checkout too.
	removeCmd := func(dir string) string { return gitCmd + "worktree remove --force --force " + shellQuote(dir) }
	left := &Leftover{Why: why}

	registered := slices.ContainsFunc(worktrees, func(wt linkedWorktree) bool { return samePath(wt.path, worktreeDir) })
	if _, statErr := os.Lstat(worktreeDir); registered {
		left.Commands = append(left.Commands, removeCmd(worktreeDir))
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		left.Commands = append(left.Commands, "rm -rf "+shellQuote(worktreeDir))
	}
	if branch == "" {
		return left, nil
	}
	for i, wt := range worktrees {
		switch {
		case wt.branch != "refs/heads/"+branch || samePath(wt.path, worktreeDir):
		case i == 0:
			// git lists the main checkout first, and cannot remove it.
			left.Commands = append(left.Commands, "git -C "+shellQuote(wt.path)+" switch --detach")
		default:
			left.Commands = append(left.Commands, removeCmd(wt.path))
		}
	}
	left.Commands = append(left.Commands, gitCmd+"branch -D "+shellQuote(branch))
	return left, nil
}

// shellQuote returns s as one POSIX shell word.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+=:@,") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// occupied reports whether anything is at worktreeDir or git still lists a
// checkout there.
func (g *Git) occupied(ctx context.Context, worktreeDir string) (bool, error) {
	if _, err := os.Lstat(worktreeDir); !errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return g.registered(ctx, worktreeDir)
}

func (g *Git) registered(ctx context.Context, worktreeDir string) (bool, error) {
	list, err := runGitRaw(ctx, g.repoRoot, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(parseWorktrees(list), func(wt linkedWorktree) bool {
		return samePath(wt.path, worktreeDir)
	}), nil
}

// branchTip returns the commit branch points at, or "" when there is no such
// branch.
func (g *Git) branchTip(ctx context.Context, branch string) (string, error) {
	return runGit(ctx, g.repoRoot, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
}

// unprovision undoes a failed checkout. A git killed partway through leaves a
// locked, partial worktree, which takes --force twice to remove.
func (g *Git) unprovision(ctx context.Context, worktreeDir string, newDir, newBranch bool, ref, baseSHA string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	var removeErr, branchErr error
	if _, err := os.Lstat(worktreeDir); newDir && err == nil {
		_, removeErr = runGit(ctx, g.repoRoot, "worktree", "remove", "--force", "--force", worktreeDir)
	}
	if newBranch {
		_, branchErr = runGit(ctx, g.repoRoot, "update-ref", "-d", ref, baseSHA)
	}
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
	// Command-line config outranks the repository's, so no hook or fsmonitor
	// command it names can run: core.hooksPath empties the hooks directory and
	// hook.<event>.enabled turns off the hooks defined in config.
	fullArgs := make([]string, 0, 6+2*len(hookEvents)+len(args))
	fullArgs = append(fullArgs, "-c", "core.hooksPath="+os.DevNull, "-c", "core.fsmonitor=false")
	for _, event := range hookEvents {
		fullArgs = append(fullArgs, "-c", "hook."+event+".enabled=false")
	}
	fullArgs = append(fullArgs, "-C", dir)
	fullArgs = append(fullArgs, args...)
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

// linkedWorktree is one record of `git worktree list`.
type linkedWorktree struct {
	path, branch     string
	locked, prunable bool
}

// parseWorktrees reads `git worktree list --porcelain -z`, where each
// attribute ends in NUL and an empty one ends a record.
func parseWorktrees(raw string) []linkedWorktree {
	var out []linkedWorktree
	var wt linkedWorktree
	for attr := range strings.SplitSeq(raw, "\x00") {
		key, val, _ := strings.Cut(attr, " ")
		switch key {
		case "worktree":
			wt.path = val
		case "branch":
			wt.branch = val
		case "locked":
			wt.locked = true
		case "prunable":
			wt.prunable = true
		case "":
			if wt.path != "" {
				out = append(out, wt)
			}
			wt = linkedWorktree{}
		}
	}
	return out
}

// samePath reports whether a and b name one existing file, or are equal.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ai, aErr := os.Stat(a)
	bi, bErr := os.Stat(b)
	return aErr == nil && bErr == nil && os.SameFile(ai, bi)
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
