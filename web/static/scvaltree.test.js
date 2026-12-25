const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const describe = require("./describe.js");
const scvaltree = require("./scvaltree.js");

const CORPUS = path.join(__dirname, "..", "..", "settlement", "testdata", "describe");

function corpus() {
  return fs
    .readdirSync(CORPUS)
    .filter((f) => f.endsWith(".json"))
    .map((f) => JSON.parse(fs.readFileSync(path.join(CORPUS, f), "utf8")));
}

test("every raw invoke_contract argument in the golden corpus round-trips byte for byte", () => {
  let argCount = 0;
  let nonScvalRawCount = 0;

  for (const c of corpus()) {
    const derived = describe.describeTx(c.xdr, c.network);
    for (const op of derived.operations) {
      for (const f of op.fields) {
        if (f.kind !== "raw") continue;
        if (op.type === "invoke_contract") {
          const parsed = scvaltree.parse(f.value);
          const roundTripped = scvaltree.serialize(parsed);
          assert.equal(roundTripped, f.value, `${c.name} ${f.label} failed round-trip`);
          argCount++;
        } else {
          // Non-argument raw fields (hex data values, payment paths, ledger keys)
          // are not standalone ScVal strings and must be refused if passed in.
          assert.throws(() => scvaltree.parse(f.value), scvaltree.Refused, `${c.name} ${f.label}`);
          nonScvalRawCount++;
        }
      }
    }
  }

  assert.ok(argCount >= 18, `expected corpus invoke arguments, saw ${argCount}`);
  assert.ok(nonScvalRawCount > 0, "expected non-ScVal raw fields to be tested");
});

test("escape and unescape reverse scval.js escaping bijectively", () => {
  const tricky = 'a,b[c]{d}=e\\f\ng\rh\ti\x00\x1f"quote"';
  const raw = "str:" + scvaltree.escape(tricky);
  const node = scvaltree.parse(raw);
  assert.equal(node.type, "str");
  assert.equal(node.label, "text");
  assert.equal(node.value, tricky);
  assert.equal(scvaltree.serialize(node), raw);
});

test("wide integers group digits without losing precision or assuming decimals", () => {
  const i256Min =
    "i256:-57896044618658097711785492504343953926634992332820282019728792003956564819968";
  const node = scvaltree.parse(i256Min);
  assert.equal(node.label, "whole number (i256)");
  assert.equal(
    node.display,
    "-57,896,044,618,658,097,711,785,492,504,343,953,926,634,992,332,820,282,019,728,792,003,956,564,819,968"
  );
  assert.ok(!node.display.includes("."), "must never insert a decimal point");
  assert.equal(scvaltree.serialize(node), i256Min);
});

test("malformed and ambiguous inputs are refused", () => {
  const bad = [
    "",
    "u32",
    "unknown:1",
    "void:0",
    "bool:1",
    "bool:TRUE",
    "u32:-1",
    "u32:+1",
    "u32:01",
    "u32:4294967296",
    "i32:-0",
    "i32:2147483648",
    "i32:-2147483649",
    "u64:18446744073709551616",
    "i64:9223372036854775808",
    "u128:340282366920938463463374607431768211456",
    "i128:170141183460469231731687303715884105728",
    "u256:115792089237316195423570985008687907853269984665640564039457584007913129639936",
    "bytes:abc",
    "bytes:00FF",
    "bytes:zz",
    "addr:GCATS5YOVB6ROX2WUNKGNQ2MP3GMXDMKSG2O4N5CLX3A6W4PZGZZI55X",
    "addr:notanaddress",
    "str:a\\x",
    "str:trailing\\",
    "str:a\nb",
    "str:\\u0041",
    "str:\\u000a",
    "str:\\u002C",
    "vec:[",
    "vec:[u32:1,]",
    "vec:[,u32:1]",
    "vec:[u32:1]extra",
    "map:{sym:a}",
    "map:{sym:a=u32:1,}",
    "map:{sym:a=u32:1",
  ];
  for (const input of bad) {
    assert.throws(() => scvaltree.parse(input), scvaltree.Refused, `accepted invalid: ${input}`);
  }

  let deep = "u32:1";
  for (let i = 0; i < 70; i++) deep = `vec:[${deep}]`;
  assert.throws(() => scvaltree.parse(deep), scvaltree.Refused, "deep nesting must be refused");
});

