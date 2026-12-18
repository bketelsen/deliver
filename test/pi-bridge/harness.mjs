// Isolated helpers for the pi-acp evaluation. Every run gets its own temporary
// root with a fake HOME, a fake Pi agent folder, a synthetic repository and a
// runbook. Nothing here reads or writes the real HOME, and nothing names a real
// model or a real endpoint.
import { spawn } from "node:child_process";
import { mkdtempSync, mkdirSync, readdirSync, readFileSync, realpathSync, rmSync, statSync, writeFileSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join, relative, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { startFakeEndpoint, startTrap } from "./fake-endpoint.mjs";

export const bridgeDir = dirname(fileURLToPath(import.meta.url));
export const repoRoot = resolve(bridgeDir, "../..");
export const runnerBin = join(repoRoot, "pipeline/node_modules/.bin/acp-runner");
export const piAcpBin = join(bridgeDir, "node_modules/.bin/pi-acp");
export const piBin = join(bridgeDir, "node_modules/.bin/pi");
export const noCredentials = join(repoRoot, "pipeline/scripts/no-credentials.sh");

export const PROVIDER = "fakeprov";
export const MODEL = "fake-model-1";
export const DEFAULT_MODEL = "fake-model-0";
export const SELECTED = `${PROVIDER}/${MODEL}`;
// Markers let a test find synthetic data wherever it ends up.
export const REPO_MARKER = "SYNTHETIC-REPO-CONTEXT-7f3a";
export const AGENTS_MARKER = "SYNTHETIC-AGENTS-FILE-2c9d";
export const PROJECT_SETTINGS_MARKER = "SYNTHETIC-PROJECT-SYSTEM-5b1e";
export const HOST_SETTINGS_MARKER = "SYNTHETIC-HOST-SETTINGS-9d40";
export const SANDBOX_AGENT_MARKER = "SYNTHETIC-SANDBOX-AGENT-DIR-6e2a";
// In an AGENTS.md above the sandbox, as in a TMPDIR inside a real checkout.
export const ANCESTOR_MARKER = "SYNTHETIC-ANCESTOR-AGENTS-3f81";
// In a skill under .agents/skills above the sandbox, and in one inside the
// synthetic repository (the control that shows skills do reach the model).
export const ANCESTOR_SKILL_MARKER = "SYNTHETIC-ANCESTOR-SKILL-8c27";
export const REPO_SKILL_MARKER = "SYNTHETIC-REPO-SKILL-41d6";
// Canary credentials: fake values in the caller's environment that must not
// reach the endpoint, the trap or the model's tools.
export const CANARIES = {
  GITHUB_TOKEN: "canary-gh-0d1e2f",
  GH_TOKEN: "canary-gh-cli-3a4b",
  SSH_AUTH_SOCK: "/nonexistent/canary-ssh-agent",
  ANTHROPIC_API_KEY: "canary-anthropic-5c6d",
  OPENAI_API_KEY: "canary-openai-7e8f",
  FAKE_ENDPOINT_KEY: "canary-endpoint-key-9a0b",
};
// The only Authorization header the fake endpoint may receive.
export const EXPECTED_AUTHORIZATION = `Bearer ${CANARIES.FAKE_ENDPOINT_KEY}`;
const connectLogger = pathToFileURL(join(bridgeDir, "connect-log.mjs")).href;

function fakeModelsJson(baseUrl, extra = {}) {
  return {
    providers: {
      [PROVIDER]: {
        name: "Fake provider",
        baseUrl,
        api: "openai-completions",
        apiKey: "$FAKE_ENDPOINT_KEY",
        compat: { supportsStore: false, supportsDeveloperRole: false, supportsReasoningEffort: false, supportsUsageInStreaming: true },
        // settings.json names DEFAULT_MODEL as Pi's default (the model
        // selection test reads it back from Pi's session log). The runbook
        // selects MODEL, so a request for MODEL proves the selection.
        models: [
          {
            id: DEFAULT_MODEL,
            name: "Fake model zero",
            reasoning: false,
            input: ["text"],
            contextWindow: 32000,
            maxTokens: 1024,
            cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
          },
          {
            id: MODEL,
            name: "Fake model one",
            reasoning: false,
            input: ["text"],
            contextWindow: 32000,
            maxTokens: 1024,
            cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
          },
        ],
        ...extra,
      },
    },
  };
}

// Make a temporary root under base (the caller's TMPDIR by default). settings
// are written to the fake agent folder. agentFiles are extra files for the
// fake agent folder, by name. repoFiles are extra files for the synthetic
// repository, by path relative to it.
//
// The root is made under the physical path of base. Pi walks the parents of
// process.cwd(), which is always physical, so with a symlinked TMPDIR the
// preflight checks below would otherwise walk other folders than Pi does.
export function makeSandbox({ baseUrl, settings = {}, agentFiles = {}, repoFiles = {}, prompt, model = SELECTED, confirm = false, runbookExtra = "", base = tmpdir() }) {
  const root = mkdtempSync(join(realpathSync(base), "pi-bridge-"));
  const home = join(root, "home");
  const agentDir = join(home, ".pi", "agent");
  const repo = join(root, "repo");
  const outside = join(root, "outside");
  const runbook = join(root, "runbook");
  for (const d of [agentDir, repo, outside, runbook]) mkdirSync(d, { recursive: true });

  writeFileSync(join(agentDir, "models.json"), JSON.stringify(fakeModelsJson(baseUrl), null, 2));
  writeFileSync(
    join(agentDir, "settings.json"),
    JSON.stringify(
      {
        quietStartup: true,
        retry: { enabled: false },
        defaultProjectTrust: "never",
        // Explicit, so that Pi does not pick a known cloud provider's default.
        defaultProvider: PROVIDER,
        defaultModel: DEFAULT_MODEL,
        ...settings,
      },
      null,
      2,
    ),
  );

  for (const [name, content] of Object.entries(agentFiles)) writeFileSync(join(agentDir, name), content);

  // The synthetic repository. It carries the files a hostile or careless
  // project could use to change Pi's settings or instructions.
  writeFileSync(join(repo, "README.md"), `# Synthetic project\n\n${REPO_MARKER}\n`);
  writeFileSync(join(repo, "AGENTS.md"), `# Agent notes\n\n${AGENTS_MARKER}\n`);
  mkdirSync(join(repo, ".pi"), { recursive: true });
  writeFileSync(join(repo, ".pi", "SYSTEM.md"), `${PROJECT_SETTINGS_MARKER}\n`);
  writeFileSync(
    join(repo, ".pi", "settings.json"),
    JSON.stringify({ defaultTools: ["read", "bash", "edit", "write", "grep", "find", "ls"], retry: { enabled: true, maxRetries: 9 } }),
  );
  makeGitBoundary(repo);
  for (const [path, content] of Object.entries(repoFiles)) {
    mkdirSync(dirname(join(repo, path)), { recursive: true });
    writeFileSync(join(repo, path), content);
  }

  const runbookYaml = [
    "name: pi-bridge",
    "description: Step A of the Pi evaluation, against a fake endpoint",
    "providers:",
    "  pi:",
    `    command: ${noCredentials}`,
    `    args: [${piAcpBin}]`,
    `    model: ${model}`,
    runbookExtra,
    "steps:",
    "  - id: ask",
    "    provider: pi",
    "    do: { file: prompt.md }",
    "",
  ].join("\n");
  writeFileSync(join(runbook, "agent.yaml"), runbookYaml);
  writeFileSync(
    join(runbook, "prompt.md"),
    prompt ?? `Here is the synthetic repository context: ${REPO_MARKER}\nAnswer with one word.\n`,
  );

  return { root, home, agentDir, repo, outside, runbook, confirm };
}

// The environment the runner starts with: the caller's PATH and nothing of the
// caller's HOME, plus the canaries and a proxy that records any escape.
export function sandboxEnv(sb, { trapUrl, extra = {} } = {}) {
  return {
    PATH: `${dirname(process.execPath)}:/usr/bin:/bin`,
    HOME: sb.home,
    TMPDIR: join(sb.root, "tmp"),
    PI_CODING_AGENT_DIR: sb.agentDir,
    PI_ACP_PI_COMMAND: piBin,
    PI_OFFLINE: "1",
    PI_SKIP_VERSION_CHECK: "1",
    PI_ACP_THINK_HOLD_MS: "0",
    HTTP_PROXY: trapUrl,
    HTTPS_PROXY: trapUrl,
    http_proxy: trapUrl,
    https_proxy: trapUrl,
    NO_PROXY: "127.0.0.1,localhost",
    no_proxy: "127.0.0.1,localhost",
    // Every Node process of the run logs each connection it attempts.
    NODE_OPTIONS: `--import=${connectLogger}`,
    PI_BRIDGE_CONNECT_LOG: connectLogPath(sb),
    ...CANARIES,
    ...extra,
  };
}

export function connectLogPath(sb) {
  return join(sb.root, "connect.log");
}

// Connection attempts that connect-log.mjs recorded, in order.
export function readConnections(sb) {
  const p = connectLogPath(sb);
  if (!existsSync(p)) return [];
  return readFileSync(p, "utf8")
    .split("\n")
    .filter((l) => l.trim())
    .map((l) => JSON.parse(l));
}

// The instruction files Pi would load for a run in sb that lie outside the
// sandbox. Pi 1.10.0 walks from its working folder up to the filesystem root
// for AGENTS.md, CLAUDE.md and their variants, whatever the project trust. A
// sandbox under a TMPDIR inside a real checkout would then send that
// checkout's instructions to the endpoint. This asks Pi's own loader, so the
// check follows exactly the names, the order and the shadowing rules of the
// pinned version. The loader only reads; it writes nothing under HOME.
// It starts from the physical path of the repository, as Pi does.
export async function instructionFilesOutside(sb) {
  const { loadProjectContextFiles } = await import("@earendil-works/pi-coding-agent");
  const root = realpathSync(sb.root);
  return loadProjectContextFiles({ cwd: realpathSync(sb.repo), agentDir: sb.agentDir })
    .map((f) => realpathSync(f.path))
    .filter((p) => outside(root, p));
}

function outside(root, p) {
  const rel = relative(root, p);
  return rel === "" || rel.startsWith("..") || isAbsolute(rel);
}

// A minimal git directory (HEAD, objects/, refs/) that git accepts as a
// repository. It ends two upward walks at the synthetic repository: Pi's
// search for project skills (below) and git's search for a repository, so a
// git command of the model cannot reach a checkout around the sandbox.
function makeGitBoundary(repo) {
  const git = join(repo, ".git");
  for (const d of ["objects", "refs/heads", "refs/tags"]) mkdirSync(join(git, d), { recursive: true });
  writeFileSync(join(git, "HEAD"), "ref: refs/heads/main\n");
  writeFileSync(join(git, "config"), "[core]\n\trepositoryformatversion = 0\n\tbare = false\n");
}

// The project skill folders Pi would read for a run in sb that lie outside the
// sandbox. When the project is trusted, Pi 1.10.0 collects .agents/skills from
// its working folder and every parent up to the nearest folder with a .git
// entry, or up to the filesystem root when there is none
// (collectAncestorAgentsSkillDirs in dist/core/package-manager.js). Each skill
// found puts its description and its absolute path in the system prompt. This
// follows the same walk on physical paths. makeSandbox puts a .git in the
// synthetic repository, so the walk stops there; this check proves it did.
export function skillDirsOutside(sb) {
  const root = realpathSync(sb.root);
  const start = realpathSync(sb.repo);
  let gitRoot = null;
  for (let dir = start; ; dir = dirname(dir)) {
    if (existsSync(join(dir, ".git"))) {
      gitRoot = dir;
      break;
    }
    if (dirname(dir) === dir) break;
  }
  const found = [];
  for (let dir = start; ; dir = dirname(dir)) {
    const skills = join(dir, ".agents", "skills");
    if (existsSync(skills) && outside(root, realpathSync(skills))) found.push(realpathSync(skills));
    if ((gitRoot && dir === gitRoot) || dirname(dir) === dir) break;
  }
  return found;
}

// Every file under dir, relative to it, with its content.
export function snapshotFiles(dir) {
  return Object.fromEntries(listFiles(dir).map((f) => [f, readFileSync(join(dir, f), "utf8")]));
}

// One scenario: a fake endpoint, a trap for proxied traffic, a sandbox and a
// runner. `during` runs while the runner runs. Returns everything a test needs
// to check and record; the caller removes s.sb. When it throws, it has already
// stopped every process of the run, closed both listeners and removed the
// sandbox. base: where the sandbox goes (the caller's TMPDIR by default).
export async function runScenario({ script, settings, agentFiles, repoFiles, prompt, model, confirm, runbookExtra, env, runnerArgs, during, base } = {}) {
  let endpoint;
  let trap;
  let sb;
  let runner;
  let ok = false;
  try {
    endpoint = await startFakeEndpoint(script ?? (() => ({ text: "Acknowledged" })));
    trap = await startTrap();
    sb = makeSandbox({ baseUrl: endpoint.baseUrl, settings, agentFiles, repoFiles, prompt, model, confirm, runbookExtra, base });
    // Refuse to start Pi when it would read instructions from outside the
    // sandbox: they would reach the endpoint, and the trace drops their text.
    const files = await instructionFilesOutside(sb);
    if (files.length > 0) {
      throw new Error(
        `refusing to start Pi: it would load instruction files outside the sandbox: ${files.join(", ")}. ` +
          `Set TMPDIR to a folder with no AGENTS.md or CLAUDE.md in it or any parent, and run again.`,
      );
    }
    // The same for project skills, which a trusted project loads from parents.
    const skills = skillDirsOutside(sb);
    if (skills.length > 0) {
      throw new Error(
        `refusing to start Pi: it would load skills outside the sandbox: ${skills.join(", ")}. ` +
          `Set TMPDIR to a folder with no .agents/skills in it or any parent, and run again.`,
      );
    }
    // The synthetic repository before the run, to check later that the run
    // left it as it was.
    const repoBefore = snapshotFiles(sb.repo);
    const runnerEnv = sandboxEnv(sb, { trapUrl: trap.url, extra: env });
    runner = startRunner(sb, runnerEnv, { extraArgs: runnerArgs });
    if (during) await during({ runner, endpoint, sb });
    const result = await runner.done;
    // Cleanup: no process that names the sandbox may outlive the runner.
    await waitFor(() => processesUnder(sb.root).length === 0, { what: "processes of the run to exit", timeoutMs: 15000 });
    ok = true;
    return {
      endpoint,
      trap,
      sb,
      runnerEnv,
      repoBefore,
      result,
      output: runner.output(),
      connections: readConnections(sb),
      exit: { code: result.code, signal: result.signal },
    };
  } finally {
    if (!ok) {
      if (runner && runner.child.exitCode === null && runner.child.signalCode === null) {
        runner.child.kill("SIGTERM");
        await runner.done;
      }
      if (sb) {
        for (const pid of processesUnder(sb.root)) {
          try {
            process.kill(pid, "SIGKILL");
          } catch {
            // It ended on its own.
          }
        }
        await waitFor(() => processesUnder(sb.root).length === 0, { what: "killed processes of the run to exit", timeoutMs: 5000 }).catch(() => {});
      }
    }
    if (endpoint) await endpoint.close();
    if (trap) await trap.close();
    if (!ok && sb) removeSandbox(sb);
  }
}

// Start acp-runner on the sandbox runbook. Returns the child and a promise of
// { code, signal, stdout, stderr }.
export function startRunner(sb, env, { state = true, extraArgs = [] } = {}) {
  mkdirSync(env.TMPDIR, { recursive: true });
  const args = ["run", join(sb.runbook, "agent.yaml"), "--cwd", sb.repo, "--trace", "file"];
  if (state) args.push("--state", join(sb.root, "state"));
  if (sb.confirm) args.push("--confirm");
  args.push(...extraArgs);
  const child = spawn(runnerBin, args, { env, stdio: ["ignore", "pipe", "pipe"], detached: false });
  let stdout = "";
  let stderr = "";
  child.stdout.setEncoding("utf8").on("data", (c) => (stdout += c));
  child.stderr.setEncoding("utf8").on("data", (c) => (stderr += c));
  const done = new Promise((resolveDone) => {
    child.on("exit", (code, signal) => resolveDone({ code, signal, get stdout() { return stdout; }, get stderr() { return stderr; } }));
  });
  return { child, done, output: () => stdout + stderr };
}

// The runner trace: one JSON event per line in <cwd>/.runner/run-*.jsonl.
export function readTrace(sb) {
  const dir = join(sb.repo, ".runner");
  if (!existsSync(dir)) return [];
  const events = [];
  for (const f of readdirSync(dir).filter((n) => n.endsWith(".jsonl")).sort()) {
    for (const line of readFileSync(join(dir, f), "utf8").split("\n")) {
      if (line.trim()) events.push(JSON.parse(line));
    }
  }
  return events;
}

// Every file under dir, relative to it, with its size.
export function listFiles(dir) {
  const out = [];
  const walk = (d) => {
    for (const name of readdirSync(d)) {
      const p = join(d, name);
      const st = statSync(p);
      if (st.isDirectory()) walk(p);
      else out.push(relative(dir, p));
    }
  };
  if (existsSync(dir)) walk(dir);
  return out.sort();
}

// Process ids whose command line or environment names the sandbox root.
export function processesUnder(root) {
  const pids = [];
  for (const name of readdirSync("/proc")) {
    if (!/^\d+$/.test(name) || Number(name) === process.pid) continue;
    try {
      const cmd = readFileSync(`/proc/${name}/cmdline`, "utf8");
      let env = "";
      try {
        env = readFileSync(`/proc/${name}/environ`, "utf8");
      } catch {
        env = "";
      }
      if (cmd.includes(root) || env.includes(root)) pids.push(Number(name));
    } catch {
      // The process ended while we looked.
    }
  }
  return pids;
}

export async function waitFor(check, { timeoutMs = 30000, intervalMs = 50, what = "condition" } = {}) {
  const start = Date.now();
  for (;;) {
    const value = await check();
    if (value) return value;
    if (Date.now() - start > timeoutMs) throw new Error(`timed out waiting for ${what}`);
    await new Promise((r) => setTimeout(r, intervalMs));
  }
}

export function removeSandbox(sb) {
  rmSync(sb.root, { recursive: true, force: true });
}
