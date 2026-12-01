// Unit tests of package F5 for the laws the data cases do not state one by
// one: Join never makes a union, Unite, printing that reads back, and size.

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { createEnv, envDeclaredType } from "../src/host/api.ts";
import { join, lit, printType, record, typeEqual, typeSize, unite } from "../src/types/type.ts";
import type { Type } from "../src/types/type.ts";

const env = createEnv({ namedTypes: [{ name: "Shape", type: '{kind: "circle", r: float} | {kind: "rect", h: float, w: float}' }] });
const T = (text: string) => envDeclaredType(env, text);

describe("tagged unions (f05 2, 4)", () => {
  test("a record in two unions of different tags prints in the order of each union's tag", () => {
    // Before: the least string was kept by record, so the second union used the first union's tag.
    const rec = (a: string, b: string): Type => record([["a", { type: lit(a), optional: false }], ["b", { type: lit(b), optional: false }]]);
    const shared = rec("z", "a");
    assert.equal(printType(unite(shared, rec("a", "z"))), '{a: "a", b: "z"} | {a: "z", b: "a"}');
    assert.equal(printType(unite(shared, rec("z", "m"))), '{a: "z", b: "a"} | {a: "z", b: "m"}');
  });

  test("printing follows the least string of each tag set, and reads back", () => {
    const u = T('{a: "y", b: "p"} | {a: "x", b: "q"} | null');
    assert.equal(printType(u), '{a: "x", b: "q"} | {a: "y", b: "p"} | null');
    assert.ok(typeEqual(T(printType(u)), u));
    assert.equal(printType(T("Shape[]")), '({kind: "circle", r: float} | {h: float, kind: "rect", w: float})[]');
  });

  test("Join keeps a union only beside the same union; otherwise the record Join of the flats", () => {
    assert.ok(typeEqual(join(T("Shape"), T("Shape")), T("Shape")));
    assert.equal(printType(join(T("Shape"), T('{kind: "circle", r: int}'))), '{h?: float, kind: "circle" | "rect", r?: float, w?: float}');
    const j = join(T('{kind: "a", x: int}'), T('{kind: "b"}'));
    assert.equal(printType(j), '{kind: "a" | "b", x?: int}');
  });

  test("Unite makes a union where Join would not, and is Join without a tag", () => {
    assert.equal(printType(unite(T('{kind: "a", x: int}'), T('{kind: "b"}'))), '{kind: "a", x: int} | {kind: "b"}');
    assert.equal(printType(unite(T("{a: int}"), T("{b: int}"))), printType(join(T("{a: int}"), T("{b: int}"))));
    assert.ok(typeEqual(unite(T("Shape"), T('{kind: "circle", r: float}')), T("Shape")));
  });

  test("a union's size is the sum of its variants' sizes", () => {
    assert.equal(typeSize(T('{kind: "a", v: int} | {kind: "b", v: int}')), 2 * (1 + 2));
  });

  test("Shape | Shape forms no union, and Shape[] | Shape[] is a list", () => {
    assert.throws(() => T("Shape | Shape"));
    assert.equal(printType(T("Shape[] | Shape[]")), printType(T("Shape[]")));
  });
});

