# sluice: C4 Architecture Diagrams (Level 1 & Level 2)

Top-level C4 diagrams for `sluice` as a vendor-neutral coding-agent orchestrator written in Go.

---

## C4 Level 1 · System Context

Shows how the developer interacts with `sluice` and which external systems `sluice` coordinates.

```mermaid
flowchart TB
    dev["Developer<br/>[Person]<br/>Authors sluice.toml &amp; task.toml;<br/>reviews &amp; merges sluice/&lt;id&gt; branches"]

    sluice["sluice<br/>[Software System: Go 1.27 CLI]<br/>Vendor-neutral coding-agent orchestrator.<br/>Steers writers, enforces FileMask &amp; test floor,<br/>runs cross-vendor read-only review, tracks run.json."]

    git["Git Repository<br/>[External System]<br/>Isolated git worktrees,<br/>sluice/* branches &amp; diffs"]
    sandbox["OS Kernel Sandbox<br/>[External System: bwrap / sandbox-exec]<br/>Write-protects .git, .github,<br/>and host secrets"]
    writer["Writer Vendor CLI<br/>[External System: Claude / Codex / Gemini / Local]<br/>Edits code inside worktree<br/>under WriterMask"]
    verify["Build &amp; Test Toolchain<br/>[External System: go test / linters]<br/>Deterministic 0-token<br/>verification floor"]
    reviewer["Reviewer Vendor CLI<br/>[External System: Different Vendor]<br/>Read-only full-repo inspection;<br/>returns structured JSON verdict"]

    dev -->|"Runs sluice run / status / resume / drop"| sluice
    sluice -->|"Provisions worktrees, checkpoints &amp; diffs"| git
    sluice -->|"Wraps child CLI processes"| sandbox
    sluice -->|"Spawns steered writer turns (pinned model)"| writer
    sluice -->|"Runs unpiped verify commands (Setpgid)"| verify
    sluice -->|"Spawns fresh read-only review (pinned model)"| reviewer
```

---

## C4 Level 2 · Container & Package Boundaries

Zooms inside the single `sluice` Go binary, separating the pure stdlib orchestration core from its four thin I/O leaf adapters.

```mermaid
flowchart TB
    subgraph sluice_bin["System Boundary: sluice [Go 1.27 Binary]"]
        cmd["cmd/sluice<br/>[Container: CLI Composition Root]<br/>Parses flags, wires adapters,<br/>maps outcomes to exit codes 0 / 1 / 2"]

        orch["internal/orchestrator<br/>[Container: Pure Stdlib Core]<br/>Config, Task, FileMask, Run,<br/>Engine.Step(), ParseReviewVerdict;<br/>defines all 4 consumer interfaces"]

        store["internal/store<br/>[Container: RunStore Adapter]<br/>Atomic JSON save/load (.tmp + rename)<br/>&amp; needs_human backpressure count"]

        ws["internal/workspace<br/>[Container: Workspace Adapter]<br/>git worktree lifecycle, FileMask check &amp; revert,<br/>checkpoint commits, full-repo citation check"]

        ver["internal/verify<br/>[Container: Verifier Adapter]<br/>Unpiped os/exec verify commands,<br/>Setpgid process-group kill, 16 KB output tail"]

        agent["internal/agent<br/>[Container: VendorCLI Adapters]<br/>claude, codex, gemini, fake subprocess runners;<br/>cross-vendor env scrubbing &amp; OS sandbox wrap"]
    end

    fs[".git/sluice/ &amp; Worktrees<br/>[Filesystem]<br/>runs/&lt;id&gt;/run.json + sluice/&lt;id&gt; branches"]
    procs["Sandboxed Subprocesses<br/>[OS Processes]<br/>bwrap / sandbox-exec wrapping CLIs &amp; tests"]

    cmd -->|"Calls Engine.Step &amp; Store"| orch
    orch -.->|"RunStore port"| store
    orch -.->|"Workspace port"| ws
    orch -.->|"Verifier port"| ver
    orch -.->|"VendorCLI port"| agent

    store -->|"Atomic JSON I/O"| fs
    ws -->|"git CLI &amp; worktree files"| fs
    ver -->|"os/exec (Setpgid)"| procs
    agent -->|"os/exec (scrubbed env)"| procs
```

### Growth Seams Built into Level 2
- **Backpressured Queue (`enqueue`, `tick`, `board`):** Reads and writes the exact same `internal/store` `run.json` files (`queued → writing → verifying → reviewing → needs_human | halted`) with zero changes to `internal/orchestrator`.
- **Test-vs-Implementation Separation:** Runs a `TestOnlyMask` (`*_test.go`) turn ahead of an `ImplOnlyMask` (deny `*_test.go`) turn through the exact same `VendorCLI` and `Workspace.FinalizeTurn` ports.
