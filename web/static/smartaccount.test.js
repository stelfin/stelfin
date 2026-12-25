// What the page says a change to a smart account's rules does, against real
// envelopes, and the pinned interface against OpenZeppelin's own signatures.
//
// The values are built the way the Soroban host encodes the account's types:
// an enum variant is a list led by its name, a struct is a map from field
// name to value with the names in order, and an Option is the value or void.
// web/testdata/stellar-accounts-v0.8.0.txt holds the signatures, copied from
// the v0.8.0 tag, that the pinned table has to match.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const StellarSdk = require("./stellar-sdk.min.js");
const describe = require("./describe.js");
const treasury = require("./treasury.js");
const smartaccount = require("./smartaccount.js");

const NETWORK = StellarSdk.Networks.TESTNET;
const { xdr, nativeToScVal, Address } = StellarSdk;

const me = StellarSdk.Keypair.fromRawEd25519Seed(Buffer.alloc(32, 1));
const someoneElse = StellarSdk.Keypair.fromRawEd25519Seed(Buffer.alloc(32, 2));
const contractId = (n) => StellarSdk.StrKey.encodeContract(Buffer.alloc(32, n));
const ACCOUNT = contractId(9);
const ELSEWHERE = contractId(8);
const SIMPLE = contractId(11);
const WEIGHTED = contractId(12);
const LIMIT = contractId(13);
const STRANGER = contractId(14);
const VERIFIER = contractId(15);
const ADA = StellarSdk.Keypair.fromRawEd25519Seed(Buffer.alloc(32, 3)).publicKey();
const BO = StellarSdk.Keypair.fromRawEd25519Seed(Buffer.alloc(32, 4)).publicKey();
const CY = StellarSdk.Keypair.fromRawEd25519Seed(Buffer.alloc(32, 5)).publicKey();

const POLICIES = { [SIMPLE]: "simple_threshold", [WEIGHTED]: "weighted_threshold", [LIMIT]: "spending_limit" };

const tokens = treasury.tokens(
  [{ code: "USDC", issuer: "GA5ZSEJYB37JRC5AVCIA5MOP4RHTM335X2KGX3IHOJAPP5RE34K4KZVN" }],
  NETWORK
);
const USDC = Object.keys(tokens)[0];

const addr = (a) => new Address(a).toScVal();
const u32 = (n) => nativeToScVal(n, { type: "u32" });
const i128 = (n) => nativeToScVal(n, { type: "i128" });
const sym = (s) => xdr.ScVal.scvSymbol(s);
const str = (s) => xdr.ScVal.scvString(s);
const none = () => xdr.ScVal.scvVoid();
const vec = (...items) => xdr.ScVal.scvVec(items);
const entries = (pairs) => xdr.ScVal.scvMap(pairs.map(([key, val]) => new xdr.ScMapEntry({ key, val })));
const struct = (fields) =>
  entries(
    Object.keys(fields)
      .sort()
      .map((k) => [sym(k), fields[k]])
  );

const Default = () => vec(sym("Default"));
const CallContract = (c) => vec(sym("CallContract"), addr(c));
const Delegated = (a) => vec(sym("Delegated"), addr(a));
const External = (verifier, key) => vec(sym("External"), addr(verifier), xdr.ScVal.scvBytes(key));
const simple = (threshold) => struct({ threshold: u32(threshold) });
const weighted = (threshold, weights) =>
  struct({ signer_weights: entries(weights.map(([who, w]) => [Delegated(who), u32(w)])), threshold: u32(threshold) });
const spending = (limit, period) => struct({ period_ledgers: u32(period), spending_limit: i128(limit) });

function envelope(operations, options = {}) {
  const account = new StellarSdk.Account(options.source || me.publicKey(), "1");
  const b = new StellarSdk.TransactionBuilder(account, { fee: "100", networkPassphrase: NETWORK });
  for (const op of operations) b.addOperation(op);
  if (options.memo) b.addMemo(options.memo);
  return describe.describeTx(b.setTimeout(600).build().toXDR(), NETWORK);
}