// The fast paths of tagged unions (a union kept by the bits of the variants left, the index of tag strings,
// the key of a union by its set of variants, sizes kept as sums) against the plain rules, on random unions.
describe("the fast paths of tagged unions against the plain rules (random)", async () => {
  const T = await import("../src/types/type.ts");
  type Rec = import("../src/types/type.ts").Rec;
  type Alts = import("../src/types/type.ts").Alts;

  /** mulberry32: the same cases on every run. */
  function rng(seed: number): () => number {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6d2b79f5) >>> 0;
      let t = a;
      t = Math.imul(t ^ (t >>> 15), t | 1);
      t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  /** The size of 05 20.7, from the structure, with no kept value. */
  function scratch(t: Type): number {
    if (T.isAny(t)) return 1;
    const w = (s: string) => Math.floor(s.length / 64);
    let n = 0;
    if (t.null) n++;
    if (t.bool) n++;
    if (t.num) n++;
    if (t.str) n += t.str === "string" ? 1 : [...t.str].reduce((a, s) => a + 1 + w(s), 0);
    if (t.opaque) for (const x of t.opaque) n += 1 + w(x);
    if (t.list) n += 1 + scratch(t.list);
    const rec = (r: Rec): number => {
      let m = 1 + (T.isNever(r.rest) ? 0 : scratch(r.rest));
      for (const [k, f] of r.fields) m += w(k) + scratch(f.type);
      return m;
    };
    if (t.union) for (const v of t.union.variants) n += rec(v);
    else if (t.map) n += rec(t.map);
    return n === 0 ? 1 : n;
  }

  const long = "x".repeat(70);
  function variant(r: () => number, i: number): Alts {
    const fields: [string, import("../src/types/type.ts").Field][] = [];
    const tags = r() < 0.2 ? [`t${i}`, `t${i}b`] : [r() < 0.1 ? `t${i}${long}` : `t${i}`];
    fields.push(["k", { type: T.lit(...tags), optional: false }]);
    fields.push(["v", { type: T.INT, optional: false }]);
    if (r() < 0.5) fields.push([`own${i}`, { type: r() < 0.5 ? T.STRING : T.lit(`s${i}`), optional: r() < 0.3 }]);
    // Now and then a shape the fast paths leave to the plain rule: a key before the tag, a key in some.
    if (r() < 0.08) fields.push(["a", { type: T.INT, optional: false }]);
    if (r() < 0.08) fields.push(["some", { type: T.INT, optional: false }]);
    return T.record(fields);
  }

  /** A field that carries a fill (f01 4.4): required, its type Join(base, fill). */
  const filled = (base: Type, fill: Type): import("../src/types/type.ts").Field => ({ type: T.join(base, fill), optional: false, base, fill });

  /**
   * The fills of a type at any depth, each with its place, its base and its fill: what typeEqual and the printed
   * text do not show, and what a later Join reads (f01 4.4 item 3).
   */
  function fillsOf(t: Type, at = ""): string[] {
    if (T.isAny(t)) return [];
    const out: string[] = [];
    if (t.list !== undefined) out.push(...fillsOf(t.list, at + "[]"));
    const rec = (r: Rec, where: string) => {
      out.push(...fillsOf(r.rest, where + "..."));
      for (const [k, f] of r.fields) {
        if (f.fill !== undefined) out.push(`${where}.${k}: base ${T.printType(f.base!)}, fill ${T.printType(f.fill)}`);
        out.push(...fillsOf(f.type, `${where}.${k}`));
      }
    };
    if (t.union !== undefined) t.union.variants.forEach((v, i) => rec(v, `${at}|${i}`));
    else if (t.map !== undefined) rec(t.map, at);
    return out;
  }

  /**
   * A variant whose keys other than the tag have several types across a union (a mixed key of a Simple, src/types/
   * type.ts): v of four shapes, optional now and then; w in some; a record, a list, a literal and a union of
   * records among the types; and records whose field carries a fill, beside the same record with none and an
   * empty record, where a Join of the fill and a Join of the field alone differ in the field's flag.
   */
  function mixedVariant(r: () => number, i: number): Alts {
    const fields: [string, import("../src/types/type.ts").Field][] = [];
    const tags = r() < 0.2 ? [`t${i}`, `t${i}b`] : [r() < 0.1 ? `t${i}${long}` : `t${i}`];
    fields.push(["k", { type: T.lit(...tags), optional: false }]);
    const shapes: (() => Type)[] = [
      () => T.INT,
      () => T.STRING,
      () => T.record([["w", { type: T.INT, optional: false }]]),
      () => T.listOf(T.INT),
      () => T.lit(`s${i % 3}`),
      () => T.record([["w", { type: T.STRING, optional: false }], ["q", { type: T.INT, optional: true }]]),
      () => T.unite(variant(r, 50 + (i % 2)), variant(r, 52)),
      () => T.join(T.INT, T.NULL),
      () => T.record([["w", filled(T.INT, T.NULL)]]),
      () => T.record([["w", { type: T.join(T.INT, T.NULL), optional: false }]]),
      () => T.record([]),
    ];
    const pick = () => shapes[Math.floor(r() * shapes.length)]();
    fields.push(["v", { type: r() < 0.5 ? shapes[i % 4]() : pick(), optional: r() < 0.15 }]);
    if (r() < 0.5) fields.push(["w", r() < 0.03 ? filled(T.INT, T.NULL) : { type: r() < 0.6 ? T.INT : pick(), optional: r() < 0.3 }]);
    if (r() < 0.5) fields.push([`own${i}`, { type: r() < 0.5 ? T.STRING : T.lit(`s${i}`), optional: r() < 0.3 }]);
    if (r() < 0.05) fields.push(["a", { type: T.INT, optional: false }]);
    return T.record(fields);
  }

  test("a type cut for a message is the cut of its whole text", async () => {
    // printCut writes only the text before the cut (05 20.7); it must give cutText(printType(t)) (03 3.8.3 item 1).
    const { cutText } = await import("../src/value/value.ts");
    const r = rng(3838);
    const keys = ["a", "b2", "_x", "not a word", "😀", "k".repeat(70), "é", "1a", ""];
    const strs = ["", "x", "😀😀", "q".repeat(63), "w".repeat(64), "\"quoted\"", "line\nbreak", "€".repeat(40)];
    const pick = <X,>(xs: readonly X[]) => xs[Math.floor(r() * xs.length)];
    const gen = (depth: number): Type => {
      const k = Math.floor(r() * (depth > 3 ? 4 : 8));
      switch (k) {
        case 0: return T.INT;
        case 1: return T.lit(...Array.from({ length: 1 + Math.floor(r() * 3) }, () => pick(strs)));
        case 2: return T.STRING;
        case 3: return T.NULL;
        case 4: return T.listOf(gen(depth + 1));
        case 5: return T.join(gen(depth + 1), gen(depth + 1));
        case 6: {
          const fields = new Map<string, import("../src/types/type.ts").Field>();
          for (let i = Math.floor(r() * 4); i > 0; i--) fields.set(pick(keys), { type: gen(depth + 1), optional: r() < 0.3 });
          return T.record([...fields], r() < 0.2 ? gen(depth + 1) : T.NEVER);
        }
        default: {
          // Variants in any order: the printed order is by the least tag string (f05 3.9).
          let u: Type = variant(r, Math.floor(r() * 12));
          for (let i = 1 + Math.floor(r() * 3); i > 0; i--) u = T.unite(u, variant(r, Math.floor(r() * 12)));
          return u;
        }
      }
    };
    for (let i = 0; i < 3000; i++) {
      const t = gen(0);
      assert.equal(T.printCut(t), cutText(T.printType(t)), T.printType(t).slice(0, 120));
    }
  });

  test("a literal set less some strings, again and again, against a new set", () => {
    // without() keeps a large set less a few strings as the set and the strings gone, shared down a chain of
    // tests (src/types/type.ts LitMinus). Against a new set of the strings left: the text, the order, the
    // members, the size of 05 20.7 and a Join.
    const r = rng(7670);
    const names = Array.from({ length: 400 }, (_, i) => (r() < 0.1 ? `s${i}${long}` : `s${i}`));
    for (let round = 0; round < 40; round++) {
      const base = names.slice(0, 64 + Math.floor(r() * 300)).sort(() => r() - 0.5);
      let x: Type = T.lit(...base);
      let plain = [...base];
      const kept: [Type, string[]][] = [];
      for (let step = 0; step < 60 && plain.length > 0; step++) {
        // Now and then from a set kept before: one that is not the newest of its line.
        if (kept.length > 0 && r() < 0.2) [x, plain] = kept[Math.floor(r() * kept.length)];
        const out = Array.from({ length: 1 + Math.floor(r() * 6) }, () => (r() < 0.8 ? plain[Math.floor(r() * plain.length)] : names[Math.floor(r() * names.length)]));
        const y = T.without(x, T.lit(...out), r() < 0.5);
        const gone = new Set(out);
        const left = plain.filter((v) => !gone.has(v));
        const want: Type = left.length === 0 ? T.NEVER : T.lit(...left);
        assert.equal(T.printType(y), T.printType(want), "the text");
        assert.ok(T.typeEqual(y, want), "by structure");
        assert.equal(T.typeSize(y), Math.min(scratch(want), 100_001), "the size");
        if (left.length > 0) {
          const ys = (y as Alts).str as ReadonlySet<string>;
          assert.deepEqual([...ys], left, "the order");
          assert.equal(ys.size, left.length, "the count");
          for (let i = 0; i < 20; i++) {
            const q = names[Math.floor(r() * names.length)];
            assert.equal(ys.has(q), left.includes(q), `has ${q}`);
          }
          const extra = T.lit("zz", left[0], out[0]);
          assert.equal(T.printType(T.join(y, extra)), T.printType(T.join(want, extra)), "a Join");
          assert.equal(T.printCut(y), T.printCut(want), "the cut text");
        }
        kept.push([y, left]);
        x = y;
        plain = left;
      }
    }
  });

  for (const [what, gen, seed] of [["", variant, 766], [", over variants of several shapes", mixedVariant, 767]] as const) test(`narrowing, the test of a tag, Fits, the key of a union and the size${what}`, () => {
    const r = rng(seed);
    const keys = new T.PrintKeys();
    const byKey = new Map<number, string>();
    const keyOf = (t: Type) => {
      const k = keys.of(t);
      const p = T.printType(t);
      const was = byKey.get(k);
      if (was !== undefined) assert.equal(p, was, "one key, one text");
      byKey.set(k, p);
      return k;
    };
    const textKey = new Map<string, number>();
    const sameKey = (t: Type) => {
      const k = keyOf(t);
      const p = T.printType(t);
      const was = textKey.get(p);
      if (was !== undefined) assert.equal(k, was, `one text, one key: ${p.slice(0, 80)}`);
      textKey.set(p, k);
    };
    const checkSize = (t: Type, what: string) => assert.equal(T.typeSize(t), Math.min(scratch(t), 100_001), what);
    for (let round = 0; round < 120; round++) {
      const n = 3 + Math.floor(r() * 30);
      const vs = Array.from({ length: n }, (_, i) => gen(r, i));
      // A union grown one variant at a time (uniteGrow), as || of tests makes it.
      let u: Type = vs[0];
      for (let i = 1; i < n; i++) {
        u = T.unite(u, vs[i]);
        sameKey(u);
        checkSize(u, "a grown union");
      }
      if (T.isAny(u) || u.union === undefined) continue;
      // Narrowing by tests of the tag, one after another, each removing some variants.
      let x: Type = u;
      for (let step = 0; step < 6 && !T.isAny(x) && x.union !== undefined; step++) {
        const xu = x as Alts;
        const pick = T.variantsOf(xu).filter(() => r() < 0.3);
        if (pick.length === 0) continue;
        const tm = T.variantsType(pick);
        const fast = T.without(xu, tm, r() < 0.5);
        // The plain rule (f05 4.5): the variants that do not surely fit a variant of T, by Fits on each pair.
        const left = T.variantsOf(xu).filter((v) => !T.variantsOf(tm).some((w) => T.fits({ map: v }, { map: w }) === 1));
        const plain: Type = left.length === 0 ? T.NEVER : left.length === T.variantsOf(xu).length ? xu : T.variantsType(left);
        assert.equal(T.printType(fast), T.printType(plain), "without");
        assert.ok(T.typeEqual(fast, plain), "without, by structure");
        if (!T.isAny(fast) && fast.map !== undefined && !T.isAny(plain) && plain.map !== undefined) {
          const ff = fast.map;
          assert.equal(T.printType({ map: ff }), T.printType({ map: plain.map }), "the flat");
          assert.equal(fast.union?.tag, plain.union?.tag, "the tag");
          // The flat's kept counts and sizes: its fields, its tag's literal set, the record.
          assert.equal(ff.fields.size, [...ff.fields].length, "the count of the flat's fields");
          assert.equal(ff.fields.size, plain.map.fields.size, "the flat's fields, against the plain flat");
          // Each field read by its key, against the plain flat's; a key the plain flat lacks gives none.
          for (const [k, pf] of plain.map.fields) {
            const gf = ff.fields.get(k);
            assert.ok(gf !== undefined && gf.optional === pf.optional && T.typeEqual(gf.type, pf.type), `the flat's field ${k}`);
            assert.deepEqual(fillsOf({ map: { fields: new Map([[k, gf]]), rest: T.NEVER } }), fillsOf({ map: { fields: new Map([[k, pf]]), rest: T.NEVER } }), `the fills of the flat's field ${k}`);
          }
          for (const k of ["v", "w", "a", "some", "own0", "own1", "zz"]) if (!plain.map.fields.has(k)) assert.equal(ff.fields.get(k), undefined, `no field ${k}`);
          checkSize({ map: ff }, "the flat");
          const tagType = ff.fields.get("k")?.type;
          if (tagType !== undefined) checkSize(tagType, "the type of the tag");
        }
        checkSize(fast, "a narrowed union");
        sameKey(fast);
        // The test of the tag: the variants that meet S, and those whose tag surely fits S.
        if (!T.isAny(fast) && fast.map !== undefined) {
          const strs = new Set(["t0", "t1", `t${Math.floor(r() * n)}`, `t${Math.floor(r() * n)}b`]);
          const s: Alts = { str: strs };
          const all = T.variantsOf(fast);
          const hitPlain = all.filter((v) => !T.disjoint(v.fields.get("k")?.type ?? v.rest, s));
          const allPlain = all.filter((v) => {
            const f = v.fields.get("k");
            return f !== undefined && !f.optional && T.surelyFits(f.type, s);
          });
          assert.deepEqual(T.hitVariants(fast, "k", strs), hitPlain, "hitVariants");
          assert.deepEqual(T.allVariants(fast, "k", strs), allPlain, "allVariants");
          // Fits of a union in a union, with the index of tag strings, against each variant alone.
          const fitPlain = (a: Alts, b: Alts): number => {
            let res = 1;
            for (const v of T.variantsOf(a)) {
              let best = 0;
              for (const w of T.variantsOf(b)) {
                const f = T.fits({ map: v }, { map: w });
                if (f === 1) {
                  best = 1;
                  break;
                }
                if (f === 2) best = 2;
              }
              if (best === 0) return 0;
              if (best === 2) res = 2;
            }
            return res;
          };
          assert.equal(T.fits(fast, u), fitPlain(fast as Alts, u as Alts), "Fits in the union it came from");
          assert.equal(T.fits(u, fast), fitPlain(u as Alts, fast as Alts), "Fits of the union it came from");
        }
        // Disjoint with a union of the tag's variants, against every pair of variants (f05 4.5): records with a tag
        // of one string, of several, of a string type, with the tag optional or missing, and unions.
        if (!T.isAny(fast) && fast.map !== undefined) {
          const others: Alts[] = [
            gen(r, Math.floor(r() * n)),
            gen(r, n + 3),
            T.record([["k", { type: T.lit(`t${Math.floor(r() * n)}`, `t${Math.floor(r() * n)}`), optional: false }], ["v", { type: T.INT, optional: false }]]),
            T.record([["k", { type: T.STRING, optional: false }], ["v", { type: r() < 0.5 ? T.INT : T.STRING, optional: false }]]),
            T.record([["k", { type: T.lit(`t${Math.floor(r() * n)}`), optional: true }]]),
            T.record([["v", { type: T.INT, optional: false }]]),
            u as Alts,
            T.unite(gen(r, Math.floor(r() * n)), gen(r, Math.floor(r() * n) + n)) as Alts,
          ];
          const disjointPlain = (a: Alts, b: Alts) => T.variantsOf(a).every((v) => T.variantsOf(b).every((w) => T.disjoint({ map: v }, { map: w })));
          for (const o of others) {
            if (T.isAny(o) || o.map === undefined) continue;
            assert.equal(T.disjoint(fast, o), disjointPlain(fast as Alts, o), `disjoint: ${T.printType(o).slice(0, 80)}`);
            assert.equal(T.disjoint(o, fast), disjointPlain(o, fast as Alts), `disjoint, the other way: ${T.printType(o).slice(0, 80)}`);
          }
        }
        // A Join with another record, then sizes again.
        const j = T.join(fast, T.record([["k", { type: T.lit("zz"), optional: false }], ["w", { type: T.lit(long), optional: true }]]));
        checkSize(j, "a Join");
        x = fast;
      }
    }
  });
});
