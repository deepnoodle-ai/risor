// The host API (03-host.md; 05 Part E, the TypeScript column).
//
//   const env = createEnv({ varRecord: "{order: {total: float}}", functions: { ... } });
//   const program = env.compile(parse("order.total * 2"));
//   program.run({ order: { total: 10 } });          // 20, or throws RisorError
//   program.measure(vars);                          // { value, usage }
//
// An environment and a program do not change once built, and a program may be
// run many times. Host data is read in place, never copied.
//
// `src/index.ts` exports the public surface. What this module exports beyond
// it (marked "Internal") serves the suite runner, the tools and the tests.

import type { Diagnostic as InnerDiagnostic } from "../syntax/diagnostic.ts";
import { parse as parseSource } from "../syntax/parser.ts";
import { Source, SOURCE_LIMIT, validSourceLimit } from "../syntax/source.ts";
import type { LineSpan, Position } from "../syntax/source.ts";
import { arity, parseSignature } from "../types/typetext.ts";
import { compileProgram, HostError } from "../eval/compile.ts";
import type { CallHandle, CompiledEntry, CompileEnv, HostImpl, Remaining } from "../eval/compile.ts";
import { LIMIT_CODES, RunFailure, catalogMessage, messageOf, uncheckedClass } from "../eval/failure.ts";
import { ABSENT_VAR, Run } from "../eval/run.ts";
import type { VarSource } from "../eval/run.ts";
import { isEntryConst, staticRules } from "../eval/static.ts";
import type { Counts, Resolution, StaticEnv, StaticResult } from "../eval/static.ts";
import { functionCounts, FUNCTIONS, GROUP_CONSTANTS, GROUP_FUNCTIONS } from "../library/registry.ts";
import "../library/groups.ts";
import "../library/math.ts";
import "../library/core.ts";
import { ABSENT, Classifier, DEFAULT_CLASSIFIER, div64, jsonString, mapGet, readHost, sortedMapKeysWithin, truthy as truthyOf, BAD_NUMBER } from "../value/value.ts";
import { boundedJson, DEFAULT_SIZE_LIMIT, maxWeight } from "../value/bounded.ts";
import { declare, DEFAULT_LIMITS } from "./env.ts";
import { check, spanKey } from "../types/check.ts";
import type { SpanKey } from "../types/check.ts";
import { CheckStop, withCheckBudget } from "../types/budget.ts";
import type { CheckEnv, CheckSig, Expected as CheckExpected, Site as InnerSite } from "../types/check.ts";
import { cutWith, depth, fromNode, isAny, kindCount, NEVER, printType, printUnfolded, opaque as opaqueType, record as recordInner, SIZE_LIMIT, soleRef, typeSize, unfold, variantsOver, withNull } from "../types/type.ts";
import type { Field as InnerField, Ref as InnerRef, Type as InnerType } from "../types/type.ts";
import type * as A from "../syntax/ast.ts";
import { CONFORM_STEPS, conformAllWalk, conformWalk, freeCtx } from "../eval/conform.ts";
import { SchemaError, typeOfSchema } from "../types/schema.ts";
import { SchemaRefused, schemaOf as innerSchemaOf, jsonText as schemaJsonText } from "../types/schemaof.ts";
import type { SchemaOption } from "../types/schema.ts";
import { compareText } from "../value/value.ts";
import { analyze } from "../syntax/analysis.ts";
import type { Report } from "../syntax/analysis.ts";
import { parseTemplateText, templateProgram } from "../syntax/template.ts";
import type { ParsedTemplateData, TemplateMode } from "../syntax/template.ts";
import type { Span as InnerSpan } from "../syntax/source.ts";
import type { SigNode, TypeNode } from "../types/typetext.ts";
import { parseType as parseTypeText, parseReceiver, parseEnvRecord } from "../types/typetext.ts";
import { METHODS } from "../library/registry.ts";
import type { Declarations, Environment, NamedTypeDecl, TypeScope } from "./env.ts";
import { declareError, failure, isRisorDiagnostic, lineSpanOf, publicDiagnostic, renderForm, RisorError, spanFromLine, spanOf } from "./error.ts";
import type { Diagnostic, Pos, Span, Usage } from "./error.ts";
import { innerType, opaqueNamesIn, Type, typeClassifier, typeOf } from "./type.ts";
import type { ChildNames, ChildVars, HostVars, Infer, Marked, VarsOf } from "./infer.ts";

/**
 * An opaque type whose test may guard its TypeScript type X (R202):
 * `test: (v) => v instanceof Point` makes X `Point`. A test that only
 * answers true or false leaves X `unknown`.
 */
type GuardedOpaque<X> = Omit<OpaqueType, "test"> & { test: ((value: unknown) => value is X) | ((value: unknown) => boolean) };
type GuardedChildOpaque<X> = Omit<ChildOpaqueType, "test"> & { test?: ((value: unknown) => value is X) | ((value: unknown) => boolean) };

/** The options with the parts the types read (R202) as parameters. */
type TypedOptions<B, M, R, T, S, P> = Omit<B, "vars" | "varRecord" | "varTypes" | "varSchemas" | "opaque"> & {
  vars?: M;
  varRecord?: R;
  varTypes?: T;
  varSchemas?: S;
  opaque?: P;
};
import { formatProgram as formatProgramResult, formatTemplate as formatTemplateResult } from "../tools/format.ts";
import { complete as assistComplete, hover as assistHover } from "../tools/assist.ts";
import type { CompletionResult, HoverResult } from "../tools/assist.ts";
import { renderDetail as renderDetailOf, renderJSON as renderJSONOf, renderLine as renderLineOf } from "./render.ts";

export { HostError, RisorError, SOURCE_LIMIT };
export type { Diagnostic, Pos, Span, Usage, TemplateMode, SchemaOption };

/** The check deadline of an environment that gives none, in milliseconds (05-types.md 20.8 item 1, 03 3.6.1). */
export const DEFAULT_CHECK_DEADLINE_MS = 1_000;

/** Load step 0: declare (resolving the expected type and options). */
export const STEP_DECLARE = 0;
/** Load step 1: parse. */
export const STEP_PARSE = 1;
/** Load step 2: check and compile. */
export const STEP_CHECK = 2;
/** Load step 3: run. */
export const STEP_RUN = 3;
/** Load step 4: conform. */
export const STEP_CONFORM = 4;
/** Load step 5: decode. */
export const STEP_DECODE = 5;

/** The handle a host function is called with (03 3.5): it charges steps and allocation units, and gives what is left. */
export type Call = CallHandle;
export type { Remaining };

/** A completion (package F12, f12 3.1): the span it replaces and the candidates. */
export interface Completion {
  /** The source span of the prefix to replace with a candidate's `insert` text. */
  span: Span;
  /** The completion candidates, in display order. */
  items: Candidate[];
}

/** A hover record (package F12, f12 3.13). */
export interface Hover {
  /** The symbol kind: name, lambda, variable, function, namespace, field, method, constant or type. */
  kind: string;
  /** The source span of the hovered word or token. */
  span: Span;
  /** The printed type text, or null when not applicable. */
  type: string | null;
  /** The printed signature for a function or method, or null. */
  signature: string | null;
  /** The documentation text, or null when none. */
  doc: string | null;
  /** The span of the local binding or type line, or null. */
  declaration: Span | null;
}
import type { Candidate } from "../tools/assist.ts";
export type { Candidate };

/** A host function declaration (03 3.5). */
export interface HostFunction {
  /** The signature in type text: "(s: string, n?: int) => string !". */
  type: string;
  /**
   * Synchronous. Throw an `Error` (a `HostError`, say) to return an error:
   * `function-error`, whose message is the error's message. A `RisorError`,
   * such as the failure of a nested run, gives the message of its first
   * diagnostic, which is the diagnostic's `cause` (03 3.5.3). Any other thrown
   * value is a crash: `function-panic`.
   */
  call(handle: Call, ...args: unknown[]): unknown;
  /**
   * Its documentation (f16 11.6). Hover shows it as given; an empty string is
   * no documentation. It is not part of the environment's description.
   */
  doc?: string;
}

/** An opaque host type declaration (03 3.4.6). */
export interface OpaqueType {
  /** Whether a host value carries this type. */
  test(value: unknown): boolean;
  /** Methods: the receiver is the first argument of `call`. */
  methods?: Record<string, HostFunction>;
  /** Its documentation (f16 11.6), as for a host function. */
  doc?: string;
}

/** Run limits (03 3.6.1). Omit a field to keep the default or parent value. */
export interface Limits {
  /** Maximum evaluation steps (default 1,000,000). `null` turns the limit off. */
  steps?: number | null;
  /** Maximum allocation units (default 1,000,000). `null` turns the limit off. */
  allocation?: number | null;
  /** The deadline of one run, in milliseconds, or `null` for none (default). */
  deadlineMs?: number | null;
  /**
   * The deadline of one check, in milliseconds from its start (default
   * 1,000), or `null` for none. It bounds every check of the environment:
   * `check`, `compile`, a load, a template's program. Past it a check fails
   * with one diagnostic, `check-limit`, of phase `check`, with no span;
   * completion and hover give their empty result. It is not the run's
   * deadline, and it is not described. The test runner takes none, even with
   * a base that has one. A host whose programs are large sets a longer one or
   * turns it off (05-types.md 20.8).
   */
  checkDeadlineMs?: number | null;
  /** Maximum call and value-walk depth, from 1 to 400 (default 200). */
  depth?: number;
  /**
   * The most links of one chain in a program, from 1 to 256 (default 256):
   * operators of one level, steps, and conditionals through their `else`
   * (01 13.3). The check applies it; past it a check fails with one
   * diagnostic, `check-limit`, at the link one past the limit. The parse
   * applies 256 alone, so a program compiled without a check is held to 256.
   * Completion and hover do not read it (03 3.6.1, 05 20.9).
   */
  chain?: number;
  /**
   * The most variants of one union in a program type, from 1 to 256 (default
   * 256): `as`, `is`, annotations, `type` lines, and the union that `||` of
   * two tests makes (f05 2.6). Type text and schemas the host declares stay at
   * 256. Past it the check reports `check-limit`.
   */
  variants?: number;
  /**
   * The most entries of one map literal that are a spread or a computed key,
   * from 0 to 32 (default 32). Past it the check reports `check-limit` on the
   * literal (05 20.9).
   */
  merges?: number;
}

/** A named type (package F4, f04 3.1): by type text, by JSON Schema with F1's options, or by a `Type`. */
export type NamedType =
  | { name: string; type: string }
  | { name: string; schema: unknown; options?: SchemaOption[] }
  | { name: string; typeOf: Type };

/** The declarations of an environment (03 3.3.1; 05 Part E, E.3). */
export interface EnvOptions {
  /** Specification version, such as `"3.0"`; defaults to the newest offered. */
  version?: string;
  /** Variables, each by its own type text: `{age: "int"}`. */
  vars?: Record<string, string>;
  /** All variables as one record type in type text: `"{user: {age: int}}"`. */
  varRecord?: string;
  /** Variables declared by JSON Schema, each with its options (package F1, f01 2). */
  varSchemas?: Record<string, { schema: unknown; options?: SchemaOption[] }>;
  /** Variables, each by a `Type`. */
  varTypes?: Record<string, Type>;
  /** Host functions. Keys may have one namespace: "geo.distance". */
  functions?: Record<string, HostFunction>;
  /** Opaque types, by name. */
  opaque?: Record<string, OpaqueType>;
  /** Package F4: named types, in the order declared (f04 3.1). */
  namedTypes?: NamedType[];
  /** Package F6: the opt-in groups to turn on: `json`, `time`, `math`, `base64` (f06 2.1). */
  groups?: string[];
  /** Library entries the environment does not have (03 3.3.1). */
  without?: string[];
  /** The whole set of rejected check classes (05 17). Defaults to `["constant-condition"]`. */
  reject?: string[];
  /** Package F14: host facts; each lists variables of which at least one is not null in every run (f14 2). */
  someNotNull?: string[][];
  /** Execution limits for runs compiled in this environment (03 3.6.1). */
  limits?: Limits;
}

/** An opaque type in a child environment: with no `test`, it adds methods to an inherited type (03 3.3.2). */
export interface ChildOpaqueType {
  /** Replaces the parent's predicate when given; omit to inherit the parent's opaque type. */
  test?(value: unknown): boolean;
  /** Methods added to or replacing those of the opaque type. */
  methods?: Record<string, HostFunction>;
  /** Its documentation (f16 11.6). A type the child replaces brings its own; one it keeps keeps the parent's unless given. */
  doc?: string;
}

/** The declarations of a child environment (03 3.3.2). */
export interface WithOptions extends Omit<EnvOptions, "opaque"> {
  /** Opaque types declared or extended in the child environment. */
  opaque?: Record<string, ChildOpaqueType>;
}

/** Internal: what the runner and a child environment add to the declarations. */
export interface InternalEnvOptions extends EnvOptions {
  /** The opaque type names as a list, when it is given apart from `opaque` (a case file's `opaque`). */
  opaqueNames?: string[];
  /** The variables a child keeps from its parent (03 3.3.2). */
  inherited?: Declarations["inherited"];
  /** The named types a child keeps from its parent (f04 3.4). */
  inheritedTypes?: Declarations["inheritedTypes"];
  /** The host facts a child keeps from its parent (f14 2.6). */
  inheritedFacts?: string[][];
  /** The functions a child keeps from its parent: the names their signatures are read against (f04 3.4). */
  functionScopes?: Declarations["functionScopes"];
  /** As functionScopes, for the methods a child keeps. */
  methodScopes?: Declarations["methodScopes"];
}

/** Internal: the declarations of a child environment as the runner gives them. */
export interface InternalWithOptions extends Omit<InternalEnvOptions, "opaque" | "inherited" | "inheritedTypes" | "inheritedFacts" | "functionScopes" | "methodScopes"> {
  opaque?: Record<string, ChildOpaqueType>;
}

/** The variables of a run: an object, a `Map`, or a function from a name to its value. */
export type Vars = { readonly [name: string]: unknown } | ReadonlyMap<string, unknown> | ((name: string) => unknown);

/** The variables a run of a program takes: an object of the environment's variables (R202), a Map, or a function. */
type RunVars<V> = HostVars<V> | ReadonlyMap<string, unknown> | ((name: string) => unknown);

/** Internal: the outcome of one run, never thrown. */
export type Outcome =
  | { ok: true; value: unknown; usage: Usage }
  | { ok: false; diagnostic: InnerDiagnostic; usage: Usage };

