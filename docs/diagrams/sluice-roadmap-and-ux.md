# sluice: Operator Workflow, Parallelization & Staged Roadmap

Today `sluice` executes the bottom half of an orchestrator: one hand-authored `task.toml` drives one blocking `sluice run` process inside one linked git worktree (`sluice/<id>`). Everything above `task.toml` — turning a rough prompt into a spec, splitting work into non-overlapping file boundaries, running sibling tasks concurrently, and rebasing in-flight branches when a sibling lands — is still done by the human at the keyboard.

This document maps the operator experience today against the staged path from `v0.1` (one hardened worker cell) through `v0.2` (deterministic wave dispatch and sibling rebase) to `v0.3` (read-only spec and wave decomposition via `sluice plan`), along with the concurrency seams already built into `FileMask` and `Engine.Step`.

---

## 1. Operator Experience: Today (`v0.1`) vs. Target (`v0.2`–`v0.3`)

In `v0.1`, the operator does all decomposition up front and dispatches one TOML file per terminal. By `v0.3`, the operator starts from a goal string, reviews and edits an explicit wave plan (`plan.toml`) at a hard human checkpoint, and hands parallel execution and rebase checks to `sluice`.

```mermaid
flowchart TB
    subgraph Today["Today on main (v0.1 single-task pipe)"]
        direction TB
        T1["1. Operator decomposes feature by hand\nand writes task.toml (id, goal, allowed_paths)"]
        T2["2. Operator runs: sluice run -task task.toml\n(1 foreground process, 1 worktree)"]
        T3["3. Engine.RunUntilStop:\nwrite (WriterMask) -> verify (0 tokens) -> cross-vendor review"]
        T4["4. Stops at needs_human (cap: max_needs_human = 2)\nOperator inspects sluice status <id>, merges sluice/<id>, runs sluice land <id>"]
        T1 --> T2 --> T3 --> T4
    end

    subgraph Target["Planned workflow (v0.2 wave runner + v0.3 sluice plan)"]
        direction TB
        P1["1. Operator runs: sluice plan 'add webhook retry queue'\nRead-only Architect (ReviewerMask) inspects repo + AGENTS.md"]
        P2["2. Architect emits short spec + plan.toml\nStatic check verifies each wave has disjoint AllowedPaths"]
        P3["3. HUMAN SPEC CHECKPOINT\nOperator edits or approves plan.toml (scope never auto-launches)"]
        P4["4. Operator runs: sluice up -plan plan.toml\nWave 1 (shared types) runs serially -> lands on base_branch"]
        P5["5. Wave 2 fans out K parallel workers across disjoint packages\n(flock-guarded RunStore, bounded by max_parallel & max_needs_human)"]
        P6["6. As sibling branches land on base_branch,\nremaining branches auto-rebase and re-run Config.Verify (0 tokens)"]
        P1 --> P2 --> P3 --> P4 --> P5 --> P6
    end

    classDef wired fill:#ebfbee,stroke:#2f9e44,color:#1e1e1e;
    classDef planned stroke-dasharray: 5 5,fill:#fff9db,stroke:#e67700,color:#1e1e1e;
    classDef human fill:#e7f5ff,stroke:#1971c2,stroke-width:2px,color:#1e1e1e;
    class T1,T2,T3,T4 wired;
    class P1,P2,P4,P5,P6 planned;
    class P3 human;
```

---

## 2. Developer Terminal Sequence Across a Two-Wave Feature (`v0.2` + `v0.3`)

Planned end-to-end interaction once `sluice plan` (`v0.3`) feeds the `v0.2` wave runner. Notice where the human sits: at **spec approval** (before writer tokens are spent) and at **branch landing** (paced by `max_needs_human`), never babysitting retries or manual worktree rebases in between.