const invoke = (contract, name, args, auth) =>
  StellarSdk.Operation.invokeContractFunction({ contract, function: name, args, auth });

const call = (name, args, options) => envelope([invoke(ACCOUNT, name, args)], options);

const expected = { account: ACCOUNT, member: me.publicKey(), tokens };
const read = (d, policies = POLICIES) => smartaccount.read(d, expected, policies);

function refused(fn, pattern) {
  assert.throws(fn, (err) => err instanceof smartaccount.Refused && pattern.test(err.message), String(pattern));
}

// An authorisation entry in the account's own name, as add_signer would
// carry it once the account's __check_auth is satisfied.
function accountAuth(who) {
  return new xdr.SorobanAuthorizationEntry({
    credentials: xdr.SorobanCredentials.sorobanCredentialsAddress(
      new xdr.SorobanAddressCredentials({
        address: new Address(who).toScAddress(),
        nonce: xdr.Int64.fromString("1"),
        signatureExpirationLedger: 100,
        signature: xdr.ScVal.scvVoid(),
      })
    ),
    rootInvocation: new xdr.SorobanAuthorizedInvocation({
      function: xdr.SorobanAuthorizedFunction.sorobanAuthorizedFunctionTypeContractFn(
        new xdr.InvokeContractArgs({
          contractAddress: new Address(ACCOUNT).toScAddress(),
          functionName: "add_signer",
          args: [],
        })
      ),
      subInvocations: [],
    }),
  });
}

test("add_context_rule: a payment rule with a threshold and an end", () => {
  const out = read(
    call("add_context_rule", [
      CallContract(USDC),
      str("payments"),
      u32(123456),
      vec(Delegated(ADA), Delegated(BO), Delegated(CY)),
      entries([[addr(SIMPLE), simple(2)]]),
    ])
  );
  assert.strictEqual(out.kind, "add_context_rule");
  assert.strictEqual(out.account, ACCOUNT);
  assert.strictEqual(
    out.sentence,
    `Add a rule named "payments" for calls to the contract ${USDC} (${tokens[USDC]}), needing 2 of these 3 signers: ${ADA}, ${BO}, ${CY}, until ledger 123456.`
  );
  assert.deepStrictEqual(
    out.rows.filter((r) => r.label === "Signer").map((r) => r.value),
    [ADA, BO, CY]
  );
});

test("add_context_rule: no policy means every signer, and no end", () => {
  const out = read(call("add_context_rule", [Default(), str("members"), none(), vec(Delegated(ADA), Delegated(BO)), entries([])]));
  assert.strictEqual(
    out.sentence,
    `Add a rule named "members" for anything this treasury's account does, changing its rules included, needing all 2 of these signers: ${ADA}, ${BO}, with no end.`
  );
});

test("add_context_rule: a rule for the account itself, by weight", () => {
  const out = read(
    call("add_context_rule", [
      CallContract(ACCOUNT),
      str("council"),
      none(),
      vec(Delegated(ADA), Delegated(BO)),
      entries([[addr(WEIGHTED), weighted(3, [[ADA, 2], [BO, 1]])]]),
    ])
  );
  assert.strictEqual(
    out.sentence,
    `Add a rule named "council" for calls to this treasury's own account, which include changing its rules, needing a total weight of 3 from these weights: ${ADA} (weight 2), ${BO} (weight 1): ${ADA}, ${BO}, with no end.`
  );
});

test("add_context_rule: a spending limit is said in the token's units when the rule names the token", () => {
  const out = read(
    call("add_context_rule", [
      CallContract(USDC),
      str("petty cash"),
      none(),
      vec(Delegated(ADA)),
      entries([
        [addr(SIMPLE), simple(1)],
        [addr(LIMIT), spending(1000000000, 17280)],
      ]),
    ])
  );
  assert.match(out.sentence, /needing 1 of this signer, and paying out at most 100\.00 USDC \(issued by G[A-Z0-9]+\) in any 17280 ledgers/);
});

