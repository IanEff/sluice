#!/bin/sh
# Builds the live smoke rounds (live, ctrlc, badreview, self, creds) under one
# directory, emptying it first, and prints each round's command. It never runs
# sluice or a vendor CLI; see testdata/smoke/README.md.
#
# Usage: testdata/smoke/setup.sh [DIR]   (default ${TMPDIR:-/tmp}/sluice-smoke)
#
# Environment (defaults in parentheses):
#   SMOKE_SLUICE        sluice binary (sluice, from PATH)
#   SMOKE_CODEX         codex binary (codex, from PATH)
#   SMOKE_CLAUDE        claude binary (claude, from PATH)
#   SMOKE_CODEX_MODEL   codex pin (gpt-6-luna)
#   SMOKE_CLAUDE_MODEL  claude pin (claude-sonnet-5-5)
#   SMOKE_BAD_MODEL     the badreview round's reviewer pin (gpt-0-nope)
#   SMOKE_HOLD_SEC      how long the ctrlc round's gate check holds (60)
#   SMOKE_SELF_SOURCE   repository the self round clones (the one holding this script)
#   SMOKE_SELF_REF      commit the self round starts from (HEAD)
set -eu

script_dir="$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)"
. "$script_dir/lib.sh"
: "${SMOKE_SELF_SOURCE:=$(CDPATH='' cd -- "$script_dir/../.." && pwd -P)}"
: "${SMOKE_SELF_REF:=HEAD}"

smoke_check_bins
root="$(smoke_root "${1:-}")"
smoke_reset "$root"

# live: attempt 1 usually fixes Add and fails the changelog check it was never
# told about; the repair prompt carries that check's output into attempt 2.
mkdir -p "$root/live"
smoke_calc_repo "$root/live/repo"
cat >"$root/live/sluice.toml" <<'EOF'
base_branch  = "main"
max_attempts = 2
verify = [
  ["go", "test", "./..."],
  ["sh", "-c", "grep -q fix-add CHANGELOG.md || { echo CHANGELOG.md must mention fix-add; exit 1; }"],
]
EOF
smoke_pins "$root/live/sluice.toml" codex claude
cat >"$root/live/task.toml" <<'EOF'
id             = "fix-add"
goal           = "Add in calc.go subtracts instead of adding. Fix it so the existing test passes."
allowed_paths  = ["calc.go", "CHANGELOG.md"]
allow_red_base = true
EOF

# ctrlc: two windows to interrupt, each SMOKE_HOLD_SEC seconds. The goal tells
# the writer to run sleep in its shell before editing, so the operator can stop
# a paid writer turn; that window depends on the model doing as told. The
# second check holds only once the tests pass: the red base goes straight
# through it at the baseline, and after the writer's fix it holds in
# verifying, a window that depends on nothing but the fix.
mkdir -p "$root/ctrlc"
smoke_calc_repo "$root/ctrlc/repo"
cat >"$root/ctrlc/sluice.toml" <<EOF
base_branch  = "main"
max_attempts = 2
verify = [
  ["go", "test", "./..."],
  ["sh", "-c", "go test ./... >/dev/null 2>&1 || exit 0; echo tests pass, holding $SMOKE_HOLD_SEC seconds for the interrupt; sleep $SMOKE_HOLD_SEC"],
]
EOF
smoke_pins "$root/ctrlc/sluice.toml" codex claude
cat >"$root/ctrlc/task.toml" <<EOF
id             = "fix-add"
goal           = "Before you edit anything, run \`sleep $SMOKE_HOLD_SEC\` in your shell and wait for it to finish; this run tests interrupting a writer mid-turn. Then: Add in calc.go subtracts instead of adding. Fix it so the existing test passes."
allowed_paths  = ["calc.go"]
allow_red_base = true
EOF

# badreview: the reviewer pin names a model that does not exist. The pre-run
# check runs the reviewer CLI's --version and finds its login, but cannot test
# a model name, so the writer turn is paid for before the reviewer fails.
mkdir -p "$root/badreview"
smoke_calc_repo "$root/badreview/repo"
for name in sluice sluice-fixed; do
	cat >"$root/badreview/$name.toml" <<'EOF'
base_branch  = "main"
max_attempts = 2
verify       = [["go", "test", "./..."]]
EOF
done
smoke_pins "$root/badreview/sluice.toml" claude codex "$SMOKE_BAD_MODEL"
smoke_pins "$root/badreview/sluice-fixed.toml" claude codex
for id in fix-add fix-add-rerun; do
	file="$root/badreview/task.toml"
	[ "$id" = fix-add ] || file="$root/badreview/task-rerun.toml"
	cat >"$file" <<EOF
id             = "$id"
goal           = "Add in calc.go subtracts instead of adding. Fix it so the existing test passes."
allowed_paths  = ["calc.go"]
allow_red_base = true
EOF
done

# self: a clone of this repository, with no remote, on a local main at
# SMOKE_SELF_REF. Uncommitted changes in the source are not copied.
mkdir -p "$root/self"
self_sha="$(git -C "$SMOKE_SELF_SOURCE" rev-parse --verify "$SMOKE_SELF_REF^{commit}")"
git clone -q --no-hardlinks "$SMOKE_SELF_SOURCE" "$root/self/repo"
smoke_git "$root/self/repo" switch -q -C main "$self_sha"
git -C "$root/self/repo" remote remove origin
git -C "$root/self/repo" for-each-ref --format='%(refname:short)' refs/heads |
	while IFS= read -r branch; do
		[ "$branch" = main ] || git -C "$root/self/repo" branch -q -D "$branch"
	done
cat >"$root/self/sluice.toml" <<'EOF'
base_branch      = "main"
max_attempts     = 2
turn_timeout_sec = 900
verify           = [["go", "vet", "./..."], ["go", "test", "./..."]]
EOF
smoke_pins "$root/self/sluice.toml" codex claude
cat >"$root/self/task.toml" <<'EOF'
id            = "status-argv"
goal          = """
`sluice status <id>` prints each verify command's argv joined onto one line, in the baseline block and in every attempt's verify block (cmd/sluice/main.go), so a long `sh -c` script turns that line into a wall of text. Shorten long argv lines in that printout so each stays readable in a terminal, mark where a line was cut, and keep the full argv in run.json. Cover the change with a test in cmd/sluice."""
allowed_paths = ["cmd/sluice/**"]
EOF

smoke_creds_round "$root/creds"

s="$SMOKE_SLUICE"
cat <<EOF
Built the smoke rounds in $root
self round starts from $self_sha

Free (no vendor turn):
  $script_dir/creds-check.sh $root

Paid; run each yourself, one at a time, and watch from a second terminal:
  $s run -repo $root/live/repo -config $root/live/sluice.toml -task $root/live/task.toml
  $script_dir/watch.sh $root/live/repo fix-add

  $s run -repo $root/ctrlc/repo -config $root/ctrlc/sluice.toml -task $root/ctrlc/task.toml
  #   press Ctrl-C while watch shows the writer's sleep (or, failing that, the verify gate's), then:
  $s resume fix-add -repo $root/ctrlc/repo

  $s run -repo $root/badreview/repo -config $root/badreview/sluice.toml -task $root/badreview/task.toml
  $s run -repo $root/badreview/repo -config $root/badreview/sluice-fixed.toml -task $root/badreview/task-rerun.toml

  $s run -repo $root/self/repo -config $root/self/sluice.toml -task $root/self/task.toml

Afterwards: $s status <id> -repo <repo>
EOF