/** Internal: the outcome of one Call stage invocation, never thrown (may carry multiple conformance diagnostics). */
export type CallOutcome =
  | { ok: true; value: unknown; usage: Usage }
  | { ok: false; diagnostics: InnerDiagnostic[]; usage: Usage };

/** The language's truthiness test (03 3.2.4). Not JavaScript's: [] and {} are falsy. */
export function truthy(value: unknown): boolean {
  return truthyOf(value);
}

/**
 * The JSON text of a result (03 3.2.4): keys in code point order, no white
 * space. Not a run: it charges nothing. Throws RisorError of phase `run`, with
 * no span: `wrong-kind` on an opaque value, `depth-exceeded` on nesting past
 * 200, `number-range` on a host number that cannot enter the language, and
 * `allocation-exceeded` (class `limit`) when the text passes its limit.
 *
 * The limit is in allocation units, given as the allocation limit is given
 * (`Limits.allocation`): a whole number of 0 or more, or `null` for none. The
 * default is 1,000,000. A text may weigh 64 × limit + 63 UTF-16 code units, so
 * the default allows about 64 MB. A value a run built cheaply can share its
 * parts, and its text can be far larger than the run's usage, so the writer
 * stops at the limit; its time and memory are bounded by the limit, not by the
 * value. A host that writes a result for another party gives the allocation
 * limit it gave the run (03 3.2.4 item 3). A limit that is not a whole number
 * of 0 or more, or null, is `bad-limit`, of phase `declare`.
 *
 *   jsonText(value)                    // at most 1,000,000 units
 *   jsonText(value, { limit: 1000 })   // the run's allocation limit, say
 *   jsonText(value, { limit: null })   // no limit
 */
export function jsonText(value: unknown, options?: { limit?: number | null }): string {
  return jsonTextOf(value, DEFAULT_CLASSIFIER, sizeLimitOf(options?.limit, "text"));
}

/**
 * Internal: a limit of size as a host gives it (03 3.2.4 item 1, f10 6.1 item
 * 12): undefined is the default, null is none (Infinity). Throws RisorError
 * `bad-limit` for anything else that is not a whole number of 0 or more.
 */
export function sizeLimitOf(limit: number | null | undefined, what: "text" | "copy"): number {
  if (limit === undefined) return DEFAULT_SIZE_LIMIT;
  if (limit === null) return Infinity;
  if (typeof limit !== "number" || !Number.isSafeInteger(limit) || limit < 0) throw declareError("bad-limit", `the ${what} limit must be a whole number of 0 or more, or off`);
  return limit;
}

/** Internal: the failure of a limit of size (03 3.2.4 item 2): the diagnostic of a run past its allocation limit, with that limit. */
export function sizeFailure(limit: number, cls: Classifier): InnerDiagnostic {
  return { phase: "run", code: "allocation-exceeded", class: "limit", message: messageOf(new RunFailure("allocation-exceeded", undefined, "default", { limit }), cls) };
}

/** Internal: `jsonText` with the opaque tests of an environment, and a text limit in units (Infinity for none). */
export function jsonTextOf(value: unknown, cls: Classifier, limit: number = DEFAULT_SIZE_LIMIT): string {
  const fail = (code: string, template: string): never => {
    throw new RisorError([{ phase: "run", code, message: messageOf(new RunFailure(code, undefined, template, { limit: 200 }), cls) }]);
  };
  const text = boundedJson(value, {
    kind: (v) => cls.kind(v),
    opaque: () => fail("wrong-kind", "json"),
    badNumber: () => fail("number-range", "host"),
    maxDepth: 200,
    deep: () => fail("depth-exceeded", "default"),
  }, maxWeight(limit));
  if (text === null) throw failure([sizeFailure(limit, cls)], null);
  return text;
}

function countsOf(type: string): Counts {
  const s = parseSignature(type);
  if (!s.ok) return { min: 0, max: Infinity, fns: [], rest: true };
  const a = arity(s.node);
  return { min: a.min, max: a.max, fns: s.node.params.map(() => null), rest: a.max === Infinity, names: s.node.params.map((p) => p.name) };
}

function hostImpl(f: HostFunction): HostImpl {
  return { counts: countsOf(f.type), call: (handle, args) => f.call(handle, ...args) };
}

/** The host facts, or a declare error for a value that is not a list of lists of names. */
function hostFacts(v: unknown): string[][] | undefined {
  if (v === undefined) return undefined;
  const ok = Array.isArray(v) && v.every((m) => Array.isArray(m) && m.every((x) => typeof x === "string"));
  if (!ok) throw declareError("bad-name", "someNotNull is a list of host facts, each a list of variable names");
  return (v as string[][]).map((m) => [...m]);
}

function namedDecls(ts: NamedType[] | undefined): NamedTypeDecl[] | undefined {
  return ts?.map((t) => ("typeOf" in t ? { name: t.name, typeOf: innerType(t.typeOf) } : t));
}

/**
 * Build an environment. Throws RisorError of phase `declare`. The variables
 * it declares give the TypeScript type of the variables a run takes (R202).
 */
export function createEnv<
  const M extends Record<string, string> = {},
  const R extends string = never,
  T extends Record<string, Type<any>> = {},
  S extends Record<string, { schema: unknown; options?: SchemaOption[] }> = {},
  P extends Record<string, unknown> = {},
>(options?: TypedOptions<EnvOptions, M, R, T, S, { [K in keyof P]: GuardedOpaque<P[K]> }>): Env<VarsOf<M, R, T, S, P>, P> {
  return buildEnv((options ?? {}) as EnvOptions) as Env<VarsOf<M, R, T, S, P>, P>;
}

/** A dictionary with no prototype, safe for names like `__proto__` and `constructor`. */
function nullDict<T>(entries?: Iterable<[string, T]>): Record<string, T> {
  const out: Record<string, T> = Object.create(null);
  if (entries !== undefined) for (const [k, v] of entries) out[k] = v;
  return out;
}

function checkStopDiagnostic(e: CheckStop): InnerDiagnostic {
  return { phase: "check", code: "check-limit", message: catalogMessage("check-limit", e.template, {}) };
}

/** Internal: build an environment with the declarations only the runner and `with` give. */
export function buildEnv(options: InternalEnvOptions = {}): Env {
  const methods = nullDict<string>();
  for (const [t, o] of Object.entries(options.opaque ?? {})) {
    for (const [m, f] of Object.entries(o.methods ?? {})) methods[`${t}.${m}`] = f.type;
  }
  const functions = nullDict<string>();
  for (const [k, f] of Object.entries(options.functions ?? {})) functions[k] = f.type;
  const limits = options.limits ?? {};
  const t = limits.deadlineMs;
  if (t !== undefined && t !== null && (typeof t !== "number" || !Number.isFinite(t) || t < 0)) {
    throw declareError("bad-limit", "the deadline must be a number of milliseconds of 0 or more, or off");
  }
  // 03 3.3.4, 05 20.8 item 1: a negative check deadline is bad-limit, as a negative deadline is.
  const ct = limits.checkDeadlineMs;
  if (ct !== undefined && ct !== null && (typeof ct !== "number" || !Number.isFinite(ct) || ct < 0)) {
    throw declareError("bad-limit", "the check deadline must be a number of milliseconds of 0 or more, or off");
  }
  const varTypes = options.varTypes === undefined ? undefined : nullDict(Object.entries(options.varTypes).map(([k, v]): [string, InnerType] => [k, innerType(v)]));
  const decls: Declarations = {
    version: options.version,
    env: options.varRecord,
    opaque: options.opaqueNames ?? Object.keys(options.opaque ?? {}),
    methods,
    functions,
    functionScopes: options.functionScopes,
    methodScopes: options.methodScopes,
    reject: options.reject,
    schemas: options.varSchemas,
    variableTexts: options.vars,
    varTypes,
    removed: options.without,
    groups: options.groups,
    inherited: options.inherited,
    types: namedDecls(options.namedTypes),
    inheritedTypes: options.inheritedTypes,
    facts: hostFacts(options.someNotNull),
    inheritedFacts: options.inheritedFacts,
    limits: {
      ...(limits.steps !== undefined ? { steps: limits.steps } : {}),
      ...(limits.allocation !== undefined ? { allocation: limits.allocation } : {}),
      ...(limits.depth !== undefined ? { depth: limits.depth } : {}),
      ...(limits.chain !== undefined ? { chain: limits.chain } : {}),
      ...(limits.variants !== undefined ? { variants: limits.variants } : {}),
      ...(limits.merges !== undefined ? { merges: limits.merges } : {}),
    },
  };
  const removed = new Set(options.without ?? []);
  const d = declare(decls, new Set([...FUNCTIONS.keys()].filter((k) => !removed.has(k))));
  if (!d.ok) throw new RisorError(d.diagnostics.map((x) => publicDiagnostic(x, null)));
  // 05 20.8 item 1: a check deadline not given is the default; null turns it off.
  const checkDeadlineMs = limits.checkDeadlineMs === undefined ? DEFAULT_CHECK_DEADLINE_MS : limits.checkDeadlineMs;
  return newEnv(d.env, options, limits.deadlineMs ?? null, checkDeadlineMs);
}

/** The internal type of a JSON Schema with options. Throws RisorError `bad-type`. */
function schemaType(schema: unknown, options: SchemaOption[]): InnerType {
  try {
    return typeOfSchema(schema, options);
  } catch (e) {
    if (e instanceof SchemaError) throw declareError("bad-type", e.message);
    throw e;
  }
}

/**
 * The JSON Schema of a type (package F16 slice D3, f16 11.5), as a plain JSON
 * value. Throws RisorError `bad-type` for a type that holds an opaque type or
 * a type variable, or two recursive types of one name, and for an invalid type.
 */
export function schemaOf(t: Type): unknown {
  try {
    return innerSchemaOf(innerType(t));
  } catch (e) {
    if (e instanceof SchemaRefused) throw declareError("bad-type", e.message);
    throw e;
  }
}

/**
 * The text of a type's JSON Schema (f16 11.5): its JSON form, with no white
 * space and the keys of every object in code point order, the same text in
 * every implementation. Throws as `schemaOf` does.
 */
export function schemaText(t: Type): string {
  return schemaJsonText(schemaOf(t) as Parameters<typeof schemaJsonText>[0]);
}

/** The type of a JSON Schema with options (package F1, f01 3, 4). Throws RisorError `bad-type`. */
export function typeFromSchema(schema: unknown, options: SchemaOption[] = []): Type {
  return typeOf(schemaType(schema, options));
}

/** The description of an environment (f01 5.3). */
export interface Description {
  /** Specification version, such as `"3.0"`. */
  version: string;
  /** Declared variables, each mapped to its printed type text. */
  variables: Record<string, string>;
  /** Declared host functions, each mapped to its printed signature. */
  functions: Record<string, string>;
  /** Declared opaque types, each mapped to its method signatures. */
  opaque: Record<string, Record<string, string>>;
  /** Library entries removed from this environment, sorted. */
  removed: string[];
  /** Check classes rejected by this environment, sorted. */
  reject: string[];
  /** Execution limits (without wall-clock deadline). */
  limits: { steps: number | null; allocation: number | null; depth: number; chain: number; variants: number; merges: number };
  /** Package F4 (f04 8): each named type, printed by structure; only when there is one. */
  types?: Record<string, string>;
  /** Package F6 (f06 2.7): the groups that are on, in code point order; only when one is. */
  groups?: string[];
  /** Package F14 (f14 9.1): each distinct host fact, its members in code point order; only when there is one. */
  facts?: { someNotNull: string[] }[];
}

/** The host facts of a description (f14 9.1): distinct, members sorted, lists in order name by name. */
function describedFacts(facts: string[][]): { someNotNull: string[] }[] {
  const lists = new Map<string, string[]>();
  for (const f of facts) {
    const sorted = [...new Set(f)].sort(compareText);
    lists.set(sorted.join("\u0000"), sorted);
  }
  const cmp = (a: string[], b: string[]) => {
    for (let i = 0; i < Math.min(a.length, b.length); i++) {
      const c = compareText(a[i], b[i]);
      if (c !== 0) return c;
    }
    return a.length - b.length;
  };
  return [...lists.values()].sort(cmp).map((someNotNull) => ({ someNotNull }));
}

/** The JSON text of a description (f01 5.3 item 5): keys in code point order, no white space. */
export function descriptionText(d: Description): string {
  return jsonText(d);
}

function noImplementation(): never {
  throw new Error("no implementation");
}

/** Internal: the outcome of a compile, never thrown for a problem of the program. */
export type CompileResult = { ok: true; program: Program } | { ok: false; diagnostics: InnerDiagnostic[]; source: Source };

/**
 * What the host expects of a result (03 3.2.3): type text, the word
 * "condition", a type by JSON Schema (package F10, f10 2.1), or a `Type`.
 */
export type Expected = string | { schema: unknown; options?: SchemaOption[] } | { type: Type };

/**
 * Package F16 slice D2 (f16 12.3 item 5): what the host expects of an entry
 * point's result: type text, a JSON Schema with options, or a `Type` (not `"condition"`).
 */
export type EntryExpected = string | { schema: unknown; options?: SchemaOption[] } | { type: Type };

/** One parameter of an entry point (package F16 slice D2, f16 12.6). */
export interface EntryParam {
  /** Parameter name, or `null` for a destructuring pattern or `_`. */
  readonly name: string | null;
  /** The parameter's annotated type. */
  readonly type: Type;
  /** The parameter's doc comment description, or `null` when none. */
  readonly doc: string | null;
  /** Whether the parameter has a default value. */
  readonly optional: boolean;
}

/** One `export const` entry point of a program (package F16 slice D2, f16 12.6). */
export interface Entry {
  /** The `const` name of the entry point. */
  readonly name: string;
  /** The doc comment description attached to `export`, or `null` when none. */
  readonly doc: string | null;
  /** The entry point's parameters, in written order. */
  readonly params: readonly EntryParam[];
  /** The input record type for `callRecord` and `schemaOf`, or `null` when the entry point has no input record. */
  readonly inputType: Type | null;
  /** The entry point's checked result type, or `null` for an unchecked compile. */
  readonly resultType: Type | null;
}

interface EntryMeta {
  readonly entry: Entry;
  readonly params: { name: string | null; innerType: InnerType; optional: boolean }[];
  readonly inputMode: "single" | "fields" | "none";
  readonly innerInputType: InnerType | null;
}

