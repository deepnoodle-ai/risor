// The limits of size for values that leave a run (03-host.md 3.2.4 items 1 to
// 4; f10 6.1 item 12): the JSON text's text limit and the decode's copy limit.
// The suite pins the text limit with small texts (suite/groups/
// groups-json-limit.json); these tests pin what it cannot: the defaults, the
// limit turned off, the decode, and that the writer stops early.

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { createEnv, decode, jsonText, loadValue, LoadError, parse, renderJSON, RisorError, tryLoad } from "../src/host/api.ts";
import { typeAny } from "../src/host/type.ts";

function thrown(f: () => unknown): RisorError {
  try {
    f();
  } catch (e) {
    assert.ok(e instanceof RisorError, String(e));
    return e;
  }
  assert.fail("no error");
}

/** A list shared at each of `n` levels: a few units to build, a text of some 8 × 2^n code units. */
function shared(n: number): unknown {
  let a: unknown = [1, 2];
  for (let i = 0; i < n; i++) a = [a, a];
  return a;
}

/** The diagnostic of a limit of size (03 3.2.4 item 2). */
function sizeDiagnostic(limit: number) {
  return { phase: "run", code: "allocation-exceeded", class: "limit", message: `the run needed more than its limit of ${limit} allocation units` };
}

describe("the text limit of jsonText (03 3.2.4 items 1 and 2)", () => {
  test("given none it is 1,000,000 units: a text may weigh 64,000,063 code units", () => {
    const s = "a".repeat(64_000_061);
    assert.equal(jsonText(s).length, 64_000_063);
    const e = thrown(() => jsonText([s]));
    assert.deepEqual(e.diagnostics, [sizeDiagnostic(1_000_000)]);
    assert.equal(e.phase, "run");
    assert.equal(e.usage, undefined);
    // null turns it off, as it turns off the allocation limit.
    assert.equal(jsonText([s], { limit: null }).length, 64_000_065);
    // An absent limit is the default.
    assert.deepEqual(thrown(() => jsonText([s], { limit: undefined })).diagnostics, [sizeDiagnostic(1_000_000)]);
  });

  test("a limit the host gives: size is weight / 64, rounded down", () => {
    assert.equal(jsonText("a".repeat(125), { limit: 1 }).length, 127);
    assert.deepEqual(thrown(() => jsonText("a".repeat(126), { limit: 1 })).diagnostics, [sizeDiagnostic(1)]);
    // `{"k":"` and `"}` weigh 8, and each code point above U+FFFF 2.
    assert.equal(jsonText({ k: "😀".repeat(27) }, { limit: 0 }), `{"k":"${"😀".repeat(27)}"}`);
    assert.deepEqual(thrown(() => jsonText({ k: "😀".repeat(28) }, { limit: 0 })).diagnostics, [sizeDiagnostic(0)]);
    // A one-argument call keeps working.
    assert.equal(jsonText(new Map<string, unknown>([["b", [1, "x\n"]], ["a", null]])), '{"a":null,"b":[1,"x\\n"]}');
  });

  test("a limit that is not a whole number of 0 or more, or null, is bad-limit", () => {
    for (const limit of [-1, 1.5, Number.NaN, Infinity, 2 ** 53, "10" as unknown as number]) {
      const e = thrown(() => jsonText(1, { limit }));
      assert.equal(e.phase, "declare");
      assert.equal(e.diagnostics[0].code, "bad-limit");
    }
  });

  test("the writer stops at the limit: a list shared at each of 30 levels fails at once", () => {
    // Its text weighs about 8.6 billion code units: past each of these limits.
    const a = shared(30);
    for (const limit of [undefined, 10, 100_000_000]) {
      const t0 = performance.now();
      assert.deepEqual(thrown(() => jsonText(a, { limit })).diagnostics, [sizeDiagnostic(limit ?? 1_000_000)]);
      assert.ok(performance.now() - t0 < 250, `limit ${limit}: ${performance.now() - t0} ms`);
    }
    // A value of the same shape that fits is written whole, as JSON.stringify writes it.
    assert.equal(jsonText(shared(8), { limit: 31 }), JSON.stringify(shared(8)));
    assert.equal(thrown(() => jsonText(shared(8), { limit: 30 })).diagnostics[0].code, "allocation-exceeded");
  });

  test("the other failures stand where the writer meets them", () => {
    const big = "a".repeat(200);
    assert.equal(thrown(() => jsonText([Symbol("x"), big], { limit: 0 })).diagnostics[0].code, "wrong-kind");
    assert.equal(thrown(() => jsonText([big, Symbol("x")], { limit: 0 })).diagnostics[0].code, "allocation-exceeded");
    assert.equal(thrown(() => jsonText([Infinity, big], { limit: 0 })).diagnostics[0].code, "number-range");
  });

  test("a part that stands at many places at many depths: the depth limit still holds", () => {
    // s nests 150 levels, and weighs more than 64 code units.
    let s: unknown = "x".repeat(100);
    for (let i = 0; i < 150; i++) s = [s];
    let deep: unknown = s;
    for (let i = 0; i < 60; i++) deep = [deep];
    assert.equal(jsonText([s, s]), JSON.stringify([s, s]));
    // Counted at depth 1 first, then met at depth 61, where it passes 200.
    assert.equal(thrown(() => jsonText([s, deep])).diagnostics[0].code, "depth-exceeded");
    assert.equal(thrown(() => jsonText([deep, s])).diagnostics[0].code, "depth-exceeded");
  });

  test("a host value that changes while it is read still cannot pass the limit", () => {
    let reads = 0;
    // mapKeys and the read of the value each call the getter: short twice, then long.
    const o = {
      get k() {
        reads++;
        return reads <= 2 ? "a" : "a".repeat(500);
      },
    };
    assert.deepEqual(thrown(() => jsonText(o, { limit: 1 })).diagnostics, [sizeDiagnostic(1)]);
    assert.ok(reads >= 3);
  });
});

