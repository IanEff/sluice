# sluice: Operational Diagrams (State Machine, Turn Loop & Boundaries)

Operational views matching `internal/orchestrator/engine.go`, `internal/workspace/{git,citations}.go`, `internal/verify/floor.go`, and `cmd/sluice/main.go`.

---

## 1. Run State Machine, Halt Kinds & CLI Exit Codes

`Engine.Step` advances a `Run` by one transition in memory; `Engine.RunUntilStop` flushes `<git-common-dir>/sluice/runs/<id>/run.json` atomically after every step. Expected agent, verify, mask, and verdict failures record `StatusHalted` with `LastStage` and `HaltKind` rather than returning an unhandled Go error, so every failure state is persisted and inspectable via `sluice status <id>`.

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
    writing --> halted_code : Writer touched denied path (git reset --hard + clean -fd)<br/>OR produced empty diff (newSHA == BaseSHA)
    writing --> halted_infra : Writer subprocess error / non-zero exit / timeout<br/>(LastStage = writing)

    verifying --> reviewing : All Config.Verify commands exit 0
    verifying --> writing : Command failed or timed out AND Attempt < MaxAttempts<br/>(Attempt++, 0 reviewer tokens spent)
    verifying --> halted_code : Command failed at Attempt == MaxAttempts
    verifying --> halted_infra : Verify binary missing / exec error (LastStage = verifying)

    reviewing --> needs_human : Verdict == approve AND 0 kept blocking findings<br/>(occupies 1 backpressure slot, Exit 0)
    reviewing --> writing : Verdict == revise with >=1 kept blocking finding<br/>AND Attempt < MaxAttempts (Attempt++)
    reviewing --> halted_code : Reviewer mutated any file (ReviewerMask violation)<br/>OR blocking finding at Attempt == MaxAttempts
    reviewing --> halted_infra : Reviewer crash / timeout / invalid JSON /<br/>revise with 0 surviving citations after os.OpenRoot check<br/>(LastStage = reviewing)

    state "halted (HaltKind = code → Exit 1)" as halted_code
    state "halted (HaltKind = infra → Exit 2)" as halted_infra
    state "needs_human (Exit 0, holds slot)" as needs_human

    halted_infra --> queued : sluice resume (LastStage == queued)
    halted_infra --> writing : sluice resume (LastStage == writing; ResetTo HeadSHA)
    halted_infra --> verifying : sluice resume (LastStage == verifying)
    halted_infra --> reviewing : sluice resume (LastStage == reviewing)
    halted_code --> writing : sluice resume (when LastStage == writing)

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
    participant Floor as internal/verify<br/>(Setpgid Floor)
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
        R-->>CLI: stdout JSON {verdict: "approve", findings: [line 5 valid, line 99 bogus]}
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

## 3. Defense-in-Depth Boundary Around Agent Subprocesses

Every agent turn passes through four concentric checks, all wired on `main`. Layers 1 and 2 also wrap each `verify` command, with the network cut to loopback.

```mermaid
flowchart LR
    subgraph L1["1. Env Scrubbing (agent/env.go, sandbox/scratch.go)"]
        e1["Strip foreign vendor API keys &amp; SSH_AUTH_SOCK<br/>Force GIT_CONFIG_NOSYSTEM=1 &amp; GIT_TERMINAL_PROMPT=0<br/>HOME, TMPDIR, GOCACHE -> per-turn scratch"]
    end

    subgraph L2["2. Kernel Sandbox (internal/sandbox)"]
        e2["macOS sandbox-exec / Linux bwrap<br/>Writer: deny writes to .git, .github, sluice.toml<br/>Reviewer &amp; verify: deny all worktree writes<br/>All: hide ~/.ssh, ~/.aws, vendor logins, keychains;<br/>no Docker / ssh-agent sockets"]
    end

    subgraph L3["3. Git Porcelain Gate (Wired: workspace/git.go)"]
        e3["git status --porcelain=v1 -z -uall<br/>Checks both paths on R/C renames against FileMask<br/>Any violation -> git reset --hard HEAD &amp; git clean -fdx<br/>Gitignored leftovers -> git clean -fdX<br/>Clean writer turn -> git commit --no-verify"]
    end

    subgraph L4["4. Fail-Closed Verdict &amp; Citations (Wired: verdict.go + citations.go)"]
        e4["ParseReviewVerdict: strict JSON, no approve+blocking,<br/>no revise without blocking finding.<br/>VerifyFindings: os.OpenRoot worktree confinement;<br/>drops missing_file, line_oob, quote_mismatch.<br/>Revise with 0 kept blocking findings -> HaltInfra (Exit 2)."]
    end

    L1 --> L2 --> L3 --> L4

    classDef wired fill:#ebfbee,stroke:#2f9e44,color:#1e1e1e;
    class L1,L2,L3,L4 wired;
```

---

## 4. On-Disk Repository & Common-Dir Layout

`sluice` keeps all scratch checkouts and state records inside `<git-common-dir>/sluice/` so the operator's primary working tree and index are never dirtied during a run.

```mermaid
flowchart LR
    subgraph checkout["Operator Working Tree ({repoRoot})"]
        toml["sluice.toml<br/>verify, writer, reviewer,<br/>protected_paths, caps"]
        agents["AGENTS.md &amp; steering_files<br/>read via OpenDirFS"]
        head["Active checkout (untouched by sluice)"]
    end

    subgraph commondir["Shared Git Directory ({git-common-dir})"]
        refs["refs/heads/sluice/{id}<br/>checkpoint commits:<br/>sluice({id}): attempt 1..N"]

        subgraph sdir["sluice/"]
            runs["runs/{id}/run.json<br/>atomic run-*.json.tmp -> rename<br/>SchemaVersion 1, Attempts[], NotChecked[]"]
            wt["worktrees/{id}/<br/>isolated linked git worktree<br/>removed on sluice land / drop"]
        end
    end

    toml -->|"config.LoadConfig"| runs
    wt -->|"FinalizeTurn commits"| refs
    agents -->|"LoadSteeringDocs"| wt
```
