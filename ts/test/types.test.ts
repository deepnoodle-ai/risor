// Unit tests of the checker for what the data cannot hold (05):
// the laws of Join, Fits, Merge, Truthy and Falsy on hand-made types, printing
// read back through the parser, and the limits of 05-types.md section 20.

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import {
  ANY, BOOL, FLOAT, INT, NEVER, NULL, STRING, falsyPart, fits, fromNode, join, lit, listOf, mapOf, merge, opaque,
  printType, record, truthyPart, typeEqual, withNull,
} from "../src/types/type.ts";
import type { Type } from "../src/types/type.ts";
import { parseType } from "../src/types/typetext.ts";
import { createEnv, execute, parse } from "../src/host/api.ts";
import { tryCheck } from "./helpers.ts";

const req = (type: Type) => ({ type, optional: false });
const opt = (type: Type) => ({ type, optional: true });

const SAMPLES: Type[] = [
  ANY, NEVER, NULL, BOOL, INT, FLOAT, STRING, lit("a"), lit("a", "b"), lit(""), withNull(INT), listOf(INT), listOf(NEVER),
  listOf(withNull(STRING)), opaque("Time"), withNull(opaque("Time")), mapOf(FLOAT), mapOf(ANY), record([]),
  record([["a", req(INT)]]), record([["a", opt(INT)], ["b", req(withNull(STRING))]]), record([["a", req(INT)]], ANY),
  record([["x", req(listOf(record([["y", opt(BOOL)]])))]]), { num: "int", str: new Set(["fail", "pass"]), null: true },
];

const eq = (a: Type, b: Type, what: string) => assert.ok(typeEqual(a, b), `${what}: ${printType(a)} vs ${printType(b)}`);

describe("05 4.1: Join", () => {
  test("commutative, associative, idempotent; never is the identity; any absorbs", () => {
    for (const a of SAMPLES) {
      eq(join(a, a), a, `idempotent ${printType(a)}`);
      eq(join(a, NEVER), a, `never ${printType(a)}`);
      eq(join(a, ANY), ANY, `any ${printType(a)}`);
      for (const b of SAMPLES) {
        eq(join(a, b), join(b, a), `commutative ${printType(a)}, ${printType(b)}`);
        for (const c of SAMPLES.slice(0, 12)) eq(join(join(a, b), c), join(a, join(b, c)), "associative");
      }
    }
  });
  test("two records join into one record", () => {
    const t = join(record([["a", req(INT)]]), record([["b", req(STRING)]]));
    assert.equal(printType(t), "{a?: int, b?: string}");
    assert.equal(printType(join(INT, FLOAT)), "float");
    assert.equal(printType(join(lit("a"), STRING)), "string");
  });
});

describe("05 4.2: Fits", () => {
  test("reflexive, and each side fits the Join", () => {
    for (const a of SAMPLES) {
      assert.notEqual(fits(a, a), 0, `reflexive ${printType(a)}`);
      for (const b of SAMPLES) assert.notEqual(fits(a, join(a, b)), 0, `${printType(a)} fits Join with ${printType(b)}`);
    }
  });
  test("the examples of 4.2, and fits that use any", () => {
    const a = record([["a", req(INT)]]);
    assert.equal(fits(a, mapOf(INT)), 1);
    assert.equal(fits(a, record([["a", req(INT)]], ANY)), 1);
    assert.equal(fits(a, record([["a", req(INT)], ["b", opt(STRING)]])), 1);
    assert.equal(fits(record([["a", req(INT)], ["b", req(INT)]]), a), 0);
    assert.equal(fits(record([["a", opt(INT)]]), a), 0);
    assert.equal(fits(ANY, INT), 2);
    assert.equal(fits(listOf(ANY), listOf(INT)), 2);
    assert.equal(fits(NEVER, INT), 1);
    assert.equal(fits(INT, ANY), 1);
  });
});

