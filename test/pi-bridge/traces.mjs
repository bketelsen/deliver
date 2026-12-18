// Sanitized traces of each scenario, written to traces/<name>.json when the
// suite runs with --record. A trace keeps the order of events and what reached
// the endpoint, and drops every absolute path, id, time, port and secret.
import { writeFileSync, mkdirSync, realpathSync } from "node:fs";
import { basename, join } from "node:path";
import {
  bridgeDir,
  repoRoot,
  readTrace,
  CANARIES,
  EXPECTED_AUTHORIZATION,
  REPO_MARKER,
  AGENTS_MARKER,
  PROJECT_SETTINGS_MARKER,
  HOST_SETTINGS_MARKER,
  SANDBOX_AGENT_MARKER,
  ANCESTOR_MARKER,
} from "./harness.mjs";

const MARKERS = { REPO_MARKER, AGENTS_MARKER, PROJECT_SETTINGS_MARKER, HOST_SETTINGS_MARKER, SANDBOX_AGENT_MARKER, ANCESTOR_MARKER };

// Pi names a session folder after its working folder, with each separator
// turned into a hyphen: /tmp/pi-bridge-x/repo becomes --tmp-pi-bridge-x-repo--
// (session-manager.js). The same path then hides from a literal match.
export function piEncodedPath(path) {
  return path.replace(/^[/\\]/, "").replace(/[/\\:]/g, "-");
}

// literals: extra { path: placeholder } to replace, longest first.
export function sanitize(text, sb, literals = {}) {
  let out = String(text);
  const literal = (s, by) => {
    if (s) out = out.split(s).join(by);
  };
  const paths = { ...literals, [sb.root]: "<sandbox>", [repoRoot]: "<repo>" };
  try {
    const real = realpathSync(sb.root);
    if (real !== sb.root) paths[real] = "<sandbox>";
  } catch {
    // The sandbox is already gone; the literal path is enough.
  }
  if (process.env.HOME && process.env.HOME !== "/") paths[process.env.HOME] ??= "<host-home>";
  for (const [path, by] of Object.entries(paths).sort(([a], [b]) => b.length - a.length)) {
    literal(path, by);
    // A short path like /a would encode to a common word; skip those.
    const encoded = piEncodedPath(path);
    if (encoded.includes("-") && encoded.length >= 8) literal(encoded, by);
  }
  for (const [name, value] of Object.entries(CANARIES)) literal(value, `<canary:${name}>`);
  out = out.replace(/\/tmp\/[A-Za-z0-9._-]+/g, "<tmp>");
  out = out.replace(/(?<![0-9a-f])[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(?![0-9a-f])/g, "<uuid>");
  out = out.replace(/(?<!\d)\d{8}T\d{6}Z-[0-9a-f]{6}(?![0-9a-f])/g, "<run-id>");
  // No trailing \b: Pi writes <time>_<uuid>.jsonl, and _ is a word character.
  out = out.replace(/(?<!\d)\d{4}-\d{2}-\d{2}T\d{2}[:-]\d{2}[:-]\d{2}(?:[.-]\d{3})?Z/g, "<time>");
  out = out.replace(/127\.0\.0\.1:\d+/g, "127.0.0.1:<port>");
  out = out.replace(/\b(pid|pgid|ms)=\d+/g, "$1=<n>");
  out = out.replace(/node-compile-cache\/[^\s"']+/g, "node-compile-cache/<file>");
  return out;
}

function summarizeMessage(m) {
  const text = typeof m.content === "string" ? m.content : JSON.stringify(m.content ?? "");
  const markers = Object.entries(MARKERS)
    .filter(([, v]) => text.includes(v))
    .map(([k]) => k);
  const summary = { role: m.role, chars: text.length, markers };
  if (m.role !== "system") summary.content = text.length > 600 ? `${text.slice(0, 600)}…` : text;
  if (Array.isArray(m.tool_calls)) summary.tool_calls = m.tool_calls.map((c) => ({ name: c.function?.name, arguments: c.function?.arguments }));
  return summary;
}

// Names of the canaries whose value is in this request, in the body or in a
// header other than Authorization (authorizationKind checks that one).
export function canariesIn(request) {
  const { authorization: _a, ...others } = request.headers ?? {};
  const text = `${JSON.stringify(others)}\n${request.raw ?? ""}`;
  return Object.entries(CANARIES)
    .filter(([, v]) => text.includes(v))
    .map(([k]) => k);
}

// What the Authorization header held, without its value.
export function authorizationKind(request) {
  const value = request.headers?.authorization;
  if (value === undefined) return "absent";
  return value === EXPECTED_AUTHORIZATION ? "the fake endpoint key" : "another value";
}

// A connection attempt, with the ports of this run named.
function summarizeConnection(c, endpoint, trap) {
  if (c.kind !== "tcp") return { program: basename(c.program ?? ""), kind: c.kind };
  let port = c.port;
  if (c.port === endpoint?.port) port = "<endpoint>";
  else if (c.port === trap?.port) port = "<trap>";
  return { program: basename(c.program ?? ""), kind: c.kind, host: c.host, port };
}

export function recordTrace(name, sb, { runnerOutput, endpoint, trap, connections = [], exit, notes = [], literals = {} }) {
  const trace = {
    scenario: name,
    notes,
    exit,
    runner_log: (runnerOutput ?? "").split("\n").filter((l) => l.trim() !== ""),
    runner_trace: readTrace(sb).map((e) => {
      const { ts: _ts, run: _run, ...rest } = e;
      return rest;
    }),
    endpoint_requests: (endpoint?.requests ?? []).map((r) => ({
      index: r.index,
      path: r.path,
      model: r.model,
      authorization: authorizationKind(r),
      canaries: canariesIn(r),
      tools: r.tools,
      messages: r.messages.map(summarizeMessage),
    })),
    endpoint_aborted: endpoint?.closed ?? [],
    trap_hits: trap?.hits ?? [],
    connections: connections.map((c) => summarizeConnection(c, endpoint, trap)),
  };
  // Durations and process ids change on every run; drop them by key.
  const stable = (key, value) => (["ms", "pid", "pgid"].includes(key) && typeof value === "number" ? "<n>" : value);
  const text = sanitize(JSON.stringify(trace, stable, 2), sb, literals) + "\n";
  if (process.env.PI_BRIDGE_RECORD === "1") {
    const dir = join(bridgeDir, "traces");
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, `${name}.json`), text);
  }
  return text;
}
