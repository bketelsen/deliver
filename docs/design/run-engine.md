# Run engine

Living document. Rationale: [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0008](../adr/0008-keep-each-run-in-a-folder-with-one-supervisor.md), [ADR-0009](../adr/0009-give-callers-keys-outcomes-and-next-commands.md), [ADR-0011](../adr/0011-test-the-pipeline-with-fake-agents-in-the-gate.md), [ADR-0012](../adr/0012-remove-workspaces-but-keep-run-records.md), [ADR-0013](../adr/0013-define-discovery-results-before-running-discoveries.md), [ADR-0014](../adr/0014-put-the-runner-behind-an-internal-interface.md), [ADR-0015](../adr/0015-run-discoveries-read-only-with-sandboxed-codex.md).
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
| `run.go` | The lock, the supervisor process, and the outcome of an attempt |
| `runner.go` | The `runner` interface, and `acpRunner`: the acp-runner process, its exit codes, its last words and its journal |
| `workspace.go` | Clone, base commit, rebase, the choice of the check, the environment of a run |
| `prune.go` | `Prune`: which workspaces can go, and their removal |
| `github.go` | Feedback from a pull request, and `Triage` |
| `discovery.go` | `Discovery`, the result of a read-only investigation, and `ParseDiscovery`, which checks it |
| `discover.go` | `Discover`: one read-only investigation by Codex on a read-only clone, and the checks of its answer |

**Start.** The run ID is a short name of the repository and 10 hexadecimal characters of the hash of repository and key. `Start` writes a complete folder under a temporary name and renames it. Of two callers with the same key, one rename succeeds, and the other caller finds the run.

**Attempts.** A run has one or more attempts. Each has an entry: `start`, `publish` or `fix`. Each has its own log, acp-runner journal and result. `resume` continues the last attempt if it was stopped, and starts a new one otherwise. `revise` always starts a new one at `fix`.

**Supervisor.** The engine starts its own program again with the hidden command `_supervise`, in a new session, and hands over the locked file. The supervisor prepares the workspace, runs the attempt with its runner, translates how the runner ended into an outcome, writes `result.json` and ends. `cancel` writes a marker, sends `SIGTERM` to the supervisor and waits for the lock.

**Runner.** An unexported interface, `runner` in `runner.go`, runs a runbook and reads the steps from the runner's state folder ([ADR-0014](../adr/0014-put-the-runner-behind-an-internal-interface.md)). `acpRunner` is its only implementation. The boundary:

| The runner (`acpRunner`) | The engine |
| --- | --- |
| The acp-runner command line and process settings, and stopping it when the context ends | The run ID, the key, the lock, the supervisor, and when to stop |
| What each exit code means: done, failed, unknown, changed or stopped | The outcome, from that and from `stop.json`, and the next commands |
| The last `[runner]` words, for a reason | The reason, and the refusals |
| Reading `state/agent.state.jsonl` into steps | Which steps the status shows, without `enter` and `reenter` |
| | The workspace, the environment, and the gates, which the scripts bind to commits |

| acp-runner exit code | How it ended | Outcome |
| --- | --- | --- |
| 0 | done | `verified`, `pushed` or `ready-for-human` |
| 1, or acp-runner did not start | failed | what `stop.json` says, or `agent-failed` |
| 2 | unknown | `unknown` |
| 3 | changed | `pipeline-changed` |
| 75, a signal, or any other code | stopped | `cancelled` or `interrupted` |

Each new attempt names its runner and the format of its state in `attempt.json` (`runner`, `state_format`), and the engine reads and continues the attempt with that runner. An attempt from before these fields has neither, and is acp-runner's, with its journal. The engine never writes the fields into an existing attempt, so a run can hold attempts with and without them. Neither field appears in the output of the command line. `discover` runs `discover.yaml` through the same `acpRunner`, without an attempt or a mark: it never continues, and any ending other than done is `agent-failed`.

