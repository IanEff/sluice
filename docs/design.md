# sluice: High-Level Architecture & Design

`sluice` is a **vendor-neutral coding-agent orchestrator** written in Go.

It owns the full code-generation loop from task intake to a human-ready git branch: provisioning an isolated workspace, steering a pinned writer CLI with repository invariants and negative memory, enforcing file-write boundaries and deterministic test checks, running a read-only cross-vendor reviewer over the full repository, and routing failures back through a bounded repair loop.

For background on the external harnesses that informed this design, see [prior-art.md](prior-art.md). For C4 and visual diagrams, see [diagrams/sluice-c4.md](diagrams/sluice-c4.md) and [diagrams/sluice-architecture.excalidraw](diagrams/sluice-architecture.excalidraw).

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
    │                        # full-worktree citation resolution, and OS sandbox wrapping (bwrap/sandbox-exec)
    ├── verify/              # Deterministic command floor (Setpgid process-group timeout kill + 16 KB tail)
    ├── agent/               # VendorCLI adapters (claude, codex, gemini, fake) + cross-vendor env scrubbing
    └── architecture/        # Go conformance tests enforcing import boundaries and termination rules
```

**Dependency invariant:** `internal/orchestrator` imports only the Go standard library and defines all consumer interfaces. Leaf packages (`config`, `store`, `workspace`, `verify`, `agent`) import `internal/orchestrator` and never import one another (except `cmd/sluice`, which wires them together).

---

## 5. The Six Core Abstractions

1. **`Config` & `Task` (`internal/orchestrator`):**
   - `Config` holds repository-wide defaults (`base_branch`, `verify` command list, pinned `writer` and `reviewer`, `steering_files`, `protected_paths`, `max_attempts`, `max_needs_human`, `turn_timeout_sec`).
   - `Task` defines one unit of work (`id`, `goal`, `allowed_paths`) plus optional overrides.
   - `BuildPrompt` assembles deterministic steering instructions from `AGENTS.md`, negative-memory files (such as `docs/rejected.md`), path rules, the task goal, and structured failure context from the previous attempt. Missing optional steering files are recorded in `Run.NotChecked`.
2. **`FileMask` (`internal/orchestrator`):**
   - Evaluates repo-relative paths against `Allow` and `Deny` `/**`-aware globs (`Deny` always wins; an empty `Allow` slice means **strictly read-only**).
   - Enforced at two layers: pre-turn via OS sandbox profiles where configured, and post-turn via `git status` check + hard reset on violation.
3. **`Run` & `RunStore` (`internal/orchestrator`, `internal/store`):**
   - Single canonical JSON document recording provenance (config, task, branch, `BaseSHA`, `HeadSHA`), current `Status`, `Attempt` counter, per-attempt `VerifyResult` and `ReviewResult` records, dropped citations, and `NotChecked` items.
4. **`VendorCLI` & `TurnSpec` (`internal/orchestrator`, `internal/agent`):**
   - One unified subprocess interface (`Invoke(ctx, TurnSpec) (TurnOutput, error)`) shared across every vendor (`claude`, `codex`, `gemini`, `fake`) and role (`writer`, `reviewer`).
   - Scrubs child environment variables so each vendor process receives only its own credentials.
   - On review turns, the reviewer inspects the real worktree read-only (full files, callers, callees, interfaces, `git diff <BaseSHA>..HEAD`) and emits a JSON verdict (`approve` | `revise` + `[]Finding` + `[]NotChecked`), parsed strictly by `ParseReviewVerdict`.
5. **`Workspace` (`internal/workspace`):**
   - Manages isolated worktrees under `<git-common-dir>/sluice/worktrees/<id>` on branch `sluice/<id>`.
   - Enforces `FileMask`, creates `--no-verify` checkpoint commits, and validates every reviewer `Finding{Path, Line, Quote}` against all files in the worktree (changed files and unchanged callers alike) inside a traversal-safe `os.Root`.
6. **`Verifier` (`internal/verify`):**
   - Runs each command in `Config.Verify` sequentially without a shell, killing the entire Unix process group (`Setpgid: true`) on timeout and capturing the last 16 KB of combined output.

---

## 6. Designed-In Growth Seams

The abstractions above are deliberately shaped so two major capabilities drop in later without modifying `Engine.Step` or the four consumer interfaces:

1. **Backpressured Task Queue / Board Runner (`enqueue`, `tick`, `board`, `feedback`):**
   - Because every run already begins at `StatusQueued` in `<git-common-dir>/sluice/runs/<id>/run.json`, adding an asynchronous queue later requires only:
     - `sluice enqueue`: validate and save a `Run` in `StatusQueued` without stepping it.
     - `sluice tick`: check `count(needs_human) < max_needs_human`, load the oldest `StatusQueued` run, and run the existing `Engine.Step` loop.
     - `sluice feedback <id> "<note>"`: append human review notes to `Run`, increment budget by 1, set `StatusWriting`, and step.
2. **Test-vs-Implementation Role Split (`TestOnlyMask` → `ImplOnlyMask`):**
   - Because every agent invocation already takes a `TurnSpec` with a `FileMask`, dividing test authoring from production coding requires no new adapter interfaces:
     - `TestOnlyMask`: `Allow: ["**/*_test.go", "**/testdata/**"]`, `Deny: protected`
     - `ImplOnlyMask`: `Allow: allowed`, `Deny: append(protected, "**/*_test.go")`
   - An optional `test-first` workflow simply runs a test-authoring state before `writing`, making it physically impossible for the implementation agent to weaken or delete the tests to force a green floor.

---

## 7. Rejected Approaches (Do Not Re-Propose)

1. **Gate-only post-commit CLI (`sluice check` without worker orchestration):**
   - *Why rejected:* Leaving out task dispatch, writer spawning, steering, worktree isolation, and retry loops turned `sluice` into a passive post-commit linter assuming someone already ran an agent manually. A harness that only runs after a commit exists cannot steer code while it is written or automatically feed failures back into a repair turn.
2. **The 64 KB blind diff packet (`Tools: nil` over 3-line unified diff hunks):**
   - *Why rejected:* Capping review input to 64 KB of `git diff --unified=3` excerpts with zero ability to read the repository starved the reviewer of full files, unchanged callers and callees, interface contracts in sibling packages, and repository invariants — blinding it to cross-file dead wiring and broken contracts. `sluice` instead runs the cross-vendor reviewer directly inside the worktree under a read-only `ReviewerMask`.
