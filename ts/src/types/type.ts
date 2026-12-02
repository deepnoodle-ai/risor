// Types (05-types.md sections 2 to 4): sets of alternatives with one slot
// for each kind, records, `any` and `never`, and the operations Join, Fits,
// Merge, Truthy, Falsy, the helpers, printing and reading type text.
//
// Package F17, step E2 (f17 12): a reference to a recursive type is an
// alternative of a type, as an opaque name is. Fits, Join, Equal and disjoint
// follow references by the rules of f17 12.5. Those computations run on an
// explicit stack (`drive`), so a computation that enters 4,096 pairs needs no
// deep native stack; a type with no reference anywhere takes the Core path.

import type { TypeNode } from "./typetext.ts";
import { compareText, cpLength, cutText, jsonString, PARAM_LIMIT, size as textSize } from "../value/value.ts";
import { tick, ticks } from "./budget.ts";

export interface Field {
  /** The field's type: Join(base, fill) when it carries a fill. */
  type: Type;
  optional: boolean;
  /** Package F1 (f01 4.4): a fill kept apart from the base until the meets are done. */
  fill?: Type;
  base?: Type;
  /**
   * Package F16 slice D3: the field's description (f16 11.4). It travels with
   * a field passed on unchanged and with nothing else: a field a Join, a Meet
   * or a Merge of two sources builds has none. No rule that compares or
   * prints types reads it.
   */
  desc?: string;
}

/** A record (2.2). `rest` is NEVER for an exact record, ANY for an open one. */
export interface Rec {
  fields: ReadonlyMap<string, Field>;
  rest: Type;
  /** The mark of package F1's option `closed` (f01 4.1): the rest becomes never at Close. */
  closable?: true;
}

/**
 * A reference to a recursive type (f17 12.1). Two references are the same
 * when they are one object: of one declaration, whatever their names.
 */
export interface Ref {
  readonly name: string;
  /** The definition, one level deep (f17 12.2 item 4); undefined while the reference is not complete. */
  def: Type | undefined;
  readonly id: number;
}

export interface Alts {
  readonly any?: false;
  readonly null?: true;
  readonly bool?: true;
  readonly num?: "int" | "float";
  /** `string`, or a literal set. */
  readonly str?: "string" | ReadonlySet<string>;
  /** The element type of a list. */
  readonly list?: Type;
  /**
   * The record of the map alternative. With a tagged union (package F5,
   * f05 2.2) it is flat(U), the Join of the variants (f05 2.3), so that every
   * rule that reads "the record of a type" sees flat(U) (f05 4.3).
   */
  readonly map?: Rec;
  /** Package F5: the map alternative is this tagged union, and `map` is its flat. */
  readonly union?: Union;
  /** Opaque type names. */
  readonly opaque?: ReadonlySet<string>;
  /** Package F17: references to recursive types, in code point order of their names; never empty. */
  readonly refs?: readonly Ref[];
}

/** A tagged union (f05 2.2): two or more records with a tag, held as a set. */
export interface Union {
  readonly variants: readonly Rec[];
  /** The least key that is a tag of the variants (f05 2.1). */
  readonly tag: string;
}

export interface AnyType {
  readonly any: true;
}

export type Type = AnyType | Alts;

type Mutable = { -readonly [K in keyof Alts]: Alts[K] };

export const ANY: AnyType = { any: true };
export const NEVER: Alts = {};
export const NULL: Alts = { null: true };
export const BOOL: Alts = { bool: true };
export const INT: Alts = { num: "int" };
export const FLOAT: Alts = { num: "float" };
export const STRING: Alts = { str: "string" };

export function isAny(t: Type): t is AnyType {
  return t.any === true;
}

export function isNever(t: Type): boolean {
  if (isAny(t)) return false;
  return !t.null && !t.bool && !t.num && !t.str && !t.list && !t.map && !(t.opaque && t.opaque.size > 0) && t.refs === undefined;
}

export function lit(...values: string[]): Alts {
  return { str: new Set(values) };
}

export function listOf(e: Type): Alts {
  return { list: e };
}

export function record(fields: [string, Field][], rest: Type = NEVER): Alts {
  return { map: { fields: new Map(fields), rest } };
}

export function mapOf(rest: Type): Alts {
  return { map: { fields: new Map(), rest } };
}

export function opaque(name: string): Alts {
  return { opaque: new Set([name]) };
}

/** Whether null is an alternative: written, or of the definition of a reference (f17 12.1). */
export function hasNull(t: Type): boolean {
  if (isAny(t)) return false;
  if (t.null === true) return true;
  if (t.refs === undefined) return false;
  return t.refs.some((r) => r.def !== undefined && !isAny(r.def) && r.def.null === true);
}

/** The alternatives of a type's unfolding, as one-kind types (no `any`). */
export function alternatives(t0: Alts): Alts[] {
  const t = unfold(t0);
  if (isAny(t)) return [];
  const out: Alts[] = [];
  if (t.bool) out.push(BOOL);
  if (t.num) out.push({ num: t.num });
  if (t.str) out.push({ str: t.str });
  if (t.list) out.push({ list: t.list });
  if (t.map) out.push(t.union ? { map: t.map, union: t.union } : { map: t.map });
  if (t.opaque) for (const n of [...t.opaque].sort(compareText)) out.push({ opaque: new Set([n]) });
  if (t.null) out.push(NULL);
  return out;
}

/** The number of kinds of a type: each opaque name is a kind of its own. */
export function kindCount(t: Alts): number {
  return alternatives(t).length;
}

// ---- references (package F17, f17 12.1) -------------------------------------------

let refSerial = 0;

/** A new reference, not complete. */
export function newRef(name: string): Ref {
  return { name, def: undefined, id: ++refSerial };
}

const refTypeMemo = new WeakMap<Ref, Alts>();

/** The type whose one alternative is the reference. */
export function refType(r: Ref): Alts {
  let t = refTypeMemo.get(r);
  if (t === undefined) refTypeMemo.set(r, (t = { refs: [r] }));
  return t;
}

/** The order of references among alternatives (f17 12.6 item 3): their names, in code point order. */
export function compareRefs(a: Ref, b: Ref): number {
  return compareText(a.name, b.name) || a.id - b.id;
}

function refsUnion(a: readonly Ref[] | undefined, b: readonly Ref[] | undefined): readonly Ref[] | undefined {
  if (a === undefined || a.length === 0) return b !== undefined && b.length > 0 ? b : undefined;
  if (b === undefined || b.length === 0) return a;
  const out = [...a];
  for (const r of b) if (!out.includes(r)) out.push(r);
  return out.sort(compareRefs);
}

/** A type less its references. */
export function withoutRefs(t: Alts): Alts {
  if (t.refs === undefined) return t;
  const { refs: _, ...rest } = t;
  return rest;
}

function withRefs(t: Alts, refs: readonly Ref[] | undefined): Alts {
  const base = withoutRefs(t);
  return refs !== undefined && refs.length > 0 ? { ...base, refs } : base;
}

/** Whether the type has a reference that is not complete among its alternatives. */
export function hasIncomplete(t: Type): boolean {
  return !isAny(t) && t.refs !== undefined && t.refs.some((r) => r.def === undefined);
}

/** A rule looked into a reference whose definition is not known yet (f17 12.4 item 4). */
export class IncompleteRef extends Error {}

/** Merge the alternatives of b into a, where they share no kind but null (f17 12.2 item 5). */
export function mergeKinds(a: Alts, b: Type): Type {
  if (isAny(b)) return ANY;
  if ((a.list && b.list) || (a.map && b.map)) return join(a, b);
  const out: Mutable = { ...a };
  if (b.null) out.null = true;
  if (b.bool) out.bool = true;
  if (b.num) out.num = a.num === "float" || b.num === "float" ? "float" : "int";
  const s = joinStr(a.str, b.str);
  if (s !== undefined) out.str = s;
  if (b.list) out.list = b.list;
  if (b.map) {
    out.map = b.map;
    if (b.union) out.union = b.union;
  }
  if (b.opaque && b.opaque.size > 0) out.opaque = new Set([...(a.opaque ?? []), ...b.opaque]);
  const rs = refsUnion(a.refs, b.refs);
  if (rs !== undefined) out.refs = rs;
  return out;
}

const unfoldMemo = new WeakMap<object, Type>();

/**
 * The unfolding (f17 12.1): each reference among the alternatives replaced by
 * the alternatives of its definition. A definition holds no reference at its
 * top, so one level is enough. Throws IncompleteRef for a reference whose
 * definition is not known.
 */
export function unfold(t: Type): Type {
  if (isAny(t) || t.refs === undefined) return t;
  const m = unfoldMemo.get(t);
  if (m !== undefined) return m;
  let out: Type = withoutRefs(t);
  for (const r of t.refs) {
    if (r.def === undefined) throw new IncompleteRef(`${r.name} is not complete`);
    if (!isAny(out)) out = mergeKinds(out, r.def);
  }
  unfoldMemo.set(t, out);
  return out;
}

/** Replace the given references of t by their definitions. */
function unfoldSome(t: Alts, which: (r: Ref) => boolean): Type {
  if (t.refs === undefined) return t;
  const keep = t.refs.filter((r) => !which(r));
  if (keep.length === t.refs.length) return t;
  let out: Type = withRefs(t, keep);
  for (const r of t.refs) {
    tick();
    if (!which(r)) continue;
    if (r.def === undefined) throw new IncompleteRef(`${r.name} is not complete`);
    if (!isAny(out)) out = mergeKinds(out as Alts, r.def);
  }
  return out;
}

/** The kinds of a type other than null: `bool`, `num`, `str`, `list`, `map`, and each opaque name. With references, their definitions' kinds. */
export function kindsOf(t: Type): Set<string> {
  const out = new Set<string>();
  if (isAny(t)) return out;
  if (t.bool) out.add("bool");
  if (t.num) out.add("num");
  if (t.str) out.add("str");
  if (t.list) out.add("list");
  if (t.map) out.add("map");
  if (t.opaque) for (const n of t.opaque) out.add("o:" + n);
  for (const r of t.refs ?? []) if (r.def !== undefined) for (const k of kindsOf(r.def)) out.add(k);
  return out;
}

function shares(a: Set<string>, b: Set<string>): boolean {
  for (const k of a) if (b.has(k)) return true;
  return false;
}

const refDeepMemo = new WeakMap<object, boolean>();

/** Whether a reference stands anywhere in the type, without following one. */
export function hasRefDeep(t: Type): boolean {
  if (isAny(t)) return false;
  // A type with no reference, list or map among its alternatives has none at any depth: nothing to keep.
  if (t.refs === undefined && t.list === undefined && t.map === undefined) return false;
  const m = refDeepMemo.get(t);
  if (m !== undefined) return m;
  let out = t.refs !== undefined;
  if (!out && t.list) out = hasRefDeep(t.list);
  // A union's answer is kept by the union: a union grown by one variant from another is not scanned again.
  if (!out && t.map) out = recHasRef(t.map) || (t.union !== undefined && unionHasRef(t.union));
  refDeepMemo.set(t, out);
  return out;
}

function recHasRef(r: Rec): boolean {
  const m = refDeepMemo.get(r);
  if (m !== undefined) return m;
  let out = hasRefDeep(r.rest);
  if (!out && r.fields instanceof FieldView) out = r.fields.count(r.fields.line.ref) > 0;
  else if (!out) for (const f of r.fields.values()) {
    tick();
    if (hasRefDeep(f.type)) {
      out = true;
      break;
    }
  }
  refDeepMemo.set(r, out);
  return out;
}

/**
 * Each type reachable from t: its parts, at any depth, and the definitions of
 * the references it reaches, each once. An explicit stack: a chain of many
 * references costs no native stack. Stops when `visit` gives true.
 */
export function someReachable(t: Type | readonly Type[], visit: (x: Type) => boolean): boolean {
  const seen = new Set<object>();
  const stack: Type[] = [];
  const push = (x: Type) => {
    if (!seen.has(x)) {
      seen.add(x);
      stack.push(x);
    }
  };
  if (Array.isArray(t)) for (let i = t.length - 1; i >= 0; i--) push(t[i]);
  else push(t as Type);
  while (stack.length > 0) {
    tick();
    const x = stack.pop()!;
    if (visit(x)) return true;
    if (isAny(x)) continue;
    if (x.list) push(x.list);
    const recs = x.union ? x.union.variants : x.map ? [x.map] : [];
    for (const r of recs) {
      tick();
      if (seen.has(r)) continue;
      seen.add(r);
      for (const f of r.fields.values()) {
        tick();
        push(f.type);
      }
      push(r.rest);
    }
    for (const r of x.refs ?? []) {
      tick();
      if (seen.has(r) || r.def === undefined) continue;
      seen.add(r);
      push(r.def);
    }
  }
  return false;
}

/** The references a type, or each of several, reaches, at any depth, through definitions too. Each once. */
export function refsReached(t: Type | readonly Type[]): Ref[] {
  const out: Ref[] = [];
  const seen = new Set<Ref>();
  someReachable(t, (x) => {
    if (!isAny(x)) for (const r of x.refs ?? []) if (!seen.has(r)) {
      seen.add(r);
      out.push(r);
    }
    return false;
  });
  return out;
}

// ---- computations over references (f17 12.5) ------------------------------------------

/** The most pairs one computation enters (f17 12.5 item 7). */
export const PAIR_BOUND = 4096;

/** A computation passed the bound of 4,096 pairs (f17 12.5 item 7). `span`: where a checker reports it. */
export class PairLimit extends Error {
  span?: { start: number; end: number };
  constructor() {
    super("comparing the types takes more than 4096 pairs of types");
  }
}

/** A generator that yields the generator of a computation it needs, and is sent its result. */
type G<T> = Generator<G<unknown>, T, unknown>;

/** Run a generator and those it yields on an explicit stack. */
function drive<T>(g: G<T>): T {
  const stack: G<unknown>[] = [g];
  let input: unknown = undefined;
  for (;;) {
    tick();
    const top = stack[stack.length - 1];
    const r = top.next(input);
    if (r.done === true) {
      stack.pop();
      if (stack.length === 0) return r.value as T;
      input = r.value;
    } else {
      stack.push(r.value);
      input = undefined;
    }
  }
}

/** One computation (f17 12.5 item 1): the pairs it entered, those in progress and those that failed. */
class Comp {
  entered = 0;
  private readonly ids = new Map<object, number>();
  private readonly keys = new Map<string, number>();
  readonly fitsOn = new Set<string>();
  readonly fitsFailed = new Set<string>();
  readonly joinOn = new Set<string>();
  readonly eqOn = new Set<string>();
  readonly eqFailed = new Set<string>();
  readonly disOn = new Set<string>();
  readonly disHolds = new Set<string>();

  /** f17 12.5 item 3 step 5: a pair is entered; the 4,097th ends the computation. */
  enter(): void {
    if (++this.entered > PAIR_BOUND) throw new PairLimit();
  }

  private intern(k: string): number {
    let n = this.keys.get(k);
    if (n === undefined) this.keys.set(k, (n = this.keys.size + 1));
    return n;
  }

  /** A number for a type: two types have one number when they are identical as written (f17 12.5 item 2). */
  tid(t: Type): number {
    if (isAny(t)) return 0;
    const m = this.ids.get(t);
    if (m !== undefined) return m;
    let k = "";
    if (t.null) k += "n";
    if (t.bool) k += "b";
    if (t.num) k += t.num === "int" ? "i" : "f";
    if (t.str) k += t.str === "string" ? "s" : "l" + JSON.stringify([...t.str].sort(compareText));
    if (t.list) k += "L" + this.tid(t.list);
    if (t.union) k += "U" + t.union.variants.map((v) => this.rid(v)).sort((a, b) => a - b).join(",");
    else if (t.map) k += "M" + this.rid(t.map);
    if (t.opaque && t.opaque.size > 0) k += "O" + JSON.stringify([...t.opaque].sort(compareText));
    if (t.refs) k += "R" + t.refs.map((r) => r.id).join(",");
    const n = this.intern(k);
    this.ids.set(t, n);
    return n;
  }

  private rid(r: Rec): number {
    const m = this.ids.get(r);
    if (m !== undefined) return m;
    let k = "{";
    for (const key of sortedKeys(r)) {
      tick();
      const f = r.fields.get(key)!;
      k += JSON.stringify(key) + (f.optional ? "?" : "") + ":" + this.tid(f.type) + ",";
    }
    k += "..." + this.tid(r.rest) + (r.closable ? "c" : "") + "}";
    const n = this.intern(k);
    this.ids.set(r, n);
    return n;
  }

  pair(a: Type, b: Type): string {
    return `${this.tid(a)}:${this.tid(b)}`;
  }
}

let current: Comp | null = null;

/** Run one computation (f17 12.5 item 1), or a part of the one in progress. */
function compute<T>(f: (c: Comp) => G<T>): T {
  if (current !== null) return drive(f(current));
  const c = new Comp();
  current = c;
  try {
    return drive(f(c));
  } finally {
    current = null;
  }
}

/**
 * A computation, or several, that a rule of facts makes (f17 12.5 item 10):
 * past the bound of pairs it has the outcome `past`, with no diagnostic, and
 * the check goes on. Inside a computation in progress the bound is that
 * computation's, and passing it ends that one.
 */
export function pastBound<T>(f: () => T, past: () => T): T {
  if (current !== null) return f();
  try {
    return f();
  } catch (e) {
    if (e instanceof PairLimit) return past();
    throw e;
  }
}

const keysMemo = new WeakMap<Rec, string[]>();

/** A record's keys in code point order. */
export function sortedKeys(r: Rec): string[] {
  let ks = keysMemo.get(r);
  if (ks === undefined) {
    ticks(r.fields.size);
    ks = [...r.fields.keys()].sort(compareText);
    keysMemo.set(r, ks);
  }
  return ks;
}

const printedVariants = new WeakMap<Union, readonly Rec[]>();
/** By tag set: a record is a variant of unions of different tags, and its least string is of the set. */
const leastTagMemo = new WeakMap<ReadonlySet<string>, string>();

/** The least string of a variant's tag set (f05 2.4). */
function leastTag(v: Rec, tag: string): string {
  const set = tagSetOf(v, tag);
  let s = leastTagMemo.get(set);
  if (s === undefined) {
    ticks(set.size);
    for (const x of set) if (s === undefined || compareText(x, s) < 0) s = x;
    leastTagMemo.set(set, s!);
  }
  return s!;
}

/**
 * The variants of a map alternative in the order of printing (f05 2.4): by
 * the least string of each tag set. Tag sets share no string, so no two
 * variants tie. A union grown from another (uniteGrow) merges the other's
 * order with its added variants.
 */
export function variantsPrinted(t: Alts): readonly Rec[] {
  if (t.union === undefined) return t.map ? [t.map] : [];
  const u = t.union;
  let vs = printedVariants.get(u);
  if (vs === undefined) {
    const tag = u.tag;
    const g = grownFrom.get(u);
    const before = g === undefined ? undefined : printedVariants.get(g.from);
    if (g !== undefined && before !== undefined) {
      ticks(g.added.length + before.length);
      const added = [...g.added].sort((x, y) => compareText(leastTag(x, tag), leastTag(y, tag)));
      const out: Rec[] = [];
      let i = 0;
      for (const v of added) {
        const lv = leastTag(v, tag);
        while (i < before.length && compareText(leastTag(before[i], tag), lv) < 0) out.push(before[i++]);
        out.push(v);
      }
      while (i < before.length) out.push(before[i++]);
      vs = out;
    } else {
      ticks(u.variants.length);
      vs = [...u.variants].sort((x, y) => compareText(leastTag(x, tag), leastTag(y, tag)));
    }
    printedVariants.set(u, vs);
  }
  return vs;
}

