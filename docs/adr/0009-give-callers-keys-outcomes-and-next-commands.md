# 0009 — Give callers keys, outcomes and next commands

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

An orchestrating agent can lose its memory, time out, or send the same command
twice. A second run for the same work costs money and opens a second pull
request. A caller that gets only "failed" must read logs to choose between a
repeat, new instructions and a person.

## Decision

- `start` is idempotent. The run ID comes from the repository and the request
  key, so the same key always finds the same run. Without a key, the request
  itself is the key. A key with a different request is refused with
  `key-conflict`. `publish` is not part of the comparison.
- A finished run has one outcome from a fixed list. The status names the
  commands that can continue the run in `next`. An empty list means that a
  person must look.
- `resume` continues without new instructions. `revise` brings feedback and
  starts a new attempt at `fix`, with the same branch and the same pull request.
- `revise` first puts the work onto the newest base. A conflict goes to the
  fixer as part of the feedback.
- Everything after `fix` is the normal pipeline. No command enters after a gate,
  except to publish a commit that already passed both.
- The run never overwrites a commit on its branch that it did not push. It stops
  with `pr-moved`.
- Every command except `logs` prints JSON, and a refused command prints an error
  with a stable code.

## Consequences

- A caller can send `start` again after any doubt.
- The outcomes and error codes are a contract. A change to them is a change to
  the [spec](../specs/cli.md).
- The same request cannot run twice without a new key. That includes a request
  whose first run ended badly.
- A person who pushes to the branch takes the pull request over for good.

## Alternatives considered

- **A random run ID:** the caller must store it before anything goes wrong.
  Rejected.
- **A new run for each revision:** it would open a new pull request and lose the
  review. Rejected.
- **Exit codes for the outcomes:** a run that ended with `check-failed` is not a
  failed command, and there are too many outcomes. Rejected.

## References

- Shapes: [design: run engine](../design/run-engine.md), [spec: command line](../specs/cli.md)
- Builds on: [ADR-0006](0006-bind-every-gate-to-one-commit.md), [ADR-0008](0008-keep-each-run-in-a-folder-with-one-supervisor.md)