test("add_context_rule: a spending limit for a token the page cannot name is said in its smallest unit", () => {
  const out = read(
    call("add_context_rule", [CallContract(ELSEWHERE), str(""), none(), vec(Delegated(ADA)), entries([[addr(LIMIT), spending(5, 10)]])])
  );
  assert.strictEqual(
    out.sentence,
    `Add an unnamed rule for calls to the contract ${ELSEWHERE}, paying out at most 5 of the smallest unit of that token in any 10 ledgers: ${ADA}, with no end.`
  );
});

test("add_context_rule: a policy that is not pinned is shown as unknown and not read", () => {
  const out = read(
    call("add_context_rule", [Default(), str("x"), none(), vec(Delegated(ADA)), entries([[addr(STRANGER), simple(1)]])])
  );
  assert.match(out.sentence, new RegExp(`a policy this page does not know \\(${STRANGER}\\), whose conditions it cannot read`));
  assert.doesNotMatch(out.sentence, /needing 1/);
});

test("add_context_rule: deploying from a code hash, and a key signer", () => {
  const hash = Buffer.alloc(32, 0xab);
  const key = Buffer.alloc(65, 4);
  const out = read(
    call("add_context_rule", [
      vec(sym("CreateContract"), xdr.ScVal.scvBytes(hash)),
      str("deploys"),
      u32(5000),
      vec(External(VERIFIER, key)),
      entries([]),
    ])
  );
  assert.strictEqual(
    out.sentence,
    `Add a rule named "deploys" for deploying contracts from the code with hash ${hash.toString("hex")}, needing this signer: the key ${key.toString("hex")}, checked by the contract ${VERIFIER}, until ledger 5000.`
  );
});

test("add_context_rule: deploying from code another contract keeps", () => {
  const out = read(
    call("add_context_rule", [
      vec(sym("CreateContractExternalRef"), addr(ELSEWHERE), str("v1")),
      str("deploys"),
      none(),
      vec(Delegated(ADA)),
      entries([]),
    ])
  );
  assert.match(out.sentence, new RegExp(`from the code ${ELSEWHERE} keeps under the tag "v1"`));
});

test("update_context_rule_valid_until: an end, and no end", () => {
  assert.strictEqual(read(call("update_context_rule_valid_until", [u32(2), u32(9000)])).sentence, "Make rule 2 last until ledger 9000.");
  assert.strictEqual(read(call("update_context_rule_valid_until", [u32(2), none()])).sentence, "Make rule 2 last with no end.");
});

test("remove_context_rule", () => {
  const out = read(call("remove_context_rule", [u32(3)]));
  assert.strictEqual(out.sentence, "Remove rule 3.");
  assert.match(out.what, /on the ledger/);
});

test("add_signer", () => {
  assert.strictEqual(read(call("add_signer", [u32(0), Delegated(CY)])).sentence, `Add ${CY} to rule 0 as a signer.`);
});

test("remove_signer names the signer by number and says so", () => {
  const out = read(call("remove_signer", [u32(0), u32(4)]));
  assert.strictEqual(out.sentence, "Remove signer 4 from rule 0.");
  assert.match(out.what, /not by address/);
});

test("add_policy: each pinned kind, and one that is not", () => {
  assert.strictEqual(
    read(call("add_policy", [u32(1), addr(SIMPLE), simple(2)])).sentence,
    "Add a policy to rule 1: needing 2 of its signers."
  );
  assert.strictEqual(
    read(call("add_policy", [u32(1), addr(WEIGHTED), weighted(2, [[ADA, 1], [BO, 1]])])).sentence,
    `Add a policy to rule 1: needing a total weight of 2 from these weights: ${ADA} (weight 1), ${BO} (weight 1).`
  );
  assert.strictEqual(
    read(call("add_policy", [u32(1), addr(LIMIT), spending(70, 720)])).sentence,
    "Add a policy to rule 1: paying out at most 70 of the smallest unit of whatever the rule pays in any 720 ledgers."
  );
  assert.strictEqual(
    read(call("add_policy", [u32(1), addr(STRANGER), u32(7)])).sentence,
    `Add a policy to rule 1: a policy this page does not know (${STRANGER}), whose conditions it cannot read.`
  );
});

