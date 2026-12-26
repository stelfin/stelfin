// What the page says a treasury call does, against real envelopes.
//
// The values come from the contract. contracts/dao-treasury/testdata/abi.tsv is
// written by the contract's own test suite from its real types, and the Go
// that builds these calls is checked against the same file — so the three
// programs that have to agree about what `Action::Pay` looks like on the wire
// each fail on their own when one of them stops agreeing.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { webcrypto } = require("node:crypto");

const StellarSdk = require("./stellar-sdk.min.js");
const describe = require("./describe.js");
const treasury = require("./treasury.js");

const NETWORK = StellarSdk.Networks.TESTNET;
const { xdr, nativeToScVal, Address } = StellarSdk;

const me = StellarSdk.Keypair.fromRawEd25519Seed(Buffer.alloc(32, 1));
const someoneElse = StellarSdk.Keypair.fromRawEd25519Seed(Buffer.alloc(32, 2));
const TREASURY = StellarSdk.StrKey.encodeContract(Buffer.alloc(32, 9));
const ELSEWHERE = StellarSdk.StrKey.encodeContract(Buffer.alloc(32, 8));

// The same addresses the contract's suite encodes.
const PAYEE = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5";
const USDC = "CBIELTK6YBZJU5UP2WWQEUCYKLPU6AUNZ2BQ4WWFEIE3USCIHMXQDAMA";
const XLM = "CDLZFC3SYJYDZT7K67VZ75HPJVIEUVNIXF47ZG2FB2RMQQVU2HHGCYSC";

const golden = Object.fromEntries(
  fs
    .readFileSync(path.join(__dirname, "..", "..", "contracts", "dao-treasury", "testdata", "abi.tsv"), "utf8")
    .trim()
    .split("\n")
    .map((line) => {
      const [name, hex] = line.split("\t");
      return [name, xdr.ScVal.fromXDR(hex, "hex")];
    })
);

const addr = (a) => new Address(a).toScVal();
const u32 = (n) => nativeToScVal(n, { type: "u32" });
const i128 = (n) => nativeToScVal(n, { type: "i128" });
const memo = () => xdr.ScVal.scvBytes(Buffer.alloc(32, 7));

function envelope(operations, options = {}) {
  const account = new StellarSdk.Account(options.source || me.publicKey(), "1");
  const b = new StellarSdk.TransactionBuilder(account, { fee: "100", networkPassphrase: NETWORK });
  for (const op of operations) b.addOperation(op);
  if (options.memo) b.addMemo(options.memo);
  return describe.describeTx(b.setTimeout(600).build().toXDR(), NETWORK);
}

const invoke = (contract, name, args, auth) =>
  StellarSdk.Operation.invokeContractFunction({ contract, function: name, args, auth });

const call = (name, args, options) => envelope([invoke(TREASURY, name, args)], options);

const tokens = treasury.tokens(
  [
    { code: "XLM", issuer: "" },
    { code: "USDC", issuer: PAYEE },
  ],
  NETWORK
);
const expected = { treasury: TREASURY, member: me.publicKey(), tokens };

const read = (d, overrides) => treasury.read(d, { ...expected, ...overrides });
const rows = (r) => Object.fromEntries(r.rows.map((row) => [row.label, row.value]));

test("a token is named only by the contract this page derives for it", () => {
  // The same two addresses the Go side derives, in settlement's tests: the
  // network's own asset, and Circle's testnet USDC.
  assert.strictEqual(tokens[XLM], "XLM");
  assert.strictEqual(tokens[USDC], "USDC (issued by " + PAYEE + ")");
  assert.strictEqual(Object.keys(tokens).length, 2);

  // An asset that is not one names nothing.
  assert.deepStrictEqual(treasury.tokens([{ code: "not an asset!", issuer: "G" }], NETWORK), {});
  // And the same asset on another network is a different contract.
  const elsewhere = treasury.tokens([{ code: "XLM", issuer: "" }], StellarSdk.Networks.PUBLIC);
  assert.ok(!(XLM in elsewhere));
});

