// The structural type API (ruling R179; 05 Part E, E.7): a `Type` a host can
// build, read, join and compare. It wraps the checker's own type model
// (src/types/type.ts), so a type a host builds is the type the checker uses,
// and a check result's type is one of these.
//
// A type is immutable and may be shared. A constructor never fails: a
// construction that has no type, or passes a limit of 05-types.md 20.4 or
// 20.7, gives an invalid type, `err()` reports it, and every declaration
// refuses it with `bad-type`. Its text form (`toString()`) is the type text of
// 05-types.md 3.9.
//
// `Type<T>` carries T, the TypeScript type of its values (05 E.1 row 5, ruling
// R202; src/host/infer.ts). T is in the types only: two types that differ only
// in T are the same type. A `Type` is a Standard Schema (https://standardschema.dev):
// its `~standard.validate` is the conformance function.

import * as T from "../types/type.ts";
import type { Alts, Rec } from "../types/type.ts";
import { CANNOT_ENTER, conformAllWalk } from "../eval/conform.ts";
import { messageOf, RunFailure } from "../eval/failure.ts";
import { ABSENT, BAD_NUMBER, Classifier, DEFAULT_CLASSIFIER, compareText, mapGet, readHost, sortedMapKeysWithin } from "../value/value.ts";
import { declareError, RisorError } from "./error.ts";
import type { OpaqueOf, RecordOf } from "./infer.ts";
import type { StandardSchemaV1 } from "./standard.ts";

/**
 * The kind of a type of one alternative (05 E.7): `string` covers a literal
 * set, `record` any map type, `union` a tagged union, `var` a type variable of
 * a signature. `mixed` is a type of two or more alternatives, so `T | null` is
 * mixed. `invalid` is an invalid type.
 */
export type TypeKind = "never" | "any" | "null" | "bool" | "int" | "float" | "string" | "list" | "record" | "union" | "opaque" | "var" | "mixed" | "invalid";

/** A field of a record type (05 E.7). The parameters carry its key and TypeScript type to `Infer`. */
export interface FieldType<K extends string = string, V = unknown, O extends boolean = boolean> {
  /** The field's map key. */
  key: K;
  /** The field's value type. */
  type: Type<V>;
  /** Whether the key may be absent from the record. */
  optional: O;
}

/** The most failures `~standard.validate` reports. */
const MAX_ISSUES = 100;

/** An issue of `~standard.validate`. */
interface Issue {
  message: string;
  path?: (string | number)[];
}

/** The copy limit of the plain form: the decode's default, in units (03-host 3.2.4 item 4, f10 6.1 item 12). */
const COPY_LIMIT = 1_000_000;
/** The depth limit of the plain form: the decode's default (f10 6.1). */
const DECODE_MAX_DEPTH = 200;

/**
 * A value that conforms, in its plain form: maps as plain objects, lists as
 * Arrays. Below `any` the conformance walk does not look, so a number that
 * cannot enter the language (NaN, an infinity, an unsafe bigint) and a list or
 * map that holds itself are found here, each an issue at its path. The copy
 * counts as the decode's does, 1 + n for a list or map of n and the size of
 * each key and string, at each place a value stands: past the decode's default
 * limit or depth cap it stops, with one issue and no path, since a value whose
 * parts are shared is copied at the size of its tree.
 */