```mermaid
sequenceDiagram
    autonumber
    actor Dev as Developer
    participant CLI as sluice CLI
    participant Arch as Architect CLI (ReviewerMask: read-only)
    participant Pool as Wave Dispatcher (flock + worker pool)
    participant WA as Worker A (sluice/store-idx)
    participant WB as Worker B (sluice/cli-flags)
    participant Floor as Verify Floor (Setpgid, 0 tokens)

    Dev->>CLI: sluice plan "add indexed run lookup and status filter flag"
    CLI->>Arch: Invoke read-only in repo (AGENTS.md + steering_files)
    Arch-->>CLI: Spec + plan.toml (Wave 1: orchestrator port, Wave 2: store || cmd)
    CLI->>CLI: Validate Task IDs + assert Wave 2 AllowedPaths are disjoint
    CLI-->>Dev: Wrote plan.toml (2 waves, 3 tasks). Review before dispatch.

    Note over Dev,CLI: Human checkpoint — developer edits/approves scope & globs
    Dev->>CLI: sluice up -plan plan.toml

    rect rgb(235, 251, 238)
        Note over Pool,Floor: Wave 1 (Serial Foundation) — internal/orchestrator/**
        Pool->>Floor: Run single-task write -> verify -> cross-vendor review
        Floor-->>Dev: [orch-port] needs_human on sluice/orch-port
        Dev->>CLI: git merge sluice/orch-port && sluice land orch-port
    end

    rect rgb(255, 249, 219)
        Note over Pool,Floor: Wave 2 (Parallel Fan-Out) — disjoint FileMasks from updated main
        par internal/store/**
            Pool->>WA: Engine.RunUntilStop (Writer -> Verify -> Review)
            WA-->>Pool: [store-idx] needs_human @ shaA
        and cmd/sluice/**
            Pool->>WB: Engine.RunUntilStop (Writer -> Verify -> Review)
            WB-->>Pool: [cli-flags] needs_human @ shaB
        end
    end

    Dev->>CLI: git merge sluice/store-idx && sluice land store-idx
    CLI->>WB: Rebase sluice/cli-flags onto new main HEAD
    CLI->>Floor: Re-run Config.Verify on rebased sluice/cli-flags (0 tokens)
    Floor-->>Dev: [cli-flags] rebase clean & verify green — ready to merge
```

---

## 3. Four Places Parallelization Plugs Into Existing Seams

Because `internal/orchestrator` already models every subprocess turn as `TurnSpec{Role, Pin, WorktreeDir, Prompt, Mask, Timeout}` (`internal/orchestrator/ports.go`) and commits a clean git checkpoint before verification and review (`internal/workspace/git.go`), concurrency drops in along four axes without redesigning `Engine.Step`:

```mermaid
flowchart TB
    subgraph Axis1["1. Horizontal Task Waves (v0.2 — across worktrees)"]
        W_A["Worktree A: sluice/task-a\nWriterMask: internal/store/**"]
        W_B["Worktree B: sluice/task-b\nWriterMask: internal/verify/**"]
        W_C["Worktree C: sluice/task-c\nWriterMask: internal/config/**"]
    end

    subgraph Axis2["2. Multi-Vendor Review Quorum (future — inside one worktree)"]
        Head["Clean Checkpoint Commit (HeadSHA)\nWorktree is immutable under ReviewerMask"]
        Rev1["Reviewer 1 (codex)\nReviewerMask: Allow = nil"]
        Rev2["Reviewer 2 (gemini)\nReviewerMask: Allow = nil"]
        MergeV["Citation Union (VerifyFindings)\nAny surviving blocking finding -> revise"]
        Head --> Rev1 --> MergeV
        Head --> Rev2 --> MergeV
    end

    subgraph Axis3["3. Top-of-Funnel Recon Scouts (v0.3 — sluice plan)"]
        S1["Read-only Scout A (ReviewerMask)\nInspects domain & interfaces"]
        S2["Read-only Scout B (ReviewerMask)\nInspects callers, tests & build rules"]
        PlanOut["Planner synthesizes waves in plan.toml"]
        S1 --> PlanOut
        S2 --> PlanOut
    end

    subgraph Axis4["4. Split Test vs. Implementation Passes (mask.go wired today)"]
        TM["Test Writer Turn\nTestOnlyMask: **/*_test.go, **/testdata/**"]
        IM["Implementation Writer Turn\nImplOnlyMask: allowed_paths minus **/*_test.go"]
        TM -->|"Impl agent cannot weaken tests"| IM
    end

    classDef wired fill:#ebfbee,stroke:#2f9e44,color:#1e1e1e;
    classDef planned stroke-dasharray: 5 5,fill:#fff9db,stroke:#e67700,color:#1e1e1e;
    class TM,IM wired;
    class W_A,W_B,W_C,Head,Rev1,Rev2,MergeV,S1,S2,PlanOut planned;
```