test("a vote is read as a vote, each way", () => {
  const yes = read(call("vote", [addr(me.publicKey()), u32(3), xdr.ScVal.scvBool(true)]));
  assert.strictEqual(yes.kind, "vote");
  assert.strictEqual(yes.heading, "Vote for proposal 3");
  assert.deepStrictEqual(rows(yes), { Proposal: "3", "Your vote": "For" });

  const no = read(call("vote", [addr(me.publicKey()), u32(3), xdr.ScVal.scvBool(false)]));
  assert.strictEqual(no.heading, "Vote against proposal 3");
  assert.deepStrictEqual(rows(no), { Proposal: "3", "Your vote": "Against" });
});

test("each thing the contract can be asked to do is read from the contract's own encoding", () => {
  const propose = (action) => read(call("propose", [addr(me.publicKey()), golden[action], memo()]));

  const pay = propose("action_pay");
  assert.strictEqual(pay.kind, "propose");
  assert.strictEqual(pay.heading, "Propose a payment");
  assert.strictEqual(pay.memo, "07".repeat(32));
  assert.deepStrictEqual(rows(pay), {
    Pay: "1,250.00 USDC (issued by " + PAYEE + ")",
    Token: USDC,
    To: PAYEE,
  });

  const rules = propose("action_set_policy");
  assert.strictEqual(rules.heading, "Propose new rules");
  assert.deepStrictEqual(rows(rules), {
    Quorum: "50% of all voting weight must vote",
    Approval: "60% of those voting must agree",
    "Voting stays open": "3d",
    Timelock: "1d",
    "Spending without a proposal": "up to 250.00 in total, across every token, every 1d",
  });

  const removal = propose("action_set_member");
  assert.strictEqual(removal.heading, "Propose removing a voter");
  assert.deepStrictEqual(rows(removal), { Voter: PAYEE });

  assert.strictEqual(propose("action_allow_recipient").heading, "Propose a new recipient");
  const deny = propose("action_deny_recipient");
  assert.strictEqual(deny.heading, "Propose removing a recipient");
  assert.match(deny.what, /no timelock/);

  const stop = propose("action_revoke");
  assert.strictEqual(stop.heading, "Propose stopping proposal 7");
  assert.match(stop.what, /no timelock/);

  // Every action in the contract's file is one of the six read above. One
  // added there and not here fails rather than reaching a page that would
  // refuse it in front of somebody.
  const actions = Object.keys(golden).filter((name) => name.startsWith("action_"));
  assert.deepStrictEqual(actions.sort(), [
    "action_allow_recipient",
    "action_deny_recipient",
    "action_pay",
    "action_revoke",
    "action_set_member",
    "action_set_policy",
  ]);
});

test("a voter given weight is read as that, and a token this page cannot name is not named", () => {
  const member = xdr.ScVal.scvMap([
    new xdr.ScMapEntry({ key: xdr.ScVal.scvSymbol("address"), val: addr(PAYEE) }),
    new xdr.ScMapEntry({ key: xdr.ScVal.scvSymbol("weight"), val: u32(2) }),
  ]);
  const voter = read(
    call("propose", [addr(me.publicKey()), xdr.ScVal.scvVec([xdr.ScVal.scvSymbol("SetMember"), member]), memo()])
  );
  assert.strictEqual(voter.heading, "Propose a voter");
  assert.deepStrictEqual(rows(voter), { Voter: PAYEE, Weight: "2" });

  // The same payment, read by a page that was told about no assets: the
  // amount is what the contract will receive, and is said to be that.
  const pay = read(call("propose", [addr(me.publicKey()), golden.action_pay, memo()]), { tokens: {} });
  assert.strictEqual(rows(pay).Pay, "12500000000 of that token's smallest unit");
  assert.strictEqual(pay.rows[1].note, "a token this page cannot name");
});

test("withdrawing, spending and depositing are each read as what they are", () => {
  const cancel = read(call("cancel", [addr(me.publicKey()), u32(4)]));
  assert.strictEqual(cancel.heading, "Withdraw proposal 4");

  const spend = read(call("spend", [addr(me.publicKey()), addr(XLM), addr(PAYEE), i128(205000000n)]));
  assert.strictEqual(spend.kind, "spend");
  assert.deepStrictEqual(rows(spend), { Pay: "20.50 XLM", Token: XLM, To: PAYEE });
  assert.match(spend.what, /on your signature alone/);

  const deposit = read(envelope([invoke(XLM, "transfer", [addr(me.publicKey()), addr(TREASURY), i128(1n)])]));
  assert.strictEqual(deposit.kind, "deposit");
  assert.deepStrictEqual(rows(deposit), { Deposit: "0.0000001 XLM", Token: XLM, From: me.publicKey() });
});