function plainOf(
  v: unknown,
  cls: Classifier,
  path: (string | number)[],
  issues: Issue[],
  open: Set<object>,
  state: { units: number; stopped: boolean } = { units: 0, stopped: false },
): unknown {
  if (issues.length >= MAX_ISSUES || state.stopped) return undefined;
  const charge = (n: number): boolean => {
    state.units += n;
    if (state.units <= COPY_LIMIT) return true;
    state.stopped = true;
    issues.push({ message: messageOf(new RunFailure("allocation-exceeded", undefined, "default", { limit: COPY_LIMIT }), cls) });
    return false;
  };
  // A string is charged by its length before it is read: making it well formed keeps its length.
  if (typeof v === "string") return charge(Math.floor(v.length / 64)) ? readHost(v) : undefined;
  const x = readHost(v);
  if (x === BAD_NUMBER) {
    const f = new RunFailure("not-conforming", undefined, "wrong", { expected: "any", found: CANNOT_ENTER } as never);
    issues.push({ message: messageOf(f, cls), path: [...path] });
    return undefined;
  }
  const k = cls.kind(x);
  if (k === "string") return charge(Math.floor((x as string).length / 64)) ? x : undefined;
  if (k !== "list" && k !== "map") return x;
  if (open.has(x as object)) {
    issues.push({ message: "a list or map that holds itself has no plain form", path: [...path] });
    return undefined;
  }
  if (path.length >= DECODE_MAX_DEPTH) {
    state.stopped = true;
    issues.push({ message: messageOf(new RunFailure("depth-exceeded", undefined, "default", { limit: DECODE_MAX_DEPTH }), cls) });
    return undefined;
  }
  open.add(x as object);
  try {
    if (k === "list") {
      const xs = x as unknown[];
      if (!charge(1 + xs.length)) return undefined;
      const out = new Array<unknown>(xs.length);
      for (let i = 0; i < xs.length; i++) {
        if (issues.length >= MAX_ISSUES || state.stopped) break;
        path.push(i);
        try {
          out[i] = plainOf(xs[i], cls, path, issues, open, state);
        } finally {
          path.pop();
        }
      }
      return out;
    }
    // 1 + n and the size of each key, charged as the keys are read: a map that
    // cannot fit is refused before the rest of its keys are read.
    if (!charge(1)) return undefined;
    const mk = sortedMapKeysWithin(x as object, COPY_LIMIT - state.units, (key) => 1 + Math.floor(key.length / 64));
    // A map refused by its keys passes the limit: charging all it would need gives the one issue.
    if (mk === null) return charge(Infinity), undefined;
    if (!charge(mk.keys.reduce((n, key) => n + Math.floor(key.length / 64), mk.keys.length))) return undefined;
    const o: Record<string, unknown> = {};
    for (let i = 0; i < mk.keys.length; i++) {
      if (issues.length >= MAX_ISSUES || state.stopped) break;
      const key = mk.keys[i];
      const raw = mk.raw === null ? key : mk.raw[i];
      const e = mapGet(x as object, raw);
      // defineProperty keeps a "__proto__" key as an own property.
      if (e !== ABSENT) {
        path.push(key);
        let val: unknown;
        try {
          val = plainOf(e, cls, path, issues, open, state);
        } finally {
          path.pop();
        }
        Object.defineProperty(o, key, { value: val, enumerable: true, writable: true, configurable: true });
      }
    }
    return o;
  } finally {
    open.delete(x as object);
  }
}

/** The union of the TypeScript types of a list of types. */
type TypesOf<U extends readonly Type<any>[]> = U[number] extends Type<infer V> ? V : never;

// A type variable of a printed signature is held as an opaque name that
// starts with U+FFFF (src/host/api.ts printSignature).
const VAR = 0xffff;

let wrap: (t: T.Type, cls?: Classifier) => Type;
let unwrap: (t: Type) => T.Type;
let classifierOf: (t: Type) => Classifier;
let invalidOf: (message: string) => Type;

/**
 * A type (03; 05-types.md). Build one with the constructors of this module,
 * `env.parseType` or `typeFromSchema`. T is the TypeScript type of its values
 * (`Infer`), in the types only.
 */
export class Type<out T = unknown> implements StandardSchemaV1<T, T> {
  // The type, or null for an invalid type.
  readonly #t: T.Type | null;
  readonly #err: string | null;
  // The opaque tests of the environment the type was read in, for the
  // conformance function; the default has none.
  readonly #cls: Classifier;