describe("05 4.3 and 7.6: Merge", () => {
  test("a spread and a computed key", () => {
    const r = record([["a", req(INT)]]).map!;
    assert.equal(printType({ map: merge(r, record([["b", req(STRING)]]).map!) }), "{a: int, b: string}");
    assert.equal(printType({ map: merge(r, mapOf(lit("x")).map!) }), '{a: int | "x", ..."x"}');
    assert.equal(printType({ map: merge(r, ANY) }), "{a: any, ...}");
  });
});

describe("05 4.4: Truthy and Falsy", () => {
  test("Join(Truthy(T), Falsy(T)) is T", () => {
    for (const t of SAMPLES) {
      if (t === ANY) continue;
      const back = join(truthyPart(t), falsyPart(t));
      // The parts of a list and a record are themselves types, so compare by Fits both ways.
      assert.notEqual(fits(back, t), 0, printType(t));
      assert.notEqual(fits(t, back), 0, printType(t));
    }
  });
  test("the rows of the table", () => {
    assert.equal(printType(truthyPart(NULL)), "never");
    assert.equal(printType(falsyPart(record([["id", req(INT)]]))), "never");
    assert.equal(printType(falsyPart(opaque("Time"))), "never");
    assert.equal(printType(falsyPart(STRING)), '""');
    assert.equal(printType(falsyPart(listOf(INT))), "never[]");
  });
});

describe("05 3.9: printing reads back as the same type", () => {
  const ctx = { opaque: new Set(["Time"]) };
  for (const t of SAMPLES) {
    test(printType(t), () => {
      const p = parseType(printType(t));
      assert.ok(p.ok, printType(t));
      eq(fromNode(p.node, ctx), t, "round trip");
    });
  }
  test("the examples of 3.9", () => {
    assert.equal(printType(listOf(NEVER)), "never[]");
    assert.equal(printType(listOf(listOf(INT))), "int[][]");
    assert.equal(printType(withNull(lit("fail", "pass"))), '"fail" | "pass" | null');
    assert.equal(printType(listOf(withNull(INT))), "(int | null)[]");
    assert.equal(printType(record([["action", req(STRING)]], ANY)), "{action: string, ...}");
    assert.equal(printType(record([["owner", req(withNull(STRING))], ["note", opt(STRING)]])), "{note?: string, owner: string | null}");
  });
});