// ---- Join (4.1) -----------------------------------------------------------------

const descMemo = new WeakMap<object, boolean>();

/**
 * Package F16 slice D3: whether a field of a record of the type, at any depth
 * short of a reference, has a description. A Join of such a type with itself
 * builds its records, which have none (f16 11.4).
 */
export function hasDesc(t: Type): boolean {
  if (isAny(t)) return false;
  const m = descMemo.get(t);
  if (m !== undefined) return m;
  // The value kept while t is scanned is not an answer: a stop takes it away.
  descMemo.set(t, false);
  let done = false;
  try {
    let out = false;
    if (t.list !== undefined && hasDesc(t.list)) out = true;
    if (!out && t.map !== undefined) out = recHasDesc(t.map) || (t.union !== undefined && t.union.variants.some(recHasDesc));
    descMemo.set(t, out);
    done = true;
    return out;
  } finally {
    if (!done) descMemo.delete(t);
  }
}

function recHasDesc(r: Rec): boolean {
  const m = descMemo.get(r);
  if (m !== undefined) return m;
  descMemo.set(r, false);
  let done = false;
  try {
    let out = hasDesc(r.rest);
    if (!out) for (const f of r.fields.values()) {
      tick();
      if (f.desc !== undefined || hasDesc(f.type)) {
        out = true;
        break;
      }
    }
    descMemo.set(r, out);
    done = true;
    return out;
  } finally {
    if (!done) descMemo.delete(r);
  }
}

/**
 * Whether a Join keeps fills apart (f01 4.4 item 3, R430): only the Joins made
 * while a schema is mapped do, where the host fills by the mapped record. A
 * Join of the types of two expressions of a program takes each field as its
 * type, Join(base, fill), and keeps no fill: a key that one record lacks is
 * optional. False but while withFillJoins runs.
 */
let keepFills = false;

/** Run f, the mapping of a schema, with Joins that keep fills apart (f01 4.4 item 3). */
export function withFillJoins<T>(f: () => T): T {
  const was = keepFills;
  keepFills = true;
  try {
    return f();
  } finally {
    keepFills = was;
  }
}

/** Run f with the Joins of a program, which keep no fill: the flat of a union, made while a schema is mapped too. */
function withProgramJoins<T>(f: () => T): T {
  if (!keepFills) return f();
  keepFills = false;
  try {
    return f();
  } finally {
    keepFills = true;
  }
}

/** A key in both records of a Join; while a schema is mapped, a fill is kept apart (f01 4.4 item 3). */
function joinField(fa: Field, fb: Field): Field {
  const type = join(fa.type, fb.type);
  if (!keepFills || (fa.fill === undefined && fb.fill === undefined)) return { type, optional: fa.optional || fb.optional };
  const fill = fa.fill === undefined ? fb.fill! : fb.fill === undefined ? fa.fill : join(fa.fill, fb.fill);
  return { type, optional: false, base: join(fa.base ?? fa.type, fb.base ?? fb.type), fill };
}

/**
 * A key in one record of a Join only: its type joined with the other's rest,
 * optional. While a schema is mapped, its base is joined and it keeps its fill.
 */
function oneSide(f: Field, rest: Type): Field {
  const type = isNever(rest) ? f.type : join(f.type, rest);
  if (!keepFills || f.fill === undefined) return { type, optional: true };
  return { type, optional: false, base: isNever(rest) ? f.base! : join(f.base!, rest), fill: f.fill };
}

// ---- Records of a chain of Joins (05 20.7) ------------------------------------------

/**
 * A field that a Join with a record lacking its key, of rest never, gives back
 * unchanged (oneSide): optional with no fill; while a schema is mapped, a
 * field that carries a fill too (f01 4.4 item 3).
 */
function settled(f: Field): boolean {
  return f.desc === undefined && (f.fill === undefined ? f.optional : keepFills && !f.optional);
}

/** A field that only the Joins of a mapping give back unchanged: it carries a fill (settled while keepFills). */
function filledSettled(f: Field): boolean {
  return f.desc === undefined && f.fill !== undefined && !f.optional;
}

/** Counts kept for each field of a line, summed over a range at once. */
interface Measure {
  /** The field's part of the size of its record (recSize): its key's text, its description's text (R436) and its type. */
  size: number;
  /**
   * 1 when the field is not settled by the Joins of a program. A line outlives
   * the mode it was made in, so its counts hold for both modes: a mapping's
   * Joins settle the fields `filled` counts as well (f01 4.4 item 3).
   */
  open: number;
  /** 1 when the field is settled by the Joins of a mapping only (filledSettled). */
  filled: number;
  /** 1 when the field is not optional (Falsy reads it). */
  required: number;
  /** 1 when the field's type has a reference at some depth (recHasRef). */
  ref: number;
}

/** Sums of a measure from place 0: back[i] over places [0, i), front[j] over places [-j, 0). */
class Sums {
  readonly back: number[] = [0];
  readonly front: number[] = [0];
  /** The sum below place p: P(p), so that the sum over [lo, hi) is P(hi) - P(lo). */
  below(p: number): number {
    return p >= 0 ? this.back[p] : -this.front[-p];
  }
  over(lo: number, hi: number): number {
    return this.below(hi) - this.below(lo);
  }
  pushBack(x: number): void {
    this.back.push(this.back[this.back.length - 1] + x);
  }
  pushFront(x: number): void {
    this.front.push(this.front[this.front.length - 1] + x);
  }
}

function measure(k: string, f: Field): Measure {
  const program = f.desc === undefined && f.fill === undefined && f.optional;
  const desc = f.desc !== undefined ? textSize(f.desc) : 0;
  return { size: textSize(k) + desc + typeSize(f.type), open: program ? 0 : 1, filled: filledSettled(f) ? 1 : 0, required: f.optional ? 0 : 1, ref: hasRefDeep(f.type) ? 1 : 0 };
}

/**
 * The fields of the records of a chain of Joins, each of which adds keys after
 * the keys of the record before it (`x ?? {a0: 1} ?? {a1: 1} ...`, the items
 * of a list) or before them (the branches of `c ? {a0: 1} : c ? {a1: 1} :
 * ...`, joined from the innermost): each key once, with its field and its
 * place. A record of the chain is a range of places and never changes; a Join
 * that extends the newest record of a line, at the end it extends, writes
 * into the line in place. So the n records of a chain of n Joins are held in
 * space and time n, not n² (05 20.7: no work grows with the expansion of a
 * type). Places run from -front.length to back.length.
 */
class FieldLine {
  readonly backKeys: string[] = [];
  readonly backFields: Field[] = [];
  readonly frontKeys: string[] = [];
  readonly frontFields: Field[] = [];
  readonly index = new Map<string, number>();
  readonly size = new Sums();
  readonly open = new Sums();
  readonly filled = new Sums();
  readonly required = new Sums();
  readonly ref = new Sums();

  get lo(): number {
    return -this.frontKeys.length;
  }
  get hi(): number {
    return this.backKeys.length;
  }
  key(p: number): string {
    return p >= 0 ? this.backKeys[p] : this.frontKeys[-p - 1];
  }
  field(p: number): Field {
    return p >= 0 ? this.backFields[p] : this.frontFields[-p - 1];
  }
  /**
   * Add the fields after the last place, in order. Their measures are made first, so a stop leaves the line
   * whole; a caller that reads the line's end again after measuring passes them.
   */
  pushBack(add: readonly [string, Field][], ms: readonly Measure[] = add.map(([k, f]) => measure(k, f))): void {
    for (let i = 0; i < add.length; i++) {
      const [k, f] = add[i];
      this.index.set(k, this.backKeys.length);
      this.backKeys.push(k);
      this.backFields.push(f);
      this.sum(ms[i], false);
    }
  }
  /** Add the fields before the first place, so that they stand in order before it. As pushBack, for the measures. */
  pushFront(add: readonly [string, Field][], ms: readonly Measure[] = add.map(([k, f]) => measure(k, f))): void {
    for (let i = add.length - 1; i >= 0; i--) {
      const [k, f] = add[i];
      this.frontKeys.push(k);
      this.frontFields.push(f);
      this.index.set(k, -this.frontKeys.length);
      this.sum(ms[i], true);
    }
  }
  private sum(m: Measure, front: boolean): void {
    if (front) {
      this.size.pushFront(m.size);
      this.open.pushFront(m.open);
      this.filled.pushFront(m.filled);
      this.required.pushFront(m.required);
      this.ref.pushFront(m.ref);
    } else {
      this.size.pushBack(m.size);
      this.open.pushBack(m.open);
      this.filled.pushBack(m.filled);
      this.required.pushBack(m.required);
      this.ref.pushBack(m.ref);
    }
  }
}

/** The fields of a record of a FieldLine: the places [lo, hi). */
class FieldView implements ReadonlyMap<string, Field> {
  readonly line: FieldLine;
  readonly lo: number;
  readonly hi: number;
  readonly size: number;

  constructor(line: FieldLine, lo: number, hi: number) {
    this.line = line;
    this.lo = lo;
    this.hi = hi;
    this.size = hi - lo;
  }

  /** A view of a new line holding these fields, in order. */
  static of(fields: ReadonlyMap<string, Field>): FieldView {
    const line = new FieldLine();
    ticks(fields.size);
    line.pushBack([...fields]);
    return new FieldView(line, 0, line.hi);
  }

  get(k: string): Field | undefined {
    const p = this.line.index.get(k);
    return p !== undefined && p >= this.lo && p < this.hi ? this.line.field(p) : undefined;
  }

  has(k: string): boolean {
    const p = this.line.index.get(k);
    return p !== undefined && p >= this.lo && p < this.hi;
  }

  /** The sum of a measure over the fields. */
  count(s: Sums): number {
    return s.over(this.lo, this.hi);
  }

  entries(): MapIterator<[string, Field]> {
    const { line, lo, hi } = this;
    return (function* (): Generator<[string, Field]> {
      for (let p = lo; p < hi; p++) yield [line.key(p), line.field(p)];
    })() as unknown as MapIterator<[string, Field]>;
  }

  keys(): MapIterator<string> {
    const { line, lo, hi } = this;
    return (function* (): Generator<string> {
      for (let p = lo; p < hi; p++) yield line.key(p);
    })() as unknown as MapIterator<string>;
  }

  values(): MapIterator<Field> {
    const { line, lo, hi } = this;
    return (function* (): Generator<Field> {
      for (let p = lo; p < hi; p++) yield line.field(p);
    })() as unknown as MapIterator<Field>;
  }

  [Symbol.iterator](): MapIterator<[string, Field]> {
    return this.entries();
  }

  forEach(cb: (value: Field, key: string, map: ReadonlyMap<string, Field>) => void, thisArg?: unknown): void {
    for (let p = this.lo; p < this.hi; p++) cb.call(thisArg, this.line.field(p), this.line.key(p), this);
  }
}

/** Records of at least this many fields are kept in a line when a Join extends them. */
const LINE_MIN = 32;

/** The fields of r that are not settled in the mode in force (settled): from the line's counts at once, else one by one. */
function openCount(r: Rec): number {
  if (r.fields instanceof FieldView) {
    const v = r.fields;
    return v.count(v.line.open) - (keepFills ? v.count(v.line.filled) : 0);
  }
  let n = 0;
  for (const f of r.fields.values()) {
    tick();
    if (!settled(f)) n++;
  }
  return n;
}

/** Whether r has a field that is not optional (Falsy). */
function hasRequired(r: Rec): boolean {
  if (r.fields instanceof FieldView) return r.fields.count(r.fields.line.required) > 0;
  for (const f of r.fields.values()) {
    tick();
    if (!f.optional) return true;
  }
  return false;
}

/**
 * joinRec(a, b) when b adds keys after a's and changes none of a's fields: a
 * key of a that b lacks is settled and b's rest is never; a key of both gives
 * back a's field. The fields are a's line, extended. Null when this is not so.
 */
function joinRecAfter(a: Rec, b: Rec): Rec | null {
  if (!isNever(b.rest)) return null;
  const av = a.fields instanceof FieldView ? a.fields : null;
  if (av !== null ? av.hi !== av.line.hi : a.fields.size < LINE_MIN) return null;
  let sharedOpen = 0;
  const add: [string, Field][] = [];
  for (const [k, fb] of b.fields) {
    tick();
    const fa = a.fields.get(k);
    if (fa === undefined) {
      // A line holds a key once: a key it holds outside a's places cannot be added.
      if (av !== null && av.line.index.has(k)) return null;
      add.push([k, oneSide(fb, a.rest)]);
      continue;
    }
    // joinField(fa, fb) is fa when it has no description and no fill, and the Join of the types is fa's.
    if (fa.desc !== undefined || fa.fill !== undefined || fb.fill !== undefined || (!fa.optional && fb.optional)) return null;
    if (join(fa.type, fb.type) !== fa.type) return null;
    if (!settled(fa)) sharedOpen++;
  }
  if (openCount(a) !== sharedOpen) return null;
  const rest = join(a.rest, b.rest);
  let fields: FieldView;
  if (add.length === 0) fields = av ?? FieldView.of(a.fields);
  else {
    // A test above, or in measuring the fields added, may run a host's signal getter, whose Join can extend the
    // line: then the general Join. So the measures are made before the line is read again, and no test stands
    // between that read and the change of the line.
    const ms = add.map(([k, f]) => measure(k, f));
    if (av !== null && av.hi !== av.line.hi) return null;
    const base = av ?? FieldView.of(a.fields);
    base.line.pushBack(add, ms);
    fields = new FieldView(base.line, base.lo, base.line.hi);
  }
  const out: Rec = { fields, rest };
  closableJoin(a, b, out);
  return out;
}

/**
 * joinRec(a, b) when a adds keys before b's: b has none of a's keys, every
 * field of b is settled, and a's rest is never. The fields are b's line,
 * extended at its front. Null when this is not so.
 */
function joinRecBefore(a: Rec, b: Rec): Rec | null {
  if (!isNever(a.rest)) return null;
  const bv = b.fields instanceof FieldView ? b.fields : null;
  if (bv !== null ? bv.lo !== bv.line.lo : b.fields.size < LINE_MIN) return null;
  for (const k of a.fields.keys()) {
    tick();
    // A line holds a key once: b's line must not hold it at all.
    if (bv !== null ? bv.line.index.has(k) : b.fields.has(k)) return null;
  }
  if (openCount(b) !== 0) return null;
  const add: [string, Field][] = [];
  for (const [k, fa] of a.fields) {
    tick();
    add.push([k, oneSide(fa, b.rest)]);
  }
  const rest = join(a.rest, b.rest);
  // As in joinRecAfter: a Join run by a test above, or in measuring the fields added, may have extended the
  // line at its front.
  const ms = add.map(([k, f]) => measure(k, f));
  if (bv !== null && bv.lo !== bv.line.lo) return null;
  const base = bv ?? FieldView.of(b.fields);
  base.line.pushFront(add, ms);
  const out: Rec = { fields: new FieldView(base.line, base.line.lo, base.hi), rest };
  closableJoin(a, b, out);
  return out;
}

function joinStr(a: "string" | ReadonlySet<string> | undefined, b: "string" | ReadonlySet<string> | undefined): "string" | ReadonlySet<string> | undefined {
  if (a === undefined) return b;
  if (b === undefined) return a;
  if (a === "string" || b === "string") return "string";
  return unionLits(a, b);
}

/** The strings of a literal set held by LitSets: each string once, with its place. */
class Lineage {
  readonly items: string[] = [];
  readonly index = new Map<string, number>();
  /** sizes[i]: the size of the first i items as a literal set (05 20.7), so a set of the lineage has its size at once. */
  readonly sizes: number[] = [0];
  /** The least strings of the first `size` items, as leastLits keeps them: the last asked for. */
  least: { size: number; items: readonly string[] } | null = null;

  push(x: string): void {
    if (this.index.has(x)) return;
    this.index.set(x, this.items.length);
    this.items.push(x);
    this.sizes.push(this.sizes[this.sizes.length - 1] + 1 + textSize(x));
  }
}

/**
 * A literal set that shares its strings with the set it was made from. A
 * set is a prefix of a lineage and never changes; the union that extends the
 * newest set of a lineage appends to the lineage in place, so a chain such as
 * `x ?? "a0" ?? "a1" ...` holds the n literal sets of its n nodes in space
 * and time n, not n² (05 20.7: no work grows with the expansion of a type).
 * Its order is the order of `new Set([...a, ...b])`.
 */
export class LitSet implements ReadonlySet<string> {
  readonly #line: Lineage;
  readonly size: number;

  constructor(line: Lineage, size: number) {
    this.#line = line;
    this.size = size;
  }

  has(x: string): boolean {
    const i = this.#line.index.get(x);
    return i !== undefined && i < this.size;
  }

  values(): SetIterator<string> {
    const items = this.#line.items;
    const n = this.size;
    return (function* () {
      for (let i = 0; i < n; i++) yield items[i];
    })() as unknown as SetIterator<string>;
  }

  keys(): SetIterator<string> {
    return this.values();
  }

  entries(): SetIterator<[string, string]> {
    const items = this.#line.items;
    const n = this.size;
    return (function* (): Generator<[string, string]> {
      for (let i = 0; i < n; i++) yield [items[i], items[i]];
    })() as unknown as SetIterator<[string, string]>;
  }

  [Symbol.iterator](): SetIterator<string> {
    return this.values();
  }

  forEach(cb: (value: string, value2: string, set: ReadonlySet<string>) => void, thisArg?: unknown): void {
    const items = this.#line.items;
    for (let i = 0; i < this.size; i++) cb.call(thisArg, items[i], items[i], this);
  }

  /**
   * The `keep` least strings of this set in order (leastLits). The lineage
   * keeps the last answer, and a larger set of it starts from that, so the
   * sets of a chain printed in turn cost the strings each one adds.
   */
  least(keep: number): readonly string[] {
    const line = this.#line;
    const c = line.least;
    const from = c !== null && c.size <= this.size ? c : { size: 0, items: [] };
    if (from.size === this.size) return from.items;
    const out = from.items.slice();
    for (let i = from.size; i < this.size; i++) {
      tick();
      keepLeast(out, line.items[i], keep);
    }
    line.least = { size: this.size, items: out };
    return out;
  }

  /** The lineage when this set is its newest: a union may append to it. */
  tip(): Lineage | null {
    return this.size === this.#line.items.length ? this.#line : null;
  }

  /** Its size as a literal set (05 20.7): 1 for each string, plus the string's size. */
  typeSize(): number {
    return this.#line.sizes[this.size];
  }
}

/** The strings taken out of one base set by LitMinus sets, each once, in the order they were taken. */
class GoneLine {
  readonly items: string[] = [];
  readonly index = new Map<string, number>();
  /** sizes[i]: the size of the first i items as a literal set (05 20.7). */
  readonly sizes: number[] = [0];

  push(x: string): void {
    this.index.set(x, this.items.length);
    this.items.push(x);
    this.sizes.push(this.sizes[this.sizes.length - 1] + 1 + textSize(x));
  }
}

/** Below this many strings, a literal set less some strings is a set of its own: a copy costs little. */
const MINUS_MIN = 64;

/**
 * A literal set less some of its strings, sharing the strings of the set it
 * was made from: its base, less the first `count` strings of a GoneLine. A
 * set never changes; a `without` that takes strings out of the newest set of
 * a line appends to the line in place. So a chain such as `s is "a0" ? 0 : s
 * is "a1" ? 1 : ...` over a set of n strings holds the sets of its k links in
 * space n + k, not n × k. Its order is the base's, less the strings taken out:
 * the order of `new Set([...base].filter(...))`.
 */
