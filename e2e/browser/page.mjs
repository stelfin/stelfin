// A page in a real browser, for the walks in this folder: walk.mjs and send.mjs.
//
// No dependencies. It speaks the DevTools protocol to a Chrome started with
// --remote-debugging-port, over the WebSocket that ships with Node 22. Which
// port is in DEVTOOLS_PORT.
import { writeFileSync } from "node:fs";

const port = process.env.DEVTOOLS_PORT ?? "9333";
export const PASSPHRASE = "Test SDF Network ; September 2015";
export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// The browser was started a moment ago by whoever started this, and may not be
// listening yet.
for (let i = 0; ; i++) {
  try {
    await fetch(`http://127.0.0.1:${port}/json/version`);
    break;
  } catch (err) {
    if (i === 60) throw new Error(`no browser is listening on port ${port}: ${err.message}`);
    await sleep(500);
  }
}

export const pageErrors = [];

// A stand-in for Freighter's content script: the half of the extension that
// lives in the page and answers the messages Freighter's own library posts.
//
// The library on the page is the real one, as vendored. Only the extension is
// stood in for, so what is exercised is everything a page does with a wallet:
// finding it, asking which network it is on, handing it the envelope, and
// checking what comes back. The message shapes are the ones that library sends
// and expects, down to the field it matches replies on, which it spells
// "messagedId".
const freighterStandIn = (seed, passphrase) => `(() => {
  window.freighter = true;
  window.addEventListener("message", (e) => {
    const m = e.data;
    if (e.source !== window || !m || m.source !== "FREIGHTER_EXTERNAL_MSG_REQUEST") return;
    const reply = (extra) => window.postMessage(
      { source: "FREIGHTER_EXTERNAL_MSG_RESPONSE", messagedId: m.messageId, ...extra }, window.location.origin);
    const key = StellarSdk.Keypair.fromSecret(${JSON.stringify(seed)});
    switch (m.type) {
      case "REQUEST_CONNECTION_STATUS": return reply({ isConnected: true });
      case "REQUEST_ALLOWED_STATUS": return reply({ isAllowed: true });
      case "REQUEST_ACCESS":
      case "REQUEST_PUBLIC_KEY": return reply({ publicKey: key.publicKey() });
      case "REQUEST_NETWORK_DETAILS": return reply({ networkDetails: {
        network: "X", networkName: "X", networkUrl: "", networkPassphrase: ${JSON.stringify(passphrase)} } });
      case "SUBMIT_TRANSACTION": {
        const tx = StellarSdk.TransactionBuilder.fromXDR(m.transactionXdr, m.networkPassphrase);
        tx.sign(key);
        return reply({ signedTransaction: tx.toXDR(), signerAddress: key.publicKey() });
      }
    }
  });
})();`;

export async function open(name, url, wallet) {
  const target = await (await fetch(`http://127.0.0.1:${port}/json/new?about:blank`, { method: "PUT" })).json();
  const ws = new WebSocket(target.webSocketDebuggerUrl);
  await new Promise((resolve, reject) => { ws.onopen = resolve; ws.onerror = reject; });

  let id = 0;
  const waiting = new Map();
  ws.onmessage = (m) => {
    const d = JSON.parse(m.data);
    if (d.id && waiting.has(d.id)) { waiting.get(d.id)(d); waiting.delete(d.id); }
    if (d.method === "Runtime.exceptionThrown") {
      const e = d.params.exceptionDetails;
      pageErrors.push(`${name}: ${e.exception?.description || e.text}`);
    }
  };
  const send = (method, params = {}) =>
    new Promise((resolve) => { waiting.set(++id, resolve); ws.send(JSON.stringify({ id, method, params })); });

  await send("Runtime.enable");
  await send("Page.enable");
  if (wallet) {
    // Before any of the page's own scripts, which is when an extension's
    // content script runs.
    await send("Page.addScriptToEvaluateOnNewDocument", {
      source: freighterStandIn(wallet.seed, wallet.passphrase ?? PASSPHRASE),
    });
  }
  await send("Page.navigate", { url });

  const run = async (body) => {
    const r = await send("Runtime.evaluate", {
      expression: `(async () => { ${body} })()`, awaitPromise: true, returnByValue: true,
    });
    if (r.result.exceptionDetails) {
      throw new Error(`${name}: ${r.result.exceptionDetails.exception?.description || r.result.exceptionDetails.text}`);
    }
    return r.result.result.value;
  };
  const text = (id) => run(`return document.getElementById(${JSON.stringify(id)})?.innerText ?? ""`);
  const until = async (condition, what) => {
    for (let i = 0; i < 240; i++) {
      if (await run(`return Boolean(${condition})`)) return;
      await sleep(500);
    }
    throw new Error(`${name}: timed out waiting for ${what}. The page shows:\n` +
      (await run("return document.body.innerText")));
  };
  // A picture of the page, for somebody writing about it. Off unless
  // WALK_SHOTS names a folder that is there.
  const shot = async (file) => {
    if (!process.env.WALK_SHOTS) return;
    const r = await send("Page.captureScreenshot", { format: "png", captureBeyondViewport: false });
    writeFileSync(`${process.env.WALK_SHOTS}/${file}.png`, Buffer.from(r.result.data, "base64"));
  };
  return { run, text, until, shot };
}

export const shown = (id) => `(document.getElementById("${id}") && !document.getElementById("${id}").hidden)`;
// A refusal, as opposed to a progress notice, is the alert box in its assertive role.
export const refused = `(${shown("alert")} && document.getElementById("alert").getAttribute("role") !== "status")`;
export const outcome = async (page, doneId) =>
  (await page.text((await page.run(`return ${shown(doneId)}`)) ? doneId : "alert")).replace(/\s+/g, " ").trim();

export function check(what, ok, detail = "") {
  console.log(`${ok ? "ok  " : "FAIL"}  ${what}${detail ? " — " + detail : ""}`);
  if (!ok) process.exitCode = 1;
}
