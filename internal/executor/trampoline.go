package executor

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// TrampolineArg is the hidden first argument that makes the sluice binary
// act as the trampoline. Any binary passed to [New] as the running
// executable — cmd/sluice and every test binary that uses a real [Host] —
// must call [RunTrampoline] with the remaining arguments when it sees it.
const TrampolineArg = "__sluice-trampoline"

// statusFD is the descriptor the trampoline reports on: the first entry of
// exec.Cmd.ExtraFiles.
const statusFD = 3

// Trampoline status protocol, written on statusFD:
//
//	""            the trampoline never ran: the wrapper failed during setup
//	"E<reason>"   the trampoline ran but could not resolve or enter the command
//	"R"           the trampoline called execve; success closes statusFD
//	"RE<reason>"  execve itself failed
const (
	statusReady = 'R'
	statusError = 'E'
)

// trampolineArgs renders req as the trampoline's command line.
func trampolineArgs(req Request) []string {
	return append([]string{TrampolineArg, req.Dir}, req.Argv...)
}

// RunTrampoline is the trampoline's entry point. args is everything after
// [TrampolineArg]: the working directory, then the command and its
// arguments. It runs inside the execution environment, changes into the
// working directory, resolves the command there, reports on descriptor 3
// that it is about to hand over, and replaces itself with the command. It
// returns only when it could not do so, with exit status 127 after reporting
// the reason.
func RunTrampoline(args []string) int {
	status := os.NewFile(statusFD, "sluice-trampoline-status")
	if status == nil {
		return 127
	}
	// A failed status write cannot be reported anywhere: stdout and stderr
	// belong to the command. The parent then sees no report and classifies
	// the run as a setup failure, which is still not a command result.
	fail := func(format string, a ...any) int {
		fmt.Fprintf(status, "%c"+format, append([]any{statusError}, a...)...)
		return 127
	}
	if len(args) < 2 || strings.TrimSpace(args[1]) == "" {
		return fail("trampoline: missing command")
	}
	dir, argv := args[0], args[1:]
	if err := os.Chdir(dir); err != nil {
		return fail("working directory %q: %v", dir, err)
	}
	path, err := resolveInside(dir, argv[0])
	if err != nil {
		return fail("%v", err)
	}
	syscall.CloseOnExec(statusFD)
	if _, err := status.Write([]byte{statusReady}); err != nil {
		return 127
	}
	err = syscall.Exec(path, argv, os.Environ()) //nolint:gosec // G204: argv is the verify command or vendor CLI the parent sluice process chose, run without a shell inside the execution environment
	return fail("exec %q: %v", argv[0], err)
}

// resolveInside finds name the way the command's own environment sees it:
// on PATH for a bare name, relative to dir otherwise.
func resolveInside(dir, name string) (string, error) {
	if strings.ContainsRune(name, '/') && !filepath.IsAbs(name) {
		name = filepath.Join(dir, name)
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("executable %q not found in the execution environment: %w", name, err)
	}
	return filepath.Abs(path)
}

// parseStatus interprets the trampoline's report. started is true only when
// the trampoline handed over without a later error; reason is set when the
// trampoline reported a failure.
func parseStatus(b []byte) (started bool, reason string) {
	ready := len(b) > 0 && b[0] == statusReady
	rest := b
	if ready {
		rest = b[1:]
	}
	if len(rest) > 0 && rest[0] == statusError {
		return false, string(bytes.ToValidUTF8(rest[1:], []byte("?")))
	}
	return ready && len(rest) == 0, ""
}