describe("the copy limit of decode (f10 6.1 item 12)", () => {
  test("given none it is 1,000,000 units: a list of n counts 1 + n", () => {
    assert.equal((decode(new Array(999_999).fill(0)) as unknown[]).length, 999_999);
    const e = thrown(() => decode(new Array(1_000_000).fill(0)));
    assert.deepEqual(e.diagnostics, [sizeDiagnostic(1_000_000)]);
    assert.equal(e.diagnostics[0].path, undefined);
    // null turns it off.
    assert.equal((decode(new Array(1_000_000).fill(0), { limit: null }) as unknown[]).length, 1_000_000);
  });

  test("a map counts 1 + n and the size of each key; a string its size; at each place it stands", () => {
    const m = new Map([["k".repeat(64), "v".repeat(128)]]);
    assert.deepEqual(decode(m, { limit: 5 }), { ["k".repeat(64)]: "v".repeat(128) });
    assert.deepEqual(thrown(() => decode(m, { limit: 4 })).diagnostics, [sizeDiagnostic(4)]);
    const s = "x".repeat(64);
    assert.deepEqual(decode([s, s], { limit: 5 }), [s, s]);
    assert.deepEqual(thrown(() => decode([s, s], { limit: 4 })).diagnostics, [sizeDiagnostic(4)]);
    assert.deepEqual(decode([null, true, 1.5], { limit: 4 }), [null, true, 1.5]);
  });

  test("50 references to one string of weight 6,400,000 count 5,000,051: refused, at once", () => {
    const s = "x".repeat(6_400_000);
    const xs = new Array(50).fill(s);
    const t0 = performance.now();
    assert.deepEqual(thrown(() => decode(xs)).diagnostics, [sizeDiagnostic(1_000_000)]);
    assert.ok(performance.now() - t0 < 250);
    assert.equal((decode(xs, { limit: 5_000_051 }) as string[])[49], s);
    assert.equal(thrown(() => decode(xs, { limit: 5_000_050 })).diagnostics[0].code, "allocation-exceeded");
  });

  test("a list shared at each of 30 levels is refused before it is copied whole", () => {
    const t0 = performance.now();
    assert.deepEqual(thrown(() => decode(shared(30))).diagnostics, [sizeDiagnostic(1_000_000)]);
    assert.deepEqual(thrown(() => decode(shared(30), { limit: 100 })).diagnostics, [sizeDiagnostic(100)]);
    assert.ok(performance.now() - t0 < 1_000);
  });

  test("a limit that is not a whole number of 0 or more, or null, is bad-limit", () => {
    const e = thrown(() => decode([1], { limit: -1 }));
    assert.equal(e.phase, "declare");
    assert.equal(e.diagnostics[0].code, "bad-limit");
  });

  test("step 5 of a load has the default limit, whatever the environment's limits are", () => {
    const strings = Array.from({ length: 50 }, () => "s").join(", ");
    const src = `const s = "x".repeat(6400000); [${strings}]`;
    for (const allocation of [null, 100_000_000]) {
      const env = createEnv({ limits: { allocation } });
      const r = tryLoad(env, src, { expected: "string[]" });
      assert.ok(!r.ok);
      assert.equal(r.step, 5);
      assert.deepEqual(r.diagnostics, [sizeDiagnostic(1_000_000)]);
      assert.throws(() => loadValue(env, src, { expected: "string[]" }), (e) => e instanceof LoadError && e.step === 5 && e.diagnostics[0].class === "limit");
      // Without step 5 the host has the run's value, and can decode it with its own limit.
      const v = loadValue(env, src, { expected: "string[]", decode: false });
      assert.equal((decode(v, { limit: null }) as string[]).length, 50);
    }
    // A run that its own limits allow; the program costs about 100,000 units.
    assert.ok(createEnv({ limits: { allocation: null } }).compile(parse(src)).measure().usage.allocated > 100_000);
  });
});

