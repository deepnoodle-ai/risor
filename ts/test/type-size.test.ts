// The size of a type counts its text (05-types.md 20.7, R422): a string of a
// literal set, a record's key, an opaque type's name and the name of a
// reference to a recursive type each add 1 plus their size as a string
// (02-evaluation.md 4: weight / 64, rounded down). The suite pins strings and
// keys (suite/core-check/type-size-text.json); these tests pin the names, which
// a case file cannot give at that length, and the places that test a size.

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { createEnv, parse, RisorError } from "../src/host/api.ts";
import { lit, newRef, opaque, record, refType, typeSize, INT, TypeAcc } from "../src/types/type.ts";

/** A record type of n fields, each of type t, as type text. */
const rec = (n: number, t: string) => "{" + Array.from({ length: n }, (_, i) => `a${i}: ${t}`).join(", ") + "}";

function codes(f: () => unknown): string[] {
  try {
    f();
  } catch (e) {
    assert.ok(e instanceof RisorError, String(e));
    return e.diagnostics.map((d) => `${d.phase} ${d.code}: ${d.message}`);
  }
  return [];
}

describe("text counts in the size of a type (05 20.7)", () => {
  test("an opaque name of weight 64 or more adds its size", () => {
    assert.equal(typeSize(opaque("O".repeat(63))), 1);
    assert.equal(typeSize(opaque("O".repeat(64))), 2);
    assert.equal(typeSize(opaque("O".repeat(6400))), 101);
    // A type variable of a printed signature is an opaque name after U+FFFF, and counts 1.
    assert.equal(typeSize(opaque("￿" + "T".repeat(640))), 1);
  });

  test("a reference's name of weight 64 or more adds its size", () => {
    assert.equal(typeSize(refType(newRef("T".repeat(63)))), 1);
    assert.equal(typeSize(refType(newRef("T".repeat(64)))), 2);
    assert.equal(typeSize(refType(newRef("T".repeat(6400)))), 101);
  });

  test("a key and a string of a literal set, and the accumulating Join", () => {
    assert.equal(typeSize(record([["k".repeat(128), { type: INT, optional: false }]])), 1 + 2 + 1);
    assert.equal(typeSize(lit("a", "b".repeat(64), "😀".repeat(32))), 3 + 1 + 1);
    const acc = new TypeAcc();
    acc.add(lit("x".repeat(640)));
    acc.add(lit("x".repeat(640), "y"));
    assert.equal(acc.size(), 2 + 10);
    assert.equal(typeSize(acc.type()), 2 + 10);
  });

  test("bad-type in a declaration: a record of opaque names of weight 6,400", () => {
    const O = "O" + "x".repeat(6399);
    // 1 + 990 × 101 = 99,991 is within the limit; 1 + 1,000 × 101 = 101,001 is not.
    const env = createEnv({ opaque: { [O]: { test: () => false } }, vars: { x: rec(990, O) } });
    assert.equal(env.check(parse("x.a0")).type.toString(), O);
    assert.deepEqual(codes(() => createEnv({ opaque: { [O]: { test: () => false } }, vars: { x: rec(1000, O) } })), [
      "declare bad-type: the type of x: a type larger than 100,000",
    ]);
  });

  test("bad-type in a declaration: a record of references whose name weighs 6,400", () => {
    const T = "T" + "x".repeat(6399);
    const named = [{ name: T, type: `{kids: ${T}[]}` }];
    const env = createEnv({ namedTypes: named, vars: { x: rec(990, T) } });
    assert.equal(env.check(parse("x.a0")).type.toString(), T);
    assert.deepEqual(codes(() => createEnv({ namedTypes: named, vars: { x: rec(1000, T) } })), [
      "declare bad-type: the type of x: a type larger than 100,000",
    ]);
  });

  test("bad-type for an expected result given as text, as for one given as a Type", () => {
    // A literal of weight 99,999 has size 100,000; one more unit of weight passes the limit.
    const at = (w: number) => `"${"a".repeat(w * 64)}"`;
    const env = createEnv();
    assert.match(codes(() => env.check(parse("1"), at(99_999)))[0], /^check result-mismatch: /);
    assert.deepEqual(codes(() => env.check(parse("1"), at(100_000))), ["declare bad-type: the expected result: a type larger than 100,000"]);
  });

  test("check-limit in a program: a map literal of 1,000 values of a long opaque name", () => {
    const O = "O" + "x".repeat(6399);
    const env = createEnv({ opaque: { [O]: { test: () => false } }, vars: { x: O } });
    const map = (n: number) => "{" + Array.from({ length: n }, (_, i) => `a${i}: x`).join(", ") + "}";
    assert.equal(env.check(parse(`${map(990)}.a0`)).type.toString(), O);
    assert.deepEqual(codes(() => env.check(parse(`${map(1000)}.a0`))), ["check check-limit: the type here has more than 100000 parts"]);
  });
});

