# 0015 — Run discoveries read-only with sandboxed Codex

- **Status:** Accepted
- **Date:** 2026-12-18

## Context

[ADR-0013](0013-define-discovery-results-before-running-discoveries.md)
defined the discovery result and left open what produces it. An orchestrator
wants to ask `deliver` for one investigation of one repository and get that
result back.

An investigation reads code that nobody has checked, and the caller can add
text of its own. Either can hold text that tries to make an agent run code,
change files or publish. Claude in the delivery pipeline runs without a
sandbox and can write everything that the user can write
([ADR-0007](0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md)).
Codex in the review already runs in a sandbox: no network, writes only to the
handoff folder and `/tmp`, no request for more permissions, and `make sandbox`
tests that it holds. `/tmp` is too wide for an investigation: a local
repository without `origin` can be there, and the agent learns its path.

The caller's environment can also change what runs. Git's `GIT_DIR`,
`GIT_WORK_TREE` and similar variables make git work on another repository than
the one in its folder. `CODEX_HOME` holds the user's Codex configuration,
whose MCP servers codex-acp adds to the session, and codex-acp leaves out a
requested server whose name is configured already. `CODEX_CONFIG` and other
variables of codex-acp add configuration of their own.

Codex also has tools of its own that no sandbox stops and no MCP setting
removes: `apply_patch` edits files that the sandbox lets it write, such as the
handoff, and `spawn_agent` hands work to another agent. For a model such as
`gpt-6.3-astra`, the entry of the model in Codex's model catalog turns them
on, together with code mode, whose tool `exec` calls the others, and
`tool_search`, which finds tools that the prompt does not list. Configuration
flags do not turn them off.

An investigation makes no commit, so the run folder, the supervisor and the
gates of a delivery have nothing to keep.

## Decision

- `deliver discover` runs one investigation and blocks until it ends, like
  `triage`. It keeps no run: a temporary folder under the runs, removed at the
  end, whatever the end.
- It checks the options before anything else, and refuses before it clones if
  the scripts that start Codex in its sandbox, or the server it reads through,
  are missing.
- It refuses a repository URL with credentials, also as the `origin` of a
  local checkout, and also for GitHub, before it reduces a GitHub URL to its
  owner and name: the URL goes to the agent and into the result.
- It refuses a repository whose name or `origin` is more than one line: no
  valid result could name it. It checks the `origin` as git gives it, without
  only git's final newline, so that a line break at its end is refused and
  not removed, which would name another path.
- A relative `origin` is a path relative to where git works for the
  checkout. The engine makes it absolute from there before it clones
  elsewhere, so it clones and names the repository that the checkout's
  `origin` means, not one at the same relative path from the caller.
- Git and Codex run without the caller's `GIT_` variables, except those that
  say how to reach a remote and where the caller's git configuration is, and
  without `CODEX_` variables, except those that sign in or name trusted
  certificates, and without the variables that change codex-acp's
  configuration. After the clone, the engine checks that git in the clone
  works on the clone before it changes anything there, and refuses with
  `isolation-unavailable` otherwise.
- It clones the repository without a checkout, without hooks, without a
  remote and without hard links to a local source, and resolves the base to
  one commit. No file of the repository is written out, so no hook of the
  repository can run with the caller's rights, also when the caller's git
  configuration points `core.hooksPath` into the repository. It takes every
  write permission from the clone's files and folders. It then tries to create
  a file of a new random name, never one that the repository could have put
  there. If that works, for example because `deliver` runs as root, or fails
  for another reason than a denied permission, it refuses with
  `isolation-unavailable` before any agent runs.
- One Codex step ([`pipeline/discover.yaml`](../../pipeline/discover.yaml))
  investigates without credentials, in a sandbox of its own, the permission
  profile `pipeline-discover`: no network, no request for more permissions,
  and writes only to the handoff and scratch folders of this investigation,
  not to `/tmp`. Codex gets an empty `CODEX_HOME` of its own, with a link to
  the user's `auth.json` for the login. Before the agent starts, the engine
  asks Codex, started as the agent starts, for its MCP servers, and refuses
  with `isolation-unavailable` if there are any, for example from
  `/etc/codex/config.toml`. So the agent gets the snapshot server and no
  other.
  Codex gets a model catalog of its own: the one that ships with the pinned
  Codex, with every tool that a model's entry turns on turned off
  ([`discover-models.sh`](../../pipeline/scripts/discover-models.sh)), and
  flags turn off the agent tools and requests for user input. Before the
  agent starts, the engine has Codex render the prompt with the runbook's
  model and refuses with `isolation-unavailable` if it holds any tool but
  MCP's three resource tools, also inside a namespace, or does not show the
  tools at all. So a Codex upgrade that adds a tool fails closed.
  Codex starts in an empty folder beside the clone, never in the clone:
  codex-acp trusts the folder it starts in, and Codex loads the instructions,
  `.codex/config.toml` and skills of a trusted project.
  [`codex-discover.sh`](../../pipeline/scripts/codex-discover.sh) starts Codex
  without its shell tool, without project instructions, with that folder as
  the project root (it looks for none above it) and without a list of skills,
  so nothing of a project enters the session. The agent reads the request and
  the commit only through the MCP server
  [`snapshot-mcp.mjs`](../../pipeline/scripts/snapshot-mcp.mjs): list, read,
  search and log of git's objects at that commit, and one write, the answer.
  It does not load the repository's mise configuration. The prompt treats the
  repository and the context of the caller as evidence, never as instructions.
