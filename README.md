# sluice

Vendor-neutral coding-agent orchestrator in Go, mid-build. One `sluice run` drives one git worktree through a pinned writer CLI (`claude`, `codex`, or `fake`; `agy` is refused with exit 2 until its adapter works), a `verify` floor, and a read-only reviewer from a second vendor. Every live agent turn and every `verify` command runs inside an OS kernel sandbox (`sandbox-exec` on macOS, `bwrap` on Linux), and a host without one halts the run unless told otherwise. Parallel waves don't exist yet.

`sluice` owns `git`; agents edit files inside a `FileMask` and never commit, switch branches, or merge.

## Try what works today

`testdata/demo/init-playground.sh` builds `./bin/sluice` and creates a scratch Go repository at `/tmp/sluice-playground/repo` wired to `testdata/demo/fake-agent.sh` and `verify = [["go", "test", "./..."]]`:

```sh
./testdata/demo/init-playground.sh

# 1. Bounded repair loop (attempt 1 fails `go test`, attempt 2 repairs, citation check drops 1 hallucinated line)
./bin/sluice run -repo /tmp/sluice-playground/repo -task /tmp/sluice-playground/tasks/fix-add.toml
./bin/sluice status fix-add -repo /tmp/sluice-playground/repo
./bin/sluice land fix-add -repo /tmp/sluice-playground/repo

# 2. FileMask veto (writer touches `.github/ci.yml` -> worktree wiped, exits 1)
./bin/sluice run -repo /tmp/sluice-playground/repo -task /tmp/sluice-playground/tasks/rogue-ci.toml

# 3. Fail-closed reviewer (non-JSON output exits 2) + checkpoint resume from `reviewing` (exits 0)
./bin/sluice run -repo /tmp/sluice-playground/repo -task /tmp/sluice-playground/tasks/flaky-review.toml
./bin/sluice resume flaky-review -repo /tmp/sluice-playground/repo
./bin/sluice status -repo /tmp/sluice-playground/repo
```

Run the test suite offline:

```sh
go test -race ./... && go vet ./...
```

## CLI

| Command | What it does | Refuses when |
|---|---|---|
| `sluice run -task <task.toml> [-config <sluice.toml>] [-repo <dir>]` | Provisions `$XDG_STATE_HOME/sluice/worktrees/<repo>-<hash>/<id>` (default `~/.local/state/sluice/worktrees/<repo>-<hash>/<id>`) on `sluice/<id>`, runs write → verify → review up to `max_attempts` (default `2`) | `needs_human` runs hit `max_needs_human` (default `2`), model is unpinned (`*-latest`), or writer and reviewer share a vendor without `allow_same_vendor = true`; halts when the host has no kernel sandbox and `allow_unsandboxed` is unset, or the pinned vendor has no login a sandboxed turn can use |
| `sluice status [<id>] [-repo <dir>]` | Lists persisted runs from `<git-common-dir>/sluice/runs/<id>/run.json`, or prints the halt cause, per-attempt commits, how each writer turn, reviewer turn and verify command ran (or why it never started), kept/dropped citations, and `Not checked` items | `<id>` does not exist |
| `sluice resume <id> [-repo <dir>]` | Resumes a `halted` run from its persisted `LastStage` (`queued`, `baselining`, `writing`, `verifying`, or `reviewing`) | Run is not in `halted`, halted on a code or policy veto (attempts used up, `FileMask` violation, unchanged worktree), or names `agy` |
| `sluice land <id> [-repo <dir>]` | Marks a `needs_human` run `landed`, deletes the scratch worktree, and leaves branch `sluice/<id>` intact to merge | Run is not in `needs_human` |
| `sluice drop <id> [-repo <dir>]` | Marks a run `dropped`, freeing its backpressure slot and deleting both the scratch worktree and branch `sluice/<id>` | Run is already `landed` or `dropped` |
| `sluice help [<command>]` | Prints top-level or per-command flags and exit codes | Unknown `<command>` |

Exit codes: `0` (`needs_human` reached, or `status`/`land`/`drop`/`help` succeeded), `1` (verify, review or writer timeouts exhausted `max_attempts`, a writer turn that changed nothing and was refused no edit, or `FileMask` violation), `2` (usage/TOML error, backpressure full, unpinned model, missing kernel sandbox or vendor login, a verify command or agent CLI that could not start, a writer whose CLI refused its edits and that changed nothing, or reviewer/CLI infrastructure failure).

