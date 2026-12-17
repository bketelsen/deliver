# 0004 — Separate the delivery engine from the orchestrator

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

Work on a repository has two parts. One part is judgment: which task comes next,
whether it is clear, whether it needs a split, and what to do after a failure.
The other part is always the same: code, check, review, pull request. An agent
that does both can skip a step of the second part, and a fixed program cannot
do the first part.

## Decision

`deliver` is only the second part. It takes a finished spec, runs one fixed
pipeline, and returns a pull request or a specific outcome. It never chooses
work, never changes the scope of a spec, never starts a run by itself, and
never merges.

The caller is an orchestrating agent, a person or a service. It starts runs,
reads their status and decides what follows.

`deliver triage` asks Claude to write a spec from an idea or an issue. It is a
helper for use without an orchestrator. It has its own runbook, it creates no
run, and `start` does not need it.

The engine is a Go package, `internal/engine`, with the standard library only.
`cmd/deliver` is a thin command line over it.

## Consequences

- A caller cannot talk the pipeline out of a gate, because no gate is a
  decision of the caller.
- The caller must bring a good spec. The engine checks only its form.
- Priorities, budgets, parallelism and repeated failures are the caller's
  problem. Nothing in `deliver` stops a caller that revises a run forever.
- A network listener can call the same Go functions as the command line.

## Alternatives considered

- **One agent that coordinates and delivers:** the mandatory check would then
  depend on the agent's good will. Rejected.
- **Triage as the first step of the pipeline:** an orchestrator already decided
  what to build, and a second opinion inside the engine can change the scope.
  Rejected.
- **A shell script around the runbook:** the first version. State, locks and
  JSON for a caller grew past what a script does well. Rejected.

## References

- Shapes: [design: delivery pipeline](../design/delivery-pipeline.md), [design: run engine](../design/run-engine.md), [spec: command line](../specs/cli.md), [design: product vision](../design/vision.md)
- Builds on: [ADR-0001](0001-record-architecture-decisions.md)
