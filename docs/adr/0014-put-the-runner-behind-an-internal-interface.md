# 0014 — Put the runner behind an internal interface

- **Status:** Accepted
- **Date:** 2026-12-18

## Context

The engine starts acp-runner, interprets its exit codes, picks its last words
out of the output for a reason, and reads its journal for the steps of the
status ([ADR-0005](0005-run-the-pipeline-with-acp-runner.md)). This code was
spread over `run.go`, `status.go` and `github.go`, next to the code that owns
the run: its identity, the lock, cancellation, the outcomes, what a caller may
do next, and the gates.

A later service must be able to run attempts without changing what `deliver`
does on its own today. Run folders on disk hold attempts that the engine wrote
before this change. Their `attempt.json` says nothing about which runner ran
them, and their `state/` is acp-runner's journal.

## Decision

- An unexported Go interface `runner` in `internal/engine/runner.go` runs one
  runbook (an attempt, or a triage) and reports how it ended, in the engine's
  terms. It also reads the steps that a run visited from its state folder,
  for progress and for the steps of a stopped attempt.
- `acpRunner` is the only implementation. It holds what is specific to
  acp-runner: the command line, the process settings, the meaning of each exit
  code, the parsing of `[runner]` lines and the journal file. acp-runner and
  its pin stay as they are ([ADR-0005](0005-run-the-pipeline-with-acp-runner.md)).
- The engine keeps the run's identity, the lock, the supervisor, cancellation,
  the outcomes and their next commands, the refusals, and the gates
  ([ADR-0006](0006-bind-every-gate-to-one-commit.md),
  [ADR-0008](0008-keep-each-run-in-a-folder-with-one-supervisor.md)).
- The engine writes the runner (`runner`) and the format of its state
  (`state_format`) into the `attempt.json` of each new attempt, and never
  changes them afterwards. They are not part of the status or of any other
  output of the command line.
- An attempt without both fields comes from before this decision: acp-runner
  ran it, with its journal. The engine reads and continues such an attempt
  without rewriting it. An attempt that names a runner or state format that
  the engine does not know is an error, not a guess.
- `TestCLITranscripts` pins what a caller sees: the command line's output and
  exit status, progress, outcomes, reasons, next commands, steps, and what
  reached git and the fake GitHub. Its transcripts were written before the
  interface existed.

## Consequences

- A second runner needs one implementation of the interface and one known
  pair of `runner` and `state_format`, not changes across the engine.
- The command line, the outcomes, the scripts and the gates do not change, and
  existing run folders work without a migration.
- Each attempt says how to read it, so runs with attempts of different runners
  stay readable.
- Every engine must keep reading attempts without the fields as acp-runner's,
  as long as such run folders exist.
- The transcripts must change when a caller-visible behavior changes on
  purpose. Such a change shows in their diff, and needs `-update`.

## Alternatives considered

- **Keep acp-runner calls where they were:** a second runner would touch the
  supervisor, the status and triage. Rejected.
- **Write the fields into old attempts:** a migration of run folders, and a
  write to files that the engine treats as written once. Rejected.
- **Show the runner in the status:** a change of the public output for a
  detail that callers do not act on. Rejected.

## References

- Shapes: [design: run engine](../design/run-engine.md), [spec: run folder](../specs/run-folder.md)
- Builds on: [ADR-0005](0005-run-the-pipeline-with-acp-runner.md), [ADR-0006](0006-bind-every-gate-to-one-commit.md), [ADR-0008](0008-keep-each-run-in-a-folder-with-one-supervisor.md), [ADR-0011](0011-test-the-pipeline-with-fake-agents-in-the-gate.md)
- Built in: [roadmap, phase 4](../plans/roadmap.md#phase-4--network-listener)
