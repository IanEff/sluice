# sluice

Vendor-neutral coding-agent orchestrator in Go, mid-build: the worktree state machine, `FileMask` enforcement, process-group `verify` runner, citation check, and CLI lifecycle work offline against `vendor = "fake"`, while live vendor CLI adapters and OS sandboxing are still unwired.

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
| `sluice run -task <task.toml> [-config <sluice.toml>] [-repo <dir>]` | Provisions `<git-common-dir>/sluice/worktrees/<id>` on `sluice/<id>`, runs write → verify → review up to `max_attempts` (default `2`) | `needs_human` runs hit `max_needs_human` (default `2`), model is unpinned (`*-latest`), or writer and reviewer share a vendor without `allow_same_vendor = true` |
| `sluice status [<id>] [-repo <dir>]` | Lists persisted runs from `<git-common-dir>/sluice/runs/<id>/run.json`, or prints per-attempt commits, verify status, kept/dropped citations, and `Not checked` items | `<id>` does not exist |
| `sluice resume <id> [-repo <dir>]` | Resumes a `halted` run from its persisted `LastStage` (`queued`, `writing`, `verifying`, or `reviewing`) | Run is not in `halted` |
| `sluice land <id> [-repo <dir>]` | Marks a `needs_human` run `landed`, deletes the scratch worktree, and leaves branch `sluice/<id>` intact to merge | Run is not in `needs_human` |
| `sluice drop <id> [-repo <dir>]` | Marks a run `dropped`, freeing its backpressure slot and deleting both the scratch worktree and branch `sluice/<id>` | Run is already `landed` or `dropped` |
| `sluice help [<command>]` | Prints top-level or per-command flags and exit codes | Unknown `<command>` |

Exit codes: `0` (`needs_human` reached, or `status`/`land`/`drop`/`help` succeeded), `1` (verify/review exhausted `max_attempts`, empty writer diff, or `FileMask` violation), `2` (usage/TOML error, backpressure full, unpinned model, or reviewer/CLI infrastructure failure).

## Planned (not wired yet)

- **Live vendor adapters (`internal/agent`):** `claude`, `codex`, and `gemini` subprocess runners (`NewRouter` currently registers `"fake"` only).
- **Cross-vendor environment scrubbing (`internal/agent`):** stripping non-active vendor API keys and `SSH_AUTH_SOCK` before spawning a turn.
- **OS kernel sandboxing (`internal/workspace`):** `sandbox-exec` on macOS and `bwrap` on Linux so read-only review and `protected_paths` (`.git/**`, `.github/**`, `sluice.toml`) are enforced during execution rather than only post-turn via `git status`.
- **Architecture conformance tests (`internal/architecture`):** AST/import checks keeping `internal/orchestrator` pure stdlib and leaf packages decoupled.
- **Queue & split-pass masks (`docs/design.md`):** optional task queue (`enqueue`/`tick`/`board`) and separate test-writer vs. implementation-writer `FileMask` passes.

## Docs

- [docs/overview.md](docs/overview.md) — five-stage loop overview
- [docs/design.md](docs/design.md) — state machine, config schema, package boundaries, and rejected approaches
- [docs/prior-art.md](docs/prior-art.md) — mechanisms and anti-patterns taken from five external harnesses
- [AGENTS.md](AGENTS.md) — operating contract and Go house rules