test("a call that is not the one this link is for is refused", () => {
  const vote = [addr(me.publicKey()), u32(3), xdr.ScVal.scvBool(true)];
  const refused = (d, pattern, overrides) => assert.throws(() => read(d, overrides), pattern);

  // Described perfectly accurately, every one of them.
  refused(envelope([invoke(ELSEWHERE, "vote", vote)]), /not this treasury/);
  refused(call("vote", vote, { source: someoneElse.publicKey() }), /not sent from the wallet this link was made for/);
  refused(call("vote", [addr(someoneElse.publicKey()), u32(3), xdr.ScVal.scvBool(true)]), /not the wallet it is sent from/);
  refused(call("vote", vote), /not sent from the wallet/, { member: someoneElse.publicKey() });
  refused(envelope([invoke(TREASURY, "vote", vote), invoke(TREASURY, "vote", vote)]), /does 2 things/);
  refused(call("vote", vote, { memo: StellarSdk.Memo.text("hi") }), /carries a memo/);
  refused(
    envelope([StellarSdk.Operation.payment({ destination: PAYEE, asset: StellarSdk.Asset.native(), amount: "1" })]),
    /not a call to a contract/
  );
});

test("a function a member does not call is refused, whatever it is", () => {
  for (const name of ["execute", "tally", "bump", "set_member", "init", "upgrade", "__constructor", "transfer"]) {
    assert.throws(
      () => read(call(name, [addr(me.publicKey()), u32(1)])),
      /not something a member does to a treasury here/,
      name
    );
  }
  // Names every object has are not functions of the contract either.
  for (const name of ["constructor", "toString", "hasOwnProperty"]) {
    assert.throws(() => read(call(name, [])), /not something a member does/, name);
  }
});

test("a call of the wrong shape is refused, not read as far as it goes", () => {
  const who = addr(me.publicKey());
  const cases = [
    [call("vote", [who, u32(3)]), /takes three values/],
    [call("vote", [who, u32(3), xdr.ScVal.scvBool(true), u32(9)]), /takes three values/],
    // The right digits at the wrong width are a different value.
    [call("vote", [who, nativeToScVal(3, { type: "u64" }), xdr.ScVal.scvBool(true)]), /not the kind of value/],
    [call("vote", [who, u32(3), u32(1)]), /not the kind of value/],
    [call("cancel", [who]), /takes two values/],
    [call("spend", [who, addr(XLM), addr(PAYEE), i128(0n)]), /spends nothing/],
    [call("spend", [who, addr(XLM), addr(PAYEE), i128(-5n)]), /spends nothing/],
    [call("propose", [who, golden.action_pay]), /takes three values/],
    [call("propose", [who, golden.action_pay, xdr.ScVal.scvBytes(Buffer.alloc(31, 7))]), /not 32 bytes/],
    [call("propose", [who, golden.policy, memo()]), /not the shape/],
    [
      call("propose", [who, xdr.ScVal.scvVec([xdr.ScVal.scvSymbol("Sweep"), addr(PAYEE)]), memo()]),
      /does not know how to read/,
    ],
    // A payment of nothing, and a policy with a field too few.
    [
      call("propose", [
        who,
        xdr.ScVal.scvVec([
          xdr.ScVal.scvSymbol("Pay"),
          xdr.ScVal.scvMap([
            new xdr.ScMapEntry({ key: xdr.ScVal.scvSymbol("amount"), val: i128(0n) }),
            new xdr.ScMapEntry({ key: xdr.ScVal.scvSymbol("to"), val: addr(PAYEE) }),
            new xdr.ScMapEntry({ key: xdr.ScVal.scvSymbol("token"), val: addr(XLM) }),
          ]),
        ]),
        memo(),
      ]),
      /paying nothing/,
    ],
    [
      call("propose", [
        who,
        xdr.ScVal.scvVec([
          xdr.ScVal.scvSymbol("SetMember"),
          xdr.ScVal.scvMap([new xdr.ScMapEntry({ key: xdr.ScVal.scvSymbol("address"), val: addr(PAYEE) })]),
        ]),
        memo(),
      ]),
      /not the shape/,
    ],
  ];
  for (const [d, pattern] of cases) assert.throws(() => read(d), pattern);
});

