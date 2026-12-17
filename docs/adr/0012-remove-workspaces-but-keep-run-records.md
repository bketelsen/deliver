# 0012 — Remove workspaces but keep run records

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

Nothing deletes a run. Each one holds a full clone with the output of the check.
In the first deliveries to frostyard/updex, that was 26 MB of 27 MB, and the
rest of the folder was less than 1 MB.

The run folder is also the memory of `start`: the same key finds the same run
only while the folder exists ([ADR-0009](0009-give-callers-keys-outcomes-and-next-commands.md)).
If the folder is gone, a repeated `start` does the work again and can open a
second pull request.

`revise` needs the workspace for as long as a pull request is open, and a pull
request can wait for a person longer than any fixed time.

## Decision

- `prune` removes only `repo/`. All other files of the run stay.
- It asks GitHub for the state of each pull request. Merged or closed: the
  workspace goes at once. Open: it stays, whatever its age.
- A run without a pull request loses its workspace after a time without work,
  7 days by default.
- A running run is never touched. The removal holds the lock of the run.
- `pruned.json` is written before the removal. From then on `next` is empty, and
  `resume` and `revise` are refused.
- If GitHub gives no answer, the workspace stays, and the command exits with 1.
- `prune` runs only when somebody calls it. `systemd/` has a daily timer.

## Consequences

- The same key stays safe after `prune`.
- A finished dry run cannot be published any more once it is pruned. The work
  needs a new key.
- Records grow without a limit, at less than 1 MB for each run.
- A remote that is not GitHub has no pull request, so its runs go by age.
- A pull request whose repository is gone makes every `prune` exit with 1 until
  a person removes the run folder.

## Alternatives considered

- **Delete the whole folder:** frees 1 MB more and loses the key. Rejected.
- **Only an age limit:** it breaks `revise` for a pull request that waits, and
  it keeps merged ones for too long. Rejected.
- **Prune inside `start`:** a hidden removal and a call to GitHub in a command
  that should return at once. Rejected.
- **Delete the workspace at the end of a run:** `revise` and
  `resume --publish` need it. Rejected.

## References

- Shapes: [design: run engine](../design/run-engine.md), [spec: command line](../specs/cli.md), [spec: run folder](../specs/run-folder.md)
- Built in: [roadmap, phase 3](../plans/roadmap.md)
- Amends in part: [ADR-0008](0008-keep-each-run-in-a-folder-with-one-supervisor.md), where folders stay until somebody deletes them
- Builds on: [ADR-0009](0009-give-callers-keys-outcomes-and-next-commands.md)
