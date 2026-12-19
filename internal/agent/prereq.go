package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/orchestrator"
)

// versionTimeout bounds the --version call of a prerequisite check.
const versionTimeout = 10 * time.Second

// maxVersionLen cuts a version line so a chatty CLI cannot bloat the run
// record.
const maxVersionLen = 200

var _ orchestrator.PrerequisiteChecker = (*Router)(nil)

// CheckPrerequisites reports whether the agent pinned for role could start,
// without sending it a prompt. It resolves the executable on the PATH a turn
// would see, runs it with --version (unconfined, no login, 10 seconds), and,
// for a live vendor that would run confined, checks that the sandbox is
// available when requireSandbox is set and that the sandbox-usable login
// exists. The fake vendor needs only its script. It cannot tell whether the
// pinned model name is valid; only a paid turn shows that.
//
// A failure wraps [orchestrator.ErrInvalidConfig] or [ErrNoLogin], or
// [orchestrator.ErrSetupFailed] when the home directory cannot be resolved.
func (r *Router) CheckPrerequisites(ctx context.Context, _ orchestrator.TurnRole, pin orchestrator.AgentPin, requireSandbox bool) (orchestrator.PrerequisiteReport, error) {
	vendor := strings.ToLower(strings.TrimSpace(pin.Vendor))
	if _, ok := r.adapters[vendor]; !ok {
		return orchestrator.PrerequisiteReport{}, fmt.Errorf("vendor adaptor %q not registered: %w", pin.Vendor, orchestrator.ErrInvalidConfig)
	}

	defaultBin := vendor
	environ := ScrubEnv(os.Environ(), vendor)
	if vendor == "fake" {
		defaultBin = ""
	} else {
		mode, err := r.exec.Mode(requireSandbox)
		if err != nil {
			return orchestrator.PrerequisiteReport{}, fmt.Errorf("%w: %w", err, orchestrator.ErrInvalidConfig)
		}
		if mode == executor.Confined {
			home, err := os.UserHomeDir()
			if err != nil {
				return orchestrator.PrerequisiteReport{}, fmt.Errorf("resolve home: %w: %w", err, orchestrator.ErrSetupFailed)
			}
			if err := checkLogin(vendor, environ, home); err != nil {
				return orchestrator.PrerequisiteReport{}, err
			}
		}
	}

	bin, err := resolveBinary(pin.Binary, defaultBin)
	if err != nil {
		return orchestrator.PrerequisiteReport{}, err
	}
	path, err := findExecutable(bin, environ)
	if err != nil {
		return orchestrator.PrerequisiteReport{}, fmt.Errorf("%w: %w", err, orchestrator.ErrInvalidConfig)
	}
	report := orchestrator.PrerequisiteReport{Binary: path}
	if vendor == "fake" {
		return report, nil
	}

	version, err := r.version(ctx, path, environ)
	if err != nil {
		return report, fmt.Errorf("%w: %w", err, orchestrator.ErrInvalidConfig)
	}
	report.Version = version
	return report, nil
}

// version runs "path --version" and returns the first line it printed.
func (r *Router) version(ctx context.Context, path string, environ []string) (string, error) {
	stdout := executor.NewCapture(64 << 10)
	out := r.exec.Run(ctx, executor.Request{
		Mode:     executor.Unconfined,
		Argv:     []string{path, "--version"},
		Dir:      os.TempDir(),
		Env:      environ,
		Stdout:   stdout,
		Stderr:   executor.NewCapture(64 << 10),
		Deadline: time.Now().Add(versionTimeout),
	})
	if out.Phase != executor.Exited {
		return "", fmt.Errorf("%s --version did not run: %s", path, out.Reason)
	}
	if out.ExitCode != 0 {
		return "", fmt.Errorf("%s --version exited %d", path, out.ExitCode)
	}
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line[:min(len(line), maxVersionLen)], nil
		}
	}
	return "", nil
}

// findExecutable resolves bin the way a turn would: a path is checked as
// given, a bare name is searched on the PATH in environ.
func findExecutable(bin string, environ []string) (string, error) {
	if strings.ContainsRune(bin, filepath.Separator) {
		return checkExecutable(bin)
	}
	for dir := range strings.SplitSeq(envMap(environ)["PATH"], string(os.PathListSeparator)) {
		if dir == "" {
			continue
		}
		if path, err := checkExecutable(filepath.Join(dir, bin)); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("executable %q not found on PATH", bin)
}

func checkExecutable(path string) (string, error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("executable %q does not exist", path)
	case err != nil:
		return "", fmt.Errorf("executable %q: %w", path, err)
	case info.IsDir() || info.Mode().Perm()&0o111 == 0:
		return "", fmt.Errorf("%q is not an executable file", path)
	}
	return path, nil
}
