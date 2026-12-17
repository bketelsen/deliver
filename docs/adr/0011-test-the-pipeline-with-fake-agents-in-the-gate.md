# 0011 — Test the pipeline with fake agents in the gate

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

The value of this project is that the gates hold when an agent misbehaves. A
test with real agents costs tokens, needs logins, and misbehaves only by chance.
The gate of [ADR-0003](0003-verify-gate-risk-paths-and-corrections.md) checks
the repository's structure and needs only Node.js and `make`.

## Decision

- `make verify` also runs golangci-lint, shellcheck, the linter of acp-runner
  and the Go tests.
- The Go tests run the real engine, runbook, scripts and acp-runner against a
  local git remote. Only the two agents and `gh` are fakes, in
  `internal/engine/testdata/`. A scenario tells the fake agent how to misbehave,
  and the fake `gh` plays GitHub's checks over time.
- A change to a gate needs a scenario that fails without it.
- `make` installs the pinned npm packages when they are missing. This replaces
  the rule of ADR-0003 that the gate installs no package.
- What needs a real agent stays outside the gate: `make sandbox`, and a trial
  run.

## Consequences

- The gate needs no token and no login, and it can run in CI.
- It takes about 5 minutes, because the tests start real processes one after
  another.
- The first run needs the network, for npm.
- The fakes can be wrong about GitHub and about ACP. Only a trial run shows
  that.

## Alternatives considered

- **Mocks inside the engine:** they would skip the scripts, and the scripts are
  the gates. Rejected.
- **Recorded agent sessions:** they break with each change of a prompt.
  Rejected.

## References

- Shapes: [`Makefile`](../../Makefile), [`internal/engine/engine_test.go`](../../internal/engine/engine_test.go), [design: run engine](../design/run-engine.md), [design: agent-ready repository](../design/agent-ready-repository.md)
- Builds on: [ADR-0003](0003-verify-gate-risk-paths-and-corrections.md), [ADR-0005](0005-run-the-pipeline-with-acp-runner.md)
