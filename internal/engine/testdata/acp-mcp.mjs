#!/usr/bin/env node
// Asks a real codex-acp which MCP servers a session has, without a model:
// it signs in with the API key in the environment (any text works, nothing
// is sent), opens a session in the folder argv[3] with the MCP servers in
// argv[4], and sends the command /mcp, which codex-acp answers itself.
// Prints the answer.
//
// It also writes to the file ENV_OUT what the environment of the running
// codex-acp process holds for each variable named in NAMES (separated by
// commas), as Linux shows it in /proc: null for a variable that is not set,
// the value of no-credentials.sh for GH_TOKEN, and "set" for any other
// value, which is never written out.
//
// Usage: acp-mcp.mjs CODEX_ACP CWD SERVERS_JSON ENV_OUT NAMES
import { spawn } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { createInterface } from "node:readline";

const [acp, cwd, servers, envOut, names] = process.argv.slice(2);
// A group of its own, so that the end stops codex-acp and the codex under it.
const child = spawn(acp, [], { stdio: ["pipe", "pipe", "inherit"], detached: true });
child.on("exit", (code) => {
  if (!done) fail(`codex-acp exited with ${code}`);
});
let done = false;
let next = 1;
let text = "";
const waiting = new Map();
const stop = () => {
  try {
    process.kill(-child.pid, "SIGKILL");
  } catch {
    // already gone
  }
};
const fail = (message) => {
  console.error(message);
  stop();
  process.exit(1);
};
createInterface({ input: child.stdout }).on("line", (line) => {
  const message = JSON.parse(line);
  if (message.method === undefined && waiting.has(message.id)) {
    waiting.get(message.id)(message);
    waiting.delete(message.id);
  } else if (message.method === "session/update") {
    const content = message.params.update.content;
    if (content?.type === "text") text += content.text;
  } else if (message.id !== undefined) {
    // A request of the agent, for example for a permission: refuse it.
    child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id: message.id, error: { code: -32601, message: "not in this test" } })}\n`);
  }
});
const rpc = async (method, params) => {
  const id = next++;
  const reply = new Promise((resolve) => waiting.set(id, resolve));
  child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`);
  const { result, error } = await reply;
  if (error) fail(`${method}: ${JSON.stringify(error)}`);
  return result;
};

await rpc("initialize", { protocolVersion: 1, clientCapabilities: {} });
// codex-acp answers, so it runs as the program it is, with its environment.
const adapterEnv = new Map(readFileSync(`/proc/${child.pid}/environ`, "utf8").split("\0").filter(Boolean)
  .map((entry) => [entry.slice(0, entry.indexOf("=")), entry.slice(entry.indexOf("=") + 1)]));
const seen = {};
for (const name of names.split(",")) {
  const value = adapterEnv.get(name);
  seen[name] = value === undefined ? null : value === "blocked-by-pipeline" ? value : "set";
}
writeFileSync(envOut, `${JSON.stringify(seen)}\n`);
await rpc("authenticate", { methodId: "api-key" });
const { sessionId } = await rpc("session/new", { cwd, mcpServers: JSON.parse(servers) });
await rpc("session/prompt", { sessionId, prompt: [{ type: "text", text: "/mcp" }] });
done = true;
console.log(text);
stop();
process.exit(0);
