# sluice: design

`sluice` is a coding-agent orchestrator in Go. Its job is to give a person evidence for deciding whether a change deserves review. A failure should distinguish bad code from an evaluation that could not run. Success should identify the evaluated commit, the checks and independent review it received, and what remains uncertain.

The single-task write → verify → review loop runs today. The [evaluation and recovery contract](evaluation.md) defines the work still required before parallel dispatch. It is a design decision, not a claim about the current binary.

The document is in three parts, split at the version line:

- **Part I, version one (`v0.1`):** intended invariants, current implementation and [remaining work](#9-what-still-closes-version-one).
- **Part II, version two (`v0.2`) and later:** what is designed and not written. Nothing in Part II exists in code.
- **Part III, how we got here:** the abandoned first design, the options weighed at the reset, ideas recorded and not scheduled, and open questions.

Background on the five external harnesses this borrows from is in [prior-art.md](prior-art.md). Diagrams: [sluice-c4.md](diagrams/sluice-c4.md) (context and package boundaries), [sluice-operations.md](diagrams/sluice-operations.md) (lifecycle, repair sequence, disk layout), [sluice-roadmap-and-ux.md](diagrams/sluice-roadmap-and-ux.md) (operator workflow today and after version two), and the historical [pre-sandbox canvas](diagrams/sluice-architecture.excalidraw).

---

## 1. What it is for

`sluice` began as a question about wiring several coding agents together with `tmux send-keys`. The pattern people actually run is a file or database mailbox with tmux used only to wake an agent, and the field has since moved toward one sandbox per task where the branch is the message, a few bounded agents rather than a swarm, and a reviewer that is not the writer. `sluice` takes that shape and adds four constraints of its own.

1. **No vendor lock-in.** Writer and reviewer are interchangeable CLIs behind one interface (`claude`, `codex`, and a scripted `fake`; `agy` is refused until its adapter works). The repository contract is `AGENTS.md`, which every one of them reads; a contract that only one vendor loads is not a contract.
2. **Quality over throughput.** An agent is never the only grader of its own work, so the reviewer is a different vendor by default. Anything a compiler, test, or script can check runs before any model sees the change and costs zero tokens.
3. **The human sets the pace and the scope.** New work stops when finished work is waiting for review, and decisions about what to build stay with a person. The two studied harnesses that let automation pick and fan out their own work produced 235 PRs in a month (`cyberwitchery`) and 768 commits in a week (`leftshiftlabs/anastro`); nobody could review that.
4. **Go, with no shell scripts in the product.** Shell appears only in the offline demo under `testdata/demo/`.

## 2. Invariants

These are design requirements, numbered so a review can cite them. §§3–7 describe the implementation; §9 identifies gaps.

1. **`sluice` owns `git` and accepts only in-scope checkpoints.** Task ownership, execution restrictions, checkpoint acceptance and review are [separate decisions](evaluation.md#four-separate-policies-c3). Before every agent turn the task's worktree (branch `sluice/<id>`) is clean at a known commit. Agents never commit, push, switch branches, or touch `.git`. After the agent exits, `sluice` checks every added, modified, and deleted path against that turn's `FileMask`; a violation wipes the worktree back to the checkpoint and fails the turn. Valid writer edits become a checkpoint commit (`sluice(<id>): attempt <N>`) made by `sluice`.
2. **Persist transitions and reconcile interrupted effects.** Replacing `<git-common-dir>/sluice/runs/<id>/run.json` through a temp file and `os.Rename` is atomic. Git operations and paid turns are not atomic with that save. Recovery must establish what completed before repeating work.
3. **Models are pinned.** An empty model string or a floating `*-latest` alias is refused at config validation. One studied harness had an upstream alias bump triple its PR length and move its reviewer's revise rate from 11% to 49% without anyone changing a line.
4. **Writer and reviewer are different vendors** unless `allow_same_vendor = true`, which exists for the offline `fake` tests.
5. **Deterministic checks first.** Establish a healthy base before writing. Only a completed, failing candidate check warrants code repair. A missing or inconclusive evaluation stops the run; neither outcome goes to review.
6. **Fail closed.** A reviewer that crashes, times out, writes a file, or emits missing or malformed JSON halts the run. No error is ever rounded up to an approval.
7. **Every live agent turn and every `verify` command runs inside the OS kernel sandbox**, and a host without one halts the run unless `sluice.toml` sets `allow_unsandboxed = true`. `--dangerously-skip-permissions` is never passed, and `codex --sandbox danger-full-access` is built only when `sluice`'s own sandbox wraps the turn.
8. **`internal/orchestrator` imports only the standard library** and performs no subprocess, disk, or network I/O. `internal/architecture` enforces this with tests.
9. **Record what was and wasn't checked.** Tie results to the evaluated SHA and preserve execution conditions even on failure. `Run.NotChecked` summarizes missing steering files, unconfined execution and reviewer-declared gaps.
10. **Human review capacity is a hard limit.** Before parallel dispatch, count both active reservations and finished work awaiting review (§10).

---

# Part I: Version one (`v0.1`), one hardened worker cell

One hand-written `task.toml` drives one foreground `sluice run` against one worktree. The following lifecycle is current: it does not yet reserve capacity.

## 3. Run lifecycle

```mermaid
stateDiagram-v2
    [*] --> queued
    queued --> baselining : both agents' prerequisites OK, provision worktree
    queued --> halted : a prerequisite is missing
    baselining --> writing : floor green on the base, or red and the task sets allow_red_base
    baselining --> halted : base red (baseline_red) or checks could not run (baseline_none); no attempt spent
    writing --> verifying : FileMask OK + checkpoint commit
    writing --> writing : writer timed out (attempt < max_attempts)
    writing --> halted : FileMask violation, no change, timeout at cap, or CLI error
    verifying --> reviewing : all verify commands exit 0
    verifying --> writing : check failed or timed out after starting (attempt < max_attempts)
    verifying --> halted : same at max_attempts, or a check that never started
    reviewing --> needs_human : approve (0 kept blocking findings)
    reviewing --> writing : revise (attempt < max_attempts)
    reviewing --> halted : revise at cap OR crash/no verdict OR insufficient access (fail-closed)
    needs_human --> landed : sluice land
    needs_human --> dropped : sluice drop
    halted --> reviewing : sluice resume (reviewer infra error)
    halted --> writing : sluice resume (writer infra error, worktree reset)
```

| State | Meaning | Ends `sluice run`? |
|---|---|---|
| `queued` | Validated and saved; both roles' prerequisites are checked, then the worktree is provisioned | No |
| `baselining` | The verify commands run on the unmodified base; the result is the run's baseline | No |
| `writing` | Writer CLI runs under `WriterMask`, then mask check and checkpoint commit | No |
| `verifying` | `Config.Verify` commands run in order, no shell, each in its own process group | No |
| `reviewing` | Second vendor's CLI runs in a fresh process under `ReviewerMask` (read-only) | No |
| `needs_human` | Floor green and review approved with zero kept blocking findings. Holds one backpressure slot | Yes, exit `0` |
| `halted` | Retry budget spent, mask violation, or subprocess failure. `HaltKind` is `code` (exit `1`) or `infra` (exit `2`); `LastStage` says where `resume` restarts an `infra` halt | Yes |
| `landed` | Operator accepted it; slot freed, worktree removed, branch kept to merge | Historical |
| `dropped` | Operator discarded it; slot freed, worktree and branch removed | Historical |

`Engine.Step` advances a run by exactly one transition and returns; `Engine.RunUntilStop` loops `Step` and `Store.Save` until a state ends the run. `Engine.OnStep` is an observer the CLI uses to print each transition as it happens.

**Backpressure.** Before creating a run, `Engine.StartNew` counts runs in `needs_human`. At `max_needs_human` (default `2`) it refuses with exit `2` and reports how many runs are awaiting review. This is the open-PR rule from `cyberwitchery`: throughput is tied to how fast a person reviews.

**Resume.** `sluice resume` accepts only a run halted as `infra` and restarts it at `LastStage` (`writing` if unset). A `code` halt is refused, because resuming it would spend past the attempt budget or repeat a veto. Each resume first copies the halt and the current attempt into `prior_halts`. An operator interrupt (Ctrl-C, SIGTERM, SIGHUP) halts the run as `canceled` and keeps the partial output. A run whose process died (killed, crashed) is still in its working stage. `run`, `resume`, `land` and `drop` hold `<run>/run.lock` while they work, and every agent process inherits the descriptor, so an agent that outlives a killed `sluice` keeps the run locked and the last three refuse, leaving worktree and record as they are. So does anything the agent left behind that kept the descriptor, until it exits or is stopped (`lsof` on the lock file lists the holders). The lock guards against an accidental survivor, not a hostile one: a process that closes or unlocks the descriptor is not counted. Neither `claude` nor `codex` passes it to the commands its shell tool runs ([observed](vendor-behaviour.md#the-inherited-run-lock)), so such a command that outlives its CLI, because the operator stopped the CLI or it exited on its own, does not keep the run locked. Verify commands do not inherit it. A free lock on a working run therefore means neither owner is left, and `resume` records an `interrupted` entry in `prior_halts` and repeats the stage from its checkpoint. A run that died while reviewing is halted instead, because the review may already have been paid for; the next `resume` pays for another. Before repeating a writing stage, `resume` compares the branch with the record: it adopts a checkpoint that was committed but not saved (only parent is the recorded `HeadSHA`, the attempt's commit message, paths the writer may change, clean checkout) and halts on anything else, leaving the branch as it is. A `land` or `drop` whose save failed is finished by running it again; with the checkout already gone, the branch must still be at the recorded `HeadSHA`. A provision that was never saved is adopted or finished when it provably matches (same path and branch, still at the base commit, no modified, untracked or ignored file) and refused otherwise. `drop` of a run stopped during setup, whose record names no checkout, works out branch `sluice/<id>` and the checkout path from the run id and removes them only when they pass that same check. The record holds no base commit either, since the engine saves checkout, branch and base commit together, so the check uses the base branch's current commit, and a pristine leftover is reported rather than removed once the base branch has moved on. Anything else is left in place, and `drop` still marks the run dropped and prints what it left, why, and the git commands that remove it.

## 4. CLI and exit contract

```text
sluice run    -task <task.toml> [-config <sluice.toml>] [-repo <dir>]
sluice status [<id>]            [-repo <dir>]
sluice resume <id>              [-repo <dir>]
sluice land   <id>              [-repo <dir>]
sluice drop   <id>              [-repo <dir>]
sluice help   [<command>]
```

| Exit | Meaning | When |
|---|---|---|
| `0` | Success | `run` or `resume` reached `needs_human`; `status`, `land`, `drop`, or `help` succeeded |
| `1` | Code or policy veto | `verify` or review still failing at `max_attempts`, writer still timing out at `max_attempts`, a writer turn that changed nothing and was refused no edit, or `FileMask` violation |
| `2` | Harness refusal | Bad flags or TOML (unknown keys are rejected), unpinned model, same-vendor pair, backpressure full, missing CLI binary or vendor login, no kernel sandbox without `allow_unsandboxed`, a verify command or agent CLI that never started, sluice failing to prepare one, a writer that changed nothing after a refused edit, reviewer crash, timeout, or malformed JSON |

Keeping `1` and `2` apart is deliberate: a veto is a code or policy judgment; a refusal means the harness could not judge. A check that could not start is a refusal (a shared verify deadline used up by earlier commands is the exception, and counts as a failed check): every command goes through the trampoline in `internal/executor` (§7), so a sandbox wrapper's own exit status is never read as the check's. `HaltCategory` and each `Execution` in the run record say which of the two happened, and `sluice status <id>` prints them; see [execution outcomes](evaluation.md#execution-and-failure-attribution-a1a3).

## 5. Packages and dependency direction

```text
sluice/
├── cmd/sluice/            composition root: flags, wiring, exit codes 0/1/2
└── internal/
    ├── orchestrator/      pure stdlib core: Config, Task, FileMask, Run, TurnSpec,
    │                      prompt builders, ParseReviewVerdict, consumer interfaces, Engine
    ├── config/            TOML (BurntSushi/toml) into orchestrator.Config and Task
    ├── store/             atomic run.json store under <git-common-dir>/sluice/runs/<id>/
    ├── workspace/         git worktree lifecycle, FileMask check and revert, checkpoint
    │                      commits, citation verification against the whole worktree
    ├── verify/            deterministic floor: process-group timeout kill, 16 KB output tail,
    │                      every command sandboxed
    ├── agent/             VendorCLI adapters (claude, codex, fake; the agy adapter is present but config validation refuses it), env scrubbing,
    │                      per-turn sandbox policy, login staging
    ├── executor/          runs one command: mode, trampoline, process group, deadline, Outcome
    ├── sandbox/           stdlib-only kernel sandbox (Seatbelt / bwrap) from a vendor-neutral
    │                      Policy, plus per-run scratch HOME/TMPDIR/GOCACHE
    └── architecture/      conformance tests for the rules in this section
```

| Package | Owns | Refuses |
|---|---|---|
| `cmd/sluice` | Flag parsing, wiring one `executor.Host` over `sandbox.Detect()` into `verify` and `agent`, dispatching the trampoline argument, mapping `HaltKind` to exit codes | Domain decisions, git calls, subprocess logic |
| `internal/orchestrator` | Domain types, state machine, and the narrow interfaces it consumes (`RunStore`, `Workspace`, `Verifier`, `VendorCLI`) | Any third-party import, `os/exec`, disk or network I/O |
| `internal/store` | `Save`, `Load`, `List` of `run.json` | Partial writes |
| `internal/workspace` | Worktrees, mask enforcement, checkpoints, citations | Letting an agent's change outside its mask survive a turn |
| `internal/verify` | Running `Config.Verify` | Shell pipes that hide exit codes; leaving grandchild processes behind on timeout; calling a model |
| `internal/agent` | Building each vendor's argv, scrubbing env, staging logins, deriving the turn's sandbox policy | Passing one vendor's credentials to another; treating a missing verdict as approval |
| `internal/executor` | Choosing confined or unconfined mode, starting every command through the trampoline, the process group, deadline and cancellation, and reporting an `Outcome` that says whether the command started | Vendor arguments, logins, check order, or interpreting a command's exit status; running a confined request unconfined |
| `internal/sandbox` | Rendering a `Policy` as a Seatbelt profile or `bwrap` argv | Knowing any vendor name, git, or run state; ever falling back to running unconfined |

Leaf packages (`config`, `store`, `workspace`, `verify`, `agent`) import `internal/orchestrator` and never each other; `cmd/sluice` is the only place they meet. `internal/executor` and `internal/sandbox` sit below the leaves: `agent` and `verify` import both, `executor` imports only `sandbox`, and `sandbox` imports only the standard library. `internal/architecture` checks all of this with four tests: `TestOrchestratorIsPureStdlib`, `TestFoundationPackagesStayBelowLeaves`, `TestLeafPackagesDoNotCrossImport`, and `TestNoLibraryExitOrPanic` (no `os.Exit`, `panic`, or `log.Fatal*` outside `cmd/`).

Preparing a confined request stays with its caller, not `internal/executor`. `verify` and `agent` each build their own scratch tree, environment and `sandbox.Policy` before handing the request over, because what they build is a decision about the role: a check gets a read-only worktree, loopback-only network and `sandbox.BaseEnv`; an agent turn gets its vendor's staged login, network, and for a writer a writable worktree (§7). The table above gives `agent` the logins and the turn's sandbox policy, and keeps logins out of `executor`. The shared mechanics already have one home, `sandbox.NewScratch`, `Scratch.Env` and the policy rendering in `internal/sandbox`, so the two callers repeat only a few lines of wiring. Each caller still collects its own output; the executor only writes to the `io.Writer`s it is given.

## 6. The six abstractions

1. **`Config` and `Task`.** `Config` (`sluice.toml`) holds repository defaults; `Config.WithDefaults` fills `base_branch = "main"`, `steering_files = ["AGENTS.md"]`, `protected_paths = [".git/**", ".github/**", "sluice.toml"]` (with `.git/**` always added back), `max_attempts = 2`, `max_needs_human = 2`, and `turn_timeout_sec = 600`. A `Task` is one unit of work: `id` (which becomes the branch name, so it must match `[a-z0-9][a-z0-9-_]{0,63}`), `goal`, and `allowed_paths` (default `["**"]`). `BuildWriterPrompt` assembles the steering prompt from the steering files, the mask, the goal, and the previous attempt's failing test output or kept review findings. A repository that keeps negative memory (approaches tried and failed) can list that file in `steering_files`; none is named by default, because a default that most repositories lack put an unactionable note on every run. A missing steering file is recorded in `NotChecked` and the run continues.
2. **`FileMask`.** `Allow` and `Deny` lists of `/**`-aware globs; `Deny` wins; an empty `Allow` means read-only. Paths are normalized and anything absolute, containing `..` or a backslash, or touching `.git` is refused outright. Four presets: `WriterMask`, `ReviewerMask` (read-only across the repo), and two that nothing calls yet, `TestOnlyMask` and `ImplOnlyMask` (see §12).
3. **`Run` and `RunStore`.** One JSON document per run with provenance (`Config`, `Task`, branch, `BaseSHA`, `HeadSHA`), status, `HaltKind`, `HaltCategory`, `LastStage`, the attempt counter, one `AttemptRecord` per write-verify-review cycle (writer and reviewer turns, checkpoint commit, changed files, mask violations, verify result, review result with kept and dropped findings), and `NotChecked`. Every turn and verify command carries an `Execution`: mode, sandbox backend, whether the command itself started, how it ended, the exit code if it exited, duration, and a reason sluice wrote. It never holds the process's output or environment, and a failed turn or floor keeps it too. A canceled one is not saved yet (§9). Saves write schema 2. `store.Load` reads `schema_version` first and refuses any version it does not know with `ErrUnsupportedSchema`, naming the file. Schema-1 records written before `allow_unsandboxed` may carry `require_kernel_sandbox`; whether it is `true`, `false` or omitted, the loaded run requires the kernel sandbox, because the old default of running unconfined is not carried forward silently. `true` alongside `allow_unsandboxed` is rejected as contradictory, and the next save drops the legacy field. Schema 1 decodes into a frozen shape: a schema-1 record carrying a field schema 2 added (`halt_category`, `prior_halts`, a turn record, a command's `execution`) is rejected, as are unknown fields. `List` fails if any record is unreadable, since admission counts every run; `ListReadable` returns the readable runs plus the unreadable ones by name, and `sluice status` uses it so one bad file does not hide the rest.
4. **`VendorCLI` and `TurnSpec`.** One method, `Invoke(ctx, TurnSpec) (TurnOutput, error)`, for every vendor and both roles. A `TurnSpec` pairs the prompt with the turn's `FileMask`, which is what makes every later concurrency idea in Part II possible without changing the engine.
5. **`Workspace`.** Worktrees at `$XDG_STATE_HOME/sluice/worktrees/<repo>-<hash>/<id>` (falling back to `~/.local/state/sluice/worktrees/<repo>-<hash>/<id>` when `XDG_STATE_HOME` is unset or relative); `claude` refuses every edit inside a path containing a `.git` directory component, so checkouts live outside `<git-common-dir>` while `runs/` stays in `<git-common-dir>/sluice/runs/`. `<hash>` covers the common directory path and a random ID kept in `<git-common-dir>/sluice/repo-id`, so a repository recreated at the same path does not land on its predecessor's checkouts. A failed provision removes the branch and checkout it created. Provisions in one repository are serialized, and none of these git commands runs a repository hook or fsmonitor command: each passes `-c core.hooksPath=/dev/null`, which empties the hooks directory, and `-c hook.<event>.enabled=false` for every event in githooks(5), which also stops hooks defined in config with `hook.<name>.command` (git-hook(1)). git-hook(1) documents that key from git 2.55, and its git 2.54 page documents config hooks without it, so on git 2.54 config hooks still run; older git ignores the key. `FinalizeTurn` reads `git status --porcelain=v1 -z -uall`, reverts on violation, commits on success, and deletes gitignored leftovers in every case (see §7). `VerifyFindings` checks each reviewer finding's `path`, `line`, and `quote` against any file in the worktree, unchanged callers included, through `os.OpenRoot` so a path cannot escape; findings that fail are kept on the record with a `DropReason` (`missing_file`, `line_oob`, `quote_mismatch`) and never vote.
6. **`Verifier`.** Runs each command through the executor under one deadline shared by all of them and keeps the last 16 KB of combined output for the next writer prompt. A nonzero exit, a death by signal, a deadline reached after the command started, or a shared deadline used up by earlier commands is a red check. A command that otherwise never started returns `verify.ErrCheckNotRun` and halts the run as `infra`.

### Review is repo-aware

The reviewer runs in the worktree under `ReviewerMask`, in a fresh process each time. The prompt requests inspection of `git diff <BaseSHA>..HEAD`, whole files, callers, callees, sibling interfaces and steering docs. It asks every review to report all blocking problems at once and not to block on a wording or style preference. A request is not evidence of coverage.

On a repair round the prompt also lists the findings that reviews of earlier attempts kept, so the reviewer is not starting blind. They are a reference, not a transcript: it is asked to check the blocking ones first and then review the whole diff as before. Dropped findings are left out, and so is any review of the current attempt, so a review repeated after a halt is shown the same list. Finding text is model output quoting files the writer wrote, so it goes in as delimited data, one JSON object per line; that stops it from closing the block, not from persuading a model that reads it. The expected reply is strict JSON:

```json
{"verdict":"approve|revise","access":"sufficient|insufficient","findings":[{"path":"...","line":1,"quote":"...","claim":"...","blocking":true}],"not_checked":["..."]}
```

`access` is required: the reviewer says whether it could read all of the diff and the callers it needed, and a verdict without the field is invalid (`invalid_verdict`). `insufficient` halts the run as `infra` / `inconclusive_review` whatever the verdict: no repair attempt is spent, the writer is not told the findings, and `resume` pays for another review. `not_checked` is reported and decides nothing. A reviewer that cannot run `git diff`, such as an unconfined `claude` (§7), is expected to report `insufficient` every time, so resuming helps only after its access changes.

Acceptance requires `approve` with `access` `sufficient` and zero *kept* blocking findings. A `revise` with no verified blockers halts as infrastructure failure. A matching citation establishes that the quoted source exists, not that the claim is correct. An approval need not include findings. [Reviewer evaluation](evaluation.md#measuring-review-quality-c2) tests whether a configuration actually detects known defects.

## 7. The kernel sandbox

This section is a decision record. The first sandbox attempt failed in a way worth remembering, and the one that replaced it has known holes.

### What forced the design

Three host facts collide whenever something wraps `claude`, `codex`, and `agy` in a host-process sandbox:

1. **macOS allows one Seatbelt policy per process tree.** A nested `sandbox_apply` fails with `EPERM` (exit `71`). `codex exec` applies its own Seatbelt (Landlock or `bwrap` on Linux) unless given `--sandbox danger-full-access`; `agy` applies one only with `--sandbox`; `claude -p` never does.
2. **All three CLIs and the Go toolchain write under `$HOME`.** `agy` aborts at startup if it cannot write `~/.gemini/antigravity-cli/`; `claude` writes `~/.claude.json` and `~/.claude/`; `codex` writes session files unless `--ephemeral`; a writer running `go test` mid-turn writes to `GOCACHE`.
3. **The CLIs need outbound HTTPS for the whole turn.** Any credential left readable (`~/.ssh`, `~/.aws`, `~/.config/gh`, another vendor's login) is sitting in a process with an open network channel.

### The first attempt and why it was discarded

The first cut lived in `internal/workspace`. It built vendor argv first, blind to whether a sandbox would wrap it, so it always asked `codex` and `agy` to sandbox themselves; a discarded, uncommitted workaround then inspected vendor names in the workspace package. On macOS that workaround skipped `sluice`'s sandbox entirely for `codex` and `agy` (so protected paths were unenforced mid-turn and the "require a sandbox" setting was silently bypassed) and opened a persistent write hole into the real `~/.claude` for `claude`, even on read-only review turns. That hole is the "code that runs later" problem from `blinker`: a compromised turn can plant a hook that runs unsandboxed in the operator's next terminal. On Linux, every CLI and every mid-turn `go test` would have hit `EROFS` on the read-only host home. Separately, the profile left all of `$HOME` readable, gitignored files a writer created escaped the mask check, and the `verify` floor ran writer-produced code on the host with the operator's full environment.

### Options weighed

| | Cooperative vendor flags only | Hybrid: vendors self-sandbox, `sluice` wraps `claude` | **One outer sandbox owned by `sluice` (taken)** | Container or microVM now |
|---|---|---|---|---|
| Execution-time write restrictions | None for `claude`; mid-turn gaps for the others | `claude` only | Role-specific policy; full logical mask checked at checkpoint | Depends on guest mounts |
| Kernel read-only review | `codex` only | `claude` and `codex` | All three | All three |
| Writes to real `$HOME` | Open for `claude` | Open for `codex` and `agy` | None; all writes land in a scratch tree | Host home absent |
| Host file visibility | Host defaults | Vendor-dependent | Selected paths hidden; other host files readable | Depends on guest mounts |
| Subscription logins | Work | Break on Linux | Need staging per vendor | Hard; host keychain unreachable from a Linux guest |
| Footprint | One binary | One binary, three trust models | One binary | Container runtime plus a maintained toolchain image on every machine |
| Intended coverage of invariant 7 | Fails | Partial | All live roles and checks | All live roles and checks |

The outer sandbox won because it lets one binary apply a common execution policy across adapters. This table compares designs, not tested configurations; see the [support matrix](evaluation.md#evidence-of-support). `Wrap` only rewrites host arguments, so `internal/executor` is now its only caller and owns executable resolution and process supervision. Guest filesystems remain unaddressed (§13).

### What was built

- **`internal/sandbox`** renders a `Policy{WritablePaths, ReadOnlyPaths, HiddenPaths, Network}` into a Seatbelt profile or `bwrap` arguments. `Detect` probes once per process; `Wrap` never falls back to unconfined. `Scratch` creates a throwaway `HOME`, `TMPDIR`, and `GOCACHE` per run and sets `GIT_OPTIONAL_LOCKS=0` so read-only git commands do not try to lock the index. `GOMODCACHE` stays the host's, readable and not writable. A confined `go build` in a git worktree still tries to record the main module's version there. Go hides the refused write only when it fails with `EROFS`; Seatbelt refuses with `EPERM`, so on macOS the build prints `go: writing stat cache: ... operation not permitted`, while under `bwrap` it prints nothing. The build exits 0 under both (`TestScratchEnv_KernelSandboxGoBuild`).
- **Claude's shell tool** needs a temp directory of its own, which the sandbox would refuse by default, so a confined claude turn gets `CLAUDE_CODE_TMPDIR` pointing into its scratch tree. A confined claude reviewer may run `git diff`, `git log` and `git show` and no other command, so it can read what the writer changed; the worktree stays read-only in the kernel either way. An unconfined claude reviewer has no shell and sees only the final files.
- **Per turn**, `agent.TurnPolicy` gives a writer the worktree minus `.git` and each concrete `protected_paths` entry; any other role gets a read-only worktree. Every agent turn may write its scratch tree and reach the network.
- **The `verify` floor gets the strictest policy**: read-only worktree, loopback-only network, a fresh `GOCACHE` for every run (a cache the writer could write would let it plant a cached `PASS`), and an environment cut to `sandbox.BaseEnv`.
- **Vendor flags flip on one boolean.** `BuildVendorArgv(spec, confined)`: when `sluice` confines the turn, `codex` gets `exec --ephemeral --sandbox danger-full-access`, `agy` drops `--sandbox`, and a `claude` writer gets `Bash` in `--allowedTools`. Unconfined (only reachable with `allow_unsandboxed = true`), the vendors keep their own sandboxes and `claude` writers lose `Bash`. Every `claude` turn also passes `--setting-sources user --strict-mcp-config`, so it loads no settings, hooks, MCP servers or `CLAUDE.md` from the worktree the writer just edited. It reports in `--output-format stream-json`, from which `sluice` takes the final answer, the edits `claude` refused and whether it was still retrying its API when killed. Every `codex` turn passes `-c approval_policy="never" -c project_doc_max_bytes=0` and marks the worktree untrusted, so it never waits on an approver, loads no `AGENTS.md` of its own and starts none of the project's MCP servers. What the CLIs were observed to do is in [vendor-behaviour.md](vendor-behaviour.md).
- **Changes the postmortem did not plan for.** Read protection is a blacklist on both backends (`sandbox.DefaultHiddenPaths`), so `bwrap` needs no knowledge of where git or the toolchain live. Denying the whole macOS Security server broke `codex`'s root-CA loading, so the rule is narrower: the user keychain files are hidden and `com.apple.securityd.xpc` is denied. Hiding `~/.orbstack` did not stop a Docker API connect and the launchd ssh-agent socket stayed usable, so Seatbelt now denies unix-socket connects except system DNS and sockets inside writable paths. On Linux, known Docker, containerd, podman, D-Bus, and `/tmp/ssh-*` paths are hidden instead.
- **`FinalizeTurn` deletes gitignored leftovers after every turn** (`git clean -fdX`) and `ResetTo` uses `git clean -fdx`. An ignored `go.work` or `.envrc` left by a writer would otherwise change what the floor runs.
- `require_kernel_sandbox` became `allow_unsandboxed`, so the zero value fails closed.
- **Every command starts through a trampoline.** `internal/executor` wraps `sluice` itself, not the target. Inside the sandbox the trampoline changes into the worktree, looks the command up on the PATH the command will see, writes one byte on descriptor 3, and `execve`s it; descriptor 3 is close-on-exec, so the parent learns the handover happened. No byte means the wrapper failed before the trampoline ran. A broken Seatbelt profile makes `sandbox-exec` exit 65, a code `go test` could return too. Go's `os/exec` reports exec failures through the same kind of pipe.

### Logins under the sandbox

The keychain is hidden because any same-user process can read items stored through `/usr/bin/security` without a prompt, which would hand every vendor's token to whichever agent runs. That leaves each vendor one route in:

| Vendor | What a sandboxed turn uses |
|---|---|
| `claude` | `CLAUDE_CODE_OAUTH_TOKEN` (from `claude setup-token`) or `ANTHROPIC_API_KEY` |
| `codex` | A copy of `$CODEX_HOME/auth.json` staged into scratch, with a refreshed token written back only if the account matches and the host copy did not change; or `OPENAI_API_KEY` |

No login means the turn halts before the CLI starts (`agent.ErrNoLogin`). [README.md](../README.md) has the operator setup.

### What it does not stop

- Agent turns can read any host file not on the hidden list, sibling repositories included, and reach the network and anything on localhost.
- Seatbelt starts from `(allow default)` and blacklists; a VM or container rootfs would not need a list.
- `TurnPolicy` treats a literal directory with a trailing `/**` such as `.github/**` as a concrete path. Other wildcard patterns are checked at checkpoint acceptance. `bwrap` can only mount over paths that exist when the turn starts, so a `.github/` the writer creates is also caught after the turn.
- Linux has no unix-socket filter; abstract-namespace sockets stay reachable while the network is open.

The macOS path has a live check: `go test -tags integration -run TestLiveSandboxCanary ./internal/agent/` has a real vendor turn attempt each escape. Its live run against `codex` blocked all 12 and caught the root-CA regression above. The canary has not been run against `claude`. `claude` has taken live turns in cross-vendor runs ([results](evaluation.md#live-cross-vendor-runs)), `agy` is refused in this version, and under `bwrap` only the kernel-sandbox tests have run (on CI).

## 8. Build order

Version one was built pure core first, fakes before live vendors: domain types and `FileMask` with in-memory tests; the engine against fake workspace, verifier, and CLI; real git worktrees and the process-group floor against `t.TempDir()` repositories; the CLI against a scripted fake agent binary; and live vendors and the sandbox last, dropped into seams that already worked end to end. `blinker` did the same with a scripted fake model server and found a credential leak within an hour, before trusting a live model.

`testdata/demo/` exercises the finished cell offline: a two-attempt repair with one hallucinated citation dropped, a writer touching `.github/` wiped by the mask, and a reviewer emitting garbage halting fail-closed and then resuming. `cmd/sluice/binary_test.go` runs the compiled binary through the same paths.

## 9. What still closes version one

The [evaluation contract](evaluation.md) is the acceptance plan. These changes are **not wired yet**:

1. **Finish transcripts.** Each turn's prompt, stdout and stderr and each check's whole output are kept under the run's `transcripts/` directory, credentials blanked, 64 MiB per stream, never deleted by `drop`. While a turn runs, its stdout and stderr also go to `<transcript>.live` as they arrive, capped at the same 64 MiB with a marker line where the copy stops, blanked the same way except for a token `codex` refreshes during the turn, which is known only once the turn ends; a tail that could start a secret is held back, at most one byte short of the longest secret. The engine removes the `.live` files once the turn has ended and its transcripts are saved, so one left behind is the output of a turn whose `sluice` was killed (or whose transcript failed to save): `status` names it, `resume` leaves it, and it is written but never synced, so a power loss can drop its newest writes. `internal/agent/redact_test.go` pins the redaction rules, including a known leak: a key a tool wraps across lines is saved unredacted. Verify-command output is still kept only when the check ends. A pruning command is deferred to version two.
2. **Finish the baseline.** Both roles' prerequisites and the floor on `BaseSHA` are checked before any writer turn, and the baseline is kept apart from the attempts (README, "Before the writer runs"). Still open: invalidating a stored baseline when its inputs change (nothing can change them in `v0.1`). Checking the pinned model without a paid turn and a minimum CLI version are deferred to version two, so an old CLI or a bad model name shows up mid-run.
3. **Recover deliberately.** Cancellation and process death are recoverable (§3). A checkpoint committed before its save is adopted, a `land` or `drop` whose save failed can be finished, and a writer left running by a killed `sluice` keeps the run locked (§3). Recording an operator's authorization to spend more is deferred to version two; until then `resume` refuses those halts, and the operator drops the run and starts again. A repair that changes nothing is already compared with the turn's starting checkpoint and stops.
4. **Measure independent review.** Score known defects and clean controls. Demonstrate backend and vendor capabilities, including live canaries and a cross-vendor repair on this repository.
5. **Show the operator the evidence.** Connect each decision to the evaluated commit in `status`. Transcripts are kept separately from the record (item 1); `status` lists the files, shows the baseline, names the commit each attempt started from and each check and review covered, and marks a result that covers a different commit than its attempt's checkpoint as stale, or as older when the record never kept the commit. `testdata/status/` holds golden `status` output for a repaired run, a halted run, a resumed run and a red base.

Do not start parallel workers until the single-worker decisions are explainable and recoverable.

---
---

# Part II: Version two (`v0.2`) and after

**Nothing below exists in code.** It is the settled plan, in build order. The ordering rule: build the deterministic runner that executes a plan, testable offline with `FakeCLI`, before the model that writes plans for it.

The operator's view of the change, from one terminal per hand-written task to a reviewed plan dispatched in waves, is drawn in [sluice-roadmap-and-ux.md](diagrams/sluice-roadmap-and-ux.md).

## 10. Version two: wave manifest, worker pool, sibling rebase

Version one leaves all decomposition to the operator, one `task.toml` per terminal. Version two takes a manifest.

1. **`plan.toml`**, ordered `[[waves]]` of `Task`s, decoded by `internal/config`. Shared types and interfaces go in an early wave that runs alone; independent leaf packages fan out in a later one.
2. **Disjoint masks per wave, checked before anything spawns.** Sibling tasks in one wave must declare non-overlapping `allowed_paths`, or the plan is refused. This is `gohawk`'s rule that parallel writers need non-overlapping ownership agreed up front, made mechanical.
3. **Reserve review capacity before dispatch.** Under one store lock, check duplicate IDs and reserve a slot so `active reservations + needs_human <= max_needs_human`. Convert the reservation on approval. [Capacity accounting](evaluation.md#hard-review-capacity-b4-before-parallel-dispatch) applies to single tasks, resumes and waves alike. Separately, `sluice up -plan plan.toml` runs up to `max_parallel` workers in their own worktrees.
4. **Inline task flags.** `sluice run -id … -goal … -allow …` for one-off tasks without a file.
5. **Sibling rebase on `land`.** Sibling branches start from the same `BaseSHA`, so disjoint edits can still break each other semantically. When one lands on `base_branch`, rebase the others onto the new head. Re-establish the baseline and run deterministic checks before review. An approval tied to the old SHA is not approval of the rebased candidate.

Reuse the single-task loop. Admission, recovery and evidence invalidation are part of the scheduling contract, not just worker-pool plumbing.

## 11. `v0.3`: `sluice plan`

- `sluice plan "<goal>"` runs a read-only architect turn under the existing `ReviewerMask`, reading the code, `AGENTS.md`, and negative-memory files.
- It writes a short spec and a `plan.toml`, which must pass version two's ID and disjoint-mask checks.
- **It stops for a person.** The operator edits or approves the plan before `sluice up` spends writer tokens. `MaterializeInc/materialize` and `blinker` keep scope decisions with humans; the harnesses that automated them are the source of the flood numbers in §1.

## 12. Concurrency seams the design already allows

A mask per turn and a known checkpoint make three more designs worth considering. None is a working execution mode today:

| Seam | How | Borrowed from |
|---|---|---|
| Review quorum | Two or more read-only reviewers from different vendors on the same `HeadSHA`, findings unioned through `VerifyFindings` | `leftshiftlabs/anastro`'s N-distinct-approvals gate |
| Recon scouts (`v0.3`) | Parallel read-only turns over separate directory trees, feeding plan synthesis | — |
| Test/implementation split | A `TestOnlyMask` pass writes `**/*_test.go` and `testdata`; an `ImplOnlyMask` pass writes code and cannot weaken or delete the tests | The role-split option from the 2026-12-12 reset (§16) |

The masks for the third seam are in `internal/orchestrator/mask.go` and tested; nothing calls them.

## 13. Further out

- **A container or microVM execution environment.** A guest would require its own workspace mapping, toolchain, supervision and failure reporting. Evaluate it against the shared executor contract rather than assuming a host argv wrapper is interchangeable. The cost is the one that ruled it out for version one: a runtime on every machine, a toolchain image to maintain, and no host keychain logins.
- **A board runner.** The reset named a backpressured queue with `enqueue`, `tick`, and `board` verbs as where the single-task loop grows. Version two's wave runner is the first concrete step toward it; the board verbs themselves are not scheduled.

---
---

# Part III: How we got here

## 14. Rejected directions (do not re-propose)

These are also in `AGENTS.md` §1.

1. **Gate-only `sluice check` with no workers.** The first design (2026-12-06 to 2026-12-11) was a post-commit review gate: run the floor, run deterministic tripwires, send a bounded packet to one reviewer, filter its citations, exit `0`/`1`/`2`. It left out writer spawning, steering, worktree isolation, sandboxing, and the retry loop, on the grounds that unattended agents needed a trusted gate first. Without the top of the funnel it was a linter that assumed someone had already run an agent by hand, and it could not feed a failure back into a repair turn.
2. **The 64 KB blind diff packet.** That gate's reviewer got `Tools: nil` and up to 64 KB of `git diff --unified=3` hunks, with head line numbers stamped on each line so it could cite them. It could not open a full file, see an unchanged caller, check an interface in a sibling package, or read the repository's invariants, which is where broken wiring and contract violations live. The bet was that a bounded, cited packet would be cheaper and harder to mislead than an exploring agent. Laid next to the five studied harnesses, the whole first design turned out to be one organ of a harness extracted on its own.

## 15. What the first design left behind

Several of its ideas carried straight into version one:

| First-design idea | Where it lives now |
|---|---|
| Conjunction gate: floor green *and* zero kept blocking findings; a model score never averages away a red test | The `verifying` → `reviewing` → `needs_human` path |
| Red floor short-circuits the reviewer | Invariant 5 |
| Citation filter with `missing_file` / `line_oob` / `quote_mismatch` drop reasons | `VerifyFindings`, widened from diff hunks to the whole worktree |
| A mandatory record of what was not checked | `Run.NotChecked` |
| One canonical JSON record under `<git-common-dir>/sluice/` | `run.json` |
| Exit `1` for a veto, `2` for a refusal | §4 describes the remaining attribution gap |
| Pinned models, `*-latest` refused | Invariant 3 |
| Conformance tests for package boundaries in `internal/architecture` | §5 |

Others did not carry over, and are not scheduled:

- **The shaper.** A band computed from change size and blast radius (floor only below 80 lines and 3 files, review forced for paths like `cmd/**`) to keep the gate out of the way on small changes. Version one reviews every change that passes the floor.
- **The loosened-test tripwire.** A `go/ast` comparison of each `Test*` function before and after, flagging a diff that changes code while removing assertions, shrinking a test table, or editing expected values. It never vetoed; it flagged and recorded its blind spot. The test/implementation split in §12 attacks the same problem by making tests unwritable during the implementation pass.
- **A content-addressed record cache** keyed on the diff hash, so re-checking an unchanged tree cost nothing.
- **The original packet-reviewer comparison** (distinct from the repo-aware evaluation in §9) with a kill criterion written in advance: if the packet reviewer caught fewer known defects than the existing tool-using reviewer, or raised any false finding, stop. It was never run, because the direction was dropped first.

## 16. Options weighed at the reset

On 2026-12-12 three orchestrator shapes were on the table:

| Option | Shape | Outcome |
|---|---|---|
| 1. Single-task worktree loop | One task, one worktree, write → verify → review, bounded retries | **Built** as version one |
| 2. Backpressured queue / board runner | Many queued tasks drained against a review-capacity cap | Deferred; version two is the first step (§10, §13) |
| 3. Role-split pipeline | Test agent → implementation agent → read-only reviewer, each path-masked | Deferred; the split survives as the mask presets in §12 |

Three ways to build option 1 so it could grow into option 2 were weighed next: a resumable `run.json` state machine; a pure in-memory loop with a maildir queue added later; or a unified `TurnSpec` plus `FileMask` seam. The design takes the first and third together. The state machine gives the queue a unit of work. It does not reserve capacity or reconcile interrupted effects on its own.

## 17. Ideas recorded, not scheduled

- **A witness reviewer.** A third model with no context and no write access that votes only when writer and reviewer disagree; a cheap tie-breaker and a natural seat for a third vendor.
- **Local-model workers.** OpenCode, Aider, and similar CLIs can point at a local model. An earlier experiment found a local stack the safest of those tried, and found its best diagnoser reaching for commands that change things, so such a worker needs read-only tools on review turns. `AgentPin.Binary` overrides the executable path, but `BuildVendorArgv` only knows how to talk to `claude`, `codex`, and `agy`, so a local runner needs an adapter.
- **Checking that a new test fails on the parent commit.** Considered and judged more token sink than strategy.

## 18. Open questions

- **What detection and false-positive rates justify recommending a reviewer configuration?** The fixture and scoring approach is settled (§9); thresholds and sample sizes are not.
- **`agy` login (adapter refused in this version).** No login is known to work under the sandbox: an API key alone ends in `authentication required` ([vendor-behaviour.md](vendor-behaviour.md)), and letting `agy` turns reach the keychain would expose every vendor's stored token to that turn.
- **`codex` version floor.** The models available to the account used for the canary need `codex` 0.178.0 or newer; older installs fail before the sandbox matters. Nothing in `sluice` checks the version.
- **`agy` in `accept-edits` mode under print mode**: whether it runs shell commands is unverified, and needs an answer before `agy` is accepted again.
- **Linux.** The `bwrap` path has kernel-sandbox tests on CI and no live vendor run.
