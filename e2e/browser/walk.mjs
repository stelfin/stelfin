// Walks the signing pages in a real browser, against the state `make e2e`
// holds open.
//
// The Go half of the end-to-end test plays the browser by calling the JSON
// endpoints directly, which proves the server and proves nothing about the
// pages. Four of the five once threw before rendering a thing while every
// other suite was green, because nothing loaded them. This does: it opens each
// link the bot handed out, reads what the page shows, and presses the buttons
// a person would press.
//
// No dependencies. It speaks the DevTools protocol to a Chrome started with
// --remote-debugging-port, over the WebSocket that ships with Node 22.
//
//   node walk.mjs <hold-file> <devtools-port>
import { readFileSync, writeFileSync, existsSync } from "node:fs";

const [holdFile, port = "9333"] = process.argv.slice(2);
const PASSPHRASE = "Test SDF Network ; September 2015";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// The Go test appends a line when the state behind it is ready, so a line that
// is not there yet is waited for rather than treated as missing.
async function held(label, minutes = 10) {
  for (let i = 0; i < minutes * 30; i++) {
    if (existsSync(holdFile)) {
      const line = readFileSync(holdFile, "utf8").split("\n").find((l) => l.startsWith(label));
      if (line) return line.split(/\s+/).pop();
    }
    await sleep(2000);
  }
  throw new Error(`the test never offered "${label}"`);
}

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

const pageErrors = [];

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

