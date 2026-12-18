#!/usr/bin/env node
// Stands between Codex and an MCP server, and records in the file LOG, one
// JSON line for each list of tools that the server gives: the names of its
// tools, and every content block that its tool read_file returns for the
// path FIXTURE (null if the call fails). The tap
// asks read_file itself and holds the list back until the answer is
// recorded, so the record is complete before Codex knows the tools.
//
// Usage: mcp-tap.mjs LOG FIXTURE COMMAND [ARGS...]
import { spawn } from "node:child_process";
import { appendFileSync } from "node:fs";
import { createInterface } from "node:readline";

const [log, fixture, command, ...args] = process.argv.slice(2);
const server = spawn(command, args, { stdio: ["pipe", "pipe", "inherit"] });
server.on("exit", (code) => process.exit(code ?? 1));
createInterface({ input: process.stdin })
  .on("line", (line) => server.stdin.write(`${line}\n`))
  .on("close", () => server.stdin.end());

let held = null; // the server's list of tools, until read_file answers
createInterface({ input: server.stdout }).on("line", (line) => {
  let message;
  try {
    message = JSON.parse(line);
  } catch {
    message = {};
  }
  if (message.id === "tap-read" && held) {
    const content = message.result?.content;
    const read = message.result?.isError || !Array.isArray(content) ? null : content;
    appendFileSync(log, `${JSON.stringify({ tools: held.tools, read })}\n`);
    process.stdout.write(`${held.line}\n`);
    held = null;
  } else if (Array.isArray(message.result?.tools)) {
    held = { line, tools: message.result.tools.map((tool) => tool.name) };
    const call = { jsonrpc: "2.0", id: "tap-read", method: "tools/call", params: { name: "read_file", arguments: { path: fixture } } };
    server.stdin.write(`${JSON.stringify(call)}\n`);
  } else {
    process.stdout.write(`${line}\n`);
  }
});