| Axis | Shared state | What prevents collisions | Prior-art provenance |
|---|---|---|---|
| **1. Disjoint-`FileMask` Task Waves (`v0.2`)** | Separate worktrees (`<git-common-dir>/sluice/worktrees/<id>`); shared `runs/` directory | Static check rejects overlapping `AllowedPaths` within a wave; `flock` serializes `RunStore` backpressure checks; post-land rebase re-runs `Config.Verify` | `kojah/gohawk` bans parallel writers unless non-overlapping ownership is assigned first |
| **2. Multi-Vendor Review Quorum (future)** | One clean worktree at `HeadSHA` | `ReviewerMask()` permits zero file writes (`Allow: nil`), reinforced by OS kernel read-only mounts (`sandbox-exec` / `bwrap`); findings merge through `VerifyFindings` | `leftshiftlabs/anastro` gates cards until `N` distinct non-author approvals arrive, failing closed on missing verdicts |
| **3. Parallel Plan Recon (`v0.3`)** | Primary checkout or snapshot worktree at `BaseSHA` | Every scout turn runs under `ReviewerMask()` (`Allow: nil`); only `sluice` writes `plan.toml` | `kojah/gohawk` keeps helper/audit agents read-only while one coordinator assigns slices |
| **4. `TestOnlyMask` → `ImplOnlyMask` Split (masks wired today)** | Sequential passes (or pipelined across packages) on `sluice/<id>` | `TestOnlyMask` (`internal/orchestrator/mask.go`) restricts writes to `**/*_test.go` and `**/testdata/**`; `ImplOnlyMask` puts `**/*_test.go` in `Deny` | Prevents an implementation retry from deleting or loosening a failing test to turn the floor green |

---

## 4. Staged Delivery Order (`v0.1` → `v0.2` → `v0.3`)

Building the parallel wave runner (`v0.2`) before the LLM planner (`v0.3`) ensures the planner targets a validated intermediate representation (`plan.toml`) whose disjoint-glob rules, `flock` backpressure, and rebase mechanics are already tested offline under `go test -race` with `FakeCLI`.

```mermaid
flowchart LR
    Done["Wired on main today\n(v0.1 Steps 0-6)\nEngine.Step, FileMask,\nSetpgid verify floor,\nos.OpenRoot citations,\nFakeCLI & CLI verbs"]
    S7["Finish v0.1 (Step 7 + CI)\nclaude/codex/gemini adapters,\ncross-vendor env scrubbing,\nsandbox-exec / bwrap,\narchitecture_test.go,\npersisted agent turn logs"]
    V2["v0.2 — Wave Runner & Rebase Bus\nplan.toml [[waves]] schema,\ndisjoint FileMask validator,\nflock RunStore admission,\nK-worker WaitGroup.Go pool,\nsibling rebase + 0-token verify,\ninline sluice run flags"]
    V3["v0.3 — sluice plan\nRead-only Architect turn\n(ReviewerMask),\nrepo recon -> spec + plan.toml,\nhuman approval checkpoint\nbefore v0.2 dispatch"]

    Done --> S7 --> V2 --> V3

    classDef wired fill:#ebfbee,stroke:#2f9e44,color:#1e1e1e;
    classDef next fill:#e7f5ff,stroke:#1971c2,color:#1e1e1e;
    classDef planned stroke-dasharray: 5 5,fill:#fff9db,stroke:#e67700,color:#1e1e1e;
    class Done wired;
    class S7 next;
    class V2,V3 planned;
```

### Illustrative `plan.toml` target for `v0.2` / `v0.3` (planned — not decoded today)

```toml
# Planned v0.2 wave manifest (illustrative; not yet wired in internal/config)
id          = "indexed-status-filter"
base_branch = "main"

# Wave 1 lands shared interfaces before Wave 2 fans out.
[[waves]]
name = "orchestrator-filter-contract"

  [[waves.tasks]]
  id            = "orch-filter-types"
  goal          = "Add StatusFilter predicate to internal/orchestrator RunStore.List options."
  allowed_paths = ["internal/orchestrator/**"]

# Wave 2 runs concurrently: sluice verifies AllowedPaths do not overlap before spawning workers.
[[waves]]
name = "leaf-adapters-and-cli"

  [[waves.tasks]]
  id            = "store-filter"
  goal          = "Implement StatusFilter matching in store.Store.List with table tests."
  allowed_paths = ["internal/store/**"]

  [[waves.tasks]]
  id            = "cli-status-flag"
  goal          = "Wire -status flag on `sluice status` and document it in `sluice help status`."
  allowed_paths = ["cmd/sluice/**"]
```

### Why unattended backlog selection stays out of scope

`cyberwitchery/cwl-agents` (`heartbeat_prompt.md` picking three topics on a 2–2.5 hour cron) proved that an automated top-of-funnel topic picker can generate 235 pull requests in a month and still require an open-PR freeze once human review falls behind. `MaterializeInc/materialize` bars agents from cutting scope or making product defaults on their own, and `blinker` shipped 220 commits in eight days from an 81-line human-written design commit. `sluice` therefore stops `v0.3` (`sluice plan`) at an explicit human spec and `plan.toml` checkpoint rather than running an autonomous issue-picking daemon.