async function open(name, url, wallet) {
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

const shown = (id) => `(document.getElementById("${id}") && !document.getElementById("${id}").hidden)`;
// A refusal, as opposed to a progress notice, is the alert box in its assertive role.
const refused = `(${shown("alert")} && document.getElementById("alert").getAttribute("role") !== "status")`;
const outcome = async (page, doneId) =>
  (await page.text((await page.run(`return ${shown(doneId)}`)) ? doneId : "alert")).replace(/\s+/g, " ").trim();

function check(what, ok, detail = "") {
  console.log(`${ok ? "ok  " : "FAIL"}  ${what}${detail ? " — " + detail : ""}`);
  if (!ok) process.exitCode = 1;
}

// Signs whatever envelope a page is showing, the way a wallet the page has
// never heard of would: outside it, with a key it does not hold.
const signedWith = (box, ...seeds) => `
  const tx = StellarSdk.TransactionBuilder.fromXDR(document.getElementById("${box}").value, "${PASSPHRASE}");
  for (const seed of ${JSON.stringify(seeds)}) tx.sign(StellarSdk.Keypair.fromSecret(seed));
  return tx.toXDR();`;
const paste = (box, value, button) =>
  `document.getElementById("${box}").value = ${JSON.stringify(value)}; document.getElementById("${button}").click();`;

let signed;

// ---- Enrol. First, because the link is good for two minutes.

const enroll = await open("enroll", await held("enroll (dave)"));
await enroll.until(`${shown("pending")} || ${refused}`, "the new wallet");
const wallet = await enroll.text("address");
check("enroll page generated a wallet on the device", /^G[A-Z2-7]{55}$/.test(wallet), wallet);
check("the token is gone from the address bar", !(await enroll.run("return location.href")).includes("#"));

// Reloading is what a person does when a page looks stuck. It used to come back
// as "This link is incomplete", and — because the key was stored as if the
// wallet already existed — as "this device already has a wallet" on every link
// after it. The page has to come back as the same page, for the same wallet.
check("a key made for a wallet that does not exist yet is filed as unfinished",
  await enroll.run(`return localStorage.getItem("stelfin.key") === null && localStorage.getItem("stelfin.key.pending") !== null`));
await enroll.run(`setTimeout(() => location.reload(), 0)`);
await sleep(1500);
await enroll.until(`${shown("pending")} || ${refused}`, "the page to come back after a reload");
check("a reloaded page still has its link", !(await enroll.run(`return ${refused}`)),
  (await enroll.run(`return ${refused}`)) ? (await enroll.text("alert")).replace(/\s+/g, " ") : "");
check("a reloaded page carries on with the same wallet", (await enroll.text("address")) === wallet, await enroll.text("address"));
check("the token is still out of the address bar after a reload", !(await enroll.run("return location.href")).includes("#"));

await enroll.until(`!document.getElementById("create").disabled || ${refused}`, "the page to verify its transaction");
check("enroll page verified the transaction it was sent", !(await enroll.run(`return ${refused}`)),
  (await enroll.run(`return ${refused}`)) ? (await enroll.text("alert")).replace(/\s+/g, " ") : "");
await enroll.run(`document.getElementById("create").click()`);
await enroll.until(`${shown("done")} || ${refused}`, "the account to be created");
const enrolled = await enroll.run(`return ${shown("done")}`);
check("enroll page created the account", enrolled, await outcome(enroll, "done"));
check("once the wallet exists its key is filed where the other pages look",
  await enroll.run(`return localStorage.getItem("stelfin.key.pending") === null &&
    StellarSdk.Keypair.fromSecret(localStorage.getItem("stelfin.key")).publicKey() === ${JSON.stringify(wallet)}`));
// The one moment a copy of the key can be taken. Not shown until asked for.
check("the secret key is not on screen until asked for", !(await enroll.run(`return ${shown("backup")}`)));
await enroll.run(`document.getElementById("reveal").click()`);
check("the secret key can be shown for a backup, and is this wallet's",
  await enroll.run(`const s = document.getElementById("secret").textContent;
    return ${shown("backup")} && /^S[A-Z2-7]{55}$/.test(s) && StellarSdk.Keypair.fromSecret(s).publicKey() === ${JSON.stringify(wallet)}`));

// ---- Confirm, for a wallet whose key is not on this device.
//
// Eve linked her own wallet, so the page has nothing to sign with and that is
// not an error: it hands the transaction over and takes it back signed.

const own = await open("confirm (own wallet)", await held("confirm (eve)"), { seed: await held("eve seed") });
await own.until(`${shown("payment")} || ${refused}`, "the payment");
check("confirm page offers the transaction instead of a dead end",
  await own.run(`return ${shown("own")} && !${shown("device")} && !${shown("alert")}`));
await own.until(`${shown("walletOffer")} || ${shown("noWallet")}`, "the page to look for a wallet");
check("a wallet in the browser is offered for signing", await own.run(`return ${shown("walletOffer")} && !${shown("noWallet")}`));
// Pasting the envelope back unsigned is the obvious mistake.
await own.run(paste("signed", await own.run(`return document.getElementById("envelope").value`), "submitSigned"));
await own.until(shown("alert"), "the unsigned notice");
check("an unsigned paste is refused and can be corrected",
  await own.run(`return ${shown("payment")}`), (await own.text("alert")).replace(/\s+/g, " "));
await own.run(`document.getElementById("signed").value = ""; document.getElementById("walletSign").click()`);
await own.until(`document.getElementById("paymentNote").textContent.startsWith("Sent") || (${refused} && !${shown("payment")})`, "the payment to send");
check("confirm page sent a payment signed by the wallet in the browser",
  (await own.text("paymentNote")).startsWith("Sent"),
  (await own.run(`return ${shown("alert")}`)) ? (await own.text("alert")).replace(/\s+/g, " ") : await own.text("paymentNote"));

// ---- Approve, as two signers, then execute from the page.

const ada = await open("approve (ada)", await held("approve (ada)"), { seed: await held("ada seed") });
await ada.until(`${shown("proposal")} || ${refused}`, "the proposal");
check("approve page derived the payment from the envelope",
  (await ada.text("operations")).includes("payment"), (await ada.text("operations")).replace(/\s+/g, " ").slice(0, 90));
// Ada is one of the treasury's signers and not the treasury: the wallet signs
// an envelope whose source is some other account.
await ada.until(`${shown("walletOffer")} || ${shown("noWallet")}`, "the page to look for a wallet");
await ada.run(`document.getElementById("walletSign").click()`);
// Until the button is free again, and not merely until the figure reads one:
// it may have read one before this signature went in, and a click on a button
// that is still busy is a click that does nothing.
await ada.until(`document.getElementById("weight").textContent.startsWith("1 of") && !document.getElementById("submit").disabled`,
  "the first signature to count");
check("one signature of two does not offer execution", !(await ada.run(`return ${shown("ready")}`)), await ada.text("weight"));

const stranger = await ada.run(`
  const tx = StellarSdk.TransactionBuilder.fromXDR(document.getElementById("envelope").value, "${PASSPHRASE}");
  tx.sign(StellarSdk.Keypair.random()); return tx.toXDR();`);
await ada.run(paste("signed_xdr", stranger, "submit"));
await ada.until(shown("alert"), "the refusal");
check("a stranger's signature is refused and the page stays usable",
  await ada.run(`return ${shown("proposal")}`), (await ada.text("alert")).replace(/\s+/g, " "));

// Ben's wallet is on the public network. A signature made there means nothing
// here, and he is told which network to switch to before the wallet is shown
// anything at all. The page stays as it was, and he signs by paste instead.
const ben = await open("approve (ben)", await held("approve (ben)"),
  { seed: await held("ben seed"), passphrase: "Public Global Stellar Network ; September 2015" });
await ben.until(`${shown("proposal")} || ${refused}`, "the proposal");
await ben.until(`${shown("walletOffer")} || ${shown("noWallet")}`, "the page to look for a wallet");
await ben.run(`document.getElementById("walletSign").click()`);
await ben.until(shown("alert"), "the wrong-network notice");
check("a wallet on another network is told so, and nothing is sent",
  (await ben.text("alert")).includes("different network") && (await ben.text("weight")).startsWith("1 of") &&
    await ben.run(`return ${shown("proposal")}`),
  (await ben.text("alert")).replace(/\s+/g, " "));
signed = await ben.run(signedWith("envelope", await held("ben seed")));
await ben.run(paste("signed_xdr", signed, "submit"));
await ben.until(`${shown("ready")} || ${refused}`, "the execute button");
await ben.run(`document.getElementById("execute").click()`);
await ben.until(`${shown("done")} || ${refused}`, "execution");
check("approve page executed the proposal", await ben.run(`return ${shown("done")}`), await outcome(ben, "done"));
check("the executed transaction can be looked up",
  await ben.run(`const a = document.getElementById("explorer");
    const at = "https://stellar.expert/explorer/testnet/tx/";
    return !a.hidden && a.href.startsWith(at) && a.href.length === at.length + 64 && a.rel === "noopener noreferrer"`),
  await ben.run(`return document.getElementById("explorer").href`));
check("the envelope can be copied with a button, and the fee is in XLM",
  await ada.run(`return Boolean(document.getElementById("copyEnvelope")) && /XLM$/.test(document.getElementById("fee").textContent)`),
  await ada.text("fee"));

// ---- Link a wallet, and prove a treasury with two signatures.

const link = await open("link", await held("link (ben)"));
await link.until(`${shown("pending")} || ${refused}`, "the challenge");
check("link page shows an unsubmittable challenge", (await link.text("sequence")) === "0");
await link.until(`${shown("walletOffer")} || ${shown("noWallet")}`, "the page to look for a wallet");
check("a browser with no wallet extension says so, and offers no button for one",
  await link.run(`return ${shown("noWallet")} && !${shown("walletOffer")}`));
signed = await link.run(signedWith("challenge", await held("ben new wallet")));
await link.run(paste("signed", signed, "submit"));
await link.until(`${shown("done")} || ${refused}`, "the link");
check("link page linked the wallet", await link.run(`return ${shown("done")}`), await outcome(link, "done"));

const treasury = await open("treasury", await held("treasury (ada)"), { seed: await held("ada seed") });
await treasury.until(`${shown("pending")} || ${refused}`, "the treasury challenge");
await treasury.until(`${shown("walletOffer")} || ${shown("noWallet")}`, "the page to look for a wallet");
await treasury.run(`document.getElementById("label").value = "ops"; document.getElementById("walletSign").click()`);
await treasury.until(shown("alert"), "the partial-signature notice");
check("one signature on a 2-of-3 treasury is progress, not proof",
  await treasury.run(`return ${shown("pending")} && !${shown("done")}`), (await treasury.text("alert")).replace(/\s+/g, " "));
// The envelope to pass on is the one left in the box: the challenge, carrying
// the wallet's signature and nothing else.
const one = await treasury.run(`return document.getElementById("signed").value`);
check("the wallet's signature is left on the envelope for the next signer",
  await treasury.run(`
    const tx = StellarSdk.TransactionBuilder.fromXDR(${JSON.stringify(one)}, "${PASSPHRASE}");
    const base = StellarSdk.TransactionBuilder.fromXDR(document.getElementById("challenge").value, "${PASSPHRASE}");
    return tx.hash().equals(base.hash()) && tx.signatures.length === base.signatures.length + 1;`));
const two = await treasury.run(`
  const tx = StellarSdk.TransactionBuilder.fromXDR(${JSON.stringify(one)}, "${PASSPHRASE}");
  tx.sign(StellarSdk.Keypair.fromSecret(${JSON.stringify(await held("ben seed"))})); return tx.toXDR();`);
await treasury.run(paste("signed", two, "submit"));
await treasury.until(`${shown("done")} || ${refused}`, "the treasury proof");
check("link page proved the treasury", await treasury.run(`return ${shown("done")}`), await outcome(treasury, "done"));

// ---- Grant a connector: a statement, hashed here, signed at spending weight.

const grant = await open("grant", await held("grant (ada)"));
await grant.until(`${shown("pending")} || ${refused}`, "the grant");
const stated = (await grant.text("statement")).replace(/\s+/g, " ");
check("grant page shows the statement, having hashed it to the digest in the envelope",
  (await grant.run(`return ${shown("grant")}`)) && stated.includes("payroll") && stated.includes("read.range"),
  stated.slice(0, 110));
check("grant page says what the connector cannot do", stated.includes("sign, submit or move funds"));
const half = await grant.run(signedWith("challenge", await held("ada seed")));
await grant.run(paste("signed", half, "submit"));
await grant.until(shown("alert"), "the partial-signature notice");
check("one signature of two does not grant a connector",
  await grant.run(`return ${shown("pending")} && !${shown("done")}`), (await grant.text("alert")).replace(/\s+/g, " "));
await grant.until(`!document.getElementById("submit").disabled`, "the page to be ready for the next signature");
const whole = await grant.run(`
  const tx = StellarSdk.TransactionBuilder.fromXDR(${JSON.stringify(half)}, "${PASSPHRASE}");
  tx.sign(StellarSdk.Keypair.fromSecret(${JSON.stringify(await held("ben seed"))})); return tx.toXDR();`);
await grant.run(paste("signed", whole, "submit"));
await grant.until(`${shown("done")} || ${refused}`, "the grant to be put in force");
check("grant page put the grant in force", await grant.run(`return ${shown("done")}`), await outcome(grant, "done"));

// ---- Set a connector up: an address typed on a page, and refused if private.

const setup = await open("setup", await held("setup (ada)"));
await setup.until(`${shown("setup")} || ${refused}`, "the set-up form");
check("set-up page names the connector and offers no challenge",
  (await setup.text("setupName")) === "rates" && !(await setup.run(`return ${shown("pending")}`)));
check("the token field does not show what is typed",
  (await setup.run(`return document.getElementById("credential").type`)) === "password");
const tryAddress = async (address) => {
  await setup.run(`document.getElementById("alert").hidden = true;
    document.getElementById("endpoint").value = ${JSON.stringify(address)};
    document.getElementById("save").click();`);
  await setup.until(`${shown("alert")} && !document.getElementById("save").disabled`, "an answer about " + address);
  return (await setup.text("alert")).replace(/\s+/g, " ");
};
let answer = await tryAddress("https://169.254.169.254/latest/meta-data/");
check("an address inside the network is refused, and the form stays",
  answer.includes("cannot be used") && (await setup.run(`return ${shown("setup")}`)), answer);
answer = await tryAddress("https://horizon-testnet.stellar.org/");
check("a public address that serves no rows is tried, and reported as not useful",
  answer.includes("did not answer usefully") && (await setup.run(`return ${shown("setup")}`)), answer);

// ---- A call to a treasury contract: a vote, signed by the wallet in the browser.
//
// A treasury held by a contract is not signed for like the one above. Nobody
// adds a signature to an envelope: each member makes their own call, and this
// page is where one is signed. It reads the call out of the envelope against
// the contract's interface and says in words what it is.

const contractTreasury = await held("contract treasury");
const gailSeed = await held("gail seed");
const vote = await open("call (vote)", await held("call vote (gail)"), { seed: gailSeed });
await vote.until(`${shown("call")} || ${refused}`, "the call");
check("call page read a vote out of the envelope",
  (await vote.text("heading")) === "Vote for proposal 1",
  (await vote.run(`return ${refused}`)) ? (await vote.text("alert")).replace(/\s+/g, " ") : await vote.text("heading"));
check("it shows the vote as the contract will take it",
  /Proposal\s+1/.test(await vote.text("reading")) && /Your vote\s+For/.test(await vote.text("reading")),
  (await vote.text("reading")).replace(/\s+/g, " "));
check("it names the treasury the call is to", (await vote.text("treasury")).includes(contractTreasury), await vote.text("treasury"));
// What proposal 1 does is on the ledger, not in the transaction being signed.
check("what stelfin says about the proposal is shown apart, as unchecked",
  (await vote.run(`return ${shown("said")}`)) && (await vote.text("saidText")).includes("pay 1.00 XLM") &&
    (await vote.text("saidNote")).includes("has not checked"),
  (await vote.text("saidText")).replace(/\s+/g, " "));
check("a vote carries no note, and none is shown as checked", !(await vote.run(`return ${shown("noteBox")}`)));
check("the token is gone from the address bar", !(await vote.run("return location.href")).includes("#"));
await vote.until(`${shown("walletOffer")} || ${shown("noWallet")}`, "the page to look for a wallet");
check("a wallet in the browser is offered for the call", await vote.run(`return ${shown("walletOffer")} && !${shown("noWallet")}`));
await vote.run(`document.getElementById("walletSign").click()`);
await vote.until(`${shown("done")} || ${refused}`, "the vote to land");
check("call page sent a vote signed by the wallet in the browser",
  (await vote.text("doneHeading")) === "Your vote is in", await outcome(vote, "done"));
check("the vote can be looked up",
  await vote.run(`const a = document.getElementById("explorer"); return !a.hidden && a.href.includes("/explorer/testnet/tx/")`));

// ---- And a proposal, signed outside the page and pasted back.

const propose = await open("call (propose)", await held("call propose (ada)"));
await propose.until(`${shown("call")} || ${refused}`, "the call");
check("call page read a proposal out of the envelope",
  (await propose.text("heading")) === "Propose a payment",
  (await propose.run(`return ${refused}`)) ? (await propose.text("alert")).replace(/\s+/g, " ") : await propose.text("heading"));
// The token is XLM, and the page says so only because it worked the token's
// contract out from the asset itself.
check("it shows what would be paid, in an asset it named for itself",
  /Pay\s+2\.00 XLM/.test(await propose.text("reading")), (await propose.text("reading")).replace(/\s+/g, " ").slice(0, 120));
// The note is the proposer's words, sent by the server, and is shown as the
// proposal's own only because it hashes to the commitment in the envelope.
check("the proposer's note is shown as checked against the call",
  (await propose.run(`return ${shown("noteBox")}`)) && (await propose.text("noteText")) === "for the browser",
  await propose.text("noteText"));
// The page gives an extension a few seconds to answer before deciding there
// is none, so the notice is waited for and not looked for at once.
await propose.until(`${shown("walletOffer")} || ${shown("noWallet")}`, "the page to look for a wallet");
check("with no wallet in the browser, the page says so and offers the envelope",
  await propose.run(`return ${shown("noWallet")} && !${shown("walletOffer")} && document.getElementById("envelope").value.length > 100`));

// Pasting back what was copied, unsigned, is the obvious mistake.
await propose.run(paste("signed_xdr", await propose.run(`return document.getElementById("envelope").value`), "submit"));
await propose.until(shown("alert"), "the unsigned notice");
check("an unsigned paste is said to be unsigned, and can be corrected",
  (await propose.text("alert")).includes("not signed") && (await propose.run(`return ${shown("call")}`)),
  (await propose.text("alert")).replace(/\s+/g, " "));
// Signed by a wallet that is not the one the call is from.
await propose.run(paste("signed_xdr", await propose.run(signedWith("envelope", gailSeed)), "submit"));
await propose.until(`document.getElementById("alert").innerText.includes("could not be used") || ${shown("done")}`, "the refusal");
check("another wallet's signature is refused before anything is sent",
  (await propose.run(`return ${shown("call")}`)) && !(await propose.run(`return ${shown("done")}`)),
  (await propose.text("alert")).replace(/\s+/g, " "));
await propose.run(paste("signed_xdr", await propose.run(signedWith("envelope", await held("ada seed"))), "submit"));
await propose.until(`${shown("done")} || ${refused}`, "the proposal to land");
check("call page opened a proposal signed outside it",
  (await propose.text("doneHeading")) === "Proposal 2 is open", await outcome(propose, "done"));
check("it says how the others vote on it", (await propose.text("doneLede")).includes("/approve 2"));

// ---- A payment out of a guarded treasury, on one ordinary signature.
//
// Two parties authorise it: the treasury, for the transfer, and the member, for
// the treasury's check of it. The page has to find exactly that in the envelope
// the server built, and the wallet has to need nothing beyond signing it.

const till = await held("guarded treasury");
const pay = await open("call (guarded pay)", await held("call pay (hal)"), { seed: await held("hal seed") });
await pay.until(`${shown("call")} || ${refused}`, "the call");
check("call page read a payment from a guarded treasury out of the envelope",
  (await pay.text("heading")) === "Pay from the treasury",
  (await pay.run(`return ${refused}`)) ? (await pay.text("alert")).replace(/\s+/g, " ") : await pay.text("heading"));
check("it shows what would be paid, and from which treasury",
  /Pay\s+12\.00 XLM/.test(await pay.text("reading")) && (await pay.text("treasury")).includes(till),
  (await pay.text("reading")).replace(/\s+/g, " ").slice(0, 160));
await pay.until(`${shown("walletOffer")} || ${shown("noWallet")}`, "the page to look for a wallet");
await pay.shot("guarded-pay");
await pay.run(`document.getElementById("walletSign").click()`);
await pay.until(`${shown("done")} || ${refused}`, "the payment to land");
check("the network took it on that one signature", (await pay.text("doneHeading")) === "Paid", await outcome(pay, "done"));
await pay.shot("guarded-paid");

// Dave's last two pages depend on the wallet his browser made on the first.
if (!enrolled) {
  check("confirm and reclaim pages", false, "not reached: there is no wallet to pay from or hand back");
} else {
  // ---- Confirm a payment typed as a sentence, signed with the device's key.

  const confirm = await open("confirm", await held("confirm (dave)"));
  await confirm.until(`${shown("payment")} || ${refused}`, "the payment");
  check("confirm page shows what the envelope pays",
    (await confirm.text("amount")).startsWith("3") && (await confirm.text("asset")) === "USDC",
    `${await confirm.text("amount")} ${await confirm.text("asset")} to ${await confirm.text("toAddress")}`);
  check("confirm page found the key the enroll page left on this device",
    !(await confirm.run(`return document.getElementById("confirm").disabled`)));
  await confirm.run(`document.getElementById("confirm").click()`);
  await confirm.until(`document.getElementById("paymentNote").textContent.startsWith("Sent") || ${refused}`, "the payment to send");
  check("confirm page sent the payment", (await confirm.text("paymentNote")).startsWith("Sent"),
    (await confirm.run(`return ${refused}`)) ? await confirm.text("alert") : await confirm.text("paymentNote"));

  // ---- Hand the wallet back.

  const reclaim = await open("reclaim", await held("reclaim (dave)"));
  await reclaim.until(`${shown("reclaim")} || ${refused}`, "the hand-back");
  check("reclaim page names the wallet this device made", (await reclaim.text("address")) === wallet);
  check("reclaim page will not sign until the address is typed back",
    await reclaim.run(`return document.getElementById("sign").disabled`));
  await reclaim.run(`
    const box = document.getElementById("confirm");
    box.value = document.getElementById("tail").textContent;
    box.dispatchEvent(new Event("input", { bubbles: true }));`);
  await reclaim.run(`document.getElementById("sign").click()`);
  await reclaim.until(`${shown("done")} || ${refused}`, "the account to be handed back");
  check("reclaim page handed the account back", await reclaim.run(`return ${shown("done")}`), await outcome(reclaim, "done"));
  // The account is gone, so its key opens nothing. Left behind it is what made
  // the page that sets a wallet up say there already was one, to somebody who
  // had just handed theirs back.
  check("a handed-back wallet's key is not left on the device",
    await reclaim.run(`return localStorage.getItem("stelfin.key") === null && localStorage.getItem("stelfin.key.pending") === null`));
  check("the hand-back can be looked up",
    await reclaim.run(`const a = document.getElementById("explorer"); return !a.hidden && a.href.includes("/explorer/testnet/tx/")`));
}

check("no page threw", pageErrors.length === 0, pageErrors.join(" | "));
process.exit(process.exitCode ?? 0);
