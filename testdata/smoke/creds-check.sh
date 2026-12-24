#!/bin/sh
# Free login check. Rebuilds the creds round under DIR, then runs sluice once
# per pairing (codex writing for claude, then claude writing for codex) against
# a base whose tests fail, with a task that does not allow that. sluice checks
# both roles' CLI, login and sandbox, then stops at the baseline, before any
# writer or reviewer turn. Each vendor is checked first in one of the runs,
# since a failed writer check stops before the reviewer's.
#
# Usage: testdata/smoke/creds-check.sh [DIR]   (default ${TMPDIR:-/tmp}/sluice-smoke)
#
# Exits 0 when both runs halt as baseline_red, 1 otherwise. Environment as for
# setup.sh: SMOKE_SLUICE, SMOKE_CODEX, SMOKE_CLAUDE, SMOKE_CODEX_MODEL,
# SMOKE_CLAUDE_MODEL.
set -eu

script_dir="$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd -P)"
. "$script_dir/lib.sh"

smoke_check_bins
root="$(smoke_root "${1:-}")"
smoke_claim "$root"
smoke_reset_round "$root/creds"
smoke_creds_round "$root/creds"
repo="$root/creds/repo"

# The baseline is the only thing standing between this script and a paid
# writer turn, so refuse to call sluice unless the base really is red.
if (cd "$repo" && go test ./... >/dev/null 2>&1); then
	echo "creds-check: the creds repository's tests pass on its base; refusing to run, since sluice would go on to a paid writer turn" >&2
	exit 2
fi

field() {
	sed -n "s/^  \"$1\": \"\(.*\)\",\$/\1/p" "$repo/.git/sluice/runs/$2/run.json" 2>/dev/null
}

failed=0
for writer in codex claude; do
	id="creds-$writer-writes"
	echo "== $writer writes, the other vendor reviews ($id)"
	"$SMOKE_SLUICE" run -repo "$repo" -config "$root/creds/sluice-$writer-writes.toml" \
		-task "$root/creds/task-$writer-writes.toml" >"$root/creds/$id.out" 2>&1 || true
	"$SMOKE_SLUICE" status "$id" -repo "$repo" 2>&1 | grep -E '^(Checked|Halted|Cause):' || true
	status="$(field status "$id")"
	category="$(field halt_category "$id")"
	case "$status/$category" in
	halted/baseline_red)
		echo "ok: both CLIs answered --version and both logins are usable in a sandboxed turn"
		;;
	halted/prerequisite)
		echo "FAILED the pre-run check; the Halted line names the role and what is missing"
		failed=1
		;;
	*)
		echo "UNEXPECTED: status '$status', category '$category'; read $root/creds/$id.out"
		failed=1
		;;
	esac
	echo
done
exit "$failed"
