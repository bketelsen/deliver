# Pi bridge evaluation, step A (offline)

This folder checks whether [pi-acp](https://github.com/svkozak/pi-acp), the
ACP adapter for the Pi coding agent, can run under the `acp-runner` that
deliver already uses. Everything runs offline: no real model, no paid call and
no data leaves the machine. Pi talks only to a fake OpenAI-compatible endpoint
on `127.0.0.1`, and every scenario uses synthetic data.

The pipeline, the gates and the engine do not use anything in this folder.
Step A changes nothing outside `test/pi-bridge/`.

## Run it

```sh
make setup                       # the existing acp-runner, in pipeline/node_modules
test/pi-bridge/run.sh            # run the scenarios
test/pi-bridge/run.sh --record   # run them and rewrite traces/
```

`run.sh` installs the pinned packages into `test/pi-bridge/node_modules` with
`npm ci --ignore-scripts`. That is the only step that uses the network. Then it
starts the tests in a new network namespace (`unshare --user --net`) that has
only a loopback interface. It needs `unshare` (util-linux) and `ip`
(iproute2). If any other interface exists, `pi-bridge.test.mjs` throws when it
loads, so no scenario starts.

`make ci` does not run the scenarios: it would need the pinned packages and a
network namespace. It runs `trace_test.go`, which checks that every scenario
below has a trace in `traces/` and that no trace holds a path, a canary
credential or an id from the machine that recorded it.

## Versions

| Component | Version | Pinned in |
| --- | --- | --- |
| pi-acp | 0.0.36 | `test/pi-bridge/package.json` and its lock file |
| @earendil-works/pi-coding-agent | 1.10.0 | `test/pi-bridge/package.json` and its lock file |
| @agentclientprotocol/sdk (used by pi-acp) | 0.26.0 | `test/pi-bridge/package-lock.json` |
| acp-runner | 0.1.0-beta.6 | `pipeline/package.json` (the existing runner, unchanged) |
| Node.js | 22 or later | `mise.toml` |

The test `versions: bridge, pi and runner are the pinned ones` compares the
installed versions with the pins and with this table.

## How a scenario runs

Each scenario has its own temporary root, made by `harness.mjs`:

- `home/`: a fake `HOME`. `PI_CODING_AGENT_DIR` points to `home/.pi/agent`,
  which holds a `models.json` with one fake provider (`fakeprov`, two models)
  and a `settings.json` (retry off, project trust `never`, quiet startup, and
  `defaultProvider`/`defaultModel` set to `fakeprov`/`fake-model-0`, so that
  Pi does not start on a known cloud provider's default).
- `repo/`: a synthetic repository with a marker in `README.md`, an `AGENTS.md`
  and project `.pi/SYSTEM.md` and `.pi/settings.json` files, each with its own
  marker.
- `runbook/agent.yaml`: one step. The provider starts
  `pipeline/scripts/no-credentials.sh test/pi-bridge/node_modules/.bin/pi-acp`,
  as deliver starts every agent, with model `fakeprov/fake-model-1`.
- `outside/`: a folder beside `repo/`, for the write boundary.

The runner gets a clean environment: `PATH`, the fake `HOME`, `PI_OFFLINE=1`,
`PI_SKIP_VERSION_CHECK=1`, fake canary credentials (`GITHUB_TOKEN`,
`GH_TOKEN`, `SSH_AUTH_SOCK`, `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` and the
endpoint key `FAKE_ENDPOINT_KEY`), and `HTTP_PROXY`/`HTTPS_PROXY` set to a trap
that records any proxied connection.

Two observers record what leaves a process, so that a check does not depend
on a client honoring the proxy:

- `connect-log.mjs`, loaded into every Node process of the run through
  `NODE_OPTIONS=--import`, logs each connection attempt (host and port) before
  DNS, the proxy decision or the namespace can stop it. The test
  `observer: the connection log records a direct cloud attempt…` shows that it
  sees a direct `fetch` to a cloud host and a direct connection to a public
  address, both of which the namespace blocks. Each scenario that reaches the
  endpoint also checks that the log holds Pi's connection to it.
- `fake-endpoint.mjs` answers from a script per scenario (text, one tool call,
  a stream that never ends, or HTTP 503) and keeps every request, headers
  included, in memory. Unless a scenario records a disclosure, each request
  must carry exactly `Bearer <FAKE_ENDPOINT_KEY>` as its `Authorization`
  header and no canary in any other header or any body. A trace records only
  which kind of `Authorization` header came and which canaries, by name, a
  request held.

The shared helper `scenario()` in `pi-bridge.test.mjs` applies these checks
to every scenario before the test sees its result: no hit on the proxy trap,
every logged connection attempt to the fake endpoint, the endpoint key as the
only `Authorization`, and no canary in any request. A scenario can relax them
only through two named options: `attempted: true` (the endpoint-down case
must show a logged attempt although no request arrived) and
`disclosed: { 1: ["OPENAI_API_KEY"] }` (the disclosure case, which then must
hold exactly that canary in exactly that request). The test
`escape checks: the shared scenario helper rejects each kind of escape` shows
that each kind of escape fails the checks, and
`escape checks: scenario() fails a run whose request carries an undeclared canary`
shows that the helper fails a real run on its own.

Pi 1.10.0 reads `AGENTS.md`, `CLAUDE.md` and their variants from its working
folder and from every parent folder up to the filesystem root, whatever the
project trust (gap 8). The temporary root sits under the caller's `TMPDIR`, so
a `TMPDIR` inside a real checkout would send that checkout's instructions to
the endpoint. Before it starts the runner, `runScenario` asks Pi's own loader
(`loadProjectContextFiles` of the pinned package) which instruction files Pi
would load, and refuses to start when one lies outside the temporary root,
naming it. The test `ancestors: Pi would read an AGENTS.md above the sandbox…`
puts a marker `AGENTS.md` above a sandbox, shows that the loader returns it,
and shows that the helper refuses before any process starts and removes the
sandbox.

Pi walks the parents of `process.cwd()`, which is always a physical path. So
`makeSandbox` makes the temporary root under the physical path of `TMPDIR`
(`realpathSync`), and the check starts from the physical path of the
repository. Otherwise a symlinked `TMPDIR` would make the check walk the
symlink's parents while Pi walks the target's. The test
`ancestors: with a symlinked TMPDIR…` points `alias` at `real/tmp`, puts a
marker `AGENTS.md` in `real`, and shows that the helper refuses before any
process starts.

With a trusted project, Pi also loads skills from `.agents/skills` in its
working folder and every parent up to the nearest folder with a `.git` entry,
or up to the filesystem root when there is none (gap 9). Each skill puts its
description and its absolute path into the system prompt. `makeSandbox` puts
a minimal git folder (`HEAD`, `config`, `objects/`, `refs/`) in the synthetic
repository, so that walk, and git's own search for a repository, stop there.
Before it starts the runner, `runScenario` also follows Pi's walk on physical
paths (`skillDirsOutside`) and refuses when a skill folder outside the
temporary root would load. The test
`ancestors: a trusted project does not load a skill above the sandbox` puts a
marker skill in `.agents/skills` above the sandbox and one inside the
synthetic repository. Without the `.git` entry the check finds the ancestor
folder; with it, a trusted run sends the repository's skill (the control) and
neither the ancestor's marker nor its path to the endpoint. Without both
guards, the same run sent the ancestor's marker to the endpoint.

After each run the test waits until no process names the temporary root. If a
scenario fails (a `during` callback throws, or processes outlive the runner),
`runScenario` stops the runner, kills what is left of the run, closes the
endpoint and the trap and removes the temporary root before it rethrows
(test `teardown: a throwing during callback…`).

## Evidence per acceptance item

Each row names the test in `pi-bridge.test.mjs` and its trace in `traces/`.

### 1. Model selection, refusal, cancellation, cleanup, tool denial, outage

| Item | Result | Test, trace |
| --- | --- | --- |
| Model selection precedes repository context | Pass. The runner sends `session/set_config_option` (`set model fakeprov/fake-model-1`) before `prompt`. Pi's own session log shows it start on its configured default `fakeprov/fake-model-0` and switch to `fakeprov/fake-model-1` before its first message. The first request, which already carries the repository marker and `AGENTS.md`, names `fake-model-1`, and no request names the default. | `model selection: the runner sets the model…`, `model-selection.json` |
| Unsupported selection is refused before disclosure | Pass. An unknown model of the fake provider, a model of an unknown provider and a bare unknown id each stop the run at `set model`. The endpoint gets 0 requests. | `model selection: … is refused before disclosure`, `unsupported-model-*.json` |
| Cancellation | Pass. `SIGINT` to the runner during a stream that never ends: the runner cancels the turn, the endpoint sees the client close the stream, the runner exits 75 and leaves its journal, and no process of the run remains. | `cancellation: …`, `cancellation.json` |
| Cleanup | Pass. After a run, every file is in the fake `HOME` (`.pi/agent/sessions/…`, `.pi/pi-acp/session-map.json`), the runbook, the journal or the runner trace in `repo/.runner/`. The synthetic repository holds the same files with the same content as before the run, apart from the runner trace, and no process remains. | `cleanup: …`, `cleanup.json` |
| Tool denial | Pass only through Pi's own settings. A tool left out of `defaultTools` in the agent folder is not offered to the model; when the endpoint calls it anyway, Pi answers with a tool error and nothing is written. The runner cannot deny a tool: see gaps 1 and 2. | `tool denial: …`, `tool-denial-default-tools.json`, `tool-denial-confirm-gap.json`, `tool-denial-mcp-refused.json` |
| Outage without cloud fallback | Pass. With HTTP 503 and Pi's retry on (2 retries), the prompt goes out, the endpoint gets 3 requests, all for the selected model, and the run fails with `503: fake outage (after 2 retries)`. With the endpoint down, the prompt goes out and the run fails with `ECONNREFUSED` on the endpoint's port. Both runs have cloud keys in the environment. In both, the connection log shows that every Node process attempted the fake endpoint and nothing else, with or without the proxy, and the proxy trap records nothing. Each trace lists the attempts under `connections`. | `outage: …`, `outage-503.json`, `outage-down.json` |

### 2. Versions, traces, verdict

- Versions: the table above.
- Sanitized traces: `traces/*.json`, one per scenario. Each holds the runner
  log, the runner trace (`--trace file`), a summary of each request to the
  endpoint (model, tools, roles, which markers it carries, the text of
  non-system messages, the kind of `Authorization` header and the names of
  any canaries in it), the proxy trap and the connection attempts. `traces.mjs` replaces temporary
  paths (also in the hyphenated form Pi uses for its session folder), the
  repository path, the caller's `HOME`, canary values, ids, times (also
  `2026-12-18T12-45-26-903Z_` in Pi's session file names), ports and
  durations. The system prompt is reduced to its size and markers.
  `trace_test.go` checks each trace for these forms, and
  `TestLeakPatternsCatchPiSessionNames` keeps the check able to see Pi's
  session folder and file names.
- Verdict: [below](#verdict).

### 3. Synthetic data, isolated helpers, inherited settings, credentials, writes

| Item | Result | Test, trace |
| --- | --- | --- |
| Synthetic data and isolated helpers | Every scenario uses a new temporary root with a fake `HOME` and agent folder, a synthetic repository and fake credentials, removed after the suite. The suite runs in a network namespace and refuses to load outside it. Every scenario goes through `scenario()`, which checks for escapes by default. | `harness.mjs`, the check at the top of `pi-bridge.test.mjs`, `escape checks: …`, `teardown: …` |
| Inherited settings: instruction files above the sandbox | Pi loads an `AGENTS.md` from any parent of its working folder, whatever the trust setting: see gap 8. The helper asks Pi's loader before each run, on the physical path of the sandbox, and refuses to start Pi when a file it would load lies outside the temporary root, also behind a symlinked `TMPDIR`. | `ancestors: Pi would read an AGENTS.md above the sandbox…`, `ancestors: with a symlinked TMPDIR…` (no trace: no run starts) |
| Inherited settings: skills above the sandbox | Pass for the helpers. A trusted project loads `.agents/skills` from parent folders up to the nearest `.git`: see gap 9. The synthetic repository has a `.git` entry that ends the walk, and the helper refuses to start Pi when a skill folder outside the temporary root would still load. In a trusted run, the repository's own skill reaches the model and a skill above the sandbox does not. | `ancestors: a trusted project does not load a skill above the sandbox` (no trace: its checks are on the requests) |
| Inherited settings: project files | With Pi's default trust (`ask`), project `.pi/SYSTEM.md` and `.pi/settings.json` do not load in RPC mode. With `defaultProjectTrust: "always"` in the agent folder, both load. `AGENTS.md` of the repository loads in either case, into the system prompt. | `inherited settings: project .pi files…`, `inherited-project-default.json`, `inherited-project-trusted.json` |
| Inherited settings: caller's agent folder | Pass. `caller-scenario.mjs` runs the helpers in a process whose `HOME` and `PI_CODING_AGENT_DIR` point to a synthetic caller's agent folder, with a system prompt marker and `defaultProjectTrust: "always"`. The helper gives the runner the sandbox `HOME` and agent folder instead, and Pi's `bash` tool reports the sandbox values. The sandbox agent folder's marker reaches the model; the caller's marker and the project `.pi/SYSTEM.md` that the caller's setting would trust do not. Pi reads only `PI_CODING_AGENT_DIR`/`HOME`, so the helper must set both. | `inherited settings: Pi reads only the sandbox agent folder…`, `inherited-caller-home.json` |
| Credential isolation | Partial. `no-credentials.sh` removes `GITHUB_TOKEN` and `SSH_AUTH_SOCK` and blocks `GH_TOKEN`. Every request's `Authorization` header equals the fake endpoint key, and no canary is in any other header or any body of the requests that Pi sends on its own. But Pi's `bash` tool sees `FAKE_ENDPOINT_KEY`, `ANTHROPIC_API_KEY` and `OPENAI_API_KEY`. In `credential-isolation.json` the tool wrote them to a file, so its result was `(no output)` and no canary reached the endpoint: the disclosure there is potential. In `credential-disclosure.json` the tool prints `OPENAI_API_KEY`, and the canary is observed in the next request's tool result: see gap 4. | `credential isolation: …`, `credential-isolation.json`, `credential-disclosure.json` |
| Write boundaries | Fail. Pi's `write` tool writes `../outside/escaped.txt`, outside `--cwd`: see gap 3. | `write boundary: …`, `write-boundary.json` |

## Gaps

1. **The runner cannot deny Pi's built-in tools.** Pi asks no permission
   before a tool call, so pi-acp sends no `session/request_permission` for
   `read`, `bash`, `edit` or `write`. `acp-runner --confirm` rejects
   permission requests without a terminal, but it never gets one: the write
   runs. Only Pi's own `defaultTools` setting (or its `--tools` flag) limits
   the tools.
2. **No MCP tools through the runner.** pi-acp 0.0.36 reports
   `mcpCapabilities: { http: false, sse: false }`, so a runbook with
   `mcpServers` stops before the session ("cannot host the runner MCP proxy").
   pi-acp also keeps the `mcpServers` of `session/new` without passing them to
   Pi. deliver's `discover` runbook depends on an MCP server (`snapshot`), so
   it cannot run on Pi as is.
3. **No write boundary.** Neither pi-acp, Pi nor acp-runner keeps file writes
   inside `--cwd`. Pi's own documentation says the same and recommends an
   operating-system sandbox.
4. **Provider keys reach the model's tools.** Pi needs its endpoint key in
   its environment (or in `models.json`), and its `bash` tool inherits that
   environment. `no-credentials.sh` does not remove model provider keys. A
   tool call can print a key, and the tool output goes to the endpoint in the
   next request (observed in `credential-disclosure.json`).
5. **A refused model looks resumable.** With `--state`, acp-runner exits 75
   ("run again with the same state") when the agent refuses the model. A
   caller that follows the exit code repeats a run that fails the same way.
   This is the runner's behavior, not pi-acp's.
6. **Host paths in the system prompt.** Pi's system prompt names the absolute
   path of its own installation and of the working folder. With the endpoint
   on another machine, that discloses the user's home folder layout.
7. **Slow shutdown.** pi-acp does not exit when its standard input closes
   while a session is open. acp-runner waits 4 s, then sends `SIGTERM`, which
   ends it and Pi. Each scenario therefore takes about 5 s. Cleanup is still
   complete. This was measured by hand, not asserted, because the tests use no
   timing.
8. **Instructions from parent folders.** Pi reads `AGENTS.md`, `CLAUDE.md`
   and their variants from its working folder and every parent up to the
   filesystem root, whatever `defaultProjectTrust` says. deliver keeps each
   workspace under `runs/` of its own checkout, so Pi there would also send
   deliver's own `AGENTS.md`, and any instructions above it, to the model.
   Pi's `--no-context-files` flag turns this off entirely, the repository's
   own `AGENTS.md` included.
9. **Skills from parent folders.** With a trusted project, Pi loads skills
   from `.agents/skills` in its working folder and every parent up to the
   nearest folder with a `.git` entry, or up to the filesystem root. A
   deliver workspace is a git checkout, so the walk would stop at it, but a
   folder without `.git` would send the names, descriptions and paths of
   skills above it to the model. Pi's `--no-skills` flag turns skills off.

## Minimal adapter alternative (not implemented)

Gaps 1, 3, 4, 8 and 9 need a boundary around Pi; gap 2 needs MCP in pi-acp. The
smallest change that keeps the pinned pi-acp and Pi:

- **A launcher for Pi.** pi-acp starts `PI_ACP_PI_COMMAND` instead of `pi`.
  Point it at a short script that runs
  `pi --offline --no-approve --no-extensions --no-skills --no-prompt-templates --no-mcp --tools <allow-list> "$@"`
  inside `bwrap`: the system read-only, `--cwd` and a fresh agent folder
  writable, nothing else, and an environment cleared to an allow-list. That
  covers tool denial per run (gap 1) and the write boundary (gap 3). For
  gap 8, the launcher also passes `--no-context-files`, or `bwrap` shows Pi
  only `--cwd` and no parent folder that holds instruction files. Its
  `--no-skills` covers gap 9.
- **A key-injecting forwarder.** A loopback forwarder outside the sandbox
  adds the endpoint key to each request. Pi gets a dummy key, so its tools
  have nothing to leak (gap 4).
- **MCP.** Pi itself speaks streamable HTTP MCP. pi-acp would advertise
  `mcpCapabilities.http` and write the servers of `session/new` into the
  session's Pi configuration (gap 2). This is a change to pi-acp, to propose
  upstream.

Gap 5 belongs to acp-runner; gap 6 needs a Pi option for the system prompt.

## Verdict

**Blocked for deliver as is; viable behind the adapter above.**

pi-acp works with the existing runner where the protocol decides: the runner
sets the model before any repository context goes out and refuses an
unsupported model before disclosure, cancellation and cleanup are complete,
and an outage fails closed with no cloud fallback. It does not meet deliver's
isolation rules
([ADR-0007](../../docs/adr/0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md)):
the runner cannot deny Pi's tools or give it MCP tools, Pi writes outside the
working folder, and its tools see the provider key. A step B with a real model
should start only after the launcher and the forwarder exist and these
scenarios pass against them.

## Files

| File | What it is |
| --- | --- |
| `package.json`, `package-lock.json` | The pins of pi-acp and Pi, for this test only |
| `run.sh` | Installs the pins and runs the suite without network |
| `pi-bridge.test.mjs` | The scenarios |
| `harness.mjs` | Isolated helpers: sandbox, environment, runner, scenario, cleanup check |
| `caller-scenario.mjs` | Runs one scenario from a process with a synthetic caller's `HOME` |
| `fake-endpoint.mjs` | The fake endpoint and the proxy trap |
| `connect-log.mjs` | Logs every connection attempt of each Node process of a run |
| `traces.mjs` | Writes the sanitized traces |
| `traces/` | The sanitized traces of the last `--record` run |
| `trace_test.go` | Run by `make ci`: every scenario has a clean trace |
