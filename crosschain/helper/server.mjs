// The helper over HTTP, for stelfin and nobody else: run it where only stelfin
// can reach it.

import { createServer } from "node:http";
import { Refusal, Unavailable } from "./bridge.mjs";

const MAX_BODY = 4096;

async function body(req) {
  const chunks = [];
  let size = 0;
  for await (const chunk of req) {
    size += chunk.length;
    if (size > MAX_BODY) throw new Refusal("too_large", "That request is too large.");
    chunks.push(chunk);
  }
  try {
    const parsed = JSON.parse(Buffer.concat(chunks).toString("utf8"));
    if (parsed && typeof parsed === "object") return parsed;
  } catch {
    // Said below, whichever way it could not be read.
  }
  throw new Refusal("unreadable", "That request could not be read.");
}

export function serve(bridge, log = console.error) {
  return createServer(async (req, res) => {
    const reply = (status, value) => {
      res.writeHead(status, { "content-type": "application/json", "cache-control": "no-store" });
      res.end(JSON.stringify(value));
    };
    const { pathname } = new URL(req.url, "http://helper");
    const at = `${req.method} ${pathname}`;
    try {
      if (at === "GET /healthz") return reply(200, { ok: true });
      if (at === "POST /v1/recipient") return reply(200, bridge.recipient(await body(req)));
      if (at === "POST /v1/prepare") return reply(200, await bridge.prepare(await body(req)));
      if (at.startsWith("GET /v1/delivery/")) return reply(200, await bridge.delivery(pathname.slice("/v1/delivery/".length)));
      return reply(404, { code: "not_found", message: "No such thing here." });
    } catch (err) {
      if (err instanceof Refusal) return reply(422, { code: err.code, message: err.message });
      // An outage is one line. Anything else is a fault here, and wants its stack.
      const outage = err instanceof Unavailable;
      log(`${at}: ${outage ? [err.message, err.cause?.message].filter(Boolean).join(": ") : (err.stack ?? err)}`);
      return reply(outage ? 503 : 500, { code: "unavailable", message: "The bridge could not be asked." });
    }
  });
}