test("a deposit goes from you to this treasury, or it is not a deposit", () => {
  const who = addr(me.publicKey());
  const transfer = (args) => envelope([invoke(XLM, "transfer", args)]);

  assert.throws(() => read(transfer([who, addr(ELSEWHERE), i128(5n)])), /somewhere other than this treasury/);
  assert.throws(() => read(transfer([who, addr(PAYEE), i128(5n)])), /somewhere other than this treasury/);
  assert.throws(() => read(transfer([addr(PAYEE), addr(TREASURY), i128(5n)])), /not the wallet it is sent from/);
  assert.throws(() => read(transfer([who, addr(TREASURY), i128(0n)])), /moves nothing/);
  assert.throws(() => read(transfer([who, addr(TREASURY)])), /takes three values/);
  // Any other function of a token is not a deposit, and is no call this page
  // is for: `approve` is how a token is told to let somebody else spend.
  assert.throws(
    () => read(envelope([invoke(XLM, "approve", [who, addr(ELSEWHERE), i128(5n), u32(100)])])),
    /not this treasury/
  );
});

// Authorisations: what one covers, and in whose name it is given.
const covers = (contract, name, values, under = []) =>
  new xdr.SorobanAuthorizedInvocation({
    function: xdr.SorobanAuthorizedFunction.sorobanAuthorizedFunctionTypeContractFn(
      new xdr.InvokeContractArgs({ contractAddress: new Address(contract).toScAddress(), functionName: name, args: values })
    ),
    subInvocations: under,
  });
const by = (who, rootInvocation) =>
  new xdr.SorobanAuthorizationEntry({
    credentials: who
      ? xdr.SorobanCredentials.sorobanCredentialsAddress(
          new xdr.SorobanAddressCredentials({
            address: new Address(who).toScAddress(),
            nonce: xdr.Int64.fromString("1"),
            signatureExpirationLedger: 100,
            signature: xdr.ScVal.scvVoid(),
          })
        )
      : xdr.SorobanCredentials.sorobanCredentialsSourceAccount(),
    rootInvocation,
  });

// What a payment from a treasury held by a smart account carries: the
// treasury's authority for the transfer, and the member's for the treasury's
// check of it. Each part can be swapped for something it should not be.
function guardedPayment(change = {}) {
  const from = change.from || TREASURY;
  const token = change.token || XLM;
  const args = change.args || [addr(from), addr(PAYEE), i128(120000000n)];
  const check = covers(TREASURY, "__check_auth", [memo()]);
  const auth = (change.auth || ((x) => x))(
    [by(from, covers(token, "transfer", args)), by(null, check)],
    { by, covers, check, args }
  );
  const account = new StellarSdk.Account(me.publicKey(), "1");
  const envelopeXDR = new StellarSdk.TransactionBuilder(account, { fee: "100", networkPassphrase: NETWORK })
    .addOperation(invoke(token, "transfer", args, auth))
    .setTimeout(600)
    .build()
    .toXDR();
  return read(describe.describeTx(envelopeXDR, NETWORK), { approvals: treasury.approvals(envelopeXDR, NETWORK) });
}

test("a payment a treasury's rules let one member make is read as that", () => {
  const pay = guardedPayment();
  assert.strictEqual(pay.kind, "pay");
  assert.deepStrictEqual(rows(pay), { Pay: "12.00 XLM", Token: XLM, To: PAYEE });
  assert.match(pay.what, /on your signature alone/);
});

