# sluice: C4 Architecture Diagrams (Level 1 & Level 2)

System-context and package-boundary diagrams drawn from the compiled Go 1.27.5 tree (`cmd/sluice` and `internal/*`). Solid boxes and arrows run today on `main`; dashed boxes mark the remaining unwired adapters (`claude`/`codex`/`gemini` runners, environment scrubbing, OS kernel sandboxes, and AST conformance tests).

---

## C4 Level 1 · System Context

`sluice` sits between the operator, the local git repository, the test toolchain, and external model CLIs. Agents edit files inside a provisioned worktree; `sluice` owns every git mutation, commit, reset, and branch deletion.

```mermaid
flowchart TB
    dev["Operator<br/>[Person]<br/>Authors sluice.toml &amp; task.toml;<br/>merges or drops sluice/{id} branches"]

    sluice["sluice<br/>[Go 1.27.5 CLI]<br/>Dispatches tasks in isolated worktrees,<br/>enforces FileMask &amp; verify floor,<br/>verifies reviewer citations, persists run.json"]

    git["Local Git Repository<br/>[External System]<br/>{git-common-dir}/sluice/worktrees/{id},<br/>runs/{id}/run.json, sluice/{id} branches"]

    verify["Verify Toolchain<br/>[External System: go test / linters]<br/>Sequential unpiped argv commands<br/>in Setpgid process groups (0 tokens)"]

    fake["Scripted Fake Agent<br/>[External Binary: vendor = fake]<br/>Deterministic offline writer &amp; reviewer<br/>driven via stdin + SLUICE_* env vars"]

    vendors["Live Vendor CLIs<br/>[Planned: claude / codex / gemini]<br/>Pinned model versions;<br/>writer != reviewer vendor"]

    sandbox["OS Kernel Sandbox<br/>[Planned: sandbox-exec / bwrap]<br/>Enforces read-only review &amp;<br/>write-protected .git / .github / sluice.toml"]

    dev -->|"sluice run | status | resume | land | drop | help"| sluice
    sluice -->|"git worktree add/remove, status -z,<br/>reset --hard, commit --no-verify"| git
    sluice -->|"exec argv (Setpgid, -pid SIGKILL, 16 KB tail)"| verify
    sluice -->|"stdin prompt + SLUICE_ROLE / ATTEMPT / MODEL"| fake
    sluice -.->|"Planned: scrubbed env + pinned argv"| vendors
    sluice -.->|"Planned: wraps agent subprocesses"| sandbox

    classDef planned stroke-dasharray: 5 5,fill:#fff9db,stroke:#e67700,color:#1e1e1e;
    class vendors,sandbox planned;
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

        ver["internal/verify<br/>[Verifier Adapter]<br/>Floor.RunFloor.<br/>Setpgid process groups, 2s WaitDelay,<br/>16384-byte sliding tailBuffer."]

        ag["internal/agent<br/>[VendorCLI Adapter]<br/>Router + FakeCLI (Setpgid, stdin prompt)."]

        ag_plan["internal/agent (planned)<br/>env.go: strip foreign API keys &amp; SSH_AUTH_SOCK.<br/>vendors.go: claude, codex, gemini argv runners."]

        ws_plan["internal/workspace (planned)<br/>sandbox.go: macOS sandbox-exec &amp; Linux bwrap<br/>profiles derived from TurnSpec.Mask."]
    end

    arch["internal/architecture (planned)<br/>[go test Conformance Suite]<br/>Asserts orchestrator is pure stdlib,<br/>leaves do not cross-import, no library os.Exit/panic."]

    disk["{git-common-dir}/sluice/<br/>runs/{id}/run.json &amp; worktrees/{id}"]
    sub["Child Process Groups<br/>git, verify commands, vendor CLIs"]

    cmd -->|"Loads sluice.toml &amp; task.toml"| cfg
    cmd -->|"Constructs Engine &amp; calls StartNew / PrepareResume"| orch
    cfg -->|"Populates &amp; validates Config / Task"| orch

    orch -.->|"RunStore"| store
    orch -.->|"Workspace"| ws
    orch -.->|"Verifier"| ver
    orch -.->|"VendorCLI"| ag

    ag -.->|"Next"| ag_plan
    ws -.->|"Next"| ws_plan
    arch -.->|"Inspects AST &amp; go list imports"| bin

    store -->|"0600 atomic JSON"| disk
    ws -->|"git -C + os.OpenRoot"| disk
    ws -->|"exec git"| sub
    ver -->|"exec verify argv"| sub
    ag -->|"exec agent CLI"| sub

    classDef planned stroke-dasharray: 5 5,fill:#fff9db,stroke:#e67700,color:#1e1e1e;
    class ag_plan,ws_plan,arch planned;
```

---

## Package Ownership Ledger

| Package | Owns | Refuses | Status |
|---|---|---|---|
| `cmd/sluice` | Flag parsing (`reorderFlags`), `OnStep` terminal progress, `status` tables, `land`/`drop` lifecycle, exit codes `0`/`1`/`2` | Domain state branching, direct `git` calls, or raw subprocess management | Wired |
| `internal/config` | `sluice.toml` lookup (`-config` → `<repo>/sluice.toml` → `<git-common-dir>/sluice/sluice.toml`) and strict TOML decoding | Unknown TOML keys (`meta.Undecoded()`), leaking `BurntSushi/toml` outside `internal/config` | Wired |
| `internal/orchestrator` | `Config`/`Task` validation, `FileMask` glob matching (`**`), steering prompt assembly, fail-closed `ParseReviewVerdict`, 8-status `Run` & `Engine.Step` | Third-party imports, `os/exec`, filesystem writes, unpinned models (`*-latest`, `opus`, `pro`, `""`), same-vendor review (unless `allow_same_vendor = true`) | Wired |
| `internal/store` | Persisting `<git-common-dir>/sluice/runs/<id>/run.json` (`SchemaVersion: 1`) sorted by `CreatedAt` | In-place overwrites (always `CreateTemp` + `Close` + `Rename`), unknown JSON fields, path-separator IDs | Wired |
| `internal/verify` | Sequential execution of `Config.Verify` commands in `WorktreeDir` under a shared deadline and `16384`-byte `tailBuffer` | Shell interpolation (`sh -c`), orphan background test processes (`syscall.Kill(-pid, SIGKILL)`), spending model tokens | Wired |
| `internal/workspace` | Linked worktrees (`sluice/<id>`), NUL-delimited `git status --porcelain=v1 -z -uall` mask checks, `--no-verify` checkpoint commits, `os.OpenRoot` citation checks | Trimming leading porcelain status spaces, running untrusted repo git hooks, symlink/parent traversal out of `worktreeDir` | Wired (`sandbox.go` planned) |
| `internal/agent` | Routing `TurnSpec.Pin.Vendor` to concrete CLI runners; `FakeCLI` offline harness | Unregistered vendor names, silent timeouts | `fake` wired (`env.go` & `vendors.go` planned) |
| `internal/architecture` | `go test` checks enforcing stdlib-only core, zero leaf cross-imports, and no library `os.Exit`/`panic` | Runtime overhead (test-only package) | Planned |