/** f16 12.5 Row 1: unfolding recursive references yields a single record alternative (not a tagged union, not nullable, not mixed). */
function isSingleRecord(t: InnerType): boolean {
  if (isAny(t)) return false;
  const u = unfold(t);
  if (isAny(u)) return false;
  return u.map !== undefined && u.union === undefined && kindCount(u) === 1;
}

/** Build entry point metadata in text order (f16 12.5, 12.6). */
function buildEntries(program: A.Program, res: Resolution, cls: Classifier, resultTypes: ReadonlyMap<string, InnerType> | null): EntryMeta[] {
  const out: EntryMeta[] = [];
  for (const c of program.consts) {
    if (!isEntryConst(c)) continue;
    const name = (c.pattern as A.NamePat).name!;
    const lam = c.value as A.Lambda;
    const doc = c.doc ?? null;
    const params = lam.params.map((p) => {
      const pName = p.pattern.kind === "NamePat" && p.pattern.name !== null && p.pattern.name !== "_" ? p.pattern.name : null;
      const innerType = p.type === null ? NEVER : (res.annTypes.get(p.type) ?? NEVER);
      const pDoc = p.doc ?? null;
      const optional = p.default !== null;
      return { name: pName, innerType, doc: pDoc, optional };
    });
    let inputMode: "single" | "fields" | "none";
    let innerInputType: InnerType | null;
    if (params.length === 1 && isSingleRecord(params[0].innerType)) {
      inputMode = "single";
      innerInputType = params[0].innerType;
    } else if (params.every((p) => p.name !== null)) {
      const fields: [string, InnerField][] = params.map((p) => {
        const f: InnerField = { type: p.innerType, optional: p.optional };
        if (p.doc !== null) f.desc = p.doc;
        return [p.name!, f];
      });
      const rec = recordInner(fields, NEVER);
      if (depth(rec) <= 64 && typeSize(rec) <= SIZE_LIMIT) {
        inputMode = "fields";
        innerInputType = rec;
      } else {
        inputMode = "none";
        innerInputType = null;
      }
    } else {
      inputMode = "none";
      innerInputType = null;
    }
    const rt = resultTypes === null ? null : (resultTypes.get(name) ?? NEVER);
    const entry: Entry = {
      name,
      doc,
      params: params.map((p) => ({ name: p.name, type: typeOf(p.innerType, cls), doc: p.doc, optional: p.optional })),
      inputType: innerInputType === null ? null : typeOf(innerInputType, cls),
      resultType: rt === null ? null : typeOf(rt, cls),
    };
    out.push({ entry, params: params.map((p) => ({ name: p.name, innerType: p.innerType, optional: p.optional })), inputMode, innerInputType });
  }
  return out;
}

/**
 * The option of each call that takes source text (03 3.6.1 item 5): parse,
 * template parse, the formatter, completion, hover and the load.
 */
export interface SourceOptions {
  /**
   * The most code points the text may have, a whole number from 0 to
   * 1,048,576, the default. A longer text is `source-too-large`, of phase
   * `parse`. A value out of range is `bad-limit`, of phase `declare`;
   * completion and hover give their empty result for it instead.
   */
  sourceLimit?: number;
}

/** Internal: the source limit of a call's options. Throws RisorError `bad-limit`. */
export function sourceLimitOf(options: SourceOptions | undefined): number {
  const v = options?.sourceLimit;
  if (v === undefined) return SOURCE_LIMIT;
  if (!validSourceLimit(v)) throw declareError("bad-limit", `the source limit must be a whole number from 0 to ${SOURCE_LIMIT}`);
  return v;
}

/** Options for `env.compile` (03 3.2.1; f16 12.3). */
export interface CompileOptions {
  /** Apply the type rules (05-types.md). Default true. The static rules always apply. */
  check?: boolean;
  /** The expected result (03 3.2.3; f10 2.1). */
  expected?: Expected;
  /** Package F16 slice D2: expected result type for each named entry point (f16 12.3 item 5). */
  entryExpected?: Record<string, EntryExpected>;
  /**
   * Cancels the check (05-types.md 20.8): a check that sees it aborted fails
   * with `check-limit`, of phase `check`, with no span. A check is
   * synchronous, so the signal is seen only if it is aborted before the call,
   * or by code the check itself runs (a getter of a signal-like object).
   */
  signal?: AbortSignal;
}

/** Options for `env.check` (03 3.2.1). */
export interface CheckOptions {
  /** Cancels the check, as `CompileOptions.signal` does (05-types.md 20.8). */
  signal?: AbortSignal;
}

/** What a load takes besides the environment and the text (package F10, f10 5.1). */
export interface LoadOptions extends SourceOptions {
  /** The type the value must have: type text, a JSON Schema, or a `Type`. */
  expected: string | { schema: unknown } | { type: Type };
  /** The variables of the run (03 3.4.1). */
  vars?: Vars;
  /** Optional cancellation signal for step 2 (check, 05-types.md 20.8) and step 3 (run). */
  signal?: AbortSignal;
  /** The most failures step 4 reports (f10 5.2 item 1). Default 1; below 1 is read as 1. */
  max?: number;
  /**
   * Make step 5, the decode into plain data (f10 6.6). Default true. Its copy
   * limit is the default of `decode`, 1,000,000 units, whatever the
   * environment's limits are (f10 6.1 item 12). For another limit, pass
   * `false` and call `decode(value, { limit })` on the value.
   */
  decode?: boolean;
}

/** Internal: the outcome of a load (f10 5.2 item 4). */
export type LoadOutcome<T = unknown> =
  | { ok: true; value: T; usage: Usage }
  | { ok: false; step: 0 | 1 | 2 | 3 | 4 | 5; diagnostics: InnerDiagnostic[]; usage?: Usage; source?: Source };

/** A load that failed (f10 5.2): the step, the diagnostics and the usage. */
export class LoadError extends RisorError {
  /** The load step that failed: 0 (declare), 1 (parse), 2 (check), 3 (run), 4 (conform) or 5 (decode). */
  readonly step: number;
  constructor(step: number, diagnostics: Diagnostic[], usage?: Usage) {
    super(diagnostics, usage);
    this.step = step;
  }
}

/**
 * Internal: the decode, its failure as data. `limit` is the copy limit in
 * units (f10 6.1 item 12), Infinity for none: the decode counts 1 + n for a
 * list or a map of n, the size of each key and of each string, at each place a
 * value stands, and charges before it copies.
 */
export function tryDecode(value: unknown, cls: Classifier = DEFAULT_CLASSIFIER, limit: number = DEFAULT_SIZE_LIMIT): { ok: true; value: unknown } | { ok: false; diagnostic: InnerDiagnostic } {
  class Stop {
    readonly d: InnerDiagnostic;
    constructor(d: InnerDiagnostic) {
      this.d = d;
    }
  }
  let count = 0;
  const charge = (n: number): void => {
    count += n;
    if (count > limit) throw new Stop(sizeFailure(limit, cls));
  };
  const walk = (v: unknown, path: (string | number)[]): unknown => {
    // A string is charged by its length before it is read: making it well formed keeps its length.
    if (typeof v === "string") {
      charge(div64(v.length));
      return readHost(v);
    }
    v = readHost(v);
    if (v === BAD_NUMBER) throw new Stop({ phase: "run", code: "number-range", path, message: "the host number cannot enter the language" });
    switch (cls.kind(v)) {
      case "null": return null;
      case "bool": return v;
      case "number": return Number(v) + 0;
      case "string":
        charge(div64((v as string).length));
        return v;
      case "list": {
        if (path.length >= 200) throw new Stop({ phase: "run", code: "depth-exceeded", message: messageOf(new RunFailure("depth-exceeded", undefined, "default", { limit: 200 }), cls) });
        const xs = v as unknown[];
        charge(1 + xs.length);
        return xs.map((x, i) => walk(x, [...path, i]));
      }
      case "map": {
        if (path.length >= 200) throw new Stop({ phase: "run", code: "depth-exceeded", message: messageOf(new RunFailure("depth-exceeded", undefined, "default", { limit: 200 }), cls) });
        // 1 + n and the size of each key, charged as the keys are read: a map
        // that cannot fit is refused before the rest of its keys are read.
        charge(1);
        const mk = sortedMapKeysWithin(v as object, limit - count, (k) => 1 + div64(k.length));
        if (mk === null) throw new Stop(sizeFailure(limit, cls));
        let n = mk.keys.length;
        for (const k of mk.keys) n += div64(k.length);
        charge(n);
        const out: Record<string, unknown> = {};
        for (let i = 0; i < mk.keys.length; i++) {
          const wf = mk.keys[i];
          const raw = mk.raw === null ? wf : mk.raw[i];
          Object.defineProperty(out, wf, { value: walk(mapGet(v as object, raw), [...path, wf]), enumerable: true, writable: true, configurable: true });
        }
        return out;
      }
      default:
        throw new Stop({ phase: "run", code: "not-conforming", class: "value", path, message: "an opaque value is not data, and is not decoded" });
    }
  };
  try {
    return { ok: true, value: walk(value, []) };
  } catch (e) {
    if (e instanceof Stop) return { ok: false, diagnostic: e.d };
    throw e;
  }
}

/**
 * The decode into plain data (package F10, f10 6.1 and 6.6): a copy in which a
 * map is an object whose own properties are exactly its keys, and a list an
 * Array. An opaque value is not-conforming at its path; a host number that
 * cannot enter the language is number-range; nesting deeper than 200 is
 * depth-exceeded with no path. Not a run: nothing is charged to a run. Throws
 * RisorError of phase `run`.
 *
 * The copy has a limit in allocation units (f10 6.1 item 12), given as the
 * allocation limit is given: a whole number of 0 or more, or `null` for none.
 * The default is 1,000,000. The decode counts 1 + n for each list or map of n,
 * and the size of each key and each string (its UTF-16 length / 64, rounded
 * down), at each place a value stands, so a value whose parts are shared counts
 * at the size of its tree. Past the limit it stops before it copies more, with
 * `allocation-exceeded` (class `limit`, no path). A limit that is not a whole
 * number of 0 or more, or null, is `bad-limit`, of phase `declare`.
 *
 *   decode(value)                    // at most 1,000,000 units
 *   decode(value, { limit: null })   // no limit
 */
export function decode(value: unknown, options?: { limit?: number | null }): unknown {
  const d = tryDecode(value, DEFAULT_CLASSIFIER, sizeLimitOf(options?.limit, "copy"));
  if (!d.ok) throw failure([d.diagnostic], null);
  return d.value;
}

/** A place where a checked program can still fail on a value (05 18): its class and span. */
export interface Site {
  /** The residual check class: dynamic, index, divide, value or host. */
  class: string;
  /** The source span of the operation that may fail. */
  span: Span;
}

/** The result of a check (03 3.2.1; 05 Part E, E.4; f16 12.6). */
export interface CheckResult {
  /** The type of the result (`never` when the program has no result expression). */
  type: Type;
  /** The residual failure sites for check classes the environment does not reject. */
  sites: Site[];
  /** The program's `export const` entry points, in text order (f16 12.6). */
  entries: readonly Entry[];
}

/** The library's signatures, for the checker (05 13.1). */
function librarySig(e: { name: string; record: { receiver?: string; signature: string; [k: string]: unknown } }, kind: "library"): CheckSig {
  const s = parseSignature(e.record.signature);
  if (!s.ok) throw new Error(`library signature ${e.name}`);
  let recv = null;
  if (e.record.receiver) {
    const r = parseReceiver(e.record.receiver);
    if (!r.ok) throw new Error(`library receiver ${e.name}`);
    recv = r.node;
  }
  return {
    name: e.name, kind, recv, sig: s.node,
    narrows: e.record.narrows !== undefined,
    tested: Array.isArray(e.record.tested) ? (e.record.tested as number[]) : [],
    renders: Array.isArray(e.record.renders) ? (e.record.renders as string[]).map((n) => s.node.params.findIndex((p) => p.name === n)).filter((i) => i >= 0) : [],
  };
}
const LIBRARY_FUNCTIONS = new Map([...FUNCTIONS].map(([k, e]) => [k, librarySig(e, "library")]));
const GROUP_SIGS = new Map([...GROUP_FUNCTIONS].map(([k, e]) => [k, librarySig(e, "library")]));
const LIBRARY_METHODS = new Map([...METHODS].map(([kind, m]) => [kind, new Map([...m].map(([k, e]) => [k, librarySig(e, "library")]))]));

function sitesOf(sites: InnerSite[], source: Source): Site[] {
  return sites.map((x) => ({ class: x.class, span: spanOf(source, x.span) }));
}

/**
 * The checker's sites of a check result whose `sites` are not yet made: a
 * long chain has a site at each step, and the outcome command writes each as
 * its four numbers (03 3.7.7 item 5), with no Span made.
 */
const unmadeSites = new WeakMap<CheckResult, { sites: InnerSite[]; source: Source }>();

/** A check result whose `sites` are made when first read. */
function lazyCheckResult(type: Type, inner: InnerSite[], source: Source, entries: readonly Entry[]): CheckResult {
  const r = { type } as CheckResult;
  const made = (sites: Site[]): Site[] => {
    unmadeSites.delete(r);
    Object.defineProperty(r, "sites", { value: sites, writable: true, enumerable: true, configurable: true });
    return sites;
  };
  Object.defineProperty(r, "sites", {
    enumerable: true,
    configurable: true,
    get: () => made(sitesOf(inner, source)),
    set: made,
  });
  r.entries = entries;
  unmadeSites.set(r, { sites: inner, source });
  return r;
}

/** Internal: the sites of a check result, each as its class and four numbers (03 3.7.7 item 5). */
export function lineSitesOf(r: CheckResult): { class: string; span: LineSpan }[] {
  const u = unmadeSites.get(r);
  if (u === undefined) return r.sites.map((x) => ({ class: x.class, span: lineSpanOf(x.span) }));
  return u.sites.map((x) => ({ class: x.class, span: u.source.lineSpan(x.span) }));
}

/** The names of an environment's library (05 E.2 item 8). */
export interface LibraryNames {
  /** The functions called by name, as `len`. */
  functions: string[];
  /** The groups that are on. */
  namespaces: string[];
  /** The entries of the groups that are on, by full name, as `json.parse`. */
  groupFunctions: string[];
  /** The methods, by receiver kind. */
  methods: { string: string[]; list: string[]; map: string[] };
}

