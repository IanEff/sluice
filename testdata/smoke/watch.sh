#!/bin/sh
# Redraws once a second: `sluice status <run-id>`, the run's worktree (recent
# commits and git status), and the processes working on the run: sluice
# itself and what it started, such as an agent CLI and the commands it runs,
# or a verify command. The executor trampoline and sandbox-exec hand over to
# the command with execve, so the command shows under its own name. Read
# only: it never starts, resumes or stops anything. Ctrl-C quits.
#
# Usage: testdata/smoke/watch.sh <repo> <run-id>
#
# The worktree path comes from the run record's worktree_dir
# (<git-common-dir>/sluice/runs/<id>/run.json), falling back to the linked
# worktree git lists for branch sluice/<id>.
#
# Environment: SMOKE_SLUICE (sluice, from PATH).
set -eu

[ "$#" -eq 2 ] || {
	echo "usage: $0 <repo> <run-id>" >&2
	exit 2
}
repo="$1"
id="$2"
sluice="${SMOKE_SLUICE:-sluice}"
common="$(git -C "$repo" rev-parse --path-format=absolute --git-common-dir)"
record="$common/sluice/runs/$id/run.json"
lock="$common/sluice/runs/$id/run.lock"

worktree_dir() {
	wt=""
	if [ -f "$record" ]; then
		wt="$(sed -n 's/^  "worktree_dir": "\(.*\)",$/\1/p' "$record")"
	fi
	if [ -z "$wt" ]; then
		wt="$(git -C "$repo" worktree list --porcelain |
			awk -v ref="refs/heads/sluice/$id" '/^worktree /{p=substr($0,10)} $0=="branch "ref{print p}')"
	fi
	printf '%s' "$wt"
}

# processes prints every process holding the run's lock file, and their
# descendants. sluice holds it while it works on the run and every agent
# inherits it, so this also finds an agent that outlived a killed sluice.
# Without lsof it falls back to every running `sluice run` or `sluice resume`.
# The ps and awk of this pipeline hold neither, so they are never listed.
processes() {
	holders="" uselock=0
	if command -v lsof >/dev/null 2>&1; then
		uselock=1
		[ -f "$lock" ] && holders="$(lsof -t -- "$lock" 2>/dev/null | tr '\n' ' ')"
	fi
	ps -A -o pid= -o ppid= -o etime= -o args= | awk -v holders="$holders" -v uselock="$uselock" '
		{
			pid[NR] = $1; ppid[NR] = $2; etime[NR] = $3
			args = $0; sub(/^ *[0-9]+ +[0-9]+ +[^ ]+ +/, "", args); cmd[NR] = args
			n = NR
		}
		END {
			nh = split(holders, h, " ")
			for (j = 1; j <= nh; j++) keep[h[j]] = 1
			for (i = 1; i <= n && !uselock; i++) {
				split(cmd[i], argv, " ")
				base = argv[1]; sub(/.*\//, "", base)
				if (base == "sluice" && (argv[2] == "run" || argv[2] == "resume")) keep[pid[i]] = 1
			}
			do {
				grew = 0
				for (i = 1; i <= n; i++)
					if (!(pid[i] in keep) && (ppid[i] in keep)) { keep[pid[i]] = 1; grew = 1 }
			} while (grew)
			for (i = 1; i <= n; i++)
				if (pid[i] in keep) printf "%7s %11s  %s\n", pid[i], etime[i], substr(cmd[i], 1, 160)
		}'
}

frame() {
	date
	echo
	"$sluice" status "$id" -repo "$repo" 2>&1 || true
	echo
	wt="$(worktree_dir)"
	if [ -n "$wt" ] && [ -d "$wt" ]; then
		echo "== worktree $wt"
		git -C "$wt" log --oneline -5 2>&1 || true
		git -C "$wt" status --short 2>&1 || true
	else
		echo "== worktree: none yet (or removed)"
	fi
	echo
	echo "== processes (pid, elapsed, command)"
	processes
}

while :; do
	out="$(frame)"
	printf '\033[H\033[2J%s\n' "$out"
	sleep 1
done