  private constructor(t: T.Type | null, err: string | null, cls: Classifier) {
    this.#t = t;
    this.#err = err;
    this.#cls = cls;
  }

  static {
    wrap = (t, cls = DEFAULT_CLASSIFIER) => {
      if (T.depth(t, 70) > 64) return new Type(null, "a type deeper than 64", cls);
      if (T.variantsOver(t)) return new Type(null, "a union of more than 256 variants", cls);
      if (T.typeSize(t) > T.SIZE_LIMIT) return new Type(null, "a type larger than 100,000", cls);
      return new Type(t, null, cls);
    };
    unwrap = (t) => {
      if (t.#t === null) throw declareError("bad-type", t.#err!);
      return t.#t;
    };
    classifierOf = (t) => t.#cls;
    invalidOf = (message) => new Type(null, message, DEFAULT_CLASSIFIER);
  }

  /** The alternatives read: a recursive type's are its definition's (f17 12.1). */
  #alts(): Alts | null {
    const t = this.#t;
    if (t === null || T.isAny(t)) return null;
    const u = T.unfold(t);
    return T.isAny(u) ? null : u;
  }

  /** The kind of the type (see `TypeKind`). */
  kind(): TypeKind {
    const t = this.#t;
    if (t === null) return "invalid";
    if (T.isAny(t)) return "any";
    if (T.isNever(t)) return "never";
    const alts = T.alternatives(t);
    if (alts.length > 1) return "mixed";
    const a = alts[0];
    if (a.null) return "null";
    if (a.bool) return "bool";
    if (a.num) return a.num;
    if (a.str) return "string";
    if (a.list) return "list";
    if (a.map) return a.union ? "union" : "record";
    return [...a.opaque!][0].charCodeAt(0) === VAR ? "var" : "opaque";
  }

  /** The element type of the list, or undefined when the type has no list alternative. */
  elem(): Type | undefined {
    const l = this.#alts()?.list;
    return l === undefined ? undefined : wrap(l, this.#cls);
  }

  #record(): Rec | undefined {
    return this.#alts()?.map;
  }