test("a payment from a treasury that asks a member for anything more is refused", () => {
  const mine = [addr(me.publicKey()), addr(ELSEWHERE), i128(5n)];
  const refused = (change, pattern) => assert.throws(() => guardedPayment(change), pattern);

  // The member's own money, authorised under the treasury's check or instead of it.
  refused({ auth: ([a], { by, covers }) => [a, by(null, covers(XLM, "transfer", mine))] }, /more than this payment/);
  refused(
    { auth: ([a], { by, covers }) => [a, by(null, covers(TREASURY, "__check_auth", [memo()], [covers(XLM, "transfer", mine)]))] },
    /more than this payment/
  );
  refused({ auth: ([a, b], { by, covers }) => [a, b, by(null, covers(XLM, "transfer", mine))] }, /and this is not/);
  refused({ auth: ([a], { by, covers }) => [a, by(null, covers(ELSEWHERE, "__check_auth", [memo()]))] }, /more than this payment/);
  // Somebody else in the member's place, or in the treasury's.
  refused({ auth: ([a], { by, check }) => [a, by(someoneElse.publicKey(), check)] }, /more than this payment/);
  refused({ auth: ([, b], { by, covers, args }) => [by(ELSEWHERE, covers(XLM, "transfer", args)), b] }, /not this payment/);
  // The treasury authorising some other transfer than the one made.
  refused(
    { auth: ([, b], { by, covers }) => [by(TREASURY, covers(XLM, "transfer", [addr(TREASURY), addr(ELSEWHERE), i128(1n)])), b] },
    /not this payment/
  );
  refused({ auth: ([a]) => [a] }, /and this is not/);
  refused({ args: [addr(TREASURY), addr(PAYEE), i128(0n)] }, /pays nothing/);
  // A token this page cannot name could be a contract that does anything.
  refused({ token: ELSEWHERE }, /does not know/);
  // And somebody else's treasury is not this one.
  refused({ from: ELSEWHERE }, /more than your own authority|somebody other than you/);
});

const { batcher: BATCHER, bridge: BRIDGE, messenger: MESSENGER } = treasury.ROUTE;
const FRIEND = Buffer.from("0".repeat(24) + "9f1b2c3d4e5f60718293a4b5c6d7e8f901234567", "hex");
const bytes = (b) => xdr.ScVal.scvBytes(b);
const FORWARD = Buffer.concat([Buffer.from("cctp-forward"), Buffer.alloc(20)]);

// What sending to another chain carries: the request, and the three calls the
// treasury authorises under it. Each value can be swapped for a wrong one.
function payment(change = {}) {
  const usdc = change.token || USDC;
  const v = {
    user: addr(TREASURY), amount: i128(50000000n), domain: u32(6), to: bytes(FRIEND), most: i128(554070n), needs: false,
    fee: i128(5000n), feeTo: addr(BRIDGE), spender: addr(MESSENGER), allowed: i128(49995000n),
    burned: i128(49995000n), burnDomain: u32(6), burnTo: bytes(FRIEND), finisher: bytes(Buffer.alloc(32)),
    delivery: i128(549070n), hook: bytes(FORWARD), ...change,
  };
  const request = xdr.ScVal.scvMap(
    Object.entries({
      amount: v.amount, approval_expiration_ledger: u32(5055), deadline: nativeToScVal(1800000600n, { type: "u64" }),
      destination_domain: v.domain, max_fee: v.delivery, max_wrapper_fee: v.most, min_finality_threshold: u32(2000),
      mint_recipient: v.to, recipient_needs_account: xdr.ScVal.scvBool(v.needs), recipient_owner: bytes(Buffer.alloc(32)),
      user: v.user,
    }).map(([key, val]) => new xdr.ScMapEntry({ key: xdr.ScVal.scvSymbol(key), val }))
  );
  const calls = [
    covers(usdc, "transfer", [addr(TREASURY), v.feeTo, v.fee]),
    covers(usdc, "approve", [addr(TREASURY), v.spender, v.allowed, u32(5055)]),
    covers(MESSENGER, "deposit_for_burn_with_hook", [
      addr(TREASURY), v.burned, v.burnDomain, v.burnTo, addr(usdc), v.finisher, v.delivery, u32(2000), v.hook,
    ]),
  ];
  return { request, authorised: covers(BRIDGE, "bridge", [request], (change.calls || ((x) => x))(calls)) };
}