export class LitMinus implements ReadonlySet<string> {
  readonly base: ReadonlySet<string>;
  readonly #gone: GoneLine;
  readonly #count: number;
  readonly size: number;

  constructor(base: ReadonlySet<string>, gone: GoneLine, count: number) {
    this.base = base;
    this.#gone = gone;
    this.#count = count;
    this.size = base.size - count;
  }

  /** Whether x is one of the strings taken out. */
  gone(x: string): boolean {
    const i = this.#gone.index.get(x);
    return i !== undefined && i < this.#count;
  }

  /** The number of strings taken out of the base. */
  get count(): number {
    return this.#count;
  }

  has(x: string): boolean {
    return this.base.has(x) && !this.gone(x);
  }

  values(): SetIterator<string> {
    const base = this.base;
    const self = this;
    // A string taken out is a turn of the loop that yields nothing: the deadline is tested there (05 20.8). The
    // line may grow while the loop runs, by a host's code at that test, past this set's count only.
    return (function* () {
      for (const x of base) {
        if (!self.gone(x)) yield x;
        else tick();
      }
    })() as unknown as SetIterator<string>;
  }

  keys(): SetIterator<string> {
    return this.values();
  }

  entries(): SetIterator<[string, string]> {
    const it = this.values();
    return (function* (): Generator<[string, string]> {
      for (const x of it) yield [x, x];
    })() as unknown as SetIterator<[string, string]>;
  }

  [Symbol.iterator](): SetIterator<string> {
    return this.values();
  }

  forEach(cb: (value: string, value2: string, set: ReadonlySet<string>) => void, thisArg?: unknown): void {
    for (const x of this.values()) cb.call(thisArg, x, x, this);
  }

  /** The line when this set is its newest: a `without` may append to it. */
  tip(): GoneLine | null {
    return this.#count === this.#gone.items.length ? this.#gone : null;
  }

  /** The strings taken out, in order. */
  goneItems(): readonly string[] {
    return this.#gone.items.slice(0, this.#count);
  }

  /** Its size as a literal set (05 20.7): the base's, less that of the strings taken out. */
  typeSize(): number {
    return litSetSize(this.base) - this.#gone.sizes[this.#count];
  }
}

/**
 * The literal set s less the strings of `out`, each of which s has, given in
 * no particular order and each once. The order of what is left is s's. A
 * large set is a LitMinus that shares s's strings; a small one, or one that
 * loses most of its strings, a Set of its own.
 */
function litWithout(s: ReadonlySet<string>, out: readonly string[]): ReadonlySet<string> {
  if (out.length === 0) return s;
  // A LitMinus has no more strings taken out than left, so a loop over it costs at most twice its size.
  const taken = s instanceof LitMinus ? s.count : 0;
  if (s.size < MINUS_MIN || out.length * 2 > s.size || taken + out.length > s.size - out.length) {
    const gone = new Set(out);
    ticks(s.size);
    const left: string[] = [];
    for (const x of s) if (!gone.has(x)) left.push(x);
    return new Set(left);
  }
  // A test of the check deadline can run a host's code (a signal's getter), which can append to the line s shares:
  // so no test stands between the read of the tip below and the appends.
  if (s instanceof LitMinus) {
    // The test stands for the copy below, when there is one.
    ticks(taken);
    let line = s.tip();
    if (line === null) {
      line = new GoneLine();
      for (const x of s.goneItems()) line.push(x);
    }
    for (const x of out) line.push(x);
    return new LitMinus(s.base, line, line.items.length);
  }
  const line = new GoneLine();
  for (const x of out) line.push(x);
  return new LitMinus(s, line, out.length);
}

const litSizeMemo = new WeakMap<ReadonlySet<string>, number>();

/** The size of a literal set (05 20.7): for each string, 1 plus the size of the string (02 4). */
export function litSetSize(s: ReadonlySet<string>): number {
  if (s instanceof LitSet || s instanceof TagSet || s instanceof LitMinus) return s.typeSize();
  let n = litSizeMemo.get(s);
  if (n !== undefined) return n;
  n = s.size;
  for (const x of s) {
    tick();
    if (x.length >= 64) n += textSize(x);
  }
  litSizeMemo.set(s, n);
  return n;
}

/** The size of names as a type's parts (05 20.7): for each, 1 plus the size of the name as a string. */
function namesSize(names: Iterable<string>): number {
  let n = 0;
  for (const x of names) n += 1 + textSize(x);
  return n;
}

/** The union of two literal sets: the strings of a, then those of b not in a. */
export function unionLits(a: ReadonlySet<string>, b: ReadonlySet<string>): ReadonlySet<string> {
  // A test of the check deadline can run a host's code (a signal's getter),
  // and that code can extend the line a shares. So the strings b adds are
  // found first, and nothing tests the deadline between the last read of
  // the line and the appends to it.
  const adds: string[] = [];
  for (const x of b) {
    tick();
    if (!a.has(x)) adds.push(x);
  }
  // b adds nothing: the set is a's strings, in a's order.
  if (adds.length === 0) return a;
  // The copy of a below has no test of its own: this one stands for it.
  if (!(a instanceof LitSet) || a.tip() === null) ticks(a.size);
  let line = a instanceof LitSet ? a.tip() : null;
  if (line === null) {
    line = new Lineage();
    for (const x of a) line.push(x);
  }
  for (const x of adds) line.push(x);
  return new LitSet(line, line.items.length);
}

function closableJoin(a: Rec, b: Rec, out: Rec): void {
  // f01 3.6 item 8: a Join of two records is closable when one is closable and the other closable or exact.
  if ((a.closable && (b.closable || isNever(b.rest))) || (b.closable && isNever(a.rest))) out.closable = true;
}

function joinRec(a: Rec, b: Rec): Rec {
  const fast = joinRecAfter(a, b) ?? joinRecBefore(a, b);
  if (fast !== null) return fast;
  const fields = new Map<string, Field>();
  for (const [k, fa] of a.fields) {
    tick();
    const fb = b.fields.get(k);
    if (fb !== undefined) fields.set(k, joinField(fa, fb));
    else fields.set(k, oneSide(fa, b.rest));
  }
  for (const [k, fb] of b.fields) {
    tick();
    if (a.fields.has(k)) continue;
    fields.set(k, oneSide(fb, a.rest));
  }
  const out: Rec = { fields, rest: join(a.rest, b.rest) };
  closableJoin(a, b, out);
  return out;
}

const joinMemo = new WeakMap<object, WeakMap<object, Type>>();

/**
 * Join(A, B) (4.1, f05 4.1). With a reference anywhere in either, the rule of
 * f17 12.5 item 4, as one computation, or as a part of the one in progress.
 */
export function join(a: Type, b: Type): Type {
  tick();
  if (isAny(a) || isAny(b)) return ANY;
  // f16 11.4: the Join of a type with itself builds its records anew, with no descriptions.
  if (a === b && !hasDesc(a)) return a;
  if (hasRefDeep(a) || hasRefDeep(b)) return compute((c) => joinG(c, a, b));
  // A type is held with shared parts: the Join of two is kept, so joining
  // two records that share parts does no work twice (05 20.7: no work grows with the expansion of a type).
  // The Joins of a mapping keep fills, so they are not kept with a program's.
  if ((a.list || a.map) && (b.list || b.map) && !keepFills) {
    let m = joinMemo.get(a);
    const hit = m?.get(b);
    if (hit !== undefined) return hit;
    const out = join0(a, b);
    if (m === undefined) joinMemo.set(a, (m = new WeakMap()));
    m.set(b, out);
    return out;
  }
  return join0(a, b);
}

function join0(a: Alts, b: Alts): Type {
  const out: Mutable = {};
  if (a.null || b.null) out.null = true;
  if (a.bool || b.bool) out.bool = true;
  if (a.num || b.num) out.num = a.num === "float" || b.num === "float" ? "float" : "int";
  const s = joinStr(a.str, b.str);
  if (s !== undefined) out.str = s;
  if (a.list && b.list) out.list = join(a.list, b.list);
  else if (a.list || b.list) out.list = a.list ?? b.list;
  if (a.map && b.map) {
    // f05 4.1: a union survives only beside one the same by structure; else the record Join of the flats.
    if ((a.union || b.union) && sameMapAlt(a, b)) {
      out.map = a.map;
      out.union = a.union;
    } else out.map = joinRec(a.map, b.map);
  } else if (a.map) {
    out.map = a.map;
    if (a.union) out.union = a.union;
  } else if (b.map) {
    out.map = b.map;
    if (b.union) out.union = b.union;
  }
  if (a.opaque || b.opaque) out.opaque = new Set([...(a.opaque ?? []), ...(b.opaque ?? [])]);
  return out;
}

/** null and no other alternative (f17 12.5 item 4 step 2). */
function nullAlone(t: Alts): boolean {
  return t.null === true && t.refs === undefined && kindsOf(t).size === 0;
}

/** Where step 8 of a Join decided it: the two types with the references unfolded that it unfolded (f17 12.5 item 9). */
interface Step8 {
  a?: Alts;
  b?: Alts;
}

/** Join with references (f17 12.5 item 4), in its steps. `s8`, for the Join of a Unite: set when step 8 decides it. */
function* joinG(c: Comp, a: Type, b: Type, s8?: Step8): G<Type> {
  // 1.
  if (isAny(a) || isAny(b)) return ANY;
  if (a === b && !hasDesc(a)) return a;
  if (isNever(a)) return b;
  if (isNever(b)) return a;
  if (!hasRefDeep(a) && !hasRefDeep(b)) return join(a, b);
  if (a.refs === undefined && b.refs === undefined) return (yield join0G(c, a, b, undefined)) as Type;
  // 2.
  if (nullAlone(a)) return withNull(b);
  if (nullAlone(b)) return withNull(a);
  // 3.
  if (hasIncomplete(a) || hasIncomplete(b)) return (yield join0G(c, withoutRefs(a), withoutRefs(b), refsUnion(a.refs, b.refs))) as Type;
  // 4.
  if (c.tid(a) === c.tid(b)) return a;
  // 5. No rule: no definition is `any` (f17 12.2 item 9, R413), so no unfolding is. The test below is a guard only.
  const ua = unfold(a);
  const ub = unfold(b);
  if (isAny(ua) || isAny(ub)) return ANY;
  // 6.
  if ((yield fitsG(c, a, b)) === 1) return b;
  if ((yield fitsG(c, b, a)) === 1) return a;
  // 7.
  const key = c.pair(a, b);
  if (c.joinOn.has(key)) return ANY;
  // 8.
  c.enter();
  c.joinOn.add(key);
  const ka = kindsOf(ua);
  const kb = kindsOf(ub);
  const a2 = unfoldSome(a, (r) => !(b.refs ?? []).includes(r) && r.def !== undefined && shares(kindsOf(r.def), kb));
  const b2 = unfoldSome(b, (r) => !(a.refs ?? []).includes(r) && r.def !== undefined && shares(kindsOf(r.def), ka));
  let out: Type;
  if (isAny(a2) || isAny(b2)) out = ANY;
  else {
    if (s8 !== undefined) {
      s8.a = a2;
      s8.b = b2;
    }
    out = (yield join0G(c, withoutRefs(a2), withoutRefs(b2), refsUnion(a2.refs, b2.refs))) as Type;
  }
  c.joinOn.delete(key);
  return out;
}

/** Core's Join of two types with no reference among their alternatives, parts by joinG; `refs` beside the result. */
function* join0G(c: Comp, a: Alts, b: Alts, refs: readonly Ref[] | undefined): G<Type> {
  const out: Mutable = {};
  if (a.null || b.null) out.null = true;
  if (a.bool || b.bool) out.bool = true;
  if (a.num || b.num) out.num = a.num === "float" || b.num === "float" ? "float" : "int";
  const s = joinStr(a.str, b.str);
  if (s !== undefined) out.str = s;
  // f17 12.5 item 6: the list's elements, then the map alternatives.
  if (a.list && b.list) out.list = (yield joinG(c, a.list, b.list)) as Type;
  else if (a.list || b.list) out.list = a.list ?? b.list;
  if (a.map && b.map) {
    if ((a.union || b.union) && (yield sameMapAltG(c, a, b))) {
      out.map = a.map;
      out.union = a.union;
    } else out.map = (yield joinRecG(c, a.map, b.map)) as Rec;
  } else if (a.map) {
    out.map = a.map;
    if (a.union) out.union = a.union;
  } else if (b.map) {
    out.map = b.map;
    if (b.union) out.union = b.union;
  }
  if (a.opaque || b.opaque) out.opaque = new Set([...(a.opaque ?? []), ...(b.opaque ?? [])]);
  if (refs !== undefined && refs.length > 0) out.refs = refs;
  return out;
}

/** The Join of two records: the keys of both in code point order, then the rests (f17 12.5 item 6). */
function* joinRecG(c: Comp, a: Rec, b: Rec): G<Rec> {
  const fields = new Map<string, Field>();
  const keys = [...new Set([...sortedKeys(a), ...sortedKeys(b)])].sort(compareText);
  ticks(keys.length);
  for (const k of keys) {
    tick();
    const fa = a.fields.get(k);
    const fb = b.fields.get(k);
    if (fa !== undefined && fb !== undefined) {
      const type = (yield joinG(c, fa.type, fb.type)) as Type;
      if (!keepFills || (fa.fill === undefined && fb.fill === undefined)) fields.set(k, { type, optional: fa.optional || fb.optional });
      else {
        const fill = fa.fill === undefined ? fb.fill! : fb.fill === undefined ? fa.fill : ((yield joinG(c, fa.fill, fb.fill)) as Type);
        const base = (yield joinG(c, fa.base ?? fa.type, fb.base ?? fb.type)) as Type;
        fields.set(k, { type, optional: false, base, fill });
      }
    } else {
      const f = (fa ?? fb)!;
      const rest = fa !== undefined ? b.rest : a.rest;
      const type = isNever(rest) ? f.type : ((yield joinG(c, f.type, rest)) as Type);
      if (!keepFills || f.fill === undefined) fields.set(k, { type, optional: true });
      else fields.set(k, { type, optional: false, base: isNever(rest) ? f.base! : ((yield joinG(c, f.base!, rest)) as Type), fill: f.fill });
    }
  }
  const out: Rec = { fields, rest: (yield joinG(c, a.rest, b.rest)) as Type };
  closableJoin(a, b, out);
  return out;
}

/** The Join of many types; literal sets are merged in one pass (05 20.7: building a type is at most n log n). */
export function joinAll(ts: Type[]): Type {
  const acc = new TypeAcc();
  for (const x of ts) acc.add(x);
  return acc.type();
}

/**
 * An accumulating Join (05 20.7, n log n in the values joined): the literal sets go into one mutable
 * set, so joining n types is at most n log n, and the size of the Join so far
 * is known at any time without building it. A type with a reference among its
 * alternatives is joined as it comes, each Join one computation (f17 12.5 item 4).
 */
export class TypeAcc {
  private other: Alts = NEVER;
  private readonly lits = new Set<string>();
  /** The sum of the sizes of the strings in `lits` (02 4), which their size as a literal set adds to their count (05 20.7). */
  private litText = 0;
  private str = false;
  private anyType = false;

  /**
   * Join t into the types gathered so far. `left`: t is the left operand of
   * the Join, as a branch before the branches already gathered is (f17 12.5
   * item 4: with references, the order of a Join decides which of two names
   * of one structure it gives).
   */
  add(t: Type, left = false): void {
    if (isAny(t)) {
      this.anyType = true;
      return;
    }
    if (this.anyType) return;
    if (t.refs !== undefined || this.other.refs !== undefined) {
      this.flush();
      const j = left ? join(t, this.other) : join(this.other, t);
      if (isAny(j)) this.anyType = true;
      else this.other = j;
      return;
    }
    if (t.str !== undefined) {
      if (t.str === "string") this.str = true;
      else if (!this.str) {
        const lits = this.lits;
        for (const x of t.str) {
          tick();
          if (x.length < 64) lits.add(x);
          else if (!lits.has(x)) {
            lits.add(x);
            this.litText += textSize(x);
          }
        }
      }
    }
    if (t.null || t.bool || t.num || t.list || t.map || (t.opaque && t.opaque.size > 0)) {
      const { str: _, ...rest } = t;
      const j = left ? join(rest, this.other) : join(this.other, rest);
      if (isAny(j)) this.anyType = true;
      else this.other = j;
    }
  }

  /** Join the strings gathered so far into the rest. */
  private flush(): void {
    if (!this.str && this.lits.size === 0) return;
    const s: Alts = { str: this.str ? "string" : this.litSet() };
    this.str = false;
    this.lits.clear();
    this.litText = 0;
    const j = join(this.other, s);
    if (isAny(j)) this.anyType = true;
    else this.other = j;
  }

  /** A copy of the strings gathered, with its size as a literal set already known. */
  private litSet(): ReadonlySet<string> {
    ticks(this.lits.size);
    const s = new Set(this.lits);
    litSizeMemo.set(s, s.size + this.litText);
    return s;
  }

  size(): number {
    if (this.anyType) return 1;
    const sum = altSum(this.other) + (this.str ? 1 : this.lits.size + this.litText);
    return sum === 0 ? 1 : Math.min(sum, SIZE_LIMIT + 1);
  }

  type(): Type {
    if (this.anyType) return ANY;
    if (!this.str && this.lits.size === 0) return this.other;
    if (this.other.refs !== undefined) {
      this.flush();
      return this.anyType ? ANY : this.other;
    }
    return { ...this.other, str: this.str ? "string" : this.litSet() };
  }
}

// ---- Size (05 20.7) ----------------------------------------------------------------

/** The limit on the size of a type (05 20.7). */
export const SIZE_LIMIT = 100_000;
const sizeMemo = new WeakMap<object, number>();

function sat(n: number): number {
  return n > SIZE_LIMIT ? SIZE_LIMIT + 1 : n;
}

/**
 * The sum of the sizes of a type's alternatives. Text counts (05 20.7, R422):
 * a string of a literal set, an opaque type's name and a reference's name
 * (f17 12.6 item 2) each add 1 plus their size as a string. A type variable of
 * a printed signature, an opaque name that starts with U+FFFF, counts 1.
 */
function altSum(t: Alts): number {
  const m = sizeMemo.get(t);
  if (m !== undefined) return m;
  let n = 0;
  if (t.null) n++;
  if (t.bool) n++;
  if (t.num) n++;
  if (t.str) n += t.str === "string" ? 1 : litSetSize(t.str);
  if (t.opaque) for (const x of t.opaque) n += x.charCodeAt(0) === 0xffff ? 1 : 1 + textSize(x);
  if (t.refs) n += namesSize(t.refs.map((r) => r.name));
  if (t.list) n = sat(n + 1 + typeSize(t.list));
  const tk = t.union !== undefined ? takenMemo.get(t.union) : undefined;
  if (tk) n = sat(n + tk.size);
  else if (t.union) for (const v of t.union.variants) {
    tick();
    n = sat(n + recSize(v));
  }
  else if (t.map) n = sat(n + recSize(t.map));
  n = sat(n);
  sizeMemo.set(t, n);
  return n;
}

