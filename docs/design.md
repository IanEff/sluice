# sluice: High-Level Architecture & Design

`sluice` is a **vendor-neutral coding-agent orchestrator** written in Go.

It owns the full code-generation loop from task intake to a human-ready git branch: provisioning an isolated workspace, steering a pinned writer CLI with repository invariants and negative memory, enforcing file-write boundaries and deterministic test checks, running a read-only cross-vendor reviewer over the full repository, and routing failures back through a bounded repair loop.

For background on the external harnesses that informed this design, see [prior-art.md](prior-art.md). For C4, operational, and operator-journey diagrams, see [diagrams/sluice-c4.md](diagrams/sluice-c4.md), [diagrams/sluice-operations.md](diagrams/sluice-operations.md), [diagrams/sluice-roadmap-and-ux.md](diagrams/sluice-roadmap-and-ux.md), and [diagrams/sluice-architecture.excalidraw](diagrams/sluice-architecture.excalidraw).

---

## 1. Core Operating Invariants

Three rules anchor the entire system:

1. **`sluice` owns `git`; agents only edit files inside a `FileMask`.**
   - Before every agent turn, the task's dedicated `git worktree` (on branch `sluice/<id>`) is clean at a known commit.
   - Agents never commit, push, switch branches, or touch `.git`.
   - When an agent subprocess exits, `sluice` inspects every modified, added, or deleted path against that turn's `FileMask`. Any unauthorized touch (such as `.github/workflows` during a write turn, or *any* file during a read-only review turn) triggers an immediate `git reset --hard` + `git clean -fd` and fails the turn. Valid writer edits are committed by `sluice` as a checkpoint (`sluice(<id>): attempt <N>`), leaving the worktree clean before verification and review run.
2. **Every state transition is persisted atomically to `run.json`.**
   - A run advances one state at a time (`Engine.Step`) and flushes `<git-common-dir>/sluice/runs/<id>/run.json` via write-temp + rename after each transition. Interrupted runs resume cleanly from their last completed checkpoint without re-spending earlier turns.
3. **Fail closed at every boundary, and spend zero tokens on deterministic failures.**
   - Models must be pinned to explicit versions (`*-latest` aliases are rejected).
   - Writer and reviewer must use different vendors by default.
   - If the deterministic test floor fails, `sluice` skips the reviewer (0 reviewer tokens) and feeds the failure directly back to the writer.
   - If the reviewer subprocess crashes, times out, mutates a file, or emits malformed/missing JSON, `sluice` halts fail-closed — never rounding an error up to an approval.

---

## 2. Run Lifecycle & State Machine

```mermaid
stateDiagram-v2
    [*] --> queued
    queued --> writing : provision worktree + backpressure OK
    writing --> verifying : FileMask OK + checkpoint commit
    writing --> halted : FileMask violation or CLI error
    verifying --> reviewing : all verify commands exit 0
    verifying --> writing : non-zero exit (attempt < max_attempts)
    verifying --> halted : non-zero exit (attempt == max_attempts)
    reviewing --> needs_human : approve (0 kept blocking findings)
    reviewing --> writing : revise (attempt < max_attempts)
    reviewing --> halted : revise at cap OR crash/no verdict (fail-closed)
    needs_human --> landed : sluice land
    needs_human --> dropped : sluice drop
    halted --> reviewing : sluice resume (after reviewer infra error)
    halted --> writing : sluice resume (resets worktree to checkpoint)
```

### States

| State | Meaning | Terminal for `sluice run`? |
|---|---|---|
| `queued` | Validated and recorded on disk; waiting for worktree provisioning | No |
| `writing` | Running the pinned writer CLI under `WriterMask`, followed by mask enforcement and checkpoint commit | No |
| `verifying` | Running deterministic build, test, and lint commands unpiped in an isolated process group | No |
| `reviewing` | Running a different vendor's CLI in a fresh context under `ReviewerMask` (strictly read-only across the full worktree) | No |
| `needs_human` | Floor is green and cross-vendor review passed with zero blocking findings. Occupies **1 backpressure slot** until landed or dropped | Yes (Exit `0`) |
| `halted` | Stopped safely due to exhausted retry budget, `FileMask` violation, or subprocess/API failure. Holds `HaltKind` (`code` vs. `infra`) and `HaltReason` | Yes (Exit `1` for code/mask veto; Exit `2` for infra/crash) |
| `landed` | Marked complete by the operator; frees its backpressure slot and cleans up the worktree | Historical |
| `dropped` | Discarded by the operator; frees its backpressure slot and removes the worktree and branch | Historical |

