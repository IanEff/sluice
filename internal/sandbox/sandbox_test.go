package sandbox_test

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/sandbox"
)

func canonDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// requireSandbox returns the host's kernel sandbox, skipping the test when
// none can start. With SLUICE_REQUIRE_SANDBOX=1, as the CI lanes set it, a
// missing sandbox fails the test instead, so a lane cannot go green on skips.
func requireSandbox(t *testing.T) *sandbox.Sandbox {
	t.Helper()
	sb := sandbox.Detect()
	if sb.Available() {
		return sb
	}
	if os.Getenv("SLUICE_REQUIRE_SANDBOX") == "1" {
		t.Fatal("SLUICE_REQUIRE_SANDBOX=1 but no kernel sandbox can start on this host")
	}
	t.Skip("host kernel sandbox unavailable in this process")
	return nil
}

func TestBuildSeatbeltProfile_Success(t *testing.T) {
	t.Parallel()

	wt := canonDir(t)
	scratch := canonDir(t)
	home := canonDir(t)

	devs := "(deny file-write*)\n(allow file-write*\n" +
		"  (literal \"/dev/null\")\n  (literal \"/dev/zero\")\n  (literal \"/dev/tty\")\n" +
		"  (literal \"/dev/stdout\")\n  (literal \"/dev/stderr\")\n  (literal \"/dev/dtracehelper\")\n"
	always := "(deny file-read* file-write* (regex #\"^/Users/[^/]+/Library/Keychains(/|$)\"))\n" +
		"(deny mach-lookup\n" +
		"  (global-name \"com.apple.securityd.xpc\")\n" +
		"  (global-name \"com.apple.security.agent\"))\n" +
		"(deny signal (target others))\n" +
		"(allow signal (target same-sandbox))\n"
	sockets := func(writable ...string) string {
		s := "(deny network-outbound (remote unix-socket))\n" +
			"(allow network-outbound\n" +
			"  (remote unix-socket (path-literal \"/private/var/run/mDNSResponder\"))\n"
		for _, w := range writable {
			s += fmt.Sprintf("  (remote unix-socket (subpath %q))\n", w)
		}
		return s + ")\n"
	}
	sorted := func(a, b string) []string {
		if a < b {
			return []string{a, b}
		}
		return []string{b, a}
	}
	pair := sorted(wt, scratch)

	cases := map[string]struct {
		policy sandbox.Policy
		want   string
	}{
		"BuildSeatbeltProfile when policy only writes scratch with network renders write, keychain, signal, and socket rules": {
			policy: sandbox.Policy{WritablePaths: []string{scratch}, Network: true},
			want: "(version 1)\n(allow default)\n" + devs +
				fmt.Sprintf("  (subpath %q)\n)\n", scratch) +
				always + sockets(scratch),
		},
		"BuildSeatbeltProfile when policy has carve-outs, hidden paths, and no network renders every rule in precedence order": {
			policy: sandbox.Policy{
				WritablePaths: []string{scratch, wt},
				ReadOnlyPaths: []string{filepath.Join(wt, ".git")},
				HiddenPaths:   []string{filepath.Join(home, ".ssh")},
			},
			want: "(version 1)\n(allow default)\n" + devs +
				fmt.Sprintf("  (subpath %q)\n  (subpath %q)\n)\n", pair[0], pair[1]) +
				fmt.Sprintf("(deny file-write*\n  (literal %q)\n  (subpath %q)\n)\n", filepath.Join(wt, ".git"), filepath.Join(wt, ".git")) +
				fmt.Sprintf("(deny file-read* file-write*\n  (literal %q)\n  (subpath %q)\n)\n", filepath.Join(home, ".ssh"), filepath.Join(home, ".ssh")) +
				always +
				"(deny network-outbound (remote ip))\n(allow network-outbound (remote ip \"localhost:*\"))\n" +
				sockets(pair...),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := sandbox.BuildSeatbeltProfile(tc.policy)
			if err != nil {
				t.Fatalf("BuildSeatbeltProfile() unexpected err: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("BuildSeatbeltProfile() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildSeatbeltProfile_ResolvesSymlinkedAncestorOfMissingPath(t *testing.T) {
	t.Parallel()

	target := canonDir(t)
	link := filepath.Join(canonDir(t), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	got, err := sandbox.BuildSeatbeltProfile(sandbox.Policy{
		ReadOnlyPaths: []string{filepath.Join(link, "missing", "child")},
	})
	if err != nil {
		t.Fatalf("BuildSeatbeltProfile() unexpected err: %v", err)
	}
	want := fmt.Sprintf("(subpath %q)", filepath.Join(target, "missing", "child"))
	if !strings.Contains(got, want) {
		t.Errorf("BuildSeatbeltProfile() missing resolved carve-out %s in:\n%s", want, got)
	}
}

func TestBuildSeatbeltProfile_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]sandbox.Policy{
		"BuildSeatbeltProfile when writable path is relative fails with ErrInvalidPolicy":  {WritablePaths: []string{"relative/dir"}},
		"BuildSeatbeltProfile when hidden path is blank fails with ErrInvalidPolicy":       {HiddenPaths: []string{"  "}},
		"BuildSeatbeltProfile when carve-out contains a quote fails with ErrInvalidPolicy": {ReadOnlyPaths: []string{"/tmp/x\"y"}},
		"BuildSeatbeltProfile when path contains a newline fails with ErrInvalidPolicy":    {WritablePaths: []string{"/tmp/x\ny"}},
	}
	for name, policy := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := sandbox.BuildSeatbeltProfile(policy); !errors.Is(err, sandbox.ErrInvalidPolicy) {
				t.Errorf("BuildSeatbeltProfile() err = %v, want ErrInvalidPolicy", err)
			}
		})
	}
}

func TestBuildBwrapArgs_Success(t *testing.T) {
	t.Parallel()

	wt := canonDir(t)
	scratch := canonDir(t)
	home := canonDir(t)
	gitDir := filepath.Join(wt, ".git")
	if err := os.Mkdir(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sshDir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	netrc := filepath.Join(home, ".netrc")
	if err := os.WriteFile(netrc, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--unshare-pid", "--unshare-ipc", "--die-with-parent"}

	cases := map[string]struct {
		policy sandbox.Policy
		want   []string
	}{
		"BuildBwrapArgs when policy is writer with carve-outs and hidden paths binds, re-binds, and masks only existing paths": {
			policy: sandbox.Policy{
				WritablePaths: []string{wt},
				ReadOnlyPaths: []string{gitDir, filepath.Join(wt, ".github")},
				HiddenPaths:   []string{sshDir, netrc, filepath.Join(home, ".aws")},
				Network:       true,
			},
			want: append(append([]string{}, base...),
				"--bind", wt, wt,
				"--ro-bind", gitDir, gitDir,
				"--ro-bind", "/dev/null", netrc,
				"--tmpfs", sshDir,
				"--", "/bin/agent", "-p"),
		},
		"BuildBwrapArgs when policy denies network unshares the network namespace": {
			policy: sandbox.Policy{WritablePaths: []string{scratch}},
			want: append(append([]string{}, base...),
				"--unshare-net",
				"--bind", scratch, scratch,
				"--", "/bin/agent", "-p"),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := sandbox.BuildBwrapArgs(tc.policy, "/bin/agent", []string{"-p"})
			if err != nil {
				t.Fatalf("BuildBwrapArgs() unexpected err: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("BuildBwrapArgs() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildBwrapArgs_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		policy sandbox.Policy
		bin    string
	}{
		"BuildBwrapArgs when target binary is blank fails with ErrInvalidPolicy": {bin: " "},
		"BuildBwrapArgs when writable path is relative fails with ErrInvalidPolicy": {
			policy: sandbox.Policy{WritablePaths: []string{"rel"}},
			bin:    "/bin/agent",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := sandbox.BuildBwrapArgs(tc.policy, tc.bin, nil); !errors.Is(err, sandbox.ErrInvalidPolicy) {
				t.Errorf("BuildBwrapArgs() err = %v, want ErrInvalidPolicy", err)
			}
		})
	}
}

func TestSandboxWrap_Success(t *testing.T) {
	t.Parallel()

	t.Run("Wrap when backend is Seatbelt writes a profile file that cleanup removes", func(t *testing.T) {
		t.Parallel()
		sb := sandbox.New(sandbox.BackendSeatbelt, "/usr/bin/sandbox-exec")
		bin, args, cleanup, err := sb.Wrap(sandbox.Policy{WritablePaths: []string{canonDir(t)}}, "/bin/agent", []string{"-p"})
		if err != nil {
			t.Fatalf("Wrap() unexpected err: %v", err)
		}
		if bin != "/usr/bin/sandbox-exec" {
			t.Errorf("Wrap() bin = %q, want /usr/bin/sandbox-exec", bin)
		}
		if len(args) != 5 || args[0] != "-f" {
			t.Fatalf("Wrap() args = %q, want [-f <profile> -- /bin/agent -p]", args)
		}
		if diff := cmp.Diff([]string{"--", "/bin/agent", "-p"}, args[2:]); diff != "" {
			t.Errorf("Wrap() trailing args mismatch (-want +got):\n%s", diff)
		}
		if _, err := os.Stat(args[1]); err != nil {
			t.Fatalf("profile file missing before cleanup: %v", err)
		}
		if err := cleanup(); err != nil {
			t.Fatalf("cleanup() unexpected err: %v", err)
		}
		if _, err := os.Stat(args[1]); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("profile file still present after cleanup: err=%v", err)
		}
	})

	t.Run("Wrap when backend is bwrap prefixes bubblewrap arguments", func(t *testing.T) {
		t.Parallel()
		scratch := canonDir(t)
		sb := sandbox.New(sandbox.BackendBwrap, "/usr/bin/bwrap")
		bin, args, cleanup, err := sb.Wrap(sandbox.Policy{WritablePaths: []string{scratch}, Network: true}, "/bin/agent", nil)
		if err != nil {
			t.Fatalf("Wrap() unexpected err: %v", err)
		}
		if err := cleanup(); err != nil {
			t.Errorf("cleanup() unexpected err: %v", err)
		}
		want, err := sandbox.BuildBwrapArgs(sandbox.Policy{WritablePaths: []string{scratch}, Network: true}, "/bin/agent", nil)
		if err != nil {
			t.Fatal(err)
		}
		if bin != "/usr/bin/bwrap" {
			t.Errorf("Wrap() bin = %q, want /usr/bin/bwrap", bin)
		}
		if diff := cmp.Diff(want, args); diff != "" {
			t.Errorf("Wrap() args mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestSandboxWrap_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		sb      *sandbox.Sandbox
		bin     string
		wantErr error
	}{
		"Wrap when sandbox has no backend fails with ErrUnavailable instead of running unconfined": {
			sb: sandbox.New(sandbox.BackendNone, ""), bin: "/bin/agent", wantErr: sandbox.ErrUnavailable,
		},
		"Wrap when sandbox is nil fails with ErrUnavailable": {
			sb: nil, bin: "/bin/agent", wantErr: sandbox.ErrUnavailable,
		},
		"Wrap when target binary is blank fails with ErrInvalidPolicy": {
			sb: sandbox.New(sandbox.BackendSeatbelt, "/usr/bin/sandbox-exec"), bin: "", wantErr: sandbox.ErrInvalidPolicy,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, _, _, err := tc.sb.Wrap(sandbox.Policy{}, tc.bin, nil); !errors.Is(err, tc.wantErr) {
				t.Errorf("Wrap() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestDefaultHiddenPaths_CoversVendorAndDeveloperCredentials(t *testing.T) {
	t.Parallel()

	got := sandbox.DefaultHiddenPaths("/home/dev")
	for _, rel := range []string{".ssh", ".aws", ".config/gh", ".claude", ".claude.json", ".codex", ".gemini", "Library/Keychains"} {
		want := filepath.Join("/home/dev", filepath.FromSlash(rel))
		found := false
		for _, p := range got {
			if p == want {
				found = true
			}
		}
		if !found {
			t.Errorf("DefaultHiddenPaths() missing %q", want)
		}
	}
}

// TestDetect_KernelEnforcement runs real commands under the host sandbox. It
// skips when no kernel sandbox can start, for example when the test process
// itself runs inside a Seatbelt sandbox.
func TestDetect_KernelEnforcement(t *testing.T) {
	t.Parallel()

	sb := requireSandbox(t)

	wt := canonDir(t)
	scratch := canonDir(t)
	home := canonDir(t)
	outside := canonDir(t)
	for _, dir := range []string{filepath.Join(wt, ".git"), filepath.Join(home, ".ssh")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "app.go"), []byte("package app\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	writer := sandbox.Policy{
		WritablePaths: []string{scratch, wt},
		ReadOnlyPaths: []string{filepath.Join(wt, ".git"), filepath.Join(wt, ".github")},
		HiddenPaths:   []string{filepath.Join(home, ".ssh")},
	}

	run := func(t *testing.T, p sandbox.Policy, script string) error {
		t.Helper()
		bin, args, cleanup, err := sb.Wrap(p, "/bin/sh", []string{"-c", script})
		if err != nil {
			t.Fatalf("Wrap() err: %v", err)
		}
		defer func() {
			if err := cleanup(); err != nil {
				t.Errorf("cleanup() err: %v", err)
			}
		}()
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Dir = wt
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}

	allowed := map[string]string{
		"Wrap when writer policy runs allows editing the worktree":              `echo ok >> app.go`,
		"Wrap when writer policy runs allows writing scratch":                   `echo ok > "` + scratch + `/out.txt"`,
		"Wrap when writer policy runs allows reading paths that are not hidden": `cat app.go >/dev/null`,
	}
	for name, script := range allowed {
		t.Run(name, func(t *testing.T) {
			if err := run(t, writer, script); err != nil {
				t.Errorf("expected success: %v", err)
			}
		})
	}

	denied := map[string]string{
		"Wrap when writer policy runs blocks writing inside the .git carve-out":        `echo x > .git/config`,
		"Wrap when writer policy runs blocks creating a missing carve-out on Seatbelt": `mkdir .github`,
		"Wrap when writer policy runs blocks writing outside writable paths":           `echo x > "` + outside + `/escape.txt"`,
		"Wrap when writer policy runs blocks reading a hidden credential file":         `cat "` + home + `/.ssh/id_ed25519"`,
	}
	for name, script := range denied {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(name, "on Seatbelt") && sb.Backend() != sandbox.BackendSeatbelt {
				t.Skip("bubblewrap enforces only carve-outs that exist at start")
			}
			if err := run(t, writer, script); err == nil {
				t.Error("expected the kernel sandbox to deny this")
			}
		})
	}

	t.Run("Wrap when reviewer policy runs blocks editing the worktree", func(t *testing.T) {
		if err := run(t, sandbox.Policy{WritablePaths: []string{scratch}}, `echo x >> app.go`); err == nil {
			t.Error("expected the kernel sandbox to deny worktree writes")
		}
	})

	if runtime.GOOS == "darwin" {
		t.Run("Wrap when any policy runs on Seatbelt blocks the user keychain files but keeps system trust settings", func(t *testing.T) {
			realHome, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(realHome, "Library", "Keychains")); err != nil {
				t.Skip("no user keychain directory on this host")
			}
			if err := run(t, writer, `ls "`+realHome+`/Library/Keychains/." >/dev/null`); err == nil {
				t.Error("expected the user keychain directory to be unreadable")
			}
			if err := run(t, writer, `/usr/bin/security dump-trust-settings -s >/dev/null`); err != nil {
				t.Errorf("expected system trust settings (native root CAs) to stay readable: %v", err)
			}
		})

		t.Run("Wrap when any policy runs on Seatbelt blocks unix-socket connects outside writable paths", func(t *testing.T) {
			hostSock := listenUnix(t)
			connect := `/usr/bin/perl -MIO::Socket::UNIX -e 'IO::Socket::UNIX->new(Type=>SOCK_STREAM,Peer=>$ARGV[0]) or die "$!\n"' `
			if err := run(t, writer, connect+hostSock); err == nil {
				t.Error("expected connect to a host socket (Docker, ssh-agent) to be denied")
			}
			if err := run(t, sandbox.Policy{WritablePaths: []string{filepath.Dir(hostSock)}}, connect+hostSock); err != nil {
				t.Errorf("expected connect to a socket inside writable paths to succeed: %v", err)
			}
		})
	}
}

// listenUnix serves a unix socket from the test process (outside any sandbox)
// under a short temp path, since sun_path is limited to 104 bytes on macOS.
func listenUnix(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sk")
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(ln.Close(), os.RemoveAll(dir)); err != nil {
			t.Errorf("close unix listener: %v", err)
		}
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if err := conn.Close(); err != nil {
				t.Errorf("close accepted conn: %v", err)
			}
		}
	}()
	return path
}