describe("the plain form of a Standard Schema validate (03 3.2.4 item 4)", () => {
  test("below any, the copy counts as the decode does, against its default limit", () => {
    const t0 = performance.now();
    const r = typeAny["~standard"].validate(shared(30)) as { issues?: { message: string; path?: unknown }[] };
    assert.ok(performance.now() - t0 < 1_000);
    assert.deepEqual(r.issues, [{ message: "the run needed more than its limit of 1000000 allocation units" }]);
    assert.deepEqual((typeAny["~standard"].validate(new Map([["a", [1, "x"]]])) as { value: unknown }).value, { a: [1, "x"] });
    assert.equal(((typeAny["~standard"].validate(new Array(999_999).fill(0)) as { value: unknown[] }).value).length, 999_999);
    assert.ok("issues" in (typeAny["~standard"].validate(new Array(1_000_000).fill(0)) as object));
  });
});

describe("host data is read only as far as the limit (03 3.2.4 item 2, f10 6.1 item 12)", () => {
  /** A host Map that counts the entries read from it. */
  class CountingMap extends Map<string, unknown> {
    reads = 0;
    override *[Symbol.iterator](): MapIterator<[string, unknown]> {
      for (const e of super[Symbol.iterator]()) {
        this.reads++;
        yield e;
      }
    }
  }
  const big = (n: number) => {
    const m = new CountingMap();
    for (let i = 0; i < n; i++) m.set(`k${i}`, i);
    return m;
  };
  /** The lengths of the strings made well formed while `f` runs. */
  const checked = (f: () => void): number[] => {
    const seen: number[] = [];
    const own = String.prototype.isWellFormed;
    String.prototype.isWellFormed = function (this: string) {
      seen.push(this.length);
      return own.call(this);
    };
    try {
      f();
    } finally {
      String.prototype.isWellFormed = own;
    }
    return seen;
  };
  test("jsonText refuses a map that cannot fit before it reads the rest of its keys", () => {
    const m = big(100_000);
    assert.equal(thrown(() => jsonText(m, { limit: 0 })).diagnostics[0].code, "allocation-exceeded");
    // Under 63 code units, each entry weighing at least its key and 5: at most 13 entries are read, in each pass.
    assert.ok(m.reads <= 13, `${m.reads} entries read`);
    const small = big(3);
    assert.equal(jsonText(small, { limit: 0 }), '{"k0":0,"k1":1,"k2":2}');
    // An opaque value inside a map that cannot fit: which failure is met first is the binding's (3.2.4 item 2).
    const withOpaque = new Map<string, unknown>([["a", new Date(0)], ["b".repeat(100), 1]]);
    assert.equal(thrown(() => jsonText(withOpaque, { limit: 0 })).diagnostics[0].code, "allocation-exceeded");
    assert.equal(thrown(() => jsonText(withOpaque)).diagnostics[0].code, "wrong-kind");
  });
  test("decode and the Standard Schema copy charge a map by its entries before they read the rest", () => {
    const m = big(100_000);
    assert.equal(thrown(() => decode(m, { limit: 10 })).diagnostics[0].code, "allocation-exceeded");
    assert.ok(m.reads <= 11, `${m.reads} entries read`);
    assert.deepEqual(decode(big(9), { limit: 10 }), Object.fromEntries(Array.from({ length: 9 }, (_, i) => [`k${i}`, i])));
    const n = big(2_000_000);
    const r = typeAny["~standard"].validate(n) as { issues?: { message: string; path?: unknown }[] };
    assert.equal(r.issues?.length, 1);
    assert.ok(n.reads <= 1_000_000, `${n.reads} entries read`);
  });
  test("plainOf enforces the depth cap of 200 and preserves paths in place", () => {
    const nest = (n: number) => {
      let x: unknown = 1;
      for (let i = 0; i < n; i++) x = [x];
      return x;
    };
    assert.ok("value" in (typeAny["~standard"].validate(nest(200)) as object));
    const over = typeAny["~standard"].validate(nest(201)) as { issues?: { message: string; path?: unknown }[] };
    assert.deepEqual(over.issues, [{ message: "calls and nested values went deeper than the depth limit of 200" }]);
    const veryDeep = typeAny["~standard"].validate(nest(15_000)) as { issues?: { message: string; path?: unknown }[] };
    assert.deepEqual(veryDeep.issues, [{ message: "calls and nested values went deeper than the depth limit of 200" }]);
    const multi = typeAny["~standard"].validate([{ a: NaN }, { b: [1, Infinity] }]) as { issues?: { message: string; path?: unknown }[] };
    assert.deepEqual(multi.issues?.map((i) => i.path), [[0, "a"], [1, "b", 1]]);
  });
  test("renderJSON stops at the 10,000-code-point cap without escaping huge strings or sorting huge maps", () => {
    const diag = (data: unknown) => ({ phase: "run" as const, code: "failed", message: "boom", data, trace: [] });
    const parsed = (data: unknown) => JSON.parse(renderJSON([diag(data)])) as { data: unknown };
    // Exact 10,000-code-point boundaries for ASCII, non-BMP surrogate pairs, and control escapes.
    assert.equal(parsed("a".repeat(9_998)).data, "a".repeat(9_998));
    assert.equal(parsed("a".repeat(9_999)).data, null);
    assert.equal(parsed("😀".repeat(9_998)).data, "😀".repeat(9_998));
    assert.equal(parsed("😀".repeat(9_999)).data, null);
    assert.equal(parsed("\u0000".repeat(1_666)).data, "\u0000".repeat(1_666));
    assert.equal(parsed("\u0000".repeat(1_667)).data, null);
    // Huge host string is rejected before isWellFormed is called.
    const hugeStr = "\\".repeat(1_000_000);
    assert.deepEqual(checked(() => assert.equal(parsed(hugeStr).data, null)), []);
    // Massive host Map stops reading entries before sorting.
    const m = big(100_000);
    assert.equal(parsed(m).data, null);
    assert.ok(m.reads <= 2_000, `${m.reads} entries read`);
  });
  test("a host string is tested by its length before it is read", () => {
    const s = "a".repeat(100_000) + "\ud800";
    assert.deepEqual(checked(() => thrown(() => jsonText(s, { limit: 0 }))), []);
    assert.deepEqual(checked(() => thrown(() => decode([s], { limit: 0 }))), []);
    assert.deepEqual(checked(() => thrown(() => jsonText([s], { limit: 0 }))), []);
    // Within the limit it is read, and made well formed.
    assert.equal(jsonText(s, { limit: 2_000 }), `"${"a".repeat(100_000)}�"`);
    assert.equal(decode(s), `${"a".repeat(100_000)}�`);
  });
});
