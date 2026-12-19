# sluice: C4 Architecture Diagrams (Level 1 & Level 2)

Levels 1 and 2 show the current CLI and default execution path. Wiring is not live support evidence; see the [support matrix](../evaluation.md#evidence-of-support). The final diagram shows the planned change in execution ownership.

---

## C4 Level 1 · System Context

`sluice` sits between the operator, the local git repository, the test toolchain, and external model CLIs. Agents edit files inside a provisioned worktree; `sluice` owns every git mutation, commit, reset, and branch deletion.

```mermaid
flowchart TB
    dev["Operator<br/>[Person]<br/>Authors sluice.toml &amp; task.toml;<br/>merges or drops sluice/{id} branches"]

    sluice["sluice<br/>[Go CLI]<br/>Dispatches tasks in isolated worktrees,<br/>enforces FileMask &amp; verify floor,<br/>verifies reviewer citations, persists run.json"]

    git["Local Git Repository &amp; XDG State<br/>[External System]<br/>$XDG_STATE_HOME/sluice/worktrees/{repo}-{hash}/{id},<br/>{git-common-dir}/sluice/runs/{id}/run.json, sluice/{id} branches"]

    verify["Verify Toolchain<br/>[External System: go test / linters]<br/>Sequential unpiped argv commands<br/>in Setpgid process groups (0 tokens)"]

    fake["Scripted Fake Agent<br/>[External Binary: vendor = fake]<br/>Deterministic offline writer &amp; reviewer<br/>driven via stdin + SLUICE_* env vars"]

    vendors["Live Vendor CLIs<br/>[claude / codex / agy]<br/>Pinned model versions;<br/>writer != reviewer vendor"]

    sandbox["OS Kernel Sandbox<br/>[sandbox-exec / bwrap]<br/>Role-specific process restrictions and scratch HOME<br/>Checkpoint scope checked separately by Git workspace"]

    dev -->|"sluice run | status | resume | land | drop | help"| sluice
    sluice -->|"git worktree add/remove, status -z,<br/>reset --hard, commit --no-verify"| git
    sluice -->|"exec argv (Setpgid, -pid SIGKILL, 16 KB tail)"| verify
    sluice -->|"stdin prompt + SLUICE_ROLE / ATTEMPT / MODEL"| fake
    sluice -->|"scrubbed env + pinned argv, inside sandbox"| vendors
    sluice -->|"wraps agent turns &amp; verify commands"| sandbox

```

---

## C4 Level 2 · Package & Port Boundaries

All domain state transitions live in `internal/orchestrator`, which imports only the Go standard library and defines the four narrow consumer interfaces (`RunStore`, `Workspace`, `Verifier`, `VendorCLI`). Leaf packages never import one another; `cmd/sluice` wires them together.

```mermaid
flowchart TB
    subgraph bin["sluice binary (Go 1.27.5)"]
        cmd["cmd/sluice<br/>[CLI Composition Root]<br/>Subcommands: run, status, resume, land, drop, help.<br/>Streams OnStep transitions; maps outcomes to exit 0 / 1 / 2."]

        cfg["internal/config<br/>[TOML Loader — BurntSushi/toml]<br/>ResolveConfigPath, DecodeConfig, DecodeTask.<br/>Rejects unknown keys via meta.Undecoded()."]

        orch["internal/orchestrator<br/>[Pure Stdlib Core — 0 third-party or os/exec imports]<br/>Config, Task, FileMask, LoadSteeringDocs,<br/>BuildWriterPrompt, BuildReviewerPrompt,<br/>ParseReviewVerdict, Run, Engine.Step.<br/>Defines RunStore, Workspace, Verifier, VendorCLI."]

        store["internal/store<br/>[RunStore Adapter]<br/>Store.Save / Load / List.<br/>Atomic run-*.json.tmp + os.Rename."]

        ws["internal/workspace<br/>[Workspace Adapter]<br/>Git.Provision, OpenDirFS, ResetTo,<br/>FinalizeTurn (-z porcelain + mask wipe/commit),<br/>VerifyFindings (os.OpenRoot), Remove."]

        ver["internal/verify<br/>[Verifier Adapter]<br/>Floor.RunFloor.<br/>Command order, shared deadline,<br/>16384-byte sliding tailBuffer,<br/>read-only policy with loopback-only network."]

        ag["internal/agent<br/>[VendorCLI Adapter]<br/>Router, FakeCLI, LiveCLI (claude, codex, agy).<br/>ScrubEnv, TurnPolicy, vendor login staging."]

        exe["internal/executor<br/>[Foundation]<br/>Host.Mode, Host.Run, RunTrampoline.<br/>Setpgid process groups, 2s WaitDelay,<br/>Outcome: setup / start / exited / deadline / canceled."]

        sbx["internal/sandbox<br/>[Stdlib Foundation]<br/>Policy -> Seatbelt profile or bwrap argv.<br/>Scratch HOME / TMPDIR / GOCACHE.<br/>No vendor or git knowledge."]
    end

    arch["internal/architecture<br/>[go test Conformance Suite]<br/>Asserts orchestrator is pure stdlib,<br/>leaves do not cross-import, no library os.Exit/panic."]

    disk["{git-common-dir}/sluice/runs/{id}/run.json &amp;<br/>$XDG_STATE_HOME/sluice/worktrees/{repo}-{hash}/{id}"]
    sub["Child Process Groups<br/>git, verify commands, vendor CLIs"]

    cmd -->|"Loads sluice.toml &amp; task.toml"| cfg
    cmd -->|"Constructs Engine &amp; calls StartNew / PrepareResume"| orch
    cfg -->|"Populates &amp; validates Config / Task"| orch

    orch -.->|"RunStore"| store
    orch -.->|"Workspace"| ws
    orch -.->|"Verifier"| ver
    orch -.->|"VendorCLI"| ag

    ag -->|"Request + Policy"| exe
    ver -->|"Request + Policy"| exe
    exe -->|"Wrap"| sbx
    arch -.->|"Inspects AST &amp; go list imports"| bin

    store -->|"0600 atomic JSON"| disk
    ws -->|"git -C + os.OpenRoot"| disk
    ws -->|"exec git"| sub
    exe -->|"exec trampoline -> verify argv or agent CLI"| sub

```

---

## Execution boundary

```mermaid
flowchart TD
    E[Pure engine] -->|Turn| A[Vendor adapter]
    E -->|Ordered checks| V[Verifier]
    A -->|Role and vendor requirements| X[Shared executor]
    V -->|Command and deadline| X
    X --> S[Backend policy and scratch]
    X --> P[Process group, killed after every command]
    X --> O[Execution facts and failure origin]
    O -->|Interpreted by the requesting adapter| E
```

The CLI wires one `executor.Host` into both adapters. The engine consumes domain results, not process handles or host paths for executables. Each adapter turns the executor's `Outcome` into an `orchestrator.Execution` for the run record. See [execution and failure attribution](../evaluation.md#execution-and-failure-attribution-a1a3).

## Package Ownership Ledger (current)

| Package | Owns | Refuses | Status |
|---|---|---|---|
| `cmd/sluice` | Flag parsing (`reorderFlags`), `OnStep` terminal progress, `status` tables, `land`/`drop` lifecycle, exit codes `0`/`1`/`2` | Domain state branching, direct `git` calls, or raw subprocess management | Wired |
| `internal/config` | `sluice.toml` lookup (`-config` → `<repo>/sluice.toml` → `<git-common-dir>/sluice/sluice.toml`) and strict TOML decoding | Unknown TOML keys (`meta.Undecoded()`), leaking `BurntSushi/toml` outside `internal/config` | Wired |
| `internal/orchestrator` | `Config`/`Task` validation, `FileMask` glob matching (`**`), steering prompt assembly, fail-closed `ParseReviewVerdict`, 8-status `Run` & `Engine.Step` | Third-party imports, `os/exec`, filesystem writes, unpinned models (`*-latest`, `opus`, `pro`, `""`), same-vendor review (unless `allow_same_vendor = true`) | Wired |
| `internal/store` | Persisting `<git-common-dir>/sluice/runs/<id>/run.json` (reads schema 1 and 2, writes 2) sorted by `CreatedAt` | In-place overwrites (always `CreateTemp` + `Close` + `Rename`), unknown JSON fields, path-separator IDs | Wired |
| `internal/verify` | Sequential execution of `Config.Verify` commands in `WorktreeDir` under a shared deadline and `16384`-byte `tailBuffer` | Shell interpolation (`sh -c`), counting a setup or start failure as a red check, spending model tokens | Wired |
| `internal/workspace` | Linked worktrees (`sluice/<id>`), NUL-delimited `git status --porcelain=v1 -z -uall` mask checks, `--no-verify` checkpoint commits, `os.OpenRoot` citation checks | Trimming leading porcelain status spaces, running untrusted repo git hooks, symlink/parent traversal out of `worktreeDir` | Wired |
| `internal/agent` | Routing `TurnSpec.Pin.Vendor` to `FakeCLI` or `LiveCLI`; per-vendor argv, env scrubbing, turn sandbox policy, and login staging | Unregistered vendor names, silent timeouts, bypass flags on an unconfined turn, keyring-only logins | Wired |
| `internal/executor` | Mode selection, trampoline start, process-group supervision, deadline and cancellation, `Outcome` | Vendor arguments, check order, reading a wrapper's exit status as the command's | Wired |
| `internal/sandbox` | Rendering a vendor-neutral `Policy` as a Seatbelt profile or `bwrap` argv; scratch runtime directories | Any internal import, vendor names, running a command unconfined when the backend is missing | Wired |
| `internal/architecture` | `go test` checks enforcing stdlib-only core, zero leaf cross-imports, and no library `os.Exit`/`panic` | Runtime overhead (test-only package) | Wired |