function signing(contract, name, args, authorised, change) {
  const auth = [by(TREASURY, authorised), by(null, change.check || covers(TREASURY, "__check_auth", [memo()]))];
  const account = new StellarSdk.Account(me.publicKey(), "1");
  const envelopeXDR = new StellarSdk.TransactionBuilder(account, { fee: "100", networkPassphrase: NETWORK })
    .addOperation(invoke(contract, name, args, auth))
    .setTimeout(240)
    .build()
    .toXDR();
  return read(describe.describeTx(envelopeXDR, NETWORK), { approvals: treasury.approvals(envelopeXDR, NETWORK) });
}

function sending(change = {}) {
  const { request, authorised } = payment(change);
  return signing(change.bridge || BRIDGE, "bridge", [request], authorised, change);
}

// Several at once: the same requests in a list, and the same calls to the
// bridge under one call to the batcher.
function sendingAll(payments, change = {}) {
  const made = payments.map(payment);
  const args = [addr(change.payer || TREASURY), xdr.ScVal.scvVec(made.map((p) => p.request))];
  const calls = (change.under || ((x) => x))(made.map((p) => p.authorised));
  return signing(BATCHER, change.name || "batch", args, covers(BATCHER, "batch", change.args || args, calls), change);
}

test("a payment to another chain is read as that, fees and all", () => {
  const out = sending();
  assert.strictEqual(out.kind, "send");
  assert.strictEqual(out.heading, "Send to Base");
  assert.deepStrictEqual(rows(out), {
    Send: "5.00 USDC", To: "0x9f1b2c3d4e5f60718293a4b5c6d7e8f901234567", Fees: "up to 0.055407 USDC",
    Arrives: "about 4.944593 USDC", Token: USDC,
  });
  assert.match(out.what, /cannot be called back/);
});

test("a payment to another chain that is not one payment all through is refused", () => {
  const other = bytes(Buffer.concat([Buffer.alloc(12), Buffer.alloc(20, 5)]));
  const part = /not part of this payment/;
  for (const [change, pattern] of [
    // The request says one thing, and what moves the money another.
    [{ burnTo: other }, part],
    [{ burnDomain: u32(1) }, part],
    [{ finisher: other }, part],
    [{ hook: bytes(Buffer.from("something else")) }, part],
    [{ burned: i128(50000000n) }, part],
    [{ fee: i128(554071n) }, part],
    [{ feeTo: addr(ELSEWHERE) }, part],
    [{ spender: addr(ELSEWHERE) }, part],
    [{ allowed: i128(50000001n) }, part],
    [{ calls: (c) => [...c, covers(USDC, "transfer", [addr(TREASURY), addr(ELSEWHERE), i128(1n)])] }, part],
    [{ calls: (c) => [...c, covers(ELSEWHERE, "anything", [])] }, part],
    [{ calls: ([a, b, c]) => [a, b, covers(MESSENGER, "deposit_for_burn_with_hook", [], [c])] }, part],
    [{ calls: ([a, b]) => [a, b] }, /nothing that sends/],
    // The request is not one to sign.
    [{ user: addr(ELSEWHERE) }, /not paid by this treasury/],
    [{ amount: i128(0n) }, /pays nothing/],
    [{ domain: u32(5) }, /chain this page does not know/],
    [{ to: bytes(Buffer.alloc(32)) }, /not an address on that chain/],
    [{ to: bytes(Buffer.alloc(32, 5)) }, /not an address on that chain/],
    [{ needs: true }, /account to be opened/],
    [{ most: i128(10000001n) }, /more than a fifth/],
    [{ token: ELSEWHERE }, part],
    [{ bridge: ELSEWHERE }, /more than your own authority/],
    [{ check: covers(USDC, "transfer", [addr(me.publicKey()), addr(ELSEWHERE), i128(5n)]) }, /more than this payment/],
  ]) {
    assert.throws(() => sending(change), pattern, Object.keys(change).join());
  }
});

const OTHER = bytes(Buffer.concat([Buffer.alloc(12), Buffer.alloc(20, 5)]));
const ONARC = { domain: u32(26), burnDomain: u32(26), to: OTHER, burnTo: OTHER };

