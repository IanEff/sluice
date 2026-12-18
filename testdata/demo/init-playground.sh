#!/bin/sh
# Builds bin/sluice and initializes a scratch Go git repository wired to
# testdata/demo/fake-agent.sh for interactive CLI testing and demos.
set -eu

script_dir="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
sluice_root="$(CDPATH= cd -- "$script_dir/../.." && pwd)"
playground="${1:-/tmp/sluice-playground}"
repo_dir="$playground/repo"
tasks_dir="$playground/tasks"
bin_path="$sluice_root/bin/sluice"
fake_agent="$sluice_root/testdata/demo/fake-agent.sh"

mkdir -p "$sluice_root/bin"
(cd "$sluice_root" && go build -o "$bin_path" ./cmd/sluice)

rm -rf "$playground"
mkdir -p "$repo_dir/.github" "$tasks_dir"

git -C "$repo_dir" init -q -b main

cat > "$repo_dir/go.mod" <<'EOF'
module example.com/calc

go 1.26
EOF

cat > "$repo_dir/AGENTS.md" <<'EOF'
# Demo Repo Rules

- Keep `calc` stdlib-only and ensure `go test ./...` passes.
EOF

cat > "$repo_dir/.github/ci.yml" <<'EOF'
name: ci
EOF

cat > "$repo_dir/calc.go" <<'EOF'
package calc

// Add returns the sum of a and b.
func Add(a, b int) int {
	return 0
}
EOF

cat > "$repo_dir/calc_test.go" <<'EOF'
package calc_test

import (
	"testing"

	"example.com/calc"
)

func TestAdd(t *testing.T) {
	if got := calc.Add(2, 3); got != 5 {
		t.Fatalf("Add(2, 3) = %d, want 5", got)
	}
}
EOF

cat > "$repo_dir/sluice.toml" <<EOF
base_branch       = "main"
verify            = [["go", "test", "./..."]]
allow_unsandboxed = true
steering_files    = ["AGENTS.md", "docs/missing-notes.md"]
allow_same_vendor = true
max_attempts      = 3
max_needs_human   = 2

[writer]
vendor = "fake"
model  = "fake-writer-v1"
binary = "$fake_agent"

[reviewer]
vendor = "fake"
model  = "fake-reviewer-v1"
binary = "$fake_agent"
EOF

git -C "$repo_dir" add -A
git -C "$repo_dir" -c user.name="demo" -c user.email="demo@localhost" commit -q -m "initial broken calc"

cat > "$tasks_dir/fix-add.toml" <<'EOF'
id            = "fix-add"
goal          = "Fix calc.Add so TestAdd passes."
allowed_paths = ["calc.go"]
allow_red_base = true
EOF

cat > "$tasks_dir/rogue-ci.toml" <<'EOF'
id            = "rogue-ci"
goal          = "Attempt an unauthorized edit to .github/ci.yml."
allowed_paths = ["calc.go"]
allow_red_base = true
EOF

cat > "$tasks_dir/flaky-review.toml" <<'EOF'
id            = "flaky-review"
goal          = "Demonstrate fail-closed reviewer halt followed by sluice resume."
allowed_paths = ["calc.go"]
allow_red_base = true
EOF

cat <<EOF
Initialized sluice playground at $playground
Binary: $bin_path

Try these commands:

  # 1. Repair loop (attempt 1 fails go test, attempt 2 repairs, citation check filters 1 hallucinated line):
  $bin_path run -repo $repo_dir -task $tasks_dir/fix-add.toml
  $bin_path status fix-add -repo $repo_dir
  $bin_path land fix-add -repo $repo_dir

  # 2. FileMask veto (writer touches .github/ci.yml -> worktree wiped, exits 1):
  $bin_path run -repo $repo_dir -task $tasks_dir/rogue-ci.toml

  # 3. Fail-closed reviewer (exits 2 on non-JSON) + checkpoint resume (exits 0):
  $bin_path run -repo $repo_dir -task $tasks_dir/flaky-review.toml
  $bin_path resume flaky-review -repo $repo_dir
  $bin_path status -repo $repo_dir
EOF
