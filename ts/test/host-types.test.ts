// Package F1, host types: the description round trip and its errors (f01
// 5.3, 5.4), Pick, Meet and Close on hand-made types (3.6, 4.1), and a shared
// `$ref` target mapped once (3.10 item 5).

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { createEnv, descriptionText, Env, parse, RisorError, schemaOf, schemaText, typeFromSchema } from "../src/host/api.ts";
import { close, meet, pick } from "../src/types/schema.ts";
import { ANY, INT, NEVER, STRING, printType, record } from "../src/types/type.ts";
import type { Rec } from "../src/types/type.ts";
import { tryCheck } from "./helpers.ts";

const req = (type: import("../src/types/type.ts").Type) => ({ type, optional: false });
const opt = (type: import("../src/types/type.ts").Type) => ({ type, optional: true });

function declareCode(f: () => unknown): string {
  try {
    f();
  } catch (e) {
    assert.ok(e instanceof RisorError, String(e));
    return e.diagnostics[0].code;
  }
  assert.fail("expected a declare error");
}

describe("f01 5.3, 5.4: descriptions", () => {
  const e1 = createEnv({
    varRecord: "{n: int, t: Time | null}",
    varSchemas: { order: { schema: { type: "object", properties: { id: { type: "integer" }, note: { type: "string" } }, required: ["id"] } } },
    opaque: { Time: { test: () => false, methods: { format: { type: "(layout:string)=>string", call: () => "" } } } },
    functions: { rate: { type: "(code:string)=>float!", call: () => 0.1 }, "geo.distance": { type: "(a: T, b: T) => float where T: ordered", call: () => 0 } },
    reject: ["dynamic", "constant-condition"],
    limits: { steps: 500, allocation: null, depth: 10 },
  });
  test("the description and its text", () => {
    assert.equal(
      descriptionText(e1.describe()),
      '{"functions":{"geo.distance":"(a: T, b: T) => float where T: ordered","rate":"(code: string) => float !"},' +
        '"limits":{"allocation":null,"chain":256,"depth":10,"merges":32,"steps":500,"variants":256},"opaque":{"Time":{"format":"(layout: string) => string"}},' +
        '"reject":["constant-condition","dynamic"],"removed":[],"variables":{"n":"int","order":"{id: int, note?: string, ...}","t":"Time | null"},"version":"3.0"}',
    );
  });
  test("the round trip: the same description, and the same check", () => {
    const e2 = Env.fromDescription(JSON.parse(descriptionText(e1.describe())));
    assert.equal(descriptionText(e2.describe()), descriptionText(e1.describe()));
    for (const src of ["order.id + n", "order.note", "rate(order.note ?? \"x\")", "t?.format(\"iso\")", "geo.distance(1, 2)", "nope"]) {
      assert.deepEqual(JSON.stringify(tryCheck(e2, parse(src))), JSON.stringify(tryCheck(e1, parse(src))), src);
    }
  });
  test("an environment from a description has no implementation", () => {
    const e2 = Env.fromDescription(e1.describe());
    assert.equal(declareCode(() => e2.compile(parse("n"))), "no-implementation");
    const plain = Env.fromDescription(createEnv({ varRecord: "{n: int}" }).describe());
    assert.equal(plain.compile(parse("n + 1")).run({ n: 1 }), 2);
  });
  test("its declare errors are those of 03 3.3.4", () => {
    const base = createEnv({}).describe();
    assert.equal(declareCode(() => Env.fromDescription({ ...base, variables: { x: "number" } })), "bad-type");
    assert.equal(declareCode(() => Env.fromDescription({ ...base, variables: { if: "int" } })), "bad-name");
    assert.equal(declareCode(() => Env.fromDescription({ ...base, functions: { f: "(x) => int" } })), "bad-signature");
    assert.equal(declareCode(() => Env.fromDescription({ ...base, variables: { f: "int" }, functions: { f: "() => int" } })), "name-clash");
    assert.equal(declareCode(() => Env.fromDescription({ ...base, reject: ["nope"] })), "bad-class");
    assert.equal(declareCode(() => Env.fromDescription({ ...base, version: "9.9" })), "unsupported-version");
    assert.equal(declareCode(() => Env.fromDescription({ ...base, limits: { ...base.limits, steps: -1, allocation: null } })), "bad-limit");
  });
  test("a value that is not a description is the binding's own error (5.4 item 2)", () => {
    const base = createEnv({}).describe();
    for (const bad of [null, [], { ...base, extra: 1 }, { ...base, variables: { x: 1 } }, { ...base, limits: { steps: 1 } }]) {
      assert.throws(() => Env.fromDescription(bad), (e: unknown) => e instanceof Error && !(e instanceof RisorError));
    }
  });
});

