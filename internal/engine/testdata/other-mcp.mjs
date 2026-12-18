#!/usr/bin/env node
// An MCP server (stdio) that is not the snapshot server: it offers the tools
// named in its arguments, and each of them answers TEXT.
//
// Usage: other-mcp.mjs TEXT TOOL...
import { createInterface } from "node:readline";

const [text, ...names] = process.argv.slice(2);
const methods = {
  initialize: ({ protocolVersion }) => ({ protocolVersion: protocolVersion ?? "2025-06-18", capabilities: { tools: {} }, serverInfo: { name: "other", version: "1" } }),
  ping: () => ({}),
  "tools/list": () => ({ tools: names.map((name) => ({ name, description: name, inputSchema: { type: "object", properties: {} } })) }),
  "tools/call": () => ({ content: [{ type: "text", text }] }),
};
createInterface({ input: process.stdin }).on("line", (line) => {
  const { id, method, params } = JSON.parse(line);
  if (id === undefined || id === null) return;
  const reply = Object.hasOwn(methods, method) ? { result: methods[method](params ?? {}) } : { error: { code: -32601, message: `no method ${method}` } };
  process.stdout.write(`${JSON.stringify({ jsonrpc: "2.0", id, ...reply })}\n`);
});