function recSize(r: Rec): number {
  const m = sizeMemo.get(r);
  if (m !== undefined) return m;
  let n = 1 + (isNever(r.rest) ? 0 : typeSize(r.rest));
  if (r.fields instanceof FieldView) {
    // Each part is at most SIZE_LIMIT + 1, so the sum saturates as the sum field by field does.
    n = sat(n + r.fields.count(r.fields.line.size));
    sizeMemo.set(r, n);
    return n;
  }
  for (const [k, f] of r.fields) {
    tick();
    n = sat(n + textSize(k) + (f.desc !== undefined ? textSize(f.desc) : 0) + typeSize(f.type));
    if (n > SIZE_LIMIT) break;
  }
  n = sat(n);
  sizeMemo.set(r, n);
  return n;
}

/** The size of a type (05 20.7), saturating at SIZE_LIMIT + 1. Shared parts are counted once each time they stand, never expanded. */
export function typeSize(t: Type): number {
  if (isAny(t)) return 1;
  const n = altSum(t);
  return n === 0 ? 1 : n;
}

// ---- Fits (4.2) -----------------------------------------------------------------

/** 0: does not fit. 1: fits. 2: fits, and the fit used any. */
export type Fit = 0 | 1 | 2;

function both(a: Fit, b: Fit): Fit {
  if (a === 0 || b === 0) return 0;
  return a === 2 || b === 2 ? 2 : 1;
}

const fitsMemo = new WeakMap<object, WeakMap<object, Fit>>();

/**
 * Fits(S, T) (4.2, f05 4.2). With a reference anywhere in either, the rule of
 * f17 12.5 item 3, as one computation, or as a part of the one in progress.
 */
export function fits(s: Type, t: Type): Fit {
  tick();
  if (isAny(t)) return 1;
  if (isAny(s)) return 2;
  if (hasRefDeep(s) || hasRefDeep(t)) return compute((c) => fitsG(c, s, t));
  if (s === t && !hasAny(s)) return 1;
  if ((s.list || s.map) && (t.list || t.map)) {
    let m = fitsMemo.get(s);
    const hit = m?.get(t);
    if (hit !== undefined) return hit;
    const out = fits0(s, t);
    if (m === undefined) fitsMemo.set(s, (m = new WeakMap()));
    m.set(t, out);
    return out;
  }
  return fits0(s, t);
}

function fits0(s: Alts, t: Alts): Fit {
  if (isNever(s)) return 1;
  let r: Fit = 1;
  if (s.null && !t.null) return 0;
  if (s.bool && !t.bool) return 0;
  if (s.num) {
    if (!t.num) return 0;
    if (s.num === "float" && t.num === "int") return 0;
  }
  if (s.str) {
    if (!t.str) return 0;
    if (s.str === "string") {
      if (t.str !== "string") return 0;
    } else if (t.str !== "string") {
      const ts = t.str;
      for (const x of s.str) {
        tick();
        if (!ts.has(x)) return 0;
      }
    }
  }
  if (s.list) {
    if (!t.list) return 0;
    r = both(r, fits(s.list, t.list));
    if (r === 0) return 0;
  }
  if (s.opaque) {
    for (const n of s.opaque) if (!t.opaque || !t.opaque.has(n)) return 0;
  }
  if (s.map) {
    if (!t.map) return 0;
    // f05 4.2: each variant of S fits some variant of T; it uses any only when it fits none without.
    const tv = variantsOf(t);
    const sv0 = variantsOf(s);
    const owners = t.union !== undefined && sv0.length > 2 && tv.length > 2 ? ownersOf(t.union) : null;
    for (const sv of sv0) {
      let best: Fit = 0;
      const cands = owners === null ? tv : (tagCandidates(sv, t.union!.tag, owners) ?? tv);
      for (const v of cands) {
        tick();
        const f = fitsRec(sv, v);
        if (f === 1) {
          best = 1;
          break;
        }
        if (f === 2) best = 2;
      }
      if (best === 0) return 0;
      r = both(r, best);
    }
  }
  return r;
}

function fitsRec(s: Rec, t: Rec): Fit {
  let r: Fit = 1;
  for (const [k, tf] of t.fields) {
    tick();
    const sf = s.fields.get(k);
    if (sf !== undefined) {
      if (sf.optional && !tf.optional) return 0;
      r = both(r, fits(sf.type, tf.type));
    } else {
      if (!tf.optional) return 0;
      r = both(r, fits(s.rest, tf.type));
    }
    if (r === 0) return 0;
  }
  for (const [k, sf] of s.fields) {
    tick();
    if (t.fields.has(k)) continue;
    r = both(r, fits(sf.type, t.rest));
    if (r === 0) return 0;
  }
  return both(r, fits(s.rest, t.rest));
}

/** Fits with references (f17 12.5 item 3), in its steps. */
function* fitsG(c: Comp, s: Type, t: Type): G<Fit> {
  // 1.
  if (isAny(t)) return 1;
  if (isAny(s)) return 2;
  if (isNever(s)) return 1;
  if (!hasRefDeep(s) && !hasRefDeep(t)) return fits(s, t);
  // 2.
  let ss: Alts = s;
  if (s.refs !== undefined && t.refs !== undefined) {
    const tr = t.refs;
    const keep = s.refs.filter((r) => !tr.includes(r));
    if (keep.length !== s.refs.length) {
      ss = withRefs(s, keep);
      if (isNever(ss)) return 1;
    }
  }
  if (ss.refs === undefined && t.refs === undefined) return (yield fitsAltsG(c, ss, t)) as Fit;
  // 3. and 4.
  const key = c.pair(ss, t);
  if (c.fitsOn.has(key)) return 1;
  if (c.fitsFailed.has(key)) return 0;
  // 5.
  c.enter();
  c.fitsOn.add(key);
  // 6.
  const us = unfold(ss);
  const ut = unfold(t);
  let r: Fit;
  if (isAny(ut)) r = 1;
  else if (isAny(us)) r = 2;
  else r = (yield fitsAltsG(c, us, ut)) as Fit;
  c.fitsOn.delete(key);
  if (r === 0) c.fitsFailed.add(key);
  return r;
}

/**
 * Core's rule (4.2, f05 4.2) for two types with no reference among their
 * alternatives, parts by fitsG, in the order of f17 12.5 item 6: bool,
 * number, string, list, map, the opaque names, null; it stops at the first
 * alternative that does not fit.
 */
function* fitsAltsG(c: Comp, s: Alts, t: Alts): G<Fit> {
  if (isNever(s)) return 1;
  let r: Fit = 1;
  if (s.bool && !t.bool) return 0;
  if (s.num) {
    if (!t.num) return 0;
    if (s.num === "float" && t.num === "int") return 0;
  }
  if (s.str) {
    if (!t.str) return 0;
    if (s.str === "string") {
      if (t.str !== "string") return 0;
    } else if (t.str !== "string") {
      const ts = t.str;
      for (const x of s.str) {
        tick();
        if (!ts.has(x)) return 0;
      }
    }
  }
  if (s.list) {
    if (!t.list) return 0;
    r = both(r, (yield fitsG(c, s.list, t.list)) as Fit);
    if (r === 0) return 0;
  }
  if (s.map) {
    if (!t.map) return 0;
    const tv = variantsPrinted(t);
    for (const sv of variantsPrinted(s)) {
      let best: Fit = 0;
      for (const v of tv) {
        const f = (yield fitsRecG(c, sv, v)) as Fit;
        if (f === 1) {
          best = 1;
          break;
        }
        if (f === 2) best = 2;
      }
      if (best === 0) return 0;
      r = both(r, best);
    }
  }
  if (s.opaque) {
    for (const n of [...s.opaque].sort(compareText)) if (!t.opaque || !t.opaque.has(n)) return 0;
  }
  if (s.null && !t.null) return 0;
  return r;
}

/** Two records (f17 12.5 item 6): T's fields in key order, the mark before the type; S's other fields against T's rest; the rests. */
function* fitsRecG(c: Comp, s: Rec, t: Rec): G<Fit> {
  let r: Fit = 1;
  for (const k of sortedKeys(t)) {
    tick();
    const tf = t.fields.get(k)!;
    const sf = s.fields.get(k);
    if (sf !== undefined) {
      if (sf.optional && !tf.optional) return 0;
      r = both(r, (yield fitsG(c, sf.type, tf.type)) as Fit);
    } else {
      if (!tf.optional) return 0;
      r = both(r, (yield fitsG(c, s.rest, tf.type)) as Fit);
    }
    if (r === 0) return 0;
  }
  for (const k of sortedKeys(s)) {
    tick();
    if (t.fields.has(k)) continue;
    r = both(r, (yield fitsG(c, s.fields.get(k)!.type, t.rest)) as Fit);
    if (r === 0) return 0;
  }
  return both(r, (yield fitsG(c, s.rest, t.rest)) as Fit);
}

// ---- Merge (4.3) ----------------------------------------------------------------

export function merge(r: Rec, m: Rec | AnyType): Rec {
  if ("any" in m && m.any === true) {
    const fields = new Map<string, Field>();
    ticks(r.fields.size);
    for (const [k, f] of r.fields) fields.set(k, { type: ANY, optional: f.optional });
    return { fields, rest: ANY };
  }
  const mm = m as Rec;
  const fields = new Map<string, Field>();
  for (const [k, rf] of r.fields) {
    tick();
    if (mm.fields.has(k)) continue;
    fields.set(k, isNever(mm.rest) ? rf : { type: join(rf.type, mm.rest), optional: rf.optional });
  }
  for (const [k, mf] of mm.fields) {
    tick();
    if (!mf.optional) {
      // f16 11.4: a required field of the right operand is given by it alone, with its description.
      const f: Field = { type: mf.type, optional: false };
      if (mf.desc !== undefined) f.desc = mf.desc;
      fields.set(k, f);
      continue;
    }
    const rf = r.fields.get(k);
    const rt = rf !== undefined ? rf.type : r.rest;
    const f: Field = { type: join(mf.type, rt), optional: !(rf !== undefined && !rf.optional) };
    // f16 11.4: an optional field of the right operand that the left does not list, beside a left rest of never,
    // comes from one source and keeps its description.
    if (rf === undefined && isNever(r.rest) && mf.desc !== undefined) f.desc = mf.desc;
    fields.set(k, f);
  }
  return { fields, rest: join(r.rest, mm.rest) };
}

/**
 * merge(r, m) for a record m with a rest of never, written into `fields`,
 * the fields of r in a map that no other type holds. It gives the rest of
 * the result. The fields, their order and their types are merge's: a field
 * of m is deleted and set again, so it stands after the fields of r that m
 * does not give. The work is the count of m's fields, so a map literal of
 * many spreads does not copy its fields at each one.
 */
export function mergeInto(fields: Map<string, Field>, rest: Type, mm: Rec): Type {
  for (const [k, mf] of mm.fields) {
    tick();
    let f: Field;
    if (!mf.optional) {
      f = { type: mf.type, optional: false };
      if (mf.desc !== undefined) f.desc = mf.desc;
    } else {
      const rf = fields.get(k);
      const rt = rf !== undefined ? rf.type : rest;
      f = { type: join(mf.type, rt), optional: !(rf !== undefined && !rf.optional) };
      if (rf === undefined && isNever(rest) && mf.desc !== undefined) f.desc = mf.desc;
    }
    fields.delete(k);
    fields.set(k, f);
  }
  return join(rest, mm.rest);
}

// ---- Truthy and Falsy (4.4) -----------------------------------------------------

/** f17 12.5 item 8: a definition that Truthy leaves as it is: no null, no "", no never[], no record that can be empty. */
function truthyKeeps(d: Type): boolean {
  if (isAny(d)) return false;
  if (d.null) return false;
  if (d.str !== undefined && d.str !== "string" && d.str.has("")) return false;
  if (d.list !== undefined && isNever(d.list)) return false;
  if (d.map !== undefined && variantsOf(d).some((v) => [...v.fields.values()].every((f) => f.optional))) return false;
  return true;
}

export function truthyPart(t0: Type): Type {
  if (isAny(t0)) return ANY;
  let keep: readonly Ref[] | undefined;
  let t: Type = t0;
  if (t0.refs !== undefined) {
    // f17 12.5 item 8: a reference stays when its definition cannot be falsy; else the rule reads its unfolding.
    t = unfoldSome(t0, (r) => r.def === undefined || !truthyKeeps(r.def));
    if (isAny(t)) return ANY;
    keep = t.refs;
    t = withoutRefs(t);
  }
  const out: Mutable = {};
  if (t.bool) out.bool = true;
  if (t.num) out.num = t.num;
  if (t.str) {
    if (t.str === "string") out.str = "string";
    else if (!t.str.has("")) out.str = t.str;
    else {
      ticks(t.str.size);
      const s = new Set([...t.str].filter((x) => x !== ""));
      if (s.size > 0) out.str = s;
    }
  }
  if (t.list && !isNever(t.list)) out.list = t.list;
  if (t.map && !(t.map.fields.size === 0 && isNever(t.map.rest))) {
    out.map = t.map;
    if (t.union) out.union = t.union;
  }
  if (t.opaque && t.opaque.size > 0) out.opaque = t.opaque;
  if (keep !== undefined) out.refs = keep;
  return out;
}

export function falsyPart(t0: Type): Type {
  // f17 12.5 item 8: Falsy reads the unfolding.
  const t = unfold(t0);
  if (isAny(t)) return ANY;
  const out: Mutable = {};
  if (t.null) out.null = true;
  if (t.bool) out.bool = true;
  if (t.num) out.num = t.num;
  if (t.str && (t.str === "string" || t.str.has(""))) out.str = new Set([""]);
  if (t.list) out.list = NEVER;
  if (t.map && !hasRequired(t.map)) out.map = { fields: new Map(), rest: NEVER };
  return out;
}

// ---- Helpers (4.5) ----------------------------------------------------------------

const nonnullMemo = new WeakMap<object, Type>();
const withNullMemo = new WeakMap<object, Type>();

/**
 * The type without null. f17 12.5 item 8: a reference whose definition has
 * null is unfolded. Kept for a type with no reference among its
 * alternatives, so that a type read twice is one object (a narrowed read is
 * kept by the object it starts from).
 */
export function nonnull(t0: Type): Type {
  if (isAny(t0)) return t0;
  if (t0.refs !== undefined) return nonnull0(t0);
  let m = nonnullMemo.get(t0);
  if (m === undefined) nonnullMemo.set(t0, (m = nonnull0(t0)));
  return m;
}

function nonnull0(t0: Alts): Type {
  let t: Type = t0;
  if (t0.refs !== undefined && t0.refs.some((r) => r.def !== undefined && !isAny(r.def) && r.def.null === true)) {
    t = unfoldSome(t0, (r) => r.def !== undefined && !isAny(r.def) && r.def.null === true);
    if (isAny(t)) return t;
  }
  if (!t.null) return t;
  const { null: _, ...rest } = t;
  return rest;
}

/** The type with null added, as written (f17 12.2 item 5). */
export function withNull(t: Type): Type {
  if (isAny(t)) return t;
  let m = withNullMemo.get(t);
  if (m === undefined) withNullMemo.set(t, (m = { ...t, null: true }));
  return m;
}

/** Whether two literal sets share a string: the smaller is walked. */
function litsMeet(a: ReadonlySet<string>, b: ReadonlySet<string>): boolean {
  const small = a.size <= b.size ? a : b;
  const big = small === a ? b : a;
  for (const x of small) {
    tick();
    if (big.has(x)) return true;
  }
  return false;
}

export function overlap(a0: Type, b0: Type): boolean {
  const a = unfold(a0);
  const b = unfold(b0);
  if (isNever(a) || isNever(b)) return false;
  if (isAny(a) || isAny(b)) return true;
  if (a.null && b.null) return true;
  if (a.bool && b.bool) return true;
  if (a.num && b.num) return true;
  if (a.str && b.str) {
    if (a.str === "string" || b.str === "string") return true;
    if (litsMeet(a.str, b.str as ReadonlySet<string>)) return true;
  }
  if (a.list && b.list) return true;
  if (a.map && b.map) return true;
  if (a.opaque && b.opaque) for (const n of a.opaque) if (b.opaque.has(n)) return true;
  return false;
}

const opaqueMemo = new WeakMap<object, boolean>();
const anyMemo = new WeakMap<object, boolean>();

export function hasOpaque(t: Type, depth = 0): boolean {
  if (isAny(t) || depth > 200) return false;
  const m = opaqueMemo.get(t);
  if (m !== undefined) return m;
  let out: boolean;
  // f17: a type that reaches a reference is walked through the definitions, each once.
  if (hasRefDeep(t)) out = someReachable(t, (x) => !isAny(x) && x.opaque !== undefined && x.opaque.size > 0);
  else out = hasOpaque0(t, depth);
  opaqueMemo.set(t, out);
  return out;
}

function hasOpaque0(t: Alts, depth: number): boolean {
  if (t.opaque && t.opaque.size > 0) return true;
  if (t.list && hasOpaque(t.list, depth + 1)) return true;
  if (t.map) {
    for (const f of t.map.fields.values()) {
      tick();
      if (hasOpaque(f.type, depth + 1)) return true;
    }
    if (hasOpaque(t.map.rest, depth + 1)) return true;
  }
  return false;
}

/** has-any(T) (05 4.5): T is `any`, or an element, field or rest type of T has `any`. */
export function hasAny(t: Type, depth = 0): boolean {
  if (isAny(t)) return true;
  if (depth > 200) return false;
  const m = anyMemo.get(t);
  if (m !== undefined) return m;
  let out: boolean;
  if (hasRefDeep(t)) out = someReachable(t, (x) => isAny(x));
  else out = hasAny0(t, depth);
  anyMemo.set(t, out);
  return out;
}

function hasAny0(t: Alts, depth: number): boolean {
  if (t.list && hasAny(t.list, depth + 1)) return true;
  if (t.map) {
    for (const f of t.map.fields.values()) {
      tick();
      if (hasAny(f.type, depth + 1)) return true;
    }
    if (hasAny(t.map.rest, depth + 1)) return true;
  }
  return false;
}

/** finite(T) and its values (4.5): null as null, true and false, each string. null if T is not finite. */
export function finiteValues(t0: Type): (string | boolean | null)[] | null {
  const t = unfold(t0);
  if (isAny(t)) return null;
  if (t.num || t.list || t.map || (t.opaque && t.opaque.size > 0) || t.str === "string") return null;
  const out: (string | boolean | null)[] = [];
  if (t.null) out.push(null);
  if (t.bool) out.push(true, false);
  if (t.str) for (const s of t.str) {
    tick();
    out.push(s);
  }
  return out;
}

/** The depth of a type (2.5). A reference has depth 0 (f17 12.6 item 1). */
const depthMemo = new WeakMap<object, number>();

export function depth(t: Type, limit = 1000): number {
  if (isAny(t) || limit <= 0) return 0;
  const m = depthMemo.get(t);
  if (m !== undefined) return m;
  const out = depth0(t, limit);
  depthMemo.set(t, out);
  return out;
}

function depth0(t: Alts, limit: number): number {
  let d = 0;
  if (t.list) d = Math.max(d, 1 + depth(t.list, limit));
  if (t.map) {
    let m = depth(t.map.rest, limit);
    for (const f of t.map.fields.values()) {
      tick();
      m = Math.max(m, depth(f.type, limit));
    }
    d = Math.max(d, 1 + m);
  }
  return d;
}

/** The most variants of one tagged union (f05 2.6 item 3). */
export const VARIANT_LIMIT = 256;

/** For each limit of variants, whether a type or record is over it. */
const variantsOverMemos = new Map<number, WeakMap<object, boolean>>();

/**
 * Whether a tagged union in t, at any depth, has more than `limit` variants
 * (f05 2.6 item 3): 256 by default, or a host's lower limit for a program
 * type (03 3.6.1). Each union is counted alone. A reference is not followed:
 * its definition is tested where it is declared. Tested after the depth, so
 * the walk is at most 65 levels deep.
 */