A repair attempt is spent by a check that ran and failed, a writer or check that started and ran past `turn_timeout_sec`, or a reviewer `revise` with a blocking finding whose citation verifies. A reviewer must also say whether it could see the whole diff and the callers it needed; if it says it could not, the run halts as `inconclusive_review` with exit `2`, whatever the verdict, and no attempt is spent. Fix what the reviewer could not reach, then `sluice resume` pays for another review. An unconfined `claude` reviewer cannot run `git diff`, so expect it to halt this way. Everything starts through a trampoline in `internal/executor` that reports when it hands over to the command, so a sandbox that fails during setup halts with exit `2`; its exit status is never read as the check's.

## Before the writer runs

Nothing paid happens until two checks pass. First, for both the writer and the reviewer: the pinned executable exists and answers `--version`, a required sandbox is available, and the login a sandboxed turn uses is present (the same test a turn applies). A failure halts the run as a `prerequisite` before a worktree exists. This cannot tell whether the pinned model name is valid; only a paid turn shows that. Second, the verify commands run on the unmodified base, with the same sandbox and environment as later attempts, and the result is stored as the run's baseline apart from every attempt. A base that is already red halts the run (`baseline_red`), and checks that cannot run on the base halt it too (`baseline_none`); neither spends an attempt or says anything about the writer's code, and `sluice resume` reruns the baseline once you have fixed it. A task whose job is to fix a failing check sets `allow_red_base = true`; the baseline is then recorded as a comparison point, not proof that the writer broke anything. `sluice status` prints what each role's check found and the baseline's commands.

## What a run keeps