describe("f01 3.6 and 4.1: Pick, Meet, Close", () => {
  const a = record([["a", opt(STRING)]], ANY).map!;
  const b = record([["b", opt(INT)]], ANY).map!;
  test("Pick drops any, meets records, else the first that fits every other", () => {
    assert.equal(printType(pick([ANY, STRING])), "string");
    assert.equal(printType(pick([STRING, INT])), "string");
    assert.equal(printType(pick([STRING, NEVER])), "never");
    assert.equal(printType(pick([{ map: a }, { map: b }])), "{a?: string, b?: int, ...}");
    assert.equal(printType(pick([])), "any");
  });
  test("Meet: a key an exact record lacks is never", () => {
    const exact = record([["a", opt(INT)]]).map!;
    const open = record([["b", req(STRING)]], ANY).map!;
    assert.equal(printType({ map: meet(exact, open) }), "{a?: int, b: never}");
  });
  test("Close is deep, and only of closable records; a Meet is closable when both are", () => {
    const ca: Rec = { ...a, closable: true };
    const cb: Rec = { ...b, closable: true };
    assert.equal(printType(close({ map: meet(ca, cb) })), "{a?: string, b?: int}");
    assert.equal(printType(close({ map: meet(ca, b) })), "{a?: string, b?: int, ...}");
    assert.equal(printType(close({ list: { map: ca } })), "{a?: string}[]");
  });
});

describe("f01 3.10 item 5: a shared $ref target is mapped once", () => {
  test("a doubling chain maps fast: under the size limit, and over it (05 20.7)", () => {
    const chain = (n: number) => {
      const defs: Record<string, unknown> = { d0: { type: "integer" } };
      for (let i = 1; i <= n; i++) {
        defs[`d${i}`] = { type: "object", properties: { a: { $ref: `#/$defs/d${i - 1}` }, b: { $ref: `#/$defs/d${i - 1}` } } };
      }
      return { $defs: defs, $ref: `#/$defs/d${n}` };
    };
    const t0 = performance.now();
    const env = createEnv({ varSchemas: { v: { schema: chain(14) } } });
    assert.ok(tryCheck(env, parse("1")).ok);
    assert.equal(declareCode(() => createEnv({ varSchemas: { v: { schema: chain(30) } } })), "bad-type");
    assert.ok(performance.now() - t0 < 1000);
  });
  test("typeFromSchema, and its bad-type", () => {
    assert.equal(typeFromSchema({ type: "object", properties: { a: { type: "string" } } }, ["closed"]).toString(), "{a?: string}");
    assert.equal(declareCode(() => typeFromSchema({ type: "int" })), "bad-type");
    assert.equal(declareCode(() => typeFromSchema({ $defs: { x: { $ref: "#/$defs/x" } }, $ref: "#/$defs/x" })), "bad-type");
  });
});