describe("05 section 20: the checker's limits", () => {
  // The check deadline is off: these programs are large on purpose, and a slow machine must not stop their check.
  const env = createEnv({ varRecord: "{x: int}", limits: { checkDeadlineMs: null } });
  const codes = (src: string) => {
    const c = tryCheck(env, parse(src));
    return c.ok ? [] : c.diagnostics.map((d) => d.code);
  };
  test("20.2: the chain f0 to f100", () => {
    const chain = (n: number) => {
      let s = "const f0 = q => q;";
      for (let i = 1; i <= n; i++) s += ` const f${i} = q => f${i - 1}(q);`;
      return s + ` f${n}(1)`;
    };
    assert.deepEqual(codes(chain(99)), []);
    assert.deepEqual(codes(chain(100)), ["check-limit"]);
  });
  test("20.3: the 1,001st use", () => {
    const uses = (n: number) => "const f = q => q; [" + Array.from({ length: n }, () => "f(1)").join(", ") + "]";
    assert.deepEqual(codes(uses(1000)), []);
    assert.deepEqual(codes(uses(1001)), ["check-limit"]);
  });
  test("20.3 item 2: the seed rule's second check of a named lambda is a use too", () => {
    const xs = createEnv({ varRecord: "{xs: int[]}" });
    const calls = (n: number) => 'const f = (a, x) => "s"; [' + Array.from({ length: n }, () => "xs.reduce(f, 0)").join(", ") + "]";
    const at = (src: string) => {
      const c = tryCheck(xs, parse(src));
      return c.ok ? [] : c.diagnostics.map((d) => `${d.code} ${d.span?.start.column}`);
    };
    // Each call is two uses, its check and its second check: 500 calls are 1,000, and the 501st call is the 1,001st.
    assert.deepEqual(at(calls(500)), []);
    assert.deepEqual(at(calls(501)), [`check-limit ${calls(501).lastIndexOf("f, 0)") + 1}`]);
  });
  test("20.4: a type the checker builds deeper than 64", () => {
    assert.deepEqual(codes("[".repeat(64) + "]".repeat(64)), []);
    const c = tryCheck(env, parse("[".repeat(65) + "]".repeat(65)));
    assert.ok(!c.ok && c.diagnostics.some((d) => d.code === "check-limit"));
  });
  test("20.6: long flat programs are checked by loops", () => {
    // A chain has at most 256 links (01 13.3): each kind at the limit, then 40 of them on const lines. An if of
    // 255 `else if` parts is 256 conditionals.
    const n = 256;
    const chains = [
      Array.from({ length: n + 1 }, () => "x").join(" + "),
      "x > 0" + " && x > 0".repeat(n),
      "x > 0 ? 1 : ".repeat(n) + "2",
      "if (x > 0) { 1 } " + "else if (x > 1) { 2 } ".repeat(n - 1) + "else { 3 }",
    ];
    for (const c of chains) assert.deepEqual(codes(c), []);
    assert.deepEqual(codes(Array.from({ length: 40 }, (_, i) => `const c${i} = ${chains[i % 4]};`).join(" ") + " c0"), []);
    assert.deepEqual(codes(Array.from({ length: 10000 }, (_, i) => `const a${i} = ${i};`).join(" ") + " a0"), []);
    assert.deepEqual(codes("{a: {a: 1}}" + ".a".repeat(2)), []);
  });
  test("100 levels of nesting are checked without the host's stack", () => {
    assert.deepEqual(codes("(".repeat(100) + "x" + ")".repeat(100)), []);
    assert.deepEqual(codes("[".repeat(64) + "x" + "]".repeat(64)), []);
    assert.deepEqual(codes("-".repeat(100) + "x"), []);
  });
});

describe("the check stage of the host API (03 3.2)", () => {
  const env = createEnv({ varRecord: "{report: {verdict: string} | null}" });
  test("check alone gives the type and the sites", () => {
    const c = tryCheck(env, parse('report && report.verdict == "APPROVE"'));
    assert.ok(c.ok);
    assert.equal(c.type, "bool | null");
  });
  test("an expected result", () => {
    const c = tryCheck(env, parse('report && report.verdict == "APPROVE"'), "bool");
    assert.ok(!c.ok);
    assert.equal(c.diagnostics[0].code, "result-mismatch");
    assert.ok(tryCheck(env, parse('report && report.verdict == "APPROVE"'), "condition").ok);
  });
  test("compile with a check fails on a type error; without one it runs", () => {
    assert.throws(() => env.compile(parse("report.verdict")));
    assert.equal(env.compile(parse("report.verdict"), { check: false }).run({ report: { verdict: "x" } }), "x");
  });
  test("a checked and an unchecked run of one program agree, but for the class (03 3.7.6)", () => {
    const e2 = createEnv({ varRecord: "{o: {a: int}}" });
    const checked = execute(e2.compile(parse("o.a + 1")), { o: {} });
    const unchecked = execute(e2.compile(parse("o.a + 1"), { check: false }), { o: {} });
    assert.ok(!checked.ok && !unchecked.ok);
    assert.deepEqual([checked.diagnostic.code, checked.diagnostic.span, checked.diagnostic.message], [unchecked.diagnostic.code, unchecked.diagnostic.span, unchecked.diagnostic.message]);
    assert.deepEqual(checked.usage, unchecked.usage);
    assert.equal(checked.diagnostic.class, "environment");
    assert.equal(unchecked.diagnostic.class, "dynamic");
  });
});

