const test = require("node:test");
const assert = require("node:assert");
const { filename, rows, summary } = require("./statementfile.js");

// Two assets, one movement in each, one with a name the server kept from being
// read as a formula and that holds a comma, quotes and a line break.
const FILE = [
  "date_utc,asset,asset_issuer,what,money_in,money_out,balance,counterparty,proposal,transaction_hash",
  "2026-11-01T00:00:00Z,USDC,GA,opening balance,,,1000.0000000,,,",
  '2026-11-02T12:00:00Z,USDC,GA,paid,,400.0000000,600.0000000,"\'=SUM(A1, ""x"")\nada",#7,bb',
  "2026-12-01T00:00:00Z,USDC,GA,closing balance,,,600.0000000,,,",
  "2026-11-01T00:00:00Z,XLM,,opening balance,,,0.0000000,,,",
  "2026-11-03T08:00:00Z,XLM,,received,5.0000000,,5.0000000,outside this workspace,,cc",
  "2026-12-01T00:00:00Z,XLM,,closing balance,,,5.0000000,,,",
  "",
].join("\n");

test("reads the fields the server wrote, quotes and line breaks included", () => {
  const r = rows(FILE);
  assert.strictEqual(r.length, 7);
  assert.strictEqual(r[2][7], "'=SUM(A1, \"x\")\nada");
  assert.strictEqual(r[2][8], "#7");
  assert.strictEqual(r[5][3], "received");
});

test("counts movements, not the balances around them", () => {
  assert.deepStrictEqual(summary(FILE), { movements: 2, assets: ["USDC", "XLM"] });
});

test("a quiet period has assets and no movements", () => {
  const quiet = [
    "date_utc,asset,asset_issuer,what,money_in,money_out,balance,counterparty,proposal,transaction_hash",
    "2026-11-01T00:00:00Z,USDC,GA,opening balance,,,1000.0000000,,,",
    "2026-12-01T00:00:00Z,USDC,GA,closing balance,,,1000.0000000,,,",
    "2026-11-01T00:00:00Z,XLM,,opening balance,,,5.0000000,,,",
    "2026-12-01T00:00:00Z,XLM,,closing balance,,,5.0000000,,,",
  ].join("\r\n");
  assert.deepStrictEqual(summary(quiet), { movements: 0, assets: ["USDC", "XLM"] });
});

test("a file it cannot read is summarised as nothing, not as zero", () => {
  assert.strictEqual(summary("not,a,statement\n1,2,3\n"), null);
  assert.strictEqual(summary(""), null);
});

test("takes the file name the server gave, and nothing that could be a path", () => {
  const fallback = "statement.csv";
  assert.strictEqual(
    filename('attachment; filename="stelfin-main-2026-11-01-to-2026-11-30.csv"', fallback),
    "stelfin-main-2026-11-01-to-2026-11-30.csv"
  );
  for (const bad of [
    "",
    null,
    "attachment",
    'attachment; filename="../../etc/passwd.csv"',
    'attachment; filename="a\\b.csv"',
    'attachment; filename="statement.exe"',
  ]) {
    assert.strictEqual(filename(bad, fallback), fallback, String(bad));
  }
});
