// The Core checker: the type rules of 05-types.md sections 5 to 18.
//
// It runs after the static rules (05 22, src/eval/static.ts), whose
// resolution says what every name and call refers to. Each value binding has
// a slot, and the checker keeps a type for each slot. A fact {p} is a path
// key in a set. Long flat forms (a chain of binary operators, a chain of
// steps, an `else` chain, `const` lines) are checked by loops (20.6).

import type * as A from "../syntax/ast.ts";
import type { Source } from "../syntax/source.ts";
import { catalogMessage } from "../eval/failure.ts";
import { fieldReadHint, methodHint } from "../library/feedback.ts";
import type { HintKind, Offered } from "../library/feedback.ts";
import { compareText, PARAM_LIMIT } from "../value/value.ts";
import type { Diagnostic } from "../syntax/diagnostic.ts";
import type { Span } from "../syntax/source.ts";
import type { Resolution } from "../eval/static.ts";
import { higherOrder, typedLambda } from "../eval/static.ts";
import { isNullOnly } from "./typetext.ts";
import type { SigNode, TypeNode } from "./typetext.ts";
import {
  ANY, BOOL, FLOAT, INT, NEVER, NULL, STRING, alternatives, depth, falsyPart, finiteValues, fits, fromNode, hasNull,
  hasOpaque, isAny, isNever, join, joinAll, kindCount, lit, listOf, merge, mergeInto, nonnull, overlap, record, recordValues, recordValuesWithin,
  truthyPart, withNull, mapOf, opaque, hasAny, typeSize, SIZE_LIMIT, TypeAcc, surelyFits, disjoint, without, printType, unite, hitVariants, allVariants, variantsType, tagSetOf,
  unfold, PairLimit, refType, pastBound, printCut, cutWith, PrintKeys, VARIANT_LIMIT,
} from "./type.ts";
import type { Alts, Field, Fit, Rec, Type, Union } from "./type.ts";
import { CATALOG } from "../generated/messages.ts";
import { MAX_LINKS, overChain } from "../syntax/chains.ts";
import { CheckStop, tick, tickNode, tickNow, ticks } from "./budget.ts";
import type { StopTemplate } from "./budget.ts";

/** A signature the checker calls (13.1). */
export interface CheckSig {
  name: string;
  kind: "library" | "host";
  /** The receiver type of a method, or null for a function. */
  recv: TypeNode | null;
  sig: SigNode;
  /** `filter` and `find` (13.8). */
  narrows: boolean;
  /** Tested argument positions (10.1). */
  tested: number[];
  /** Rendered argument positions (05 13.5): an argument the entry renders as text. */
  renders: number[];
  /** The names the signature's type text is read against, when not the environment's (f04 3.4 item 1). */
  scope?: { opaque: ReadonlySet<string>; named?: ReadonlyMap<string, Type> };
}

export interface CheckEnv {
  opaque: ReadonlySet<string>;
  /** Package F4: the named types (f04 3.3). */
  named?: ReadonlyMap<string, Type>;
  variables: ReadonlyMap<string, Type>;
  /** Host functions by full name. */
  functions: ReadonlyMap<string, CheckSig>;
  /** Library functions by name. */
  library: ReadonlyMap<string, CheckSig>;
  /** Library methods: kind (`string`, `list`, `map`), then name. */
  libraryMethods: ReadonlyMap<string, ReadonlyMap<string, CheckSig>>;
  /** Methods of opaque types: type name, then method name. */
  methods: ReadonlyMap<string, ReadonlyMap<string, CheckSig>>;
  /** The rejected check classes (17). */
  reject: ReadonlySet<string>;
  /** Package F14: the host facts someNotNull, each the list of its members (f14 2). */
  facts?: readonly (readonly string[])[];
  /**
   * The three counts of 20.9 (03 3.6.1): the most links of one chain, variants
   * of one union a program makes, and merges of one map literal. Absent, the
   * defaults: 256, 256 and 32.
   */
  counts?: { chain: number; variants: number; merges: number };
}

export interface Site {
  class: string;
  span: Span;
}

export interface CheckResult {
  /** The program's type; meaningful only when there is no diagnostic. */
  type: Type;
  sites: Site[];
  diagnostics: Diagnostic[];
  /** Spans of nodes at a `dynamic` site, for the class of a run failure (18.3). */
  dynamicSpans: Set<SpanKey>;
  /** Spans of the nodes that hold a `host` site (18.3, 18.5: `function-error`). */
  hostSpans: Set<SpanKey>;
  /** Spans of the nodes that hold a `value` site (f04 6.6: a failed `as`). */
  valueSpans: Set<SpanKey>;
  /** Package F12: the type of each node checked, and of each slot, for assist (f12 3). */
  types: ReadonlyMap<object, Type>;
  slotTypes: readonly (Type | undefined)[];
  /** Package F16 slice D2: the checked result type of each entry point, by name (f16 12.6). */
  entryTypes: ReadonlyMap<string, Type>;
  /** 05 20.8: the check passed its deadline or was cancelled; its one diagnostic says which. */
  stopped?: StopTemplate;
}

export type Expected = { kind: "none" } | { kind: "type"; type: Type } | { kind: "condition" };

/** The key of a member path of one step or more starts with PATH_ID (Checker.childPath). */
const PATH_ID = "\u0004";
/**
 * Facts are keys: a path (the presence fact {p}) or, with package F4, a fact
 * of `is` (f04 6.4): TYPE_FACT, `=` or `!`, `1` or `0` for field-test origin
 * (f05 5.2, 5.3, R435), the path, TYPE_SEP, and the type's printed text, so
 * that two facts about one type by structure and origin are one key.
 */
const TYPE_FACT = "\u0001";
const TYPE_SEP = "\u0002";
/** Package F14: the fact null(p) about a member path p is NULL_FACT and p's key (f14 4.1). */
const NULL_FACT = "\u0003";

/** A part of a KeySet: keys in the order they were added. It never changes once made. */
interface Layer {
  readonly keys: readonly string[];
  /** For a layer of SMALL keys or more; a smaller one is searched in order. */
  readonly set: ReadonlySet<string> | null;
  /** The facts of `is` among the keys, by path, in order; made when first read. */
  byPath?: Map<string, string[]>;
  /** For applyTypeFacts: by path, a type before this layer's facts about the path and after them. */
  memo?: Map<string, WeakMap<object, Type>>;
}

/**
 * A set of keys in the order they were added, which never changes: adding
 * keys makes a new set that shares the parts of the old one. It is held as a
 * few layers whose sizes at least halve from the oldest to the newest, merged
 * as a binary counter is, so a set extended one key at a time along a chain
 * of n tests costs n log n in all, where a copy at each test costs n².
 * `base` and `delta`: the set this one was made from and the keys it added.
 */
class KeySet implements Iterable<string> {
  static readonly EMPTY = new KeySet([], 0, null, []);
  readonly layers: readonly Layer[];
  readonly size: number;
  readonly base: KeySet | null;
  readonly delta: readonly string[];

  private constructor(layers: readonly Layer[], size: number, base: KeySet | null, delta: readonly string[]) {
    this.layers = layers;
    this.size = size;
    this.base = base;
    this.delta = delta;
  }

  static of(keys: Iterable<string>): KeySet {
    return KeySet.EMPTY.add(keys);
  }

  has(k: string): boolean {
    for (let i = this.layers.length - 1; i >= 0; i--) {
      const l = this.layers[i];
      if (l.set !== null ? l.set.has(k) : l.keys.includes(k)) return true;
    }
    return false;
  }

  /** The KeySet that withFacts made from facts `withOf` and this set: one kept, the last. */
  withOf: KeySet | undefined = undefined;
  withOut: KeySet | undefined = undefined;

  *[Symbol.iterator](): Iterator<string> {
    for (const l of this.layers) yield* l.keys;
  }

  /** This set with the keys not in it added, in their order: this set itself when none is new. */
  add(keys: Iterable<string>): KeySet {
    const list: readonly string[] = Array.isArray(keys) ? keys : [...keys];
    let fresh: string[] | null = null;
    let set: Set<string> | null = null;
    for (const k of list) {
      tick();
      if ((set !== null ? set.has(k) : fresh !== null && fresh.includes(k)) || this.has(k)) continue;
      if (fresh === null) fresh = [k];
      else fresh.push(k);
      // A long list of new keys is searched by a set from here on.
      if (set !== null) set.add(k);
      else if (fresh.length === SMALL) set = new Set(fresh);
    }
    if (fresh === null) return this;
    // The sets of a long chain of tests are all kept: each array is made at its length, as a copy is, with no room
    // to grow (an array that grew by push keeps room for more).
    if (fresh.length > 1) fresh = fresh.slice();
    // The layers' sizes keep falling by powers of two from the oldest: at most log2(n) + 1 of them, each key
    // copied at most once for each power of two it climbs.
    const layers: Layer[] = this.layers.concat([{ keys: fresh, set }]);
    while (layers.length >= 2 && Math.clz32(layers[layers.length - 1].keys.length) <= Math.clz32(layers[layers.length - 2].keys.length)) {
      const b = layers.pop()!;
      const a = layers.pop()!;
      const ks = a.keys.concat(b.keys);
      ticks(ks.length);
      layers.push({ keys: ks, set: ks.length < SMALL ? null : new Set(ks) });
    }
    return new KeySet(layers.slice(), this.size + fresh.length, this, fresh);
  }

  /** The keys of this set that are in b, in this set's order: this set itself when all are. */
  intersect(b: KeySet): KeySet {
    if (this.size === 0 || b.size === 0) return KeySet.EMPTY;
    const kept: string[] = [];
    for (const k of this) {
      tick();
      if (b.has(k)) kept.push(k);
    }
    return kept.length === this.size ? this : KeySet.of(kept);
  }
}

/** A layer of fewer keys than this has no set of its own. */
const SMALL = 8;

type Facts = KeySet;
const NO_FACTS: Facts = KeySet.EMPTY;
/** T(c) and F(c) (10.5): each a KeySet of fact keys. */
type TF = { t: KeySet; f: KeySet };
const NO_TF: TF = { t: KeySet.EMPTY, f: KeySet.EMPTY };

/**
 * The type of each node at its first check: the type the node has last, or
 * the first of another when it was checked again (f12 3.12). Its order is the
 * order of the first checks, as `types` keeps a key where it was first set.
 */
class FirstTypes implements ReadonlyMap<object, Type> {
  private readonly last: ReadonlyMap<object, Type>;
  private readonly first: ReadonlyMap<object, Type>;
  constructor(last: ReadonlyMap<object, Type>, first: ReadonlyMap<object, Type>) {
    this.last = last;
    this.first = first;
  }
  get size(): number {
    return this.last.size;
  }
  get(e: object): Type | undefined {
    return this.first.get(e) ?? this.last.get(e);
  }
  has(e: object): boolean {
    return this.last.has(e);
  }
  *entries(): MapIterator<[object, Type]> {
    for (const [e, t] of this.last) yield [e, this.first.get(e) ?? t];
  }
  keys(): MapIterator<object> {
    return this.last.keys();
  }
  *values(): MapIterator<Type> {
    for (const [, t] of this.entries()) yield t;
  }
  [Symbol.iterator](): MapIterator<[object, Type]> {
    return this.entries();
  }
  forEach(f: (t: Type, e: object, m: ReadonlyMap<object, Type>) => void, self?: unknown): void {
    for (const [e, t] of this.entries()) f.call(self, t, e, this);
  }
}

/** A span as one value, equal for equal spans (spanKey). */
export type SpanKey = number | string;

const SPAN_PACK = 67_108_864;

/**
 * A span as one value: two spans have one key when their starts and ends are
 * equal. Offsets of a parsed source are at most 1,048,576 (01 2.1 item 4; the
 * source limit cannot be raised, 03 3.6.1), but a host may compile a tree it
 * built, with any offsets. Offsets from 0 to 2^26 - 1 are packed into one
 * number, exactly, since 2^52 is below 2^53; any other span has a text key.
 */
export function spanKey(s: Span): SpanKey {
  const { start, end } = s;
  return start >= 0 && start < SPAN_PACK && end >= 0 && end < SPAN_PACK && Number.isInteger(start) && Number.isInteger(end)
    ? start * SPAN_PACK + end
    : `${start}:${end}`;
}

/** The type of the error value (14.2). */
export function errorValueType(): Type {
  const codes = CATALOG.filter((e) => e.phase === "run" && e.caught === true).map((e) => e.code);
  return record([
    ["code", { type: lit(...codes), optional: false }],
    ["data", { type: ANY, optional: false }],
    ["message", { type: STRING, optional: false }],
    ["path", { type: { list: { num: "int", str: "string" }, null: true }, optional: false }],
  ]);
}

const ERROR_TYPE = errorValueType();

interface DiagRec {
  code: string;
  span: Span;
  class?: string;
  /** The template of the message and its parameters (f08 3.5). */
  template?: string;
  params?: Record<string, unknown>;
}

/** A parameter of kind `text`: the source text at a span (f08 3.2). */
export class TextAt {
  readonly span: Span;
  constructor(span: Span) {
    this.span = span;
  }
}

/** The canonical text of an operator (03 3.8.3). */
function opText(op: string): string {
  return op === "not-in" ? "not in" : op;
}

interface SiteRec {
  class: string;
  span: Span;
  owners: Span[];
}

/** The owners of a site record once they are in the spans of the check's result. */
const NO_OWNERS: Span[] = [];

interface Mark {
  d: number;
  s: number;
}

/** The most code points of lambda text a program checks (05 20.3, "Lambda text"). */
export const TEXT_LIMIT = 4_194_304;

/** The most entries of one map literal that are a spread or a computed key (05 20.9). */
export const MERGE_LIMIT = 32;

/** The lambda text of 05 20.3 passed its limit, at a span: the check ends there. */
class TextLimit extends Error {
  readonly span: Span;
  constructor(span: Span) {
    super("the program checks more than 4194304 code points of lambda text");
    this.span = span;
  }
}

/**
 * Check a program. `sourceLength`: the code points of its source, when the
 * program's spans may pass its end, as in a program that assist repaired (f12
 * 3.3); otherwise the length of `source`, if given.
 */
export function check(program: A.Program, res: Resolution, env: CheckEnv, expected: Expected, staticDiags: Diagnostic[], source?: Source, entryExpected?: ReadonlyMap<string, Type>, sourceLength?: number): CheckResult {
  const c = new Checker(res, env, sourceLength ?? source?.length ?? Infinity);
  let t: Type;
  try {
    // 05 20.8 item 5: the first test is made before any node, so a deadline of zero fails every check.
    tick();
    // 05 20.9: a chain past a host's lower limit is tested before any other rule of the check, and it is the
    // only diagnostic: no site, and the program has no type. The parse applied 256 already.
    const chain = env.counts?.chain ?? MAX_LINKS;
    if (chain < MAX_LINKS) {
      const n = overChain([program], chain);
      if (n !== null) {
        const d: Diagnostic = { phase: "check", code: "check-limit", span: sp(n.span), message: catalogMessage("check-limit", "chain", { limit: chain }) };
        return { type: NEVER, sites: [], diagnostics: [d], dynamicSpans: new Set(), hostSpans: new Set(), valueSpans: new Set(), types: c.typesOf(), slotTypes: c.slotTypesOf(), entryTypes: c.entryTypesOf() };
      }
    }
    t = c.program(program, expected, entryExpected);
    // The result is made inside the stop's bounds, each loop tested, and the last test is made after it: a
    // stop that comes while it is made still fails the check (05 20.8 item 4).
    return finish(c, t, staticDiags, source);
  } catch (e) {
    if (e instanceof CheckStop) {
      // 05 20.8 item 4: the check ends; its diagnostics are this one alone, with no span.
      const d: Diagnostic = { phase: "check", code: "check-limit", message: catalogMessage("check-limit", e.template, {}) };
      return { type: NEVER, sites: [], diagnostics: [d], dynamicSpans: new Set(), hostSpans: new Set(), valueSpans: new Set(), types: c.typesOf(), slotTypes: c.slotTypesOf(), entryTypes: c.entryTypesOf(), stopped: e.template };
    }
    let span: Span;
    let template: string;
    if (e instanceof PairLimit) {
      span = e.span ?? program.result?.span ?? program.span;
      template = "pairs";
    } else if (e instanceof TextLimit) {
      span = e.span;
      template = "text";
    } else throw e;
    // f17 12.5 item 7 and 05 20.3: past the bound of pairs, or past the limit of lambda text, the check ends;
    // its diagnostics are this one alone, and the static rules' stand.
    const diags: Diagnostic[] = [...staticDiags, { phase: "check", code: "check-limit", span: sp(span), message: catalogMessage("check-limit", template, {}) }];
    diags.sort((a, b) => a.span!.start - b.span!.start || a.span!.end - b.span!.end || cmp(a.code, b.code));
    return { type: NEVER, sites: [], diagnostics: diags, dynamicSpans: new Set(), hostSpans: new Set(), valueSpans: new Set(), types: c.typesOf(), slotTypes: c.slotTypesOf(), entryTypes: c.entryTypesOf() };
  }
}