describe("a read by a computed key Joins the fields in key order, then the rest (05 20.7)", () => {
  // sK is a record of size 2^(K+2) - 1: s14 has 65,535 parts, and the Join of s14 with a record of other keys
  // has more than 100,000. `any` in the fold makes the rest of it `any`.
  const chainOf = (name: string, l: string, r: string) =>
    `const ${name}0 = {${l}: 1, ${r}: 1}; ` + Array.from({ length: 14 }, (_, i) => `const ${name}${i + 1} = {${l}: ${name}${i}, ${r}: ${name}${i}};`).join(" ") + " ";
  // The check deadline is off: these types reach the limit of the size on purpose, and a slow machine must not stop their check.
  const env = createEnv({ varRecord: "{x: any, s: string, m: map<any>}", limits: { checkDeadlineMs: null } });
  const limit = "check check-limit: the type here has more than 100000 parts";

  test("a field of type any written first, whose key comes last, does not hide the Join past the limit", () => {
    // Keys a, b, z: {x: int, y: int}, then map<s14>, past the limit; any never joins. In the order written,
    // z first, the fold would be any at once.
    const got = codes(() => env.check(parse(chainOf("s", "l", "r") + "const r = {z: x, a: {x: 1, y: 2}, b: {[s]: s14}}; r[s]")));
    assert.equal(got[0], limit);
    assert.match(got[1], /^check maybe-absent: the key may be absent from \{a: \{x: int, y: int\}, b: map<\{l: /);
    assert.equal(got.length, 2);
  });

  test("keys in code point order: a field of type any whose key comes first makes the read any", () => {
    // "A" is before "a": any first, and every Join after it is any.
    const got = codes(() => env.check(parse(chainOf("s", "l", "r") + "const r = {A: x, a: {x: 1, y: 2}, b: {[s]: s14}}; r[s]")));
    assert.equal(got.length, 1);
    assert.match(got[0], /^check maybe-absent: the key may be absent from \{A: any, a: \{x: int, y: int\}, b: /);
  });

  test("the rest last: a rest of any does not hide the Join of the fields past the limit", () => {
    // {a: {x: int, y: int}, b: map<s14>, ...any}: a, then b, past the limit. With the rest first the fold would
    // be any at once. The record itself is within the limit.
    const src = chainOf("s", "l", "r") + "const r = {...m, a: {x: 1, y: 2}, b: {[s]: s14}}; ";
    assert.deepEqual(codes(() => env.check(parse(src + "len(r)"))), []);
    assert.deepEqual(codes(() => env.check(parse(src + "r[s]"))), [limit]);
    assert.deepEqual(codes(() => env.check(parse(src + "r?.[s]"))), [limit]);
    // Without the field a, the Join of the fields is within the limit, and the rest makes it any.
    assert.equal(env.check(parse(src.replace("a: {x: 1, y: 2}, ", "") + "r[s]")).type.toString(), "any");
  });
});

// 05 20.9, f05 2.6 items 3 to 6: a tagged union has at most 256 variants, tested where the depth and the size are,
// after the depth and before the size, in each form a host gives a type. The suite pins program types, declared
// variables and named types (suite/unions/unions-variants.json); these tests pin the forms of the binding.
describe("a union has at most 256 variants in each form a type is given (05 20.9)", async () => {
  const { exactRecordType, literalType, taggedUnionType, typeInt } = await import("../src/host/type.ts");
  const { typeFromSchema } = await import("../src/host/api.ts");
  const text = (n: number) => Array.from({ length: n }, (_, i) => `{k: "a${i}", v: int}`).join(" | ");
  const message = "a union of more than 256 variants";

  test("an expected result, as text, as a Type and as a schema", () => {
    const env = createEnv();
    assert.match(codes(() => env.check(parse("1"), text(256)))[0], /^check result-mismatch: /);
    assert.deepEqual(codes(() => env.check(parse("1"), text(257))), [`declare bad-type: the expected result: ${message}`]);
    const recs = (n: number) => Array.from({ length: n }, (_, i) => exactRecordType({ key: "k", type: literalType(`a${i}`), optional: false }, { key: "v", type: typeInt, optional: false }));
    assert.equal(taggedUnionType(...recs(256)).err(), undefined);
    const over = taggedUnionType(...recs(257));
    assert.equal(over.kind(), "invalid");
    assert.equal(over.err()?.diagnostics[0].message, message);
    assert.deepEqual(codes(() => env.check(parse("1"), { type: over })), [`declare bad-type: ${message}`]);
    const schema = (n: number) => ({
      oneOf: Array.from({ length: n }, (_, i) => ({ type: "object", properties: { k: { const: `a${i}` }, v: { type: "integer" } }, required: ["k", "v"], additionalProperties: false })),
    });
    assert.match(codes(() => env.check(parse("1"), { schema: schema(256) }))[0], /^check result-mismatch: /);
    assert.deepEqual(codes(() => env.check(parse("1"), { schema: schema(257) })), [`declare bad-type: the expected result: ${message}`]);
    assert.equal(typeFromSchema(schema(256)).err(), undefined);
    assert.deepEqual(codes(() => typeFromSchema(schema(257))), [`declare bad-type: ${message}`]);
  });

  test("a declared variable and env.parseType; the count of variants before the size", () => {
    assert.deepEqual(codes(() => createEnv({ vars: { x: text(257) } })), [`declare bad-type: the type of x: ${message}`]);
    const env = createEnv({ vars: { x: text(256) } });
    assert.equal(env.check(parse("x.v")).type.toString(), "int");
    assert.deepEqual(codes(() => env.parseType(text(257))), [`declare bad-type: the type: ${message}`]);
    // Over the count and the size: the count is reported (f05 2.6 item 4).
    const big = Array.from({ length: 300 }, (_, i) => `{k: "a${i}", v: {${Array.from({ length: 400 }, (_, j) => `f${j}: int`).join(", ")}}}`).join(" | ");
    assert.deepEqual(codes(() => env.parseType(big)), [`declare bad-type: the type: ${message}`]);
  });

  test("a Unite of two facts in || keeps its fact up to 256 variants, and gives none past them (f05 5.4 item 4)", () => {
    // Variants a{from} to a{from + n - 1}.
    const range = (from: number, n: number) => Array.from({ length: n }, (_, i) => `{k: "a${from + i}"}`).join(" | ");
    const typeOf = (types: Record<string, string>, src: string) => {
      const env = createEnv({ namedTypes: Object.entries(types).map(([name, type]) => ({ name, type })), varRecord: "{v: any, m: {p: any}, w: {k: string}}", limits: { checkDeadlineMs: null } });
      const r = env.check(parse(src));
      return { type: r.type.toString(), sites: r.sites.length };
    };
    const variants = (t: string) => t.split(" | ").filter((x) => x.startsWith("{k: ")).length;
    // 256 variants: the fact holds, and the branch has the union.
    const at = typeOf({ TA: range(0, 200), TB: range(200, 56) }, "v is TA || v is TB ? v : null");
    assert.equal(variants(at.type), 256);
    // 257: no fact about the path, and nothing reported. v keeps its type.
    assert.deepEqual(typeOf({ TA: range(0, 200), TB: range(200, 57) }, "v is TA || v is TB ? v : null"), { type: "any", sites: 0 });
    // The variants are counted once each: 200 and 200 that share 144 are 256.
    assert.equal(variants(typeOf({ TA: range(0, 200), TB: range(56, 200) }, "v is TA || v is TB ? v : null").type), 256);
    assert.equal(typeOf({ TA: range(0, 200), TB: range(57, 200) }, "v is TA || v is TB ? v : null").type, "any");
    // A chain: the third Unite passes the limit, and the fact of the whole test is gone.
    const three = { TA: range(0, 200), TB: range(200, 56), TC: range(256, 1) };
    assert.equal(variants(typeOf(three, "v is TA || v is TB ? v : null").type), 256);
    assert.equal(typeOf(three, "v is TA || v is TB || v is TC ? v : null").type, "any");
    // A path, and a typed path that keeps the type it had.
    assert.equal(typeOf({ TA: range(0, 200), TB: range(200, 57) }, "m.p is TA || m.p is TB ? m.p : null").type, "any");
    assert.equal(variants(typeOf({ TA: range(0, 200), TB: range(200, 56) }, "w is TA || w is TB ? w : null").type), 256);
    assert.equal(typeOf({ TA: range(0, 200), TB: range(200, 57) }, "w is TA || w is TB ? w : null").type, "{k: string} | null");
  });
});
