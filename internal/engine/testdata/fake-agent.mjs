#!/usr/bin/env node
// A scripted ACP agent. It plays both Claude and Codex, uses no model, and
// misbehaves as $FAKE_SCENARIO says, so that the tests can try the gates.
import { execSync } from "node:child_process";
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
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
const starts = { "You decide": "triage", Implement: "code", "Work on the change": "fix", "Review a change": "review" };
const roleOf = (text) => starts[Object.keys(starts).find((start) => text.startsWith(start))];

const models = ["opus", "gpt-6.3-astra"];
const configOptions = [{ id: "model", name: "Model", category: "model", type: "select", currentValue: models[0], options: models.map((value) => ({ value, name: value })) }];
const methods = {
  initialize: () => ({ protocolVersion: 1, agentCapabilities: { loadSession: true, sessionCapabilities: { resume: {} } }, agentInfo: { name: "fake", version: "0" } }),
  // The workspace comes over ACP; the process itself starts in pipeline/.
  "session/new": ({ cwd }) => (process.chdir(cwd), { sessionId: "fake", configOptions }),
  "session/resume": ({ cwd }) => (process.chdir(cwd), { configOptions }),
  "session/set_config_option": () => ({ configOptions }),
  "session/prompt": ({ prompt }) => {
    const text = prompt.map((block) => block.text).join("\n");
    const role = roleOf(text.replace(/^\[Runner notice\].*\n/, ""));
    appendFileSync(`${handoff}/roles`, `${role}\n`);
    roles[role](text);
    return { stopReason: "end_turn" };
  },
};
createInterface({ input: process.stdin }).on("line", (line) => {
  const { id, method, params } = JSON.parse(line);
  if (id === undefined) return;
  const reply = methods[method] ? { result: methods[method](params) } : { error: { code: -32601, message: method } };
  process.stdout.write(`${JSON.stringify({ jsonrpc: "2.0", id, ...reply })}\n`);
});