test("several payments to other chains are read one by one", () => {
  const out = sendingAll([{}, ONARC]);
  assert.strictEqual(out.kind, "send");
  assert.strictEqual(out.heading, "Send 2 payments to Base and Arc");
  assert.deepStrictEqual(out.rows.map((r) => [r.label, r.value, r.note]), [
    ["5.00 USDC to", "0x9f1b2c3d4e5f60718293a4b5c6d7e8f901234567", "on Base, where about 4.944593 arrives"],
    ["5.00 USDC to", "0x" + "05".repeat(20), "on Arc, where about 4.944593 arrives"],
    ["In all", "10.00 USDC", undefined],
    ["Fees", "up to 0.110814 USDC", "the bridge's, and Circle's for delivering it"],
    ["Token", USDC, out.rows[4].note],
  ]);
  assert.deepStrictEqual(out.payments.map((p) => [p.domain, p.chain]), [[6, "Base"], [26, "Arc"]]);
  assert.match(out.what, /If they do not let one member make any of them, none is made/);
});

test("a batch with anything else in it is refused", () => {
  const part = /not part of this payment/;
  const two = [{}, ONARC];
  for (const [what, make, pattern] of [
    ["one more call to the bridge", () => sendingAll(two, { under: (c) => [...c, payment({ to: OTHER, burnTo: OTHER }).authorised] }), part],
    ["one fewer", () => sendingAll(two, { under: ([a]) => [a] }), part],
    ["in another order", () => sendingAll(two, { under: ([a, b]) => [b, a] }), part],
    ["a call that is not to the bridge", () => sendingAll(two, { under: ([a]) => [a, covers(USDC, "transfer", [addr(TREASURY), addr(ELSEWHERE), i128(1n)])] }), part],
    ["a second payment that burns to somebody else", () => sendingAll([{}, { ...ONARC, burnTo: bytes(FRIEND) }]), part],
    ["a second payment with a call too many", () => sendingAll([{}, { ...ONARC, calls: (c) => [...c, covers(ELSEWHERE, "anything", [])] }]), part],
    ["a payment to nowhere known", () => sendingAll([{}, { ...ONARC, domain: u32(5) }]), /chain this page does not know/],
    ["the same address twice", () => sendingAll([{}, {}]), /same address twice/],
    ["a list of one", () => sendingAll([{}]), /not a list of payments/],
    ["another payer", () => sendingAll(two, { payer: ELSEWHERE }), /not paid by this treasury/],
    ["another function", () => sendingAll(two, { name: "drain" }), /other than a payment/],
    ["another list authorised", () => sendingAll(two, { args: [addr(TREASURY), xdr.ScVal.scvVec([])] }), /not this payment/],
    ["more asked of the member", () => sendingAll(two, { check: covers(USDC, "transfer", [addr(me.publicKey()), addr(ELSEWHERE), i128(5n)]) }), /more than this payment/],
  ]) {
    assert.throws(make, pattern, what);
  }
});

test("the pinned bridge is the one the bridge policy was created with", () => {
  const { contracts } = JSON.parse(
    fs.readFileSync(path.join(__dirname, "..", "..", "contracts", "deployments.json"), "utf8")
  );
  assert.deepStrictEqual(treasury.ROUTE, contracts.bridge_policy.networks.testnet.constructor);
});

test("the chains are the ones the server sends to", () => {
  const source = fs.readFileSync(path.join(__dirname, "..", "..", "crosschain", "crosschain.go"), "utf8");
  const there = [...source.matchAll(/^\t\{"[a-z]+", "([A-Za-z]+)", (\d+)\},$/gm)].map(([, name, domain]) => [domain, name]);
  assert.ok(there.length > 0);
  assert.deepStrictEqual(treasury.CHAINS, Object.fromEntries(there));
});

