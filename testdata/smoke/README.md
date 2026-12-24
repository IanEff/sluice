# Live smoke test

Five throwaway rounds against real `codex` and `claude` CLIs, kept as scripts so the next live run starts from the same repositories and configs as the last one. Four rounds cost money. The scripts here build them, check logins for free, and watch a run; they never start a writer or reviewer turn. Every paid command below is one you type.

| File | What it does | Starts a vendor turn |
|---|---|---|
| `setup.sh [DIR]` | Empties `DIR` (default `${TMPDIR:-/tmp}/sluice-smoke`), builds every round in it, prints each round's command | never |
| `creds-check.sh [DIR]` | Rebuilds the `creds` round and runs `sluice` against a red base, which stops before any turn | never |
| `watch.sh <repo> <run-id>` | Redraws `sluice status`, the run's worktree and the processes holding the run's lock (with their children) once a second | never |
| `lib.sh` | Helpers the other two scripts source | never |

`setup.sh` refuses a non-empty `DIR` that it did not build (it leaves a `.sluice-smoke` marker), and on a rerun removes the worktrees `sluice` registered for the old repositories before deleting them. Those worktrees live outside `DIR`, under `$XDG_STATE_HOME/sluice/worktrees/` (see the top-level README). Stop any `sluice` still running in a round before rerunning setup.

`internal/config/smoke_test.go` runs `setup.sh` offline under `go test ./...`, loads every round's `sluice.toml` and task through `internal/config`, and runs each calc round's verify commands to show its base is red.

## Before the first round

Build `sluice` and log in the way a sandboxed turn needs (the vendor table in the top-level README):

```sh
go build -o bin/sluice ./cmd/sluice
export SMOKE_SLUICE="$PWD/bin/sluice"
export CLAUDE_CODE_OAUTH_TOKEN=...   # from `claude setup-token`, or ANTHROPIC_API_KEY
codex login                          # or OPENAI_API_KEY
testdata/smoke/setup.sh
testdata/smoke/creds-check.sh
```

Every binary and pin comes from the environment, read by `setup.sh` and `creds-check.sh`. A binary is a bare name looked up on `PATH` or an absolute path; a relative path is refused.

| Variable | Default | Used for |
|---|---|---|
| `SMOKE_SLUICE` | `sluice` | `creds-check.sh`, `watch.sh`, and the printed commands |
| `SMOKE_CODEX` | `codex` | `binary` in every codex pin |
| `SMOKE_CLAUDE` | `claude` | `binary` in every claude pin |
| `SMOKE_CODEX_MODEL` | `gpt-6-luna` | every codex pin except the bad reviewer |
| `SMOKE_CLAUDE_MODEL` | `claude-sonnet-5-5` | every claude pin |
| `SMOKE_BAD_MODEL` | `gpt-0-nope` | the `badreview` reviewer |
| `SMOKE_HOLD_SEC` | `60` | how long the `ctrlc` writer is told to sleep, and how long its verify gate holds |
| `SMOKE_SELF_SOURCE` | the repository holding `setup.sh` | what the `self` round clones |
| `SMOKE_SELF_REF` | `HEAD` | the commit the `self` round starts from |

No round sets `allow_same_vendor` or `allow_unsandboxed`: every pairing crosses vendors, and a host without a kernel sandbox halts each round as `prerequisite` before anything is paid for. Each round's config sits beside its repository and is passed with `-config`, so the writer's worktree never holds it.

## The rounds

`setup.sh` prints these with its own paths filled in. `$D` is the smoke directory; run one round at a time, with `watch.sh` in a second terminal.

| Round | Writer → reviewer | Command | Paid |
|---|---|---|---|
| `creds` | codex → claude, then claude → codex | `testdata/smoke/creds-check.sh $D` | no |
| `live` | codex → claude | `sluice run -repo $D/live/repo -config $D/live/sluice.toml -task $D/live/task.toml` | yes |
| `ctrlc` | codex → claude | `sluice run -repo $D/ctrlc/repo -config $D/ctrlc/sluice.toml -task $D/ctrlc/task.toml`, Ctrl-C during the writer's `sleep`, then `sluice resume fix-add -repo $D/ctrlc/repo` | yes, both |
| `badreview` | claude → codex (`gpt-0-nope`) | `sluice run -repo $D/badreview/repo -config $D/badreview/sluice.toml -task $D/badreview/task.toml` | yes |
| `badreview`, fixed | claude → codex | `sluice run -repo $D/badreview/repo -config $D/badreview/sluice-fixed.toml -task $D/badreview/task-rerun.toml` | yes |
| `self` | codex → claude | `sluice run -repo $D/self/repo -config $D/self/sluice.toml -task $D/self/task.toml` | yes, and the longest |