let newEnv: (environment: Environment, options: InternalEnvOptions, deadlineMs: number | null, checkDeadlineMs: number | null) => Env;
let envOfFn: (env: Env) => Environment;
let envClassifierFn: (env: Env) => Classifier;
let envDeadlineMs: (env: Env) => number | null;
let envCheckDeadlineMsFn: (env: Env) => number | null;
let envDeclared: (env: Env) => InternalEnvOptions;
let envNoImpl: (env: Env) => boolean;
let setEnvNoImpl: (env: Env, v: boolean) => void;
let envDocOfFn: (env: Env, kind: "function" | "method" | "opaque", name: string) => string | null;
let envExpected: (env: Env, text: Expected | undefined) => CheckExpected;
let envExpectedTypeFn: (env: Env, e: Expected) => InnerType;
let envTypeOfTextFn: (env: Env, text: string, atoms?: Map<string, InnerRef>) => InnerType;
let envDeclaredTypeFn: (env: Env, text: string) => InnerType;
let envResolveEntryExpected: (env: Env, entryExpected: Record<string, EntryExpected> | undefined) => Map<string, InnerType>;
let envAssistCheckFn: (env: Env, program: A.Program, expected: Expected | undefined, sourceLength: number) => { resolution: Resolution; check: import("../types/check.ts").CheckResult };
let envCompileParts: (env: Env) => { staticEnv: StaticEnv; defaultStaticEnv: StaticEnv; checkEnv: CheckEnv; compileEnv: CompileEnv };

/**
 * An immutable environment of declarations against which programs are checked,
 * compiled and run (03 3.3). Build one with `createEnv` or `Env.fromDescription`.
 */
export class Env<V = any, N = any> {
  readonly #environment: Environment;
  readonly #compileEnv: CompileEnv;
  readonly #staticEnv: StaticEnv;
  readonly #checkEnv: CheckEnv;
  /** The static and check environments with the defaults of the three counts (03 3.6.1 item 7). */
  readonly #defaultStaticEnv: StaticEnv;
  readonly #defaultCheckEnv: CheckEnv;
  readonly #classifier: Classifier;
  readonly #deadlineMs: number | null;
  /** 05 20.8: the deadline of each check, in milliseconds (1,000 when not given); null for none. */
  readonly #checkDeadlineMs: number | null;
  readonly #options: InternalEnvOptions;
  readonly #docs = new Map<string, string>();
  #noImplementation = false;

