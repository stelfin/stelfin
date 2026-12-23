// Unit tests for web/static/contractspec.js, over the spec of the built
// contracts/dao-treasury (its contractspecv0 section, base64).

const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const { parseWasm, parseSpec } = require("./contractspec.js");

const section = Buffer.from(
  fs.readFileSync(path.join(__dirname, "../../contracts/dao-treasury/testdata/contractspec.b64"), "utf8").trim(),
  "base64",
);

// spend(member, token, to, amount), as contracts/dao-treasury/src/lib.rs declares it.
const EXPECTED_SPEND = [
  { name: "member", type: "address" },
  { name: "token", type: "address" },
  { name: "to", type: "address" },
  { name: "amount", type: "i128" },
];

function leb128(n) {
  const out = [];
  do {
    const low = n & 0x7f;
    n >>>= 7;
    out.push(n ? low | 0x80 : low);
  } while (n);
  return Buffer.from(out);
}

function wasmWith(name, content) {
  const body = Buffer.concat([leb128(name.length), Buffer.from(name), content]);
  const header = Buffer.from([0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00]);
  return Buffer.concat([header, Buffer.from([0x00]), leb128(body.length), body]);
}

test("the treasury contract's own spec names its arguments", () => {
  const spec = parseWasm(wasmWith("contractspecv0", section));
  assert.ok(Object.keys(spec).length > 1, "no functions were read");
  assert.deepEqual(spec.spend, EXPECTED_SPEND);
});

test("a truncated section names nothing", () => {
  assert.deepEqual(parseSpec(section.subarray(0, section.length - 3)), {});
  assert.deepEqual(parseSpec(Buffer.from([0, 0])), {});
});

test("a module with no spec section names nothing", () => {
  assert.deepEqual(parseWasm(wasmWith("contractmetav0", section)), {});
  assert.deepEqual(parseWasm(Buffer.from("not wasm")), {});
  assert.deepEqual(parseWasm(Buffer.alloc(0)), {});
  assert.deepEqual(parseSpec(undefined), {});
});

test("a function the spec does not have is not there to be named", () => {
  assert.equal(Object.hasOwn(parseSpec(section), "no_such_function"), false);
});