/** The result of a check that ended: its diagnostics and sites, each listed once, in order. */
function finish(c: Checker, t: Type, staticDiags: Diagnostic[], source: Source | undefined): CheckResult {
  const diags: Diagnostic[] = [...staticDiags];
  ticks(staticDiags.length);
  const seen = new Set(staticDiags.map((d) => `${d.code}:${d.span!.start}:${d.span!.end}`));
  for (const d of c.diags) {
    tick();
    const k = `${d.code}:${d.span.start}:${d.span.end}`;
    if (seen.has(k)) continue;
    seen.add(k);
    const out: Diagnostic = { phase: "check", code: d.code, span: d.span, message: checkMessage(d, source) };
    if (d.class !== undefined) out.class = d.class;
    diags.push(out);
  }
  ticks(diags.length);
  diags.sort((a, b) => a.span!.start - b.span!.start || a.span!.end - b.span!.end || cmp(a.code, b.code));
  // The sites seen, by class: a site of a class at a span is listed once.
  const siteSeen = new Map<string, Set<SpanKey>>();
  const sites: Site[] = [];
  const dynamicSpans = new Set<SpanKey>();
  const hostSpans = new Set<SpanKey>();
  const valueSpans = new Set<SpanKey>();
  for (const s of c.sites) {
    tick();
    const k = spanKey(s.span);
    if (s.class === "dynamic") {
      dynamicSpans.add(k);
      for (const o of s.owners) dynamicSpans.add(spanKey(o));
    }
    if (s.class === "host") hostSpans.add(k);
    if (s.class === "value") valueSpans.add(k);
    let seen = siteSeen.get(s.class);
    if (seen === undefined) siteSeen.set(s.class, (seen = new Set()));
    if (seen.has(k)) continue;
    seen.add(k);
    // The checker's own record, which no one else holds, is the site: a long chain has a site at each step.
    s.owners = NO_OWNERS;
    sites.push(s);
  }
  ticks(sites.length);
  sites.sort((a, b) => a.span.start - b.span.start || a.span.end - b.span.end || cmp(a.class, b.class));
  // A callback's result is at a `dynamic` site on the lambda's body (18.3).
  const extra: SpanKey[] = [];
  for (const { body, call } of c.callbacks) {
    tick();
    if (dynamicSpans.has(spanKey(body))) extra.push(spanKey(call));
  }
  for (const k of extra) dynamicSpans.add(k);
  // The last test reads the clock now: a check that gives a result had not passed its deadline here.
  tickNow();
  return { type: t, sites, diagnostics: diags, dynamicSpans, hostSpans, valueSpans, types: c.typesOf(), slotTypes: c.slotTypesOf(), entryTypes: c.entryTypesOf() };
}