describe("a chain of Joins shares a line of fields (05 20.7)", () => {
  test("a Join run by a signal's getter while the added fields are measured does not leak into it", async () => {
    const { record, join, INT, printType } = await import("../src/types/type.ts");
    const { withCheckBudget } = await import("../src/types/budget.ts");
    const rec = (keys: string[]) => record(keys.map((k) => [k, { type: INT, optional: false }]));
    const keys = (from: number, n: number) => Array.from({ length: n }, (_, i) => `k${from + i}`);
    // The added fields are records made for each Join, so measuring them, their size and their references,
    // runs tests, and a test reads the signal. Joined after a1, then before it.
    const wide = (from: number) => record(keys(from, 3000).map((k) => [k, { type: record([["x", { type: INT, optional: false }], ["y", { type: INT, optional: true }]]), optional: false }]));
    const a1Of = () => join(join(rec(keys(0, 40)), rec(["k40"])), rec(["k41"]));
    for (const [what, run] of [
      ["after", (a1: Type) => join(a1, wide(1000))],
      ["before", (a1: Type) => join(wide(1000), a1)],
    ] as const) {
      const want = printType(run(a1Of()));
      for (let k = 1; k <= 40; k++) {
        const a1 = a1Of();
        let reads = 0;
        const signal = {
          get aborted() {
            if (++reads === k) {
              join(a1, rec([`q${k}`]));
              join(rec([`p${k}`]), a1);
            }
            return false;
          },
        } as unknown as AbortSignal;
        const got = withCheckBudget(null, signal, () => run(a1));
        assert.equal(printType(got), want, `${what}: the getter's Join at read ${k}`);
      }
    }
  });

  test("a Join run by a signal's getter in the middle of another does not leak into it", async () => {
    const { record, join, INT, printType } = await import("../src/types/type.ts");
    const { withCheckBudget } = await import("../src/types/budget.ts");
    const rec = (keys: string[]) => record(keys.map((k) => [k, { type: INT, optional: false }]));
    const keys = (from: number, n: number) => Array.from({ length: n }, (_, i) => `k${from + i}`);
    // a1's fields are a line (a record of 32 fields or more, extended by a Join), and a1 is at its end.
    const a1Of = () => join(join(rec(keys(0, 40)), rec(["k40"])), rec(["k41"]));
    const bOf = () => rec(keys(1000, 3000));
    const want = printType(join(a1Of(), bOf()));
    // A host's getter, read at the kth test, joins a1 with a record of another key: the line grows. At some
    // k the read falls inside the loop of the outer Join, after its first look at the line's end.
    for (let k = 1; k <= 12; k++) {
      const a1 = a1Of();
      let reads = 0;
      const signal = {
        get aborted() {
          if (++reads === k) join(a1, rec([`q${k}`]));
          return false;
        },
      } as unknown as AbortSignal;
      const got = withCheckBudget(null, signal, () => join(a1, bOf()));
      assert.equal(printType(got), want, `the getter's Join at read ${k}`);
    }
  });
});