### Review Backpressure

Before creating a new run, `sluice` counts existing runs in `needs_human`. When `count(needs_human) >= max_needs_human`, new runs are refused (exit `2`) listing the branches waiting for human review. Throughput is physically paced by human review capacity.

---

## 3. CLI Surface & Exit Contract

```text
sluice run    -task <task.toml> [-config <sluice.toml>] [-repo <dir>]
sluice status [<id>]            [-repo <dir>]
sluice resume <id>              [-repo <dir>]
sluice land   <id>              [-repo <dir>]
sluice drop   <id>              [-repo <dir>]
```

| Exit Code | Meaning | When Returned |
|---|---|---|
| `0` | Success | `sluice run` or `sluice resume` reaches `needs_human`; `status`, `land`, or `drop` succeeds |
| `1` | Code / Policy Veto | Run halts because `verify` or `review` still failed at `max_attempts`, writer produced an empty diff, or an agent violated its `FileMask` |
| `2` | Harness / Infra Refusal | Invalid flags/TOML, floating `*-latest` model, same-vendor writer/reviewer without override, backpressure cap full, dirty base repository when required clean, missing CLI binary, timeout/crash in reviewer, or malformed reviewer JSON |

---

## 4. Package Layout & Dependency Direction

```text
sluice/
├── cmd/sluice/              # CLI composition root: flag parsing, adapter wiring, exit codes 0/1/2
└── internal/
    ├── orchestrator/        # PURE STDLIB CORE (zero third-party imports, zero os/exec, zero disk/net I/O)
    │                        # Config, Task, FileMask, Run, TurnSpec, BuildPrompt, ParseReviewVerdict,
    │                        # consumer interfaces (RunStore, Workspace, Verifier, VendorCLI), Engine.Step
    ├── config/              # TOML decoding (BurntSushi/toml) into orchestrator.Config & orchestrator.Task
    ├── store/               # Atomic filesystem JSON RunStore (<git-common-dir>/sluice/runs/<id>/run.json)
    ├── workspace/           # git worktree lifecycle, FileMask enforcement/revert, checkpoint commits,
    │                        # and full-worktree citation resolution
    ├── sandbox/             # STDLIB FOUNDATION: kernel sandbox (sandbox-exec/bwrap) from a vendor-neutral
    │                        # Policy, plus per-run scratch HOME/TMPDIR/GOCACHE; knows no vendors, no git
    ├── verify/              # Deterministic command floor (Setpgid process-group timeout kill + 16 KB tail),
    │                        # each command confined read-only with loopback-only network
    ├── agent/               # VendorCLI adapters (claude, codex, agy, fake), cross-vendor env scrubbing,
    │                        # per-turn sandbox policy and vendor login staging
    └── architecture/        # Go conformance tests enforcing import boundaries and termination rules
```

**Dependency invariant:** `internal/orchestrator` imports only the Go standard library and defines all consumer interfaces. Leaf packages (`config`, `store`, `workspace`, `verify`, `agent`) import `internal/orchestrator` and never import one another (except `cmd/sluice`, which wires them together). `internal/sandbox` sits below the leaves: `agent` and `verify` both import it, and it imports only the standard library, so replacing Seatbelt and `bwrap` with a container or microVM backend changes no caller.

---

## 5. The Six Core Abstractions

1. **`Config` & `Task` (`internal/orchestrator`):**
   - `Config` holds repository-wide defaults (`base_branch`, `verify` command list, pinned `writer` and `reviewer`, `steering_files`, `protected_paths`, `max_attempts`, `max_needs_human`, `turn_timeout_sec`).
   - `Task` defines one unit of work (`id`, `goal`, `allowed_paths`) plus optional overrides.
   - `BuildPrompt` assembles deterministic steering instructions from `AGENTS.md`, negative-memory files (such as `docs/rejected.md`), path rules, the task goal, and structured failure context from the previous attempt. Missing optional steering files are recorded in `Run.NotChecked`.