The `live`, `ctrlc` and `badreview` rounds share one toy module, `example.com/calc`, whose `Add` returns `a - b` against a `TestAdd` that wants `Add(2, 3) == 5`. Its `AGENTS.md` says stdlib only and that `go test ./...` must pass. The task is `fix-add` with `allow_red_base = true`.

### creds: logins, for free

Two runs against the calc module with a task that does not allow a red base. `sluice` checks the writer's and then the reviewer's CLI (`--version`), sandbox and login, provisions a worktree, runs `go test ./...` on the base, finds it red, and halts as `baseline_red` with no turn started. A failed writer check stops before the reviewer's, so the script runs both pairings to put each vendor first once. It also runs `go test ./...` itself first and refuses to call `sluice` if the base passes, since the baseline is the only thing between it and a paid turn.

Working output, per pairing: two `Checked:` lines naming each binary and its version, a `Halted: infra at baselining` line, and `ok`. A missing login shows `Halted: infra at queued` with the role, vendor and the variable to set, then `FAILED`. The script exits 1 on any pairing that did not reach the baseline. It cannot tell whether a model name is valid; only a paid turn shows that, which is what `badreview` is for.

### live: a repair through a check the writer was never told about

Verify is `go test ./...` plus `sh -c 'grep -q fix-add CHANGELOG.md || { echo CHANGELOG.md must mention fix-add; exit 1; }'`, and `allowed_paths` is `calc.go` and `CHANGELOG.md`. The writer's prompt never lists the verify commands. Attempt 1 usually fixes `Add`, passes the test and fails the changelog check; the repair prompt carries that check's output (`CHANGELOG.md must mention fix-add`), so attempt 2 writes the changelog, goes green and is reviewed. `max_attempts = 2`.

What working looks like: `run` prints `attempt 2/2 (verify failed -> retrying writer)` and ends `needs_human ready on branch sluice/fix-add`, exit 0. A reviewer `revise` on attempt 2 halts at the cap instead (`budget`, exit 1); that is a review result, and `sluice status` shows the finding.

### ctrlc: interrupt, then resume

The first live attempt at this round finished in 17 seconds, too fast to interrupt by hand, so the round opens two windows of `SMOKE_HOLD_SEC` seconds each.

| Window | How it is held | Depends on | Ctrl-C there gives |
|---|---|---|---|
| Writer turn (the one to aim for) | The goal tells the writer to run `sleep 60` in its shell before it edits anything | the model doing as told, and its shell tool letting the command run that long | `canceled` at `writing` |
| Verify (the fallback) | A second verify command, `go test ./... >/dev/null 2>&1 \|\| exit 0; echo tests pass, holding 60 seconds for the interrupt; sleep 60` | only the writer fixing `Add` | `canceled` at `verifying` |

The gate passes straight through on the red base at the baseline, and holds once the writer's fix makes the tests pass. `watch.sh` shows each window as a `sleep 60` process: under the codex process during the writer turn, and under `sh -c` during verify. Neither shows a trampoline, because the trampoline and `sandbox-exec` hand over to the command with `execve`.

Press Ctrl-C once while the writer's `sleep` runs; a second signal ends `sluice` at once. What working looks like: codex and its `sleep` disappear from `watch.sh`, `run` prints `canceled during writing; run "fix-add" is saved as halted` and exits 2, and `sluice status fix-add` shows `Halted: infra at writing` with cause `canceled`. Attempt 1's `writer:` line reads `canceled (...)`, and the canceled turn's transcripts are kept. `sluice resume fix-add -repo $D/ctrlc/repo` then resets the worktree to the attempt's starting commit and pays for a new writer turn, which is told to sleep again; let it run. The resumed status shows `Resumed after a halt at writing (canceled)`, and the new turn's transcripts carry `-resume-1`.