test("an authorisation in anybody else's name is refused", () => {
  const args = [addr(me.publicKey()), u32(3), xdr.ScVal.scvBool(true)];
  const invocation = new xdr.SorobanAuthorizedInvocation({
    function: xdr.SorobanAuthorizedFunction.sorobanAuthorizedFunctionTypeContractFn(
      new xdr.InvokeContractArgs({
        contractAddress: new Address(TREASURY).toScAddress(),
        functionName: "vote",
        args,
      })
    ),
    subInvocations: [],
  });

  // The account sending it authorising its own call: what simulation records,
  // and fine.
  const own = new xdr.SorobanAuthorizationEntry({
    credentials: xdr.SorobanCredentials.sorobanCredentialsSourceAccount(),
    rootInvocation: invocation,
  });
  assert.strictEqual(read(envelope([invoke(TREASURY, "vote", args, [own])])).kind, "vote");

  // Somebody else's authority, riding along in an envelope you would sign.
  const theirs = new xdr.SorobanAuthorizationEntry({
    credentials: xdr.SorobanCredentials.sorobanCredentialsAddress(
      new xdr.SorobanAddressCredentials({
        address: new Address(someoneElse.publicKey()).toScAddress(),
        nonce: xdr.Int64.fromString("1"),
        signatureExpirationLedger: 100,
        signature: xdr.ScVal.scvVoid(),
      })
    ),
    rootInvocation: invocation,
  });
  assert.throws(
    () => read(envelope([invoke(TREASURY, "vote", args, [theirs])])),
    /somebody other than you/
  );
  assert.throws(
    () => read(envelope([invoke(TREASURY, "vote", args, [own, own])])),
    /more than your own authority/
  );
});

test("a value is parsed exactly, and a malformed one is refused", () => {
  assert.deepStrictEqual(treasury.parse("u32:7"), { type: "u32", value: "7" });
  assert.deepStrictEqual(treasury.parse("vec:[]"), { type: "vec", items: [] });
  assert.deepStrictEqual(treasury.parse("map:{}"), { type: "map", entries: [] });
  assert.deepStrictEqual(treasury.parse("vec:[sym:Revoke,u32:7]"), {
    type: "vec",
    items: [
      { type: "sym", value: "Revoke" },
      { type: "u32", value: "7" },
    ],
  });
  assert.deepStrictEqual(treasury.parse("map:{sym:a=vec:[u32:1],sym:b=void:}").entries.length, 2);

  // A string that contains the delimiters arrives escaped, so it cannot close
  // the list it is in and smuggle a second value after itself.
  const tricky = describe.describeTx(
    new StellarSdk.TransactionBuilder(new StellarSdk.Account(me.publicKey(), "1"), {
      fee: "100",
      networkPassphrase: NETWORK,
    })
      .addOperation(invoke(TREASURY, "x", [xdr.ScVal.scvVec([xdr.ScVal.scvString("a],u32:9,[b")])]))
      .setTimeout(60)
      .build()
      .toXDR(),
    NETWORK
  );
  const parsed = treasury.parse(tricky.operations[0].fields.find((f) => f.label === "arg 0").value);
  assert.strictEqual(parsed.items.length, 1);
  assert.strictEqual(parsed.items[0].type, "str");

  for (const bad of ["", "u32", "u32:7,u32:8", "vec:[u32:7", "vec:u32:7]", "map:{sym:a}", "map:{sym:a=u32:1", "U32:7", "vec:[u32:7]]"]) {
    assert.throws(() => treasury.parse(bad), /could not be read/, JSON.stringify(bad));
  }
});

test("amounts are exact at every size", () => {
  assert.strictEqual(treasury.units(0n), "0.00");
  assert.strictEqual(treasury.units(1n), "0.0000001");
  assert.strictEqual(treasury.units(10000000n), "1.00");
  assert.strictEqual(treasury.units(12345678900n), "1,234.56789");
  // Past what a Number can hold without rounding.
  assert.strictEqual(treasury.units(170141183460469231731687303715884105727n), "17,014,118,346,046,923,173,168,730,371,588.4105727");
});

test("a note's commitment is the one the server computes", async () => {
  // The same two values api/daotreasury_test.go pins, so the page and the
  // server cannot come to disagree about what a note hashes to.
  assert.strictEqual(
    await treasury.noteCommitment("March invoice", webcrypto.subtle),
    "41fc38841e5f22812dcac1848a468b9ab1bd9c51c62712091f3b746d02a8488b"
  );
  assert.strictEqual(
    await treasury.noteCommitment("", webcrypto.subtle),
    "b40d4ebb204d39ea6ddcddfb44424ae37c16fa644ed545d8ba6140d3dea49085"
  );
  assert.strictEqual(
    await treasury.noteCommitment(undefined, webcrypto.subtle),
    await treasury.noteCommitment("", webcrypto.subtle)
  );
});