function cmp(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

function sp(s: Span): Span {
  return { start: s.start, end: s.end };
}

function spanOf(a: Span, b: Span): Span {
  return { start: a.start, end: b.end };
}

/**
 * A lambda argument: a Lambda node, or the name of a const-bound lambda; with
 * package F17, step E3, also the name of a function parameter, `fn` its
 * function type (f17 13.1). `self`: the name is a reference of the lambda to
 * its own name (05 22.5). `higher`: a higher-order lambda, which f17 13.2
 * rule 8 reports, and which is not checked (13.3).
 */
type LambdaArg =
  | { lambda: A.Lambda; id: number | null; span: Span; self: boolean; higher: boolean; fn: null }
  | { lambda: null; id: null; span: Span; self: false; higher: false; fn: FnSig };

/**
 * Package F17, step E3: a function type as the checker reads it (f17 13.1,
 * 13.3). A listed type or a result with a static diagnostic is null: it is
 * fitted by nothing, and what it would bind is `never` (f16 3.3 item 2).
 */
export interface FnSig {
  param: A.Param;
  words: string[];
  params: (Type | null)[];
  /** The span of each listed type. */
  spans: Span[];
  result: Type | "unknown" | null;
}

/** The function type of a function parameter (f17 13.1). */
export function fnSigOf(p: A.Param, res: Resolution): FnSig {
  const fn = p.fn!;
  return {
    param: p,
    words: fn.params.map((q) => q.word),
    params: fn.params.map((q) => res.annTypes.get(q.type) ?? null),
    spans: fn.params.map((q) => q.type.span),
    result: fn.result === null ? "unknown" : (res.annTypes.get(fn.result) ?? null),
  };
}

/** The printed function type of a function parameter (f17 13.1): a type with a static diagnostic prints as `never`. */
export function printFnType(p: A.Param, res: Resolution): string {
  const s = fnSigOf(p, res);
  const t = (x: Type | null) => printType(x ?? NEVER);
  return `(${s.words.map((w, i) => `${w}: ${t(s.params[i])}`).join(", ")}) => ${s.result === "unknown" ? "unknown" : t(s.result)}`;
}

/** Printed function type cut to `limit` code points, stopping type printing at the cut (f12 3.12 item 1, R440). */
export function printFnTypeCut(p: A.Param, res: Resolution, limit: number): string {
  const s = fnSigOf(p, res);
  return cutWith(limit, (w) => {
    w.w("(");
    for (let i = 0; i < s.words.length; i++) {
      if (i > 0) w.w(", ");
      w.w(s.words[i]);
      w.w(": ");
      w.type(s.params[i] ?? NEVER);
    }
    w.w(") => ");
    if (s.result === "unknown") w.w("unknown");
    else w.type(s.result ?? NEVER);
  });
}

/**
 * How a lambda's body is checked (13.9, f16 3.4): with the values a library
 * function or method passes (`lib`), at a call by name (`call`), once where it
 * is written (`once`), or with no use (`nouse`).
 */
type Mode = "lib" | "call" | "once" | "nouse";

/** f16 3.4: a const-bound lambda with at least one annotation, and every parameter annotated. */
function checkedOnce(l: A.Lambda): boolean {
  return l.params.every((p) => p.type !== null || p.fn !== null) && (l.params.length > 0 || l.result !== null);
}

class Checker {
  readonly diags: DiagRec[] = [];
  readonly sites: SiteRec[] = [];
  /** Each lambda body checked as an argument of a call, with the call's span (18.3). */
  readonly callbacks: { body: Span; call: Span }[] = [];
  private readonly res: Resolution;
  private readonly env: CheckEnv;
  private readonly slotTypes: Type[] = [];
  /** The type of a string literal, by its string. */
  private readonly litTypes = new Map<string, Type>();

  /** Package F12: the type of each node at the first check that reached it (f12 3.12, 3.13). */
  typesOf(): ReadonlyMap<object, Type> {
    return new FirstTypes(this.types, this.firstTypes);
  }

  /** The type a node had at its first check, for a node checked again to another type; else `types` has it. */
  private readonly firstTypes = new Map<object, Type>();

  private setType(e: object, t: Type): void {
    const was = this.types.get(e);
    if (was !== undefined && was !== t && !this.firstTypes.has(e)) this.firstTypes.set(e, was);
    this.types.set(e, t);
  }

  /** Package F12: the type each slot got at the first check that bound it (f12 3.12). */
  slotTypesOf(): readonly (Type | undefined)[] {
    return this.firstSlotTypes;
  }

  private readonly firstSlotTypes: (Type | undefined)[] = [];
  private readonly types = new Map<object, Type>();
  private readonly factsMemo = new Map<object, TF>();
  /** Sites are dropped while this is above 0 (14.1, 13.9). */
  private drop = 0;
  /** The facts in force where each const-bound lambda was written. */
  private readonly lambdaFacts = new Map<number, Facts>();
  private readonly used = new Set<number>();
  /** Package F16: the result type of each lambda checked once (f16 3.4). */
  private readonly onceTypes = new Map<number, Type>();
  /** Package F16 slice D2: the checked result type of each entry point, by name (f16 12.6). */
  private readonly entryTypes = new Map<string, Type>();
  private entryExpected: ReadonlyMap<string, Type> | undefined;

  entryTypesOf(): ReadonlyMap<string, Type> {
    return this.entryTypes;
  }

  /** f16 3.4, 12.3: a const-bound lambda checked once (including zero-parameter exported entry points). */
  private isCheckedOnce(l: A.Lambda, id: number): boolean {
    return l.params.every((p) => p.type !== null || p.fn !== null) && (this.res.exportedLambdas.has(id) || l.params.length > 0 || l.result !== null);
  }
  /** Package F16: a fit at an annotation, where a fit that uses `any` does not hold (f16 3.3). */
  private strict = false;
  private uses = 0;
  /** The code points of lambda text checked so far (05 20.3, "Lambda text"). */
  private text = 0;
  /** expanded nesting of a node = node.level + offset (20.2). */
  private offset = 0;

  /** Package F14: for each member, the host facts it is a member of (f14 1.1). */
  private readonly memberFacts = new Map<string, (readonly string[])[]>();

  /** The end of the source: a span past it holds no text (05 20.3). */
  private readonly sourceEnd: number;

  constructor(res: Resolution, env: CheckEnv, sourceEnd: number) {
    this.res = res;
    this.env = env;
    this.sourceEnd = sourceEnd;
    for (const f of env.facts ?? []) for (const m of new Set(f)) {
      if (!this.memberFacts.has(m)) this.memberFacts.set(m, []);
      this.memberFacts.get(m)!.push(f);
    }
    // A read of the name as a value is not a use, nor a reference in its own body or defaults (13.9).
    for (const [id, r] of res.refs) if (r.k === "lambda" && res.lambdaArgs.has(id) && !res.recursive.has(id)) this.used.add(r.id);
    for (const [node, t] of res.targets) if (t.k === "lambda" && !(node.kind === "Call" && res.recursive.has(node))) this.used.add(t.id);
  }

  // ---- diagnostics and sites -----------------------------------------------

  private diag(code: string, span: Span, cls?: string, template?: string, params?: Record<string, unknown>): void {
    const d: DiagRec = { code, span: sp(span) };
    if (cls !== undefined) d.class = cls;
    if (template !== undefined) d.template = template;
    if (params !== undefined) d.params = params;
    this.diags.push(d);
  }

  /** Package F19: the library entries the environment offers (f19 1.1). */
  private offered(): Offered {
    return { functions: this.env.library, methods: this.env.libraryMethods };
  }

  /** A diagnostic of no class, with its template (f08 3.5). */
  private say(code: string, span: Span, template: string, params: Record<string, unknown> = {}): void {
    this.diag(code, span, undefined, template, params);
  }

  /** `maybe-null` at a span, with the type there (f08 3.5 item 3). */
  private maybeNull(span: Span, t: Type): void {
    this.say("maybe-null", span, "default", { text: new TextAt(span), type: printCut(t) });
  }

  /** `kind`, by its template (f08 3.5 item 4). */
  private kind(span: Span, template: string, params: Record<string, unknown> = {}): void {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(params)) out[k] = isTypeLike(v) ? printCut(v as Type) : v;
    this.say("kind", span, template, out);
  }

  /** The name a `value` or `host` site's `may-fail` names; null for the site of an `as` (f08 3.5 item 7). */
  private siteName: string | null = null;

  /** Record a site. For a rejected `dynamic` site, returns true: the node takes the type never (17). */
  private site(cls: string, span: Span, ...owners: Span[]): boolean {
    if (this.drop > 0) return false;
    if (this.env.reject.has(cls)) {
      if (cls === "dynamic") {
        this.diag("unchecked", span, "dynamic", "default", { text: new TextAt(span) });
        return true;
      }
      const template = cls === "value" ? (this.siteName === null ? "test" : "value") : cls;
      this.diag("may-fail", span, cls, template, { name: this.siteName ?? "" });
      return false;
    }
    // The spans are the nodes' own, which nothing changes; `owners` is this call's own array.
    this.sites.push({ class: cls, span, owners });
    return false;
  }

  private mark(): Mark {
    return { d: this.diags.length, s: this.sites.length };
  }

  private rollback(m: Mark): void {
    this.diags.length = m.d;
    this.sites.length = m.s;
  }

  /** A tested position (10.1, 10.2). */
  private tested(t: Type, span: Span): void {
    if (!this.env.reject.has("constant-condition")) return;
    if (isAny(t) || isNever(t)) return;
    // The type is printed only for a diagnostic.
    const params = () => ({ text: new TextAt(span), type: printCut(t) });
    if (isNever(falsyPart(t))) this.diag("always-truthy", span, "constant-condition", "default", params());
    else if (isNever(truthyPart(t))) this.diag("always-falsy", span, "constant-condition", "default", params());
  }

  // ---- paths and facts (10.3 to 10.5) ---------------------------------------

  /**
   * The key of a member path of at least one step: PATH_ID and a number, one
   * for each path, made by the path it extends and its last key. A key that
   * held the whole path would make each step of a chain of n steps read and
   * hash a key of length n, n² in all.
   */
  private childPath(parent: string, key: string): string {
    const k = parent + PATH_ID + key;
    let c = this.pathKids.get(k);
    if (c === undefined) {
      c = PATH_ID + (this.pathUp.size + 1).toString(36);
      this.pathKids.set(k, c);
      this.pathUp.set(c, parent);
      this.pathRoot.set(c, this.pathRoot.get(parent) ?? parent);
    }
    return c;
  }

  /**
   * The key of a path made already, or null. A fact names only paths made
   * before it, so a path not made yet has no fact, and no path it starts has.
   */
  private madePath(parent: string, key: string): string | null {
    return this.pathKids.get(parent + PATH_ID + key) ?? null;
  }

  /** Each path of a step, by the key of the path it extends, PATH_ID and its last key. */
  private readonly pathKids = new Map<string, string>();
  /** The path that a path of a step extends. */
  private readonly pathUp = new Map<string, string>();
  /** The variable or slot a path of a step starts from: its key. */
  private readonly pathRoot = new Map<string, string>();

  /** Each key with the prefixes of the paths among them (10.3): a fact about a path is a fact about each path it extends. */
  private expandFacts(keys: Iterable<string>): string[] {
    const out: string[] = [];
    for (const k of keys) {
      tick();
      if (!k.startsWith(PATH_ID)) {
        out.push(k);
        continue;
      }
      const up: string[] = [];
      for (let p: string | undefined = this.pathUp.get(k); p !== undefined; p = this.pathUp.get(p)) {
        tick();
        up.push(p);
      }
      for (let i = up.length - 1; i >= 0; i--) out.push(up[i]);
      out.push(k);
    }
    return out;
  }

  private pathOf(e: A.Expr): string | null {
    let steps: string[] = [];
    let x: A.Expr = e;
    for (;;) {
      if (x.kind === "OptChain") x = x.x;
      else if (x.kind === "Member") {
        steps.push(x.name);
        x = x.x;
      } else if (x.kind === "Index" && x.index.kind === "String") {
        steps.push(x.index.value);
        x = x.x;
      } else break;
    }
    if (x.kind !== "Ident") return null;
    const r = this.res.refs.get(x);
    if (r === undefined || r.k === "lambda" || r.k === "fn") return null;
    const root = r.k === "slot" ? `s${r.slot}` : `v${r.name}`;
    steps = steps.reverse();
    let p = root;
    for (const s of steps) {
      tick();
      p = this.childPath(p, s);
    }
    return p;
  }

  /**
   * f with the facts of `keys` added: a path with each of its prefixes. For
   * a KeySet made by adding keys to another, the set is f with the other's
   * facts, then the keys added, in that order, as a Set made from f and then
   * `keys` is; that set is kept, so the facts of a long chain of `&&` or `||`
   * are added one operand at a time, not again at each operand.
   */
  private withFacts(f: Facts, keys: KeySet | readonly string[]): Facts {
    if (Array.isArray(keys)) return keys.length === 0 ? f : f.add(this.expandFacts(keys));
    const ks = keys as KeySet;
    if (ks.size === 0) return f;
    const chain: KeySet[] = [];
    let l: KeySet | null = ks;
    let out: Facts | undefined;
    while (l !== null && l.size > 0) {
      tick();
      if (l.withOf === f) {
        out = l.withOut;
        break;
      }
      chain.push(l);
      l = l.base;
    }
    let cur = out ?? f;
    for (let i = chain.length - 1; i >= 0; i--) {
      tick();
      const c = chain[i];
      cur = cur.add(this.expandFacts(c.base === null ? [...c] : c.delta));
      c.withOf = f;
      c.withOut = cur;
    }
    return cur;
  }

  /** T(c) and F(c) (10.5), as path keys. */
  private facts(e: A.Expr): TF {
    tick();
    const memo = this.factsMemo.get(e);
    if (memo !== undefined) return memo;
    const vol = this.volatile;
    let out: TF = NO_TF;
    const p = this.pathOf(e);
    if (p !== null) out = { t: KeySet.of([p]), f: KeySet.EMPTY };
    else if (e.kind === "As") {
      // f04 6.4: the facts of `p is T`.
      const q = this.pathOf(e.x);
      const t = this.res.asTypes.get(e);
      if (e.form === "is" && q !== null && t !== undefined && t !== null) {
        const nullable = hasNull(t);
        // A reference whose definition is `any` is read through its unfolding (f17 12.5), as `any` is: no fact on null.
        const tt = [this.typeFact("=", q, t), ...(!nullable && !isAny(unfold(t)) ? [q] : [])];
        const ff = [this.typeFact("!", q, t), ...(nullable ? [q] : [])];
        // f14 4.2: `p is T`, T exactly null, gives null(p) beside them.
        const n = this.nullFact(e.x);
        if (n !== null && isExactlyNull(t)) tt.push(n);
        out = { t: KeySet.of(tt), f: KeySet.of(ff) };
      }
    } else if (e.kind === "Unary" && e.op === "!") {
      const d = this.facts(e.x);
      out = { t: d.f, f: d.t };
    } else if (e.kind === "Binary") {
      if (e.op === "==" || e.op === "!=") {
        const q = e.y.kind === "Null" ? this.pathOf(e.x) : e.x.kind === "Null" ? this.pathOf(e.y) : null;
        if (q !== null) {
          // f14 4.2: a member path also gives null(p) on the other side.
          const n = this.nullFact(e.y.kind === "Null" ? e.x : e.y);
          const nul = n === null ? KeySet.EMPTY : KeySet.of([n]);
          const qs = KeySet.of([q]);
          out = e.op === "!=" ? { t: qs, f: nul } : { t: nul, f: qs };
        }
        // f05 5.2: a test of a field against a string literal.
        else if (e.y.kind === "String") out = this.fieldTest(e.x, new Set([e.y.value]), e.op === "!=");
        else if (e.x.kind === "String") out = this.fieldTest(e.y, new Set([e.x.value]), e.op === "!=");
      } else if ((e.op === "in" || e.op === "not-in") && e.y.kind === "List" && e.y.items.length > 0 && e.y.items.every((it) => it.kind === "String")) {
        out = this.fieldTest(e.x, new Set(e.y.items.map((it) => (it as A.StringLit).value)), e.op === "not-in");
      } else if (e.op === "&&" || e.op === "||") {
        // A long chain of && and || is a left spine: walk it by a loop.
        const spine: A.Binary[] = [];
        let x: A.Expr = e;
        while (x.kind === "Binary" && (x.op === "&&" || x.op === "||") && !this.factsMemo.has(x)) {
          tick();
          spine.push(x);
          x = x.x;
        }
        let acc = this.facts(x);
        for (let i = spine.length - 1; i >= 0; i--) {
          const n = spine[i];
          const d = this.facts(n.y);
          // A union adds the keys of the right to those of the left: the left's set is shared, not copied.
          acc =
            n.op === "&&"
              ? { t: acc.t.add(d.t), f: acc.f.intersect(d.f) }
              : { t: this.orFacts(acc.t, d.t), f: acc.f.add(d.f) };
          this.factsMemo.set(n, acc);
        }
        out = acc;
      }
    }
    // A fact of a test of a field depends on the types where it stands: not kept.
    if (this.volatile === vol) this.factsMemo.set(e, out);
    return out;
  }

  /** Bumped whenever a fact is made from the types where a test stands (f05 5.2). */
  private volatile = 0;

  /** The receiver path p and key f of a path q with at least one step (f05 5.2 item 1). */
  private fieldPath(q: A.Expr): { p: string; pNode: A.Expr; key: string } | null {
    const full = this.pathOf(q);
    if (full === null) return null;
    const qq = q.kind === "OptChain" ? q.x : q;
    let key: string;
    if (qq.kind === "Member") key = qq.name;
    else if (qq.kind === "Index" && qq.index.kind === "String") key = qq.index.value;
    else return null;
    const p = this.pathOf(qq.x);
    if (p === null) return null;
    return { p, pNode: qq.x, key };
  }

  /** Whether a test of a field about p gives facts: M is a union, or a record with such a fact in force (f05 5.2 item 3). */
  private fieldFactsHold(m: Type, _p: string): boolean {
    // f17 12.5: a rule that reads a type's record or variants reads its unfolding.
    const u = unfold(m);
    if (isAny(u) || !u.map) return false;
    if (u.union) return true;
    return this.narrowedByField.has(m);
  }

  /** The types that a fact of a test of a field gave a path (f05 5.2 item 3). */
  private readonly narrowedByField = new WeakSet<object>();

  /** T and F of `q == L`, `q in [...]` (f05 5.2); `negated` swaps them. */
  private fieldTest(q: A.Expr, strs: ReadonlySet<string>, negated: boolean): TF {
    const fp = this.fieldPath(q);
    if (fp === null) return NO_TF;
    const pt = this.types.get(fp.pNode);
    if (pt === undefined || !this.fieldFactsHold(pt, fp.p)) return NO_TF;
    this.volatile++;
    const m = pt as Alts;
    // f17 12.5 item 10: a rule of facts never ends the check. A computation of the test past the bound of pairs
    // (hit, all, the type of the variants) gives the test no fact.
    return pastBound<TF>(() => {
      const hit = hitVariants(m, fp.key, strs);
      const all = allVariants(m, fp.key, strs);
      const yes = hit.length > 0 ? KeySet.of([this.typeFact("=", fp.p, variantsType(hit), true), fp.p]) : KeySet.EMPTY;
      const no = all.length > 0 ? KeySet.of([this.typeFact("!", fp.p, variantsType(all), true)]) : KeySet.EMPTY;
      return negated ? { t: no, f: yes } : { t: yes, f: no };
    }, () => NO_TF);
  }

  // ---- the facts of `is` (package F4, f04 6.4) ------------------------------

  private readonly factTypes = new Map<string, { kind: "=" | "!"; path: string; type: Type; field: boolean }>();
  /** The printed text of a fact's type, as a number: two facts about one type by structure are one key. */
  private readonly printKeys = new PrintKeys();

  private typeFact(kind: "=" | "!", path: string, type: Type, field = false): string {
    // 05 10.4, f04 6.4 item 3, R435: two facts are the same only when they agree on field-test origin.
    const key = `${TYPE_FACT}${kind}${field ? "1" : "0"}${path}${TYPE_SEP}${this.printKeys.of(type)}`;
    if (!this.factTypes.has(key)) this.factTypes.set(key, { kind, path, type, field });
    return key;
  }

  /** T(d || e): ∩, except that one conforms fact about p on each side joins (f04 6.4 item 4). */
  private orFacts(a: KeySet, b: KeySet): KeySet {
    const conforms = (xs: KeySet) => {
      const by = new Map<string, string[]>();
      for (const x of xs) {
        tick();
        const tf = this.factTypes.get(x);
        if (tf === undefined || tf.kind !== "=") continue;
        if (!by.has(tf.path)) by.set(tf.path, []);
        by.get(tf.path)!.push(x);
      }
      return by;
    };
    const ca = conforms(a);
    const cb = conforms(b);
    const out: string[] = [];
    for (const x of a) {
      tick();
      const tf = this.factTypes.get(x);
      if (tf !== undefined && tf.kind === "=") {
        const as = ca.get(tf.path)!;
        const other = cb.get(tf.path);
        if (as.length === 1 && other !== undefined && other.length === 1) {
          // f05 5.4 item 1: Unite, not Join, provided both agree on field-test origin (R435).
          // f17 12.5 item 10: a Unite past the bound of pairs, in any of its computations, gives no conforms
          // fact about the path, as when a side has none. f05 5.4 item 4: so does a Unite whose union has
          // more than 256 variants. Only the union the Unite makes can be over: the variants it takes are
          // those of A and B, and Join makes no union (f05 2.6 item 5).
          const o = this.factTypes.get(other[0])!;
          if (tf.field === o.field) {
            const u = pastBound<Type | null>(() => unite(tf.type, o.type), () => null);
            if (u !== null && (isAny(u) || u.union === undefined || u.union.variants.length <= (this.env.counts?.variants ?? VARIANT_LIMIT))) out.push(this.typeFact("=", tf.path, u, tf.field));
          }
        }
        continue;
      }
      if (b.has(x)) out.push(x);
    }
    return KeySet.of(out);
  }

  /**
   * The facts of `is` about one path, applied in order (f04 6.4). The facts
   * of a path are found by the index of each layer, and what each layer's
   * facts make of a type is kept: a read under facts that grew by one fact
   * since the last read applies that fact, not every fact again.
   */
  private applyTypeFacts(t: Type, path: string, f: Facts): Type {
    if (this.factTypes.size === 0) return t;
    for (const layer of f.layers) {
      tick();
      if (layer.keys.length < SMALL) {
        // A small layer keeps no index and no memo: its keys are read in order, and stepMemo keeps each fact's step.
        for (const k of layer.keys) {
          tick();
          if (!k.startsWith(TYPE_FACT)) continue;
          const tf = this.factTypes.get(k);
          if (tf !== undefined && tf.path === path) t = this.applyFact(t, k);
        }
        continue;
      }
      const ks = this.layerFacts(layer).get(path);
      if (ks === undefined) continue;
      let m = layer.memo?.get(path);
      const hit = m?.get(t);
      if (hit !== undefined) {
        t = hit;
        continue;
      }
      const t0 = t;
      for (const k of ks) {
        tick();
        t = this.applyFact(t, k);
      }
      if (layer.memo === undefined) layer.memo = new Map();
      if (m === undefined) layer.memo.set(path, (m = new WeakMap()));
      m.set(t0, t);
    }
    return t;
  }

  /** The facts of `is` among a layer's keys, by path, in order. */
  private layerFacts(layer: Layer): Map<string, string[]> {
    let by = layer.byPath;
    if (by === undefined) {
      by = new Map();
      for (const k of layer.keys) {
        tick();
        if (!k.startsWith(TYPE_FACT)) continue;
        const tf = this.factTypes.get(k);
        if (tf === undefined) continue;
        const xs = by.get(tf.path);
        if (xs === undefined) by.set(tf.path, [k]);
        else xs.push(k);
      }
      layer.byPath = by;
    }
    return by;
  }

  /** What one fact of `is` makes of a type, kept by the type and the fact: one fact, or a map of several. */
  private stepMemo = new WeakMap<object, { k: string; t: Type } | Map<string, Type>>();

  private applyFact(t0: Type, k: string): Type {
    const m = this.stepMemo.get(t0);
    if (m instanceof Map) {
      const hit = m.get(k);
      if (hit !== undefined) return hit;
    } else if (m !== undefined && m.k === k) return m.t;
    const tf = this.factTypes.get(k)!;
    let t = t0;
    // f17 12.5 item 10: past the bound of pairs, p does not surely fit T and has the type T; in without, a test
    // that passes it does not hold, and the alternative or variant stays.
    if (tf.kind === "=") t = pastBound(() => surelyFits(t0, tf.type), () => false) ? t0 : tf.type;
    else t = without(t0, tf.type, true);
    if (tf.field) {
      // A type a fact of a test of a field gave: such a fact is in force at p (f05 5.2 item 3).
      if (t === t0 || this.narrowedByField.has(t) === false) t = { ...t };
      this.narrowedByField.add(t);
    }
    if (m === undefined) this.stepMemo.set(t0, { k, t });
    else if (m instanceof Map) m.set(k, t);
    else this.stepMemo.set(t0, new Map([[m.k, m.t], [k, t]]));
    return t;
  }

  /** `x as T`, `x is T` (f04 6.3), given the type of its subject. */
  private asOp(e: A.As, s: Type): Type {
    const t = this.res.asTypes.get(e);
    const isForm = e.form === "is";
    if (t === undefined || t === null) return isForm ? BOOL : NEVER;
    if (isNever(s)) return isForm ? BOOL : t;
    if (surelyFits(s, t)) {
      if (isForm && this.env.reject.has("constant-condition")) this.diag("always-truthy", e.span, "constant-condition", "test", { text: new TextAt(e.span), type: printCut(s) });
      return isForm ? BOOL : t;
    }
    if (disjoint(s, t)) {
      if (!isForm) this.say("never-conforms", e.span, "default", { found: printCut(s), expected: printCut(t) });
      else if (this.env.reject.has("constant-condition")) this.diag("always-falsy", e.span, "constant-condition", "test", { text: new TextAt(e.span), type: printCut(s) });
      return isForm ? BOOL : t;
    }
    if (!isForm) {
      this.siteName = null;
      this.site("value", e.span);
    }
    return isForm ? BOOL : t;
  }

  // ---- program, blocks, consts ----------------------------------------------

  program(p: A.Program, expected: Expected, entryExpected?: ReadonlyMap<string, Type>): Type {
    this.entryExpected = entryExpected;
    let f: Facts = NO_FACTS;
    for (const c of p.consts) f = this.constLine(c, f);
    if (p.result === null) return NEVER;
    const res = p.result;
    const t = this.synth(res, f);
    // f17 12.5 item 7: the fit of the program's result to the expected result is on the result.
    at(res.span, () => {
      if (expected.kind === "condition") this.tested(t, res.span);
      else if (expected.kind === "type") this.fitForm(res, expected.type, () => "result-mismatch");
    });
    return t;
  }

  /** A const line; a computation past the bound in what it does after its value is checked is on the value (f17 12.5 item 7). */
  private constLine(c: A.Const, f: Facts): Facts {
    tick();
    return at(c.value.span, () => this.constLine0(c, f));
  }

  private constLine0(c: A.Const, f: Facts): Facts {
    if (c.value.kind === "Lambda") {
      const l = c.value;
      const id = this.res.lambdas.indexOf(l);
      this.lambdaFacts.set(id, f);
      if (this.isCheckedOnce(l, id)) {
        // f16 3.4, 12.3: checked once, where it is written, under the facts there; its sites are kept.
        // One check against 20.3, and its nesting where it is written against 20.2; a check-limit is on the whole lambda.
        // Package F17 (f17 11.3): a typed lambda's result type is its result annotation, known before its body
        // is checked, so a self-reference in the body has it.
        if (typedLambda(l)) this.onceTypes.set(id, this.res.annTypes.get(l.result!) ?? NEVER);
        const resType = this.useLimit(l, l.level - 1, l.span) ? this.lambdaBody(l, [], f, "once") : NEVER;
        this.onceTypes.set(id, resType);
        if (c.exported && c.pattern.kind === "NamePat" && c.pattern.name !== null) {
          this.entryTypes.set(c.pattern.name, resType);
          const want = this.entryExpected?.get(c.pattern.name);
          if (want !== undefined) {
            // f16 12.3 item 5: fit T through its form against expected at lam.Body (allowing `any` with a dynamic site).
            at(l.body.span, () => {
              if (l.result === null) this.fitForm(l.body, want, () => "result-mismatch");
              else this.fitSimple(resType, want, l.body.span, "result-mismatch");
            });
          }
        }
        return f;
      }
      if (!this.used.has(id)) {
        // No use: checked once, parameters `any`, sites dropped (13.9).
        this.drop++;
        this.lambdaBody(c.value, c.value.params.map(() => ({ given: true, type: ANY })), f, "nouse");
        this.drop--;
      }
      return f;
    }
    const v = this.synth(c.value, f);
    if (c.type !== null) {
      // f16 3.3: the value fits the annotation, surely; the name is bound to the annotation.
      const t = this.res.annTypes.get(c.type) ?? null;
      if (t === null) {
        this.failedPattern(c.pattern, f);
        return f;
      }
      this.fitStrict(c.value, t, () => "result-mismatch");
      this.bindPattern(c.pattern, t, c.value.span, f);
      return f;
    }
    this.bindPattern(c.pattern, v, c.value.span, f);
    return f;
  }

  private block(consts: A.Const[], result: A.Expr, f: Facts): Type {
    for (const c of consts) f = this.constLine(c, f);
    return this.synth(result, f);
  }

  // ---- patterns (12) ----------------------------------------------------------

  private setSlot(node: object, t: Type): void {
    const s = this.res.slots.get(node);
    if (s !== undefined && s >= 0) {
      this.slotTypes[s] = t;
      // f12 3.12: a lambda checked more than once gives assist the type of its first check.
      if (this.firstSlotTypes[s] === undefined) this.firstSlotTypes[s] = t;
    }
  }

  private neverNames(p: A.Pattern): void {
    if (p.kind === "NamePat") this.setSlot(p, NEVER);
    else if (p.kind === "MapPat") {
      for (const fl of p.fields) this.setSlot(fl, NEVER);
      if (p.rest !== null) this.setSlot(p.rest, NEVER);
    } else {
      for (const e of p.elems) this.setSlot(e.pat, NEVER);
      if (p.rest !== null) this.setSlot(p.rest, NEVER);
    }
  }

  /** A pattern with nothing to read: every name is `never`, and each default is still checked (12.2). */
  private failedPattern(p: A.Pattern, f: Facts): void {
    this.neverNames(p);
    if (p.kind === "MapPat") for (const fl of p.fields) if (fl.default !== null) this.synth(fl.default, f);
    if (p.kind === "ListPat") for (const e of p.elems) if (e.default !== null) this.synth(e.default, f);
  }

  private bindPattern(p: A.Pattern, v: Type, valueSpan: Span, f: Facts): void {
    if (p.kind === "NamePat") {
      this.setSlot(p, v);
      return;
    }
    if (hasNull(v)) {
      this.maybeNull(valueSpan, v);
      v = nonnull(v);
    }
    const owners = [p.span, ...(p.kind === "MapPat" ? p.fields.map((x) => x.span) : p.elems.map((x) => x.span))];
    // f17 12.5: the pattern reads the unfolding; a message prints the type as it is.
    const u = unfold(v);
    if (isAny(u)) {
      if (this.site("dynamic", valueSpan, ...owners)) {
        this.failedPattern(p, f);
        return;
      }
      // Every name is `any`; defaults are still checked.
      if (p.kind === "MapPat") {
        for (const fl of p.fields) {
          let t: Type = ANY;
          if (fl.default !== null) t = join(ANY, this.synth(fl.default, f));
          this.setSlot(fl, t);
        }
      } else {
        for (const e of p.elems) {
          let t: Type = ANY;
          if (e.default !== null) t = join(ANY, this.synth(e.default, f));
          // 12.4: the index site on each element without a default.
          else this.site("index", e.pat.span);
          this.setSlot(e.pat, t);
        }
      }
      if (p.rest !== null) this.setSlot(p.rest, ANY);
      return;
    }
    if (isNever(u)) {
      this.failedPattern(p, f);
      return;
    }
    if (p.kind === "MapPat") {
      if (kindCount(u) !== 1 || !u.map) {
        this.kind(valueSpan, "pattern-map", { type: v });
        this.failedPattern(p, f);
        return;
      }
      const r = u.map;
      for (const fl of p.fields) {
        let t: Type;
        if (fl.default !== null) {
          const read = this.readKey(r, fl.key, true, fl.keySpan, fl.keySpan, false, [p.span, fl.span]);
          const d = this.synth(fl.default, f);
          t = this.sizeLimit(join(nonnull(read), d), valueSpan);
        } else {
          // 12.4: the dynamic site of an unlisted key is on the key in the pattern.
          t = this.readKey(r, fl.key, false, fl.keySpan, fl.keySpan, false, [p.span, fl.span], undefined, true);
        }
        this.setSlot(fl, t);
      }
      if (p.rest !== null) {
        const named = new Set(p.fields.map((x) => x.key));
        const fields = new Map([...r.fields].filter(([k]) => !named.has(k)));
        this.setSlot(p.rest, { map: { fields, rest: r.rest } });
      }
      return;
    }
    if (kindCount(u) !== 1 || !u.list) {
      this.kind(valueSpan, "pattern-list", { type: v });
      this.failedPattern(p, f);
      return;
    }
    const elem = u.list;
    for (const e of p.elems) {
      if (e.default !== null) {
        const d = this.synth(e.default, f);
        this.setSlot(e.pat, this.sizeLimit(join(nonnull(elem), d), valueSpan));
      } else {
        this.site("index", e.pat.span);
        this.setSlot(e.pat, elem);
      }
    }
    if (p.rest !== null) this.setSlot(p.rest, v);
  }

  // ---- expressions ------------------------------------------------------------

  synth(e: A.Expr, f: Facts): Type {
    // 05 20.8 item 3: the deadline and the signal are tested at each node.
    tickNode();
    // f17 12.5 item 7: a computation past the bound is on the innermost node whose check is in progress.
    const t = at(e.span, () => this.synth0(e, f));
    this.setType(e, t);
    return t;
  }

  private synth0(e: A.Expr, f: Facts): Type {
    switch (e.kind) {
      case "Number":
        return Number.isSafeInteger(e.value) ? INT : FLOAT;
      case "String": {
        // Types are values, so the literals of one string share one type.
        let t = this.litTypes.get(e.value);
        if (t === undefined) this.litTypes.set(e.value, (t = lit(e.value)));
        return t;
      }
      case "Bool":
        return BOOL;
      case "Null":
        return NULL;
      case "Bad":
        return NEVER;
      case "As":
      case "Binary":
        return this.operators(e, f);
      case "Ident":
        return this.ident(e, f);
      case "Template":
        for (const part of e.parts) {
          tick();
          if (typeof part === "string") continue;
          this.rendered(part, this.synth(part, f), [e.span]);
        }
        return STRING;
      case "List":
        return this.list(e, f);
      case "Map":
        return this.map(e, f);
      case "Unary":
        return this.unary(e, f);
      case "Cond":
        return this.cond(e, f);
      case "Block":
        return this.block(e.consts, e.result, f);
      case "Match":
        return this.match(e, f);
      case "Try":
        return this.tryExpr(e, f);
      case "Call":
        return this.call(e, f);
      case "OptChain":
      case "Member":
      case "Index":
      case "MethodCall":
      case "Each":
        return this.chain(e, f);
    }
  }

  private ident(e: A.Ident, f: Facts): Type {
    const r = this.res.refs.get(e);
    // A function is never read as a value (f17 13.2 rule 4): that read is a static diagnostic.
    if (r === undefined || r.k === "lambda" || r.k === "fn") return NEVER;
    let t = r.k === "slot" ? (this.slotTypes[r.slot] ?? NEVER) : (this.env.variables.get(r.name) ?? NEVER);
    const key = r.k === "slot" ? `s${r.slot}` : `v${r.name}`;
    if (f.has(key)) t = nonnull(t);
    t = this.applyTypeFacts(t, key, f);
    // f14 5.1: a member whose host fact has every other member null is not null.
    if (r.k !== "slot") {
      const hfs = this.memberFacts.get(r.name);
      if (hfs !== undefined && hfs.some((hf) => hf.every((m) => m === r.name || f.has(NULL_FACT + "v" + m)))) t = nonnull(t);
    }
    return t;
  }

  /** null(p) for an expression that is a member path p, or null (f14 4.1 item 1). */
  private nullFact(e: A.Expr): string | null {
    if (e.kind !== "Ident" || this.memberFacts.size === 0) return null;
    const r = this.res.refs.get(e);
    if (r === undefined || r.k !== "var" || !this.memberFacts.has(r.name)) return null;
    return NULL_FACT + "v" + r.name;
  }

  /** N(a): the null facts where the left operand a of `??` gave null (f14 4.4). */
  private nullFacts(a: A.Expr): KeySet {
    const memo = this.nMemo.get(a);
    if (memo !== undefined) return memo;
    // The left spine of `??`, walked by a loop.
    const spine: A.Binary[] = [];
    let x: A.Expr = a;
    while (x.kind === "Binary" && x.op === "??" && !this.nMemo.has(x)) {
      spine.push(x);
      x = x.x;
    }
    let acc: KeySet = this.nMemo.get(x) ?? (x.kind === "Binary" && x.op === "??" ? KeySet.EMPTY : this.nullFact(x) === null ? KeySet.EMPTY : KeySet.of([this.nullFact(x)!]));
    for (let i = spine.length - 1; i >= 0; i--) {
      acc = acc.add(this.nullFacts(spine[i].y));
      this.nMemo.set(spine[i], acc);
    }
    if (spine.length === 0) this.nMemo.set(a, acc);
    return acc;
  }

  private readonly nMemo = new Map<A.Expr, KeySet>();

  /** A rendered expression (05 7.3): opaque is `kind`, any is a `dynamic` site. */
  private rendered(e: A.Expr, t: Type, owners: Span[]): void {
    if (hasOpaque(t)) this.kind(e.span, "rendered", { type: t });
    else if (hasAny(t)) this.site("dynamic", e.span, ...owners);
  }

  /** The size limit (05 20.7): `check-limit` on the node, which then has type never. */
  private sizeLimit(t: Type, span: Span): Type {
    return typeSize(t) > SIZE_LIMIT ? this.sizeFail(span) : t;
  }

  private sizeFail(span: Span): Type {
    this.say("check-limit", span, "size");
    return NEVER;
  }

  private depthLimit(t: Type, span: Span): Type {
    if (depth(t, 70) > 64) {
      this.say("check-limit", span, "depth");
      return NEVER;
    }
    return t;
  }

  private list(e: A.List, f: Facts): Type {
    // The item types are joined once, at the end (05 20.7).
    const acc = new TypeAcc();
    const add = (t: Type) => acc.add(t);
    for (const it of e.items) {
      if (it.kind !== "Spread") {
        add(this.synth(it, f));
        continue;
      }
      let t = this.synth(it.value, f);
      if (hasNull(t)) {
        this.maybeNull(it.value.span, t);
        t = nonnull(t);
      }
      const u = unfold(t);
      if (isAny(u)) {
        if (!this.site("dynamic", it.value.span, it.span)) add(ANY);
      } else if (isNever(u)) {
        // nothing
      } else if (kindCount(u) === 1 && u.list) add(u.list);
      else this.kind(it.value.span, "spread-list", { type: t });
    }
    if (acc.size() + 1 > SIZE_LIMIT) return this.sizeFail(e.span);
    return this.depthLimit(listOf(acc.type()), e.span);
  }

  private map(e: A.MapLit, f: Facts): Type {
    // 05 20.9: at most 32 entries that are a spread or a computed key, counted as written before any entry is
    // checked. Over it, the literal has type never and nothing inside it is checked.
    let merges = 0;
    for (const en of e.entries) if (en.kind === "Spread" || en.key.kind === "expr") merges++;
    ticks(e.entries.length);
    const limit = this.env.counts?.merges ?? MERGE_LIMIT;
    if (merges > limit) {
      this.say("check-limit", e.span, "merges", { limit });
      return NEVER;
    }
    let r: Rec = { fields: new Map(), rest: NEVER };
    // The fields of *r* are a map made here, which no other type holds: an entry is written into
    // it. Without this each entry copies the fields before it, and the work is the square of the count.
    // Merge gives a map of its own, which takes the place of `own`.
    let own: Map<string, Field> = r.fields as Map<string, Field>;
    // The keys of `own` set since the last Merge with `any` (null: every key). Each other field is what that
    // Merge made, `any` with its mark kept, and a Merge with `any` again leaves it as it is.
    let fresh: string[] | null = [];
    for (const en of e.entries) {
      tick();
      if (en.kind === "Spread") {
        let t = this.synth(en.value, f);
        if (hasNull(t)) {
          this.maybeNull(en.value.span, t);
          t = nonnull(t);
        }
        const u = unfold(t);
        if (isAny(u)) {
          if (!this.site("dynamic", en.value.span, en.span)) {
            // merge(r, any) (4.3), written into `own`: each field any, its mark kept, in its place; the rest any.
            const ks = fresh ?? [...own.keys()];
            ticks(ks.length);
            for (const k of ks) own.set(k, { type: ANY, optional: own.get(k)!.optional });
            fresh = [];
            r = { fields: own, rest: ANY };
          }
        } else if (isNever(u)) {
          // nothing
        } else if (kindCount(u) === 1 && u.map) {
          if (isNever(u.map.rest)) {
            r = { fields: own, rest: mergeInto(own, r.rest, u.map) };
            if (fresh !== null) for (const k of u.map.fields.keys()) fresh.push(k);
          } else {
            r = merge(r, u.map);
            own = r.fields as Map<string, Field>;
            fresh = null;
          }
        } else this.kind(en.value.span, "spread-map", { type: t });
        continue;
      }
      if (en.key.kind === "expr") {
        let k = this.synth(en.key.expr, f);
        const v = this.synth(en.value, f);
        if (hasNull(k)) {
          this.maybeNull(en.key.expr.span, k);
          k = nonnull(k);
        }
        const fit = fits(k, STRING);
        if (fit === 0) this.kind(en.key.expr.span, "key", { type: k });
        else if (fit === 2) this.site("dynamic", en.key.expr.span, en.span);
        r = merge(r, { fields: new Map(), rest: v });
        own = r.fields as Map<string, Field>;
        fresh = null;
        continue;
      }
      const key = en.key.kind === "word" ? en.key.text : en.key.value;
      const v = this.synth(en.value, f);
      own.set(key, { type: v, optional: false });
      fresh?.push(key);
    }
    return this.sizeLimit(this.depthLimit({ map: r }, e.span), e.span);
  }

  private unary(e: A.Unary, f: Facts): Type {
    let t = this.synth(e.x, f);
    if (e.op === "!") {
      this.tested(t, e.x.span);
      return BOOL;
    }
    if (hasNull(t)) {
      this.maybeNull(e.x.span, t);
      t = nonnull(t);
    }
    if (isAny(unfold(t))) return this.site("dynamic", e.x.span, e.span) ? NEVER : ANY;
    if (fits(t, FLOAT) === 0) {
      this.kind(e.x.span, "operand", { op: "-", type: t });
      return NEVER;
    }
    return t;
  }

  // ---- binary operators (8) -----------------------------------------------------

  /**
   * A binary operator, `as` or `is`. The left operand of each opens no level
   * (01 13.1, f04 2.8), so a run of them is a left spine, checked by a loop
   * (20.6): the innermost left operand, then each operator outward.
   */
  private operators(e: A.Binary | A.As, f: Facts): Type {
    const spine: (A.Binary | A.As)[] = [];
    let x: A.Expr = e;
    while (x.kind === "Binary" || x.kind === "As") {
      tick();
      spine.push(x);
      x = x.x;
    }
    let t = this.synth(x, f);
    for (let i = spine.length - 1; i >= 0; i--) {
      tickNode();
      const n = spine[i];
      const a = t;
      t = at(n.span, () => (n.kind === "As" ? this.asOp(n, a) : this.binaryOp(n, a, f)));
      this.setType(n, t);
    }
    return t;
  }

  /** One binary operator, given the type of its left operand. */
  private binaryOp(n: A.Binary, a: Type, f: Facts): Type {
    switch (n.op) {
      case "&&": {
        this.tested(a, n.x.span);
        const b = this.synth(n.y, this.withFacts(f, this.facts(n.x).t));
        return this.sizeLimit(join(falsyPart(a), b), n.span);
      }
      case "||": {
        this.tested(a, n.x.span);
        const b = this.synth(n.y, this.withFacts(f, this.facts(n.x).f));
        return this.sizeLimit(join(truthyPart(a), b), n.span);
      }
      case "??":
        // f14 4.4: b is checked under N(a).
        return this.sizeLimit(join(nonnull(a), this.synth(n.y, this.memberFacts.size === 0 ? f : this.withFacts(f, this.nullFacts(n.x)))), n.span);
      case "==":
      case "!=": {
        const b = this.synth(n.y, f);
        if (!overlap(a, b) && !isNever(a) && !isNever(b) && !isExactlyNull(a) && !isExactlyNull(b)) this.say("never-equal", n.span, "equality", { left: printCut(a), right: printCut(b) });
        return BOOL;
      }
      case "in":
      case "not-in":
        return this.inOp(n, a, this.synth(n.y, f));
      default:
        return this.arith(n, a, this.synth(n.y, f));
    }
  }

  /** The null and `any` rules of 8.3 for one operand. Returns its type, and whether it was `any`. */
  private operand(t: Type, x: A.Expr, n: A.Binary): { t: Type; any: boolean; never: boolean } {
    if (hasNull(t)) {
      this.maybeNull(x.span, t);
      t = nonnull(t);
    }
    if (isAny(unfold(t))) {
      if (this.site("dynamic", x.span, n.span)) return { t: NEVER, any: false, never: true };
      return { t: ANY, any: true, never: false };
    }
    return { t, any: false, never: isNever(t) };
  }

  private arith(n: A.Binary, at: Type, bt: Type): Type {
    const a = this.operand(at, n.x, n);
    const b = this.operand(bt, n.y, n);
    const op = n.op;
    const isNum = (e: A.Expr, v: number | null) => e.kind === "Number" && (v === null || e.value !== v);
    if (op === "+" || op === "<" || op === "<=" || op === ">" || op === ">=") {
      const order = op !== "+";
      const fa = fits(a.t, FLOAT) !== 0;
      const sa = fits(a.t, STRING) !== 0;
      const fb = fits(b.t, FLOAT) !== 0;
      const sb = fits(b.t, STRING) !== 0;
      let bad = false;
      if (!fa && !sa) {
        this.kind(n.x.span, "operand", { op, type: a.t });
        bad = true;
      }
      if (!fb && !sb) {
        this.kind(n.y.span, "operand", { op, type: b.t });
        bad = true;
      }
      if (!bad && ((fa && !sa && sb && !fb) || (sa && !fa && fb && !sb))) {
        this.kind(n.span, "operands", { op, left: a.t, right: b.t });
        bad = true;
      }
      if (order) return BOOL;
      if (bad) return NEVER;
      if (a.any || b.any) return ANY;
      if (fits(a.t, INT) !== 0 && fits(b.t, INT) !== 0) return INT;
      if (fa && fb) return FLOAT;
      return STRING;
    }
    if (op === "**") {
      let bad = false;
      if (fits(a.t, FLOAT) === 0) {
        this.kind(n.x.span, "operand", { op, type: a.t });
        bad = true;
      }
      if (fits(b.t, INT) === 0) {
        this.kind(n.y.span, "exponent", { type: b.t });
        bad = true;
      }
      if (!(n.y.kind === "Number" || isNum(n.x, 0))) this.site("divide", n.span);
      if (bad) return NEVER;
      if (a.any || b.any) return ANY;
      return fits(a.t, INT) !== 0 && n.y.kind === "Number" ? INT : FLOAT;
    }
    // -, *, /, %
    let bad = false;
    if (fits(a.t, FLOAT) === 0) {
      this.kind(n.x.span, "operand", { op, type: a.t });
      bad = true;
    }
    if (fits(b.t, FLOAT) === 0) {
      this.kind(n.y.span, "operand", { op, type: b.t });
      bad = true;
    }
    if (op === "/") {
      if (n.y.kind === "Number" && n.y.value === 0) this.say("zero-divisor", n.y.span, "default");
      if (!isNum(n.y, 0)) this.site("divide", n.span);
    }
    if (op === "%" && !isNum(n.y, 0)) this.site("divide", n.span);
    if (bad) return NEVER;
    if (a.any || b.any) return ANY;
    if (op === "/") return FLOAT;
    return fits(a.t, INT) !== 0 && fits(b.t, INT) !== 0 ? INT : FLOAT;
  }

  private inOp(n: A.Binary, at: Type, bt: Type): Type {
    let a = at;
    let b = bt;
    if (hasNull(b)) {
      this.maybeNull(n.y.span, b);
      b = nonnull(b);
    }
    const ub = unfold(b);
    if (isAny(ub)) {
      this.site("dynamic", n.y.span, n.span);
      return BOOL;
    }
    if (isNever(ub)) return BOOL;
    if (kindCount(ub) === 1 && ub.list) {
      if (!overlap(a, ub.list) && !isNever(a) && !isNever(ub.list) && !isExactlyNull(a) && !isExactlyNull(ub.list)) this.say("never-equal", n.span, "in", { left: printCut(a), right: printCut(b) });
      return BOOL;
    }
    if (kindCount(ub) === 1 && (ub.str || ub.map)) {
      // The left side "must fit string; null is maybe-null" (8.4): with a list
      // on the right, a null left operand is allowed (questions file, ts S4).
      if (hasNull(a)) {
        this.maybeNull(n.x.span, a);
        a = nonnull(a);
      }
      const fit = fits(a, STRING);
      if (fit === 0) this.kind(n.x.span, "in-left", { op: opText(n.op), type: a });
      else if (fit === 2) this.site("dynamic", n.x.span, n.span);
      return BOOL;
    }
    this.kind(n.y.span, "in-right", { op: opText(n.op), type: b });
    return BOOL;
  }

  // ---- choice (11) ----------------------------------------------------------------

  private cond(e: A.Cond, f: Facts): Type {
    const conds: A.Cond[] = [];
    const thens: Type[] = [];
    let c: A.Expr = e;
    let facts = f;
    while (c.kind === "Cond") {
      conds.push(c);
      const tt = this.synth(c.test, facts);
      this.tested(tt, c.test.span);
      const fc = this.facts(c.test);
      thens.push(this.synth(c.then, this.withFacts(facts, fc.t)));
      facts = this.withFacts(facts, fc.f);
      c = c.else;
    }
    // Each Cond's type is the Join of the branches from it on: tested from the
    // innermost outward (05 20.7), with one accumulating Join.
    let acc = new TypeAcc();
    acc.add(this.synth(c, facts));
    for (let k = conds.length - 1; k >= 0; k--) {
      tickNode();
      // `c ? a : b` is Join(A, B) (11.1): the branch is the left operand.
      // A computation past the bound is on the innermost Cond whose Join it is (f17 12.5 item 7).
      at(conds[k].span, () => acc.add(thens[k], true));
      if (acc.size() > SIZE_LIMIT) {
        this.say("check-limit", conds[k].span, "size");
        acc = new TypeAcc();
      }
    }
    return acc.type();
  }

  private litType(l: A.Literal): Type {
    switch (l.kind) {
      case "Number":
        return Number.isSafeInteger(l.value) ? INT : FLOAT;
      case "String":
        return lit(l.value);
      case "Bool":
        return BOOL;
      case "Null":
        return NULL;
    }
  }

  private match(e: A.Match, f: Facts): Type {
    const s = this.synth(e.subject, f);
    const path = this.pathOf(e.subject);
    let facts = f;
    const acc = new TypeAcc();
    let hasDefault = false;
    const covered = new Set<string | boolean | null | number>();
    // f05 5.3: a `match` on a field of p narrows p in each arm.
    const fp = this.fieldPath(e.subject);
    let pt: Type | undefined = fp === null ? undefined : this.types.get(fp.pNode);
    if (fp === null || pt === undefined || !this.fieldFactsHold(pt, fp.p)) pt = undefined;
    for (const arm of e.arms) {
      tick();
      // Package F17 (f17 4.2, 4.3): a guarded arm covers nothing and gives later arms nothing.
      const plain = arm.guard === null;
      let listsNull = false;
      const strs = new Set<string>();
      const own = new Set<string | boolean | null | number>();
      let fresh = 0;
      let freshNull = false;
      for (const l of arm.literals) {
        const v = l.kind === "Null" ? null : l.value;
        if (l.kind === "Null") listsNull = true;
        // 11.2: a literal equal to an earlier one is duplicate-case only. With
        // F17 (f17 4.1), the earlier ones are those of this arm and of the plain arms before it.
        if (covered.has(v) || own.has(v)) continue;
        own.add(v);
        fresh++;
        if (l.kind === "Null") freshNull = true;
        if (l.kind === "String") strs.add(l.value);
        // 11.2, never-equal: the conditions of `==` (8.2).
        if (l.kind !== "Null" && !isNever(s) && !isExactlyNull(s) && !overlap(this.litType(l), s)) this.say("never-equal", l.span, "match", { type: printCut(s), text: new TextAt(l.span) });
      }
      if (plain) {
        for (const v of own) covered.add(v);
        if (arm.isDefault) hasDefault = true;
      }
      let armFacts = facts;
      if (pt !== undefined && fp !== null && !isAny(pt)) {
        const allStrings = arm.literals.length > 0 && arm.literals.every((l) => l.kind === "String");
        const m = pt as Alts;
        // f17 12.5 item 10: a rule of facts never ends the check. Past the bound of pairs, the arm's own fact is
        // not given, and neither is the fact of its strings for the later arms.
        const armNarrow = pastBound<{ yes: string | null; no: { key: string; left: Type } | null } | null>(() => {
          let yes: string | null = null;
          if (allStrings && strs.size > 0) {
            const hit = hitVariants(m, fp.key, strs);
            if (hit.length > 0) yes = this.typeFact("=", fp.p, variantsType(hit), true);
          }
          let no: { key: string; left: Type } | null = null;
          if (plain && strs.size > 0) {
            const all = allVariants(m, fp.key, strs);
            if (all.length > 0) {
              const t = variantsType(all);
              no = { key: this.typeFact("!", fp.p, t, true), left: without(m, t, true) };
            }
          }
          return { yes, no };
        }, () => null);
        if (armNarrow !== null) {
          if (armNarrow.yes !== null) armFacts = this.withFacts(facts, [armNarrow.yes, fp.p]);
          if (armNarrow.no !== null) {
            facts = this.withFacts(facts, [armNarrow.no.key]);
            pt = armNarrow.no.left;
          }
        }
      }
      // f14 4.3: the arm of null alone, on a member path, gives null(p) to its result.
      const nf = this.nullFact(e.subject);
      if (nf !== null && !arm.isDefault && fresh === 1 && freshNull) armFacts = this.withFacts(armFacts, [nf]);
      if (arm.guard !== null) {
        // f17 4.2: the guard is a tested position, under the facts of its arm; its true facts hold in the result.
        const gt = this.synth(arm.guard, armFacts);
        this.tested(gt, arm.guard.span);
        armFacts = this.withFacts(armFacts, this.facts(arm.guard).t);
      }
      acc.add(this.synth(arm.result, armFacts));
      if (plain && listsNull && path !== null) facts = this.withFacts(facts, [path]);
    }
    if (!hasDefault && !isNever(s)) {
      const values = finiteValues(s);
      if (values === null || values.some((v) => !covered.has(v))) this.say("non-exhaustive", e.span, "default", { type: printCut(s) });
    }
    if (acc.size() > SIZE_LIMIT) return this.sizeFail(e.span);
    return acc.type();
  }

  private tryExpr(e: A.Try, f: Facts): Type {
    this.drop++;
    const b = this.synth(e.body, f);
    this.drop--;
    const slot = this.res.catchSlots.get(e);
    if (slot !== undefined) {
      this.slotTypes[slot] = ERROR_TYPE;
      if (this.firstSlotTypes[slot] === undefined) this.firstSlotTypes[slot] = ERROR_TYPE;
    }
    return this.sizeLimit(join(b, this.synth(e.handler, f)), e.span);
  }

  // ---- chains (9) -------------------------------------------------------------------

  private chain(e: A.Expr, f: Facts): Type {
    const r = this.chainRaw(e, f);
    return r.skipped ? withNull(r.type) : r.type;
  }

  /**
   * The type of a chain, or of a projection, before the null of its optional
   * steps is added, and whether one may skip (05 9.1, f07 5.1).
   *
   * The receiver of a step, of a method call and of a projection opens no
   * level (01 13.1, f07 2.5), so chains and projections may alternate without
   * end: `xs[*].a.map(f)[*].b.map(g)...`. They are checked by a loop, from the
   * innermost receiver outward. A frame is the steps of one chain over their
   * base, or one projection over its receiver.
   */
  private chainRaw(e: A.Expr, f: Facts): { type: Type; skipped: boolean } {
    type Frame = { steps: A.Expr[]; base: A.Expr; each: null } | { steps: null; base: null; each: A.Each };
    const frames: Frame[] = [];
    let r: { type: Type; skipped: boolean };
    // The chain whose steps are gathered next, or the projection that is entered next.
    let node: A.Expr | null = e.kind === "Each" ? null : e;
    let each: A.Each | null = e.kind === "Each" ? e : null;
    for (;;) {
      if (node !== null) {
        const steps: A.Expr[] = [];
        let x: A.Expr = node.kind === "OptChain" ? node.x : node;
        for (;;) {
          tick();
          if (x.kind === "Member" && this.res.constants.has(x)) break; // the read of a constant (f06 10 item 2)
          if (x.kind === "Member" || x.kind === "Index") {
            steps.push(x);
            x = x.x;
          } else if (x.kind === "MethodCall") {
            if (this.res.targets.has(x)) break; // a call of a namespace
            steps.push(x);
            x = x.x;
          } else break;
        }
        steps.reverse();
        frames.push({ steps, base: x, each: null });
        if (x.kind !== "Each") {
          // Both constants of the groups have type float (f06 8.2).
          r = { type: x.kind === "Member" && this.res.constants.has(x) ? FLOAT : x.kind === "MethodCall" ? this.call(x, f) : this.synth(x, f), skipped: false };
          break;
        }
        // A projection (f07 5.1): a first star `?.[*]` sets the chain's skipped.
        each = x;
      }
      frames.push({ steps: null, base: null, each: each! });
      const ex: A.Expr = each!.x!;
      // The chain before the first star is one chain with the projection: its optional steps skip the whole.
      if (ex.kind === "Member" || ex.kind === "Index" || ex.kind === "MethodCall") {
        node = ex;
        continue;
      }
      r = { type: this.synth(ex, f), skipped: false };
      break;
    }
    for (let i = frames.length - 1; i >= 0; i--) {
      const fr = frames[i];
      if (fr.each !== null) {
        const ex = fr.each.x!;
        if (ex.kind === "Member" || ex.kind === "Index" || ex.kind === "MethodCall") this.setType(ex, r.skipped ? withNull(r.type) : r.type);
        r = this.eachType(fr.each, r.type, r.skipped, f);
        continue;
      }
      const x = fr.base;
      let cur = r.type;
      let skipped = r.skipped;
      if (x.kind === "MethodCall" || x.kind === "Member" || x.kind === "Each") this.setType(x, cur);
      let path: string | null = x.kind === "Ident" ? this.pathOf(x) : null;
      let recvSpan: Span = x.span;
      for (const s of fr.steps) {
        tickNode();
        const optional = (s as A.Member | A.Index | A.MethodCall).optional;
        if (hasNull(cur)) {
          if (optional) skipped = true;
          else this.maybeNull(recvSpan, cur);
          cur = nonnull(cur);
        }
        if (!isAny(unfold(cur)) && !isNever(cur) && kindCount(cur as Alts) !== 1) {
          this.kind(recvSpan, "receiver", { type: cur });
          cur = NEVER;
        }
        // The field this step reads, when the step is a field read.
        const key = s.kind === "Member" ? s.name : s.kind === "Index" && s.index.kind === "String" ? s.index.value : null;
        const nextPath = path !== null && key !== null ? this.madePath(path, key) : null;
        const present = nextPath !== null && f.has(nextPath);
        // As `at` does, with no closure made at each step of a long chain.
        try {
          cur = this.step(s, cur, recvSpan, f, present);
        } catch (e) {
          if (e instanceof PairLimit && e.span === undefined) e.span = { start: s.span.start, end: s.span.end };
          throw e;
        }
        if (nextPath !== null && f.has(nextPath)) cur = nonnull(cur);
        if (nextPath !== null) cur = this.applyTypeFacts(cur, nextPath, f);
        path = nextPath;
        recvSpan = s.span;
        this.setType(s, cur);
      }
      r = { type: cur, skipped };
    }
    return r;
  }

  /**
   * The walk of a projection (f07 5.1) and its type (5.2), given the type of
   * its receiver before the null of the optional steps of the receiver's chain,
   * and whether one of those may skip. `skipped`: one of them, or a first star
   * `?.[*]`, may find null.
   */
  private eachType(e: A.Each, recv: Type, recvSkipped: boolean, f: Facts): { type: Type; skipped: boolean } {
    let skipped = recvSkipped;
    let skippedElement = false;
    let failed = false;
    let neverRecv = false;
    let cur: Type = recv;
    // A star on *cur*: the element type, or null when the projection fails or meets never.
    const star = (p: A.Each, first: boolean): Type | null => {
      if (hasNull(cur)) {
        if (p.optional) {
          if (first) skipped = true;
          else skippedElement = true;
        } else this.maybeNull(p.recvSpan, cur);
        cur = nonnull(cur);
      }
      const u = unfold(cur);
      if (isAny(u)) {
        if (this.site("dynamic", p.recvSpan, p.starSpan)) {
          failed = true;
          return null;
        }
        if (p.optional) {
          if (first) skipped = true;
          else skippedElement = true;
        }
        return ANY;
      }
      if (isNever(u)) {
        if (first) neverRecv = true;
        return NEVER;
      }
      if (kindCount(u) === 1 && u.list) return u.list;
      // 9.1 step 4 comes first (f07 5.1): a receiver of more than one kind.
      this.kind(p.recvSpan, kindCount(u) !== 1 ? "receiver" : "star", { type: cur });
      failed = true;
      return null;
    };
    const walk = (p: A.Each, first: boolean): void => {
      const elem = star(p, first);
      if (elem === null) {
        // Nothing more is reported for the reads; the index expressions are synthesized (05 9.4).
        this.synthReads(p, f);
        return;
      }
      cur = elem;
      let recvSpan = p.starSpan;
      for (const s of p.reads) {
        tickNode();
        if (s.kind === "Each") {
          if (isNever(cur) && !failed) {
            // A later star on never: its elements are never, nothing is reported.
            this.synthReads(s, f);
            continue;
          }
          walk(s, false);
          return;
        }
        if (hasNull(cur)) {
          if (s.optional) skippedElement = true;
          else this.maybeNull(recvSpan, cur);
          cur = nonnull(cur);
        }
        if (!isAny(unfold(cur)) && !isNever(cur) && kindCount(cur as Alts) !== 1) {
          this.kind(recvSpan, "receiver", { type: cur });
          cur = NEVER;
          failed = true;
        }
        const before = this.diags.length;
        const wasNever = isNever(cur);
        const c0 = cur;
        const rs = recvSpan;
        cur = at(s.span, () => this.step(s, c0, rs, f, false));
        if (!wasNever && isNever(cur) && this.diags.length > before) failed = true;
        this.setType(s, cur);
        recvSpan = s.span;
      }
    };
    walk(e, true);
    if (failed || neverRecv) return { type: NEVER, skipped };
    return { type: listOf(skippedElement ? withNull(cur) : cur), skipped };
  }

  /** Synthesize the index expressions of a projection's reads, at every level. */
  private synthReads(p: A.Each, f: Facts): void {
    for (const s of p.reads) {
      if (s.kind === "Index") this.synth(s.index, f);
      else if (s.kind === "Each") this.synthReads(s, f);
    }
  }

  private step(s: A.Expr, whole: Type, recvSpan: Span, f: Facts, present: boolean): Type {
    if (s.kind === "MethodCall") return this.methodCall(s, whole, recvSpan, f);
    // f17 12.5: a read reads the unfolding; a message prints the receiver as it is, a reference by its name (12.6 item 4).
    const cur = unfold(whole);
    const optional = (s as A.Member | A.Index).optional;
    // 9.2: the last step of a coalesced read under `??` (01 6.6) reads a field of a
    // record as `?.` does: an absent key gives null, and no `maybe-absent`. On every
    // other receiver it is a plain step.
    const absentNull = optional || this.res.coalesced.has(s as A.Member | A.Index);
    if (s.kind === "Index") {
      if (isAny(cur)) {
        this.synth(s.index, f);
        if (this.site("dynamic", recvSpan, s.span)) return NEVER;
        // A plain index on an `any` receiver also records an `index` site (9.3).
        if (!optional) this.site("index", s.span);
        return ANY;
      }
      if (isNever(cur)) {
        this.synth(s.index, f);
        return NEVER;
      }
      if (s.index.kind === "String" && cur.map) {
        this.synth(s.index, f);
        return this.readKey(cur.map, s.index.value, absentNull, s.index.span, recvSpan, present, [s.span], whole);
      }
      let k = this.synth(s.index, f);
      const need = cur.map ? STRING : INT;
      if (cur.map || cur.list || cur.str) {
        if (hasNull(k)) {
          this.maybeNull(s.index.span, k);
          k = nonnull(k);
        }
        const fit = fits(k, need);
        if (fit === 0) this.kind(s.index.span, cur.map ? "key" : "index", { type: k });
        else if (fit === 2) this.site("dynamic", s.index.span, s.span);
      }
      if (cur.map) {
        const r = cur.map;
        // 9.2: a key that is not a string is `kind` on the index only.
        if (fits(k, STRING) === 0 && !isNever(k)) return NEVER;
        // 05 20.7: V is tested at the Index; over the limit the read is `never`, and its other diagnostics stand.
        const within = recordValuesWithin(r);
        const v = within ?? this.sizeFail(s.span);
        if (optional) return within === null ? NEVER : withNull(v);
        // As for a field read, a rest that is a reference to `any` is `any` (f17 12.5).
        if (isAny(unfold(r.rest))) this.site("dynamic", recvSpan, s.span);
        else this.say("maybe-absent", s.index.span, "index", { type: printCut(whole) });
        return v;
      }
      if (cur.list) {
        if (optional) return withNull(cur.list);
        this.site("index", s.span);
        return cur.list;
      }
      if (cur.str) {
        if (optional) return withNull(STRING);
        this.site("index", s.span);
        return STRING;
      }
      this.kind(recvSpan, "index-read", { type: whole });
      return NEVER;
    }
    // Member
    const m = s as A.Member;
    if (isAny(cur)) {
      if (optional) {
        this.site("dynamic", recvSpan, s.span);
        return ANY;
      }
      return this.site("dynamic", recvSpan, s.span) ? NEVER : ANY;
    }
    if (isNever(cur)) return NEVER;
    if (cur.map) return this.readKey(cur.map, m.name, absentNull, m.nameSpan, recvSpan, present, [s.span], whole);
    // Package F19: a field named in the `wrong` list of an offered function (f19 3.4 row 5).
    const fix = fieldReadHint(this.offered(), m.name);
    if (fix === null) this.kind(recvSpan, "field-read", { type: whole });
    else this.kind(recvSpan, "field-read-hint", { type: whole, fix });
    return NEVER;
  }

  /** Read a field of a record (9.2), plain or as by `?.`. */
  private readKey(r: Rec, key: string, optional: boolean, keySpan: Span, recvSpan: Span, present: boolean, owners: Span[], whole: Type = { map: r }, pattern = false): Type {
    const fl = r.fields.get(key);
    if (fl !== undefined && (!fl.optional || present)) return fl.type;
    // A read of a field of a union reads flat(U), and its messages print that one record (f05 4.3).
    if (!isAny(whole) && whole.union !== undefined) whole = { map: r };
    // The rest is classified by its unfolding (f17 12.5): a reference whose definition is `any` reads as `any`.
    const rest = unfold(r.rest);
    if (fl !== undefined || (!isNever(rest) && !isAny(rest))) {
      const t = fl !== undefined ? fl.type : r.rest;
      if (present) return t;
      if (optional) return withNull(t);
      // Package F19: a field of a map pattern with no default names its fix (f19 2).
      this.say("maybe-absent", keySpan, pattern ? "pattern" : "field", { key, type: printCut(whole) });
      return t;
    }
    if (isAny(rest)) {
      if (optional || present) return ANY;
      return this.site("dynamic", recvSpan, ...owners) ? NEVER : ANY;
    }
    this.say("no-field", keySpan, "default", { key, type: printCut(whole) });
    return NEVER;
  }

  // ---- calls (13) -------------------------------------------------------------------

  private lambdaArg(a: A.Arg): LambdaArg | null {
    if (a.kind === "Lambda") return { lambda: a, id: null, span: a.span, self: false, higher: higherOrder(a), fn: null };
    if (a.kind === "Ident") {
      const r = this.res.refs.get(a);
      if (r !== undefined && r.k === "lambda") {
        const l = this.res.lambdas[r.id];
        return { lambda: l, id: r.id, span: a.span, self: this.res.recursive.has(a), higher: higherOrder(l), fn: null };
      }
      // f17 13.1: a function parameter's name as an argument is a lambda argument.
      if (r !== undefined && r.k === "fn") return { lambda: null, id: null, span: a.span, self: false, higher: false, fn: this.fnSig(r.param) };
    }
    return null;
  }

  private readonly fnSigs = new Map<A.Param, FnSig>();

  private fnSig(p: A.Param): FnSig {
    let s = this.fnSigs.get(p);
    if (s === undefined) {
      s = fnSigOf(p, this.res);
      this.fnSigs.set(p, s);
    }
    return s;
  }

  /** Synth every plain argument; lambda arguments are not checked. */
  private plainArgs(args: A.Arg[], f: Facts): void {
    for (const a of args) if (this.lambdaArg(a) === null) this.synth(a as A.Expr, f);
  }

  private call(node: A.Call | A.MethodCall, f: Facts): Type {
    const target = this.res.targets.get(node);
    const args = node.args;
    if (target === undefined || target.k === "unknown") {
      this.plainArgs(args, f);
      return NEVER;
    }
    if (target.k === "lambda") {
      // 13.9: a call of a lambda's own name in its body has type never; its plain arguments are synthesized.
      if (node.kind === "Call" && this.res.recursive.has(node)) {
        this.plainArgs(args, f);
        return NEVER;
      }
      return this.lambdaCall(node, target.id, f);
    }
    if (target.k === "fn") return this.fnCall(node, this.fnSig(target.param), f);
    const sig = target.k === "library" ? this.env.library.get(target.name) : this.env.functions.get(target.name);
    if (sig === undefined) {
      this.plainArgs(args, f);
      return NEVER;
    }
    return this.solve(sig, node, null, null, args, f, false);
  }

  private methodCall(s: A.MethodCall, cur: Type, recvSpan: Span, f: Facts): Type {
    // f17 12.5: the kind of the receiver is its unfolding's.
    const u = unfold(cur);
    if (isAny(u)) {
      // 13.3: the arguments are checked also when the `dynamic` site is rejected;
      // the rejected set changes only which findings are diagnostics (17).
      const rejected = this.site("dynamic", recvSpan, s.span);
      for (const a of s.args) {
        const la = this.lambdaArg(a);
        if (la === null) this.synth(a as A.Expr, f);
        else if (la.fn !== null) this.fnPassed(la.fn, la.fn.params.map(() => ANY));
        else if (!la.self && !la.higher) this.lambdaInPlace(la, la.lambda.params.map(() => ANY), f, s.level, s.name);
      }
      if (rejected) return NEVER;
      // A method of that name marked `!` somewhere: a `value` or `host` site on the call (13.3).
      this.siteName = s.name;
      if ([...this.env.libraryMethods.values()].some((m) => m.get(s.name)?.sig.canFail === true)) this.site("value", s.span);
      if ([...this.env.methods.values()].some((m) => m.get(s.name)?.sig.canFail === true)) this.site("host", s.span);
      return ANY;
    }
    if (isNever(u)) {
      this.plainArgs(s.args, f);
      return NEVER;
    }
    let sig: CheckSig | undefined;
    if (u.str) sig = this.env.libraryMethods.get("string")?.get(s.name);
    else if (u.list) sig = this.env.libraryMethods.get("list")?.get(s.name);
    else if (u.map) sig = this.env.libraryMethods.get("map")?.get(s.name);
    else if (u.opaque) sig = this.env.methods.get([...u.opaque][0])?.get(s.name);
    if (sig === undefined) {
      // Package F19: a fix from the tables, for a receiver of one kind of four (f19 3.4 rows 1 and 4).
      const k = hintKind(u);
      const fix = k === null ? null : methodHint(this.offered(), k, s.name);
      if (fix === null) this.say("no-method", s.nameSpan, "default", { type: printCut(cur), name: s.name });
      else this.say("no-method", s.nameSpan, "hint", { type: printCut(cur), name: s.name, fix });
      this.plainArgs(s.args, f);
      return NEVER;
    }
    return this.solve(sig, s, s.x, cur, s.args, f, true, recvSpan);
  }

  /** Solve one call of a library entry or a host function or method (13.5). */
  private solve(sig: CheckSig, node: A.Call | A.MethodCall, recv: A.Expr | null, recvType: Type | null, args: A.Arg[], f: Facts, isMethod: boolean, recvSpan?: Span): Type {
    const params = sig.sig.params;
    // The names the signature is read against: an inherited host signature keeps its parent's (f04 3.4 item 1).
    const scope = sig.scope ?? this.env;
    const span = node.span;
    // 1. Count.
    let min = 0;
    let max = 0;
    let rest = false;
    for (const p of params) {
      if (p.rest) rest = true;
      else {
        max++;
        if (!p.optional) min++;
      }
    }
    const callName = isMethod ? (node as A.MethodCall).name : sig.name;
    if (args.length < min || (!rest && args.length > max)) {
      if (isMethod) this.say("arity", span, rest ? "at-least" : min === max ? "exact" : "range", { name: callName, count: args.length, required: min, most: max });
      this.plainArgs(args, f);
      return NEVER;
    }
    const paramAt = (i: number) => (i < params.length ? params[i] : params[params.length - 1]);
    const paramType = (i: number): TypeNode | null => {
      const p = paramAt(i);
      if (p.type.t === "fn") return null;
      if (p.rest && p.type.t === "list") return p.type.elem;
      return p.type as TypeNode;
    };
    const sol = new Map<string, Type>();
    // A solution over the size limit stops the call (05 20.7): check-limit on it.
    let over = false;
    const gain = (v: string, t: Type) => {
      const x = sol.has(v) ? join(sol.get(v)!, t) : t;
      if (typeSize(x) > SIZE_LIMIT) over = true;
      sol.set(v, x);
    };
    // 2. Plain arguments, argument zero first.
    if (sig.recv !== null && recvType !== null) this.bind(sig.recv, recvType, gain);
    const argTypes: (Type | null)[] = [];
    const lambdas: { i: number; la: LambdaArg }[] = [];
    args.forEach((a, i) => {
      const la = this.lambdaArg(a);
      const p = paramAt(i);
      if (la !== null) {
        argTypes.push(null);
        // f17 13.2 rule 8 reports a higher-order lambda alone, and 13.3 does not check it.
        if (la.higher) return;
        if (p.type.t === "fn") lambdas.push({ i, la });
        else if (isMethod) this.say("not-a-value", la.span, "argument", { param: p.name, name: callName });
        return;
      }
      const t = this.synth(a as A.Expr, f);
      argTypes.push(t);
      if (p.type.t === "fn") {
        this.valueAtFn(a, p.name, callName);
        return;
      }
      this.bind(paramType(i)!, t, gain);
      if (sig.tested.includes(i)) this.tested(t, a.span);
      if (sig.renders.includes(i)) this.rendered(a as A.Expr, t, [span]);
    });
    if (over) return this.sizeFail(span);
    // 3. Lambda arguments.
    for (const { i, la } of lambdas) {
      // 13.9: nothing is checked at a lambda's own name given in its body.
      if (la.self) continue;
      // f17 13.3: a function parameter given to the library is checked by step 3 with its function type in
      // place of the lambda: its listed count, the fit of each Q to its listed type, its result as B. Its
      // diagnostics and its result's site are on the argument, as it has no body.
      const declared = la.fn !== null ? la.fn.params.length : la.lambda.params.length;
      const bodySpan = la.fn !== null ? la.span : la.lambda.body.span;
      if (this.drop === 0) this.callbacks.push({ body: sp(bodySpan), call: sp(span) });
      const fn = paramAt(i).type as Extract<SigNode["params"][number]["type"], { t: "fn" }>;
      if (declared > fn.params.length) {
        if (isMethod) this.say("arity", la.span, "parameters", { name: callName, most: fn.params.length });
        continue;
      }
      const qs = fn.params.map((q) => q.type);
      if (qs.slice(0, declared).some((q) => varsOf(q).some((v) => !sol.has(v)))) {
        this.say("cannot-infer", la.span, "default", { name: callName });
        continue;
      }
      const inst = (n: TypeNode) => fromNode(n, { opaque: scope.opaque, named: scope.named, variable: (v) => sol.get(v) ?? NEVER });
      const r = fn.result;
      const level = node.level;
      const use = (again: boolean) => (la.fn !== null ? this.fnPassed(la.fn, qs.map(inst)) : this.lambdaUse(la, qs.map(inst), f, level, again, callName));
      if (r === "unknown") {
        const b = use(false);
        // f17 13.3: with R `unknown` nothing more is done for a function parameter; it narrows nothing.
        if (la.fn !== null) continue;
        if (b !== null) this.tested(b.type, la.lambda.body.span);
        if (b !== null && sig.narrows && i === 0) this.narrowed = { la, elem: qs.length > 0 ? inst(qs[0]) : NEVER };
        continue;
      }
      const before = new Map(sol);
      const m = this.mark();
      let b = use(false);
      if (b === null) continue;
      // 3a. The seed rule of 13.5, also on a fit that used any. With F17 (f17
      // 5.6 item 2) it reads with R in place of the Var: it fires when B does
      // not fit R under the solution before the body, or fits it only by any,
      // and the Var gains what bind(R, B) gathers for it. Where R is the Var,
      // this is the rule as 13.5 states it.
      const qVars = new Set(qs.flatMap(varsOf));
      const seed = varsOf(r).find((v) => qVars.has(v) && before.has(v));
      const instBefore = (n: TypeNode) => fromNode(n, { opaque: scope.opaque, named: scope.named, variable: (v) => before.get(v) ?? NEVER });
      if (seed !== undefined && fits(b.type, instBefore(r)) !== 1) {
        this.rollback(m);
        const got: { t: Type | null } = { t: null };
        this.bind(r, b.type, (v, t) => {
          if (v === seed) got.t = got.t === null ? t : join(got.t, t);
        });
        sol.set(seed, got.t === null ? before.get(seed)! : join(before.get(seed)!, got.t));
        if (typeSize(sol.get(seed)!) > SIZE_LIMIT) return this.sizeFail(span);
        b = use(true);
        if (b === null) continue;
        // No bind on the second check (13.5).
      } else {
        this.bind(r, b.type, gain);
        if (over) return this.sizeFail(span);
      }
      // The body always fits R, every Var by its solution (13.5); a fit that uses any holds, with a
      // dynamic site, for a function parameter too (f17 13.3).
      const want = inst(r);
      if (fits(b.type, want) === 0) this.say("arg-mismatch", bodySpan, "body", { name: callName, found: printCut(b.type), expected: printCut(want) });
      else this.fitSimple(b.type, want, bodySpan, "arg-mismatch");
    }
    // 4. Bounds.
    for (const bd of sig.sig.bounds) {
      const t = sol.get(bd.name) ?? NEVER;
      const fit: Fit = bd.bound === "number" ? fits(t, FLOAT) : maxFit(fits(t, FLOAT), fits(t, STRING));
      if (fit === 0) this.say("arg-mismatch", span, bd.bound === "number" ? "number" : "ordered", { name: callName, found: printCut(t) });
      else if (fit === 2) this.site("dynamic", span, span);
    }
    // 5. Fit, through the form.
    const inst = (n: TypeNode) => fromNode(n, { opaque: scope.opaque, named: scope.named, variable: (v) => sol.get(v) ?? NEVER });
    const argCode = (place: Type, want: Type) => (hasNull(place) && !isNever(nonnull(place)) && fits(nonnull(place), want) !== 0 ? "maybe-null" : "arg-mismatch");
    // The receiver is fitted with its type as the chain gave it, after `?.` and nonnull (9.1).
    if (sig.recv !== null && recv !== null && recvType !== null) {
      if (fits(recvType, inst(sig.recv)) !== 1 || this.types.get(recv) === undefined) this.fitForm(recv, inst(sig.recv), argCode, recvSpan, [span], recvType);
    }
    args.forEach((a, i) => {
      if (argTypes[i] === null) return;
      const p = paramType(i);
      if (p === null) return;
      this.fitForm(a as A.Expr, inst(p), argCode, undefined, [span]);
    });
    // 13.11: `indexOf` on a list compares its plain argument with the element type as by `==`.
    if (isMethod && sig.kind === "library" && sig.name === "indexOf" && sig.recv?.t === "list" && recvType !== null && argTypes[0] != null) {
      const ur = unfold(recvType);
      const elem = !isAny(ur) ? ur.list : undefined;
      const a = argTypes[0];
      if (elem !== undefined && !overlap(a, elem) && !isNever(a) && !isNever(elem) && !isExactlyNull(a) && !isExactlyNull(elem)) {
        this.say("never-equal", span, "in", { left: printCut(a), right: printCut(recvType) });
      }
    }
    // 6. Result.
    let result = inst(sig.sig.result);
    if (sig.sig.canFail) {
      this.siteName = callName;
      this.site(sig.kind === "library" ? "value" : "host", span);
    }
    // 13.8: filter and find narrow.
    const nw = this.narrowed;
    this.narrowed = null;
    if (sig.narrows && nw !== null) {
      const n = this.narrowedType(nw.la, nw.elem);
      result = sig.name === "find" ? withNull(n) : listOf(n);
    }
    return this.sizeLimit(this.depthLimit(result, span), span);
  }

  private narrowed: { la: LambdaArg & { fn: null }; elem: Type } | null = null;

  private narrowedType(la: LambdaArg & { fn: null }, elem: Type): Type {
    const p0 = la.lambda.params[0];
    // 13.8 "When": a name with no default; a default takes the place of a null element.
    if (p0 === undefined || p0.pattern.kind !== "NamePat" || p0.pattern.name === null || p0.default !== null) return elem;
    const slot = this.res.slots.get(p0.pattern);
    if (slot === undefined) return elem;
    const root = `s${slot}`;
    const t = this.facts(la.lambda.body).t;
    let has = false;
    for (const k of t) if (k === root || this.pathRoot.get(k) === root) {
      has = true;
      break;
    }
    const out = has ? nonnull(elem) : elem;
    // f04 6.5: the facts of `is` about the parameter.
    return this.applyTypeFacts(out, root, t);
  }

  /** bind(P, A) of 13.4. */
  private bind(p: TypeNode, a0: Type, gain: (v: string, t: Type) => void): void {
    // f17 12.5: bind reads the unfolding; a type variable gains the type as it is.
    const a = unfold(a0);
    if (isAny(a)) {
      for (const v of varsOf(p)) gain(v, ANY);
      return;
    }
    if (p.t === "var") {
      gain(p.name, a0);
      return;
    }
    // f05 4.3 item 4: a union of records binds each variant against A's record.
    if (p.t === "union" && a.map && p.alts.every((x) => x.t === "record" || x.t === "name" || isNullOnly(x))) {
      for (const x of p.alts) if (x.t === "record") this.bind(x, nonnull(a), gain);
      return;
    }
    if (p.t === "union" && p.alts.some(isNullOnly)) {
      const rest = p.alts.filter((x) => !isNullOnly(x));
      if (rest.length > 0) this.bind(rest.length === 1 ? rest[0] : { t: "union", alts: rest }, nonnull(a), gain);
      return;
    }
    if (p.t === "list" && a.list) {
      this.bind(p.elem, a.list, gain);
      return;
    }
    if (p.t === "map" && a.map) {
      this.bind(p.rest, recordValues(a.map), gain);
      return;
    }
    if (p.t === "record" && a.map) {
      for (const fl of p.fields) {
        const af = a.map.fields.get(fl.key);
        if (af !== undefined) this.bind(fl.type, af.type, gain);
      }
    }
  }

  /** A place of failure (f08 3.5 item 1): `maybe-null`, or the mismatch with the type there and the type expected. */
  private fitFail(code: string, span: Span, place: Type, want: Type): void {
    if (code === "maybe-null") this.maybeNull(span, place);
    else this.say(code, span, code === "result-mismatch" ? "result" : "argument", { expected: printCut(want), found: printCut(place) });
  }

  /** e must fit T, not through its form: code at e. */
  private fitSimple(t: Type, want: Type, span: Span, code: string): void {
    const fit = fits(t, want);
    if (fit === 0) this.fitFail(code, span, t, want);
    else if (fit === 2) this.site("dynamic", span, span);
  }

  /** e must fit T through its form (15.1). */
  private fitForm(e: A.Expr, want: Type, code: (place: Type, want: Type) => string, span?: Span, owners: Span[] = [], given?: Type): void {
    // 05 20.8 item 3: a node fitted to what is wanted is a node checked.
    tickNode();
    const place = span ?? e.span;
    const t = given ?? this.types.get(e) ?? NEVER;
    const fit = fits(t, want);
    // f16 3.3: at an annotation a fit that uses `any` is a place of failure.
    if (fit === 2 && !this.strict) {
      this.site("dynamic", place, ...owners);
      return;
    }
    if (fit === 1) return;
    // f17 12.5: the form is fitted to the unfolding of what is wanted.
    const uw = unfold(want);
    if (isAny(uw)) return;
    if (e.kind === "List" && uw.list) {
      const elem = uw.list;
      for (const it of e.items) {
        if (it.kind === "Spread") {
          const st = this.types.get(it.value) ?? NEVER;
          const sf = fits(st, listOf(elem));
          if (sf === 0 || (sf === 2 && this.strict)) this.fitFail(code(st, listOf(elem)), it.value.span, st, listOf(elem));
          else if (sf === 2) this.site("dynamic", it.value.span, ...owners);
        } else this.fitForm(it, elem, code, undefined, owners);
      }
      return;
    }
    if (e.kind === "Map" && uw.map && e.entries.every((en) => en.kind === "Spread" || en.key.kind !== "expr")) {
      if (uw.union) this.fitUnionMap(e, t, want, uw.union, code, place, owners);
      else this.fitMap(e, t, want, uw.map, code, place, owners);
      return;
    }
    if (e.kind === "Cond") {
      let c: A.Expr = e;
      while (c.kind === "Cond") {
        this.fitForm(c.then, want, code, undefined, owners);
        c = c.else;
      }
      this.fitForm(c, want, code, undefined, owners);
      return;
    }
    if (e.kind === "Match") {
      for (const arm of e.arms) this.fitForm(arm.result, want, code, undefined, owners);
      return;
    }
    if (e.kind === "Block") {
      this.fitForm(e.result, want, code, undefined, owners);
      return;
    }
    this.fitFail(code(t, want), place, t, want);
  }

  /** A map literal with no computed key against a tagged union (f05 6): the tag's contributors choose the variant. */
  private fitUnionMap(e: A.MapLit, t: Type, want: Type, u: Union, code: (place: Type, want: Type) => string, place: Span, owners: Span[]): void {
    const tag = u.tag;
    type Contributor = { span: Span; type: Type; sure: boolean };
    const cs: Contributor[] = [];
    for (const en of e.entries) {
      tick();
      if (en.kind === "Entry") {
        const key = en.key.kind === "word" ? en.key.text : (en.key as { value: string }).value;
        if (key !== tag) continue;
        cs.push({ span: en.shorthand ? (en.key as { span: Span }).span : en.value.span, type: this.types.get(en.value) ?? NEVER, sure: true });
        continue;
      }
      const m = unfold(nonnull(this.types.get(en.value) ?? NEVER));
      if (isAny(m)) cs.push({ span: en.value.span, type: ANY, sure: false });
      else if (!isNever(m) && kindCount(m) === 1 && m.map) {
        const fl = m.map.fields.get(tag);
        if (fl !== undefined) cs.push({ span: en.value.span, type: fl.type, sure: !fl.optional });
        else if (!isNever(m.map.rest)) cs.push({ span: en.value.span, type: m.map.rest, sure: false });
      }
    }
    let first = -1;
    for (let i = cs.length - 1; i >= 0; i--) {
      tick();
      if (cs[i].sure) {
        first = i;
        break;
      }
    }
    if (first < 0) {
      this.say(code(t, want) === "maybe-null" ? "arg-mismatch" : code(t, want), place, "missing", { key: tag });
      return;
    }
    const contributors = cs.slice(first);
    const j = joinAll(contributors.map((c) => c.type));
    const v = !isAny(j) && j.str !== undefined && j.str !== "string" && kindCount(j) === 1
      ? u.variants.find((x) => {
        const set = tagSetOf(x, tag);
        ticks(1 + (j.str as ReadonlySet<string>).size);
        return [...(j.str as ReadonlySet<string>)].every((y) => set.has(y));
      })
      : undefined;
    if (v === undefined) {
      const tagType: Alts = {
        str: new Set(u.variants.flatMap((x) => {
          const set = tagSetOf(x, tag);
          ticks(1 + set.size);
          return [...set];
        })),
      };
      for (const c of contributors) this.fitFail(code(c.type, tagType), c.span, c.type, tagType);
      return;
    }
    this.fitMap(e, t, want, v, code, place, owners);
  }

  /** A map literal with no computed key against a record (15.1, "A map literal against a record"). */
  private fitMap(e: A.MapLit, t: Type, want: Type, r: Rec, code: (place: Type, want: Type) => string, place: Span, owners: Span[]): void {
    type Item = { written: A.Entry; key: string } | { spread: A.Spread; m: Rec | "any" | null };
    const items: Item[] = e.entries.map((en): Item => {
      tick();
      if (en.kind === "Entry") return { written: en, key: en.key.kind === "word" ? en.key.text : (en.key as { value: string }).value };
      const m = unfold(nonnull(this.types.get(en.value) ?? NEVER));
      if (isAny(m)) return { spread: en, m: "any" };
      if (!isNever(m) && kindCount(m) === 1 && m.map) return { spread: en, m: m.map };
      return { spread: en, m: null };
    });
    // What an entry gives for a key (null: the other key).
    const gives = (it: Item, k: string | null): { sure: boolean; type: Type } | null => {
      if ("written" in it) return k !== null && it.key === k ? { sure: true, type: this.types.get(it.written.value) ?? NEVER } : null;
      if (it.m === null) return null;
      if (it.m === "any") return { sure: false, type: ANY };
      const fl = k === null ? undefined : it.m.fields.get(k);
      if (fl !== undefined) return { sure: !fl.optional, type: fl.type };
      return isNever(it.m.rest) ? null : { sure: false, type: it.m.rest };
    };
    // The entries that can give a key, in order. An entry written with another key gives nothing for it, nor
    // does a spread of an exact record without the key, so each key is found without a scan of all: the
    // written entries of the key, the spreads of exact records with a field of the key, and the spreads of
    // open records. A spread of `any` gives `any` for every key and is never sure; it is tested apart.
    const writtenAt = new Map<string, number[]>();
    const fieldAt = new Map<string, number[]>();
    const openAt: number[] = [];
    const anyAt: number[] = [];
    const keys = new Set<string>();
    for (const k of r.fields.keys()) {
      tick();
      keys.add(k);
    }
    for (let i = 0; i < items.length; i++) {
      tick();
      const it = items[i];
      if ("written" in it) {
        keys.add(it.key);
        const at = writtenAt.get(it.key);
        if (at === undefined) writtenAt.set(it.key, [i]);
        else at.push(i);
        continue;
      }
      if (it.m === "any") anyAt.push(i);
      else if (it.m !== null) {
        const open = !isNever(it.m.rest);
        if (open) openAt.push(i);
        for (const k of it.m.fields.keys()) {
          tick();
          keys.add(k);
          if (open) continue;
          const at = fieldAt.get(k);
          if (at === undefined) fieldAt.set(k, [i]);
          else at.push(i);
        }
      }
    }
    const merge = (x: number[], y: number[]): number[] => {
      if (x.length === 0) return y;
      if (y.length === 0) return x;
      const out: number[] = [];
      let a = 0;
      let b = 0;
      while (a < x.length || b < y.length) {
        tick();
        if (b >= y.length || (a < x.length && x[a] < y[b])) out.push(x[a++]);
        else out.push(y[b++]);
      }
      return out;
    };
    const none: number[] = [];
    const givers = (k: string | null): number[] =>
      k === null ? openAt : merge(merge(writtenAt.get(k) ?? none, fieldAt.get(k) ?? none), openAt);
    // The spreads of `any` not yet reported are the first `anyLeft` of anyAt: a key reports every one after
    // its last sure entry, so those left are always the earliest.
    let anyLeft = anyAt.length;
    // Each required field of R is surely given by some entry: else the whole of e, once.
    // f08 3.5 item 2: the least key by code point of the required fields with no entry.
    const missing: string[] = [];
    for (const [k, fl] of r.fields) {
      tick();
      if (fl.optional) continue;
      if (!givers(k).some((i) => {
        tick();
        return gives(items[i], k)?.sure === true;
      })) missing.push(k);
    }
    ticks(missing.length);
    missing.sort(compareText);
    if (missing.length > 0) this.say(code(t, want) === "maybe-null" ? "arg-mismatch" : code(t, want), place, "missing", { key: missing[0] });
    const reported = new Set<A.Spread>();
    const dynSpreads = new Set<A.Spread>();
    ticks(keys.size);
    for (const k of [...[...keys].sort(compareText), null]) {
      tick();
      const at = givers(k);
      const gs = at.map((i) => {
        tick();
        return gives(items[i], k);
      });
      // The last entry that surely gives the key, as a position in `at`; the entries from it on are tested.
      let first = 0;
      let sure = false;
      for (let j = gs.length - 1; j >= 0; j--) {
        tick();
        if (gs[j]?.sure === true) {
          first = j;
          sure = true;
          break;
        }
      }
      const fl = k === null ? undefined : r.fields.get(k);
      const rt = fl !== undefined ? fl.type : r.rest;
      const extraShown = (): Type => {
        // `expected` is the record; a record of a reference's definition prints as the reference, whatever
        // stands beside it (f17 12.6 item 4). A variant chosen from a union prints whole.
        const owner = isAny(want) ? undefined : want.refs?.find((x) => x.def !== undefined && !isAny(x.def) && x.def.map === r);
        return owner !== undefined ? refType(owner) : { map: r };
      };
      for (let j = first; j < at.length; j++) {
        tick();
        const g = gs[j];
        if (g === null) continue;
        const it = items[at[j]];
        if ("written" in it) {
          const en = it.written;
          if (fl === undefined && isNever(r.rest)) {
            this.say(code(NEVER, NEVER) === "result-mismatch" ? "result-mismatch" : "arg-mismatch", (en.key as { span: Span }).span, "extra", { expected: printCut(extraShown()), key: it.key });
            continue;
          }
          this.fitForm(en.value, rt, code, en.shorthand ? (en.key as { span: Span }).span : undefined, owners);
          continue;
        }
        if (reported.has(it.spread)) continue;
        const fit = fits(g.type, rt);
        if (fit === 0 || (fit === 2 && this.strict)) {
          reported.add(it.spread);
          if (k !== null && fl === undefined && isNever(r.rest)) {
            this.say(code(NEVER, NEVER) === "result-mismatch" ? "result-mismatch" : "arg-mismatch", it.spread.value.span, "extra", { expected: printCut(extraShown()), key: k });
          } else {
            this.fitFail(code(g.type, rt), it.spread.value.span, g.type, rt);
          }
        } else if (fit === 2 && it.m !== "any") dynSpreads.add(it.spread);
      }
      // A spread of `any` after the last sure entry: Fits(any, T) is 1 for T any and 2 otherwise, so it
      // fails only where the fit is strict, and then for every key it is tested for; it is reported at the
      // first, here, in key order.
      if (anyLeft > 0 && this.strict && !isAny(rt)) {
        const after = sure ? at[first] : -1;
        let lo = 0;
        let hi = anyLeft;
        while (lo < hi) {
          tick();
          const mid = (lo + hi) >>> 1;
          if (anyAt[mid] > after) hi = mid;
          else lo = mid + 1;
        }
        for (let j = lo; j < anyLeft; j++) {
          tick();
          const it = items[anyAt[j]] as { spread: A.Spread };
          reported.add(it.spread);
          if (k !== null && fl === undefined && isNever(r.rest)) {
            this.say(code(NEVER, NEVER) === "result-mismatch" ? "result-mismatch" : "arg-mismatch", it.spread.value.span, "extra", { expected: printCut(extraShown()), key: k });
          } else {
            this.fitFail(code(ANY, rt), it.spread.value.span, ANY, rt);
          }
        }
        anyLeft = lo;
      }
    }
    for (const sp of dynSpreads) {
      if (!reported.has(sp)) this.site("dynamic", sp.value.span, ...owners);
    }
  }

  // ---- lambdas (13.2, 13.9) ------------------------------------------------------------

  /** Check a lambda written in place, with its parameters bound to `qs`. */
  private lambdaInPlace(la: LambdaArg & { fn: null }, qs: Type[], f: Facts, level: number, callName: string): { type: Type } | null {
    return this.lambdaUse(la, qs, f, level, false, callName);
  }

  /**
   * A use of a lambda argument: a Lambda written there, or a const-bound
   * lambda by name, which counts against the limits of 20.2 and 20.3.
   */
  private lambdaUse(la: LambdaArg & { fn: null }, qs: Type[], f: Facts, level: number, again = false, callName = ""): { type: Type } | null {
    if (la.id === null) {
      // 20.3 item 3: the first check of a lambda written as an argument adds no text; the seed rule's second does.
      if (again) this.addText(la.lambda, la.span);
      const t = this.lambdaBody(la.lambda, qs.map((type) => ({ given: true, type })), f, "lib", callName);
      return { type: t };
    }
    if (this.isCheckedOnce(la.lambda, la.id)) {
      // f16 3.4: its body is not checked again; each value passed is fitted to its parameter.
      la.lambda.params.forEach((p, i) => this.passed(p, qs[i] ?? NEVER));
      return { type: this.onceTypes.get(la.id) ?? NEVER };
    }
    // A use, and the seed rule's second check of a const-bound lambda named at the call too: it counts 1 as a use,
    // and as both events of the lambda text adds the length once (20.3 item 2).
    if (!this.useLimit(la.lambda, level + 1, la.span)) return null;
    const saved = this.offset;
    this.offset = level + 1 + this.offset + 1 - la.lambda.level;
    const t = this.lambdaBody(la.lambda, qs.map((type) => ({ given: true, type })), this.lambdaFacts.get(la.id) ?? NO_FACTS, "lib", callName);
    this.offset = saved;
    return { type: t };
  }

  /**
   * f16 3.3: a value the library passes to an annotated parameter must surely
   * fit it, at the annotation. With F17 no lambda that has a function
   * parameter is passed (f17 13.2 rule 8), so `p` never has a function type.
   */
  private passed(p: A.Param, q: Type): void {
    if (p.type === null) return;
    const t = this.res.annTypes.get(p.type) ?? null;
    if (t !== null && fits(q, t) !== 1) this.say("arg-mismatch", p.type.span, "argument", { expected: printCut(t), found: printCut(q) });
  }

  /**
   * f17 13.3: a function parameter g where a list of values `qs` is passed to
   * it, by a library entry or by a method on `any`: each value must surely fit
   * the type g lists at its position, at that type. Its result stands for a
   * body's type: `any` for `unknown`.
   */
  private fnPassed(g: FnSig, qs: Type[]): { type: Type } {
    g.params.forEach((t, j) => {
      // f16 3.3 item 2: a type with a static diagnostic is fitted by nothing.
      if (t === null) return;
      const q = qs[j] ?? NEVER;
      if (fits(q, t) !== 1) this.say("arg-mismatch", g.spans[j], "argument", { expected: printCut(t), found: printCut(q) });
    });
    return { type: g.result === "unknown" ? ANY : (g.result ?? NEVER) };
  }

  /**
   * f17 13.3: a lambda argument at the function parameter p of a call of a
   * `const`-bound lambda `callName`. A `Lambda` written there, or a lambda
   * named there, is checked against p's function type as step 3 of 05 13.5
   * checks one against a library `Fn`, with no `Var` (a lambda checked once
   * is not checked again: lambdaUse); a function parameter given on is
   * fitted, with no body. Every fit is strict.
   */
  private fnArg(la: LambdaArg, p: FnSig, f: Facts, level: number, callName: string): void {
    const want = p.result;
    if (la.fn !== null) {
      // Each type that p lists must surely fit the type that g lists at that position, at g's type.
      const g = la.fn;
      g.params.forEach((gt, j) => {
        if (gt === null) return;
        const pt = p.params[j] ?? NEVER;
        if (fits(pt, gt) !== 1) this.say("arg-mismatch", g.spans[j], "argument", { expected: printCut(gt), found: printCut(pt) });
      });
      if (want === "unknown" || want === null) return;
      // A result `unknown` is `any` there, which surely fits only `any`.
      const gr = g.result === "unknown" ? ANY : g.result;
      if (gr !== null && fits(gr, want) !== 1) this.say("arg-mismatch", la.span, "body", { name: callName, found: printCut(gr), expected: printCut(want) });
      return;
    }
    // Each parameter is bound to the listed type at its position, `never` for one with a static diagnostic.
    const b = this.lambdaUse(la, p.params.map((t) => t ?? NEVER), f, level, false, callName);
    if (b === null) return;
    const body = la.lambda.body.span;
    // With a result `unknown` the body is a tested position, and nothing is fitted (13.7).
    if (want === "unknown") {
      this.tested(b.type, body);
      return;
    }
    if (want !== null && fits(b.type, want) !== 1) this.say("arg-mismatch", body, "body", { name: callName, found: printCut(b.type), expected: printCut(want) });
  }

  /**
   * f17 13.3: a call `f(a1, ..., an)` of a function parameter. With the listed
   * count, each plain argument is synthesized where the call stands and fitted
   * to its listed type by f16 3.3; the call's type is the result, `any` for
   * `unknown`. With another count (`arity`, static) it is `never`. The call
   * records no site of its own.
   */
  private fnCall(node: A.Call | A.MethodCall, s: FnSig, f: Facts): Type {
    const args = node.args;
    if (args.length !== s.params.length) {
      this.plainArgs(args, f);
      return NEVER;
    }
    const argCode = (place: Type, want: Type) => (hasNull(place) && !isNever(nonnull(place)) && fits(nonnull(place), want) === 1 ? "maybe-null" : "arg-mismatch");
    args.forEach((a, i) => {
      // A lambda argument there is not-a-value, a static rule (f17 13.2 rule 7): not checked.
      if (this.lambdaArg(a) !== null) return;
      this.synth(a as A.Expr, f);
      const t = s.params[i];
      if (t !== null) this.fitStrict(a as A.Expr, t, argCode);
    });
    return s.result === "unknown" ? ANY : (s.result ?? NEVER);
  }

  /**
   * A plain argument at an `Fn` of a library entry (05 13.2), `arg-mismatch`:
   * with package F17, the template `parameter-at-fn` names the fix when the
   * argument is the name of a parameter written as a name with no default
   * (f17 13.3, 13.5).
   */
  private valueAtFn(a: A.Arg, param: string, callName: string): void {
    if (a.kind === "Ident") {
      const r = this.res.refs.get(a);
      if (r !== undefined && r.k === "slot" && this.res.hintSlots.has(r.slot)) {
        this.say("arg-mismatch", a.span, "parameter-at-fn", { name: a.name });
        return;
      }
    }
    this.say("arg-mismatch", a.span, "function", { param, name: callName });
  }

  /** f16 3.3: e fitted to an annotation through its form, where a fit that uses `any` does not hold. */
  private fitStrict(e: A.Expr, want: Type, code: (place: Type, want: Type) => string): void {
    const saved = this.strict;
    this.strict = true;
    this.fitForm(e, want, code);
    this.strict = saved;
  }

  /**
   * The limits of 20.2 and 20.3 at a use. False: `check-limit` was reported.
   * A use that passes both adds its lambda's text (20.3), which may end the check.
   */
  private useLimit(l: A.Lambda, useLevel: number, span: Span): boolean {
    this.uses++;
    const expanded = useLevel + this.offset;
    if (this.uses > 1000 || l.maxLevel - l.level + expanded + 1 > 100) {
      if (this.uses > 1000) this.say("check-limit", span, "bodies");
      else this.say("check-limit", span, "nesting", { name: this.res.lambdaNames?.get(this.res.lambdas.indexOf(l)) ?? "" });
      return false;
    }
    this.addText(l, span);
    return true;
  }

  /**
   * An event of the lambda text (05 20.3): a check of l's body begins, and
   * adds l's length, the code points of the source in the span of its
   * `Lambda` node. Spans are code-point offsets, so the length is their
   * difference; a token that assist's repair inserted stands past the end of
   * the source and adds nothing. The event that takes the sum past the limit
   * is `check-limit`, template `text`, at `span`, and the check ends.
   */
  private addText(l: A.Lambda, span: Span): void {
    this.text += Math.max(0, Math.min(l.span.end, this.sourceEnd) - l.span.start);
    if (this.text > TEXT_LIMIT) throw new TextLimit(sp(span));
  }

  private lambdaBody(l: A.Lambda, args: { given: boolean; type: Type }[], f: Facts, mode: Mode = "call", callName = ""): Type {
    // f16 3.4: with no use, a fit that uses `any` holds, as the sites of that check are dropped.
    const fitAnn = (e: A.Expr, want: Type) => (mode === "nouse" ? this.fitForm(e, want, () => "result-mismatch") : this.fitStrict(e, want, () => "result-mismatch"));
    l.params.forEach((p, i) => {
      const a = args[i] ?? { given: false, type: NEVER };
      if (p.fn !== null || p.type !== null) {
        // f16 3.3, 3.4: an annotated parameter is bound to its annotation; an annotation with a static
        // diagnostic binds never. Its default is fitted to the annotation. A function parameter is bound to
        // its function type (f17 13.3): its slot holds no value type, and its uses read the type from the
        // parameter (fnSig).
        if (mode === "lib") this.passed(p, a.type);
        const t = p.type === null ? null : (this.res.annTypes.get(p.type) ?? null);
        if (p.default !== null) {
          this.synth(p.default, f);
          if (t !== null) fitAnn(p.default, t);
        }
        if (t === null) this.failedPattern(p.pattern, f);
        else this.bindPattern(p.pattern, t, p.pattern.span, f);
        return;
      }
      let t: Type;
      if (p.default !== null) {
        const d = this.synth(p.default, f);
        t = a.given ? this.sizeLimit(join(nonnull(a.type), d), p.pattern.span) : d;
      } else t = a.type;
      this.bindPattern(p.pattern, t, p.pattern.span, f);
    });
    const body = this.synth(l.body, f);
    if (l.result === null) return body;
    // f16 3.3: the body fits the result annotation, which is the lambda's result type.
    const r = this.res.annTypes.get(l.result) ?? null;
    if (r === null) return NEVER;
    fitAnn(l.body, r);
    return r;
  }

  private lambdaCall(node: A.Call | A.MethodCall, id: number, f: Facts): Type {
    const l = this.res.lambdas[id];
    const args = node.args;
    let min = 0;
    l.params.forEach((p, i) => {
      if (p.default === null) min = i + 1;
    });
    if (args.length < min || args.length > l.params.length) {
      this.plainArgs(args, f);
      return NEVER;
    }
    const given = args.map((a) => (this.lambdaArg(a) !== null ? { given: true, type: NEVER } : { given: true, type: this.synth(a as A.Expr, f) }));
    // f16 3.3: each plain argument at an annotated parameter is fitted to it; with a default, to T | null.
    const name = this.res.lambdaNames?.get(id) ?? "";
    const argCode = (place: Type, want: Type) => (hasNull(place) && !isNever(nonnull(place)) && fits(nonnull(place), want) === 1 ? "maybe-null" : "arg-mismatch");
    args.forEach((a, i) => {
      const p = l.params[i];
      if (p === undefined) return;
      const la = this.lambdaArg(a);
      if (la !== null) {
        // f17 13.3: a lambda argument at a function parameter is checked against its function type, where
        // the call stands. One that a static rule reports is not checked (13.2 rules 2, 8, 9), nor a
        // reference of a lambda to its own name that is not typed (05 13.9).
        if (p.fn === null || la.higher || la.self) return;
        const declared = la.fn !== null ? la.fn.params.length : la.lambda.params.length;
        if (declared > p.fn.params.length) return;
        this.fnArg(la, this.fnSig(p), f, node.level, name);
        return;
      }
      // A value at a function parameter is arg-mismatch, a static rule (f17 13.2 rule 3).
      if (p.fn !== null) return;
      const t = p.type === null ? null : (this.res.annTypes.get(p.type) ?? null);
      if (t !== null) this.fitStrict(a as A.Expr, p.default !== null ? withNull(t) : t, argCode);
    });
    // f16 3.4: a use of a lambda checked once counts against no limit; the call's type is its result type.
    if (this.isCheckedOnce(l, id)) return this.onceTypes.get(id) ?? NEVER;
    if (!this.useLimit(l, node.level, node.span)) return NEVER;
    const saved = this.offset;
    this.offset = node.level + this.offset + 1 - l.level;
    const t = this.lambdaBody(l, given, this.lambdaFacts.get(id) ?? NO_FACTS);
    this.offset = saved;
    return t;
  }
}