  #field(key: string, f: T.Field): FieldType {
    return { key, type: wrap(f.type, this.#cls), optional: f.optional };
  }

  /**
   * The fields of the record, in code point order of their keys. For a tagged
   * union, the fields of the record a read sees (f05 2.3). Empty when the type
   * has no map alternative.
   */
  fields(): FieldType[] {
    const r = this.#record();
    if (r === undefined) return [];
    return [...r.fields.keys()].sort(compareText).map((k) => this.#field(k, r.fields.get(k)!));
  }

  /** One field of the record by its key, or undefined. */
  field(key: string): FieldType | undefined {
    const f = this.#record()?.fields.get(key);
    return f === undefined ? undefined : this.#field(key, f);
  }

  /** The rest of the map alternative: `typeNever` for an exact record, `typeAny` for an open one; undefined when there is none. */
  rest(): Type | undefined {
    const r = this.#record();
    return r === undefined ? undefined : wrap(r.rest, this.#cls);
  }

  /**
   * The alternatives, one of each kind: null, bool, the number, the string or
   * literal set, the list, the map type, and each opaque type. `any` is its own
   * one alternative; never and an invalid type have none.
   */
  alternatives(): Type[] {
    if (this.#t === null) return [];
    if (T.isAny(this.#t)) return [this];
    const t = this.#alts();
    if (t === null) return [wrap(T.ANY, this.#cls)];
    const out: Alts[] = [];
    if (t.null) out.push(T.NULL);
    if (t.bool) out.push(T.BOOL);
    if (t.num) out.push({ num: t.num });
    if (t.str) out.push({ str: t.str });
    if (t.list) out.push({ list: t.list });
    if (t.map) out.push(t.union ? { map: t.map, union: t.union } : { map: t.map });
    for (const n of [...(t.opaque ?? [])].sort(compareText)) out.push({ opaque: new Set([n]) });
    return out.map((a) => wrap(a, this.#cls));
  }

  /** The variants of a tagged union, in printing order (f05 2.4); empty when the type has none. */
  variants(): Type[] {
    const a = this.#alts();
    if (a?.union === undefined) return [];
    const tag = a.union.tag;
    const least = (v: Rec) => [...T.tagSetOf(v, tag)].sort(compareText)[0];
    return [...a.union.variants].sort((x, y) => compareText(least(x), least(y))).map((v) => wrap({ map: v }, this.#cls));
  }

  /** The strings of the literal set, sorted; empty when the string alternative is every string or there is none. */
  literals(): string[] {
    const s = this.#alts()?.str;
    return s === undefined || s === "string" ? [] : [...s].sort(compareText);
  }

  /** The tag key of a tagged union (f05 2.1), or undefined. */
  tag(): string | undefined {
    return this.#alts()?.union?.tag;
  }

  /** The type without null. */
  nonNull(): Type<Exclude<T, null>> {
    return (this.#t === null ? this : wrap(T.nonnull(this.#t), this.#cls)) as Type<Exclude<T, null>>;
  }

  /** Whether `null` is a value of this type. `any` is nullable; an invalid type is not. */
  isNullable(): boolean {
    if (this.#t === null) return false;
    const u = T.unfold(this.#t);
    return T.isAny(u) || u.null === true;
  }

  /** Whether the map alternative is an exact record: no keys beyond its fields. */
  isExact(): boolean {
    const r = this.#record();
    return r !== undefined && T.isNever(r.rest);
  }

  /** The name of an opaque type, or "" for any other kind. */
  opaqueName(): string {
    return this.kind() === "opaque" ? [...this.#alts()!.opaque!][0] : "";
  }

  /** Whether every value of this type is a value of `want` (05 4.2). False when either is invalid. */
  fits(want: Type): boolean {
    if (this.#t === null || want.#t === null) return false;
    return pairs(() => T.fits(this.#t!, want.#t!) !== 0, false);
  }

  /** Whether the two are the same type. False when either is invalid. */
  equal(u: Type): boolean {
    if (this.#t === null || u.#t === null) return false;
    // f17 12.4: two recursive types of one name and one structure are one type (Equal, 12.5).
    if (T.hasRefDeep(this.#t) || T.hasRefDeep(u.#t)) return pairs(() => T.sameType(this.#t!, u.#t!), false);
    return T.typeEqual(this.#t, u.#t);
  }

  /** The type text (05-types.md 3.9). An invalid type prints as `invalid`. */
  toString(): string {
    return this.#t === null ? "invalid" : T.printType(this.#t);
  }

  /** The `bad-type` failure of an invalid type, or undefined. */
  err(): RisorError | undefined {
    return this.#err === null ? undefined : declareError("bad-type", this.#err);
  }

  /**
   * The Standard Schema properties (https://standardschema.dev). `validate` is
   * the conformance function (f04 7, f08 6.1). A value that conforms is given
   * back in its plain form, the form `Infer` names: a map as a plain object, a
   * list as an Array, a number as a JavaScript number; an opaque value as it
   * is. Else up to 100 issues, each a `not-conforming` message and its path.
   * An invalid type gives one issue, its `bad-type` message.
   */
  get "~standard"(): StandardSchemaV1.Props<T, T> {
    const t = this.#t;
    const cls = this.#cls;
    const err = this.#err;
    return {
      version: 1,
      vendor: "risor",
      validate(value: unknown): StandardSchemaV1.Result<T> {
        if (t === null) return { issues: [{ message: declareError("bad-type", err!).message }] };
        const fs = conformAllWalk(value, t, cls, MAX_ISSUES);
        if (fs.length === 0) {
          const issues: Issue[] = [];
          const plain = plainOf(value, cls, [], issues, new Set());
          return issues.length === 0 ? { value: plain as T } : { issues };
        }
        return {
          issues: fs.map((f) => ({
            // f17 12.7 item 3: past the default depth limit, depth-exceeded with no path.
            // f04 7.3: past the step limit, steps-exceeded with no path.
            ...(f.template === "depth"
              ? { message: messageOf(new RunFailure("depth-exceeded", undefined, "default", { limit: 200 }), cls) }
              : f.template === "steps"
                ? { message: messageOf(new RunFailure("steps-exceeded", undefined, "default", f.params as never), cls) }
                : { message: messageOf(new RunFailure("not-conforming", undefined, f.template, f.params as never), cls), path: f.path }),
          })),
        };
      },
    };
  }
}

/** Internal: wrap a type of the checker; read one, throwing `bad-type` for an invalid type; its opaque tests. */
export { wrap as typeOf, unwrap as innerType, classifierOf as typeClassifier };

/** The bottom type `never`, which has no values. */
export const typeNever: Type<never> = wrap(T.NEVER) as Type<never>;
/** The top type `any`, which admits every value. */
export const typeAny: Type<unknown> = wrap(T.ANY);
/** The `null` type. */
export const typeNull: Type<null> = wrap(T.NULL) as Type<null>;
/** The `bool` type. */
export const typeBool: Type<boolean> = wrap(T.BOOL) as Type<boolean>;
/** The `int` type (whole numbers within `±(2^53 - 1)`). */
export const typeInt: Type<number> = wrap(T.INT) as Type<number>;
/** The `float` type (finite IEEE 754 binary64 numbers). */
export const typeFloat: Type<number> = wrap(T.FLOAT) as Type<number>;
/** The `string` type. */
export const typeString: Type<string> = wrap(T.STRING) as Type<string>;

/** The first invalid type, or null. */
function firstInvalid(ts: Type[]): Type | null {
  return ts.find((t) => t.kind() === "invalid") ?? null;
}

/** The classifier of the first type that has opaque tests. */
function clsOf(ts: Type[]): Classifier {
  for (const t of ts) {
    const c = classifierOf(t);
    if (c !== DEFAULT_CLASSIFIER) return c;
  }
  return DEFAULT_CLASSIFIER;
}

/** A computation over recursive types, or `past` when it passes the bound of 4,096 pairs (f17 12.5 item 7). */
function pairs<R>(f: () => R, past: R): R {
  try {
    return f();
  } catch (e) {
    if (e instanceof T.PairLimit) return past;
    throw e;
  }
}

/** Build from valid parts, or give the first invalid part. */
function build(parts: Type[], f: (ts: T.Type[]) => T.Type | string): Type {
  const bad = firstInvalid(parts);
  if (bad !== null) return bad;
  const r = pairs(() => f(parts.map(unwrap)), "a comparison of types went past 4,096 pairs");
  return typeof r === "string" ? invalidOf(r) : wrap(r, clsOf(parts));
}

/** A list type: `T[]`. */
export function listType<E>(elem: Type<E>): Type<E[]> {
  return build([elem], ([e]) => T.listOf(e)) as Type<E[]>;
}

/** A map type: `map<T>`, a record with no fields and rest T. */
export function mapType<V>(value: Type<V>): Type<{ [key: string]: V }> {
  return build([value], ([v]) => T.mapOf(v)) as Type<{ [key: string]: V }>;
}

/** The type or null: `T | null`. */
export function nullable<V>(t: Type<V>): Type<V | null> {
  return build([t], ([x]) => T.withNull(x)) as Type<V | null>;
}

/** The union of one or more string literals: `"a" | "b"`. No string is no type. */
export function literalType<const S extends string[]>(...values: S): Type<S[number]> {
  if (values.length === 0) return invalidOf("a literal type has one or more strings") as Type<never>;
  return wrap(T.lit(...values)) as Type<S[number]>;
}

/**
 * A record type: its fields, and the type of its other keys, `typeNever` for
 * an exact record and `typeAny` for an open one. A key given twice is no type.
 */
export function recordType<const F extends readonly FieldType<string, any, boolean>[], R = never>(fields: F, rest: Type<R>): Type<RecordOf<F, R>> {
  return build([...fields.map((f) => f.type), rest], (ts) => {
    const seen = new Set<string>();
    const out: [string, T.Field][] = [];
    for (let i = 0; i < fields.length; i++) {
      const k = fields[i].key;
      if (seen.has(k)) return `the key ${k} is written twice in one record`;
      seen.add(k);
      out.push([k, { type: ts[i], optional: fields[i].optional === true }]);
    }
    return T.record(out, ts[fields.length]);
  }) as Type<RecordOf<F, R>>;
}

/** An exact record type: `recordType(fields, typeNever)`. */
export function exactRecordType<const F extends readonly FieldType<string, any, boolean>[]>(...fields: F): Type<RecordOf<F, never>> {
  return recordType(fields, typeNever);
}

/**
 * The union of types, as type text `A | B` gives it (f05 3.1): the records
 * among them form a tagged union, and two or more records that form none are
 * no type.
 */
export function unionType<const U extends readonly Type<any>[]>(...ts: U): Type<TypesOf<U>> {
  return build([...ts], (xs) => {
    const acc = new T.TypeAcc();
    const recs: Rec[] = [];
    for (const t of xs) {
      if (!T.isAny(t) && t.map) {
        recs.push(...T.variantsOf(t));
        acc.add(T.withoutMap(t));
      } else acc.add(t);
    }
    if (recs.length > 0) {
      const m = T.mapAlt(recs);
      if (m === null) return "records that form no tagged union in one type";
      acc.add(m);
    }
    return acc.type();
  }) as Type<TypesOf<U>>;
}

/**
 * The tagged union of two or more records (package F5, f05 2.1). A type that
 * is not a record, or records with no tag, are no type.
 */
export function taggedUnionType<const U extends readonly Type<any>[]>(...records: U): Type<TypesOf<U>> {
  return build([...records], (xs) => {
    const recs: Rec[] = [];
    for (let i = 0; i < xs.length; i++) {
      const k = records[i].kind();
      if (k !== "record" && k !== "union") return `a variant of a tagged union is a record, not ${records[i].toString()}`;
      recs.push(...T.variantsOf(xs[i] as Alts));
    }
    if (recs.length < 2) return "a tagged union has two or more records";
    const m = T.mapAlt(recs);
    if (m === null || T.findTag(recs) === null) return "the records have no tag";
    return m;
  }) as Type<TypesOf<U>>;
}

/**
 * The opaque type of this name. An environment that does not declare it refuses
 * it with `bad-type`. P is the TypeScript type of its values, for `Infer`.
 */
export function opaqueTypeNamed<P = unknown>(name: string): Type<OpaqueOf<P>> {
  if (!/^[A-Z][A-Za-z0-9_]+$/.test(name)) return invalidOf(`${name} is not an opaque type name`) as Type<OpaqueOf<P>>;
  return wrap(T.opaque(name)) as Type<OpaqueOf<P>>;
}

/** The join of two types (05-types.md 4.1). */
export function join<A, B>(a: Type<A>, b: Type<B>): Type<A | B> {
  return build([a, b], ([x, y]) => T.join(x, y)) as Type<A | B>;
}

/** Internal: the opaque type names a type mentions. */
export function opaqueNamesIn(t: T.Type): Set<string> {
  const out = new Set<string>();
  // Every part, and the definitions of the references reached (f17 12.4), with an explicit stack.
  T.someReachable(t, (x) => {
    if (!T.isAny(x)) {
      for (const n of x.opaque ?? []) out.add(n);
    }
    return false;
  });
  return out;
}