test("remove_policy", () => {
  assert.strictEqual(read(call("remove_policy", [u32(1), u32(0)])).sentence, "Remove policy 0 from rule 1.");
});

test("the pinned policies are the ones stelfin deployed, and nobody else's is known", () => {
  const { contracts } = JSON.parse(
    fs.readFileSync(path.join(__dirname, "..", "..", "contracts", "deployments.json"), "utf8")
  );
  assert.deepStrictEqual(smartaccount.POLICIES, {
    [contracts.threshold_policy.networks.testnet.instance]: "simple_threshold",
    [contracts.spending_policy.networks.testnet.instance]: "spending_limit",
  });
  const d = call("add_policy", [u32(1), addr(SIMPLE), simple(2)]);
  assert.match(smartaccount.read(d, expected).sentence, /a policy this page does not know/);
});

test("nothing the server sends beyond the account, the member and token names is read", () => {
  const d = call("add_policy", [u32(1), addr(SIMPLE), simple(2)]);
  const fromServer = { ...expected, policies: POLICIES, rules: [{ id: 1, name: "a rule the server describes" }], note: "trust me" };
  assert.deepStrictEqual(smartaccount.read(d, fromServer), smartaccount.read(d, expected));
});

test("every pinned function is described, and anything else is refused", () => {
  const good = {
    add_context_rule: [Default(), str("r"), none(), vec(Delegated(ADA)), entries([])],
    update_context_rule_valid_until: [u32(1), none()],
    remove_context_rule: [u32(1)],
    add_signer: [u32(1), Delegated(ADA)],
    remove_signer: [u32(1), u32(1)],
    add_policy: [u32(1), addr(SIMPLE), simple(1)],
    remove_policy: [u32(1), u32(1)],
  };
  assert.deepStrictEqual(Object.keys(good).sort(), Object.keys(smartaccount.INTERFACE).sort());
  for (const [name, args] of Object.entries(good)) {
    assert.ok(read(call(name, args)).sentence, name);
    refused(() => read(call(name, args.slice(1))), new RegExp(`^${name} takes .* and this has ${args.length - 1}$`));
    refused(() => read(call(name, [...args, u32(0)])), new RegExp(`^${name} takes .* and this has ${args.length + 1}$`));
  }
  for (const name of ["execute", "upgrade", "set_threshold", "__check_auth", "update_context_rule_name"]) {
    refused(() => read(call(name, [])), /is not a change to the rules this page reads/);
  }
});

test("values of the wrong type are refused", () => {
  refused(() => read(call("remove_context_rule", [nativeToScVal(3, { type: "i32" })])), /not the kind of value/);
  refused(() => read(call("update_context_rule_valid_until", [u32(1), nativeToScVal(9, { type: "u64" })])), /not the kind of value/);
  refused(() => read(call("add_signer", [u32(1), addr(ADA)])), /not the shape this account takes/);
  refused(() => read(call("add_signer", [u32(1), vec(sym("Passkey"), addr(ADA))])), /a kind this page does not know/);
  refused(() => read(call("add_signer", [u32(1), vec(sym("Delegated"), addr(ADA), addr(BO))])), /not the shape/);
  refused(
    () => read(call("add_context_rule", [vec(sym("Anything")), str("r"), none(), vec(), entries([])])),
    /a kind this page does not know/
  );
  refused(() => read(call("add_context_rule", [Default(), str("r"), none(), addr(ADA), entries([])])), /signers are not a list/);
  refused(() => read(call("add_context_rule", [Default(), str("r"), none(), vec(), vec()])), /policies are not the shape/);
  refused(
    () => read(call("add_policy", [u32(1), addr(SIMPLE), struct({ threshold: u32(1), extra: u32(1) })])),
    /not the shape this contract takes/
  );
  refused(() => read(call("add_policy", [u32(1), addr(LIMIT), struct({ spending_limit: i128(1) })])), /not the shape/);
  refused(
    () => read(call("add_context_rule", [vec(sym("CreateContract"), xdr.ScVal.scvBytes(Buffer.alloc(31))), str("r"), none(), vec(), entries([])])),
    /not the bytes/
  );
});