**Workspace.** The clone has no remote. The engine fixes the base commit, the branch `acp/<run>` and the check before an agent starts. For `revise`, it keeps the work in `refs/deliver/attempt-<n>`, moves the branch to the newest base and applies the work there. It can repeat each of these steps after an interruption.

**Discover.** `Discover` keeps no run. It checks the request, refuses a repository URL with credentials or of more than one line (the `origin` of a checkout as git gives it), makes a relative `origin` absolute from the checkout, and runs git and Codex without the caller's variables that select another repository or another configuration. It clones into a private folder `.discover-*` in the runs without a checkout, hooks or hard links, checks that git in the clone works on the clone, resolves the base to one commit and takes every write permission from the clone. It gives Codex an empty Codex home of its own and a model catalog without Codex's own tools, and refuses if Codex still has an MCP server configured, or if its rendered prompt offers any tool but MCP's. Then it runs [`pipeline/discover.yaml`](../../pipeline/discover.yaml) with an empty folder beside the clone as the agent's working folder. It accepts the answer only if `ParseDiscovery` accepts it and the answer names the repository, the commit, the focus and the caps of the request. It removes the folder before it returns, whatever the result, and gives back only the owner's permissions to do so. The exit codes are in the [command line spec](../specs/cli.md#discover).

**Identity on GitHub.** GitHub repositories are always cloned and pushed over HTTPS with the login of `gh`. So `GH_TOKEN` alone decides who pushes and who opens the pull request. The author of the commit comes from git's own configuration.

## Operational notes

- **After a reboot,** every run that worked has the outcome `interrupted`. Find them with `deliver list` and `resume` each one. Nothing does this by itself.
- **Under systemd,** a service that calls the engine needs `KillMode=process`. The default kills the supervisors together with the service.
- **Disk.** A run holds a full clone with the output of the check. `prune` removes it when nobody needs it, and keeps the rest of the folder. Do not delete a whole run folder: the same key would then start the work again. The caches of Go, npm and the agents are outside the runs, and `prune` does not touch them.
- **A run that does not stop** after `cancel` gives an error with the process ID of its supervisor after 90 seconds.
- A `deliver discover` that was killed with `SIGKILL` leaves its `.discover-*` folder, read-only. Remove it with `chmod -R u+w` and `rm -rf`.
- The tests start the real engine with the test program as the supervisor. See `newWorld` in [`engine_test.go`](../../internal/engine/engine_test.go). The tests of `discover` start the test program of `cmd/deliver` as `deliver`; see `newCLI` in [`main_test.go`](../../cmd/deliver/main_test.go).
- `TestCLITranscripts` runs the built command line through whole stories and compares what a caller sees with [`testdata/transcripts/`](../../internal/engine/testdata/transcripts/). After an intended change of that, write them again with `go test ./internal/engine -run TestCLITranscripts -update`, and read their diff.

## References

- Rationale: [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0008](../adr/0008-keep-each-run-in-a-folder-with-one-supervisor.md), [ADR-0009](../adr/0009-give-callers-keys-outcomes-and-next-commands.md), [ADR-0011](../adr/0011-test-the-pipeline-with-fake-agents-in-the-gate.md), [ADR-0012](../adr/0012-remove-workspaces-but-keep-run-records.md), [ADR-0013](../adr/0013-define-discovery-results-before-running-discoveries.md), [ADR-0014](../adr/0014-put-the-runner-behind-an-internal-interface.md), [ADR-0015](../adr/0015-run-discoveries-read-only-with-sandboxed-codex.md)
- Contracts: [command line](../specs/cli.md), [run folder](../specs/run-folder.md), [discovery result](../specs/discovery-result.md)
- Built in: [roadmap, phase 1](../plans/roadmap.md); the discovery result and `discover`: [roadmap, later](../plans/roadmap.md#later--ideas); the runner interface: [roadmap, phase 4](../plans/roadmap.md#phase-4--network-listener)