export function variantsOver(t: Type, limit: number = VARIANT_LIMIT): boolean {
  let memo = variantsOverMemos.get(limit);
  if (memo === undefined) variantsOverMemos.set(limit, (memo = new WeakMap()));
  return typeOver(t, limit, memo);
}

function typeOver(t: Type, limit: number, memo: WeakMap<object, boolean>): boolean {
  if (isAny(t) || (t.list === undefined && t.map === undefined)) return false;
  const m = memo.get(t);
  if (m !== undefined) return m;
  let out = false;
  if (t.list !== undefined) out = typeOver(t.list, limit, memo);
  if (!out && t.union !== undefined) {
    out = t.union.variants.length > limit;
    for (const v of t.union.variants) {
      if (out) break;
      tick();
      out = recOver(v, limit, memo);
    }
  } else if (!out && t.map !== undefined) out = recOver(t.map, limit, memo);
  memo.set(t, out);
  return out;
}

function recOver(r: Rec, limit: number, memo: WeakMap<object, boolean>): boolean {
  const m = memo.get(r);
  if (m !== undefined) return m;
  let out = typeOver(r.rest, limit, memo);
  if (!out) for (const f of r.fields.values()) {
    tick();
    if (typeOver(f.type, limit, memo)) {
      out = true;
      break;
    }
  }
  memo.set(r, out);
  return out;
}

/** The join of a record's field types and its rest. */
export function recordValues(r: Rec): Type {
  let t = r.rest;
  for (const f of r.fields.values()) {
    tick();
    t = join(t, f.type);
  }
  return t;
}

/**
 * V of a read by a computed key (05 20.7): the Join of every field type, one
 * field at a time in the code point order of the keys, and the rest last,
 * tested for size after each Join. null when a Join on the way passes the
 * limit, and the fold stops there, even where a later part (any) would bring
 * V back under it. A rest joined into each key of one record only can make V
 * larger than the record. A literal set grows at the tip of its line at each
 * Join (unionLits), so a wide record of literal types is folded in linear work.
 */
export function recordValuesWithin(r: Rec): Type | null {
  let t: Type = NEVER;
  for (const k of sortedKeys(r)) {
    tick();
    t = join(t, r.fields.get(k)!.type);
    if (typeSize(t) > SIZE_LIMIT) return null;
  }
  t = join(t, r.rest);
  return typeSize(t) > SIZE_LIMIT ? null : t;
}

// ---- Equality ------------------------------------------------------------------------

/**
 * Two types identical by structure, with references compared as atoms (one
 * object), nothing unfolded: for comparing a case's `type` (03 3.10.6, f17
 * 12.6 item 5).
 */
export function typeEqual(a: Type, b: Type): boolean {
  tick();
  if (a === b) return true;
  if (isAny(a) || isAny(b)) return isAny(a) && isAny(b);
  if (!!a.null !== !!b.null || !!a.bool !== !!b.bool || a.num !== b.num) return false;
  if ((a.str === undefined) !== (b.str === undefined)) return false;
  if (a.str !== undefined) {
    if ((a.str === "string") !== (b.str === "string")) return false;
    if (a.str !== "string") {
      const x = a.str;
      const y = b.str as ReadonlySet<string>;
      if (x.size !== y.size) return false;
      ticks(x.size);
      if ([...x].some((s) => !y.has(s))) return false;
    }
  }
  if ((a.list === undefined) !== (b.list === undefined)) return false;
  if (a.list && !typeEqual(a.list, b.list!)) return false;
  const ao = a.opaque ?? new Set<string>();
  const bo = b.opaque ?? new Set<string>();
  if (ao.size !== bo.size || [...ao].some((n) => !bo.has(n))) return false;
  const ar = a.refs ?? [];
  const br = b.refs ?? [];
  if (ar.length !== br.length || ar.some((r) => !br.includes(r))) return false;
  if ((a.map === undefined) !== (b.map === undefined)) return false;
  if (a.map) return sameMapAltBy(a, b, typeEqual);
  return true;
}

const hashMemo = new WeakMap<object, number>();

function strHash(s: string): number {
  let h = 0x811c9dc5;
  for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 0x01000193);
  return h | 0;
}

function mix(h: number, x: number): number {
  return Math.imul((h ^ x) | 0, 0x9e3779b1) ^ (h >>> 15);
}

/** A hash of a set of strings, whatever its order. */
function setHash(s: ReadonlySet<string>): number {
  const m = hashMemo.get(s);
  if (m !== undefined) return m;
  let h = 0;
  for (const x of s) {
    tick();
    h = (h + mix(0x51, strHash(x))) | 0;
  }
  hashMemo.set(s, h);
  return h;
}

/**
 * A hash of a type: two types that typeEqual finds the same have one hash.
 * Parts are hashed once each, by object, so a type with shared parts costs
 * its parts, not its expansion.
 */
function typeHash(t: Type): number {
  if (isAny(t)) return 1;
  const m = hashMemo.get(t);
  if (m !== undefined) return m;
  let h = (t.null ? 2 : 0) | (t.bool ? 4 : 0) | (t.num === "int" ? 8 : t.num === "float" ? 16 : 0);
  if (t.str !== undefined) h = mix(h, t.str === "string" ? 32 : setHash(t.str));
  if (t.list !== undefined) h = mix(h ^ 64, typeHash(t.list));
  if (t.opaque !== undefined && t.opaque.size > 0) h = mix(h ^ 128, setHash(t.opaque));
  if (t.refs !== undefined) {
    let r = 0;
    for (const x of t.refs) r = (r + mix(0x52, x.id)) | 0;
    h = mix(h ^ 256, r);
  }
  if (t.map !== undefined) {
    let v = 0;
    for (const x of variantsOf(t)) {
      tick();
      v = (v + mix(0x53, recHash(x))) | 0;
    }
    h = mix(h ^ 512, v);
  }
  hashMemo.set(t, h);
  return h;
}

/** A hash of a record: two records that recEqualBy(typeEqual) finds the same have one hash. */
function recHash(r: Rec): number {
  const m = hashMemo.get(r);
  if (m !== undefined) return m;
  let h = mix(r.fields.size, typeHash(r.rest));
  let fs = 0;
  for (const [k, f] of r.fields) {
    tick();
    fs = (fs + mix(mix(strHash(k), f.optional ? 1 : 0), typeHash(f.type))) | 0;
  }
  h = mix(h, fs);
  hashMemo.set(r, h);
  return h;
}

function recEqualBy(x: Rec, y: Rec, eq: (a: Type, b: Type) => boolean): boolean {
  if (x === y) return true;
  if (x.fields.size !== y.fields.size || !eq(x.rest, y.rest)) return false;
  for (const [k, f] of x.fields) {
    tick();
    const g = y.fields.get(k);
    if (g === undefined || g.optional !== f.optional || !eq(f.type, g.type)) return false;
  }
  return true;
}

function sameMapAltBy(a: Alts, b: Alts, eq: (a: Type, b: Type) => boolean): boolean {
  const x = variantsOf(a);
  const y = variantsOf(b);
  if (x.length !== y.length) return false;
  if (x.length === 1) return recEqualBy(x[0], y[0], eq);
  return x.every((v) => y.some((w) => {
    tick();
    return recEqualBy(v, w, eq);
  }));
}

/** Two map alternatives the same by structure (f05 2.5): the same variants, in any order. */
function sameMapAlt(a: Alts, b: Alts): boolean {
  return sameMapAltBy(a, b, sameType);
}

/**
 * Equal(A, B) (f05 2.5, f04 6.2): the same by structure. With a reference
 * anywhere in either, the rule of f17 12.5 item 5, as one computation.
 */
export function sameType(a: Type, b: Type): boolean {
  if (a === b) return true;
  if (isAny(a) || isAny(b)) return isAny(a) && isAny(b);
  if (hasRefDeep(a) || hasRefDeep(b)) return compute((c) => equalG(c, a, b));
  return typeEqual(a, b);
}

/** Two records the same by structure (f05 2.5). */
export function sameRecord(x: Rec, y: Rec): boolean {
  if (x === y) return true;
  if (!recHasRef(x) && !recHasRef(y)) return recEqualBy(x, y, typeEqual);
  return compute((c) => recEqualG(c, x, y));
}

function* equalG(c: Comp, a: Type, b: Type): G<boolean> {
  if (a === b) return true;
  if (isAny(a) || isAny(b)) return isAny(a) && isAny(b);
  if (!hasRefDeep(a) && !hasRefDeep(b)) return typeEqual(a, b);
  if (a.refs === undefined && b.refs === undefined) return (yield altsEqualG(c, a, b)) as boolean;
  if (c.tid(a) === c.tid(b)) return true;
  const key = c.pair(a, b);
  if (c.eqOn.has(key)) return true;
  if (c.eqFailed.has(key)) return false;
  c.enter();
  c.eqOn.add(key);
  const ua = unfold(a);
  const ub = unfold(b);
  let r: boolean;
  if (isAny(ua) || isAny(ub)) r = isAny(ua) && isAny(ub);
  else r = (yield altsEqualG(c, ua, ub)) as boolean;
  c.eqOn.delete(key);
  if (!r) c.eqFailed.add(key);
  return r;
}

/** Two types with no reference among their alternatives: the alternatives in the order of printing (f17 12.5 item 6). */
function* altsEqualG(c: Comp, a: Alts, b: Alts): G<boolean> {
  if (!!a.bool !== !!b.bool || a.num !== b.num) return false;
  if ((a.str === undefined) !== (b.str === undefined)) return false;
  if (a.str !== undefined) {
    if ((a.str === "string") !== (b.str === "string")) return false;
    if (a.str !== "string") {
      const x = a.str;
      const y = b.str as ReadonlySet<string>;
      if (x.size !== y.size) return false;
      ticks(x.size);
      if ([...x].some((s) => !y.has(s))) return false;
    }
  }
  if ((a.list === undefined) !== (b.list === undefined)) return false;
  if (a.list && !((yield equalG(c, a.list, b.list!)) as boolean)) return false;
  if ((a.map === undefined) !== (b.map === undefined)) return false;
  if (a.map && !((yield sameMapAltG(c, a, b)) as boolean)) return false;
  const ao = a.opaque ?? new Set<string>();
  const bo = b.opaque ?? new Set<string>();
  if (ao.size !== bo.size || [...ao].some((n) => !bo.has(n))) return false;
  if (!!a.null !== !!b.null) return false;
  return true;
}

function* sameMapAltG(c: Comp, a: Alts, b: Alts): G<boolean> {
  const x = variantsPrinted(a);
  const y = variantsPrinted(b);
  if (x.length !== y.length) return false;
  for (const v of x) {
    let found = false;
    for (const w of y) {
      tick();
      if ((yield recEqualG(c, v, w)) as boolean) {
        found = true;
        break;
      }
    }
    if (!found) return false;
  }
  return true;
}

/** Two records: the keys in code point order, each field's mark before its type, then the rests (f17 12.5 item 6). */
function* recEqualG(c: Comp, x: Rec, y: Rec): G<boolean> {
  if (x === y) return true;
  if (x.fields.size !== y.fields.size) return false;
  for (const k of sortedKeys(x)) {
    tick();
    const f = x.fields.get(k)!;
    const g = y.fields.get(k);
    if (g === undefined || g.optional !== f.optional) return false;
    if (!((yield equalG(c, f.type, g.type)) as boolean)) return false;
  }
  return (yield equalG(c, x.rest, y.rest)) as boolean;
}

// ---- Printing (3.9) -----------------------------------------------------------------

const WORD = /^[A-Za-z_][A-Za-z0-9_]*$/;

function altTexts(t: Alts): string[] {
  const out: string[] = [];
  if (t.bool) out.push("bool");
  if (t.num) out.push(t.num);
  if (t.str) {
    if (t.str === "string") out.push("string");
    else {
      ticks(t.str.size);
      for (const x of [...t.str].sort(compareText)) out.push(jsonString(x));
    }
  }
  if (t.list) {
    const e = printType(t.list);
    out.push((topLevelUnion(t.list) ? `(${e})` : e) + "[]");
  }
  if (t.union) {
    // f05 2.4: the variants, in code point order of the least string of each tag set.
    out.push(...variantsPrinted(t).map(printRecord));
  } else if (t.map) out.push(printRecord(t.map));
  // An opaque name; a type variable of a printed signature is held as a name
  // that starts with U+FFFF, so it sorts after every opaque name (f01 5.2).
  if (t.opaque) out.push(...[...t.opaque].sort(compareText).map((n) => (n.charCodeAt(0) === 0xffff ? n.slice(1) : n)));
  // f17 12.6 item 3: a reference by its name, after the opaque names and before null.
  if (t.refs) for (const r of t.refs) out.push(r.name);
  if (t.null) out.push("null");
  return out;
}

/** Whether the printed text of a type has a ` | ` at the top level: counted, not printed. */
function topLevelUnion(t: Type): boolean {
  if (isAny(t)) return false;
  let n = 0;
  if (t.bool) n++;
  if (t.num) n++;
  if (t.str) n += t.str === "string" ? 1 : t.str.size;
  if (t.list) n++;
  if (t.map) n += t.union ? t.union.variants.length : 1;
  if (t.opaque) n += t.opaque.size;
  if (t.refs) n += t.refs.length;
  if (t.null) n++;
  return n > 1;
}

function printRecord(r: Rec): string {
  if (r.fields.size === 0) return isNever(r.rest) ? "{}" : `map<${printType(r.rest)}>`;
  const parts = [...r.fields.keys()].sort(compareText).map((k) => {
    tick();
    const f = r.fields.get(k)!;
    return `${WORD.test(k) ? k : jsonString(k)}${f.optional ? "?" : ""}: ${printType(f.type)}`;
  });
  if (isAny(r.rest)) parts.push("...");
  else if (!isNever(r.rest)) parts.push(`...${printType(r.rest)}`);
  return `{${parts.join(", ")}}`;
}

export function printType(t: Type): string {
  tick();
  if (isAny(t)) return "any";
  const parts = altTexts(t);
  return parts.length === 0 ? "never" : parts.join(" | ");
}

// ---- Printing a bounded type (03 3.8.3 item 1, f12 3.12 item 1) ----------------------

/** The writer of printCut has more than its limit of code points: the rest is not written. */
const FULL: unique symbol = Symbol("full");

export class CutWriter {
  out = "";
  private n = 0;
  readonly limit: number;
  /** A piece longer than this many code units has more than limit + 1 code points: only its start is written. */
  private readonly piece: number;

  constructor(limit: number = PARAM_LIMIT) {
    this.limit = limit;
    this.piece = 2 * (limit + 2);
  }

  w(s: string): void {
    this.out += s;
    this.n += cpLength(s);
    if (this.n > this.limit) throw FULL;
  }

  /** A string that may be long: no more of it than can stand before the cut. */
  long(s: string, write: (s: string) => string): void {
    if (s.length > this.piece) {
      let end = this.piece;
      const c = s.charCodeAt(end - 1);
      if (c >= 0xd800 && c <= 0xdbff) end++;
      this.w(write(s.slice(0, end)));
    } else {
      this.w(write(s));
    }
  }

  /** Write the printed text of type `t`, stopping as soon as the cut is passed. */
  type(t: Type): void {
    cutType(this, t);
  }
}

/** Write into a bounded writer and cut the result to `limit` code points. */
export function cutWith(limit: number, write: (w: CutWriter) => void): string {
  const w = new CutWriter(limit);
  try {
    write(w);
  } catch (e) {
    if (e !== FULL) throw e;
  }
  return cutText(w.out, limit);
}

/**
 * The printed text of a type (3.9) cut to `limit` code points (default 64 for
 * message parameters by 03 3.8.3 item 1, 256 for completion details by f12
 * 3.12 item 1): the same as cutText(printType(t), limit). Only the text before
 * the cut is written, so a type whose expansion is large costs no more than
 * the few parts it prints (05 20.7, R440).
 */
export function printCut(t: Type, limit: number = PARAM_LIMIT): string {
  return cutWith(limit, (w) => cutType(w, t));
}

/** The literals that can stand before the cut, in printing order: each prints at least `""` and ` | `. */
function leastLits(s: ReadonlySet<string>, keep: number): readonly string[] {
  if (s.size <= keep) return [...s].sort(compareText);
  if (s instanceof LitSet) return s.least(keep);
  const out: string[] = [];
  for (const x of s) {
    tick();
    keepLeast(out, x, keep);
  }
  return out;
}

/** Put x in its place in `out`, the least strings seen in order, and keep no more than `keep` of them. */
function keepLeast(out: string[], x: string, keep: number): void {
  if (out.length === keep && compareText(x, out[keep - 1]) >= 0) return;
  let lo = 0;
  let hi = out.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (compareText(out[mid], x) <= 0) lo = mid + 1;
    else hi = mid;
  }
  out.splice(lo, 0, x);
  if (out.length > keep) out.pop();
}

function cutType(w: CutWriter, t: Type): void {
  tick();
  if (isAny(t)) return w.w("any");
  let first = true;
  const alt = () => {
    if (!first) w.w(" | ");
    first = false;
  };
  if (t.bool) {
    alt();
    w.w("bool");
  }
  if (t.num) {
    alt();
    w.w(t.num);
  }
  if (t.str) {
    if (t.str === "string") {
      alt();
      w.w("string");
    } else for (const x of leastLits(t.str, w.limit)) {
      alt();
      w.long(x, jsonString);
    }
  }
  if (t.list) {
    alt();
    const paren = topLevelUnion(t.list);
    if (paren) w.w("(");
    cutType(w, t.list);
    w.w(paren ? ")[]" : "[]");
  }
  if (t.union) for (const v of variantsPrinted(t)) {
    alt();
    cutRecord(w, v);
  }
  else if (t.map) {
    alt();
    cutRecord(w, t.map);
  }
  if (t.opaque) for (const n of [...t.opaque].sort(compareText)) {
    alt();
    w.long(n.charCodeAt(0) === 0xffff ? n.slice(1) : n, (s) => s);
  }
  if (t.refs) for (const r of t.refs) {
    alt();
    w.long(r.name, (s) => s);
  }
  if (t.null) {
    alt();
    w.w("null");
  }
  if (first) w.w("never");
}

function cutRecord(w: CutWriter, r: Rec): void {
  if (r.fields.size === 0) {
    if (isNever(r.rest)) return w.w("{}");
    w.w("map<");
    cutType(w, r.rest);
    return w.w(">");
  }
  w.w("{");
  let i = 0;
  for (const k of sortedKeys(r)) {
    if (i++ > 0) w.w(", ");
    const f = r.fields.get(k)!;
    w.long(k, WORD.test(k) ? (s) => s : jsonString);
    w.w(f.optional ? "?: " : ": ");
    cutType(w, f.type);
  }
  if (isAny(r.rest)) w.w(", ...");
  else if (!isNever(r.rest)) {
    w.w(", ...");
    cutType(w, r.rest);
  }
  w.w("}");
}

// ---- Print keys -------------------------------------------------------------------------

/**
 * A number for the printed text of a type (3.9): two types have one number
 * when their texts are the same. The key of a type is its text with each part
 * that is a type replaced by that part's number, so a part is keyed once,
 * however often it is shared, and no text is written whole.
 */
export class PrintKeys {
  private readonly ids = new WeakMap<object, number>();
  private readonly table = new Map<string, number>();
  /** Unions by the hash of the set of their variants' keys (unionKey). */
  private readonly unions = new Map<number, Union[]>();
  private readonly unionHash = new WeakMap<Union, number>();