test("a rule name that would not show as it is is refused", () => {
  for (const name of ["pay\u202emoc", "line\nbreak", "zero\u200bwidth"]) {
    refused(
      () => read(call("add_context_rule", [Default(), str(name), none(), vec(Delegated(ADA)), entries([])])),
      /would not show as they are/
    );
  }
  const out = read(call("add_context_rule", [Default(), str("a, b [c] {d} = e\\f"), none(), vec(Delegated(ADA)), entries([])]));
  assert.match(out.sentence, /^Add a rule named "a, b \[c\] \{d\} = e\\f" /);
});

test("a call that is not to this treasury's account, or not one call from you, is refused", () => {
  refused(() => read(envelope([invoke(ELSEWHERE, "remove_context_rule", [u32(1)])])), /not this treasury's account/);
  refused(
    () => read(envelope([invoke(ACCOUNT, "remove_context_rule", [u32(1)]), invoke(ACCOUNT, "remove_context_rule", [u32(2)])])),
    /does 2 things/
  );
  refused(() => read(call("remove_context_rule", [u32(1)], { source: someoneElse.publicKey() })), /not sent from the wallet/);
  refused(() => read(call("remove_context_rule", [u32(1)], { memo: StellarSdk.Memo.text("hi") })), /carries a memo/);
});

test("only the account and you may authorise it", () => {
  assert.ok(read(envelope([invoke(ACCOUNT, "add_signer", [u32(0), Delegated(CY)], [accountAuth(ACCOUNT)])])).sentence);
  refused(
    () => read(envelope([invoke(ACCOUNT, "add_signer", [u32(0), Delegated(CY)], [accountAuth(ELSEWHERE)])])),
    /somebody other than you or the treasury's account/
  );
});

// The pinned table against OpenZeppelin's own source, copied from the tag.
const fixture = fs.readFileSync(path.join(__dirname, "..", "testdata", "stellar-accounts-v0.8.0.txt"), "utf8");

// splitTop splits on commas outside angle brackets and parentheses.
function splitTop(s) {
  const out = [];
  let depth = 0;
  let cur = "";
  for (const ch of s) {
    if (ch === "<" || ch === "(") depth++;
    if (ch === ">" || ch === ")") depth--;
    if (ch === "," && depth === 0) {
      out.push(cur.trim());
      cur = "";
    } else cur += ch;
  }
  if (cur.trim()) out.push(cur.trim());
  return out;
}

test("the fixture is OpenZeppelin stellar-accounts v0.8.0", () => {
  assert.match(fixture, /stellar-accounts v0\.8\.0/);
  assert.match(fixture, /tag v0\.8\.0, commit ddc327eb92d63709436da3a8455f641c2d5476c5/);
});

test("the pinned functions are OpenZeppelin's, argument for argument", () => {
  const fns = {};
  for (const m of fixture.matchAll(/^fn (\w+)\(e: &Env(?:, )?(.*)\)(?: -> .*)?$/gm)) {
    fns[m[1]] = splitTop(m[2]).map((arg) => {
      const at = arg.indexOf(":");
      return [arg.slice(0, at).trim(), arg.slice(at + 1).trim()];
    });
  }
  assert.deepStrictEqual(fns, smartaccount.INTERFACE);
});

test("the pinned types are OpenZeppelin's, variant for variant and field for field", () => {
  const types = {};
  for (const m of fixture.matchAll(/^pub enum (\w+) \{ (.*) \}$/gm)) {
    types[m[1]] = {};
    for (const v of splitTop(m[2])) {
      const p = v.indexOf("(");
      types[m[1]][p === -1 ? v : v.slice(0, p)] = p === -1 ? [] : splitTop(v.slice(p + 1, -1));
    }
  }
  for (const m of fixture.matchAll(/^pub struct (\w+) \{ (.*) \}$/gm)) {
    types[m[1]] = {};
    for (const f of splitTop(m[2])) {
      const [, name, type] = /^pub (\w+): (.*)$/.exec(f);
      types[m[1]][name] = type;
    }
  }
  assert.deepStrictEqual(types, smartaccount.TYPES);
});