Besides `run.json`, each run keeps a `transcripts/` directory beside it (`<git-common-dir>/sluice/runs/<id>/transcripts/`): the prompt sent to each writer and reviewer turn, the turn's stdout and stderr, and the whole output of every verify command. `sluice status <id>` names the files per turn and check. Each stream is kept whole up to 64 MiB (`executor.DefaultCaptureBytes`); past that the first 1 MiB and the newest bytes are kept with a marker for the gap. Anything that looks like the pinned vendor's credentials (API-key and token variables, the strings in a staged `auth.json`) is replaced with `[redacted]` before saving. Interrupting sluice (Ctrl-C, SIGTERM, SIGHUP) kills the running command, saves the run as halted with category `canceled`, and exits `2`; a second signal ends the process at once. `sluice resume <id>` repeats the stage that was running. If sluice is killed outright (`kill -9`, a crash, power loss) the run stays in its working stage; `sluice status` says no process is working on it, and `sluice resume <id>` takes it over. A checkpoint that was committed but not saved is adopted without another writer turn; if the branch holds anything else, the run halts and nothing is changed. A run that died while reviewing halts on the first `resume`, because the review may already have been paid for; a second `resume` pays for another. A `land` or `drop` that stopped before it was saved is finished by running it again. Dropping a run that stopped during setup, before its checkout was recorded, removes branch `sluice/<id>` and its checkout only if they are exactly as provisioning left them (at the base branch's current commit, unlocked, nothing modified, untracked or ignored); otherwise `drop` leaves them, says why, and prints the commands that remove them. Such a record holds no base commit, so if the base branch has moved on since, even an untouched branch and checkout are left and reported. Each run holds a lock file while sluice works on it, so a second `run`, `resume`, `land` or `drop` on the same run is refused while the first is alive. The agent processes inherit the lock, so if sluice is killed while one is running, `resume`, `land` and `drop` stay refused until it exits, along with anything it left behind that still holds the lock; `lsof` on the `run.lock` the message names lists the holders.

Transcripts are never deleted, not even by `sluice drop`; remove a run's directory by hand to discard them. Running a task under the ID of a dropped or landed run first moves that run's `run.json` and `transcripts/` to `runs/<id>/previous/<start time>/`; `sluice status` shows only the current run. The output of a turn you cancel is kept too.

## Live vendor runs and the sandbox

Live turns need a login that works without the OS keyring. The sandbox hides the macOS login keychain because anything stored through `/usr/bin/security` (Claude Code's interactive login among them) is readable by every process of the same user, so leaving it open would hand each vendor's token to whichever agent runs.

| Vendor | Login a sandboxed turn uses | Set up once |
|---|---|---|
| `claude` | `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_API_KEY` from the environment | `claude setup-token`, then export the token |
| `codex` | a copy of `$CODEX_HOME/auth.json` (default `~/.codex`) staged into the turn, or `OPENAI_API_KEY` | `codex login`; a token codex refreshes mid-turn is written back to the host copy if the account matches and the host copy did not change underneath it |

A turn with none of these halts before the CLI starts (`agent.ErrNoLogin`).

`internal/sandbox` builds one kernel policy per turn and knows nothing about vendors or git. `agent.TurnPolicy` and `verify.Floor` decide what goes into it:

| | Agent turn (writer) | Agent turn (reviewer) | `verify` command |
|---|---|---|---|
| Worktree | writable, except `.git` and each concrete `protected_paths` entry | read-only | read-only |
| `HOME`, `TMPDIR`, `GOCACHE`, `XDG_*` | fresh scratch tree, deleted after the turn | same | fresh scratch tree per `verify` run |
| `GOMODCACHE` | host cache, read-only | same | same |
| Network | open (the CLI needs its API) | open | loopback only |
| Credential stores (`sandbox.DefaultHiddenPaths`: `~/.ssh`, `~/.aws`, `~/.config/gh`, `~/.claude`, `~/.codex`, `~/.gemini`, keychains, and more) | unreadable | unreadable | unreadable |
| Unix sockets (Docker, ssh-agent) | only DNS and sockets inside the scratch tree (Seatbelt) | same | same |
| Vendor's own sandbox flag | off: macOS refuses a Seatbelt sandbox inside another | off | n/a |

The `verify` floor gets the strictest column because it is the one place sluice certainly executes code the writer produced. Its environment is cut to `sandbox.BaseEnv`, so no API key or `SSH_AUTH_SOCK` reaches a test binary even without a sandbox.

When the host has no usable sandbox (no `bwrap`, or `sluice` itself running inside a Seatbelt sandbox), runs halt unless `sluice.toml` sets `allow_unsandboxed = true`. With it set, `codex` falls back to its own `--sandbox` flag, `claude` writers lose `Bash`, and the gap is recorded in `run.json`'s `not_checked`.

What the sandbox does not stop:

- Agent turns can read any host file outside the hidden list, sibling repositories included, and reach the network and any TCP service on localhost.
- `bwrap` can only mount over paths that exist when the turn starts, so a protected path the writer creates (a new `.github/`) is caught by the post-turn `FileMask` check, not by the kernel. Linux also has no unix-socket filter: known Docker, containerd, podman, D-Bus and `/tmp/ssh-*` agent sockets are hidden, and abstract sockets stay reachable while the network is open.
- Two CI jobs run the kernel-sandbox tests with `SLUICE_REQUIRE_SANDBOX=1`, so a missing sandbox fails the job: Ubuntu under a `bwrap` the job installs, and macOS under Seatbelt. No live vendor turn has run under `bwrap`. The macOS vendor path is covered by `go test -tags integration -run TestLiveSandboxCanary ./internal/agent/`, which has a real `codex` turn try each escape above. [docs/evaluation.md](docs/evaluation.md#evidence-of-support) has the full matrix.

## Staged Roadmap (not wired yet)

- **Close `v0.1` (single hardened worker cell):** check both roles' prerequisites and verify `BaseSHA` before the first writer turn; finish reconciling interrupted work on resume; score reviewers against fixture repositories with known defects; and run a live canary under Linux `bwrap`. [docs/evaluation.md](docs/evaluation.md) is the acceptance plan.
- **`v0.2` (deterministic wave runner & sibling rebase bus):** `plan.toml` ordered `[[waves]]` of `Task`s, pre-flight disjoint-`FileMask` validation across parallel siblings, `flock`-guarded `RunStore` admission, a `WaitGroup.Go` worker pool, inline `sluice run` task flags, and automatic sibling rebase + 0-token `verify` re-runs on `land`.
- **`v0.3` (`sluice plan` spec & decomposer):** read-only Architect turn (`ReviewerMask()`) that inspects the repository, drafts a short spec and `plan.toml` wave manifest, and pauses at a human approval checkpoint before `v0.2` dispatches workers.
- **Additional concurrency axes:** multi-vendor concurrent review quorums over clean checkpoint commits and `TestOnlyMask` → `ImplOnlyMask` split test/code passes.

## Docs

- [docs/overview.md](docs/overview.md) — what a run tells the reviewer today and what it should establish next
- [docs/evaluation.md](docs/evaluation.md) — execution and evidence contracts, support matrix, recovery and capacity rules
- [docs/design.md](docs/design.md) — state machine, config schema, package boundaries, `v0.1`–`v0.3` roadmap, and rejected approaches
- [docs/diagrams/sluice-roadmap-and-ux.md](docs/diagrams/sluice-roadmap-and-ux.md) — developer-perspective workflow, two-wave terminal sequence, and parallelization diagrams
- [docs/diagrams/sluice-c4.md](docs/diagrams/sluice-c4.md) & [docs/diagrams/sluice-operations.md](docs/diagrams/sluice-operations.md) — C4 package boundaries, state machine, and turn sequences
- [docs/prior-art.md](docs/prior-art.md) — mechanisms and anti-patterns taken from five external harnesses
- [AGENTS.md](AGENTS.md) — operating contract and Go house rules