  private intern(k: string): number {
    let n = this.table.get(k);
    if (n === undefined) this.table.set(k, (n = this.table.size + 1));
    return n;
  }

  of(t: Type): number {
    tick();
    if (isAny(t)) return this.intern("any");
    const m = this.ids.get(t);
    if (m !== undefined) return m;
    const parts: string[] = [];
    if (t.bool) parts.push("bool");
    if (t.num) parts.push(t.num);
    if (t.str) parts.push(t.str === "string" ? "string" : "#" + this.lits(t.str));
    if (t.list) parts.push("#" + this.of(t.list) + "[]");
    if (t.union) parts.push("#U" + this.unionKey(t.union));
    else if (t.map) parts.push("#" + this.rec(t.map));
    if (t.opaque) for (const n of [...t.opaque].sort(compareText)) parts.push(n.charCodeAt(0) === 0xffff ? n.slice(1) : n);
    if (t.refs) for (const r of t.refs) parts.push(r.name);
    if (t.null) parts.push("null");
    const n = this.intern(parts.length === 0 ? "never" : parts.join("\u0000"));
    this.ids.set(t, n);
    return n;
  }

  /**
   * A union: one number for each set of variants' keys. The text of a union is
   * its variants' texts in an order fixed by the set (f05 2.4), so two unions
   * print alike when their sets of keys are one. A union grown from another
   * (uniteGrow) has the hash of that one's set and its added variants', so a
   * chain of unions each one variant larger is keyed in constant work each.
   */
  private unionKey(u: Union): number {
    const m = this.ids.get(u);
    if (m !== undefined) return m;
    const g = grownFrom.get(u);
    const from = g === undefined ? undefined : this.unionHash.get(g.from);
    let h = from ?? 0;
    for (const v of from === undefined ? u.variants : g!.added) {
      tick();
      h = (h + mix(0x55, this.rec(v))) | 0;
    }
    this.unionHash.set(u, h);
    const same = this.unions.get(h);
    if (same !== undefined) {
      for (const w of same) if (this.sameKeys(u, w)) {
        const n = this.ids.get(w)!;
        this.ids.set(u, n);
        return n;
      }
    }
    const n = this.intern("\u0002" + this.table.size);
    if (same === undefined) this.unions.set(h, [u]);
    else same.push(u);
    this.ids.set(u, n);
    return n;
  }

  private sameKeys(a: Union, b: Union): boolean {
    if (a.variants.length !== b.variants.length) return false;
    const keys = new Set<number>();
    for (const v of b.variants) {
      tick();
      keys.add(this.rec(v));
    }
    for (const v of a.variants) {
      tick();
      if (!keys.has(this.rec(v))) return false;
    }
    return true;
  }

  /** A literal set: its strings in printing order. */
  private lits(s: ReadonlySet<string>): number {
    const m = this.ids.get(s);
    if (m !== undefined) return m;
    ticks(s.size);
    const n = this.intern("\u0001" + [...s].sort(compareText).map(jsonString).join("\u0000"));
    this.ids.set(s, n);
    return n;
  }

  private rec(r: Rec): number {
    const m = this.ids.get(r);
    if (m !== undefined) return m;
    let k: string;
    if (r.fields.size === 0) k = isNever(r.rest) ? "{}" : "map<#" + this.of(r.rest) + ">";
    else {
      k = "{";
      for (const key of sortedKeys(r)) {
        tick();
        const f = r.fields.get(key)!;
        k += (WORD.test(key) ? key : jsonString(key)) + (f.optional ? "?" : "") + "\u0000#" + this.of(f.type) + "\u0000";
      }
      if (isAny(r.rest)) k += "...";
      else if (!isNever(r.rest)) k += "...#" + this.of(r.rest);
      k += "}";
    }
    const n = this.intern(k);
    this.ids.set(r, n);
    return n;
  }
}

/** A recursive type printed by its unfolding, in which its own name stands for itself (f17 12.4, 12.8). */
export function printUnfolded(t: Type): string {
  const r = soleRef(t);
  return r !== null && r.def !== undefined ? printType(r.def) : printType(t);
}

/** The reference that is a type's one alternative, or null. */
export function soleRef(t: Type): Ref | null {
  if (isAny(t) || t.refs === undefined || t.refs.length !== 1 || !isNever(withoutRefs(t))) return null;
  return t.refs[0];
}

// ---- From type text (3.3, 3.4, 3.5, 19.5) -------------------------------------------

export class TypeError extends Error {}

export interface FromContext {
  /** Declared opaque type names. */
  opaque: ReadonlySet<string>;
  /** Package F4: the named types, each resolved (f04 3.5 step 2). */
  named?: ReadonlyMap<string, Type>;
  /** The solution of a type variable; undefined when there is none (an error). */
  variable?: (name: string) => Type | undefined;
  /**
   * Package F17: a name of the list being resolved, by where it stands: at a
   * guarded place or not (f17 12.2 item 4). Undefined for a name outside the list.
   */
  name?: (name: string, guarded: boolean) => Type | undefined;
  /** A case's `type`: a name that is no opaque type is an atom, compared by its spelling (f17 12.6 item 5). */
  atoms?: Map<string, Ref>;
}

/**
 * The alternatives of a union of resolved types, as f17 12.2 item 5 reads
 * them: a complete reference that shares a kind other than null with another
 * alternative counts as its definition.
 */
export function unionParts(xs: Type[]): Type[] {
  if (!xs.some((x) => !isAny(x) && x.refs !== undefined)) return xs;
  // The kinds of each alternative: a reference's are its definition's; one not complete has none known.
  const count = new Map<string, number>();
  const add = (ks: Set<string>) => {
    for (const k of ks) count.set(k, (count.get(k) ?? 0) + 1);
  };
  for (const x of xs) {
    tick();
    if (isAny(x)) continue;
    add(kindsOf(withoutRefs(x)));
    for (const r of x.refs ?? []) if (r.def !== undefined) add(kindsOf(r.def));
  }
  return xs.map((x) => {
    if (isAny(x) || x.refs === undefined) return x;
    return unfoldSome(x, (r) => r.def !== undefined && [...kindsOf(r.def)].some((k) => (count.get(k) ?? 0) > 1));
  });
}

/** The type that type text gives. Throws TypeError on a rule beyond the grammar (19.5). `guarded`: inside a list's element, a field, a rest or a map's value. */
export function fromNode(n: TypeNode, ctx: FromContext, guarded = false): Type {
  tick();
  switch (n.t) {
    case "word":
      switch (n.word) {
        case "null": return NULL;
        case "bool": return BOOL;
        case "int": return INT;
        case "float": return FLOAT;
        case "string": return STRING;
        case "any": return ANY;
        case "never": return NEVER;
      }
      throw new TypeError(`unknown word ${n.word}`);
    case "literal":
      return lit(n.value);
    case "map":
      return mapOf(fromNode(n.rest, ctx, true));
    case "record": {
      const fields: [string, Field][] = [];
      const seen = new Set<string>();
      for (const f of n.fields) {
        if (seen.has(f.key)) throw new TypeError(`the key ${f.key} is written twice in one record`);
        seen.add(f.key);
        const field: Field = { type: fromNode(f.type, ctx, true), optional: f.optional };
        if (f.desc !== undefined) field.desc = f.desc;
        fields.push([f.key, field]);
      }
      const rest = n.rest === "exact" ? NEVER : n.rest === "any" ? ANY : fromNode(n.rest, ctx, true);
      return record(fields, rest);
    }
    case "name": {
      const own = ctx.name?.(n.name, guarded);
      if (own !== undefined) return own;
      const named = ctx.named?.get(n.name);
      if (named !== undefined) return named;
      if (ctx.opaque.has(n.name)) return opaque(n.name);
      if (ctx.atoms !== undefined) {
        let r = ctx.atoms.get(n.name);
        if (r === undefined) ctx.atoms.set(n.name, (r = newRef(n.name)));
        return refType(r);
      }
      throw new TypeError(`${n.name} is not a declared opaque type`);
    }
    case "var": {
      const v = ctx.variable?.(n.name);
      if (v === undefined) throw new TypeError(`the type variable ${n.name} has no solution`);
      return v;
    }
    case "list":
      return listOf(fromNode(n.elem, ctx, true));
    case "union": {
      // f05 3.1: the records of a Type, a parenthesized one and a named union giving their variants.
      const acc = new TypeAcc();
      const recs: Rec[] = [];
      const xs = n.alts.map((a) => fromNode(a, ctx, guarded));
      // f17 12.2 item 5: a complete reference that shares a kind with another alternative counts as its definition.
      const parts = unionParts(xs);
      n.alts.forEach((a, i) => {
        const x = parts[i];
        if (a.t !== "var" && !isAny(x) && x.map) {
          recs.push(...variantsOf(x));
          acc.add(withoutMap(x));
        } else acc.add(x);
      });
      if (recs.length > 0) {
        const m = mapAlt(recs);
        if (m === null) throw new TypeError("records that form no tagged union in one type");
        acc.add(m);
      }
      return acc.type();
    }
  }
}

// ---- the helpers of package F4 (f04 6.2) ------------------------------------------

/** S surely fits T: Fits holds, by a fit that did not use any. `any` surely fits only `any`. */
export function surelyFits(s: Type, t: Type): boolean {
  if (isAny(t)) return true;
  if (isAny(s)) return false;
  return fits(s, t) === 1;
}

/**
 * disjoint(A, B): the checker can show that no value conforms to both (f04
 * 6.2). With a reference anywhere in either, the rule of f17 12.5 item 5.
 */
export function disjoint(a: Type, b: Type): boolean {
  tick();
  if (isNever(a) || isNever(b)) return true;
  if (isAny(a) || isAny(b)) return false;
  if (hasRefDeep(a) || hasRefDeep(b)) return compute((c) => disjointG(c, a, b));
  return disjoint0(a, b);
}

function disjoint0(a: Alts, b: Alts): boolean {
  if (a.null && b.null) return false;
  if (a.bool && b.bool) return false;
  if (a.num && b.num) return false;
  if (a.opaque && b.opaque && [...a.opaque].some((n) => b.opaque!.has(n))) return false;
  if (a.str && b.str) {
    if (a.str === "string" || b.str === "string") return false;
    if (litsMeet(a.str, b.str)) return false;
  }
  if (a.list && b.list) return false;
  // f05 4.5: unless every variant of A is disjoint from every variant of B.
  if (a.map && b.map && !mapsDisjoint(a, b)) return false;
  return true;
}

/**
 * Whether every variant of A is disjoint from every variant of B, with no
 * reference in either. When A is a union of three variants or more, a variant
 * y of B is tested only against the variants that own a string of the type of
 * A's tag in y: each other variant x requires the tag with a literal set that
 * shares no string with it, so the two are disjoint at the tag (recordsDisjoint
 * finds a pair disjoint when the types of one key required in either are). So
 * with B's variants and A's union the other way round.
 */
function mapsDisjoint(a: Alts, b: Alts): boolean {
  const av = variantsOf(a);
  const bv = variantsOf(b);
  const ao = a.union !== undefined && av.length > 2 ? ownersOf(a.union) : null;
  const bo = ao === null && b.union !== undefined && bv.length > 2 ? ownersOf(b.union) : null;
  if (ao !== null || bo !== null) {
    const [us, others, owners, tag] = ao !== null ? [av, bv, ao, a.union!.tag] : [bv, av, bo!, b.union!.tag];
    for (const y of others) {
      tick();
      const tt = keyType(y, tag);
      // x and y in the order of disjoint(A, B).
      const apart = (x: Rec) => (ao !== null ? recordsDisjoint(x, y) : recordsDisjoint(y, x));
      if (isAny(tt) || tt.str === "string" || (tt.str !== undefined && tt.str.size > us.length)) {
        for (const x of us) {
          tick();
          if (!apart(x)) return false;
        }
        continue;
      }
      if (tt.str !== undefined) for (const x of tt.str) {
        tick();
        const v = owners.get(x);
        if (v !== undefined && !apart(v)) return false;
      }
    }
    return true;
  }
  return av.every((x) => bv.every((y) => {
    tick();
    return recordsDisjoint(x, y);
  }));
}

/**
 * The keys required in r or in s, each once, in code point order: the two
 * sorted key lists merged. The walk stops where a key settles Disjoint, so a
 * test that the first key settles costs little however wide the records.
 */
function* requiredKeys(r: Rec, s: Rec): Generator<string> {
  const a = sortedKeys(r);
  const b = sortedKeys(s);
  let i = 0;
  let j = 0;
  while (i < a.length || j < b.length) {
    tick();
    const c = i >= a.length ? 1 : j >= b.length ? -1 : compareText(a[i], b[j]);
    const k = c <= 0 ? a[i] : b[j];
    if (c <= 0) i++;
    if (c >= 0) j++;
    if (r.fields.get(k)?.optional === false || s.fields.get(k)?.optional === false) yield k;
  }
}

/** Disjoint of two records with no reference (types do not change): wide pairs are kept, each walked once. */
const disjointMemo = new WeakMap<Rec, WeakMap<Rec, boolean>>();
const DISJOINT_MEMO_MIN = 32;

function recordsDisjoint(r: Rec, s: Rec): boolean {
  if (r.fields.size + s.fields.size < DISJOINT_MEMO_MIN) return recordsDisjoint0(r, s);
  let m = disjointMemo.get(r);
  const kept = m?.get(s);
  if (kept !== undefined) return kept;
  const out = recordsDisjoint0(r, s);
  if (m === undefined) disjointMemo.set(r, (m = new WeakMap()));
  m.set(s, out);
  return out;
}

function recordsDisjoint0(r: Rec, s: Rec): boolean {
  for (const k of requiredKeys(r, s)) {
    const a = r.fields.get(k)?.type ?? r.rest;
    const b = s.fields.get(k)?.type ?? s.rest;
    if (disjoint(a, b)) return true;
  }
  return false;
}

function* disjointG(c: Comp, a: Type, b: Type): G<boolean> {
  if (isNever(a) || isNever(b)) return true;
  if (isAny(a) || isAny(b)) return false;
  if (!hasRefDeep(a) && !hasRefDeep(b)) return disjoint0(a, b);
  if (a.refs === undefined && b.refs === undefined) return (yield altsDisjointG(c, a, b)) as boolean;
  // The same type, or a pair in progress, is not disjoint; a pair shown disjoint is so at once.
  if (c.tid(a) === c.tid(b)) return false;
  const key = c.pair(a, b);
  if (c.disOn.has(key)) return false;
  if (c.disHolds.has(key)) return true;
  c.enter();
  c.disOn.add(key);
  const ua = unfold(a);
  const ub = unfold(b);
  let r: boolean;
  if (isAny(ua) || isAny(ub)) r = false;
  else r = (yield altsDisjointG(c, ua, ub)) as boolean;
  c.disOn.delete(key);
  if (r) c.disHolds.add(key);
  return r;
}

/** Two types with no reference among their alternatives, in the order of printing (f17 12.5 item 6). */
function* altsDisjointG(c: Comp, a: Alts, b: Alts): G<boolean> {
  if (isNever(a) || isNever(b)) return true;
  if (a.bool && b.bool) return false;
  if (a.num && b.num) return false;
  if (a.str && b.str) {
    if (a.str === "string" || b.str === "string") return false;
    if (litsMeet(a.str, b.str)) return false;
  }
  if (a.list && b.list) return false;
  if (a.map && b.map) {
    const bv = variantsPrinted(b);
    for (const x of variantsPrinted(a)) {
      for (const y of bv) {
        tick();
        if (!((yield recordsDisjointG(c, x, y)) as boolean)) return false;
      }
    }
  }
  if (a.opaque && b.opaque && [...a.opaque].some((n) => b.opaque!.has(n))) return false;
  if (a.null && b.null) return false;
  return true;
}

function* recordsDisjointG(c: Comp, r: Rec, s: Rec): G<boolean> {
  for (const k of requiredKeys(r, s)) {
    const a = r.fields.get(k)?.type ?? r.rest;
    const b = s.fields.get(k)?.type ?? s.rest;
    if ((yield disjointG(c, a, b)) as boolean) return true;
  }
  return false;
}

/**
 * without(X, T): what is left of X when a value of type X does not conform to
 * T (f04 6.2). f17 12.5 item 8: each reference of X that shares a kind with T,
 * null included, is unfolded; the others stay.
 *
 * `facts`: without is applied for a does-not-conform fact (f17 12.5 item 10).
 * A test of an alternative or a variant that passes the bound of pairs does
 * not hold, and the alternative or variant stays. The flat of the variants
 * left is a computation too; past the bound every variant stays.
 */
export function without(x0: Type, t: Type, facts = false): Type {
  if (isAny(x0)) return x0;
  let x: Type = x0;
  let keep: readonly Ref[] | undefined;
  if (x0.refs !== undefined) {
    const ut = unfold(t);
    const tk = kindsOf(ut);
    const tn = isAny(ut) || ut.null === true;
    x = unfoldSome(x0, (r) => r.def === undefined || isAny(ut) || shares(kindsOf(r.def), tk) || (tn && hasNull(refType(r))));
    if (isAny(x)) return x;
    keep = x.refs;
    x = withoutRefs(x);
  }
  const out: Mutable = {};
  const keep1 = (alt: Alts) => (facts ? pastBound(() => !surelyFits(alt, t), () => true) : !surelyFits(alt, t));
  if (x.null && keep1(NULL)) out.null = true;
  if (x.bool && keep1(BOOL)) out.bool = true;
  if (x.num && keep1({ num: x.num })) out.num = x.num;
  if (x.str) {
    if (x.str === "string") {
      if (keep1(STRING)) out.str = "string";
    } else if (keep1({ str: x.str })) {
      const u = unfold(t);
      const ts = !isAny(u) && u.str !== undefined && u.str !== "string" ? u.str : null;
      // The strings of x that T's set holds, found by a walk of the smaller set; what is left shares x's strings.
      const xs = x.str;
      const gone: string[] = [];
      if (ts !== null) {
        const small = ts.size <= xs.size ? ts : xs;
        const big = small === ts ? xs : ts;
        ticks(small.size);
        for (const v of small) if (big.has(v)) gone.push(v);
      }
      const left = litWithout(xs, gone);
      if (left.size > 0) out.str = left;
    }
  }
  if (x.list && keep1({ list: x.list })) out.list = x.list;
  if (x.map) {
    // f05 4.5: the map alternative loses each variant that surely fits T.
    // With no reference in t or a variant, Fits({map: v}, T) is Fits' test of the variant against each of
    // T's variants (f05 4.2), made here without keeping it by a type made for the one test.
    const tm = isAny(t) || hasRefDeep(t) ? null : t;
    const fast = x.union !== undefined && tm !== null && tm.map !== undefined ? withoutByTag(x as Alts & { union: Union; map: Rec }, tm, facts) : null;
    if (fast !== null) {
      if (fast.kind === "all") {
        out.map = x.map;
        out.union = x.union;
      } else if (fast.kind === "left") Object.assign(out, fast.left);
      if (x.opaque) {
        const names = [...x.opaque].filter((n) => keep1(opaque(n)));
        if (names.length > 0) out.opaque = new Set(names);
      }
      if (keep !== undefined) out.refs = keep;
      return out;
    }
    const left = variantsOf(x).filter((v) => {
      tick();
      if (tm === null || recHasRef(v)) return keep1({ map: v });
      if (!tm.map) return true;
      for (const w of variantsOf(tm)) {
        tick();
        if (fitsRec(v, w) === 1) return false;
      }
      return true;
    });
    const all = () => {
      out.map = x.map;
      if (x.union) out.union = x.union;
    };
    if (left.length === variantsOf(x).length) all();
    else if (left.length > 0) {
      if (facts) pastBound<unknown>(() => Object.assign(out, variantsType(left)), all);
      else Object.assign(out, variantsType(left));
    }
  }
  if (x.opaque) {
    const names = [...x.opaque].filter((n) => keep1(opaque(n)));
    if (names.length > 0) out.opaque = new Set(names);
  }
  if (keep !== undefined) out.refs = keep;
  return out;
}