If the writer skipped the sleep or its shell cut it short, interrupt in verifying instead, while `holding 60 seconds` shows. That gives `canceled during verifying`, `Halted: infra at verifying` with cause `canceled`, and the attempt's verify reads `not finished (canceled)`. Resume repeats verifying from the start, so the gate holds again.

Either way, a resumed run that gets through review ends `needs_human` with exit 0 on an approval, and the review is paid for.

### badreview: the writer is paid for before anyone learns the reviewer cannot run

The reviewer pin is codex with `gpt-0-nope`. The pre-run check passes it, because it only runs `codex --version` and finds the login. The claude writer's turn runs and is paid for, verify goes green, and the reviewer turn fails on the model name. What I expect: `run` exits 2, and `sluice status fix-add` shows a complete writer turn and a green verify on attempt 1, then a reviewer line that exited non-zero, with the run `Halted: infra at reviewing` as `agent_failed` (or `invalid_verdict`, if codex exits 0 with an error message for output). The reviewer's `.out` and `.err` transcripts hold the CLI's own complaint.

`sluice resume` will not fix this. The run record keeps the config it started with, so a resume pays for another review against `gpt-0-nope` and fails the same way. The fix is a new run: `sluice-fixed.toml` pins the real codex model and `task-rerun.toml` is the same task under the id `fix-add-rerun`, so both runs stay side by side in `sluice status -repo $D/badreview/repo`. The rerun pays for the writer a second time; that cost is what this round exists to show.

### self: sluice on a clone of itself

The repository is a clone of `SMOKE_SELF_SOURCE` at `SMOKE_SELF_REF` on a local `main`, with its remote removed so nothing can be pushed back. Uncommitted work in the source is not copied. Verify is `go vet ./...` and `go test ./...` with `turn_timeout_sec = 900`; the base is green and the task does not allow a red one, so a broken source stops at the baseline for free. The module cache is read-only and the verify sandbox has loopback networking only, so build `sluice` from this repository first to fill the cache.

The task, `status-argv`, is still open on `main`: `sluice status` prints each verify command's argv joined onto one line (`printRunDetail` and `printAttempt` in `cmd/sluice/main.go`), and the `ctrlc` gate above shows how long that line gets. The writer may change `cmd/sluice/**`. What working looks like: `needs_human` on `sluice/status-argv`, or a `budget` halt whose review findings say why not.

## Reading the result

`sluice status -repo <repo>` lists every run in a repository; `sluice status <id> -repo <repo>` prints one, top to bottom:

| Line | Says |
|---|---|
| `Halted:` / `Cause:` | how the run stopped, the stage it was in, and whether the code, the environment or the attempt budget needs you (the category in parentheses: `baseline_red`, `prerequisite`, `canceled`, `agent_failed`, `budget`, ...) |
| `Checked:` | what the pre-run check found per role: vendor, pinned model, resolved binary, `--version` |
| `Baseline on the unmodified base` | each verify command on the base and how it ended, before any writer turn |
| `Resumed after a halt at` | one block per resume, with the attempt as it stood at that halt |
| `Attempt N` | the writer turn, changed files, any `FileMask` violations, each verify command, the reviewer turn, and the verdict with its kept findings |
| `Not checked:` | what this run could not establish |
| `Transcripts:` | the directory holding every prompt and output |

Each turn and check line ends `exited 0 (confined sandbox-exec, 12s)` or similar: how the process ended, under which sandbox, and how long it took. `never started` means the command did not run, so nothing was learned about the code. A run left in a working stage with no process behind it gets a closing line saying so.

The transcripts are under `<repo>/.git/sluice/runs/<id>/transcripts/`, named by attempt: `attempt-01-writer.prompt`, `attempt-01-writer.out`, `attempt-01-writer.err`, `attempt-01-verify-2.out`, `attempt-01-reviewer.out`, and `baseline-verify-1.out` for the baseline. A turn repeated by `resume` gets `-resume-1` before the extension, so the canceled and the resumed verify of the `ctrlc` round sit side by side. Read the writer's `.prompt` on attempt 2 of `live` to see the repair instruction and the changelog check's output it carried; read the reviewer's `.out` and `.err` in `badreview` for the CLI's error.

When recording a live run in `docs/evaluation.md`, take the OS, `sluice` commit, CLI versions (the `Checked:` lines) and pinned models from `sluice status`.
