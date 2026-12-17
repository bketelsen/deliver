# 0008 — Keep each run in a folder with one supervisor

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

A run takes minutes to hours: agents, checks, and a wait for GitHub. The caller
can be an agent whose command has a time limit, or a service that restarts. A
run must survive its caller, and after a crash or a reboot the caller must learn
what is true.

## Decision

- Each run is one folder, and the folder is the only state. There is no daemon
  and no database.
- `start`, `resume` and `revise` create or choose an attempt, start one detached
  supervisor process for it, and return.
- The supervisor holds an exclusive `flock` on the run's `lock` file. It
  inherits the open file, so there is no moment without a lock. It writes
  `result.json` before it lets go.
- A free lock without a result means that the supervisor died. The status then
  says `interrupted`, and `resume` continues from acp-runner's journal.
- The kernel stops acp-runner if its supervisor dies.
- JSON files are replaced with an atomic rename.

## Consequences

- Any process on the machine can read the state of every run at any time.
- Nothing continues a run by itself after a reboot. The caller must `resume`.
- The engine needs Linux, for `flock` on an inherited file and for the signal
  after the death of a parent process.
- All callers must share one file system.
- A service manager that kills its whole process group, as systemd does by
  default, also stops the supervisors of a service that calls the engine.
- Folders stay until somebody deletes them.

## Alternatives considered

- **A daemon with a queue:** one more thing to install and to keep alive before
  there is a need. A listener can come later, over the same engine. Rejected.
- **SQLite:** the agents and scripts exchange files anyway, so there would be
  two places with state. Rejected.
- **A process ID file as the lock:** a reused process ID makes a dead run look
  alive. Rejected.

## References

- Shapes: [design: run engine](../design/run-engine.md), [spec: run folder](../specs/run-folder.md)
- Amended in part by: [ADR-0012](0012-remove-workspaces-but-keep-run-records.md)
- Builds on: [ADR-0004](0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0005](0005-run-the-pipeline-with-acp-runner.md)
