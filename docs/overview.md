# sluice: overview

`sluice` is a **vendor-neutral coding-agent orchestrator** written in Go.

Its job is to own the full harness loop from the top of the funnel down:
1. **Spawn and steer writer agents** (across vendor CLIs such as Claude Code, Codex, Antigravity (`agy`), or local-model runners) with explicit task scope, repository invariants, and negative memory (what not to do or re-propose).
2. **Isolate execution** inside dedicated git worktrees and an enforceable sandbox boundary so writer agents cannot trample active branches, leak secrets, or mutate git hooks and CI rules unnoticed.
3. **Enforce deterministic checks first** (tests, linters, architecture conformance tests, dead-code and snapshot checks) without spending model tokens on things a compiler or script can verify.
4. **Run repo-aware, cross-vendor review** using a separate identity and vendor from the writer, with read-only access to the repository so cross-file wiring, callers, interfaces, and invariants are actually visible.
5. **Close the loop with backpressure** — feeding concrete test or review failures back to the writer up to a strict retry/stopping cap, failing closed when a reviewer errors out, and throttling new work to human review capacity.

See [prior-art.md](prior-art.md) for the five external harnesses informing the architecture.
