# Run engine

Living document. Rationale: [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0008](../adr/0008-keep-each-run-in-a-folder-with-one-supervisor.md), [ADR-0009](../adr/0009-give-callers-keys-outcomes-and-next-commands.md), [ADR-0011](../adr/0011-test-the-pipeline-with-fake-agents-in-the-gate.md), [ADR-0012](../adr/0012-remove-workspaces-but-keep-run-records.md), [ADR-0013](../adr/0013-define-discovery-results-before-running-discoveries.md).
Contracts: [command line](../specs/cli.md), [run folder](../specs/run-folder.md), [discovery result](../specs/discovery-result.md).

## Overview

The engine starts, watches, stops and continues runs of the [delivery pipeline](delivery-pipeline.md). It is the Go package [`internal/engine`](../../internal/engine/). [`cmd/deliver`](../../cmd/deliver/main.go) parses options, calls the engine and prints JSON.

```
caller ─► deliver start ─► supervisor ─► acp-runner ─► agents and scripts
              │            (detached,        │
              ▼             holds the lock)  ▼
          run folder ◄───────────────────────┘
              ▲
caller ─► deliver status, wait, logs
```

## Design

**Files of the package.**

| File | Responsibility |
| --- | --- |
| `engine.go` | The public methods: `Start`, `Status`, `List`, `Wait`, `LogPath`, `Cancel`, `Resume`, `Revise` |
| `status.go` | The outcomes, what may follow each one, and the status of a run |
| `run.go` | The lock, the supervisor process, acp-runner and its exit codes |
| `workspace.go` | Clone, base commit, rebase, the choice of the check, the environment of a run |
| `prune.go` | `Prune`: which workspaces can go, and their removal |
| `github.go` | Feedback from a pull request, and `Triage` |
| `discovery.go` | `Discovery`, the result of a read-only investigation, and `ParseDiscovery`, which checks it. Nothing runs an investigation yet |

**Start.** The run ID is a short name of the repository and 10 hexadecimal characters of the hash of repository and key. `Start` writes a complete folder under a temporary name and renames it. Of two callers with the same key, one rename succeeds, and the other caller finds the run.

**Attempts.** A run has one or more attempts. Each has an entry: `start`, `publish` or `fix`. Each has its own log, acp-runner journal and result. `resume` continues the last attempt if it was stopped, and starts a new one otherwise. `revise` always starts a new one at `fix`.

**Supervisor.** The engine starts its own program again with the hidden command `_supervise`, in a new session, and hands over the locked file. The supervisor prepares the workspace, runs acp-runner, translates its exit code into an outcome, writes `result.json` and ends. `cancel` writes a marker, sends `SIGTERM` to the supervisor and waits for the lock.

| acp-runner exit code | Outcome |
| --- | --- |
| 0 | `verified`, `pushed` or `ready-for-human` |
| 1 | what `stop.json` says, or `agent-failed` |
| 2 | `unknown` |
| 3 | `pipeline-changed` |
| 75, or a signal | `cancelled` or `interrupted` |

**Workspace.** The clone has no remote. The engine fixes the base commit, the branch `acp/<run>` and the check before an agent starts. For `revise`, it keeps the work in `refs/deliver/attempt-<n>`, moves the branch to the newest base and applies the work there. It can repeat each of these steps after an interruption.

**Identity on GitHub.** GitHub repositories are always cloned and pushed over HTTPS with the login of `gh`. So `GH_TOKEN` alone decides who pushes and who opens the pull request. The author of the commit comes from git's own configuration.

## Operational notes

- **After a reboot,** every run that worked has the outcome `interrupted`. Find them with `deliver list` and `resume` each one. Nothing does this by itself.
- **Under systemd,** a service that calls the engine needs `KillMode=process`. The default kills the supervisors together with the service.
- **Disk.** A run holds a full clone with the output of the check. `prune` removes it when nobody needs it, and keeps the rest of the folder. Do not delete a whole run folder: the same key would then start the work again. The caches of Go, npm and the agents are outside the runs, and `prune` does not touch them.
- **A run that does not stop** after `cancel` gives an error with the process ID of its supervisor after 90 seconds.
- The tests start the real engine with the test program as the supervisor. See `newWorld` in [`engine_test.go`](../../internal/engine/engine_test.go).

## References

- Rationale: [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0008](../adr/0008-keep-each-run-in-a-folder-with-one-supervisor.md), [ADR-0009](../adr/0009-give-callers-keys-outcomes-and-next-commands.md), [ADR-0011](../adr/0011-test-the-pipeline-with-fake-agents-in-the-gate.md), [ADR-0012](../adr/0012-remove-workspaces-but-keep-run-records.md), [ADR-0013](../adr/0013-define-discovery-results-before-running-discoveries.md)
- Contracts: [command line](../specs/cli.md), [run folder](../specs/run-folder.md), [discovery result](../specs/discovery-result.md)
- Built in: [roadmap, phase 1](../plans/roadmap.md); the discovery result: [roadmap, later](../plans/roadmap.md#later--ideas)