function maxFit(a: Fit, b: Fit): Fit {
  if (a === 1 || b === 1) return 1;
  if (a === 2 || b === 2) return 2;
  return 0;
}

function isExactlyNull(t: Type): boolean {
  return !isAny(t) && t.null === true && kindCount(t) === 1;
}

/** Fact keys made ready for a set of facts: a path with each of its prefixes, in order; any other key as it is. */
/** The type variables of type text. */
export function varsOf(n: TypeNode): string[] {
  switch (n.t) {
    case "var":
      return [n.name];
    case "list":
      return varsOf(n.elem);
    case "map":
      return varsOf(n.rest);
    case "record":
      return [...n.fields.flatMap((f) => varsOf(f.type)), ...(typeof n.rest === "object" ? varsOf(n.rest) : [])];
    case "union":
      return n.alts.flatMap(varsOf);
    default:
      return [];
  }
}

/** The message of a check diagnostic, from its template (f08 3.5). */
function checkMessage(d: DiagRec, source: Source | undefined): string {
  if (d.template === undefined) return d.code.replace(/-/g, " ");
  const params: Record<string, unknown> = {};
  // A text is cut to 64 code points after it is made visible (f08 3.2), and each code point is at least one
  // when it is: its first 65 are all a message can show.
  for (const [k, v] of Object.entries(d.params ?? {})) params[k] = v instanceof TextAt ? (source === undefined ? "" : source.slice(v.span.start, Math.min(v.span.end, v.span.start + PARAM_LIMIT + 1))) : v;
  return catalogMessage(d.code, d.template, params);
}

export { mapOf, opaque, alternatives, joinAll };
export type { Alts };

/** Package F19: the receiver kind of a type (f19 1.1), null left out, when it has one kind of the four of 3.4 row 4. */
function hintKind(t: Type): HintKind | null {
  if (isAny(t)) return null;
  const a = t as Alts;
  if (a.bool || a.opaque !== undefined || a.refs !== undefined) return null;
  const ks: HintKind[] = [];
  if (a.num !== undefined) ks.push("number");
  if (a.str !== undefined) ks.push("string");
  if (a.list !== undefined) ks.push("list");
  if (a.map !== undefined) ks.push("map");
  return ks.length === 1 ? ks[0] : null;
}

/** Whether a parameter value is a type, to be printed (f08 3.2 item 2). */
function isTypeLike(v: unknown): boolean {
  return typeof v === "object" && v !== null && !(v instanceof TextAt) && !Array.isArray(v);
}

/** Run f; a computation past the bound of f17 12.5 item 7 that has no place yet is on this span. */
function at<T>(span: Span, f: () => T): T {
  try {
    return f();
  } catch (e) {
    if (e instanceof PairLimit && e.span === undefined) e.span = { start: span.start, end: span.end };
    throw e;
  }
}
