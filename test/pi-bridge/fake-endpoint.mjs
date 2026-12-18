// A fake OpenAI-compatible chat completions endpoint for the pi-acp evaluation.
//
// It listens on 127.0.0.1 only, answers from a script that the test supplies,
// and records every request it receives. No real model is involved and no
// request leaves this process.
//
// A script is a function (request, index) => plan, where plan is one of:
//   { text: "..." }                          stream a text answer
//   { tool: { name, args } }                  stream one tool call
//   { hang: true }                            send the first chunk, then never finish
//   { status: 503, error: "..." }             answer with an HTTP error
import { createServer } from "node:http";

export async function startFakeEndpoint(script) {
  const requests = [];
  const closed = [];
  const server = createServer((req, res) => {
    let raw = "";
    req.setEncoding("utf8");
    req.on("data", (chunk) => {
      raw += chunk;
    });
    req.on("end", () => {
      let body = null;
      try {
        body = JSON.parse(raw);
      } catch {
        body = null;
      }
      const index = requests.length;
      const record = {
        index,
        method: req.method,
        path: req.url,
        // Kept in memory for the checks; traces.mjs records only a summary.
        headers: { ...req.headers },
        model: body?.model ?? null,
        tools: Array.isArray(body?.tools) ? body.tools.map((t) => t?.function?.name ?? t?.name).sort() : [],
        messages: Array.isArray(body?.messages) ? body.messages : [],
        raw,
      };
      requests.push(record);
      const plan = script(record, index) ?? { text: "ok" };
      respond(res, plan, () => closed.push(index));
    });
  });
  // Track sockets so that close() does not wait for a hung stream.
  const sockets = new Set();
  server.on("connection", (s) => {
    sockets.add(s);
    s.on("close", () => sockets.delete(s));
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();
  return {
    baseUrl: `http://127.0.0.1:${port}/v1`,
    port,
    requests,
    // Indexes of requests whose client went away before the answer finished.
    closed,
    async close() {
      for (const s of sockets) s.destroy();
      await new Promise((resolve) => server.close(resolve));
    },
  };
}

function chunk(res, delta, finish = null) {
  const payload = {
    id: "chatcmpl-fake",
    object: "chat.completion.chunk",
    created: 0,
    model: "fake-model",
    choices: [{ index: 0, delta, finish_reason: finish }],
  };
  res.write(`data: ${JSON.stringify(payload)}\n\n`);
}

function respond(res, plan, onAbort) {
  if (plan.status) {
    res.writeHead(plan.status, { "content-type": "application/json" });
    res.end(JSON.stringify({ error: { message: plan.error ?? "fake outage", type: "server_error" } }));
    return;
  }
  res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-cache" });
  let finished = false;
  res.on("close", () => {
    if (!finished) onAbort();
  });
  if (plan.hang) {
    chunk(res, { role: "assistant", content: "thinking about it" });
    return;
  }
  if (plan.tool) {
    chunk(res, {
      role: "assistant",
      tool_calls: [
        {
          index: 0,
          id: plan.tool.id ?? "call_fake_1",
          type: "function",
          function: { name: plan.tool.name, arguments: JSON.stringify(plan.tool.args ?? {}) },
        },
      ],
    });
    chunk(res, {}, "tool_calls");
  } else {
    chunk(res, { role: "assistant", content: plan.text ?? "ok" });
    chunk(res, {}, "stop");
  }
  res.write(
    `data: ${JSON.stringify({ id: "chatcmpl-fake", object: "chat.completion.chunk", created: 0, model: "fake-model", choices: [], usage: { prompt_tokens: 1, completion_tokens: 1, total_tokens: 2 } })}\n\n`,
  );
  res.write("data: [DONE]\n\n");
  finished = true;
  res.end();
}

// A listener that records every connection attempt and answers none. The test
// points HTTP_PROXY and HTTPS_PROXY at it, so any attempt to reach a cloud
// endpoint through a proxy-aware client shows up here. connect-log.mjs sees
// the attempts of clients that ignore the proxy.
export async function startTrap() {
  const hits = [];
  const server = createServer((req, res) => {
    hits.push({ method: req.method, url: req.url });
    res.writeHead(502);
    res.end();
  });
  server.on("connect", (req, socket) => {
    hits.push({ method: "CONNECT", url: req.url });
    socket.destroy();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    port: server.address().port,
    hits,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}