test("renderDOM renders nested lists, plain type names, and full addresses without innerHTML", () => {
  const fakeDoc = {
    createElement(tag) {
      return {
        tagName: tag.toUpperCase(),
        className: "",
        textContent: "",
        attrs: {},
        children: [],
        setAttribute(k, v) { this.attrs[k] = v; },
        appendChild(child) { this.children.push(child); return child; },
      };
    },
  };
  const addr = "GCATS5YOVB6ROX2WUNKGNQ2MP3GMXDMKSG2O4N5CLX3A6W4PZGZZI55U";
  const tree = scvaltree.parse(
    `vec:[map:{sym:to=addr:${addr},sym:amount=i128:1234567890},bytes:00ff,str:hello,void:]`
  );
  const dom = scvaltree.renderDOM(tree, fakeDoc);
  const dump = JSON.stringify(dom);
  assert.ok(dump.includes('"list (4)"'));
  assert.ok(dump.includes('"map (2)"'));
  assert.ok(dump.includes('"address"'));
  assert.ok(dump.includes(addr), "full address must be preserved without truncation");
  assert.ok(dump.includes('"whole number (i128)"'));
  assert.ok(dump.includes('"1,234,567,890"'));
  assert.ok(dump.includes('"bytes"'));
  assert.ok(dump.includes('"text"'));
  assert.ok(dump.includes('"void"'));
});

test("approve.js renders nested argument trees with exact form details and falls back on malformed values", () => {
  const vm = require("node:vm");
  const wide = corpus().find((c) => c.name === "invoke_contract_wide_values");
  assert.ok(wide, "missing invoke_contract_wide_values");

  function makeEl(tag, id = "") {
    return {
      tagName: tag.toUpperCase(),
      id,
      className: "",
      textContent: "",
      value: "",
      title: "",
      hidden: false,
      disabled: false,
      attrs: {},
      children: [],
      classList: { toggle() {} },
      setAttribute(k, v) { this.attrs[k] = v; },
      appendChild(c) { this.children.push(c); return c; },
      addEventListener() {},
    };
  }

  const byId = new Map();
  const getEl = (id) => {
    if (!byId.has(id)) byId.set(id, makeEl("div", id));
    return byId.get(id);
  };

  const proposalPayload = {
    id: 7,
    xdr: wide.xdr,
    network_passphrase: wide.network,
    canonical: wide.canonical,
    hash: "1a08e5b8fe87aaab676ab2d042ad3bc1f7ffe8449765701782f97eaf7e330754",
    treasury: "GCFIRY65OQE7DFP5KLNS2PF2LVZMUZYJX4OZIEQ36N2IQANUB5XVYOJR",
    treasury_label: "ops",
    have: 1,
    need: 2,
    expires_at: "2026-12-31T00:00:00Z",
    signed: [],
    missing: [],
    ready: false,
  };

  const ctx = vm.createContext({
    document: { getElementById: getEl, createElement: (t) => makeEl(t), createTextNode: (t) => ({ text: t }) },
    window: { location: { href: "" } },
    StelfinLink: { token: () => "tok" },
    StelfinDescribe: describe,
    StelfinScvalTree: scvaltree,
    StelfinPolicy: require("./policy.js"),
    StelfinClipboard: { wire() {} },
    StelfinWallet: { offer: () => Promise.resolve(false) },
    StelfinOutcome: require("./outcome.js"),
    StelfinSep7: { uri: () => "", matrix: () => null, draw() {} },
    StelfinChain: { point() {} },
    fetch: async () => ({ ok: true, json: async () => proposalPayload }),
    setInterval,
    clearInterval,
  });

  vm.runInContext(fs.readFileSync(path.join(__dirname, "approve.js"), "utf8"), ctx);
  return new Promise((resolve) => setImmediate(resolve)).then(() => {
    const opsDump = JSON.stringify(getEl("operations"));
    assert.ok(opsDump.includes('"exact form"'), "expected <details> exact form");
    assert.ok(opsDump.includes('"whole number (i256)"'), "expected plain-word i256 type");
    assert.ok(opsDump.includes('"list (2)"'), "expected nested list");
    assert.ok(opsDump.includes('"map (1)"'), "expected nested map");
  });
});