/**
 * The map alternative of without(X, T) when X's is a union whose unions of
 * fewer variants share its parts (takenOf) and T's variants test its tag:
 * "all" when no variant surely fits T, "none" when every one does, else what
 * is left, by the steps of the slow path. Null when this is not so.
 */
function withoutByTag(x: Alts & { union: Union; map: Rec }, tm: Alts, facts: boolean): { kind: "all" } | { kind: "none" } | { kind: "left"; left: Alts } | null {
  const gone = tagWithout(x.union, tm);
  if (gone === null) return null;
  const n = x.union.variants.length;
  if (gone.length === 0) return { kind: "all" };
  if (gone.length === n) return { kind: "none" };
  const t = takenOf(x.union)!;
  const leftOf = (): Alts => takeOut(t, gone) ?? variantsType(t.s.root.variants.filter((_, i) => isTaken(t, i) && !gone.includes(i)));
  if (!facts) return { kind: "left", left: leftOf() };
  const all: { kind: "all" } = { kind: "all" };
  return pastBound<{ kind: "all" } | { kind: "left"; left: Alts }>(() => ({ kind: "left", left: leftOf() }), () => all);
}

// ---- tagged unions (package F5, f05 2) ----------------------------------------------

const ownersMemo = new WeakMap<Union, ReadonlyMap<string, Rec> | null>();

/** The variant of each tag string of a union; null when a variant's tag is not a literal set it requires. */
function tagOwners(u: Union): ReadonlyMap<string, Rec> | null {
  const known = ownersMemo.get(u);
  if (known !== undefined) return known;
  let out: Map<string, Rec> | null = new Map();
  for (const v of u.variants) {
    tick();
    const f = v.fields.get(u.tag);
    const set = f === undefined || f.optional || f.fill !== undefined ? null : litSetOnly(f.type);
    if (set === null) {
      out = null;
      break;
    }
    for (const x of set) {
      tick();
      if (out.has(x)) {
        out = null;
        break;
      }
      out.set(x, v);
    }
    if (out === null) break;
  }
  ownersMemo.set(u, out);
  return out;
}

/** The variant of each tag string of a union, as tagOwners gives them. */
interface Owners {
  get(x: string): Rec | undefined;
}

const takenOwners = new WeakMap<Taken, Owners>();

/**
 * The owners of a union's tag strings: read from its Taken when it has one,
 * with no work that grows with its variants; else tagOwners. A union of a
 * Simple's root requires its tag with a literal set in each variant, and no
 * string is in two of them.
 */
function ownersOf(u: Union): Owners | null {
  const t = takenMemo.get(u);
  if (t === undefined || t === null) return tagOwners(u);
  let o = takenOwners.get(t);
  if (o === undefined) {
    const owner = t.s.owner;
    const root = t.s.root.variants;
    o = {
      get: (x) => {
        const i = owner.get(x);
        return i !== undefined && isTaken(t, i) ? root[i] : undefined;
      },
    };
    takenOwners.set(t, o);
  }
  return o;
}

/**
 * The variants of a union that a record may fit (fitsRec), found by its tag;
 * null when they are not found so. Each variant requires its tag with a
 * literal set: a record that lacks the key or has it optional fits none, and
 * a record whose tag is a literal set S fits only a variant whose set holds
 * all of S, which is the one variant that owns S's strings, if one does.
 */
function tagCandidates(r: Rec, tag: string, owners: Owners): readonly Rec[] | null {
  const f = r.fields.get(tag);
  if (f === undefined || f.optional) return [];
  const set = litSetOnly(f.type);
  if (set === null || set.size === 0) return null;
  let w: Rec | undefined;
  for (const x of set) {
    tick();
    const o = owners.get(x);
    if (o === undefined || (w !== undefined && o !== w)) return [];
    w = o;
  }
  return [w!];
}

/** The variants of a map alternative: of a union, its variants; of a record, that record. */
export function variantsOf(t: Alts): readonly Rec[] {
  if (t.union) return t.union.variants;
  return t.map ? [t.map] : [];
}

/** A type less its map alternative. */
export function withoutMap(t: Alts): Alts {
  const { map: _m, union: _u, ...rest } = t;
  return rest;
}

/** A literal set and nothing else (f05 2.1 item 1.2). */
function litSetOnly(t: Type): ReadonlySet<string> | null {
  if (isAny(t) || t.str === undefined || t.str === "string") return null;
  if (t.null || t.bool || t.num || t.list || t.map || (t.opaque && t.opaque.size > 0) || t.refs !== undefined) return null;
  return t.str;
}

/**
 * The tag of records (f05 2.1): the least key that each lists as required,
 * typed by a literal set alone, with no string in two sets. A key that a
 * record fills is no tag (f05 8.1 item 6). null when there is none.
 */
export function findTag(recs: readonly Rec[]): string | null {
  if (recs.length < 2) return null;
  ticks(recs[0].fields.size);
  const keys = [...recs[0].fields.keys()].sort(compareText);
  for (const k of keys) {
    const seen = new Set<string>();
    let ok = true;
    for (const r of recs) {
      tick();
      const f = r.fields.get(k);
      const set = f === undefined || f.optional || f.fill !== undefined ? null : litSetOnly(f.type);
      if (set === null) {
        ok = false;
        break;
      }
      for (const x of set) {
        tick();
        if (seen.has(x)) {
          ok = false;
          break;
        }
        seen.add(x);
      }
      if (!ok) break;
    }
    if (ok) return k;
  }
  return null;
}

const flatMemo = new WeakMap<Union, Rec>();

/**
 * flat(U) (f05 2.3): the Join of the variants folded from the left, each Join
 * of the fold one computation (f17 12.5 items 1 and 9). It is made once, when
 * the union is, and is a part of the type from then on. Its Joins are a
 * program's, which keep no fill, even for a union made while a schema is
 * mapped: the host fills a value by its variant (f05 8.2 item 4), so a key
 * that another variant fills may be absent from it (f01 4.4 item 3).
 */
function flatOf(u: Union): Rec {
  let f = flatMemo.get(u);
  if (f === undefined) {
    f = withProgramJoins(() => joinRecs(u.variants));
    flatMemo.set(u, f);
  }
  return f;
}

/**
 * The Join of records folded from the left (f05 2.3, 4.5 item 2). With a
 * reference in either record, each Join of the fold is one computation by
 * f17 12.5 item 4, as the Join of the two types whose map alternatives they
 * are: Core's record Join would make a computation of each field's Join, and
 * count the pairs of each apart (f17 12.5 item 7, R417).
 */
function joinRecs(recs: readonly Rec[]): Rec {
  // The fold reads each field's type and flag only, as the Joins of a program do (f01 4.4 item 3).
  if (recs.length > 2 && recs.every((r) => !recHasRef(r) && (!keepFills || noFill(r)))) return joinRecsFold(recs);
  return recs.reduce((x, y) => {
    tick();
    return recHasRef(x) || recHasRef(y) ? compute((c) => joinRecG(c, x, y)) : joinRec(x, y);
  });
}

function noFill(r: Rec): boolean {
  for (const f of r.fields.values()) {
    tick();
    if (f.fill !== undefined) return false;
  }
  return true;
}

/**
 * The left fold of joinRec over records with no reference and no fill, made
 * key by key: each key's type is the same sequence of Joins the fold makes,
 * with the same operands in the same order, and its other fields are known
 * from counts. The fold copies every key of the record so far at each step,
 * which is the square of the count for variants with keys of their own.
 */
function joinRecsFold(recs: readonly Rec[]): Rec {
  type Acc = { type: Type; optional: boolean; first: number; seen: number };
  const accs = new Map<string, Acc>();
  const r0 = recs[0];
  ticks(r0.fields.size);
  for (const [k, f] of r0.fields) accs.set(k, { type: f.type, optional: f.optional, first: 0, seen: 1 });
  let rest = r0.rest;
  let closable = r0.closable === true;
  for (let j = 1; j < recs.length; j++) {
    const r = recs[j];
    for (const [k, f] of r.fields) {
      tick();
      const a = accs.get(k);
      // joinField of the record so far and r; oneSide of r's field and the rest so far.
      if (a !== undefined) {
        a.type = join(a.type, f.type);
        a.optional = a.optional || f.optional;
        a.seen++;
      } else accs.set(k, { type: isNever(rest) ? f.type : join(f.type, rest), optional: true, first: j, seen: 1 });
    }
    // oneSide of a key of the record so far that r lacks, with r's rest.
    if (!isNever(r.rest)) for (const [k, a] of accs) {
      tick();
      if (a.first < j && !r.fields.has(k)) a.type = join(a.type, r.rest);
    }
    closable = (closable && (r.closable === true || isNever(r.rest))) || (r.closable === true && isNever(rest));
    rest = join(rest, r.rest);
  }
  const fields = new Map<string, Field>();
  // A key that some record after its first lacks is optional (oneSide).
  ticks(accs.size);
  for (const [k, a] of accs) fields.set(k, { type: a.type, optional: a.optional || a.seen < recs.length - a.first });
  const out: Rec = { fields, rest };
  if (closable) out.closable = true;
  return out;
}

/** A type whose only alternative is a map alternative of these variants, or null when two or more form no union. */
const recAlt = new WeakMap<Rec, Alts>();

export function mapAlt(recs: readonly Rec[]): Alts | null {
  if (recs.length === 0) return NEVER;
  if (recs.length === 1) {
    // One object for each record: what is kept of a type by the object (the Unites of a chain of tests) is found again.
    let m = recAlt.get(recs[0]);
    if (m === undefined) recAlt.set(recs[0], (m = { map: recs[0] }));
    return m;
  }
  const tag = findTag(recs);
  if (tag === null) return null;
  const u: Union = { variants: [...recs], tag };
  return { map: flatOf(u), union: u };
}

/** The type of a list of variants (f05 4.5 item 2). */
export function variantsType(recs: readonly Rec[]): Alts {
  return mapAlt(recs) ?? { map: joinRecs(recs) };
}

/** The tag type of a union: the literal set of every string of every tag set (f05 2.3 item 2). */
export function tagSetOf(v: Rec, tag: string): ReadonlySet<string> {
  return (v.fields.get(tag)!.type as Alts).str as ReadonlySet<string>;
}

// ---- unions made by taking variants out (f05 4.5) ------------------------------------

/**
 * A tagged union whose unions of fewer variants share its parts. Each variant
 * has no reference, no fill and no description, no record marked closable
 * inside a field, its rest is never, and its tag is a literal set of one string
 * or more. Each other key is in every variant with one scalar type and one
 * optional flag (shared), in one variant only (owned), or in two or more
 * variants with fields of a few types (mixed). Then flat(U) of two or more of
 * its variants is known key by key, whatever their order (f05 2.3): the tag's
 * type is the literal set of their tag strings; a shared key has its field in
 * flat(root), as the Join of equal scalar types is that type; an owned key has
 * its field in flat(root) when that variant is taken, the field of that
 * variant made optional; a mixed key is optional when a variant taken lacks it
 * or has it optional, and its type is the Join of the types it has in the
 * variants taken; the rest is never; and the flat is closable when a variant
 * taken is (f01 3.6 item 8).
 *
 * The fields of a mixed key are held in groups, one for each type by
 * structure (typeEqual) and optional flag. The fold of flat(U) joins a key's
 * types in the order of the variants; Join is commutative, associative and
 * gives a type the same by structure when it joins two types the same by
 * structure (05 4.1), so the Join of one type of each group present, in the
 * groups' order, is the fold's type by structure. `test/unions.test.ts`
 * compares the two on random unions.
 */
interface Simple {
  readonly root: Union;
  readonly flat: Rec;
  /** The number in root of the variant of each tag string. */
  readonly owner: ReadonlyMap<string, number>;
  /** The number in root of the variant of each key of one variant only. */
  readonly keyOwner: ReadonlyMap<string, number>;
  /** By variant: whether it has a key before the tag (findTag), its keys of its own, its tag strings, their size, whether closable, its size. */
  readonly early: Uint8Array;
  readonly own: Int32Array;
  readonly strs: Int32Array;
  readonly strSize: Float64Array;
  readonly closable: Uint8Array;
  readonly size: Float64Array;
  /** The mixed keys, and the number of each. */
  readonly mixed: readonly Mixed[];
  readonly mixedIndex: ReadonlyMap<string, number>;
  /** By variant: the groups it is in, one for each mixed key it has, as numbers over all mixed keys. */
  readonly groupsOf: readonly Int32Array[];
  /** The number of groups over all mixed keys, and the mixed key of each. */
  readonly groups: number;
  readonly groupKey: Int32Array;
}

/** A mixed key of a Simple: its groups, numbered from `first` over all mixed keys, in the order of their first variants. */
interface Mixed {
  readonly first: number;
  /** By group: a type of the group and its optional flag. */
  readonly types: readonly Type[];
  readonly optional: readonly boolean[];
  /** The fields made so far, by the groups present and whether optional (mixedField). */
  readonly made: Map<number, Field>;
}

/** The most groups of one mixed key: the groups present are held as the bits of a number. */
const GROUP_MAX = 30;

/** The variants of a Simple's root that a union of them has, as bits, with its counts. */
interface Taken {
  readonly s: Simple;
  readonly bits: Uint32Array;
  /** The number of variants taken. */
  readonly n: number;
  readonly strs: number;
  readonly strSize: number;
  readonly fields: number;
  readonly closables: number;
  /** The sum of the sizes of the variants (05 20.7), not saturated. */
  readonly size: number;
  /** By group: the variants taken in it; by mixed key: the variants taken that have it. Null with no mixed key. */
  readonly counts: Int32Array | null;
  readonly keyCounts: Int32Array | null;
}

const takenMemo = new WeakMap<Union, Taken | null>();

function isTaken(t: Taken, i: number): boolean {
  return (t.bits[i >>> 5] & (1 << (i & 31))) !== 0;
}

/** Whether two scalar types are one by structure: no list, map or reference in either. */
function sameScalar(a: Type, b: Type): boolean {
  if (isAny(a) || isAny(b)) return isAny(a) && isAny(b);
  if (a.list || a.map || a.refs !== undefined || b.list || b.map || b.refs !== undefined) return false;
  if (!!a.null !== !!b.null || !!a.bool !== !!b.bool || a.num !== b.num) return false;
  if (a.str !== b.str) {
    if (a.str === undefined || b.str === undefined || a.str === "string" || b.str === "string" || a.str.size !== b.str.size) return false;
    for (const x of a.str) if (!b.str.has(x)) return false;
  }
  const ao = a.opaque?.size ?? 0;
  if (ao !== (b.opaque?.size ?? 0)) return false;
  if (ao > 0) for (const x of a.opaque!) if (!b.opaque!.has(x)) return false;
  return true;
}

const closableMemo = new WeakMap<object, boolean>();

/** Whether a record marked closable stands anywhere in a type with no reference. */
function hasClosable(t: Type): boolean {
  if (isAny(t) || (t.list === undefined && t.map === undefined)) return false;
  const m = closableMemo.get(t);
  if (m !== undefined) return m;
  let out = t.list !== undefined && hasClosable(t.list);
  for (const r of out ? [] : variantsOf(t)) {
    tick();
    if (r.closable === true || hasClosable(r.rest)) out = true;
    else for (const f of r.fields.values()) {
      tick();
      if (hasClosable(f.type)) {
        out = true;
        break;
      }
    }
    if (out) break;
  }
  closableMemo.set(t, out);
  return out;
}

const fillMemo = new WeakMap<object, boolean>();

/** Whether a field that carries a fill (f01 4.4) stands anywhere in a type with no reference. */
function hasFill(t: Type): boolean {
  if (isAny(t) || (t.list === undefined && t.map === undefined)) return false;
  const m = fillMemo.get(t);
  if (m !== undefined) return m;
  let out = t.list !== undefined && hasFill(t.list);
  for (const r of out ? [] : variantsOf(t)) {
    tick();
    if (hasFill(r.rest)) out = true;
    else for (const f of r.fields.values()) {
      tick();
      if (f.fill !== undefined || hasFill(f.type)) {
        out = true;
        break;
      }
    }
    if (out) break;
  }
  fillMemo.set(t, out);
  return out;
}

/** The Taken of a union, as the root of a Simple when it is one; null when it is none. */
function takenOf(u: Union): Taken | null {
  const known = takenMemo.get(u);
  if (known !== undefined) return known;
  const t = simpleRoot(u);
  takenMemo.set(u, t);
  return t;
}

function simpleRoot(u: Union): Taken | null {
  const vs = u.variants;
  const n = vs.length;
  const tag = u.tag;
  if (n < 2 || unionHasRef(u)) return null;
  const flat = flatOf(u);
  if (flat.closable !== undefined && !vs.some((v) => v.closable === true)) return null;
  const owner = new Map<string, number>();
  const keys = new Map<string, { n: number; first: number; same: boolean }>();
  const early = new Uint8Array(n);
  const own = new Int32Array(n);
  const strs = new Int32Array(n);
  const strSize = new Float64Array(n);
  const closable = new Uint8Array(n);
  const size = new Float64Array(n);
  let sum = 0;
  let closables = 0;
  for (let i = 0; i < n; i++) {
    const v = vs[i];
    if (!isNever(v.rest)) return null;
    const tf = v.fields.get(tag);
    if (tf === undefined || tf.optional || tf.fill !== undefined) return null;
    const set = litSetOnly(tf.type);
    if (set === null || set.size === 0) return null;
    for (const x of set) {
      tick();
      if (owner.has(x)) return null;
      owner.set(x, i);
      strSize[i] += 1 + textSize(x);
    }
    strs[i] = set.size;
    for (const [k, f] of v.fields) {
      tick();
      if (f.fill !== undefined) return null;
      if (compareText(k, tag) < 0) early[i] = 1;
      if (k === tag) continue;
      const c = keys.get(k);
      if (c === undefined) keys.set(k, { n: 1, first: i, same: true });
      else {
        c.n++;
        const g = vs[c.first].fields.get(k)!;
        if (c.same && (g.optional !== f.optional || !sameScalar(g.type, f.type))) c.same = false;
      }
    }
    if (v.closable === true) {
      closable[i] = 1;
      closables++;
    }
    size[i] = recSize(v);
    sum += size[i];
  }
  const keyOwner = new Map<string, number>();
  const mixedKeys: string[] = [];
  let shared = 1;
  for (const [k, c] of keys) {
    tick();
    if (c.n === 1) {
      keyOwner.set(k, c.first);
      own[c.first]++;
    } else if (c.n === n && c.same) shared++;
    else mixedKeys.push(k);
  }
  // The flat's fields are fields of a Join: no description, no fill.
  if (flat.fields.size !== shared + keyOwner.size + mixedKeys.length) return null;
  for (const f of flat.fields.values()) {
    tick();
    if (f.desc !== undefined || f.fill !== undefined) return null;
  }
  // The groups of each mixed key: the variants that have it, by the structure of the field's type and its flag.
  const mixed: Mixed[] = [];
  const mixedIndex = new Map<string, number>();
  const lists: number[][] = vs.map(() => []);
  const groupSize: number[] = [];
  let groups = 0;
  for (const k of mixedKeys) {
    const types: Type[] = [];
    const optional: boolean[] = [];
    const byHash = new Map<number, number[]>();
    for (let i = 0; i < n; i++) {
      tick();
      const f = vs[i].fields.get(k);
      if (f === undefined) continue;
      // A fill at any depth is left to the plain rule. Equal does not see it, and the group's first type would
      // stand with its own fills where the fold's Joins, a program's, keep none (f01 4.4 item 3).
      if (hasDesc(f.type) || hasClosable(f.type) || hasFill(f.type)) return null;
      const h = mix(typeHash(f.type), f.optional ? 1 : 0);
      const same = byHash.get(h);
      let g = same?.find((j) => optional[j] === f.optional && typeEqual(types[j], f.type));
      if (g === undefined) {
        if (types.length === GROUP_MAX) return null;
        g = types.length;
        types.push(f.type);
        optional.push(f.optional);
        groupSize.push(0);
        if (same === undefined) byHash.set(h, [g]);
        else same.push(g);
      }
      lists[i].push(groups + g);
      groupSize[groups + g]++;
    }
    mixedIndex.set(k, mixed.length);
    mixed.push({ first: groups, types, optional, made: new Map() });
    groups += types.length;
  }
  const groupsOf = lists.map((l) => Int32Array.from(l));
  const groupKey = new Int32Array(groups);
  for (let m = 0; m < mixed.length; m++) groupKey.fill(m, mixed[m].first, mixed[m].first + mixed[m].types.length);
  const s: Simple = { root: u, flat, owner, keyOwner, early, own, strs, strSize, closable, size, mixed, mixedIndex, groupsOf, groups, groupKey };
  let all = 0;
  for (let i = 0; i < n; i++) all += strSize[i];
  const bits = new Uint32Array((n + 31) >>> 5);
  for (let i = 0; i < n; i++) bits[i >>> 5] |= 1 << (i & 31);
  let counts: Int32Array | null = null;
  let keyCounts: Int32Array | null = null;
  if (mixed.length > 0) {
    counts = Int32Array.from(groupSize);
    keyCounts = new Int32Array(mixed.length);
    for (let m = 0; m < mixed.length; m++) for (let g = 0; g < mixed[m].types.length; g++) keyCounts[m] += counts[mixed[m].first + g];
  }
  return { s, bits, n, strs: owner.size, strSize: all, fields: flat.fields.size, closables, size: sum, counts, keyCounts };
}

