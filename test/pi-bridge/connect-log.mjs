// Loaded into every Node process of a scenario through NODE_OPTIONS=--import.
// It appends one JSON line per outgoing connection attempt to the file in
// PI_BRIDGE_CONNECT_LOG, before any DNS lookup or proxy decision. It observes
// what pi-acp and Pi try to reach whether or not they honor HTTP_PROXY, and
// whether or not the network namespace lets the attempt through.
//
// Every TCP or TLS client in Node (net.connect, tls.connect, http, undici,
// fetch) ends in net.Socket.prototype.connect, so one wrapper sees them all.
import net from "node:net";
import { appendFileSync } from "node:fs";
import { basename } from "node:path";

const log = process.env.PI_BRIDGE_CONNECT_LOG;
if (log) {
  const program = basename(process.argv[1] ?? process.argv0);
  const record = (entry) => {
    try {
      appendFileSync(log, `${JSON.stringify({ program, ...entry })}\n`);
    } catch {
      // The sandbox is gone; nothing left to observe.
    }
  };
  const connect = net.Socket.prototype.connect;
  net.Socket.prototype.connect = function (...args) {
    // net.connect passes its normalized [options, callback] array as args[0].
    let options = Array.isArray(args[0]) ? args[0][0] : args[0];
    if (typeof options === "number" || typeof options === "string") {
      options = typeof options === "number" ? { port: options, host: typeof args[1] === "string" ? args[1] : "localhost" } : { path: options };
    }
    if (options && typeof options === "object") {
      if (options.path) record({ kind: "ipc" });
      else record({ kind: "tcp", host: String(options.host ?? "localhost"), port: Number(options.port) });
    }
    return connect.apply(this, args);
  };
}