describe("f16 11.5, 11.6: schemaOf, schemaText and Doc", () => {
  test("schemaOf gives the JSON value, schemaText its text, and a refusal is bad-type", () => {
    const env = createEnv({ opaque: { Tok: { test: () => false, doc: "A token." } } });
    const t = env.parseType('{/** The city. */ city: string, "10"?: int, "2"?: "a" | "b"}');
    assert.deepEqual(schemaOf(t), {
      type: "object",
      properties: { "10": { type: "integer" }, "2": { enum: ["a", "b"], type: "string" }, city: { description: "The city.", type: "string" } },
      required: ["city"],
      additionalProperties: false,
    });
    assert.equal(
      schemaText(t),
      '{"additionalProperties":false,"properties":{"10":{"type":"integer"},"2":{"enum":["a","b"],"type":"string"},"city":{"description":"The city.","type":"string"}},"required":["city"],"type":"object"}',
    );
    assert.equal(declareCode(() => schemaOf(env.parseType("Tok[]"))), "bad-type");
    // The Doc of an opaque type is not in the description of the environment (f16 11.6 item 3).
    assert.ok(!descriptionText(env.describe()).includes("A token."));
  });
  test("a host function's Doc reaches hover", () => {
    const env = createEnv({ functions: { rate: { type: "(code: string) => float", call: () => 1, doc: "The rate." } } });
    assert.equal(env.hover('rate("EUR")', { line: 1, column: 1 })?.doc, "The rate.");
  });
  test("a Doc is copied when the environment is built, and a child keeps it", () => {
    const rate = { type: "(code: string) => float", call: () => 1, doc: "The rate." };
    const env = createEnv({ functions: { rate } });
    rate.doc = "Changed.";
    assert.equal(env.hover('rate("EUR")', { line: 1, column: 1 })?.doc, "The rate.");
    assert.equal(env.with({}).hover('rate("EUR")', { line: 1, column: 1 })?.doc, "The rate.");
  });
});

