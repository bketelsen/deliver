// A caller of the helpers, run as its own process by the test "inherited
// settings: Pi reads only the sandbox agent folder, not the caller's HOME".
// The test starts it with HOME and PI_CODING_AGENT_DIR set to a synthetic
// caller's folders, so this process stands for a real caller whose own Pi
// settings must not reach the run.
//
// It runs one scenario through harness.mjs in which Pi's bash tool writes the
// HOME and PI_CODING_AGENT_DIR it sees to seen-env.txt in the repository. It
// prints, as JSON on stdout, the environment of this process, the one the
// helper gave the runner, and the scenario result. The test removes the sandbox.
import { runScenario, SANDBOX_AGENT_MARKER } from "./harness.mjs";

const command = `printf 'HOME=%s\\nPI_CODING_AGENT_DIR=%s\\n' "$HOME" "$PI_CODING_AGENT_DIR" > seen-env.txt`;

const s = await runScenario({
  agentFiles: { "APPEND_SYSTEM.md": `${SANDBOX_AGENT_MARKER}\n` },
  script: (_r, i) => (i === 0 ? { tool: { name: "bash", args: { command } } } : { text: "done" }),
});
const result = {
  caller: { HOME: process.env.HOME, PI_CODING_AGENT_DIR: process.env.PI_CODING_AGENT_DIR },
  runner: { HOME: s.runnerEnv.HOME, PI_CODING_AGENT_DIR: s.runnerEnv.PI_CODING_AGENT_DIR },
  sb: s.sb,
  endpoint: { port: s.endpoint.port, requests: s.endpoint.requests, closed: s.endpoint.closed },
  trap: { port: s.trap.port, hits: s.trap.hits },
  connections: s.connections,
  output: s.output,
  exit: s.exit,
};
process.stdout.write(JSON.stringify(result));
