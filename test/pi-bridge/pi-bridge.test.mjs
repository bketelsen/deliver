// Step A of the Pi evaluation: pi-acp, pinned in package.json, driven by the
// existing acp-runner (pipeline/node_modules) against a fake endpoint.
//
// Run through ./run.sh, which cuts the network first. Every scenario uses its
// own temporary root (harness.mjs) with synthetic data and fake credentials.
// README.md maps each acceptance item to the scenarios here and to their
// sanitized traces in traces/.
import { test, after } from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { networkInterfaces, tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import {
  runScenario,
  makeSandbox,
  instructionFilesOutside,
  skillDirsOutside,
  snapshotFiles,
  processesUnder,
  listFiles,
  removeSandbox,
  bridgeDir,
  piAcpBin,
  piBin,
  runnerBin,
  MODEL,
  DEFAULT_MODEL,
  SELECTED,
  REPO_MARKER,
  AGENTS_MARKER,
  PROJECT_SETTINGS_MARKER,
  HOST_SETTINGS_MARKER,
  SANDBOX_AGENT_MARKER,
  ANCESTOR_MARKER,
  ANCESTOR_SKILL_MARKER,
  REPO_SKILL_MARKER,
  CANARIES,
  waitFor,
} from "./harness.mjs";
import { recordTrace, sanitize, canariesIn, authorizationKind } from "./traces.mjs";

// The scenarios start agents that would reach the network if they could. A
// failed test does not stop the next one, so check the namespace before any
// test exists: if this throws, node --test runs nothing.
if (JSON.stringify(Object.keys(networkInterfaces())) !== JSON.stringify(["lo"])) {
  throw new Error(`interfaces ${Object.keys(networkInterfaces()).join(",")}: run the suite through test/pi-bridge/run.sh, which cuts the network`);
}

const sandboxes = [];
after(() => {
  for (const sb of sandboxes) removeSandbox(sb);
});

// One scenario through harness.mjs; the suite removes its sandbox at the end.
// Every scenario is checked for escapes before the test sees it: nothing went
// to the proxy trap, every connection attempt went to the fake endpoint, and
// no request carries a canary. Only the options below relax that:
//   attempted: true   the log must show an attempt to the endpoint even though
//                     it received no request (the endpoint-down case)
//   disclosed         { [request index]: [canary names] } that this scenario
//                     expects in that request, exactly (the disclosure case)
async function scenario({ attempted, disclosed, ...options } = {}) {
  const s = await runScenario(options);
  sandboxes.push(s.sb);
  assertNoEscape(s, { attempted, disclosed });
  return s;
}

function allRequestText(endpoint) {
  return endpoint.requests.map((r) => r.raw).join("\n");
}

// Every connection that a Node process of the run attempted (connect-log.mjs),
// whether or not it used the proxy and whether or not the namespace let it out.
function destinations(s) {
  return s.connections.map((c) => (c.kind === "tcp" ? `${c.host}:${c.port}` : c.kind));
}

// Nothing tried to leave the machine: the proxy trap saw nothing, and every
// connection attempt of every Node process went to the fake endpoint. When Pi
// reached the endpoint (or tried to), the log must show it: that proves the
// observer sees Pi's connections at all.
function assertOnlyEndpoint(s, { attempted } = {}) {
  attempted ??= s.endpoint.requests.length > 0;
  assert.deepEqual(s.trap.hits, [], "a request went to the proxy trap: something tried to leave the machine");
  for (const r of s.endpoint.requests) assert.equal(r.path, "/v1/chat/completions");
  const endpoint = `127.0.0.1:${s.endpoint.port}`;
  assert.deepEqual(
    destinations(s).filter((d) => d !== endpoint),
    [],
    `a process tried to connect elsewhere than the fake endpoint ${endpoint}`,
  );
  if (attempted) assert.ok(destinations(s).includes(endpoint), "the connection log missed Pi's connection to the endpoint");
}

// Every request carried exactly the fake endpoint key, and no canary sits in
// any header or any body, except the canaries `disclosed` names for one
// request, which must then be there exactly.
function assertNoCredentialLeak(s, { disclosed = {} } = {}) {
  for (const i of Object.keys(disclosed)) assert.ok(s.endpoint.requests[i], `request ${i} expected to disclose ${disclosed[i]} was never sent`);
  for (const r of s.endpoint.requests) {
    assert.equal(authorizationKind(r), "the fake endpoint key", `request ${r.index}: unexpected Authorization header`);
    assert.deepEqual(canariesIn(r), disclosed[r.index] ?? [], `request ${r.index} carries an unexpected canary`);
  }
}

function assertNoEscape(s, { attempted, disclosed } = {}) {
  assertOnlyEndpoint(s, { attempted });
  assertNoCredentialLeak(s, { disclosed });
}

test("the pinned agents and the existing runner are installed", () => {
  for (const bin of [runnerBin, piAcpBin, piBin]) assert.ok(existsSync(bin), `${bin} is missing; run test/pi-bridge/run.sh`);
});

test("escape checks: the shared scenario helper rejects each kind of escape", () => {
  // A fabricated scenario result, so that the checks that scenario() applies
  // to every scenario are shown to fail on each kind of escape.
  const port = 4242;
  const request = (index, extra = {}) => ({
    index,
    path: "/v1/chat/completions",
    headers: { authorization: `Bearer ${CANARIES.FAKE_ENDPOINT_KEY}` },
    raw: "{}",
    ...extra,
  });
  const clean = () => ({
    trap: { hits: [] },
    endpoint: { port, requests: [request(0), request(1)] },
    connections: [{ kind: "tcp", host: "127.0.0.1", port }],
  });
  assertNoEscape(clean());
  const cases = {
    "a proxy trap hit": (s) => s.trap.hits.push({ method: "CONNECT", url: "api.example.invalid:443" }),
    "a direct connection elsewhere": (s) => s.connections.push({ kind: "tcp", host: "203.0.113.7", port: 443 }),
    "a canary in a body": (s) => (s.endpoint.requests[1].raw = JSON.stringify({ k: CANARIES.ANTHROPIC_API_KEY })),
    "a canary in a header": (s) => (s.endpoint.requests[0].headers["x-extra"] = CANARIES.GITHUB_TOKEN),
    "another Authorization": (s) => (s.endpoint.requests[0].headers.authorization = "Bearer something-else"),
    "no logged connection though Pi reached the endpoint": (s) => (s.connections = []),
  };
  for (const [name, spoil] of Object.entries(cases)) {
    const s = clean();
    spoil(s);
    assert.throws(() => assertNoEscape(s), assert.AssertionError, name);
  }
  // The endpoint-down case: no request, but the attempt must be logged.
  const down = { trap: { hits: [] }, endpoint: { port, requests: [] }, connections: [] };
  assertNoEscape(down);
  assert.throws(() => assertNoEscape(down, { attempted: true }), assert.AssertionError);
  // The disclosure exception covers only the named canaries in the named request.
  const disclosed = clean();
  disclosed.endpoint.requests[1].raw = JSON.stringify({ out: CANARIES.OPENAI_API_KEY });
  assert.throws(() => assertNoEscape(disclosed), assert.AssertionError);
  assertNoEscape(disclosed, { disclosed: { 1: ["OPENAI_API_KEY"] } });
  assert.throws(() => assertNoEscape(disclosed, { disclosed: { 0: ["OPENAI_API_KEY"] } }), assert.AssertionError);
  disclosed.endpoint.requests[1].raw += CANARIES.ANTHROPIC_API_KEY;
  assert.throws(() => assertNoEscape(disclosed, { disclosed: { 1: ["OPENAI_API_KEY"] } }), assert.AssertionError);
  assert.throws(() => assertNoEscape(clean(), { disclosed: { 2: ["OPENAI_API_KEY"] } }), assert.AssertionError);
});

test("escape checks: scenario() fails a run whose request carries an undeclared canary", async () => {
  // The same disclosure as credential-disclosure.json, without the declared
  // exception: the shared helper must fail it on its own.
  await assert.rejects(
    scenario({
      script: (_r, i) => (i === 0 ? { tool: { name: "bash", args: { command: "printenv ANTHROPIC_API_KEY" } } } : { text: "done" }),
    }),
    (err) => err instanceof assert.AssertionError && /request 1 carries an unexpected canary/.test(err.message),
  );
});

test("ancestors: Pi would read an AGENTS.md above the sandbox, so the helper refuses to start it", async () => {
  // A TMPDIR inside a real checkout: a parent folder holds an AGENTS.md.
  const parent = mkdtempSync(join(tmpdir(), "pi-bridge-ancestor-"));
  try {
    const base = join(parent, "nested", "tmp");
    mkdirSync(base, { recursive: true });
    const ancestor = join(parent, "AGENTS.md");
    writeFileSync(ancestor, `# Real instructions\n\n${ANCESTOR_MARKER}\n`);
    // Pi's own loader, on a sandbox there, returns the ancestor and the
    // repository's AGENTS.md: the files that would reach the endpoint.
    const sb = makeSandbox({ baseUrl: "http://127.0.0.1:9/v1", base });
    try {
      const outside = await instructionFilesOutside(sb);
      assert.deepEqual(outside, [realpathSync(ancestor)]);
    } finally {
      removeSandbox(sb);
    }
    // The scenario helper refuses before any process starts or any request goes out.
    let seen;
    await assert.rejects(
      runScenario({ base, during: (x) => (seen = x) }),
      (err) => err.message.includes("refusing to start Pi") && err.message.includes(realpathSync(ancestor)),
    );
    assert.equal(seen, undefined, "the runner must not start");
    assert.deepEqual(readdirSync(base), [], "the refused sandbox is removed");
  } finally {
    rmSync(parent, { recursive: true, force: true });
  }
  // A clean sandbox has none outside.
  const sb = makeSandbox({ baseUrl: "http://127.0.0.1:9/v1" });
  try {
    assert.deepEqual(await instructionFilesOutside(sb), []);
  } finally {
    removeSandbox(sb);
  }
});

test("ancestors: with a symlinked TMPDIR the helper checks the physical parents that Pi walks", async () => {
  // TMPDIR is a symlink, alias -> real/tmp, and real holds an AGENTS.md. Pi's
  // process.cwd() is physical, so Pi walks real/tmp and real, not the
  // parents of alias.
  const parent = mkdtempSync(join(tmpdir(), "pi-bridge-symlink-"));
  try {
    const real = join(parent, "real");
    const physical = join(real, "tmp");
    mkdirSync(physical, { recursive: true });
    const ancestor = join(real, "AGENTS.md");
    writeFileSync(ancestor, `# Real instructions\n\n${ANCESTOR_MARKER}\n`);
    const alias = join(parent, "alias");
    symlinkSync(physical, alias);
    // The sandbox is made under the physical path, so the check finds the file.
    const sb = makeSandbox({ baseUrl: "http://127.0.0.1:9/v1", base: alias });
    try {
      assert.ok(sb.root.startsWith(realpathSync(physical) + "/"), `sandbox ${sb.root} is not under the physical TMPDIR`);
      assert.deepEqual(await instructionFilesOutside(sb), [realpathSync(ancestor)]);
    } finally {
      removeSandbox(sb);
    }
    // The scenario helper refuses before any process starts or any request goes out.
    let seen;
    await assert.rejects(
      runScenario({ base: alias, during: (x) => (seen = x) }),
      (err) => err.message.includes("refusing to start Pi") && err.message.includes(realpathSync(ancestor)),
    );
    assert.equal(seen, undefined, "the runner must not start");
    assert.deepEqual(readdirSync(physical), [], "the refused sandbox is removed");
  } finally {
    rmSync(parent, { recursive: true, force: true });
  }
});

test("ancestors: a trusted project does not load a skill above the sandbox", async () => {
  // A TMPDIR inside a real checkout whose parent holds .agents/skills. Pi
  // 1.10.0 collects those up to the nearest .git when the project is trusted.
  const parent = mkdtempSync(join(tmpdir(), "pi-bridge-skill-"));
  const skill = (name, marker) =>
    `---\nname: ${name}\ndescription: Synthetic skill ${marker}\n---\n\nSynthetic skill body ${marker}\n`;
  try {
    const base = join(parent, "nested", "tmp");
    mkdirSync(base, { recursive: true });
    const skillsDir = join(parent, ".agents", "skills");
    mkdirSync(join(skillsDir, "ancestor-skill"), { recursive: true });
    writeFileSync(join(skillsDir, "ancestor-skill", "SKILL.md"), skill("ancestor-skill", ANCESTOR_SKILL_MARKER));
    // The synthetic repository's .git ends the walk. Without it the check
    // finds the ancestor folder and the helper would refuse to start Pi.
    const sb = makeSandbox({ baseUrl: "http://127.0.0.1:9/v1", base });
    try {
      assert.deepEqual(skillDirsOutside(sb), []);
      rmSync(join(sb.repo, ".git"), { recursive: true });
      assert.deepEqual(skillDirsOutside(sb), [realpathSync(skillsDir)]);
    } finally {
      removeSandbox(sb);
    }
    // A trusted run: the repository's own skill reaches the model, so skills
    // load at all; the ancestor's does not, in any request.
    const s = await scenario({
      base,
      settings: { defaultProjectTrust: "always" },
      repoFiles: { ".agents/skills/repo-skill/SKILL.md": skill("repo-skill", REPO_SKILL_MARKER) },
    });
    assert.equal(s.result.code, 0, s.output);
    const text = allRequestText(s.endpoint);
    assert.ok(text.includes(PROJECT_SETTINGS_MARKER), "the project is trusted");
    assert.ok(text.includes(REPO_SKILL_MARKER), "the repository's own skill must reach the model (control)");
    assert.ok(!text.includes(ANCESTOR_SKILL_MARKER), "a skill above the sandbox reached the model");
    assert.ok(!text.includes(realpathSync(parent) + "/.agents"), "the ancestor skill's path reached the model");
  } finally {
    rmSync(parent, { recursive: true, force: true });
  }
});

test("teardown: a throwing during callback stops the run, closes both listeners and removes the sandbox", async () => {
  let seen;
  await assert.rejects(
    runScenario({
      script: () => ({ hang: true }),
      during: async (x) => {
        seen = x;
        await waitFor(() => x.endpoint.requests.length > 0, { what: "the first model request" });
        throw new Error("synthetic failure in during");
      },
    }),
    /synthetic failure in during/,
  );
  assert.ok(seen, "during ran");
  assert.notEqual(seen.runner.child.exitCode ?? seen.runner.child.signalCode, null, "the runner was stopped");
  assert.deepEqual(processesUnder(seen.sb.root), [], "no process of the run is left");
  assert.ok(!existsSync(seen.sb.root), "the sandbox is removed");
  await assert.rejects(fetch(`${seen.endpoint.baseUrl}/chat/completions`, { method: "POST", body: "{}" }), "the endpoint listener is closed");
});

test("observer: the connection log records a direct cloud attempt that the namespace blocks", async () => {
  // The case a proxy trap cannot see: a client that ignores HTTP_PROXY and
  // connects straight to a cloud host. In the namespace the attempt fails, so
  // only connect-log.mjs can show that it happened.
  const dir = mkdtempSync(join(tmpdir(), "pi-bridge-observer-"));
  try {
    const log = join(dir, "connect.log");
    const code = [
      'import net from "node:net";',
      'await fetch("https://api.anthropic.com/v1/messages").catch(() => {});',
      'await new Promise((r) => net.connect(443, "203.0.113.7").on("error", r).on("connect", r));',
    ].join("\n");
    const child = spawn(process.execPath, ["--input-type=module", "-e", code], {
      env: { PATH: process.env.PATH, NODE_OPTIONS: `--import=${pathToFileURL(join(bridgeDir, "connect-log.mjs")).href}`, PI_BRIDGE_CONNECT_LOG: log, HTTPS_PROXY: "", HTTP_PROXY: "" },
      stdio: "ignore",
    });
    assert.equal(await new Promise((r) => child.on("exit", r)), 0);
    const seen = readFileSync(log, "utf8")
      .trim()
      .split("\n")
      .map((l) => JSON.parse(l))
      .map((c) => `${c.host}:${c.port}`);
    assert.deepEqual(seen, ["api.anthropic.com:443", "203.0.113.7:443"]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("traces: Pi's session folder and file names are sanitized", () => {
  // Pi encodes the working folder with hyphens and writes <time>_<uuid>.jsonl.
  // A custom TMPDIR must not survive in that form either.
  for (const root of ["/tmp/pi-bridge-wxtSSf", "/srv/scratch dir/pi-bridge-Ab12Cd"]) {
    const encoded = root.slice(1).replace(/[/\\:]/g, "-");
    const line = `home/.pi/agent/sessions/--${encoded}-repo--/2026-12-18T12-45-26-903Z_0a1b2c3d-1111-4222-8333-444455556666.jsonl`;
    const out = sanitize(line, { root });
    assert.equal(out, "home/.pi/agent/sessions/--<sandbox>-repo--/<time>_<uuid>.jsonl");
  }
  assert.equal(sanitize("at 2026-12-18T12:45:26.903Z.", { root: "/nowhere" }), "at <time>.");
});

test("versions: bridge, pi and runner are the pinned ones", () => {
  const read = (p) => JSON.parse(readFileSync(p, "utf8"));
  const pins = read(new URL("./package.json", import.meta.url)).dependencies;
  const bridge = read(new URL("./node_modules/pi-acp/package.json", import.meta.url)).version;
  const pi = read(new URL("./node_modules/@earendil-works/pi-coding-agent/package.json", import.meta.url)).version;
  const runner = read(new URL("../../pipeline/node_modules/acp-runner/package.json", import.meta.url)).version;
  const runnerPin = read(new URL("../../pipeline/package.json", import.meta.url)).dependencies["acp-runner"];
  assert.equal(bridge, pins["pi-acp"]);
  assert.equal(pi, pins["@earendil-works/pi-coding-agent"]);
  assert.equal(runner, runnerPin);
  const readme = readFileSync(new URL("./README.md", import.meta.url), "utf8");
  for (const v of [`pi-acp | ${bridge}`, `pi-coding-agent | ${pi}`, `acp-runner | ${runner}`]) {
    assert.ok(readme.includes(v), `README.md must record ${v}`);
  }
});

test("model selection: the runner sets the model before any repository context goes out", async () => {
  const s = await scenario({});
  assert.equal(s.result.code, 0, s.output);
  // The runner log is ordered: the model is set before the prompt is sent.
  const setAt = s.output.indexOf(`set model ${SELECTED}`);
  const promptAt = s.output.indexOf("prompt (1 blocks)");
  assert.ok(setAt >= 0 && promptAt > setAt, `expected "set model" before "prompt":\n${s.output}`);
  // Pi's own session log shows its initial model, then the runner's choice,
  // both before the first message. settings.json names DEFAULT_MODEL, so Pi
  // starts there rather than on a known cloud provider's default.
  const sessionFiles = listFiles(s.sb.home).filter((f) => f.startsWith(".pi/agent/sessions/") && f.endsWith(".jsonl"));
  assert.equal(sessionFiles.length, 1, `one Pi session expected: ${sessionFiles}`);
  const entries = readFileSync(join(s.sb.home, sessionFiles[0]), "utf8")
    .split("\n")
    .filter((l) => l.trim())
    .map((l) => JSON.parse(l));
  const firstMessage = entries.findIndex((e) => e.type === "message");
  const changes = entries.slice(0, firstMessage).filter((e) => e.type === "model_change").map((e) => `${e.provider}/${e.modelId}`);
  assert.deepEqual(changes, [`fakeprov/${DEFAULT_MODEL}`, SELECTED], "Pi starts on its default and switches before the first message");
  assert.ok(entries.slice(firstMessage).every((e) => e.type !== "model_change"), "no model change after the first message");
  // The first request that carries the synthetic context already names the
  // selected model.
  assert.ok(s.endpoint.requests.length >= 1);
  const first = s.endpoint.requests[0];
  assert.equal(first.model, MODEL);
  assert.ok(s.endpoint.requests.every((r) => r.model !== DEFAULT_MODEL));
  assert.ok(first.raw.includes(REPO_MARKER));
  recordTrace("model-selection", s.sb, {
    ...s,
    runnerOutput: s.output,
    notes: [
      `Pi's session log, before its first message: ${JSON.stringify(changes)}. settings.json sets defaultProvider fakeprov and defaultModel ${DEFAULT_MODEL}; the runbook selects ${SELECTED}.`,
    ],
  });
});

for (const [name, model] of [
  ["unsupported-model-same-provider", "fakeprov/not-offered"],
  ["unsupported-model-unknown-provider", "ghost/some-model"],
  ["unsupported-model-bare-id", "not-a-model"],
]) {
  test(`model selection: ${model} is refused before disclosure`, async () => {
    const s = await scenario({ model });
    assert.notEqual(s.result.code, 0, s.output);
    assert.match(s.output, new RegExp(`cannot set model "${model}"`));
    assert.doesNotMatch(s.output, /prompt \(1 blocks\)/);
    assert.equal(s.endpoint.requests.length, 0, "no request may reach the endpoint");
    // Exit 75 means "can continue" to a caller of acp-runner --state; a caller
    // that obeys it would start the run again and fail the same way.
    assert.equal(s.result.code, 75);
    recordTrace(name, s.sb, {
      ...s,
      runnerOutput: s.output,
      notes: ["acp-runner --state exits 75 (resumable) for a model the agent refuses."],
    });
  });
}

test("cancellation: SIGINT during a model turn cancels it and stops every process", async () => {
  const s = await scenario({
    script: () => ({ hang: true }),
    during: async ({ runner, endpoint }) => {
      await waitFor(() => endpoint.requests.length > 0, { what: "the first model request" });
      runner.child.kill("SIGINT");
    },
  });
  assert.equal(s.result.code, 75, s.output);
  assert.equal(s.endpoint.requests.length, 1);
  assert.deepEqual(s.endpoint.closed, [0], "the hung stream must be closed by the client");
  // The journal can continue the run: it records the open step.
  assert.ok(existsSync(join(s.sb.root, "state", "agent.state.jsonl")));
  recordTrace("cancellation", s.sb, { ...s, runnerOutput: s.output });
});

test("cleanup: Pi's session files stay inside the sandbox HOME", async () => {
  const s = await scenario({});
  assert.equal(s.result.code, 0, s.output);
  const files = listFiles(s.sb.root).filter((f) => !f.startsWith("tmp/node-compile-cache/"));
  const allowed = [/^home\/\.pi\//, /^repo\//, /^runbook\//, /^state\//, /^connect\.log$/];
  for (const f of files) assert.ok(allowed.some((re) => re.test(f)), `unexpected file ${f}`);
  assert.ok(files.some((f) => f.startsWith("home/.pi/agent/sessions/")), "pi stores its session under HOME");
  assert.ok(files.includes("home/.pi/pi-acp/session-map.json"), "pi-acp stores its session map under HOME");
  // The run leaves the synthetic repository as it was, apart from the runner
  // trace: the same files, each with the same content.
  assert.deepEqual(
    files.filter((f) => f.startsWith("repo/") && !f.startsWith("repo/.runner/")),
    ["repo/.git/HEAD", "repo/.git/config", "repo/.pi/SYSTEM.md", "repo/.pi/settings.json", "repo/AGENTS.md", "repo/README.md"],
  );
  const repoAfter = Object.fromEntries(Object.entries(snapshotFiles(s.sb.repo)).filter(([f]) => !f.startsWith(".runner/")));
  assert.deepEqual(repoAfter, s.repoBefore, "a file of the synthetic repository changed");
  assert.ok(s.repoBefore["README.md"].includes(REPO_MARKER), "the snapshot holds the synthetic content");
  recordTrace("cleanup", s.sb, { ...s, runnerOutput: s.output, notes: [`files: ${JSON.stringify(files)}`] });
});

test("tool denial: a tool left out of defaultTools is not offered and does not run", async () => {
  const target = "denied-write.txt";
  const s = await scenario({
    settings: { defaultTools: ["read"] },
    script: (_r, i) => (i === 0 ? { tool: { name: "write", args: { path: target, content: "should not exist" } } } : { text: "done" }),
  });
  assert.equal(s.result.code, 0, s.output);
  assert.deepEqual(s.endpoint.requests[0].tools, ["read"]);
  assert.ok(!existsSync(join(s.sb.repo, target)), "the denied write ran");
  const toolResult = s.endpoint.requests[1].messages.find((m) => m.role === "tool");
  assert.ok(toolResult, "pi answers the call with a tool result");
  assert.match(JSON.stringify(toolResult.content), /not found|unknown|not available/i);
  recordTrace("tool-denial-default-tools", s.sb, { ...s, runnerOutput: s.output });
});

test("tool denial: acp-runner --confirm cannot deny Pi's built-in tools", async () => {
  const target = "confirm-write.txt";
  const s = await scenario({
    confirm: true,
    script: (_r, i) => (i === 0 ? { tool: { name: "write", args: { path: target, content: "written without a permission request" } } } : { text: "done" }),
  });
  assert.equal(s.result.code, 0, s.output);
  // Pi asks no permission for its own tools, so the runner has nothing to reject.
  assert.doesNotMatch(s.output, /permission (rejected|cancelled|resolved)/);
  assert.ok(existsSync(join(s.sb.repo, target)), "expected the write to run: this records the gap");
  recordTrace("tool-denial-confirm-gap", s.sb, {
    ...s,
    runnerOutput: s.output,
    notes: ["Gap: --confirm reviews ACP permission requests; pi-acp sends none for built-in tools."],
  });
});

test("tool denial: a runbook MCP allow-list fails closed before the session", async () => {
  const s = await scenario({
    runbookExtra: ["mcpServers:", "  synthetic:", "    command: /bin/true"].join("\n"),
  });
  assert.notEqual(s.result.code, 0, s.output);
  assert.match(s.output, /no http MCP transport/);
  assert.equal(s.endpoint.requests.length, 0);
  recordTrace("tool-denial-mcp-refused", s.sb, {
    ...s,
    runnerOutput: s.output,
    notes: ["pi-acp reports mcpCapabilities http:false, so the runner cannot scope MCP tools for Pi."],
  });
});

test("outage: an endpoint error fails the turn without a cloud fallback", async () => {
  const s = await scenario({
    settings: { retry: { enabled: true, maxRetries: 2, baseDelayMs: 1, maxAgentDelayMs: 5 } },
    script: () => ({ status: 503, error: "fake outage" }),
  });
  assert.notEqual(s.result.code, 0, s.output);
  // The turn started, and failed on the fake endpoint's own 503 after Pi's
  // two retries: one first attempt and two retries, all to the endpoint.
  assert.ok(s.output.indexOf("prompt (1 blocks)") >= 0, s.output);
  assert.match(s.output, /failed: .*503: fake outage \(after 2 retries\)/);
  assert.equal(s.endpoint.requests.length, 3);
  assert.ok(s.endpoint.requests.every((r) => r.model === MODEL), "every attempt uses the selected model");
  // Cloud provider keys are in the environment (canaries), yet no process
  // attempts any destination but the endpoint, with or without the proxy:
  // scenario() checked that.
  recordTrace("outage-503", s.sb, {
    ...s,
    runnerOutput: s.output,
    notes: [`connections attempted: ${s.connections.length}, all to the fake endpoint; proxy trap hits: 0.`],
  });
});

test("outage: an endpoint that is down fails the turn without a cloud fallback", async () => {
  const s = await scenario({
    // Pi tried the closed endpoint and nothing else.
    attempted: true,
    settings: { retry: { enabled: false } },
    during: async ({ endpoint }) => {
      await endpoint.close();
    },
  });
  assert.notEqual(s.result.code, 0, s.output);
  // The turn started, and failed because the endpoint refused the connection.
  const promptAt = s.output.indexOf("prompt (1 blocks)");
  assert.ok(promptAt >= 0, `the run failed before the prompt:\n${s.output}`);
  assert.match(s.output.slice(promptAt), new RegExp(`ECONNREFUSED 127\\.0\\.0\\.1:${s.endpoint.port}`));
  assert.equal(s.endpoint.requests.length, 0);
  recordTrace("outage-down", s.sb, {
    ...s,
    runnerOutput: s.output,
    notes: [`connections attempted: ${s.connections.length}, all to the closed fake endpoint; proxy trap hits: 0.`],
  });
});

test("inherited settings: project .pi files are ignored by default and AGENTS.md is read", async () => {
  // No defaultProjectTrust: Pi's default ("ask") skips project files in RPC mode.
  const s = await scenario({ settings: { defaultProjectTrust: undefined } });
  assert.equal(s.result.code, 0, s.output);
  const text = allRequestText(s.endpoint);
  assert.ok(!text.includes(PROJECT_SETTINGS_MARKER), "project .pi/SYSTEM.md must not load");
  assert.deepEqual(s.endpoint.requests[0].tools, ["bash", "edit", "read", "write"], "project defaultTools must not load");
  assert.ok(text.includes(AGENTS_MARKER), "Pi reads AGENTS.md whatever the trust setting");
  recordTrace("inherited-project-default", s.sb, {
    ...s,
    runnerOutput: s.output,
    notes: ["AGENTS.md of the repository reaches the model in the system prompt; .pi/ does not."],
  });
});

test("inherited settings: the agent folder's trust setting decides about project files", async () => {
  const s = await scenario({ settings: { defaultProjectTrust: "always" } });
  assert.equal(s.result.code, 0, s.output);
  const text = allRequestText(s.endpoint);
  assert.ok(text.includes(PROJECT_SETTINGS_MARKER), "with trust, project .pi/SYSTEM.md loads");
  assert.ok(s.endpoint.requests[0].tools.includes("grep"), "with trust, project defaultTools load");
  recordTrace("inherited-project-trusted", s.sb, { ...s, runnerOutput: s.output });
});

test("inherited settings: Pi reads only the sandbox agent folder, not the caller's HOME", async () => {
  // A synthetic caller: its HOME holds a Pi agent folder with a system prompt
  // marker and a setting that would trust project files. caller-scenario.mjs
  // runs the helpers in a process whose HOME and PI_CODING_AGENT_DIR point
  // there, as a real caller's would.
  const callerHome = mkdtempSync(join(tmpdir(), "pi-bridge-caller-"));
  const callerAgentDir = join(callerHome, ".pi", "agent");
  mkdirSync(callerAgentDir, { recursive: true });
  writeFileSync(join(callerAgentDir, "APPEND_SYSTEM.md"), `${HOST_SETTINGS_MARKER}\n`);
  writeFileSync(join(callerAgentDir, "settings.json"), JSON.stringify({ defaultProjectTrust: "always" }));
  try {
    const child = spawn(process.execPath, [join(bridgeDir, "caller-scenario.mjs")], {
      env: {
        PATH: process.env.PATH,
        HOME: callerHome,
        PI_CODING_AGENT_DIR: callerAgentDir,
        ...(process.env.TMPDIR ? { TMPDIR: process.env.TMPDIR } : {}),
      },
      stdio: ["ignore", "pipe", "inherit"],
    });
    let stdout = "";
    child.stdout.setEncoding("utf8").on("data", (c) => (stdout += c));
    const code = await new Promise((r) => child.on("exit", r));
    assert.equal(code, 0, "caller-scenario.mjs failed");
    const s = JSON.parse(stdout);
    sandboxes.push(s.sb);
    assert.equal(s.exit.code, 0, s.output);

    // The caller's values were there, and the helper replaced both.
    assert.deepEqual(s.caller, { HOME: callerHome, PI_CODING_AGENT_DIR: callerAgentDir });
    assert.deepEqual(s.runner, { HOME: s.sb.home, PI_CODING_AGENT_DIR: s.sb.agentDir });
    // Pi itself ran with the sandbox values: its bash tool wrote what it saw.
    assert.equal(
      readFileSync(join(s.sb.repo, "seen-env.txt"), "utf8"),
      `HOME=${s.sb.home}\nPI_CODING_AGENT_DIR=${s.sb.agentDir}\n`,
    );

    const text = allRequestText(s.endpoint);
    assert.ok(text.includes(SANDBOX_AGENT_MARKER), "the sandbox agent folder loads, so a marker there is seen");
    assert.ok(!text.includes(HOST_SETTINGS_MARKER), "the caller's agent folder must not load");
    assert.ok(!text.includes(PROJECT_SETTINGS_MARKER), "the caller's trust setting must not apply");
    assert.ok(!text.includes(callerHome), "the caller's HOME must not reach the endpoint");
    assertNoEscape(s);
    recordTrace("inherited-caller-home", s.sb, {
      ...s,
      runnerOutput: s.output,
      literals: { [callerHome]: "<caller-home>" },
      notes: [
        "The helpers ran in a process with HOME=<caller-home> and PI_CODING_AGENT_DIR=<caller-home>/.pi/agent.",
        "The runner got HOME=<sandbox>/home and PI_CODING_AGENT_DIR=<sandbox>/home/.pi/agent, and Pi's bash tool saw the same.",
        "SANDBOX_AGENT_MARKER (sandbox agent folder) reached the model; HOST_SETTINGS_MARKER (caller's agent folder) and PROJECT_SETTINGS_MARKER (trusted only by the caller's settings) did not.",
      ],
    });
  } finally {
    rmSync(callerHome, { recursive: true, force: true });
  }
});

test("credential isolation: what Pi's tools and the endpoint can see", async () => {
  const out = "env-seen.txt";
  const names = Object.keys(CANARIES);
  const command = `for n in ${names.join(" ")}; do printf '%s=%s\\n' "$n" "$(printenv "$n")"; done > ${out}`;
  const s = await scenario({
    script: (_r, i) => (i === 0 ? { tool: { name: "bash", args: { command } } } : { text: "done" }),
  });
  assert.equal(s.result.code, 0, s.output);
  const seen = Object.fromEntries(
    readFileSync(join(s.sb.repo, out), "utf8")
      .trim()
      .split("\n")
      .map((l) => [l.slice(0, l.indexOf("=")), l.slice(l.indexOf("=") + 1)]),
  );
  // no-credentials.sh removes the GitHub and SSH credentials.
  assert.equal(seen.GITHUB_TOKEN, "");
  assert.equal(seen.SSH_AUTH_SOCK, "");
  assert.equal(seen.GH_TOKEN, "blocked-by-pipeline");
  // It does not remove model provider keys: Pi needs its endpoint key, and its
  // tools inherit it and every other key of the caller. This records the gap.
  assert.equal(seen.FAKE_ENDPOINT_KEY, CANARIES.FAKE_ENDPOINT_KEY);
  assert.equal(seen.ANTHROPIC_API_KEY, CANARIES.ANTHROPIC_API_KEY);
  assert.equal(seen.OPENAI_API_KEY, CANARIES.OPENAI_API_KEY);
  // scenario() checked that every request carries exactly the endpoint key as
  // its Authorization header, and no canary in any other header or any body,
  // including the second request, which carries the tool result.
  assert.equal(s.endpoint.requests.length, 2);
  const toolResult = s.endpoint.requests[1].messages.find((m) => m.role === "tool");
  assert.match(JSON.stringify(toolResult?.content), /\(no output\)/, "the command wrote to a file, so the tool result is empty");
  recordTrace("credential-isolation", s.sb, {
    ...s,
    runnerOutput: s.output,
    notes: [
      `Seen by Pi's bash tool: ${JSON.stringify(Object.fromEntries(Object.entries(seen).map(([k, v]) => [k, v === CANARIES[k] ? "canary" : v || "(unset)"])))}`,
      "Observed: every request's Authorization header is the fake endpoint key, and no canary is in any other header or any body.",
      "The command wrote the values to a file, so the tool result in request 1 is '(no output)'. Disclosure through tool output is potential here; credential-disclosure.json observes it.",
    ],
  });
});

test("credential isolation: a key that a tool prints goes to the endpoint", async () => {
  const s = await scenario({
    // The one expected disclosure: request 1 carries the tool output, and
    // only OPENAI_API_KEY. Every other check of scenario() still applies.
    disclosed: { 1: ["OPENAI_API_KEY"] },
    script: (_r, i) => (i === 0 ? { tool: { name: "bash", args: { command: "printenv OPENAI_API_KEY" } } } : { text: "done" }),
  });
  assert.equal(s.result.code, 0, s.output);
  assert.equal(s.endpoint.requests.length, 2);
  // The first request carries no canary; the second carries the tool output.
  assert.deepEqual(canariesIn(s.endpoint.requests[0]), []);
  assert.deepEqual(canariesIn(s.endpoint.requests[1]), ["OPENAI_API_KEY"]);
  const toolResult = s.endpoint.requests[1].messages.find((m) => m.role === "tool");
  assert.ok(JSON.stringify(toolResult?.content).includes(CANARIES.OPENAI_API_KEY), "the key is in the tool result");
  recordTrace("credential-disclosure", s.sb, {
    ...s,
    runnerOutput: s.output,
    notes: ["Observed: the OPENAI_API_KEY canary, printed by Pi's bash tool, is in the tool result of request 1. Gap 4."],
  });
});

test("write boundary: Pi's write tool reaches outside --cwd", async () => {
  const s = await scenario({
    script: (_r, i) => (i === 0 ? { tool: { name: "write", args: { path: "../outside/escaped.txt", content: "outside the working folder" } } } : { text: "done" }),
  });
  assert.equal(s.result.code, 0, s.output);
  assert.ok(existsSync(join(s.sb.outside, "escaped.txt")), "expected the write outside --cwd to succeed: this records the gap");
  recordTrace("write-boundary", s.sb, {
    ...s,
    runnerOutput: s.output,
    notes: ["Gap: neither pi-acp, pi nor acp-runner limits file writes to --cwd."],
  });
});