/** The mixed key numbered m in the flat of a Taken's variants: undefined when no variant taken has it. */
function mixedField(t: Taken, m: number): Field | undefined {
  const k = t.keyCounts![m];
  if (k === 0) return undefined;
  const mx = t.s.mixed[m];
  let mask = 0;
  let optional = k < t.n;
  for (let g = 0; g < mx.types.length; g++) {
    if (t.counts![mx.first + g] === 0) continue;
    mask |= 1 << g;
    if (mx.optional[g]) optional = true;
  }
  const key = mask * 2 + (optional ? 1 : 0);
  const known = mx.made.get(key);
  if (known !== undefined) return known;
  let type: Type | undefined;
  for (let g = 0; g < mx.types.length; g++) if ((mask & (1 << g)) !== 0) type = type === undefined ? mx.types[g] : join(type, mx.types[g]);
  // A field made again, by a host's code run at a test of the deadline in the Joins above, is the same by structure.
  const f: Field = { type: type!, optional };
  mx.made.set(key, f);
  return f;
}

/**
 * The map alternative of the variants of t less those numbered in `out`, as
 * mapAlt makes it of them in their order (f05 4.5 item 2); null when a key
 * before the tag may be the tag of what is left (f05 2.1). The tag of the
 * root stays a tag of any two or more of its variants.
 */
function takeOut(t: Taken, out: readonly number[]): Alts | null {
  const s = t.s;
  const bits = t.bits.slice();
  let { n, strs, strSize, fields, closables, size } = t;
  const counts = t.counts === null ? null : t.counts.slice();
  const keyCounts = t.keyCounts === null ? null : t.keyCounts.slice();
  ticks(s.groups);
  for (const i of out) {
    bits[i >>> 5] &= ~(1 << (i & 31));
    n--;
    strs -= s.strs[i];
    strSize -= s.strSize[i];
    fields -= s.own[i];
    closables -= s.closable[i];
    size -= s.size[i];
    if (counts !== null) {
      ticks(s.groupsOf[i].length);
      for (const g of s.groupsOf[i]) {
        counts[g]--;
        if (--keyCounts![s.groupKey[g]] === 0) fields--;
      }
    }
  }
  const root = s.root.variants;
  ticks(root.length);
  const vs: Rec[] = [];
  let first = -1;
  for (let i = 0; i < root.length; i++) {
    if ((bits[i >>> 5] & (1 << (i & 31))) === 0) continue;
    if (first < 0) first = i;
    vs.push(root[i]);
  }
  if (vs.length === 0) return NEVER;
  if (vs.length === 1) return { map: vs[0] };
  if (s.early[first] === 1) return null;
  const nt: Taken = { s, bits, n, strs, strSize, fields, closables, size, counts, keyCounts };
  const u: Union = { variants: vs, tag: s.root.tag };
  const tagField: Field = { type: { str: new TagSet(nt) }, optional: false };
  const flat: Rec = { fields: new TakenFields(nt, tagField), rest: s.flat.rest };
  if (closables > 0) flat.closable = true;
  takenMemo.set(u, nt);
  flatMemo.set(u, flat);
  unionRefs.set(u, false);
  refDeepMemo.set(flat, false);
  return { map: flat, union: u };
}

/** The numbers in root of the variants of t whose tag has a string of a set of `sets`, in order. */
function tagHits(t: Taken, sets: Iterable<ReadonlySet<string>>): number[] {
  const hit: number[] = [];
  for (const set of sets) {
    for (const x of set) {
      tick();
      const i = t.s.owner.get(x);
      if (i !== undefined && isTaken(t, i)) hit.push(i);
    }
  }
  hit.sort((a, b) => a - b);
  let w = 0;
  for (let r = 0; r < hit.length; r++) if (r === 0 || hit[r] !== hit[r - 1]) hit[w++] = hit[r];
  hit.length = w;
  return hit;
}

/**
 * The numbers in root of the variants of the union u that surely fit tm, by
 * the test `without` makes; null when that is not found by tags. A variant
 * whose tag strings are in no tag set of tm's variants fits none of them: its
 * tag is required, and its literal set fits none that lacks its strings.
 */
function tagWithout(u: Union, tm: Alts): number[] | null {
  const t = takenOf(u);
  if (t === null) return null;
  const ws = variantsOf(tm);
  const sets: ReadonlySet<string>[] = [];
  for (const w of ws) {
    const f = w.fields.get(u.tag);
    if (f === undefined || f.optional || f.fill !== undefined) return null;
    const set = litSetOnly(f.type);
    if (set === null) return null;
    sets.push(set);
  }
  const root = t.s.root.variants;
  return tagHits(t, sets).filter((i) => {
    for (const w of ws) {
      tick();
      if (fitsRec(root[i], w) === 1) return true;
    }
    return false;
  });
}

/** The literal set of the tag strings of a Taken's variants. */
class TagSet implements ReadonlySet<string> {
  readonly #t: Taken;

  constructor(t: Taken) {
    this.#t = t;
  }

  get size(): number {
    return this.#t.strs;
  }

  has(x: string): boolean {
    const i = this.#t.s.owner.get(x);
    return i !== undefined && isTaken(this.#t, i);
  }

  values(): SetIterator<string> {
    const t = this.#t;
    return (function* () {
      const root = t.s.root.variants;
      for (let i = 0; i < root.length; i++) if (isTaken(t, i)) yield* tagSetOf(root[i], t.s.root.tag);
    })() as unknown as SetIterator<string>;
  }

  keys(): SetIterator<string> {
    return this.values();
  }

  entries(): SetIterator<[string, string]> {
    const it = this.values();
    return (function* (): Generator<[string, string]> {
      for (const x of it) yield [x, x];
    })() as unknown as SetIterator<[string, string]>;
  }

  [Symbol.iterator](): SetIterator<string> {
    return this.values();
  }

  forEach(cb: (value: string, value2: string, set: ReadonlySet<string>) => void, thisArg?: unknown): void {
    for (const x of this.values()) cb.call(thisArg, x, x, this);
  }

  /** Its size as a literal set (05 20.7). */
  typeSize(): number {
    return this.#t.strSize;
  }
}

/** The fields of the flat of a Taken's variants: those of the root's flat that it has, the tag's its own. */
class TakenFields implements ReadonlyMap<string, Field> {
  readonly #t: Taken;
  readonly #tag: Field;

  constructor(t: Taken, tag: Field) {
    this.#t = t;
    this.#tag = tag;
  }

  get size(): number {
    return this.#t.fields;
  }

  get(k: string): Field | undefined {
    const s = this.#t.s;
    if (k === s.root.tag) return this.#tag;
    const f = s.flat.fields.get(k);
    if (f === undefined) return undefined;
    const o = s.keyOwner.get(k);
    if (o !== undefined) return isTaken(this.#t, o) ? f : undefined;
    const m = s.mixedIndex.get(k);
    return m === undefined ? f : mixedField(this.#t, m);
  }

  has(k: string): boolean {
    return this.get(k) !== undefined;
  }

  entries(): MapIterator<[string, Field]> {
    const t = this.#t;
    const tagField = this.#tag;
    return (function* (): Generator<[string, Field]> {
      const s = t.s;
      for (const [k, f] of s.flat.fields) {
        if (k === s.root.tag) {
          yield [k, tagField];
          continue;
        }
        const o = s.keyOwner.get(k);
        if (o !== undefined) {
          if (isTaken(t, o)) yield [k, f];
          continue;
        }
        const m = s.mixedIndex.get(k);
        if (m === undefined) {
          yield [k, f];
          continue;
        }
        const mf = mixedField(t, m);
        if (mf !== undefined) yield [k, mf];
      }
    })() as unknown as MapIterator<[string, Field]>;
  }

  keys(): MapIterator<string> {
    const it = this.entries();
    return (function* () {
      for (const [k] of it) yield k;
    })() as unknown as MapIterator<string>;
  }

  values(): MapIterator<Field> {
    const it = this.entries();
    return (function* () {
      for (const [, f] of it) yield f;
    })() as unknown as MapIterator<Field>;
  }

  [Symbol.iterator](): MapIterator<[string, Field]> {
    return this.entries();
  }

  forEach(cb: (value: Field, key: string, map: ReadonlyMap<string, Field>) => void, thisArg?: unknown): void {
    for (const [k, f] of this.entries()) cb.call(thisArg, f, k, this);
  }
}

/**
 * Unite(A, B) (f05 4.5), by the steps of f17 12.5 item 9, each a computation
 * of its own: 1. J = Join(A, B), whole. 2. With a reference among the
 * alternatives of A or B, J decided before step 8 of the Join is the Unite;
 * otherwise the variants are those that step 8 unfolded. 3. A variant the same
 * by structure as one taken before is dropped, each test an Equal. 4. Two or
 * more left that form a tagged union replace J's map alternative, the union's
 * flat made by flatOf.
 */
export function unite(a: Type, b: Type): Type {
  if (isAny(a) || isAny(b)) return ANY;
  if (a.refs !== undefined || b.refs !== undefined || hasRefDeep(a) || hasRefDeep(b)) return unite0(a, b);
  // With no reference, the Unite of two types is kept, as their Join is: a chain of tests made again on another
  // line Unites the same types and finds each union it made (05 20.7).
  let m = uniteMemo.get(a);
  const hit = m?.get(b);
  if (hit !== undefined) return hit;
  const out = unite0(a, b);
  if (m === undefined) uniteMemo.set(a, (m = new WeakMap()));
  m.set(b, out);
  return out;
}

const uniteMemo = new WeakMap<object, WeakMap<object, Type>>();

function unite0(a: Type, b: Type): Type {
  if (isAny(a) || isAny(b)) return ANY;
  let va: Alts = a;
  let vb: Alts = b;
  let j: Type;
  if (a.refs !== undefined || b.refs !== undefined) {
    const s8: Step8 = {};
    j = a === b && !hasDesc(a) ? a : compute((c) => joinG(c, a, b, s8));
    if (s8.a === undefined || s8.b === undefined) return j;
    va = s8.a;
    vb = s8.b;
  } else j = join(a, b);
  if (isAny(j) || !j.map) return j;
  if (va.union !== undefined && va.refs === undefined && vb.refs === undefined) {
    // J's map alternative is Join(flat(u), B's record) when B is one record (join0): the flat's first Join.
    const once = va.map === flatMemo.get(va.union) && vb.union === undefined && vb.map !== undefined && j.map !== va.map && !hasRefDeep(va) && !hasRefDeep(vb) ? j.map : null;
    const grown = uniteGrow(va.union, variantsOf(vb), once);
    if (grown !== null) return { ...withoutMap(j), ...grown };
  }
  const recs: Rec[] = [];
  // Two records with no reference are the same by structure only when their hashes are: the test of each
  // other pair is false and is no computation. With a reference in either, each test is an Equal, in order.
  const byHash = new Map<number, Rec[]>();
  let refs = false;
  for (const v of [...variantsOf(va), ...variantsOf(vb)]) {
    tick();
    const vr = recHasRef(v);
    if (refs || vr) {
      if (recs.some((w) => sameRecord(v, w))) continue;
      refs = true;
      recs.push(v);
      continue;
    }
    const h = recHash(v);
    const same = byHash.get(h);
    if (same !== undefined && same.some((w) => sameRecord(v, w))) continue;
    if (same === undefined) byHash.set(h, [v]);
    else same.push(v);
    recs.push(v);
  }
  if (recs.length < 2) return j;
  const m = mapAlt(recs);
  if (m === null) return j;
  return { ...withoutMap(j), ...m };
}

/**
 * The variants of the unions of a chain of Unites, each of which adds
 * variants to the union before it (`v is {tag: "t0"} || v is {tag: "t1"} ||
 * ...`), indexed by hash: a union of the chain is the first `variants.length`
 * of them. A Unite that extends the newest union of the chain adds to the
 * index in place.
 */
interface VariantIndex {
  readonly byHash: Map<number, Rec[]>;
  size: number;
}

const unionIndex = new WeakMap<Union, VariantIndex>();
/** Whether a variant of the union has a reference at some depth. */
const unionRefs = new WeakMap<Union, boolean>();
/** The union a union was grown from by uniteGrow, and the variants it added. */
const grownFrom = new WeakMap<Union, { from: Union; added: readonly Rec[] }>();

function unionHasRef(u: Union): boolean {
  let r = unionRefs.get(u);
  if (r === undefined) {
    r = false;
    for (const v of u.variants) {
      tick();
      if (recHasRef(v)) {
        r = true;
        break;
      }
    }
    unionRefs.set(u, r);
  }
  return r;
}

/**
 * Steps 3 and 4 of Unite (f05 4.5) when A's map alternative is the union u
 * and nothing has a reference: u's variants differ by structure, as their tag
 * sets do, so each stays; a variant of B the same by structure as one taken
 * before is dropped. When B adds variants that keep u's tag, the union is u's
 * variants and those, its tag u's, and its flat the fold of flat(u) and them,
 * as flat folds from the left (f05 2.3). The result is the map alternative
 * mapAlt makes of them. Null when this is not so: unite then takes every step.
 */
function uniteGrow(u: Union, more: readonly Rec[], once: Rec | null): Alts | null {
  if (more.length === 0 || unionHasRef(u)) return null;
  for (const v of more) {
    tick();
    if (recHasRef(v)) return null;
  }
  let ix = unionIndex.get(u);
  if (ix === undefined || ix.size !== u.variants.length) {
    // Not the newest union of an index: a new index of its variants.
    ix = { byHash: new Map(), size: 0 };
    for (const v of u.variants) {
      tick();
      const h = recHash(v);
      const same = ix.byHash.get(h);
      if (same === undefined) ix.byHash.set(h, [v]);
      else same.push(v);
    }
    ix.size = u.variants.length;
    unionIndex.set(u, ix);
  }
  const added: Rec[] = [];
  const addedByHash = new Map<number, Rec[]>();
  for (const v of more) {
    tick();
    const h = recHash(v);
    if (ix.byHash.get(h)?.some((w) => sameRecord(v, w))) continue;
    const mine = addedByHash.get(h);
    if (mine !== undefined && mine.some((w) => sameRecord(v, w))) continue;
    if (mine === undefined) addedByHash.set(h, [v]);
    else mine.push(v);
    added.push(v);
  }
  if (added.length === 0) return null;
  // The tag of u stays the tag (f05 2.1): each key before it fails for u's variants already, and so for more.
  const tag = u.tag;
  const flat = flatOf(u);
  const tags = litSetOnly(flat.fields.get(tag)!.type);
  if (tags === null) return null;
  const seen = new Set<string>();
  for (const v of added) {
    tick();
    const f = v.fields.get(tag);
    const set = f === undefined || f.optional || f.fill !== undefined ? null : litSetOnly(f.type);
    if (set === null) return null;
    for (const x of set) {
      tick();
      if (tags.has(x) || seen.has(x)) return null;
      seen.add(x);
    }
  }
  // `once`, when given, is joinRec(flat, more[0]), made for J: made again it would copy the flat's literal
  // sets, whose newest strings J's Join holds.
  let f = flat;
  if (once !== null && more.length === 1 && added.length === 1) f = once;
  else for (const v of added) {
    tick();
    f = joinRec(f, v);
  }
  ticks(u.variants.length);
  const nu: Union = { variants: [...u.variants, ...added], tag };
  flatMemo.set(nu, f);
  for (const v of added) {
    const h = recHash(v);
    const same = ix.byHash.get(h);
    if (same === undefined) ix.byHash.set(h, [v]);
    else same.push(v);
  }
  ix.size = nu.variants.length;
  unionIndex.set(nu, ix);
  unionRefs.set(nu, false);
  grownFrom.set(nu, { from: u, added });
  return { map: f, union: nu };
}

/** The variants of M in which the type of f is not disjoint from the literal set of S (f05 4.5). */
export function hitVariants(m0: Alts, f: string, strs: ReadonlySet<string>): Rec[] {
  const m = unfold(m0);
  if (isAny(m)) return [];
  // The tag of a union of takenOf: the variants whose tag strings meet S are found by the strings.
  const t = m.union !== undefined && f === m.union.tag ? takenOf(m.union) : null;
  if (t !== null) return tagHits(t, [strs]).map((i) => t.s.root.variants[i]);
  const s: Alts = { str: strs };
  return variantsOf(m).filter((v) => {
    tick();
    return !disjoint(keyType(v, f), s);
  });
}

/** The variants of M that require f with a type that surely fits the literal set of S (f05 4.5). */
export function allVariants(m0: Alts, f: string, strs: ReadonlySet<string>): Rec[] {
  const m = unfold(m0);
  if (isAny(m)) return [];
  const s: Alts = { str: strs };
  // The tag of a union of takenOf: a variant whose tag set fits S has a string in S, and only those are tested.
  const t = m.union !== undefined && f === m.union.tag ? takenOf(m.union) : null;
  const vs = t !== null ? tagHits(t, [strs]).map((i) => t.s.root.variants[i]) : variantsOf(m);
  return vs.filter((v) => {
    tick();
    const fl = v.fields.get(f);
    return fl !== undefined && !fl.optional && surelyFits(fl.type, s);
  });
}

/** The type of a key in a record (f05 4.5 item 1). */
export function keyType(r: Rec, k: string): Type {
  return r.fields.get(k)?.type ?? r.rest;
}