describe("a test of the check deadline inside a shared structure (05 20.8)", () => {
  test("a union of literal sets run by a signal's getter in the middle of another does not leak into it", async () => {
    const { unionLits } = await import("../src/types/type.ts");
    const { withCheckBudget } = await import("../src/types/budget.ts");
    const strs = (from: number, n: number) => new Set(Array.from({ length: n }, (_, i) => `s${from + i}`));
    // a1 is the newest set of its line: a union that adds to it appends to the line in place.
    const a1Of = () => unionLits(unionLits(strs(0, 40), new Set(["s40"])), new Set(["s41"]));
    const b = strs(1000, 3000);
    const want = [...unionLits(a1Of(), b)];
    for (let k = 1; k <= 12; k++) {
      const a1 = a1Of();
      let reads = 0;
      const signal = {
        get aborted() {
          if (++reads === k) unionLits(a1, new Set([`z${k}`]));
          return false;
        },
      } as unknown as AbortSignal;
      const got = withCheckBudget(null, signal, () => unionLits(a1, b));
      assert.deepEqual([...got], want, `the getter's union at read ${k}`);
      assert.equal(got.size, want.length);
      assert.equal(got.has(`z${k}`), false);
    }
  });

  test("a literal set less some strings, by a signal's getter in the middle of another, does not leak into it", async () => {
    const { lit, without, printType } = await import("../src/types/type.ts");
    const { withCheckBudget } = await import("../src/types/budget.ts");
    const strs = (from: number, n: number) => Array.from({ length: n }, (_, i) => `s${from + i}`);
    // a1 is a set of 20,000 strings less 8,000, the newest of its line (src/types/type.ts LitMinus): a without
    // that takes more out appends to the line in place. A loop over a1 tests the deadline at each string taken out.
    const a1Of = () => without(without(lit(...strs(0, 20000)), lit(...strs(0, 7999)), false), lit("s7999"), false);
    const out = lit("s9000", "s9001");
    const want = printType(without(a1Of(), out, false));
    const wantA1 = printType(a1Of());
    for (let k = 1; k <= 24; k++) {
      const a1 = a1Of();
      let reads = 0;
      const signal = {
        get aborted() {
          if (++reads === k) without(a1, lit(`s${10000 + k}`), false);
          return false;
        },
      } as unknown as AbortSignal;
      const got = withCheckBudget(null, signal, () => {
        const x = without(a1, out, false);
        return [printType(x), printType(a1)];
      });
      assert.deepEqual(got, [want, wantA1], `the getter's without at read ${k}`);
    }
  });

  test("a union of variants of several shapes, narrowed by a signal's getter in the middle of another, or stopped", async () => {
    const { record, lit, listOf, unite, without, variantsOf, variantsType, printType, INT, STRING } = await import("../src/types/type.ts");
    const { withCheckBudget, CheckStop } = await import("../src/types/budget.ts");
    const shapes = [INT, STRING, record([["w", { type: INT, optional: false }]]), listOf(INT)];
    // A union of 256 variants whose key v has four types (a Simple with a mixed key, src/types/type.ts).
    const uOf = () => {
      let u: Type = record([["k", { type: lit("a0"), optional: false }], ["v", { type: shapes[0], optional: false }]]);
      for (let i = 1; i < 256; i++) u = unite(u, record([["k", { type: lit(`a${i}`), optional: false }], ["v", { type: shapes[i % 4], optional: i % 7 === 0 }]]));
      return u;
    };
    const pick = (u: Type, f: (i: number) => boolean) => variantsType(variantsOf(u as never).filter((_, i) => f(i)));
    const narrow = (u: Type) => {
      const x = without(u, pick(u, (i) => i % 3 === 0), true);
      const y = without(x, pick(u, (i) => i % 4 === 1 || i % 4 === 2), true);
      return [printType(x), printType(y)];
    };
    const want = narrow(uOf());
    // The reads of the signal in a whole narrowing of a new union: a stop at any of them must end it.
    let total = 0;
    const counted = uOf();
    const count = {
      get aborted() {
        total++;
        return false;
      },
    } as unknown as AbortSignal;
    withCheckBudget(null, count, () => narrow(counted));
    assert.ok(total >= 12, `${total} reads of the signal`);
    for (let k = 1; k <= 12; k++) {
      // A getter that narrows the same union another way at the kth read.
      const u = uOf();
      let reads = 0;
      const signal = {
        get aborted() {
          if (++reads === k) printType(without(u, pick(u, (i) => i % 5 === 0 || i % 4 === 3), true));
          return false;
        },
      } as unknown as AbortSignal;
      assert.deepEqual(withCheckBudget(null, signal, () => narrow(u)), want, `the getter's narrowing at read ${k}`);
      // A stop at the kth read keeps nothing half made: the same narrowing after it gives the same types.
      const v = uOf();
      let stops = 0;
      const stop = {
        get aborted() {
          return ++stops >= k;
        },
      } as unknown as AbortSignal;
      let threw = false;
      try {
        withCheckBudget(null, stop, () => narrow(v));
      } catch (e) {
        assert.ok(e instanceof CheckStop, String(e));
        threw = true;
      }
      assert.ok(threw, `a stop at read ${k} of ${total} ends the narrowing`);
      assert.deepEqual(narrow(v), want, `stopped at read ${k}`);
    }
  });

  test("a scan for a description that a stop ends keeps no answer, and tests the deadline as it goes", async () => {
    const { record, hasDesc, INT } = await import("../src/types/type.ts");
    const { withCheckBudget, CheckStop } = await import("../src/types/budget.ts");
    // 20,000 fields, the one description on the last: a stop in the scan must not leave "no description".
    const fields = Array.from({ length: 20000 }, (_, i) => [`k${i}`, { type: INT, optional: false }] as [string, { type: Type; optional: boolean; desc?: string }]);
    fields[fields.length - 1][1].desc = "the last";
    const t = record(fields);
    let reads = 0;
    const signal = {
      get aborted() {
        return ++reads >= 3;
      },
    } as unknown as AbortSignal;
    assert.throws(() => withCheckBudget(null, signal, () => hasDesc(t)), CheckStop);
    // The scan read the signal more than once: it tests the deadline inside its loop.
    assert.equal(reads, 3);
    assert.equal(hasDesc(t), true);
  });
});

