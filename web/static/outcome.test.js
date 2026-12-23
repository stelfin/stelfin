const test = require("node:test");
const assert = require("node:assert");

const Outcome = require("./outcome.js");

// What each case looks like on the pages: a rejected fetch throws a TypeError
// with no status; a response the page refuses carries its status.
const offline = new TypeError("Failed to fetch");
const crashed = Object.assign(new Error("internal error"), { status: 500 });
const badGateway = Object.assign(new Error("bad gateway"), { status: 502 });
const teapot = Object.assign(new Error("odd"), { status: 418 });

// The phrases that start double payments.
const UNSAFE = [/nothing (has been|was) sent/i, /nothing was changed/i];

function saysNothingHappened(text) {
  return UNSAFE.some((re) => re.test(text));
}

test("classify tells no answer, a server failure and a known answer apart", () => {
  assert.strictEqual(Outcome.classify(offline), Outcome.UNREACHED);
  assert.strictEqual(Outcome.classify({}), Outcome.UNREACHED);
  assert.strictEqual(Outcome.classify(undefined), Outcome.UNREACHED);
  assert.strictEqual(Outcome.classify(crashed), Outcome.SERVER);
  assert.strictEqual(Outcome.classify(badGateway), Outcome.SERVER);
  assert.strictEqual(Outcome.classify(teapot), Outcome.ANSWERED);
});

test("a write with no answer says the outcome is unknown, not that nothing was sent", () => {
  const [title, detail] = Outcome.fallback(offline, { write: true });
  assert.match(title, /could not reach stelfin/i);
  assert.match(detail, /may or may not have gone through/);
  assert.match(detail, /chat/);
  assert.ok(!saysNothingHappened(title + " " + detail), detail);
});

test("a write answered 5xx says it may have gone through", () => {
  const [, detail] = Outcome.fallback(crashed, { write: true });
  assert.match(detail, /may have gone through/);
  assert.match(detail, /chat/);
  assert.ok(!saysNothingHappened(detail), detail);
});

test("a write answered with a status the page does not know claims nothing", () => {
  const [, detail] = Outcome.fallback(teapot, { write: true });
  assert.match(detail, /nothing is known to have been sent/i);
  assert.ok(!saysNothingHappened(detail), detail);
});

test("a write can point to where the page's own thing is tracked", () => {
  const [, detail] = Outcome.fallback(offline, {
    write: true,
    ask: "Ask stelfin with /proposals before trying again.",
  });
  assert.match(detail, /\/proposals/);
});

test("a read with no answer says stelfin could not be reached", () => {
  const [title, detail] = Outcome.fallback(offline, { write: false });
  assert.match(title, /could not reach stelfin/i);
  assert.match(detail, /reload/i);
});

test("a read answered 5xx or an unknown status may say nothing changed", () => {
  // A GET changes nothing, so here it is simply true.
  for (const err of [crashed, teapot]) {
    const [, detail] = Outcome.fallback(err, { write: false });
    assert.match(detail, /nothing was changed/i);
  }
});

test("with no options it is treated as a read", () => {
  assert.deepStrictEqual(Outcome.fallback(offline), Outcome.fallback(offline, { write: false }));
});

test("no signing page falls back to saying nothing happened", () => {
  // The defaults these pages used to have. Each one was reached after a write
  // whose outcome the page could not know.
  const fs = require("node:fs");
  const path = require("node:path");
  const banned = [
    "Nothing was changed — please try again in a moment.",
    "Nothing has been sent. Please try again in a moment.",
  ];
  for (const page of ["approve.js", "confirm.js", "reclaim.js", "link.js"]) {
    const source = fs.readFileSync(path.join(__dirname, page), "utf8");
    for (const phrase of banned) {
      assert.ok(!source.includes(phrase), `${page} still says "${phrase}"`);
    }
    assert.match(source, /StelfinOutcome\.fallback\(/, `${page} does not use StelfinOutcome for unknown failures`);
  }
});