2. **`FileMask` (`internal/orchestrator`):**
   - Evaluates repo-relative paths against `Allow` and `Deny` `/**`-aware globs (`Deny` always wins; an empty `Allow` slice means **strictly read-only**).
   - Enforced at two layers: during the turn by the OS kernel sandbox (`.git` and each concrete `Deny` path are read-only; glob `Deny` patterns are not), and after the turn by a `git status` check plus hard reset on violation. Gitignored files are invisible to that check, so `FinalizeTurn` deletes them after every turn.
3. **`Run` & `RunStore` (`internal/orchestrator`, `internal/store`):**
   - Single canonical JSON document recording provenance (config, task, branch, `BaseSHA`, `HeadSHA`), current `Status`, `Attempt` counter, per-attempt `VerifyResult` and `ReviewResult` records, dropped citations, and `NotChecked` items.
4. **`VendorCLI` & `TurnSpec` (`internal/orchestrator`, `internal/agent`):**
   - One unified subprocess interface (`Invoke(ctx, TurnSpec) (TurnOutput, error)`) shared across every vendor (`claude`, `codex`, `agy`, `fake`) and role (`writer`, `reviewer`).
   - Scrubs child environment variables so each vendor process receives only its own credentials.
   - On review turns, the reviewer inspects the real worktree read-only (full files, callers, callees, interfaces, `git diff <BaseSHA>..HEAD`) and emits a JSON verdict (`approve` | `revise` + `[]Finding` + `[]NotChecked`), parsed strictly by `ParseReviewVerdict`.
5. **`Workspace` (`internal/workspace`):**
   - Manages isolated worktrees under `<git-common-dir>/sluice/worktrees/<id>` on branch `sluice/<id>`.
   - Enforces `FileMask`, creates `--no-verify` checkpoint commits, and validates every reviewer `Finding{Path, Line, Quote}` against all files in the worktree (changed files and unchanged callers alike) inside a traversal-safe `os.Root`.
6. **`Verifier` (`internal/verify`):**
   - Runs each command in `Config.Verify` sequentially without a shell, killing the entire Unix process group (`Setpgid: true`) on timeout and capturing the last 16 KB of combined output.
   - Confines each command in the kernel sandbox with a read-only worktree, loopback-only network, a fresh `GOCACHE`, and an environment cut to `sandbox.BaseEnv` — the floor executes code the writer produced, and a cache the writer could write would let it plant a cached `PASS`.

---

## 6. Staged Roadmap & Parallelization Seams (`v0.1` → `v0.3`)

Today `sluice` runs one hand-authored `task.toml` in one foreground process against one worktree. Climbing from that single worker cell to multi-worker decomposition happens in three ordered stages — building the deterministic wave runner before the LLM planner that targets it. Full operator-perspective sequence and concurrency diagrams live in [diagrams/sluice-roadmap-and-ux.md](diagrams/sluice-roadmap-and-ux.md).

### Stage 1 (`v0.1`) — Finish One Hardened Worker Cell
Before running anything in parallel, one live worker cell has to hold its own boundaries end-to-end:
- **Wired on `main` today:** `Engine.Step` state machine, atomic `run.json` store, `Setpgid` process-group `verify` floor, git worktree `-z` porcelain `FileMask` check, `os.OpenRoot` reviewer citation verification, `FakeCLI`, live `claude`, `codex`, and `agy` adapters, cross-vendor environment scrubbing, the `internal/sandbox` kernel boundary around every live turn and `verify` command (fail-closed unless `allow_unsandboxed = true`), `internal/architecture` conformance tests, and CLI verbs (`run`, `status`, `resume`, `land`, `drop`, `help`).
- **Remaining to close `v0.1`:** persisted per-attempt agent stdout/stderr logs under `<git-common-dir>/sluice/runs/<id>/`, and a live canary run under Linux `bwrap` (the macOS path has one, `TestLiveSandboxCanary`).

