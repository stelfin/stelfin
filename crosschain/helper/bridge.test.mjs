import assert from "node:assert/strict";
import { test } from "node:test";
import { scValToNative, xdr } from "@stellar/stellar-sdk";
import { Refusal, Unavailable, createBridge } from "./bridge.mjs";
import { TESTNET } from "./networks.mjs";
import { serve } from "./server.mjs";

const USER = "CAOGA5OJVF6NSY2AIQGHMEAZK63URPU7VNOVCREVOCMX4JT7CJ235J72";
const FRIEND = "0x9f1b2c3d4e5f60718293a4b5c6d7e8f901234567";
const domain = (n) => ({
  domain: n, evm_style: true, forward: true, max_forward_fee: 10_000_000n,
  account_creation: false, max_forward_fee_new_account: 0n,
});

function setup(over = {}) {
  const asked = [];
  const answers = {
    is_paused: false,
    get_domains: [domain(6), domain(26)],
    get_params: { fee_bps: 1, min_fee: 100_000n, min_transfer: 10_000_000n },
    quote: { fee: 554_070n, net_burned: 30_000_000n },
    ...over.answers,
  };
  const bridge = createBridge({
    net: TESTNET,
    now: () => 1_800_000_000_000,
    stellar: { latestLedger: async () => 5000, read: async (fn) => answers[fn] },
    fetch: async (url) => {
      asked.push(url);
      return over.circle ?? Response.json([{ finalityThreshold: 2000, forwardFee: { low: 1, med: 2, high: 55_407 } }]);
    },
  });
  return { bridge, asked };
}
const send = (over = {}) => ({ user: USER, chain: "base", address: FRIEND, amount: "30000000", ...over });
const refused = (code) => (err) => err instanceof Refusal && err.code === code;

test("the request says who, how much and where, and caps the fee at the one quoted", async () => {
  const { bridge, asked } = setup();
  const out = await bridge.prepare(send());
  assert.equal(asked[0], "https://iris-api-sandbox.circle.com/v2/burn/USDC/fees/27/6?forward=true");
  const r = scValToNative(xdr.ScVal.fromXDR(out.request, "base64"));
  assert.equal(r.user, USER);
  assert.equal(r.amount, 30_000_000n);
  assert.equal(r.destination_domain, 6);
  assert.equal(r.mint_recipient.toString("hex"), "0".repeat(24) + FRIEND.slice(2));
  assert.equal(r.max_fee, 554_070n);
  assert.equal(r.max_wrapper_fee, 554_070n);
  assert.equal(r.approval_expiration_ledger, 5055);
  assert.equal(r.deadline, 1_800_000_600n);
  assert.equal(r.recipient_needs_account, false);
  assert.equal(out.fee, "554070");
  assert.equal(out.arrives, "29445930");
});

test("an address that would lose the money is refused", () => {
  const { bridge } = setup();
  const to = (address, chain = "base") => () => bridge.recipient({ chain, address });
  assert.throws(to("0x036CbD53842c5426634e7929541eC2318f3dCF7e"), refused("bad_address"), "the token itself");
  assert.throws(to("0x8FE6B999Dc680CcFDD5Bf7EB0974218be2542DAA"), refused("bad_address"), "Circle's contract");
  assert.throws(to("0x036cbD53842c5426634e7929541eC2318f3dCF7e"), refused("bad_address"), "a typo");
  assert.throws(to(`0x${"0".repeat(40)}`), refused("bad_address"), "nobody");
  assert.throws(to("G123"), refused("bad_address"));
  assert.throws(to(undefined), refused("bad_address"));
  assert.throws(to(FRIEND, "solana"), refused("unknown_chain"));
  assert.throws(to(FRIEND, "toString"), refused("unknown_chain"));
  assert.equal(to(FRIEND)().domain, 6);
});

test("what the bridge would not take is said before anybody signs", async () => {
  await assert.rejects(setup({ answers: { is_paused: true } }).bridge.prepare(send()), refused("paused"));
  await assert.rejects(setup({ answers: { get_domains: [] } }).bridge.prepare(send()), refused("unknown_chain"));
  await assert.rejects(setup().bridge.prepare(send({ amount: "9999999" })), { code: "too_small", message: /1\.00 USDC/ });
  await assert.rejects(setup().bridge.prepare(send({ amount: "0" })), refused("bad_amount"));
  await assert.rejects(setup().bridge.prepare(send({ amount: "1.5" })), refused("bad_amount"));
  const dear = Response.json([{ finalityThreshold: 2000, forwardFee: { low: 1, med: 2, high: 1_100_000 } }]);
  await assert.rejects(setup({ circle: dear }).bridge.prepare(send()), refused("fee_too_high"));
});

test("no price is not a price", async () => {
  await assert.rejects(setup({ circle: new Response("", { status: 500 }) }).bridge.prepare(send()), Unavailable);
  await assert.rejects(setup({ circle: Response.json([]) }).bridge.prepare(send()), Unavailable);
});

test("a delivery is waiting until Circle says it is not", async () => {
  const tx = "ab".repeat(32);
  const hash = `0x${"cd".repeat(32)}`;
  const to = (domain, mintRecipient) => ({ decodedMessage: { destinationDomain: domain, decodedMessageBody: { mintRecipient } } });
  const report = async (...messages) =>
    (await setup({ circle: Response.json({ messages }) }).bridge.delivery(tx)).payments;
  const at = async (m) => (await report({ ...to("6", FRIEND), ...m }))[0];
  assert.deepEqual(await setup({ circle: new Response("", { status: 404 }) }).bridge.delivery(tx), { payments: [] });
  assert.deepEqual(await report({ decodedMessage: null, status: "pending_confirmations" }), [], "not read yet");
  assert.equal((await at({ forwardState: "PENDING" })).state, "waiting");
  assert.equal((await at({ forwardState: "FAILED" })).state, "failed");
  assert.deepEqual(await at({ forwardState: "CONFIRMED", forwardTxHash: hash }), {
    state: "arrived", chain: "Base", domain: 6, address: FRIEND, link: `https://sepolia.basescan.org/tx/${hash}`,
  });
  const both = await report({ ...to("6", FRIEND), forwardState: "COMPLETE", forwardTxHash: hash }, to("26", FRIEND));
  assert.deepEqual(both.map((d) => [d.chain, d.state]), [["Base", "arrived"], ["Arc", "waiting"]]);
  assert.equal((await at({ forwardState: "COMPLETE", forwardTxHash: "javascript:1" })).link, "");
  await assert.rejects(setup().bridge.delivery("../x"), refused("bad_transaction"));
});

test("over HTTP, a refusal is told apart from a failure", async (t) => {
  const server = serve(setup().bridge, () => {});
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  t.after(() => server.close());
  const base = `http://127.0.0.1:${server.address().port}`;
  const post = (path, body) => fetch(base + path, { method: "POST", body });
  assert.equal((await fetch(`${base}/healthz`)).status, 200);
  assert.equal((await post("/v1/prepare", JSON.stringify(send()))).status, 200);
  const no = await post("/v1/recipient", JSON.stringify({ chain: "base", address: "x" }));
  assert.equal(no.status, 422);
  assert.equal((await no.json()).code, "bad_address");
  assert.equal((await post("/v1/recipient", "not json")).status, 422);
  assert.equal((await post("/v1/recipient", "x".repeat(5000))).status, 422);
  assert.equal((await fetch(`${base}/v1/other`)).status, 404);
});