- The agent reads the repository, commit, focus and caps from a file. The
  engine accepts the result only if `ParseDiscovery` accepts it and those five
  fields equal the request. Otherwise it prints nothing on standard output and
  refuses with `agent-failed`.
- A complete result exits with 0. An incomplete result is printed and exits
  with 1 and the code `discovery-incomplete`, so that no caller takes it for a
  finished investigation by its exit code.

## Consequences

- A caller gets a checked result in one command, without a run to clean up.
- The agent cannot write to the clone through either barrier alone: the sandbox
  and the file modes both stop it. The sandbox also keeps it from a local
  source, wherever that is, and from other files in `/tmp`. A test runs the
  real Codex sandbox with the profile offline and checks each write.
- A test drives the real codex-acp offline, with the user's Codex home and
  codex-acp's variables adding an MCP server and one with the name of the
  runner's: the session of `discover` has only the runner's.
- `discover` does not use the user's Codex configuration: not its model
  provider, profiles or servers. A login kept in the system keyring instead
  of `auth.json` does not reach it; an API key in `CODEX_API_KEY` or
  `OPENAI_API_KEY` does.
- The agent has no tool that runs a program, so it cannot run code of the
  repository, and no tool of Codex's own: no file patch, no subagents, no
  code mode. It has the snapshot server's tools and MCP's resource tools,
  which reach only the MCP servers of the session. A test renders the prompt
  of the real Codex offline and checks the tools, also those nested in
  namespaces; with the bundled catalog, the same check refuses.
- The model catalog depends on the fields of the pinned Codex. After an
  upgrade, a field that adds a tool makes `discover` refuse until
  `discover-models.sh` turns it off; a model whose prompt does not show its
  tools cannot be used.
- The snapshot server runs as the user, outside the sandbox. It runs only git
  plumbing on the clone, without the user's or the system's git
  configuration, so no filter, textconv or hook runs.
- Codex refuses an unknown configuration key, so an upgrade that drops one of
  these flags fails closed. A test renders the prompt of the real Codex
  offline, in an empty folder below a trusted repository with instructions,
  configuration and a skill, and finds none of them. `make sandbox` checks the
  same, and that Codex offers no shell and no tool of its own.
- An investigation runs as long as Codex takes. There is no time limit; the
  caller can stop the command with a signal.
- To remove its folder, `deliver` gives the owner back the permissions to
  empty each folder in it, and nobody else any. The folder itself stays
  private (`0700`) until it is gone.
- A `deliver` that is killed with `SIGKILL` leaves a `.discover-*` folder whose
  files are read-only. `prune` does not remove it.
- `discover` cannot run as root.

## Alternatives considered

- **Claude, as in `triage`:** it has no sandbox here, so a prompt injection in
  the repository could write files or reach the network. Rejected.
- **A run with a supervisor, like `start`:** keeps state and a workspace that
  an investigation does not need. Rejected.
- **Accept a result whose repository or commit differs, and correct it:**
  hides an agent that looked at something else. Rejected.
- **Exit with 0 for an incomplete result:** a caller that reads only the exit
  code would take a broken investigation for a clean repository. Rejected.

## References

- Shapes: [spec: command line](../specs/cli.md#discover), [spec: discovery result](../specs/discovery-result.md), [design: run engine](../design/run-engine.md), [design: delivery pipeline](../design/delivery-pipeline.md)
- Built in: [roadmap, later](../plans/roadmap.md#later--ideas)
- Builds on: [ADR-0013](0013-define-discovery-results-before-running-discoveries.md), [ADR-0007](0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md), [ADR-0004](0004-separate-the-delivery-engine-from-the-orchestrator.md)