// The shortcuts of the third corpus of check cost against the plain rules, on random cases: the walk of the keys of
// two records in Disjoint (merged in order, stopping at a key that settles it, kept for wide pairs); the fit of a map
// literal (spreads of exact records only for their keys, spreads of `any` reported at their first key); and a
// Merge with `any` written into the literal's own fields.
describe("the shortcuts of Disjoint, the fit of a map literal and Merge with any, against the plain rules (random)", async () => {
  const T = await import("../src/types/type.ts");
  const { compareText } = await import("../src/value/value.ts");
  const { RisorError } = await import("../src/host/api.ts");
  type Rec = import("../src/types/type.ts").Rec;
  type Field = import("../src/types/type.ts").Field;
  const rng = (seed: number) => {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6d2b79f5) >>> 0;
      let t = a;
      t = Math.imul(t ^ (t >>> 15), t | 1);
      t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  };

  test("Disjoint of records: any order of the required keys gives the same answer", () => {
    // The plain rule (f05 4.5): disjoint when some key required in either has disjoint types on the two sides.
    const plain = (a: Type, b: Type): boolean => {
      if (T.isNever(a) || T.isNever(b)) return true;
      if (T.isAny(a) || T.isAny(b)) return false;
      if ((a.null && b.null) || (a.bool && b.bool) || (a.num && b.num) || (a.list && b.list)) return false;
      if (a.str && b.str) {
        if (a.str === "string" || b.str === "string") return false;
        for (const x of a.str) if ((b.str as ReadonlySet<string>).has(x)) return false;
      }
      if (a.map && b.map) {
        for (const x of T.variantsOf(a)) for (const y of T.variantsOf(b)) if (!plainRecs(x, y)) return false;
      }
      return true;
    };
    const plainRecs = (r: Rec, s: Rec): boolean => {
      const keys = new Set<string>();
      for (const [k, f] of s.fields) if (!f.optional) keys.add(k);
      for (const [k, f] of r.fields) if (!f.optional) keys.add(k);
      for (const k of keys) if (plain(r.fields.get(k)?.type ?? r.rest, s.fields.get(k)?.type ?? s.rest)) return true;
      return false;
    };
    const r = rng(752);
    const pool = ["a", "b", "k0", "k1", "k10", "k2", "é", "Z", "a b", ...Array.from({ length: 60 }, (_, i) => `w${i}`)];
    const leaf = (): Type => [T.INT, T.STRING, T.NULL, T.BOOL, T.lit("x"), T.lit("y", "z"), T.join(T.INT, T.NULL), T.ANY][Math.floor(r() * 8)];
    const rec = (depth: number): Type => {
      const wide = r() < 0.25;
      const n = wide ? 30 + Math.floor(r() * 40) : Math.floor(r() * 5);
      const fields = new Map<string, Field>();
      for (let i = 0; i < n; i++) {
        const k = wide ? pool[Math.floor(r() * pool.length)] : pool[Math.floor(r() * 9)];
        fields.set(k, { type: depth < 2 && r() < 0.15 ? rec(depth + 1) : leaf(), optional: r() < 0.3 });
      }
      const rest = r() < 0.6 ? T.NEVER : leaf();
      return T.record([...fields], rest);
    };
    const made = Array.from({ length: 60 }, () => rec(0));
    for (let i = 0; i < 3000; i++) {
      // Pairs of the same types again and again, as `a is T` repeated, and fresh ones.
      const a = r() < 0.5 ? made[Math.floor(r() * made.length)] : rec(0);
      const b = r() < 0.5 ? made[Math.floor(r() * made.length)] : rec(0);
      const want = plain(a, b);
      assert.equal(T.disjoint(a, b), want, `${T.printType(a)} / ${T.printType(b)}`);
      assert.equal(T.disjoint(a, b), want, "again");
      assert.equal(T.disjoint(b, a), want, "the other way");
    }
  });

  test("a map literal: its type by the plain Merge, and its fit to a record by the plain rule", () => {
    const env = createEnv({ varRecord: "{y: any, m: {a: int, b?: string}, n: {c: string}, o: {a: int, ...}, z: {}}" });
    const ty = (text: string) => {
      const p = parseType(text);
      assert.ok(p.ok, text);
      return fromNode(p.node, { opaque: new Set() }) as import("../src/types/type.ts").Alts;
    };
    const vars: Record<string, import("../src/types/type.ts").Alts | typeof T.ANY> = { y: T.ANY, m: ty("{a: int, b?: string}"), n: ty("{c: string}"), o: ty("{a: int, ...}"), z: ty("{}") };
    type Entry = { spread: string } | { key: string; value: string; type: Type };
    const entries: Entry[] = [
      { spread: "y" }, { spread: "m" }, { spread: "n" }, { spread: "o" }, { spread: "z" },
      { key: "a", value: "1", type: T.INT }, { key: "a", value: '"x"', type: T.lit("x") }, { key: "b", value: '"s"', type: T.lit("s") },
      { key: "c", value: '"t"', type: T.lit("t") }, { key: "q", value: "2", type: T.INT },
    ];
    const wants = ["{a: int, b?: string}", "{a: int, z?: int}", "{a: int, ...}", "map<int>", "{c: string, a?: int}", "{}", "{a?: any}", "map<any>"];
    const r = rng(766);
    for (let round = 0; round < 1500; round++) {
      // A key is written once in a literal (a static rule); spreads repeat.
      const es = Array.from({ length: 1 + Math.floor(r() * 9) }, () => entries[Math.floor(r() * entries.length)])
        .filter((e, i, all) => "spread" in e || all.findIndex((x) => !("spread" in x) && x.key === e.key) === i);
      const wantText = wants[Math.floor(r() * wants.length)];
      const R = ty(wantText).map!;
      const strict = r() < 0.6;
      const head = strict ? `const v: ${wantText} = ` : "";
      // The column of each entry, and of the literal (1-based; the text is ASCII).
      let src = head + "{";
      const lit = head.length + 1;
      const at: number[] = [];
      es.forEach((e, i) => {
        if (i > 0) src += ", ";
        at.push(src.length + 1);
        src += "spread" in e ? `...${e.spread}` : `${e.key}: ${e.value}`;
      });
      src += "}" + (strict ? "; v" : "");

      // The literal's type by the plain fold: each Merge makes a new record (4.3).
      let acc: Rec = { fields: new Map(), rest: T.NEVER };
      for (const e of es) {
        if ("spread" in e) {
          const v = vars[e.spread];
          acc = T.isAny(v) ? T.merge(acc, T.ANY) : T.merge(acc, (v as import("../src/types/type.ts").Alts).map!);
        } else {
          const fields = new Map(acc.fields);
          fields.set(e.key, { type: e.type, optional: false });
          acc = { fields, rest: acc.rest };
        }
      }
      const litType: Type = { map: acc };
      const litSrc = src.slice(lit - 1, src.lastIndexOf("}") + 1);
      assert.equal(String(env.check(parse(litSrc)).type), T.printType(litType), litSrc);

      // The fit by the plain rule (15.1): for each key in order, then the other keys, the entries from the last
      // that surely gives it on, every spread among the givers.
      const expected: string[] = [];
      const fit = T.fits(litType, { map: R });
      const runs = strict ? fit !== 1 : fit === 0;
      if (runs) {
        const shown = T.printCut({ map: R });
        const gives = (e: Entry, k: string | null): { sure: boolean; type: Type } | null => {
          if (!("spread" in e)) return k !== null && e.key === k ? { sure: true, type: e.type } : null;
          const v = vars[e.spread];
          if (T.isAny(v)) return { sure: false, type: T.ANY };
          const fl = k === null ? undefined : v.map!.fields.get(k);
          if (fl !== undefined) return { sure: !fl.optional, type: fl.type };
          return T.isNever(v.map!.rest) ? null : { sure: false, type: v.map!.rest };
        };
        const keys = new Set<string>(R.fields.keys());
        for (const e of es) {
          if (!("spread" in e)) keys.add(e.key);
          else {
            const v = vars[e.spread];
            if (!T.isAny(v)) for (const k of v.map!.fields.keys()) keys.add(k);
          }
        }
        const missing = [...R.fields].filter(([k, f]) => !f.optional && !es.some((e) => gives(e, k)?.sure === true)).map(([k]) => k).sort(compareText);
        if (missing.length > 0) expected.push(`${lit} required field "${missing[0]}" has no entry`);
        const reported = new Set<number>();
        for (const k of [...[...keys].sort(compareText), null]) {
          const givers = es.map((e, i) => i).filter((i) => "spread" in es[i] || (es[i] as { key: string }).key === k);
          const gs = givers.map((i) => gives(es[i], k));
          let first = 0;
          for (let j = gs.length - 1; j >= 0; j--) if (gs[j]?.sure === true) { first = j; break; }
          const fl = k === null ? undefined : R.fields.get(k);
          const rt = fl !== undefined ? fl.type : R.rest;
          const extra = k !== null && fl === undefined && T.isNever(R.rest);
          for (let j = first; j < givers.length; j++) {
            const g = gs[j];
            const i = givers[j];
            const e = es[i];
            if (g === null) continue;
            if (!("spread" in e)) {
              if (extra) expected.push(`${at[i]} ${shown} does not allow key "${e.key}"`);
              else if (!T.isAny(rt) && T.fits(e.type, rt) === 0) expected.push(`${at[i] + e.key.length + 2} expected ${T.printCut(rt)}, found ${T.printCut(e.type)}`);
              continue;
            }
            if (reported.has(i)) continue;
            const f = T.fits(g.type, rt);
            if (f === 0 || (f === 2 && strict)) {
              reported.add(i);
              expected.push(extra ? `${at[i] + 3} ${shown} does not allow key "${k}"` : `${at[i] + 3} expected ${T.printCut(rt)}, found ${T.printCut(g.type)}`);
            }
          }
        }
      }
      let got: string[] = [];
      try {
        env.check(parse(src), strict ? undefined : wantText);
      } catch (e) {
        if (!(e instanceof RisorError)) throw e;
        got = e.diagnostics.map((d) => `${d.span!.start.column} ${d.message}`);
      }
      const norm = (xs: string[]) => [...new Set(xs)].sort();
      assert.deepEqual(norm(got), norm(expected), `${src} (${strict ? "annotation" : "expected"})`);
    }
  });
});
