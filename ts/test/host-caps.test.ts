// Unit tests of the three counts a host may lower (03 3.6.1 item 7, 05
// 20.9, f05 2.6): chain length, union variants and map merges. The data
// cases are in suite/core-check/check-host-caps.json; these cover the API.

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { createEnv, Env, jsonText, parse, RisorError } from "../src/host/api.ts";
import { hover } from "../src/tools/assist.ts";

function declareError(f: () => unknown): RisorError {
  try {
    f();
  } catch (e) {
    assert.ok(e instanceof RisorError);
    assert.equal(e.phase, "declare");
    return e;
  }
  assert.fail("no declare error");
}

function checkError(f: () => unknown): RisorError {
  try {
    f();
  } catch (e) {
    assert.ok(e instanceof RisorError);
    assert.equal(e.phase, "check");
    return e;
  }
  assert.fail("no check error");
}

describe("03 3.3.4: bad-limit for the three counts", () => {
  const code = (limits: Record<string, unknown>) => {
    try {
      createEnv({ limits: limits as never });
      return "ok";
    } catch (e) {
      assert.ok(e instanceof RisorError);
      assert.equal(e.phase, "declare");
      return e.diagnostics[0].code;
    }
  };
  test("chain and variants outside 1 to 256", () => {
    for (const k of ["chain", "variants"]) {
      for (const v of [0, -1, 257, 1000, 2.5, null, "8", Infinity]) assert.equal(code({ [k]: v }), "bad-limit", `${k}: ${String(v)}`);
      assert.equal(code({ [k]: 1 }), "ok");
      assert.equal(code({ [k]: 256 }), "ok");
    }
  });
  test("merges outside 0 to 32", () => {
    for (const v of [-1, 33, 1.5, null, "4"]) assert.equal(code({ merges: v }), "bad-limit", String(v));
    assert.equal(code({ merges: 0 }), "ok");
    assert.equal(code({ merges: 32 }), "ok");
  });
  test("the message names the range", () => {
    const e = declareError(() => createEnv({ limits: { chain: 300 } }));
    assert.equal(e.diagnostics[0].message, "the chain limit must be a whole number from 1 to 256");
    const m = declareError(() => createEnv({ limits: { merges: 40 } }));
    assert.equal(m.diagnostics[0].message, "the merges limit must be a whole number from 0 to 32");
  });
  test("a child with a bad limit is bad-limit", () => {
    assert.equal(declareError(() => createEnv().with({ limits: { variants: 0 } })).diagnostics[0].code, "bad-limit");
  });
});

describe("03 3.6.1 item 7: a host's lower counts", () => {
  test("a chain past the limit is check-limit, the only diagnostic", () => {
    const env = createEnv({ limits: { chain: 2 } });
    assert.equal(env.compile(parse("1 + 2 + 3")).run(), 6);
    const e = checkError(() => env.compile(parse("1 + 2 + 3 + 4 + nope")));
    assert.equal(e.diagnostics.length, 1);
    assert.equal(e.diagnostics[0].code, "check-limit");
    assert.equal(e.diagnostics[0].message, "this chain has more than 2 links");
    assert.equal(checkError(() => env.check(parse("1 + 2 + 3 + 4"))).diagnostics[0].code, "check-limit");
  });
  test("a compile without a check is held to the defaults", () => {
    const env = createEnv({ limits: { chain: 1, merges: 0, variants: 1 } });
    assert.equal(env.compile(parse("1 + 2 + 3"), { check: false }).run(), 6);
    assert.equal(jsonText(env.compile(parse("{...{a: 1}}"), { check: false }).run()), `{"a":1}`);
    assert.equal(env.compile(parse(`null as {k: "a"} | {k: "b"} | null`), { check: false }).run(), null);
  });
  test("merges and variants", () => {
    const env = createEnv({ limits: { merges: 1, variants: 2 } });
    assert.equal(jsonText(env.compile(parse("{...{a: 1}}")).run()), `{"a":1}`);
    const m = checkError(() => env.compile(parse("{...{a: 1}, ...{b: 2}}")));
    assert.equal(m.diagnostics[0].message, "this map literal has more than 1 spreads and computed keys");
    const v = checkError(() => env.compile(parse(`null as {k: "a"} | {k: "b"} | {k: "c"} | null`)));
    assert.equal(v.diagnostics[0].message, "the union here has more than 2 variants");
  });
  test("a host type keeps 256 variants", () => {
    const env = createEnv({ vars: { u: `{k: "a"} | {k: "b"} | {k: "c"}` }, limits: { variants: 2 } });
    assert.equal(jsonText(env.compile(parse("u")).run({ u: { k: "b" } })), `{"k":"b"}`);
    assert.equal(env.parseType(`{k: "a"} | {k: "b"} | {k: "c"}`).toString(), `{k: "a"} | {k: "b"} | {k: "c"}`);
  });
  test("a child keeps the parent's counts unless it gives its own", () => {
    const parent = createEnv({ limits: { chain: 2 } });
    assert.equal(checkError(() => parent.with({}).compile(parse("1 + 2 + 3 + 4"))).diagnostics[0].code, "check-limit");
    assert.equal(parent.with({ limits: { chain: 256 } }).compile(parse("1 + 2 + 3 + 4")).run(), 10);
  });
  test("hover is not changed by a lower chain limit (05 20.9 item 6)", () => {
    const env = createEnv({ vars: { x: "int" }, limits: { chain: 1 } });
    const h = hover(env, "x + x + x", { line: 1, column: 1 });
    assert.ok(h !== null);
  });
});

describe("f01 5.3: the description holds the three counts", () => {
  test("defaults, and a lower limit, read back", () => {
    assert.deepEqual(createEnv().describe().limits, { steps: 1_000_000, allocation: 1_000_000, depth: 200, chain: 256, variants: 256, merges: 32 });
    const env = createEnv({ limits: { chain: 8, variants: 16, merges: 0 } });
    const d = env.describe();
    assert.deepEqual(d.limits, { steps: 1_000_000, allocation: 1_000_000, depth: 200, chain: 8, variants: 16, merges: 0 });
    const back = Env.fromDescription(JSON.parse(JSON.stringify(d)));
    assert.deepEqual(back.describe(), d);
  });
  test("a description without the counts is not a description", () => {
    const d = createEnv().describe() as unknown as { limits: Record<string, unknown> };
    const { chain: _c, ...limits } = d.limits;
    assert.throws(() => Env.fromDescription({ ...d, limits }), /not a description: no limit chain/);
    assert.equal(declareError(() => Env.fromDescription({ ...d, limits: { ...d.limits, merges: 64 } })).diagnostics[0].code, "bad-limit");
  });
});
