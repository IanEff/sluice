# sluice: Operational Diagrams (State Machine, Turn Loop & Boundaries)

Operational views matching `internal/orchestrator/engine.go`, `internal/workspace/{git,citations}.go`, `internal/verify/floor.go`, and `cmd/sluice/main.go`.

---

## 1. Run State Machine, Halt Kinds & CLI Exit Codes

`Engine.Step` advances a `Run` by one transition in memory; `Engine.RunUntilStop` flushes `<git-common-dir>/sluice/runs/<id>/run.json` atomically after every step. Expected agent, verify, mask, and verdict failures record `StatusHalted` with `LastStage` and `HaltKind` rather than returning an unhandled Go error, so a saved halt is inspectable via `sluice status <id>`. This is the current loop, not the [planned baseline and evaluation sequence](../evaluation.md#evaluation-sequence). A crash or save error can leave effects ahead of `run.json`; see the [recovery matrix](../evaluation.md#recovery-matrix-b2).

```mermaid
stateDiagram-v2
    [*] --> Preflight : sluice run -task task.toml

    state "Pre-flight Gate (Engine.StartNew)" as Preflight
    Preflight --> RefusedExit2 : Bad TOML / unknown key / unpinned model (*-latest) /<br/>same vendor / duplicate active ID /<br/>needs_human >= max_needs_human (default 2)
    Preflight --> queued : Validated & saved run.json

    state "Refused Before Worktree (Exit 2)" as RefusedExit2
    RefusedExit2 --> [*]

    queued --> writing : Workspace.Provision worktree on sluice/{id}<br/>(BaseSHA = HeadSHA, Attempt = 1)
    queued --> halted_infra : git worktree provision error (LastStage = queued)

    writing --> verifying : Writer exits 0 + FinalizeTurn FileMask OK +<br/>non-empty checkpoint commit sluice({id}) attempt N
    writing --> halted_code : Writer touched denied path (git reset --hard + clean -fd)<br/>OR produced no change since the turn's starting checkpoint<br/>OR timed out at Attempt == MaxAttempts
    writing --> writing : Writer timed out after starting AND Attempt < MaxAttempts<br/>(edits discarded, Attempt++)
    writing --> halted_infra : Writer never started / non-zero exit / subprocess error<br/>(LastStage = writing)

    verifying --> reviewing : All Config.Verify commands exit 0
    verifying --> writing : Command ran and failed, or ran past the deadline,<br/>AND Attempt < MaxAttempts (Attempt++, 0 reviewer tokens spent)
    verifying --> halted_code : Command failed at Attempt == MaxAttempts
    verifying --> halted_infra : A command could not start: sandbox setup failed,<br/>binary missing inside the sandbox (LastStage = verifying)

    reviewing --> needs_human : Verdict == approve AND access == sufficient<br/>AND 0 kept blocking findings<br/>(occupies 1 backpressure slot, Exit 0)
    reviewing --> writing : Verdict == revise with >=1 kept blocking finding<br/>AND access == sufficient AND Attempt < MaxAttempts (Attempt++)
    reviewing --> halted_code : Reviewer mutated any file (ReviewerMask violation)<br/>OR blocking finding at Attempt == MaxAttempts
    reviewing --> halted_infra : Reviewer crash / timeout / invalid JSON /<br/>revise with 0 surviving citations after os.OpenRoot check /<br/>access == insufficient, whatever the verdict<br/>(LastStage = reviewing)

    state "halted (HaltKind = code → Exit 1)" as halted_code
    state "halted (HaltKind = infra → Exit 2)" as halted_infra
    state "needs_human (Exit 0, holds slot)" as needs_human

    halted_infra --> queued : sluice resume (LastStage == queued)
    halted_infra --> writing : sluice resume (LastStage == writing; ResetTo HeadSHA)
    halted_infra --> verifying : sluice resume (LastStage == verifying)
    halted_infra --> reviewing : sluice resume (LastStage == reviewing)

    needs_human --> landed : sluice land {id}<br/>(removes worktree, keeps branch sluice/{id}, frees slot)
    needs_human --> dropped : sluice drop {id}<br/>(removes worktree + deletes branch sluice/{id}, frees slot)
    halted_code --> dropped : sluice drop {id}
    halted_infra --> dropped : sluice drop {id}

    landed --> [*]
    dropped --> [*]
```

---

## 2. Two-Attempt Repair & Citation-Filtering Sequence

Traces what happens on disk and across subprocesses during a concrete two-attempt run (such as `testdata/demo/init-playground.sh`'s `fix-add` task, where Attempt 1 fails `go test`, Attempt 2 repairs the bug, and `VerifyFindings` drops a hallucinated line citation from the review).

```mermaid
sequenceDiagram
    autonumber
    actor Op as Operator
    participant CLI as cmd/sluice + Engine
    participant Store as internal/store<br/>(run.json)
    participant WS as internal/workspace<br/>(git + os.OpenRoot)
    participant W as Writer CLI<br/>(WriterMask)
    participant Floor as internal/verify<br/>(verify floor)
    participant R as Reviewer CLI<br/>(ReviewerMask)

    Op->>CLI: sluice run -task fix-add.toml
    CLI->>Store: List() -> check active ID & needs_human < max_needs_human
    CLI->>Store: Save(status=queued)
    CLI->>WS: Provision("fix-add", "main")
    WS-->>CLI: worktrees/fix-add on sluice/fix-add @ baseSHA
    CLI->>Store: Save(status=writing, attempt=1)

    rect rgb(245, 243, 255)
        Note over CLI,Floor: Attempt 1 — Fails deterministic floor (0 reviewer tokens)
        CLI->>WS: ResetTo(baseSHA) + LoadSteeringDocs(AGENTS.md, ...)
        CLI->>W: Invoke(stdin=WriterPrompt, attempt=1)
        W->>WS: Edits calc.go (buggy)
        W-->>CLI: exit 0
        CLI->>WS: FinalizeTurn(WriterMask, "sluice(fix-add): attempt 1")
        WS-->>CLI: commit sha1, changed=["calc.go"], violations=[]
        CLI->>Store: Save(status=verifying, head=sha1)
        CLI->>Floor: RunFloor([["go","test","./..."]])
        Floor-->>CLI: Green=false, OutputTail="--- FAIL: TestAdd..."
        CLI->>Store: Save(status=writing, attempt=2)
    end

    rect rgb(235, 251, 238)
        Note over CLI,R: Attempt 2 — Steered repair, cross-vendor review & citation check
        CLI->>WS: ResetTo(sha1) + LoadSteeringDocs
        CLI->>W: Invoke(stdin=WriterPrompt + REPAIR REQUIRED OutputTail, attempt=2)
        W->>WS: Fixes calc.go
        W-->>CLI: exit 0
        CLI->>WS: FinalizeTurn(WriterMask, "sluice(fix-add): attempt 2")
        WS-->>CLI: commit sha2, changed=["calc.go"], violations=[]
        CLI->>Store: Save(status=verifying, head=sha2)
        CLI->>Floor: RunFloor([["go","test","./..."]])
        Floor-->>CLI: Green=true
        CLI->>Store: Save(status=reviewing)

        CLI->>R: Invoke(stdin=ReviewerPrompt baseSHA..sha2, ReviewerMask)
        R->>WS: Reads git diff & full worktree files
        R-->>CLI: stdout JSON {verdict: "approve", access: "sufficient", findings: [line 5 valid, line 99 bogus]}
        CLI->>WS: FinalizeTurn(ReviewerMask, "") -> confirms 0 files mutated
        CLI->>CLI: ParseReviewVerdict(stdout) -> strict JSON & contradictory-verdict check
        CLI->>WS: VerifyFindings(os.OpenRoot, findings)
        WS-->>CLI: Kept=[line 5], Dropped=[{line 99, reason: line_oob}]
        CLI->>Store: Save(status=needs_human)
    end

    CLI-->>Op: Exit 0 — "[fix-add] needs_human ready on branch sluice/fix-add @ sha2"
    Op->>CLI: sluice land fix-add
    CLI->>WS: Remove(worktreeDir, deleteBranch=false)
    CLI->>Store: Save(status=landed)
```

---

## 3. What each decision establishes

```mermaid
flowchart TD
    T[Task scope and repository rules] --> W[Steer writer]
    P[Role-specific execution policy] --> W
    W --> G[Check resulting Git changes against FileMask]
    T --> G
    G -->|Accepted checkpoint| F[Repository checks]
    P --> F
    F -->|Green| R[Independent review]
    P --> R
    R --> C[Check verdict and citation locations]
    C -->|Approval with no kept blockers| H[Human decision]
```

The backend constrains execution; the workspace decides which resulting changes can be committed. A verified citation locates a quote, not proof that the reviewer understood the change. The [target evidence record](../evaluation.md#durable-evidence-and-compatibility-a3-b1-c4) must also show which checks actually started, what failed and which SHA was reviewed.

---

## 4. On-Disk Repository, Common-Dir & State Layout

`sluice` keeps run records inside `<git-common-dir>/sluice/runs/` and linked checkouts outside `.git` under `$XDG_STATE_HOME/sluice/worktrees/<repo>-<hash>/` (default `~/.local/state/sluice/worktrees/<repo>-<hash>/`). The operator's primary working tree and index stay untouched, and no checked-out file sits under a `.git` path component. `<hash>` covers the common directory path and the random ID in `<git-common-dir>/sluice/repo-id`.

```mermaid
flowchart LR
    subgraph checkout["Operator Working Tree ({repoRoot})"]
        toml["sluice.toml<br/>verify, writer, reviewer,<br/>protected_paths, caps"]
        agents["AGENTS.md &amp; steering_files<br/>read via OpenDirFS"]
        head["Active checkout (untouched by sluice)"]
    end

    subgraph commondir["Shared Git Directory ({git-common-dir})"]
        refs["refs/heads/sluice/{id}<br/>checkpoint commits:<br/>sluice({id}): attempt 1..N"]
        runs["sluice/runs/{id}/run.json<br/>atomic run-*.json.tmp -> rename<br/>schema 2: Attempts[] with Execution per turn and check,<br/>HaltCategory, NotChecked[]"]
    end

    subgraph statedir["State Directory ($XDG_STATE_HOME/sluice, default ~/.local/state/sluice)"]
        wt["worktrees/{repo}-{hash}/{id}/<br/>isolated linked git worktree<br/>removed on sluice land / drop"]
    end

    toml -->|"config.LoadConfig"| runs
    wt -->|"FinalizeTurn commits"| refs
    agents -->|"LoadSteeringDocs"| wt
```