// f01 4.4 item 3 (R430): fills are kept apart only in the Joins made while a schema is mapped. A Join of the types of
// two expressions of a program takes each field as its type, Join(base, fill), keeps no fill, and a key that one
// record lacks is optional. The suite pins the outcomes of programs (suite/host-types/schema-fill-join.json); these
// pin the Join against the rule as written, at every depth, in both modes.
describe("f01 4.4 item 3: a Join in a program keeps no fill, a Join of a mapping keeps it", async () => {
  const T = await import("../src/types/type.ts");
  type Type = import("../src/types/type.ts").Type;
  type Field = import("../src/types/type.ts").Field;
  const filled = (base: Type, fill: Type): Field => ({ type: T.join(base, fill), optional: false, base, fill });

  /** Each field at every depth: its place, its flag, its fill and base, and the type's text. */
  function shape(t: Type, at = ""): string[] {
    if (T.isAny(t)) return [`${at}: any`];
    const out = [`${at}: ${T.printType(t)}`];
    const r = t.map;
    if (r !== undefined && t.union === undefined) {
      out.push(`${at}...: ${T.printType(r.rest)}`);
      for (const [k, f] of r.fields) {
        out.push(`${at}.${k}: ${f.optional ? "optional" : "required"}${f.fill !== undefined ? `, fill ${T.printType(f.fill)}, base ${T.printType(f.base!)}` : ""}`);
        out.push(...shape(f.type, `${at}.${k}`));
      }
    }
    return out;
  }

  /** The Join of two records by the rule as written: a program's (keep false) or a mapping's (keep true). */
  function plainJoin(a: Type, b: Type, keep: boolean): Type {
    if (a === b) return a;
    if (T.isAny(a) || T.isAny(b) || a.map === undefined || b.map === undefined) return T.join(a, b);
    // The other alternatives join as ever; the two records by the rule.
    const other = T.join(T.withoutMap(a), T.withoutMap(b));
    return { ...(other as import("../src/types/type.ts").Alts), map: plainRec(a.map, b.map, keep) };
  }
  function plainRec(ra: Rec, rb: Rec, keep: boolean): Rec {
    const rest = T.join(ra.rest, rb.rest);
    const fields: [string, Field][] = [];
    for (const [k, fa] of ra.fields) {
      const fb = rb.fields.get(k);
      if (fb !== undefined) {
        const type = plainJoin(fa.type, fb.type, keep);
        if (!keep || (fa.fill === undefined && fb.fill === undefined)) fields.push([k, { type, optional: fa.optional || fb.optional }]);
        else {
          const fill = fa.fill === undefined ? fb.fill! : fb.fill === undefined ? fa.fill : T.join(fa.fill, fb.fill);
          fields.push([k, { type, optional: false, base: T.join(fa.base ?? fa.type, fb.base ?? fb.type), fill }]);
        }
      } else fields.push([k, side(fa, rb.rest, keep)]);
    }
    for (const [k, fb] of rb.fields) if (!ra.fields.has(k)) fields.push([k, side(fb, ra.rest, keep)]);
    return T.record(fields, rest).map!;
  }
  function side(f: Field, rest: Type, keep: boolean): Field {
    const type = T.isNever(rest) ? f.type : T.join(f.type, rest);
    if (!keep || f.fill === undefined) return { type, optional: true };
    return { type, optional: false, base: T.isNever(rest) ? f.base! : T.join(f.base!, rest), fill: f.fill };
  }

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

  test("random records with filled fields, nested, against the rule as written", () => {
    const r = rng(430);
    const pick = <X,>(xs: readonly X[]) => xs[Math.floor(r() * xs.length)];
    const rec = (depth: number): Type => {
      const fields: [string, Field][] = [];
      for (const k of ["a", "b", "c", "d"]) {
        if (r() < 0.35) continue;
        const base = depth < 2 && r() < 0.35 ? rec(depth + 1) : pick([T.INT, T.STRING, T.lit("s"), T.join(T.INT, T.NULL)]);
        const roll = r();
        fields.push([k, roll < 0.3 ? filled(base, pick([T.NULL, T.lit("dflt"), T.lit("s")])) : { type: base, optional: roll < 0.5 }]);
      }
      return T.record(fields, r() < 0.15 ? T.INT : T.NEVER);
    };
    let fillsLost = 0;
    for (let i = 0; i < 2000; i++) {
      const a = rec(0);
      const b = r() < 0.1 ? a : rec(0);
      const program = T.join(a, b);
      assert.deepEqual(shape(program), shape(plainJoin(a, b, false)), `a program's Join of ${T.printType(a)} and ${T.printType(b)}`);
      const mapped = T.withFillJoins(() => T.join(a, b));
      // The rule of a mapping: its Joins of the parts it does not spell out (a base, a rest, a type) are a mapping's.
      assert.deepEqual(shape(mapped), shape(T.withFillJoins(() => plainJoin(a, b, true))), `a mapping's Join of ${T.printType(a)} and ${T.printType(b)}`);
      // The Joins of the two modes are kept apart: the program's Join again gives its own result.
      assert.deepEqual(shape(T.join(a, b)), shape(program), "a program's Join after a mapping's");
      if (shape(program).join("\n") !== shape(mapped).join("\n")) fillsLost++;
    }
    assert.ok(fillsLost > 300, `${fillsLost} Joins where the two modes differ`);
  });

  test("records of 32 fields or more, built by the Joins of a mapping, then joined by a program's", () => {
    // A Join that extends a record of 32 fields or more keeps its fields in a line, with counts made once
    // (src/types/type.ts FieldLine). A line made while a schema is mapped is read by a program's Joins later.
    const r = rng(4301);
    const pick = <X,>(xs: readonly X[]) => xs[Math.floor(r() * xs.length)];
    const field = (plainRequired: boolean): Field => {
      const base = pick([T.INT, T.STRING, T.join(T.INT, T.NULL)]);
      const roll = r();
      return roll < 0.3 ? filled(base, pick([T.NULL, T.lit("d")])) : { type: base, optional: !plainRequired || roll < 0.8 };
    };
    const wide = () => {
      const n = 32 + Math.floor(r() * 8);
      return T.record(Array.from({ length: n }, (_, i) => [`k${i}`, field(r() < 0.1)] as [string, Field]));
    };
    const small = (prefix: string) => {
      const fields: [string, Field][] = [];
      for (let i = 0; i < 3; i++) if (r() < 0.5) fields.push([`${prefix}${i}`, field(r() < 0.3)]);
      // Now and then a key of the wide record.
      if (r() < 0.3) fields.push([`k${Math.floor(r() * 32)}`, field(r() < 0.3)]);
      return T.record(fields);
    };
    let lines = 0;
    for (let i = 0; i < 600; i++) {
      const w = wide();
      // Made while a schema is mapped: the Join extends the wide record's fields in a line.
      const m = T.withFillJoins(() => T.join(w, small("n")));
      const m2 = r() < 0.5 ? T.withFillJoins(() => T.join(m, small("o"))) : m;
      if (!T.isAny(m2) && !(m2.map!.fields instanceof Map)) lines++;
      for (const x of [m, m2]) {
        const c = r() < 0.4 ? T.record([]) : small(r() < 0.5 ? "n" : "p");
        assert.deepEqual(shape(T.join(x, c)), shape(plainJoin(x, c, false)), `a program's Join after a mapping's line, ${i}`);
        assert.deepEqual(shape(T.join(c, x)), shape(plainJoin(c, x, false)), `a program's Join before a mapping's line, ${i}`);
        assert.deepEqual(shape(T.withFillJoins(() => T.join(x, c))), shape(T.withFillJoins(() => plainJoin(x, c, true))), `a mapping's Join, ${i}`);
      }
      // A line made by a program's Joins, read by a mapping's.
      const p = T.join(w, small("q"));
      const c = small("n");
      assert.deepEqual(shape(T.withFillJoins(() => T.join(p, c))), shape(T.withFillJoins(() => plainJoin(p, c, true))), `a mapping's Join after a program's line, ${i}`);
      assert.deepEqual(shape(T.withFillJoins(() => T.join(c, p))), shape(T.withFillJoins(() => plainJoin(c, p, true))), `a mapping's Join before a program's line, ${i}`);
    }
    assert.ok(lines > 300, `${lines} records held in a line`);
  });

  test("a program reads a filled field joined with a record that lacks it as maybe absent, at any depth", () => {
    const obj = (props: Record<string, unknown>, required: string[] = []) => ({ type: "object", properties: props, required, additionalProperties: false });
    const env = createEnv({
      varSchemas: {
        p: { schema: obj({ v: obj({ x: { type: "integer", default: 5 } }) }, ["v"]), options: ["defaults-applied"] },
        q: { schema: obj({ v: obj({}) }, ["v"]) },
        r: { schema: obj({ v: obj({ x: { type: "integer" } }, ["x"]) }, ["v"]) },
        n: { schema: obj({ v: obj({ x: { type: "integer" } }) }, ["v"]), options: ["absent-is-null"] },
      },
      varRecord: "{f: bool}",
    });
    const out = (src: string) => {
      const c = tryCheck(env, parse(src));
      return c.ok ? c.type : c.diagnostics.map((d) => d.code).join(", ");
    };
    assert.equal(out("p.v.x"), "int");
    assert.equal(out("(f ? p : q).v.x"), "maybe-absent");
    assert.equal(out("(f ? q : p).v.x"), "maybe-absent");
    assert.equal(out("[p, q][0].v.x"), "maybe-absent");
    assert.equal(out("(f ? p : q).v"), "{x?: int}");
    assert.equal(out("(f ? p : r).v.x"), "int");
    assert.equal(out("(f ? n : q).v"), "{x?: int | null}");
    assert.equal(out("(f ? n : r).v.x"), "int | null");
    // A value read through unchanged keeps what the host filled.
    assert.equal(out("(f ? p : p).v.x"), "int");
  });

  test("a record of 32 fields joined while a schema is mapped, then by a program, keeps no fill", () => {
    // The anyOf's two records join while the schema is mapped, into a line of 33 fields; the program's Join
    // with an empty record must not read the line's counts of the mapping (f01 4.4 item 3).
    const props: Record<string, unknown> = { x: { type: "integer", default: 5 } };
    for (let i = 1; i < 32; i++) props[`a${i}`] = { type: "integer" };
    const env = createEnv({
      varSchemas: {
        p: { schema: { anyOf: [{ type: "object", properties: props, additionalProperties: false }, { type: "object", additionalProperties: false }] }, options: ["defaults-applied"] },
      },
      varRecord: "{f: bool}",
    });
    const out = (src: string) => {
      const c = tryCheck(env, parse(src));
      return c.ok ? c.type : c.diagnostics.map((d) => d.code).join(", ");
    };
    assert.equal(out("p.x"), "int");
    assert.equal(out("(f ? p : {}).x"), "maybe-absent");
    assert.equal(out("(f ? {} : p).x"), "maybe-absent");
  });

  test("the mapping of a schema still keeps fills apart: an anyOf of two exact records fills each key", () => {
    const t = typeFromSchema(
      { anyOf: [{ type: "object", properties: { a: { type: "string" } }, additionalProperties: false }, { type: "object", properties: { b: { type: "integer" } }, additionalProperties: false }] },
      ["absent-is-null"],
    );
    assert.equal(t.toString(), "{a: string | null, b: int | null}");
  });
});
