# Shared helpers for testdata/smoke/setup.sh and creds-check.sh. Sourced, not
# run. Every helper builds files and repositories only; none starts sluice or a
# vendor CLI.

# Binaries and pinned models. Bare names are looked up on PATH by sluice; a
# path must be absolute.
: "${SMOKE_SLUICE:=sluice}"
: "${SMOKE_CODEX:=codex}"
: "${SMOKE_CLAUDE:=claude}"
: "${SMOKE_CODEX_MODEL:=gpt-6-luna}"
: "${SMOKE_CLAUDE_MODEL:=claude-sonnet-5-5}"
: "${SMOKE_BAD_MODEL:=gpt-0-nope}"
# Seconds the ctrlc round's gate check holds once the tests pass.
: "${SMOKE_HOLD_SEC:=60}"

smoke_marker=".sluice-smoke"

smoke_die() {
	printf '%s\n' "$*" >&2
	exit 2
}

# smoke_check_bin NAME VALUE refuses a relative path: sluice would resolve it
# against whatever directory the operator later runs it from.
smoke_check_bin() {
	case "$2" in
	/*) ;;
	*/*) smoke_die "$1=$2: give a bare name for a PATH lookup or an absolute path" ;;
	esac
}

smoke_check_bins() {
	smoke_check_bin SMOKE_SLUICE "$SMOKE_SLUICE"
	smoke_check_bin SMOKE_CODEX "$SMOKE_CODEX"
	smoke_check_bin SMOKE_CLAUDE "$SMOKE_CLAUDE"
	case "$SMOKE_HOLD_SEC" in
	'' | *[!0-9]*) smoke_die "SMOKE_HOLD_SEC=$SMOKE_HOLD_SEC: want a whole number of seconds" ;;
	esac
}

# smoke_q VALUE prints VALUE as a TOML basic string.
smoke_q() {
	printf '"%s"' "$(printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g')"
}

# smoke_root [DIR] prints the absolute smoke directory, creating it.
smoke_root() {
	tmp="${TMPDIR:-/tmp}"
	dir="${1:-${tmp%/}/sluice-smoke}"
	mkdir -p "$dir" || smoke_die "cannot create $dir"
	(CDPATH='' cd -- "$dir" && pwd -P)
}

# smoke_reset DIR deletes every round in DIR; smoke_claim guards it.
# The linked worktrees sluice registered for each round's repository live
# outside DIR, so they are removed first.
smoke_reset() {
	smoke_claim "$1"
	for round in "$1"/*/; do
		smoke_reset_round "${round%/}"
	done
}

# smoke_claim DIR marks DIR as a smoke directory, refusing a non-empty DIR an
# earlier setup did not mark.
smoke_claim() {
	if [ -n "$(ls -A "$1")" ] && [ ! -f "$1/$smoke_marker" ]; then
		smoke_die "$1 is not empty and was not made by testdata/smoke/setup.sh; pass another directory"
	fi
	: >"$1/$smoke_marker"
}

# smoke_reset_round ROUND deletes one round directory after removing its
# repository's linked worktrees.
smoke_reset_round() {
	smoke_remove_worktrees "$1/repo"
	rm -rf "$1"
}

# smoke_remove_worktrees REPO removes every linked worktree of REPO, and does
# nothing to a REPO that is not the top level of a git repository.
smoke_remove_worktrees() {
	[ -d "$1" ] || return 0
	# git resolves a directory that is not a repository's top level (a plain
	# directory, or one whose .git an interrupted setup left invalid) to the
	# nearest enclosing repository, whose worktrees are not ours to remove.
	smoke_top="$(git -C "$1" rev-parse --show-toplevel 2>/dev/null)" || smoke_top=""
	smoke_dir="$(CDPATH='' cd -- "$1" && pwd -P)"
	if [ -z "$smoke_top" ] || [ "$(CDPATH='' cd -- "$smoke_top" && pwd -P)" != "$smoke_dir" ]; then
		printf 'warning: %s is not a git repository of its own; leaving any worktrees alone\n' "$1" >&2
		return 0
	fi
	git -C "$1" worktree list --porcelain | sed -n 's/^worktree //p' | sed 1d |
		while IFS= read -r wt; do
			if git -C "$1" worktree remove --force --force "$wt"; then
				rmdir "$(dirname "$wt")" 2>/dev/null || true # once its last run is gone
			else
				printf 'warning: could not remove worktree %s\n' "$wt" >&2
			fi
		done
	git -C "$1" worktree prune
}

# smoke_git REPO ARGS... runs git with a throwaway identity and no hooks, so a
# build needs no global git configuration and none of it leaks in.
smoke_git() {
	smoke_git_dir="$1"
	shift
	git -C "$smoke_git_dir" -c user.name=sluice-smoke -c user.email=smoke@localhost \
		-c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"
}

# smoke_calc_repo REPO creates the toy module whose Add subtracts, so
# TestAdd fails on the committed base.
smoke_calc_repo() {
	repo="$1"
	mkdir -p "$repo"
	git -C "$repo" init -q -b main
	cat >"$repo/go.mod" <<'EOF'
module example.com/calc

go 1.26
EOF
	cat >"$repo/AGENTS.md" <<'EOF'
# calc

- stdlib only.
- `go test ./...` must pass.
EOF
	cat >"$repo/calc.go" <<'EOF'
// Package calc does arithmetic.
package calc

// Add returns the sum of a and b.
func Add(a, b int) int {
	return a - b
}
EOF
	cat >"$repo/calc_test.go" <<'EOF'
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
	smoke_git "$repo" add -A
	smoke_git "$repo" commit -q -m "calc: Add subtracts"
}

# smoke_pins FILE WRITER REVIEWER [REVIEWER_MODEL] appends [writer] and
# [reviewer] tables to FILE; WRITER and REVIEWER are codex or claude.
smoke_pins() {
	file="$1"
	for role in writer reviewer; do
		if [ "$role" = writer ]; then vendor="$2"; else vendor="$3"; fi
		case "$vendor" in
		codex) model="$SMOKE_CODEX_MODEL" bin="$SMOKE_CODEX" ;;
		claude) model="$SMOKE_CLAUDE_MODEL" bin="$SMOKE_CLAUDE" ;;
		esac
		if [ "$role" = reviewer ] && [ -n "${4:-}" ]; then model="$4"; fi
		cat >>"$file" <<EOF

[$role]
vendor = "$vendor"
model  = $(smoke_q "$model")
binary = $(smoke_q "$bin")
EOF
	done
}

# smoke_creds_round ROUND builds the login check: a red base, a task that does
# not allow one, and one config per pairing so each vendor is checked first
# once (a failing writer check stops before the reviewer's).
smoke_creds_round() {
	round="$1"
	mkdir -p "$round"
	smoke_calc_repo "$round/repo"
	for writer in codex claude; do
		reviewer=codex
		[ "$writer" = claude ] || reviewer=claude
		cat >"$round/sluice-$writer-writes.toml" <<'EOF'
base_branch  = "main"
verify       = [["go", "test", "./..."]]
max_attempts = 1
EOF
		smoke_pins "$round/sluice-$writer-writes.toml" "$writer" "$reviewer"
		cat >"$round/task-$writer-writes.toml" <<EOF
id            = "creds-$writer-writes"
goal          = "Never runs: the base is red and this task does not allow that, so sluice stops at the baseline."
allowed_paths = ["calc.go"]
EOF
	done
}