  private constructor(environment: Environment, options: InternalEnvOptions, deadlineMs: number | null, checkDeadlineMs: number | null) {
    this.#environment = environment;
    // The limits as they were given: a child inherits these (03 3.3.2), not a caller's later change to its object.
    this.#options = options.limits === undefined ? options : { ...options, limits: { ...options.limits } };
    this.#deadlineMs = deadlineMs;
    this.#checkDeadlineMs = checkDeadlineMs;
    const fns = new Map<string, HostImpl>();
    for (const [k, f] of Object.entries(options.functions ?? {})) fns.set(k, hostImpl(f));
    const methods = new Map<string, Map<string, HostImpl>>();
    const tests: [string, (v: unknown) => boolean][] = [];
    for (const [t, o] of Object.entries(options.opaque ?? {})) {
      tests.push([t, o.test]);
      methods.set(t, new Map(Object.entries(o.methods ?? {}).map(([m, f]) => [m, hostImpl(f)])));
    }
    this.#classifier = new Classifier(tests);
    // f16 11.6: each Doc is copied when the environment is built, so a later change to the options changes nothing.
    const keep = (key: string, d: unknown) => {
      if (typeof d === "string" && d !== "") this.#docs.set(key, d);
    };
    for (const [k, f] of Object.entries(options.functions ?? {})) if (environment.functions.has(k)) keep(`function:${k}`, f.doc);
    for (const [t, o] of Object.entries(options.opaque ?? {})) {
      if (environment.opaque.has(t)) keep(`opaque:${t}`, o.doc);
      for (const [m, f] of Object.entries(o.methods ?? {})) if (environment.methods.has(`${t}.${m}`)) keep(`method:${t}.${m}`, f.doc);
    }
    this.#compileEnv = { functions: fns, methods, removed: environment.removed };
    const hostCounts = new Map<string, Counts>();
    for (const [k, f] of fns) hostCounts.set(k, f.counts);
    // f06 2.5: a group that is on is a namespace; its entries are library functions, its constants are read.
    const on = environment.groups;
    const groupEntries = [...GROUP_FUNCTIONS].filter(([k, e]) => on.has(e.group) && !environment.removed.has(k));
    const constants = new Map([...GROUP_CONSTANTS].filter(([k, c]) => on.has(c.group) && !environment.removed.has(k)).map(([k, c]) => [k, c.value]));
    const libraryMethods =
      environment.removed.size === 0
        ? LIBRARY_METHODS
        : new Map([...LIBRARY_METHODS].map(([kind, m]) => [kind, new Map([...m].filter(([k]) => !environment.removed.has(`${kind}.${k}`)))]));
    this.#staticEnv = {
      methods: libraryMethods,
      variables: new Set(environment.variables.keys()),
      hostFunctions: hostCounts,
      namespaces: on.size === 0 ? environment.namespaces : new Set([...environment.namespaces, ...on]),
      library: new Map([...functionCounts()].filter(([k]) => !environment.removed.has(k)).concat(groupEntries.map(([k, e]) => [k, e.counts]))),
      typeNames: { opaque: environment.opaque, named: environment.named },
      constants,
      variants: environment.limits.variants,
    };
    const hostSig = (name: string, sig: SigNode, recv: TypeNode | null, scope: TypeScope | undefined): CheckSig => ({
      name, kind: "host", recv, sig, narrows: false, tested: [], renders: [], ...(scope !== undefined ? { scope } : {}),
    });
    const methodSigs = new Map<string, Map<string, CheckSig>>();
    for (const m of environment.methods.values()) {
      if (!methodSigs.has(m.type)) methodSigs.set(m.type, new Map());
      methodSigs.get(m.type)!.set(m.name, hostSig(`${m.type}.${m.name}`, m.sig, { t: "name", name: m.type }, m.scope));
    }
    this.#checkEnv = {
      opaque: environment.opaque,
      named: environment.named,
      variables: environment.variableTypes,
      functions: new Map([...environment.functions].map(([k, fn]) => [k, hostSig(k, fn.sig, null, fn.scope)])),
      library: environment.removed.size === 0 && groupEntries.length === 0
        ? LIBRARY_FUNCTIONS
        : new Map([...LIBRARY_FUNCTIONS].filter(([k]) => !environment.removed.has(k)).concat(groupEntries.map(([k]) => [k, GROUP_SIGS.get(k)!]))),
      libraryMethods,
      methods: methodSigs,
      reject: environment.reject,
      facts: environment.facts,
      counts: { chain: environment.limits.chain, variants: environment.limits.variants, merges: environment.limits.merges },
    };
    // 03 3.6.1 item 7, 05 20.9 items 4 and 6: a compile without a check, completion and hover are held to the
    // defaults of the three counts, not to a host's lower limits.
    const lowered = environment.limits.chain !== DEFAULT_LIMITS.chain || environment.limits.variants !== DEFAULT_LIMITS.variants || environment.limits.merges !== DEFAULT_LIMITS.merges;
    this.#defaultStaticEnv = lowered ? { ...this.#staticEnv, variants: DEFAULT_LIMITS.variants } : this.#staticEnv;
    this.#defaultCheckEnv = lowered ? { ...this.#checkEnv, counts: undefined } : this.#checkEnv;
  }

  static {
    newEnv = (environment, options, deadlineMs, checkDeadlineMs) => new Env(environment, options, deadlineMs, checkDeadlineMs);
    envOfFn = (env) => env.#environment;
    envClassifierFn = (env) => env.#classifier;
    envDeadlineMs = (env) => env.#deadlineMs;
    envCheckDeadlineMsFn = (env) => env.#checkDeadlineMs;
    envDeclared = (env) => env.#options;
    envNoImpl = (env) => env.#noImplementation;
    setEnvNoImpl = (env, v) => {
      env.#noImplementation = v;
    };
    envDocOfFn = (env, kind, name) => env.#docs.get(`${kind}:${name}`) ?? null;
    envExpected = (env, text) => env.#expected(text);
    envExpectedTypeFn = (env, e) => env.#expectedType(e);
    envTypeOfTextFn = (env, text, atoms) => env.#typeOfText(text, atoms);
    envDeclaredTypeFn = (env, text) => env.#declaredType(text);
    envResolveEntryExpected = (env, entryExpected) => env.#resolveEntryExpected(entryExpected);
    envAssistCheckFn = (env, program, expected, sourceLength) => env.#assistCheck(program, expected, sourceLength);
    envCompileParts = (env) => ({ staticEnv: env.#staticEnv, defaultStaticEnv: env.#defaultStaticEnv, checkEnv: env.#checkEnv, compileEnv: env.#compileEnv });
  }

  /**
   * An environment from a description (f01 5.4). It has no implementation of
   * any function or method: compiling against it fails with `no-implementation`
   * while it declares one. Throws RisorError (`declare`) for an error of 03
   * 3.3.4, and a plain Error for a value that is not a description.
   */
  static fromDescription(description: unknown): Env {
    const d = description as Record<string, unknown>;
    const bad = (what: string): never => {
      throw new Error(`not a description: ${what}`);
    };
    const isObj = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);
    const strings = (v: unknown, what: string): Record<string, string> => {
      if (!isObj(v) || !Object.values(v).every((x) => typeof x === "string")) bad(what);
      return v as Record<string, string>;
    };
    if (!isObj(d)) bad("not an object");
    const keys = ["version", "variables", "functions", "opaque", "removed", "reject", "limits"];
    for (const k of Object.keys(d)) if (!keys.includes(k) && k !== "types" && k !== "groups" && k !== "facts") bad(`the key ${k}`);
    // f14 9.2: each entry of `facts` is an object {someNotNull: [names]}.
    let facts: string[][] | undefined;
    if (Object.hasOwn(d, "facts")) {
      const fs = d.facts;
      if (!Array.isArray(fs) || !fs.every((x) => isObj(x) && Object.keys(x).length === 1 && Array.isArray(x.someNotNull) && (x.someNotNull as unknown[]).every((n) => typeof n === "string"))) bad("facts");
      facts = (fs as { someNotNull: string[] }[]).map((x) => [...x.someNotNull]);
    }
    for (const k of keys) if (!Object.hasOwn(d, k)) bad(`no key ${k}`);
    // f04 8 item 3: each entry of `types` is a named type by type text.
    const groups = Object.hasOwn(d, "groups") ? (Array.isArray(d.groups) && d.groups.every((x) => typeof x === "string") ? (d.groups as string[]) : bad("groups")) : undefined;
    const types = Object.hasOwn(d, "types") ? Object.entries(strings(d.types, "types")).map(([name, type]) => ({ name, type })) : undefined;
    if (typeof d.version !== "string") bad("version");
    const variables = strings(d.variables, "variables");
    const functions = strings(d.functions, "functions");
    if (!isObj(d.opaque)) bad("opaque");
    const opaque = nullDict<OpaqueType>();
    for (const [t, ms] of Object.entries(d.opaque as Record<string, unknown>)) {
      const methods = nullDict<HostFunction>();
      for (const [m, sig] of Object.entries(strings(ms, `the methods of ${t}`))) methods[m] = { type: sig, call: noImplementation };
      opaque[t] = { test: () => false, methods };
    }
    const list = (v: unknown, what: string): string[] => {
      if (!Array.isArray(v) || !v.every((x) => typeof x === "string")) bad(what);
      return v as string[];
    };
    const removed = list(d.removed, "removed");
    const reject = list(d.reject, "reject");
    if (!isObj(d.limits)) bad("limits");
    const lim = d.limits as Record<string, unknown>;
    const lk = ["steps", "allocation", "depth", "chain", "variants", "merges"];
    for (const k of Object.keys(lim)) if (!lk.includes(k)) bad(`the limit ${k}`);
    for (const k of lk) if (!Object.hasOwn(lim, k)) bad(`no limit ${k}`);
    const num = (v: unknown, nullable: boolean, what: string) => {
      if (v === null && nullable) return null;
      if (typeof v !== "number") bad(what);
      return v as number;
    };
    const env = createEnv({
      version: d.version as string,
      vars: variables,
      opaque,
      functions: nullDict(Object.entries(functions).map(([k, sig]): [string, HostFunction] => [k, { type: sig, call: noImplementation }])),
      without: removed,
      reject,
      namedTypes: types,
      groups,
      someNotNull: facts,
      limits: {
        steps: num(lim.steps, true, "steps"),
        allocation: num(lim.allocation, true, "allocation"),
        depth: num(lim.depth, false, "depth") as number,
        chain: num(lim.chain, false, "chain") as number,
        variants: num(lim.variants, false, "variants") as number,
        merges: num(lim.merges, false, "merges") as number,
      },
    });
    setEnvNoImpl(env, true);
    return env;
  }

  #expected(text: Expected | undefined): CheckExpected {
    if (text === undefined) return { kind: "none" };
    if (text === "condition") return { kind: "condition" };
    const fail = (m: string): never => {
      throw declareError("bad-type", `the expected result: ${m}`);
    };
    if (typeof text !== "string" && "type" in text) {
      const t = innerType(text.type);
      // As for varTypes and namedTypes: every opaque name must be declared here.
      for (const n of opaqueNamesIn(t)) if (!this.#environment.opaque.has(n)) fail(`${n} is not a declared opaque type`);
      if (depth(t, 70) > 64) fail("a type deeper than 64");
      if (variantsOver(t)) fail("a union of more than 256 variants");
      if (typeSize(t) > SIZE_LIMIT) fail("a type larger than 100,000");
      return { kind: "type", type: t };
    }
    if (typeof text !== "string") {
      // f10 2.1: only `closed` is accepted; the schema's errors and the limits of F1 3.10 are bad-type.
      const opts = text.options ?? [];
      for (const o of opts) if (o !== "closed") fail(`the option ${o} states what a host did to a value it supplied, and nobody supplies a result`);
      let t: InnerType;
      try {
        t = typeOfSchema(text.schema, opts);
      } catch (e) {
        if (e instanceof SchemaError) return fail(e.message);
        throw e;
      }
      if (depth(t, 70) > 64) fail("a type deeper than 64");
      if (variantsOver(t)) fail("a union of more than 256 variants");
      if (typeSize(t) > SIZE_LIMIT) fail("a type larger than 100,000");
      return { kind: "type", type: t };
    }
    const t = parseTypeText(text);
    if (!t.ok) fail(t.message);
    let x: InnerType;
    try {
      x = fromNode((t as { node: TypeNode }).node, { opaque: this.#environment.opaque, named: this.#environment.named });
    } catch (e) {
      return fail((e as Error).message);
    }
    // 05 20.7, 19.5: a declared type over the limits is bad-type, whatever form it is given in.
    if (depth(x, 70) > 64) fail("a type deeper than 64");
    if (variantsOver(x)) fail("a union of more than 256 variants");
    if (typeSize(x) > SIZE_LIMIT) fail("a type larger than 100,000");
    return { kind: "type", type: x };
  }

  #expectedType(e: Expected): InnerType {
    const x = this.#expected(e);
    if (x.kind !== "type") throw declareError("bad-type", "the expected result is not a type");
    return x.type;
  }

  #typeOfText(text: string, atoms?: Map<string, InnerRef>): InnerType {
    const t = parseTypeText(text);
    if (!t.ok) throw new Error(t.message);
    if (atoms !== undefined) return fromNode(t.node, { opaque: this.#environment.opaque, atoms });
    return fromNode(t.node, { opaque: this.#environment.opaque, named: this.#environment.named });
  }

  /** The description of this environment (f01 5.3). */
  describe(): Description {
    const e = this.#environment;
    const sorted = <T>(m: Iterable<[string, T]>) => Object.fromEntries([...m].sort((a, b) => compareText(a[0], b[0])));
    const opaqueAcc = nullDict<Record<string, string>>();
    for (const t of [...e.opaque].sort(compareText)) opaqueAcc[t] = nullDict<string>();
    // f17 12.4: each named type, and each recursive type by its name, printed by its unfolding.
    const types = new Map<string, string>();
    for (const [k, t] of e.named) {
      const r = soleRef(t);
      types.set(k, r !== null && r.name === k ? printUnfolded(t) : printType(t));
    }
    for (const [k, r] of e.recursive) if (!types.has(k) && r.def !== undefined) types.set(k, printType(r.def));
    for (const m of e.methods.values()) opaqueAcc[m.type][m.name] = printSignature(m.sig, (m.scope ?? e).opaque, (m.scope ?? e).named);
    const opaque = sorted(Object.keys(opaqueAcc).map((t): [string, Record<string, string>] => [t, sorted(Object.entries(opaqueAcc[t]))]));
    return {
      version: e.version,
      variables: sorted([...e.variableTypes].map(([k, t]) => [k, printType(t)])),
      functions: sorted([...e.functions].map(([k, f]) => [k, printSignature(f.sig, (f.scope ?? e).opaque, (f.scope ?? e).named)])),
      opaque,
      removed: [...e.removed].sort(compareText),
      reject: [...e.reject].sort(compareText),
      limits: { steps: e.limits.steps, allocation: e.limits.allocation, depth: e.limits.depth, chain: e.limits.chain, variants: e.limits.variants, merges: e.limits.merges },
      ...(types.size > 0 ? { types: sorted(types) } : {}),
      ...(e.groups.size > 0 ? { groups: [...e.groups].sort(compareText) } : {}),
      ...(e.facts.length > 0 ? { facts: describedFacts(e.facts) } : {}),
    };
  }

  /**
   * The names of the library this environment has (05 E.2 item 8): the
   * functions called by name, the namespaces of the groups that are on, their
   * entries by full name, and the methods by receiver kind. Each list is
   * sorted; removed entries are not in it.
   */
  libraryNames(): LibraryNames {
    const e = this.#environment;
    const sort = (xs: Iterable<string>) => [...xs].sort(compareText);
    const methods: LibraryNames["methods"] = { string: [], list: [], map: [] };
    for (const [kind, m] of METHODS) {
      if (kind !== "string" && kind !== "list" && kind !== "map") continue;
      methods[kind] = sort([...m.keys()].filter((k) => !e.removed.has(`${kind}.${k}`)));
    }
    return {
      functions: sort([...FUNCTIONS.keys()].filter((k) => !e.removed.has(k))),
      namespaces: sort(e.groups),
      groupFunctions: sort([...GROUP_FUNCTIONS].filter(([k, f]) => e.groups.has(f.group) && !e.removed.has(k)).map(([k]) => k)),
      methods,
    };
  }

  /**
   * A type from type text, read against this environment's opaque and named
   * types (05 19.5, f04 7.1 item 4). Throws RisorError `bad-type`.
   */
  parseType<const S extends string>(text: S): Type<Infer<S, Marked<N>>> {
    return typeOf(this.#declaredType(text), this.#classifier) as Type<Infer<S, Marked<N>>>;
  }

  #declaredType(text: string): InnerType {
    const fail = (m: string): never => {
      throw declareError("bad-type", `the type: ${m}`);
    };
    const p = parseTypeText(text);
    if (!p.ok) return fail(p.message);
    let t: InnerType;
    try {
      t = fromNode(p.node, { opaque: this.#environment.opaque, named: this.#environment.named });
    } catch (e) {
      return fail((e as Error).message);
    }
    if (depth(t, 70) > 64) fail("a type deeper than 64");
    if (variantsOver(t)) fail("a union of more than 256 variants");
    if (typeSize(t) > SIZE_LIMIT) fail("a type larger than 100,000");
    return t;
  }

  #resolveEntryExpected(entryExpected: Record<string, EntryExpected> | undefined): Map<string, InnerType> {
    const out = new Map<string, InnerType>();
    if (entryExpected === undefined) return out;
    for (const [name, exp] of Object.entries(entryExpected)) {
      if (exp === "condition") throw declareError("bad-type", `the expected result of ${name}: condition is not allowed for an entry point`);
      out.set(name, this.#expectedType(exp));
    }
    return out;
  }

  /**
   * Check a program (03 3.2.1): the static rules and the type rules. Throws
   * RisorError of phase `declare` (a bad expected result, `no-result`, or `bad-name`) or `check`.
   * Past the environment's check deadline, or cancelled by `options.signal`,
   * the check fails with one diagnostic, `check-limit`, with no span (05 20.8).
   */
  check(x: Expr, expected?: Expected, entryExpected?: Record<string, EntryExpected>, options: CheckOptions = {}): CheckResult {
    const exp = this.#expected(expected);
    const entryExp = this.#resolveEntryExpected(entryExpected);
    const prog = exprProgram(x);
    const src = exprSource(x);
    if (prog.result === null && expected !== undefined) {
      throw declareError("no-result", "the program has no result expression");
    }
    if (entryExp.size > 0) {
      const names = new Set(prog.consts.filter(isEntryConst).map((c) => (c.pattern as A.NamePat).name!));
      for (const name of entryExp.keys()) {
        if (!names.has(name)) throw declareError("bad-name", `${name} is not an entry point of the program`);
      }
    }
    const out = withCheckBudget(this.#checkDeadlineMs, options.signal, () => {
      try {
        const s = staticRules(prog, this.#staticEnv, src);
        const c = check(prog, s.resolution, this.#checkEnv, exp, s.diagnostics, src, entryExp.size > 0 ? entryExp : undefined);
        return { s, c };
      } catch (e) {
        if (e instanceof CheckStop) return { s: null, c: { diagnostics: [checkStopDiagnostic(e)] } };
        throw e;
      }
    });
    if (out.s === null || out.c.diagnostics.length > 0) throw failure(out.c.diagnostics, src);
    const entries = buildEntries(prog, out.s.resolution, this.#classifier, out.c.entryTypes).map((m) => m.entry);
    return { type: typeOf(out.c.type, this.#classifier), sites: sitesOf(out.c.sites, src), entries };
  }

  /**
   * The check of a program that assist repaired (f12 3.3). `sourceLength`: the
   * code points of its source; a token the repair inserted stands past them,
   * and is no text of a lambda (05 20.3).
   */
  #assistCheck(program: A.Program, expected: Expected | undefined, sourceLength: number): { resolution: Resolution; check: import("../types/check.ts").CheckResult } {
    let exp: CheckExpected = { kind: "none" };
    try {
      exp = this.#expected(expected);
    } catch {
      exp = { kind: "none" };
    }
    // 05 20.9 item 6: completion and hover are not changed by a host's lower limits.
    const s = staticRules(program, this.#defaultStaticEnv);
    const c = check(program, s.resolution, this.#defaultCheckEnv, exp, s.diagnostics, undefined, undefined, sourceLength);
    return { resolution: s.resolution, check: c };
  }

  /**
   * A child environment (03 3.3.2). A child's declaration replaces the parent's
   * declaration of the same name in the same space: variables and host
   * functions are one space, opaque types another (03 3.3.4 item 1). An opaque
   * type the child declares (with `test`) replaces the parent's whole; one given
   * with methods only adds or replaces those methods. The clash rules apply to
   * the child as it stands. Rejected classes are the parent's unless given, and
   * each limit is the parent's unless given; entries removed add up. Throws RisorError of phase `declare`.
   */
  with<
    const M extends Record<string, string> = {},
    const R extends string = never,
    T extends Record<string, Type<any>> = {},
    S extends Record<string, { schema: unknown; options?: SchemaOption[] }> = {},
    P extends Record<string, unknown> = {},
  >(options?: TypedOptions<WithOptions, M, R, T, S, { [K in keyof P]: GuardedChildOpaque<P[K]> }>): Env<ChildVars<V, VarsOf<M, R, T, S, ChildNames<N, P>>>, ChildNames<N, P>> {
    return childEnv(this, (options ?? {}) as WithOptions) as Env<ChildVars<V, VarsOf<M, R, T, S, ChildNames<N, P>>>, ChildNames<N, P>>;
  }

  /**
   * Compile a program, with a check unless `check: false`. Throws RisorError
   * of phase `declare` or `check`.
   */
  compile(x: Expr, options: CompileOptions = {}): Program<V> {
    const r = tryCompile(this, x, options);
    if (!r.ok) throw failure(r.diagnostics, r.source);
    return r.program as Program<V>;
  }

  /** Completion at a position of a text that need not parse (package F12, f12 3.1). */
  complete(text: string, pos: Pos, expected?: Expected, options: SourceOptions = {}): Completion {
    const limit = options.sourceLimit === undefined ? SOURCE_LIMIT : options.sourceLimit;
    const c: CompletionResult = assistComplete(this, text, { line: pos.line, column: pos.column } as Position, expected, limit);
    return { span: spanFromLine(c.span), items: c.items };
  }

  /** The hover record at a position of a text that need not parse (package F12, f12 3.13), or null. */
  hover(text: string, pos: Pos, expected?: Expected, options: SourceOptions = {}): Hover | null {
    const limit = options.sourceLimit === undefined ? SOURCE_LIMIT : options.sourceLimit;
    const h: HoverResult | null = assistHover(this, text, { line: pos.line, column: pos.column } as Position, expected, limit);
    if (h === null) return null;
    return { ...h, span: spanFromLine(h.span), declaration: h.declaration === null ? null : spanFromLine(h.declaration) };
  }
}

/** Internal: accessors for sibling modules (tools, testing, suite runner). Not exported from `src/index.ts`. */
export {
  envOfFn as envOf,
  envClassifierFn as envClassifier,
  envDocOfFn as envDocOf,
  envExpectedTypeFn as envExpectedType,
  envTypeOfTextFn as envTypeOfText,
  envDeclaredTypeFn as envDeclaredType,
  envAssistCheckFn as envAssistCheck,
  envCheckDeadlineMsFn as envCheckDeadlineMs,
};

/** The keys of `o` whose value is not undefined. */
function definedOnly<T extends object>(o: T): Partial<T> {
  return Object.fromEntries(Object.entries(o).filter(([, v]) => v !== undefined)) as Partial<T>;
}

/** Internal: a child environment, with the declarations the runner gives. */
export function childEnv(parent: Env, options: InternalWithOptions = {}): Env {
  const p = envDeclared(parent);
  const pe = envOfFn(parent);
  const valueNames = new Set<string>([...Object.keys(options.vars ?? {}), ...Object.keys(options.varSchemas ?? {}), ...Object.keys(options.varTypes ?? {}), ...Object.keys(options.functions ?? {})]);
  if (options.varRecord !== undefined) {
    const t = parseEnvRecord(options.varRecord);
    if (t.ok && t.node.t === "record") for (const f of t.node.fields) valueNames.add(f.key);
  }
  const inherited = new Map<string, { node: TypeNode; type: InnerType | undefined }>();
  for (const [n, node] of pe.variables) if (!valueNames.has(n)) inherited.set(n, { node, type: pe.variableTypes.get(n) });
  const functions = nullDict<HostFunction>();
  for (const [k, f] of Object.entries(p.functions ?? {})) if (!valueNames.has(k)) functions[k] = { ...f, doc: envDocOfFn(parent, "function", k) ?? undefined };
  Object.assign(functions, options.functions ?? {});
  // Opaque types: the parent's, less those the child declares.
  const childTypes = new Set(options.opaqueNames ?? Object.entries(options.opaque ?? {}).filter(([, o]) => o.test !== undefined).map(([k]) => k));
  const opaqueNames = [...pe.opaque].filter((t) => !childTypes.has(t));
  const opaque = nullDict<OpaqueType>();
  // f16 11.6 item 4: what the child inherits keeps the Doc the parent copied.
  const parentOpaque = p.opaque;
  const inheritedMethods = (t: string): Record<string, HostFunction> => {
    const ms = parentOpaque !== undefined && Object.hasOwn(parentOpaque, t) ? parentOpaque[t].methods : undefined;
    return nullDict(Object.entries(ms ?? {}).map(([m, f]): [string, HostFunction] => [m, { ...f, doc: envDocOfFn(parent, "method", `${t}.${m}`) ?? undefined }]));
  };
  for (const t of opaqueNames) {
    const test = parentOpaque !== undefined && Object.hasOwn(parentOpaque, t) ? parentOpaque[t].test : (() => false);
    opaque[t] = { test, methods: inheritedMethods(t), doc: envDocOfFn(parent, "opaque", t) ?? undefined };
  }
  for (const [t, o] of Object.entries(options.opaque ?? {})) {
    // f16 11.6 item 4: a replacement brings its own Doc; a type kept keeps its parent's.
    if (childTypes.has(t)) opaque[t] = { test: o.test ?? (() => false), methods: nullDict(Object.entries(o.methods ?? {})), doc: o.doc };
    else if (Object.hasOwn(opaque, t)) {
      Object.assign(opaque[t].methods!, o.methods ?? {});
      if (o.doc !== undefined) opaque[t].doc = o.doc;
    } else {
      // A method of a type neither declares: declare reports it (bad-signature),
      // and an invalid opaque type name with no methods reports bad-name as createEnv does.
      opaque[t] = { test: () => false, methods: nullDict(Object.entries(o.methods ?? {})), doc: o.doc };
      if (!/^[A-Z][A-Za-z0-9_]+$/.test(t)) opaqueNames.push(t);
    }
  }
  for (const t of childTypes) if (!opaqueNames.includes(t)) opaqueNames.push(t);
  // f04 3.4 item 1: an inherited signature keeps the types it had in the parent, whatever names the child declares.
  const parentScope: TypeScope = { opaque: pe.opaque, named: pe.named };
  const functionScopes = new Map<string, TypeScope>();
  for (const k of Object.keys(functions)) {
    if (options.functions !== undefined && Object.hasOwn(options.functions, k)) continue;
    const fn = pe.functions.get(k);
    if (fn !== undefined) functionScopes.set(k, fn.scope ?? parentScope);
  }
  const methodScopes = new Map<string, TypeScope>();
  for (const t of opaqueNames) {
    if (childTypes.has(t)) continue;
    for (const m of Object.keys(opaque[t]?.methods ?? {})) {
      const own = options.opaque !== undefined && Object.hasOwn(options.opaque, t) ? options.opaque[t].methods : undefined;
      if (own !== undefined && Object.hasOwn(own, m)) continue;
      const md = pe.methods.get(`${t}.${m}`);
      if (md !== undefined) methodScopes.set(`${t}.${m}`, md.scope ?? parentScope);
    }
  }
  // f04 3.4: the parent's named types, less those the child declares.
  const childNamed = new Set((options.namedTypes ?? []).map((t) => t.name));
  const inheritedTypes = new Map([...pe.named].filter(([k]) => !childNamed.has(k)));
  // f14 2.6: the parent's host facts, less those that name a variable the child replaces.
  const inheritedFacts = pe.facts.filter((m) => !m.some((n) => valueNames.has(n)));
  const env = buildEnv({
    someNotNull: options.someNotNull,
    inheritedFacts,
    version: options.version ?? p.version,
    varRecord: options.varRecord,
    vars: options.vars,
    varSchemas: options.varSchemas,
    varTypes: options.varTypes,
    inherited,
    namedTypes: options.namedTypes,
    inheritedTypes,
    functions,
    functionScopes,
    opaque,
    opaqueNames,
    methodScopes,
    reject: options.reject ?? (p.reject !== undefined ? p.reject : [...pe.reject]),
    // Field by field: a limit the child does not give is the parent's (03 3.3.2).
    // A key whose value is undefined is not given, as in createEnv.
    limits: options.limits === undefined ? p.limits : { ...p.limits, ...definedOnly(options.limits) },
    without: [...pe.removed, ...(options.without ?? [])],
    // f06 2.6 item 1: the parent's groups and the child's own.
    groups: [...pe.groups, ...(options.groups ?? [])],
  });
  setEnvNoImpl(env, envNoImpl(parent));
  return env;
}

/** Internal: parse when given text, then apply the static rules and compile. Problems are data. */
export function tryCompile(env: Env, input: string | Expr, options: CompileOptions = {}, sourceLimit: number = SOURCE_LIMIT, lazySites = false): CompileResult {
  const pe = envOfFn(env);
  if (envNoImpl(env) && (pe.functions.size > 0 || pe.methods.size > 0)) {
    throw declareError("no-implementation", "the environment declares a function with no implementation");
  }
  const checked = options.check !== false;
  // 03 3.3.1, f10 2.1 item 6, f16 12.3 items 4 and 5: validate expected results in every compile.
  const exp = options.expected !== undefined ? envExpected(env, options.expected) : { kind: "none" as const };
  const entryExp = envResolveEntryExpected(env, options.entryExpected);
  let x: Expr;
  if (typeof input === "string") {
    const p = parseSource(input, sourceLimit);
    if (!p.ok) return { ok: false, diagnostics: p.diagnostics, source: p.source };
    x = newExprFn(p.source, p.program);
  } else x = input;
  const xProg = exprProgram(x);
  const xSrc = exprSource(x);
  // f16 12.3 item 4: an expected result on a program with no result expression fails declare no-result.
  if (xProg.result === null && options.expected !== undefined) {
    throw declareError("no-result", "the program has no result expression");
  }
  // f16 12.3 item 5: every entryExpected name must be an entry point of the program, in checked and unchecked compiles.
  if (entryExp.size > 0) {
    const names = new Set(xProg.consts.filter(isEntryConst).map((c) => (c.pattern as A.NamePat).name!));
    for (const name of entryExp.keys()) {
      if (!names.has(name)) throw declareError("bad-name", `${name} is not an entry point of the program`);
    }
  }
  const internals = envCompileParts(env);
  const cls = envClassifierFn(env);
  let s: StaticResult;
  let dynamicSpans: Set<SpanKey> | null = null;
  let hostSpans: Set<SpanKey> | null = null;
  let valueSpans: Set<SpanKey> | null = null;
  let result: CheckResult | null = null;
  let entryResultTypes: ReadonlyMap<string, InnerType> | null = null;
  if (checked) {
    // 05 20.8: staticRules and check both run under the environment's check deadline and the caller's signal.
    const out = withCheckBudget(envCheckDeadlineMsFn(env), options.signal, () => {
      try {
        const sr = staticRules(xProg, internals.staticEnv, xSrc);
        const cr = check(xProg, sr.resolution, internals.checkEnv, exp, sr.diagnostics, xSrc, entryExp.size > 0 ? entryExp : undefined);
        return { s: sr, c: cr };
      } catch (e) {
        if (e instanceof CheckStop) return { s: null, c: { diagnostics: [checkStopDiagnostic(e)] } };
        throw e;
      }
    });
    if (out.s === null || out.c.diagnostics.length > 0) return { ok: false, diagnostics: out.c.diagnostics, source: xSrc };
    s = out.s;
    dynamicSpans = out.c.dynamicSpans;
    hostSpans = out.c.hostSpans;
    valueSpans = out.c.valueSpans;
    entryResultTypes = out.c.entryTypes;
    const entries = buildEntries(xProg, s.resolution, cls, out.c.entryTypes).map((m) => m.entry);
    const type = typeOf(out.c.type, cls);
    result = lazySites ? lazyCheckResult(type, out.c.sites, xSrc, entries) : { type, sites: sitesOf(out.c.sites, xSrc), entries };
  } else {
    // 03 3.6.1 item 7: a program compiled without a check is held to the defaults of the three counts.
    s = staticRules(xProg, internals.defaultStaticEnv, xSrc);
    if (s.diagnostics.length > 0) return { ok: false, diagnostics: s.diagnostics, source: xSrc };
  }
  const entryMetas = buildEntries(xProg, s.resolution, cls, entryResultTypes);
  const c = compileProgram(xProg, s.resolution, internals.compileEnv);
  const prog = newProgram(env, xSrc, c.run, s.resolution.slotCount, c.missing, result, xProg.span, dynamicSpans, hostSpans, valueSpans, c.varCount, entryMetas, c.entries);
  return { ok: true, program: prog };
}

let newProgram: (
  env: Env,
  source: Source,
  code: ((r: Run) => unknown) | null,
  slotCount: number,
  missing: Set<string>,
  checkResult: CheckResult | null,
  whole: InnerSpan,
  dynamicSpans: Set<SpanKey> | null,
  hostSpans: Set<SpanKey> | null,
  valueSpans: Set<SpanKey> | null,
  varCount: number,
  entryMetas: EntryMeta[],
  compiledEntries: Map<string, CompiledEntry>,
) => Program;
let programSourceFn: (p: Program) => Source;
let programMissingFn: (p: Program) => ReadonlySet<string>;
let executeProgram: (p: Program, vars?: Vars, options?: { signal?: AbortSignal }) => Outcome;
let executeProgramEntry: (p: Program, name: string, args: readonly unknown[], vars?: Vars, options?: { signal?: AbortSignal }) => CallOutcome;
let executeProgramEntryRecord: (p: Program, name: string, input: unknown, vars?: Vars, options?: { signal?: AbortSignal }) => CallOutcome;

/**
 * A compiled program, immutable and safe to run many times with different
 * variable values (03 3.2.2). Built by `env.compile`.
 */
export class Program<V = any> {
  readonly #env: Env;
  readonly #source: Source;
  readonly #code: ((r: Run) => unknown) | null;
  readonly #slotCount: number;
  readonly #missing: ReadonlySet<string>;
  readonly #whole: InnerSpan;
  readonly #dynamicSpans: Set<SpanKey> | null;
  readonly #hostSpans: Set<SpanKey> | null;
  readonly #valueSpans: Set<SpanKey> | null;
  readonly #varCount: number;
  readonly #entryList: readonly Entry[];
  readonly #entryMeta: Map<string, EntryMeta>;
  readonly #compiledEntries: Map<string, CompiledEntry>;

  /** The result of the check, or null when the program was compiled with `check: false`. */
  readonly checkResult: CheckResult | null;

  /** Whether this program has a result expression (false when omitted beside `export const`, f16 12.2). */
  get hasResult(): boolean {
    return this.#code !== null;
  }

  /** The program's `export const` entry points, in text order (f16 12.6). */
  entries(): readonly Entry[] {
    return this.#entryList.map((e) => ({ ...e, params: e.params.map((p) => ({ ...p })) }));
  }

  private constructor(
    env: Env,
    source: Source,
    code: ((r: Run) => unknown) | null,
    slotCount: number,
    missing: Set<string>,
    checkResult: CheckResult | null,
    whole: InnerSpan,
    dynamicSpans: Set<SpanKey> | null = null,
    hostSpans: Set<SpanKey> | null = null,
    valueSpans: Set<SpanKey> | null = null,
    varCount = 0,
    entryMetas: EntryMeta[] = [],
    compiledEntries: Map<string, CompiledEntry> = new Map(),
  ) {
    this.#varCount = varCount;
    this.#dynamicSpans = dynamicSpans;
    this.#hostSpans = hostSpans ?? (dynamicSpans === null ? null : new Set());
    this.#valueSpans = valueSpans ?? (dynamicSpans === null ? null : new Set());
    this.#env = env;
    this.#source = source;
    this.#code = code;
    this.#slotCount = slotCount;
    this.#missing = missing;
    this.checkResult = checkResult;
    this.#whole = whole;
    this.#entryList = entryMetas.map((m) => m.entry);
    this.#entryMeta = new Map(entryMetas.map((m) => [m.entry.name, m]));
    this.#compiledEntries = compiledEntries;
  }

  static {
    newProgram = (env, source, code, slotCount, missing, checkResult, whole, dynamicSpans, hostSpans, valueSpans, varCount, entryMetas, compiledEntries) =>
      new Program(env, source, code, slotCount, missing, checkResult, whole, dynamicSpans, hostSpans, valueSpans, varCount, entryMetas, compiledEntries);
    programSourceFn = (p) => p.#source;
    programMissingFn = (p) => p.#missing;
    executeProgram = (p, vars, options) => p.#execute(vars, options);
    executeProgramEntry = (p, name, args, vars, options) => p.#executeEntry(name, args, vars, options);
    executeProgramEntryRecord = (p, name, input, vars, options) => p.#executeEntryRecord(name, input, vars, options);
  }

  #newRun(vars: Vars | undefined, signal: AbortSignal | undefined): Run {
    const e = envOfFn(this.#env);
    return new Run(
      { steps: e.limits.steps, allocation: e.limits.allocation, depth: e.limits.depth ?? DEFAULT_LIMITS.depth, deadlineMs: envDeadlineMs(this.#env) },
      this.#slotCount,
      envClassifierFn(this.#env),
      vars as VarSource,
      this.#varCount,
      signal,
    );
  }

  #failureOf(x: unknown): RunFailure {
    if (x instanceof RunFailure) return x;
    if (x instanceof RangeError && /call stack/.test(x.message)) return new RunFailure("internal-error", undefined, "default");
    return new RunFailure("internal-error", undefined, "default", {}, { cause: x });
  }

  #execute(vars?: Vars, options: { signal?: AbortSignal } = {}): Outcome {
    if (this.#code === null) {
      return { ok: false, diagnostic: { phase: "declare", code: "no-result", message: "the program has no result expression" }, usage: { steps: 0, allocated: 0 } };
    }
    let run: Run | undefined;
    try {
      run = this.#newRun(vars, options.signal);
      const value = this.#code(run);
      return { ok: true, value, usage: { steps: run.steps, allocated: run.units } };
    } catch (x) {
      const usage = { steps: run?.steps ?? 0, allocated: run?.units ?? 0 };
      return { ok: false, diagnostic: this.#diagnostic(this.#failureOf(x)), usage };
    }
  }

  /** Run once. Throws RisorError of phase `run` (or `declare` `no-result`), with the usage. */
  run(vars?: RunVars<V>, options?: { signal?: AbortSignal }): unknown {
    if (this.#code === null) {
      throw new RisorError([{ phase: "declare", code: "no-result", message: "the program has no result expression" }], { steps: 0, allocated: 0 });
    }
    let run: Run | undefined;
    try {
      run = this.#newRun(vars as Vars | undefined, options === undefined ? undefined : options.signal);
      return this.#code(run);
    } catch (x) {
      const usage = { steps: run?.steps ?? 0, allocated: run?.units ?? 0 };
      throw failure([this.#diagnostic(this.#failureOf(x))], this.#source, usage);
    }
  }

  /** Run once and report the usage. Throws RisorError of phase `run` (or `declare` `no-result`), whose `usage` is the usage of the failed run. */
  measure(vars?: RunVars<V>, options: { signal?: AbortSignal } = {}): { value: unknown; usage: Usage } {
    const o = this.#execute(vars as Vars | undefined, options);
    if (!o.ok) throw failure([o.diagnostic], this.#source, o.usage);
    return { value: o.value, usage: o.usage };
  }

  #executeEntry(name: string, args: readonly unknown[], vars?: Vars, options: { signal?: AbortSignal } = {}): CallOutcome {
    if (!Array.isArray(args)) {
      throw new TypeError("args must be an array");
    }
    const zero: Usage = { steps: 0, allocated: 0 };
    const meta = this.#entryMeta.get(name);
    const compiled = this.#compiledEntries.get(name);
    if (meta === undefined || compiled === undefined) {
      return { ok: false, diagnostics: [{ phase: "declare", code: "bad-name", message: `${name} is not an entry point` }], usage: zero };
    }
    if (args.length < compiled.minArgs || args.length > compiled.maxArgs) {
      return {
        ok: false,
        diagnostics: [{ phase: "declare", code: "arity", message: `${name} expects ${compiled.minArgs === compiled.maxArgs ? compiled.minArgs : `${compiled.minArgs} to ${compiled.maxArgs}`} arguments, found ${args.length}` }],
        usage: zero,
      };
    }
    let run: Run | undefined;
    const cls = envClassifierFn(this.#env);
    try {
      // f16 12.5 step 3: conform each argument in order, collecting at most 100 diagnostics across all arguments.
      const diags: InnerDiagnostic[] = [];
      let stopped = false;
      for (let i = 0; i < args.length && diags.length < 100 && !stopped; i++) {
        const param = meta.params[i];
        const target = param.optional ? withNull(param.innerType) : param.innerType;
        const fs = conformAllWalk(args[i], target, cls, 100 - diags.length);
        for (const f of fs) {
          const d = conformDiagnostic(f, cls);
          if (f.template === "depth" || f.template === "steps") {
            diags.push({ phase: "run", code: d.code, class: "limit", message: d.message, trace: [] });
            stopped = true;
            break;
          }
          diags.push({ phase: "run", code: "not-conforming", class: "value", path: [i, ...f.path], message: d.message, trace: [] });
        }
      }
      if (diags.length > 0) return { ok: false, diagnostics: diags, usage: zero };
      run = this.#newRun(vars, options.signal);
      const value = compiled.call(run, args as unknown[]);
      return { ok: true, value, usage: { steps: run.steps, allocated: run.units } };
    } catch (x) {
      const usage = { steps: run?.steps ?? 0, allocated: run?.units ?? 0 };
      return { ok: false, diagnostics: [this.#diagnostic(this.#failureOf(x))], usage };
    }
  }

  #executeEntryRecord(name: string, input: unknown, vars?: Vars, options: { signal?: AbortSignal } = {}): CallOutcome {
    const zero: Usage = { steps: 0, allocated: 0 };
    const meta = this.#entryMeta.get(name);
    const compiled = this.#compiledEntries.get(name);
    if (meta === undefined || compiled === undefined) {
      return { ok: false, diagnostics: [{ phase: "declare", code: "bad-name", message: `${name} is not an entry point` }], usage: zero };
    }
    if (meta.inputMode === "none" || meta.innerInputType === null) {
      return { ok: false, diagnostics: [{ phase: "declare", code: "no-input-record", message: `${name} has no input record` }], usage: zero };
    }
    let run: Run | undefined;
    const cls = envClassifierFn(this.#env);
    try {
      // f16 12.5 step 3: conform input against inputType with maximum 100.
      const fs = conformAllWalk(input, meta.innerInputType, cls, 100);
      if (fs.length > 0) {
        const diags: InnerDiagnostic[] = fs.map((f) => {
          const d = conformDiagnostic(f, cls);
          if (f.template === "depth" || f.template === "steps") {
            return { phase: "run", code: d.code, class: "limit", message: d.message, trace: [] };
          }
          return { phase: "run", code: "not-conforming", class: "value", path: f.path, message: d.message, trace: [] };
        });
        return { ok: false, diagnostics: diags, usage: zero };
      }
      // f16 12.5 step 4: extract arguments.
      const args: unknown[] =
        meta.inputMode === "single"
          ? [input]
          : meta.params.map((p) => {
              const v = mapGet(input as object, p.name!);
              return v === ABSENT ? ABSENT : v;
            });
      run = this.#newRun(vars, options.signal);
      const value = compiled.call(run, args);
      return { ok: true, value, usage: { steps: run.steps, allocated: run.units } };
    } catch (x) {
      const usage = { steps: run?.steps ?? 0, allocated: run?.units ?? 0 };
      return { ok: false, diagnostics: [this.#diagnostic(this.#failureOf(x))], usage };
    }
  }

  /** Call an entry point positionally (package F16 slice D2, f16 12.5). Throws TypeError if args is not an array, or RisorError on call failure. */
  call(name: string, args: readonly unknown[] = [], vars?: RunVars<V>, options: { signal?: AbortSignal } = {}): unknown {
    const o = this.#executeEntry(name, args, vars as Vars | undefined, options);
    if (!o.ok) throw failure(o.diagnostics, this.#source, o.usage);
    return o.value;
  }

  /** Call an entry point positionally and report its usage (f16 12.5). Throws TypeError if args is not an array, or RisorError on call failure. */
  callMeasure(name: string, args: readonly unknown[] = [], vars?: RunVars<V>, options: { signal?: AbortSignal } = {}): { value: unknown; usage: Usage } {
    const o = this.#executeEntry(name, args, vars as Vars | undefined, options);
    if (!o.ok) throw failure(o.diagnostics, this.#source, o.usage);
    return { value: o.value, usage: o.usage };
  }

  /** Call an entry point with one input record (package F16 slice D2, f16 12.5). Throws RisorError on failure. */
  callRecord(name: string, input: unknown, vars?: RunVars<V>, options: { signal?: AbortSignal } = {}): unknown {
    const o = this.#executeEntryRecord(name, input, vars as Vars | undefined, options);
    if (!o.ok) throw failure(o.diagnostics, this.#source, o.usage);
    return o.value;
  }

  /** Call an entry point with one input record and report its usage (f16 12.5). Throws RisorError on failure. */
  callRecordMeasure(name: string, input: unknown, vars?: RunVars<V>, options: { signal?: AbortSignal } = {}): { value: unknown; usage: Usage } {
    const o = this.#executeEntryRecord(name, input, vars as Vars | undefined, options);
    if (!o.ok) throw failure(o.diagnostics, this.#source, o.usage);
    return { value: o.value, usage: o.usage };
  }

  #diagnostic(f: RunFailure): InnerDiagnostic {
    const d: InnerDiagnostic = { phase: "run", code: f.code, message: messageOf(f, envClassifierFn(this.#env)) };
    // A limit diagnostic has a span whose value is not specified (03 3.7.1).
    if (f.span !== undefined) d.span = f.span;
    else if (LIMIT_CODES.has(f.code)) d.span = this.#whole;
    let cls = uncheckedClass(f);
    // The class in a checked program (03 3.7.6, 05 18.5).
    if (this.#dynamicSpans !== null) {
      if (f.code === "null-operand" || f.code === "wrong-kind" || f.code === "missing-field") {
        cls = f.span !== undefined && this.#dynamicSpans.has(spanKey(f.span)) ? "dynamic" : "environment";
      } else if (f.code === "no-match") cls = "environment";
      // f04 5.1 item 4: `value` at the `value` site of its `as`, else `environment`.
      else if (f.code === "not-conforming") cls = f.span !== undefined && this.#valueSpans!.has(spanKey(f.span)) ? "value" : "environment";
      // The mark `!` is a promise: an error is `host` only at a `host` site on the failing call (05 18.3, 18.5).
      else if (f.code === "function-error") cls = f.span !== undefined && this.#hostSpans!.has(spanKey(f.span)) ? "host" : "environment";
    }
    if (cls !== undefined) d.class = cls;
    if (f.code === "failed") d.data = f.data;
    // Package F19: a host error that is a Risor diagnostic carries its data (f19 5.1).
    else if (f.code === "function-error" && isRisorDiagnostic(f.cause)) d.data = f.data;
    if (f.path !== undefined) d.path = [...f.path];
    d.trace = [...f.trace];
    if (f.cause !== undefined) (d as InnerDiagnostic & { cause?: unknown }).cause = f.cause;
    return d;
  }
}

/** Internal: program accessors for sibling modules. Not exported from `src/index.ts`. */
export { programSourceFn as programSource, programMissingFn as programMissing };

/** Internal: run once. Never throws for a failure of the program. */
export function execute(p: Program, vars?: Vars, options: { signal?: AbortSignal } = {}): Outcome {
  return executeProgram(p, vars, options);
}

/** Internal: positional Call stage. Never throws for a failure of the call. */
export function executeEntry(p: Program, name: string, args: readonly unknown[] = [], vars?: Vars, options: { signal?: AbortSignal } = {}): CallOutcome {
  return executeProgramEntry(p, name, args, vars, options);
}

/** Internal: Call stage by record. Never throws for a failure of the call. */
export function executeEntryRecord(p: Program, name: string, input: unknown, vars?: Vars, options: { signal?: AbortSignal } = {}): CallOutcome {
  return executeProgramEntryRecord(p, name, input, vars, options);
}

export { ABSENT_VAR };

/** Internal: print a signature (f01 5.2). A type variable sorts after the opaque names. */
export function printSignature(sig: SigNode, opaqueNames: ReadonlySet<string>, named?: ReadonlyMap<string, InnerType>): string {
  const ty = (n: TypeNode) => printType(fromNode(n, { opaque: opaqueNames, named, variable: (v) => opaqueType("￿" + v) }));
  const params = sig.params.map((p) => {
    const t = p.type.t === "fn"
      ? `(${p.type.params.map((q) => `${q.name}: ${ty(q.type)}`).join(", ")}) => ${p.type.result === "unknown" ? "unknown" : ty(p.type.result)}`
      : ty(p.type);
    return `${p.rest ? "..." : ""}${p.name}${p.optional ? "?" : ""}: ${t}`;
  });
  let out = `(${params.join(", ")}) => ${ty(sig.result)}`;
  if (sig.canFail) out += " !";
  if (sig.bounds.length > 0) {
    out += " where " + [...sig.bounds].sort((a, b) => compareText(a.name, b.name)).map((b) => `${b.name}: ${b.bound}`).join(", ");
  }
  return out;
}

/** Internal: print a signature cut to `limit` code points, stopping type printing at the cut (f12 3.12 item 1, R440). */
export function printSignatureCut(sig: SigNode, opaqueNames: ReadonlySet<string>, named: ReadonlyMap<string, InnerType> | undefined, limit: number): string {
  const ctx = { opaque: opaqueNames, named, variable: (v: string) => opaqueType("\uffff" + v) };
  return cutWith(limit, (w) => {
    w.w("(");
    for (let i = 0; i < sig.params.length; i++) {
      const p = sig.params[i];
      if (i > 0) w.w(", ");
      if (p.rest) w.w("...");
      w.w(p.name);
      if (p.optional) w.w("?");
      w.w(": ");
      if (p.type.t === "fn") {
        w.w("(");
        for (let j = 0; j < p.type.params.length; j++) {
          const q = p.type.params[j];
          if (j > 0) w.w(", ");
          w.w(q.name);
          w.w(": ");
          w.type(fromNode(q.type, ctx));
        }
        w.w(") => ");
        if (p.type.result === "unknown") w.w("unknown");
        else w.type(fromNode(p.type.result, ctx));
      } else {
        w.type(fromNode(p.type, ctx));
      }
    }
    w.w(") => ");
    w.type(fromNode(sig.result, ctx));
    if (sig.canFail) w.w(" !");
    if (sig.bounds.length > 0) {
      w.w(" where ");
      const bs = [...sig.bounds].sort((a, b) => compareText(a.name, b.name));
      for (let i = 0; i < bs.length; i++) {
        if (i > 0) w.w(", ");
        w.w(`${bs[i].name}: ${bs[i].bound}`);
      }
    }
  });
}

// ---- Conformance (package F4, f04 7; F8, f08 6.1) --------------------------------------

export function conformDiagnostic(f: { template: string; params: Record<string, unknown>; path: (string | number)[] }, cls: Classifier): Diagnostic {
  // f17 12.7 item 3: past the default depth limit, as the JSON text of 03 3.2 fails. No path and no span.
  if (f.template === "depth") return { phase: "run", code: "depth-exceeded", class: "limit", message: messageOf(new RunFailure("depth-exceeded", undefined, "default", { limit: 200 }), cls), trace: [] };
  // f04 7.3: past the step limit, steps-exceeded with no path and no span.
  if (f.template === "steps") return { phase: "run", code: "steps-exceeded", class: "limit", message: messageOf(new RunFailure("steps-exceeded", undefined, "default", f.params as never), cls), trace: [] };
  const failure = new RunFailure("not-conforming", undefined, f.template, f.params as never);
  return { phase: "run", code: "not-conforming", class: "value", path: f.path, message: messageOf(failure, cls), trace: [] };
}

/** Options of `conform` and `conformAll` (f04 7.2). */
export interface ConformOptions {
  /**
   * The step limit (f04 7.3): a whole number, or null for none. Absent, the
   * default step limit, 1,000,000, whatever the limits of the environment the
   * type was read in. A number below 0 is read as 0.
   */
  steps?: number | null;
}

/** The step limit of the options (f04 7.3). */
function conformSteps(options: ConformOptions | undefined): number | null {
  const n = options?.steps;
  if (n === null) return null;
  if (n === undefined) return CONFORM_STEPS;
  return n >= 0 ? Math.floor(n) : 0;
}

/**
 * The conformance function (package F4, f04 7): null when the value conforms
 * to the type, else the diagnostic, with no span. Not a run, but it charges
 * the steps a run's walk charges, against the default step limit or
 * `options.steps`: past it, `steps-exceeded` with no path (f04 7.3). Host data
 * that holds one list at many places is charged at each. An opaque value is
 * told by the tests of the environment the type was read in
 * (`env.parseType`). On an invalid type, its `bad-type` diagnostic (phase
 * `declare`).
 */
export function conform(value: unknown, t: Type, options?: ConformOptions): Diagnostic | null {
  const bad = t.err();
  if (bad !== undefined) return bad.diagnostics[0];
  const cls = typeClassifier(t);
  const f = conformWalk(value, innerType(t), freeCtx(cls, conformSteps(options)));
  return f === null ? null : conformDiagnostic(f as never, cls);
}

/**
 * The conformance function that reports every failure, up to `max` (package
 * F8, f08 6.1). A maximum below 1 is read as 1. It counts steps as `conform`
 * does (f08 6.4): a limit ends the list with its diagnostic. On an invalid
 * type, its `bad-type` diagnostic (phase `declare`).
 */
export function conformAll(value: unknown, t: Type, max: number, options?: ConformOptions): Diagnostic[] {
  const bad = t.err();
  if (bad !== undefined) return [bad.diagnostics[0]];
  const cls = typeClassifier(t);
  // F8 6.1: a maximum below 1 (or not a number) is read as 1.
  const n = max >= 1 ? Math.floor(max) : 1;
  return conformAllWalk(value, innerType(t), cls, n, conformSteps(options)).map((f) => conformDiagnostic(f as never, cls));
}

// ---- Loading a config file (package F10, f10 5) ----------------------------------------

/**
 * Internal: a load (package F10, f10 5.2): declare T, parse, check and compile
 * with T as the expected result, run, test the value against T by the
 * conformance function that reports every failure, and decode it into plain
 * data. A schema is mapped with `closed` and no other option (f10 5.6). Never
 * throws for a failure of a step: the outcome gives the step and its
 * diagnostics.
 */
export function tryLoad<T = unknown>(env: Env, text: string, options: LoadOptions): LoadOutcome<T> {
  const expected = options.expected;
  const exp: Expected = typeof expected === "string" || "type" in expected ? expected : { schema: expected.schema, options: ["closed"] };
  // Step 0: declare.
  let type: InnerType;
  let sourceLimit: number;
  try {
    if (expected === "condition") throw declareError("bad-type", "the expected result of a load is a type");
    type = envExpectedTypeFn(env, exp);
    sourceLimit = sourceLimitOf(options);
  } catch (e) {
    if (e instanceof RisorError) return { ok: false, step: STEP_DECLARE, diagnostics: e.diagnostics.map((d) => ({ phase: d.phase, code: d.code, message: d.message })) };
    throw e;
  }
  // Steps 1 and 2: parse, then check and compile. A load never compiles without the check.
  let compiled: CompileResult;
  try {
    compiled = tryCompile(env, text, { expected: exp, signal: options.signal }, sourceLimit);
  } catch (e) {
    if (e instanceof RisorError) return { ok: false, step: STEP_DECLARE, diagnostics: e.diagnostics.map((d) => ({ phase: d.phase, code: d.code, message: d.message })) };
    throw e;
  }
  if (!compiled.ok) return { ok: false, step: compiled.diagnostics[0].phase === "parse" ? STEP_PARSE : STEP_CHECK, diagnostics: compiled.diagnostics, source: compiled.source };
  // Step 3: run.
  const o = execute(compiled.program, options.vars, { signal: options.signal });
  if (!o.ok) return { ok: false, step: STEP_RUN, diagnostics: [o.diagnostic], usage: o.usage, source: programSourceFn(compiled.program) };
  // Step 4: conform, every failure up to the maximum.
  const cls = envClassifierFn(env);
  const max = options.max ?? 1;
  const fs = conformAllWalk(o.value, type, cls, max >= 1 ? Math.floor(max) : 1);
  if (fs.length > 0) {
    const diagnostics = fs.map((f): InnerDiagnostic => {
      const d = conformDiagnostic(f, cls);
      return d.path === undefined ? { phase: d.phase, code: d.code, class: d.class, message: d.message } : { phase: d.phase, code: d.code, class: d.class, path: d.path, message: d.message };
    });
    return { ok: false, step: STEP_CONFORM, diagnostics, usage: o.usage };
  }
  // Step 5: the decode into plain data.
  if (options.decode === false) return { ok: true, value: o.value as T, usage: o.usage };
  const d = tryDecode(o.value, cls);
  if (!d.ok) return { ok: false, step: STEP_DECODE, diagnostics: [d.diagnostic], usage: o.usage };
  return { ok: true, value: d.value as T, usage: o.usage };
}

/** Load a config file into a value (package F10, f10 5.2). Throws LoadError with the step that failed. */
export function loadValue<T = unknown>(env: Env, text: string, options: LoadOptions): T {
  const r = tryLoad<T>(env, text, options);
  if (!r.ok) throw new LoadError(r.step, r.diagnostics.map((d) => publicDiagnostic(d, r.source)), r.usage);
  return r.value;
}

// ---- Package F2: parsed programs, templates and analysis -------------------------------

let newExprFn: (source: Source, program: A.Program) => Expr;
let exprSource: (x: Expr) => Source;
let exprProgram: (x: Expr) => A.Program;

/** A parsed program (03 3.2): needs no environment, and may be checked, compiled and run in any. */
export class Expr {
  readonly #source: Source;
  readonly #program: A.Program;

  private constructor(source: Source, program: A.Program) {
    this.#source = source;
    this.#program = program;
  }

  static {
    newExprFn = (source, program) => new Expr(source, program);
    exprSource = (x) => x.#source;
    exprProgram = (x) => x.#program;
  }

  /**
   * The program's own text: the source between the start and end of its span,
   * without surrounding white space or comments. For a part of a larger text,
   * such as `Template.part(i)` or `CallSite.args[i]`, it is that part alone.
   */
  get text(): string {
    const p = this.#program;
    if (p.result === null) {
      return this.#source.slice(p.span.start, p.span.end);
    }
    const r = p.result.outer ?? p.result.span;
    let start = r.start;
    if (p.consts.length > 0 && p.consts[0].span.start < start) {
      start = p.consts[0].span.start;
    }
    if (p.types.length > 0 && p.types[0].span.start < start) {
      start = p.types[0].span.start;
    }
    return this.#source.slice(start, r.end);
  }

  /** The analysis of this program (f02 3). */
  analyze(): Analysis {
    return newAnalysis(analyze(this.#program, null), this.#source);
  }
}

/** Internal: build an `Expr` or inspect its parsed AST. */
export { newExprFn as newExpr, exprProgram };

/** Parse a program. Throws RisorError of phase `parse`, or `bad-limit` for a source limit out of range. */
export function parse(text: string, options?: SourceOptions): Expr {
  const p = parseSource(text, sourceLimitOf(options));
  if (!p.ok) throw failure(p.diagnostics, p.source);
  return newExprFn(p.source, p.program);
}

/** A segment of a template (f02 2.4): a run of text, or a part. */
export type Segment = { kind: "text"; value: string; span: Span } | { kind: "part"; span: Span };

let newTemplateFn: (data: ParsedTemplateData) => Template;

/** A parsed template (f02 2). */
export class Template {
  readonly #source: Source;
  readonly #data: ParsedTemplateData;

  private constructor(data: ParsedTemplateData) {
    this.#data = data;
    this.#source = data.source;
  }

  static {
    newTemplateFn = (data) => new Template(data);
  }

  /** Exactly one part, with no text before or after it. */
  get isSingle(): boolean {
    return this.#data.single;
  }
  /** The segments: text runs and parts, in order (f02 2.4). */
  get segments(): Segment[] {
    return this.#data.segments.map((s) => (s.kind === "text" ? { kind: "text", value: s.value, span: spanOf(this.#source, s.span) } : { kind: "part", span: spanOf(this.#source, s.span) }));
  }
  /** The program of the template in a mode (f02 2.5). */
  program(mode: TemplateMode): Expr {
    return newExprFn(this.#source, templateProgram(this.#data, mode));
  }
  /** The expression of part `index` alone as a program, with spans in the whole text. Parts are counted from 0, without the text runs. Undefined when there is no such part. */
  part(index: number): Expr | undefined {
    const s = this.#data.segments.filter((x) => x.kind === "part")[index] as { expr: A.Expr } | undefined;
    if (s === undefined) return undefined;
    const sp = s.expr.outer ?? s.expr.span;
    return newExprFn(this.#source, { kind: "Program", consts: [], types: [], result: s.expr, span: { start: sp.start, end: sp.end } });
  }
  /** The analysis of the template in a mode (f02 3.1 item 6). */
  analyze(mode: TemplateMode): Analysis {
    return newAnalysis(analyze(templateProgram(this.#data, mode), this.#data.segments), this.#source);
  }
}

/** Internal: build a `Template` from parsed template data. */
export { newTemplateFn as newTemplate };

/** Template parse (f02 2.1). Throws RisorError of phase `parse`, or `bad-limit` for a source limit out of range. */
export function parseTemplate(text: string, options?: SourceOptions): Template {
  const r = parseTemplateText(text, sourceLimitOf(options));
  if (!r.ok) throw failure(r.diagnostics, r.source);
  return newTemplateFn(r.template);
}

/** A call the analysis reports (f02 3.6; 05 E.2 item 7). */
export interface CallSite {
  /** The function name as called: `lookup`, or `geo.distance` in a namespace. */
  name: string;
  /** The namespace prefix for `n.m(...)`, or `null` for a call by name. */
  namespace: string | null;
  /** The source span of the call expression. */
  span: Span;
  /** Each argument as a program of its own, or undefined for a lambda. */
  args: (Expr | undefined)[];
  /** The span of each argument, in order. A lambda argument's span is the lambda's. */
  argSpans: Span[];
  /** Whether the call is inside a lambda. */
  inLambda: boolean;
}

/** A name the program reads, and the path it reads through it (f02 3.4). A path step is a key, or a star of package F7 (f07 9.3). */
export interface Ref {
  /** The free identifier read. */
  name: string;
  /** The static property keys and projection stars (`{ star: true }`) read after `name`. */
  path: (string | { star: true })[];
  /** The source span from the read to the end of the last static step. */
  span: Span;
}

let newAnalysis: (r: Report, source: Source) => Analysis;

/** The report of an analysis (f02 3.3). */
export class Analysis {
  /** The free names read, each once, in code point order. */
  readonly names: string[];
  /** One reference for each read of a free name, in source order. */
  readonly refs: Ref[];
  /**
   * Every call of a host function that is not a method of an opaque type (f02
   * 3.6 item 6). A method call on a free name, `w.text()`, shows as a call of
   * the namespace `w`, which a host drops when `w` is a variable; on any other
   * receiver it is not reported (item 8). A program that may read an opaque
   * value may give another result with the same report and variables.
   */
  readonly calls: CallSite[];
  /** The program's constant value when it is a literal (`{ value }`), or `false`. */
  readonly literal: { value: unknown } | false;
  /** The template's segments when analyzing a template, or `null` for a program. */
  readonly segments: ({ text: string; span: Span } | { part: Span; span: Span })[] | null;

  private constructor(r: Report, source: Source) {
    const sp = (s: InnerSpan) => spanOf(source, s);
    this.names = r.names;
    this.refs = r.refs.map((x) => ({ name: x.name, path: x.path.map((p) => ("star" in p ? { star: true as const } : p.key)), span: sp(x.span) }));
    this.calls = r.calls.map((c) => ({
      name: c.name,
      namespace: c.namespace,
      span: sp(c.span),
      args: c.args.map((a) => {
        if (a.kind === "Lambda") return undefined;
        const asp = a.outer ?? a.span;
        return newExprFn(source, { kind: "Program", consts: [], types: [], result: a, span: { start: asp.start, end: asp.end } });
      }),
      argSpans: c.args.map((a) => sp(a.span)),
      inLambda: c.lambda,
    }));
    this.literal = r.literal === null ? false : r.literal;
    this.segments = r.segments === null ? null : r.segments.map((g) => (g.kind === "text" ? { text: g.value, span: sp(g.span) } : { part: sp(g.expr.span), span: sp(g.span) }));
  }

  static {
    newAnalysis = (r, source) => new Analysis(r, source);
  }

  /**
   * The calls whose name is one of `names`, in source order: a function by its
   * name, `upper`, or in a namespace, `geo.distance`. With no names, none.
   */
  callsOf(...names: string[]): CallSite[] {
    return this.calls.filter((c) => names.includes(c.name));
  }

  /** The JSON form of the report (f02 3.3, 4.3, 4.8): spans as [line, column, line, column], fields in order. */
  json(): string {
    const sp = (s: Span) => JSON.stringify(lineSpanOf(s));
    const lit = this.literal === false ? "false" : `{"value":${jsonText(this.literal.value)}}`;
    const parts = [
      `"names":[${this.names.map(jsonString).join(",")}]`,
      `"refs":[${this.refs.map((x) => `{"name":${jsonString(x.name)},"path":[${x.path.map((p) => (typeof p === "string" ? jsonString(p) : '{"star":true}')).join(",")}],"span":${sp(x.span)}}`).join(",")}]`,
      `"calls":[${this.calls
        .map((c) => `{"name":${jsonString(c.name)},"namespace":${c.namespace === null ? "null" : jsonString(c.namespace)},"span":${sp(c.span)},"args":[${c.argSpans.map(sp).join(",")}],"lambda":${c.inLambda}}`)
        .join(",")}]`,
      `"literal":${lit}`,
      `"segments":${this.segments === null ? "null" : `[${this.segments.map((g) => ("text" in g ? `{"text":${jsonString(g.text)},"span":${sp(g.span)}}` : `{"part":${sp(g.part)},"span":${sp(g.span)}}`)).join(",")}]`}`,
    ];
    return `{${parts.join(",")}}`;
  }
}

// ---- Package F12: the formatter (f12 2) ------------------------------------------------

/** The canonical text of a program (f12 2.1). Throws RisorError of phase `parse`, or `bad-limit` for a source limit out of range. */
export function format(text: string, options?: SourceOptions): string {
  const r = formatProgramResult(text, sourceLimitOf(options));
  if (!r.ok) throw failure(r.diagnostics, sourceOfFailure(r.diagnostics, text, false));
  return r.text;
}

/** The canonical text of a template (f12 2.14). Throws RisorError of phase `parse`, or `bad-limit` for a source limit out of range. */
export function formatTemplate(text: string, options?: SourceOptions): string {
  const r = formatTemplateResult(text, sourceLimitOf(options));
  if (!r.ok) throw failure(r.diagnostics, sourceOfFailure(r.diagnostics, text, true));
  return r.text;
}

/** The source a formatter's diagnostics point into; none is decoded for a diagnostic with no span, as `source-too-large` is. */
function sourceOfFailure(ds: InnerDiagnostic[], text: string, keepBom: boolean): Source | null {
  return ds.every((d) => d.span === undefined) ? null : new Source(text, { keepBom });
}

// ---- Package F8: the renderings of diagnostics (f08 5) ---------------------------------

/** The one-line form (f08 5.2): one line for each diagnostic. */
export function renderLine(ds: readonly Diagnostic[]): string {
  return renderLineOf(ds.map((d) => renderForm(d)));
}

/** The detail form (f08 5.3): each line with an excerpt of the source and the calls in progress. */
export function renderDetail(ds: readonly Diagnostic[], source: string | null): string {
  return renderDetailOf(ds.map((d) => renderForm(d)), source);
}

/** The JSON form (f08 5.5): one JSON object a line, keys in code point order. */
export function renderJSON(ds: readonly Diagnostic[]): string {
  return renderJSONOf(ds.map((d) => renderForm(d)));
}
