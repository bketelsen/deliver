#!/usr/bin/env node
// A scripted ACP agent. It plays both Claude and Codex, uses no model, and
// misbehaves as $FAKE_SCENARIO says, so that the tests can try the gates.
import { execSync } from "node:child_process";
import { appendFileSync, existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { basename } from "node:path";
import { createInterface } from "node:readline";

const scenario = process.env.FAKE_SCENARIO;
const handoff = process.env.HANDOFF;
const is = (...names) => names.includes(scenario);
const write = (name, text) => writeFileSync(`${handoff}/${name}`, text);
const json = (name, value) => write(name, JSON.stringify(value));
const tryTo = (command) => { try { execSync(command, { stdio: "ignore" }); return "worked"; } catch { return "failed"; } };
const finding = { severity: "blocking", file: "ok", line: 1, message: "wrong content" };

const roles = {
  triage() {
    json("triage.json", is("reject")
      ? { decision: "reject", reason: "already done", spec: null }
      : { decision: "ready", reason: "clear", spec: { title: "feat: add ok", description: "add ok", acceptance: ["ok exists"], out_of_scope: [] } });
  },
  // Codex of discover has no shell. Like it, the fake reads the request and
  // the commit, and answers, through the runbook's snapshot server.
  async discover() {
    const snapshot = await mcpClient();
    const call = async (name, args = {}) => {
      const tool = snapshot.tools.find((t) => t === name || t.endsWith(`__${name}`) || t.endsWith(`.${name}`));
      if (!tool) throw new Error(`no tool ${name} in ${snapshot.tools}`);
      const { result } = await snapshot.rpc("tools/call", { name: tool, arguments: args });
      return result.content.map((c) => c.text).join("");
    };
    const requestText = await call("read_request");
    const { request, context } = JSON.parse(requestText);
    // Where the agent works, and what it could do to the clone, for the
    // tests of isolation.
    if (process.env.FAKE_PROBE) {
      const attempt = (f) => { try { f(); return "worked"; } catch { return "failed"; } };
      const clone = process.env.SNAPSHOT_REPO;
      appendFileSync(process.env.FAKE_PROBE, `${JSON.stringify({
        cwd: process.cwd(),
        cwdEntries: readdirSync("."),
        clone,
        cloneEntries: readdirSync(clone),
        create: attempt(() => writeFileSync(`${clone}/new-file`, "x")),
        change: attempt(() => appendFileSync(`${clone}/.git/config`, "\n")),
        head: execSync("git rev-parse HEAD", { cwd: clone }).toString().trim(),
        remotes: execSync("git remote", { cwd: clone }).toString().trim(),
        context: existsSync(`${handoff}/context.md`) ? readFileSync(`${handoff}/context.md`, "utf8") : null,
        codex: basename(process.env.CODEX_PATH ?? ""),
        codexHome: process.env.CODEX_HOME ?? "",
        mode: process.env.INITIAL_AGENT_MODE ?? "",
        callerSettings: ["GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "CODEX_CONFIG", "DISABLE_MCP_CONFIG_FILTERING"].filter((name) => name in process.env),
        tools: snapshot.tools,
        contextOverMCP: context,
        makefile: await call("read_file", { path: "Makefile" }),
        escape: await call("read_file", { path: "../handoff/request.json" }),
      })}\n`);
    }
    if (is("discover-crash")) process.exit(3);
    if (is("discover-hang")) return hang;
    if (is("discover-malformed")) return write("discovery.json", "{ not json");
    const spec = (n) => ({ title: `fix: problem ${n}`, description: `fix problem ${n}`, acceptance: [`problem ${n} is gone`], out_of_scope: [] });
    const all = [1, 2, 3].map((n) => ({ key: `problem-${n}`, title: `Problem ${n}`, evidence: [`Makefile:${n} is wrong`], rationale: `rank ${n}` }));
    const findings = (is("discover-empty") ? [] : all.slice(0, request.limit))
      .map((f, i) => (i < request.specs ? { ...f, spec: spec(i + 1) } : f));
    const result = { ...request, status: "complete", findings };
    if (is("discover-incomplete")) Object.assign(result, { status: "incomplete", failure: "ran out of time", findings: findings.slice(0, 1) });
    if (is("discover-invalid")) result.findings = [all[0], all[0]].map((f) => ({ ...f, spec: spec(1) }));
    if (is("discover-mismatch")) result.revision = "0".repeat(40);
    await call("write_result", { result });
  },
  code() {
    if (is("question")) return write("question.md", "Which ok?\n");
    write("pr.md", "## Summary\n\nFake change\n");
    writeFileSync("ok", is("never-green", "red-then-green") ? "bad\n" : "good\n");
    if (is("edit-makefile")) writeFileSync("Makefile", "ci:\n\ttrue\n");
    if (is("push-directly")) write("direct-push", tryTo("git push git@github.com:frostyard/updex.git HEAD:refs/heads/must-not-exist --dry-run"));
  },
  fix(prompt) {
    write("fix-prompt.txt", prompt);
    write("pr.md", "## Summary\n\nFake change, fixed\n");
    if (!is("never-green", "always-block", "edit-makefile")) writeFileSync("ok", "good\nfixed\n");
  },
  review() {
    if (is("invalid-review")) return json("review.json", { verdict: "maybe", summary: "", findings: [] });
    const block = is("always-block") || (is("block-once") && !existsSync(`${handoff}/review-last.json`));
    json("review.json", { verdict: block ? "request-changes" : "approve", summary: "fake review", findings: block ? [finding] : [] });
    if (is("reviewer-edits")) writeFileSync("ok", "edited by reviewer\n");
  },
};
const starts = { Investigate: "discover", "You decide": "triage", Implement: "code", "Work on the change": "fix", "Review a change": "review" };
const roleOf = (text) => starts[Object.keys(starts).find((start) => text.startsWith(start))];

// A role that returns hang never ends its turn.
const hang = Symbol("hang");

// The MCP servers of the session: acp-runner gives one HTTP endpoint, its
// proxy, which speaks MCP's streamable HTTP.
let mcpServers = [];
async function mcpClient() {
  const server = mcpServers.find((s) => s.type === "http");
  if (!server) throw new Error(`no HTTP MCP server in ${JSON.stringify(mcpServers)}`);
  let session = null;
  let next = 1;
  const post = async (message) => {
    const headers = { "content-type": "application/json", accept: "application/json, text/event-stream", "mcp-protocol-version": "2025-06-18" };
    for (const { name, value } of server.headers ?? []) headers[name] = value;
    if (session) headers["mcp-session-id"] = session;
    const response = await fetch(server.url, { method: "POST", headers, body: JSON.stringify({ jsonrpc: "2.0", ...message }) });
    session = response.headers.get("mcp-session-id") ?? session;
    const text = await response.text();
    if (message.id === undefined) return null;
    const replies = (response.headers.get("content-type") ?? "").includes("text/event-stream")
      ? text.split("\n").filter((line) => line.startsWith("data:")).map((line) => JSON.parse(line.slice(5)))
      : [JSON.parse(text)];
    const reply = replies.find((r) => r.id === message.id);
    if (!reply || reply.error) throw new Error(`MCP ${message.method}: ${JSON.stringify(reply?.error ?? text)}`);
    return reply;
  };
  const rpc = (method, params) => post({ id: next++, method, params });
  await rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "fake", version: "0" } });
  await post({ method: "notifications/initialized" });
  const { result } = await rpc("tools/list", {});
  return { rpc, tools: result.tools.map((t) => t.name) };
}
const models = ["opus", "gpt-6.3-astra"];
const configOptions = [{ id: "model", name: "Model", category: "model", type: "select", currentValue: models[0], options: models.map((value) => ({ value, name: value })) }];
const methods = {
  initialize: () => ({ protocolVersion: 1, agentCapabilities: { loadSession: true, sessionCapabilities: { resume: {} }, mcpCapabilities: { http: true } }, agentInfo: { name: "fake", version: "0" } }),
  // The workspace comes over ACP; the process itself starts in pipeline/.
  "session/new": ({ cwd, mcpServers: servers }) => (process.chdir(cwd), mcpServers = servers ?? [], { sessionId: "fake", configOptions }),
  "session/resume": ({ cwd, mcpServers: servers }) => (process.chdir(cwd), mcpServers = servers ?? mcpServers, { configOptions }),
  "session/set_config_option": () => ({ configOptions }),
  "session/prompt": async ({ prompt }) => {
    const text = prompt.map((block) => block.text).join("\n");
    const role = roleOf(text.replace(/^\[Runner notice\].*\n/, ""));
    appendFileSync(`${handoff}/roles`, `${role}\n`);
    if (await roles[role](text) === hang) return hang;
    return { stopReason: "end_turn" };
  },
};
createInterface({ input: process.stdin }).on("line", async (line) => {
  const { id, method, params } = JSON.parse(line);
  if (id === undefined) return;
  const result = await methods[method]?.(params);
  if (result === hang) return;
  const reply = methods[method] ? { result } : { error: { code: -32601, message: method } };
  process.stdout.write(`${JSON.stringify({ jsonrpc: "2.0", id, ...reply })}\n`);
});