### Stage 2 (`v0.2`) — Wave Manifest, Parallel Worker Pool & Sibling Rebase Bus
Replaces manual one-TOML-per-terminal execution with deterministic wave dispatch over a `plan.toml` manifest (`[[waves]]` of `Task`s), testable offline under `go test -race` using `FakeCLI`:
1. **Static disjoint-`FileMask` check per wave:** Borrowing `kojah/gohawk`'s rule that parallel writers require non-overlapping code ownership up front, `sluice` rejects any parallel wave whose sibling tasks declare overlapping `AllowedPaths` before spawning a subprocess. Shared types and interfaces run in Wave 1; independent leaf packages fan out in Wave 2.
2. **Locked admission & concurrent worker pool:** A file lock (`flock`) around `RunStore` serializes duplicate-ID and `max_needs_human` admission checks while a `sync.WaitGroup.Go` pool drives up to `max_parallel` `Engine.RunUntilStop` loops concurrently across `<git-common-dir>/sluice/worktrees/<id>`. Inline flags on `sluice run` (`-id`, `-goal`, `-allow`) remove TOML file ceremony for one-off single tasks.
3. **Sibling rebase & 0-token re-verification on `land`:** Parallel worktrees branch from the same `BaseSHA`, so disjoint file edits can still collide semantically when merged. Whenever one branch lands onto `base_branch`, `sluice` rebases remaining sibling branches onto the new `base_branch` HEAD and re-runs `Config.Verify` (spending zero model tokens) before marking them ready to merge.

### Stage 3 (`v0.3`) — Top-of-Funnel Spec & Wave Decomposer (`sluice plan`)
Adds the top of the funnel once `v0.2`'s `plan.toml` target format and rebase mechanics exist:
- `sluice plan "<goal>"` invokes a read-only Architect turn inside the repository using the existing `ReviewerMask()` (`Allow: nil`), reading code, `AGENTS.md`, and negative-memory files (`docs/rejected.md`).
- Emits a concise specification and a `plan.toml` wave manifest verified by `v0.2`'s task-ID and disjoint-`FileMask` checks.
- **Stops at an explicit human spec checkpoint** rather than launching workers automatically. `cyberwitchery/cwl-agents` demonstrated that unattended cron topic selection can open 235 PRs in a month and overwhelm review, while `MaterializeInc/materialize` and `blinker` kept scope cuts and upfront design in human hands. Operators edit or approve `plan.toml` before running `sluice up -plan plan.toml`.

### Additional Concurrency Seams Unlocked by `TurnSpec` + `FileMask`
Because `TurnSpec` pairs every subprocess call with an explicit `FileMask` and clean checkpoint commits, parallelization also plugs into three narrower places without altering `Engine.Step`:
- **Concurrent Multi-Vendor Review Quorum:** Multiple read-only `ReviewerMask()` reviewers (for example, `codex` and `agy` simultaneously) can inspect the same clean `HeadSHA` worktree concurrently with zero file contention, unioning surviving citations via `VerifyFindings` (`leftshiftlabs/anastro`'s `N`-distinct-approvals gate).
- **Parallel Read-Only Recon Scouts (`v0.3`):** `sluice plan` can fan out concurrent `ReviewerMask()` scout turns across separate directory trees before synthesizing `plan.toml`.
- **Test-vs-Implementation Role Split (`TestOnlyMask` → `ImplOnlyMask`):** Both presets already exist in `internal/orchestrator/mask.go` (`TestOnlyMask` allows `**/*_test.go` and `**/testdata/**`; `ImplOnlyMask` adds `**/*_test.go` to `Deny`), allowing an optional test-authoring pass that the implementation writer cannot weaken or delete.

---

## 7. Rejected Approaches (Do Not Re-Propose)

1. **Gate-only post-commit CLI (`sluice check` without worker orchestration):**
   - *Why rejected:* Leaving out task dispatch, writer spawning, steering, worktree isolation, and retry loops turned `sluice` into a passive post-commit linter assuming someone already ran an agent manually. A harness that only runs after a commit exists cannot steer code while it is written or automatically feed failures back into a repair turn.
2. **The 64 KB blind diff packet (`Tools: nil` over 3-line unified diff hunks):**
   - *Why rejected:* Capping review input to 64 KB of `git diff --unified=3` excerpts with zero ability to read the repository starved the reviewer of full files, unchanged callers and callees, interface contracts in sibling packages, and repository invariants — blinding it to cross-file dead wiring and broken contracts. `sluice` instead runs the cross-vendor reviewer directly inside the worktree under a read-only `ReviewerMask`.
