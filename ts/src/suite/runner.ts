// The case runner (03 3.10.5 to 3.10.8).
//
// The runner builds each case's environment through the host API, with its
// stubs as host functions, and runs every step this implementation has: the
// declare stage, the parser, the static rules (no type checker yet) and the
// evaluator. A case that needs a library entry this build does not implement
// gets `skip`, with the entries named.

import { readFileSync, readdirSync, statSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import {
  buildEnv as buildHostEnv,
  childEnv,
  conform,
  conformAll,
  conformDiagnostic,
  envClassifier,
  envDeclaredType,
  envExpectedType,
  envOf,
  envTypeOfText,
  execute,
  executeEntry,
  executeEntryRecord,
  HostError,
  jsonText,
  newExpr,
  newTemplate,
  printSignature,
  programMissing,
  programSource,
  RisorError,
  tryCompile,
  lineSitesOf,
} from "../host/api.ts";
import type { Analysis, Entry, Expr } from "../host/api.ts";
import type { Env, Expected as Expectation, HostFunction, OpaqueType } from "../host/api.ts";
import type { NamedType } from "../host/api.ts";
import type { Type as HostType } from "../host/type.ts";
import { innerType } from "../host/type.ts";
import { schemaOf as innerSchemaOf, jsonText as schemaJsonText, SchemaRefused } from "../types/schemaof.ts";
import { typeOfSchema } from "../types/schema.ts";
import { hasRefDeep, sameType, PairLimit } from "../types/type.ts";
import type { Diagnostic } from "../syntax/diagnostic.ts";
import { parseType } from "../types/typetext.ts";
import { plainEqual, truthy } from "../value/value.ts";
import { ANY, fromNode, typeEqual } from "../types/type.ts";
import type { Ref, Type } from "../types/type.ts";
import type { SigNode } from "../types/typetext.ts";
import { compareText, jsonString, mapGet, readHost, sortedMapKeys } from "../value/value.ts";
import { DEFAULT_SIZE_LIMIT, jsonFits, maxWeight } from "../value/bounded.ts";
import type { JsonHooks } from "../value/bounded.ts";
import { conformAllWalk, conformWalk, freeCtx } from "../eval/conform.ts";
import { RunFailure, messageOf } from "../eval/failure.ts";
import { TOO_LARGE, boundedValueForm, jsonForm, valueData, valueForm, valueFormFits } from "./forms.ts";
import type { OpaqueLike } from "./forms.ts";
import { visibleText } from "../syntax/messages.ts";
import type { SchemaOption } from "../types/schema.ts";
import { parseTemplateText, templateProgram } from "../syntax/template.ts";
import { deepestLevel, parse } from "../syntax/parser.ts";
import { Source, SOURCE_LIMIT } from "../syntax/source.ts";
import { formatProgram, formatTemplate, treeEqual } from "../tools/format.ts";
import { complete, hover } from "../tools/assist.ts";
import type { CompletionResult, HoverResult } from "../tools/assist.ts";
import type { Classifier } from "../value/value.ts";
import { ENTRY_POINTS_STATIC, RECURSION_STATIC, loadCaseFile, staticCodesOf, validateCaseFile } from "./casefile.ts";
import type { Case, CaseFile, ExpectDiagnostic, ReadOptions, Renderings, Stub } from "./casefile.ts";
import { pathText, renderDetail, renderJSON, renderLine } from "../host/render.ts";
import { isRisorDiagnostic, renderForm } from "../host/error.ts";
import type { RenderDiagnostic } from "../host/render.ts";
import { JsonError, isObject, readJson } from "./json.ts";
import type { Json, JsonObject } from "./json.ts";

export type VerdictKind = "pass" | "fail" | "skip" | "invalid";

export interface Difference {
  field: string;
  expected: unknown;
  found: unknown;
  /** E and F of f09 6.2: the JSON forms of what was expected and what was found. */
  e?: string;
  f?: string;
}

export interface Verdict {
  file: string;
  name: string;
  verdict: VerdictKind;
  reason?: string;
  differences?: Difference[];
  /** Package F9: a fixture that failed its test, and the message (f09 2.4). */
  fixture?: (string | number)[];
  message?: string;
  /** Package F9: the `expect` update mode would write, or null when the case is not written (f09 4.3, 4.4). */
  newExpect?: Json | null;
}

/** The static codes (01 14.4); every implementation reports them. */
export const STATIC_CODES: ReadonlySet<string> = new Set([
  "undefined-name", "undefined-function", "call-of-parameter", "lambda-to-lambda", "not-a-value",
  "arity", "duplicate-name", "shadows-namespace", "duplicate-key", "duplicate-case", "unreachable-arm",
  "recursion-needs-types",
]);

const LIMIT_CODES: ReadonlySet<string> = new Set([
  "steps-exceeded", "allocation-exceeded", "deadline-exceeded", "depth-exceeded", "cancelled",
]);

export interface RunnerOptions {
  /** Kept for callers; the library comes from this build. */
  library?: ReadonlySet<string>;
  /** Run step 4 with the type checker (default), or with the static rules alone. */
  checker?: boolean;
  /** The case is of suite/core-check/: run checked only (03 3.10.8 item 5). */
  checkOnly?: boolean;
  /** The static codes of the case's directory (f04 6.1 item 4 for suite/conversion/). */
  staticCodes?: ReadonlySet<string>;
  /** Package F9: update mode (f09 4). */
  update?: boolean;
  /** 03 3.10.9 item 3: the host's base environment, of which each case's is a child. */
  base?: Env;
  /** 03 3.10.9 item 3: the host's variables, for the names a case's `vars` does not give. */
  vars?: (name: string) => unknown;
}

export type Outcome =
  | { kind: "failure"; phase: Diagnostic["phase"]; diagnostics: Diagnostic[]; source?: Source; usage?: { steps: number; allocated: number }; type?: string | null; sites?: { class: string; span: [number, number, number, number] }[]; entries?: readonly Entry[] }
  | { kind: "result"; ran: boolean; value?: unknown; usage?: { steps: number; allocated: number }; type?: string | null; sites?: { class: string; span: [number, number, number, number] }[]; checked?: HostType; entries?: readonly Entry[] };

/** An opaque value of a case file (03 3.10.3 item 7): one object for each type and id. */
export class OpaqueRef {
  readonly type: string;
  readonly id: number;
  constructor(type: string, id: number) {
    this.type = type;
    this.id = id;
  }
}
const OPAQUES = new Map<string, OpaqueRef>();
function opaqueRef(type: string, id: number): OpaqueRef {
  const k = `${type}\u0000${id}`;
  let o = OPAQUES.get(k);
  if (o === undefined) OPAQUES.set(k, (o = new OpaqueRef(type, id)));
  return o;
}

/**
 * An environment the runner builds for a case. Its check deadline is off (05
 * 20.8 item 5): a case cannot give one, and its result does not depend on the
 * machine. So is the deadline of the child of a host's base that a case runs
 * in (20.8 item 6: the test runner of F9 takes no deadline).
 */
function buildEnv(options: Parameters<typeof buildHostEnv>[0] = {}): Env {
  return buildHostEnv({ ...options, limits: { ...options.limits, checkDeadlineMs: null } });
}

/** A JSON value of a case file as a host value: `$opaque` objects become opaque values. */
export function hostValue(v: Json): unknown {
  if (Array.isArray(v)) return v.map(hostValue);
  if (isObject(v)) {
    if ("$opaque" in v) {
      const o = v.$opaque as { type: string; id: number };
      return opaqueRef(o.type, o.id);
    }
    const out: Record<string, unknown> = Object.create(null);
    for (const [k, x] of Object.entries(v)) out[k] = hostValue(x);
    return out;
  }
  return v;
}

/** A host function from a stub (03 3.10.4). `unmatched` records a call no row answers. */
/** A call that no row of a stub matched: the stub's name and the call's arguments (f09 6.2). */
export interface Unmatched {
  name: string;
  args: unknown[];
}

function stubFunction(st: Stub, cls: () => Classifier, unmatched: Unmatched[], name: string, baseType?: string): HostFunction {
  const rows = st.calls.map((r) => ({ ...r, hostArgs: r.args?.map(hostValue), hostResult: r.result === undefined ? undefined : hostValue(r.result.value) }));
  return {
    type: st.type ?? baseType!,
    call: (handle, ...args) => {
      for (const r of rows) {
        if (r.hostArgs !== undefined) {
          if (r.hostArgs.length !== args.length) continue;
          if (!r.hostArgs.every((a, i) => plainEqual(args[i], a, cls()))) continue;
        }
        handle.charge(r.charge);
        handle.allocate(r.allocate);
        if (typeof r.error === "string") throw new HostError(r.error);
        // 3.10.4: a diagnostic object is the failure of a run, in this binding's type for one:
        // one diagnostic of phase `run`, with its code and message, and no span.
        // Package F19: for `failed`, its data, read as vars are (f19 5.3).
        if (r.error !== undefined) {
          throw new RisorError([{ phase: "run", code: r.error.code, message: r.error.message, ...(r.error.code === "failed" ? { data: hostValue(r.error.data ?? null), trace: [] } : { trace: [] }) }]);
        }
        return r.hostResult;
      }
      unmatched.push({ name, args });
      throw new HostError(`no row of the stub ${name} matches the call`);
    },
  };
}

function needsRun(c: Case): boolean {
  const ex = c.expect;
  return (
    c.load === true ||
    c.entry !== undefined ||
    c.vars !== undefined ||
    (ex.kind === "result" && (ex.value !== undefined || ex.json !== undefined || ex.jsonFails !== undefined || ex.truthy !== undefined || ex.steps !== undefined || ex.allocated !== undefined)) ||
    (ex.kind === "failure" && (ex.phase === "run" || (ex.phase === "declare" && ex.diagnostics.some((d) => d.code === "no-result" || d.code === "no-input-record" || d.code === "arity" || d.code === "bad-name"))))
  );
}

/** Package F16 slice D3: the case field `docs` gives each declaration its Doc (f16 11.8). */
function applyDocs(c: Case, functions: Record<string, HostFunction>, opaque: Record<string, OpaqueType>): void {
  for (const [k, doc] of Object.entries(c.docs ?? {})) {
    if (functions[k] !== undefined) functions[k] = { ...functions[k], doc };
    const dot = k.indexOf(".");
    if (dot > 0) {
      const m = opaque[k.slice(0, dot)]?.methods?.[k.slice(dot + 1)];
      if (m !== undefined) opaque[k.slice(0, dot)].methods![k.slice(dot + 1)] = { ...m, doc };
    } else if (opaque[k] !== undefined) opaque[k] = { ...opaque[k], doc };
  }
}

type SchemaJson = Parameters<typeof schemaJsonText>[0];

/** The schema a case's checked type gives (f16 11.8), null when SchemaOf refuses it, and why the law fails, or null. */
function schemaFound(checked: HostType | undefined): { found: Json; law: string | null } {
  if (checked === undefined) return { found: null, law: "no checked type" };
  let found: SchemaJson;
  const t = innerType(checked);
  try {
    found = innerSchemaOf(t);
  } catch (e) {
    if (!(e instanceof SchemaRefused)) throw e;
    return { found: null, law: null };
  }
  const foundJson = JSON.parse(schemaJsonText(found)) as Json;
  // The law (11.8 item 2).
  let back: Type;
  try {
    back = typeOfSchema(foundJson, []);
  } catch (e) {
    return { found: foundJson, law: `the law: the schema found maps to no type (${(e as Error).message})` };
  }
  let equal: boolean;
  try {
    equal = hasRefDeep(back) || hasRefDeep(t) ? sameType(back, t) : typeEqual(back, t);
  } catch (e) {
    if (!(e instanceof PairLimit)) throw e;
    equal = false;
  }
  if (!equal) return { found: foundJson, law: "the law: the type of the schema found is not Equal to the checked type" };
  let again: SchemaJson;
  try {
    again = innerSchemaOf(back);
  } catch (e) {
    if (!(e instanceof SchemaRefused)) throw e;
    return { found: foundJson, law: "the law: SchemaOf refuses the type of the schema found" };
  }
  const held = new Set(isObject(again as Json) && isObject((again as JsonObject)["$defs"]) ? Object.keys((again as JsonObject)["$defs"] as JsonObject) : []);
  const want = writeOut(found, held);
  if (lawText(again) !== lawText(want)) return { found: foundJson, law: `the law: SchemaOf of the type of the schema found is ${schemaJsonText(again)}` };
  return { found: foundJson, law: null };
}

/**
 * f16 11.8: the result field `schema`. SchemaOf of the checked type, compared
 * as JSON data (null: refused); then the law (11.8 item 2).
 */
function schemaLaw(checked: HostType | undefined, expected: Json): { ok: boolean; found: Json } {
  const r = schemaFound(checked);
  if (canonicalJson(r.found) !== canonicalJson(expected)) return { ok: false, found: r.found };
  if (r.law !== null) return { ok: false, found: r.law };
  return { ok: true, found: r.found };
}

/** Set an own key, `__proto__` among them. */
function putKey(o: { [k: string]: SchemaJson }, k: string, v: SchemaJson): void {
  Object.defineProperty(o, k, { value: v, enumerable: true, writable: true, configurable: true });
}

/** The text of a schema for the law's comparison: the alternatives of each `anyOf` in any order (f16 11.8 item 2). */
function lawText(s: SchemaJson): string {
  const norm = (x: SchemaJson): SchemaJson => {
    if (Array.isArray(x)) return x.map(norm);
    if (typeof x !== "object") return x;
    const out: { [k: string]: SchemaJson } = {};
    for (const [k, v] of Object.entries(x)) {
      let w = norm(v);
      if (k === "anyOf" && Array.isArray(w)) w = [...w].sort((a, b) => compareText(schemaJsonText(a), schemaJsonText(b)));
      putKey(out, k, w);
    }
    return out;
  };
  return schemaJsonText(norm(s));
}

/**
 * A schema with each `$ref` to a root `$defs` entry not in `held` replaced by
 * that entry (a `description` beside the `$ref` kept), and those entries
 * dropped (f16 11.8 item 2). Only the root's `$defs` is read or dropped.
 */
function writeOut(s: SchemaJson, held: ReadonlySet<string>): SchemaJson {
  if (typeof s !== "object" || Array.isArray(s)) return s;
  const defs = isObject(s["$defs"] as Json) ? (s["$defs"] as { [k: string]: SchemaJson }) : {};
  const has = (n: string) => Object.prototype.hasOwnProperty.call(defs, n);
  const go = (x: SchemaJson, depth: number): SchemaJson => {
    if (depth > 200) return x;
    if (Array.isArray(x)) return x.map((y) => go(y, depth + 1));
    if (typeof x !== "object") return x;
    const ref = x["$ref"];
    if (typeof ref === "string" && ref.startsWith("#/$defs/")) {
      const n = ref.slice("#/$defs/".length);
      if (!held.has(n) && has(n)) {
        const body = go(defs[n], depth + 1);
        if (typeof x.description !== "string" || typeof body !== "object" || Array.isArray(body)) return body;
        const out: { [k: string]: SchemaJson } = {};
        for (const [k, v] of Object.entries(body)) putKey(out, k, v);
        putKey(out, "description", x.description);
        return out;
      }
    }
    const out: { [k: string]: SchemaJson } = {};
    for (const [k, v] of Object.entries(x)) putKey(out, k, go(v, depth + 1));
    return out;
  };
  const root: { [k: string]: SchemaJson } = {};
  for (const [k, v] of Object.entries(s)) if (k !== "$defs") putKey(root, k, v);
  const out = go(root, 0);
  const kept = Object.keys(defs).filter((n) => held.has(n));
  if (kept.length > 0 && typeof out === "object" && !Array.isArray(out)) {
    const d: { [k: string]: SchemaJson } = {};
    for (const n of kept) putKey(d, n, go(defs[n], 1));
    putKey(out, "$defs", d);
  }
  return out;
}

/** Run one case and give its verdict. */
export function runCase(c: Case, file: string, opts: RunnerOptions = {}): Verdict {
  const v = (verdict: VerdictKind, extra: Partial<Verdict> = {}): Verdict => ({ file, name: c.name, verdict, ...extra });
  if (c.skip !== undefined) return v("skip", { reason: c.skip });
  const ex = c.expect;
  // f02 4.2: an analysis case is Read, Parse, Analyze, once.
  if (ex.kind === "result" && ex.analysis !== undefined) return analysisCase(c, v);
  // f04 9.3: a conform case.
  if (c.conform !== undefined) return conformCase(c, v, opts.update === true);
  // f08 7.4: a render case.
  if (c.render !== undefined) return renderCase(c, v);
  // f12 7: a case of the tools, run once.
  if (c.tool !== undefined) return opts.checker === false ? v("skip", { reason: "a case of the tools is run once" }) : toolCase(c, v);
  // f09 3.2, 9.3 item 1: a runner case, run once, by the whole runner.
  if (c.runner !== undefined) return opts.checker === false ? v("skip", { reason: "a runner case is run once, by the runner with the checker" }) : runnerCase(c, v, opts);
  const checker = opts.checker !== false;
  const staticCodes = opts.staticCodes ?? STATIC_CODES;
  if (!checker) {
    // 03 3.11: a file that is run checked only is not run with the static rules alone.
    if (opts.checkOnly === true) return v("skip", { reason: "run checked only" });
    if (c.load === true) return v("skip", { reason: "a load is run once, checked" });
    // 03 3.10.8 item 5: a runner with no type checker; f16 11.8 item 1: `schema`; f16 12.10: `entries`.
    if (ex.kind === "result" && (ex.type !== undefined || ex.sites !== undefined || ex.schema !== undefined || ex.entries !== undefined)) {
      return v("skip", { reason: "needs the type checker (type or sites)" });
    }
    if (ex.kind === "failure" && ex.phase === "check" && ex.diagnostics.some((d) => !staticCodes.has(d.code))) {
      return v("skip", { reason: "needs the type checker (a check code outside the static rules)" });
    }
  }
  // 03 3.10.8 item 5: "check": false compiles with the static rules alone, and
  // compares `class` for every code; otherwise checked, and again with the
  // static rules alone, unless the case needs the checker.
  const needsChecker =
    opts.checkOnly === true ||
    // f10 10.2 item 3: a load case is run once, checked.
    c.load === true ||
    (ex.kind === "result" && (ex.type !== undefined || ex.sites !== undefined || ex.schema !== undefined || ex.entries !== undefined)) ||
    (ex.kind === "failure" && ex.phase === "check" && ex.diagnostics.some((d) => !staticCodes.has(d.code)));
  const runs: { checker: boolean; allClasses: boolean }[] =
    c.check === false ? [{ checker: false, allClasses: true }]
    : !checker ? [{ checker: false, allClasses: false }]
    : needsChecker ? [{ checker: true, allClasses: true }]
    : [{ checker: true, allClasses: true }, { checker: false, allClasses: false }];
  // f09 2.2: the fixtures are tested once, before the first run that reaches step 5.
  let toTest = c.precondition !== false;
  const found = new Map<string, Difference>();
  let newExpect: Json | null | undefined;
  let updateOutcome: { o: Outcome; checked: boolean } | undefined;
  for (const run of runs) {
    const e = executeCase(c, needsRun(c), run.checker, toTest, opts);
    if (e.fixtureTested) toTest = false;
    if (e.fixture !== undefined) return v("invalid", { fixture: e.fixture.path, message: e.fixture.message, newExpect: null });
    RUN_CHECKED = run.allClasses;
    CURRENT_ENV = e.env;
    if (e.missing !== null) return v("skip", { reason: `needs library entries: ${e.missing.join(", ")}` });
    const diffs = differences(c, e.outcome, e.unmatched, run.checker);
    for (const d of diffs) if (!found.has(d.field)) found.set(d.field, d);
    // f09 4.4: the new `expect` is made from the first run, the checked one unless "check" is false.
    if (opts.update === true && newExpect === undefined) {
      let o = e.outcome;
      let unmatched = e.unmatched.length > 0;
      let env = e.env;
      // A case written whole is taken through every stage: run when its program compiles.
      if (o.kind === "result" && !o.ran && !sameShape(c, o)) {
        const e2 = executeCase(c, true, run.checker, toTest, opts);
        if (e2.fixtureTested) toTest = false;
        if (e2.fixture !== undefined) return v("invalid", { fixture: e2.fixture.path, message: e2.fixture.message, newExpect: null });
        if (e2.missing !== null) return v("skip", { reason: `needs library entries: ${e2.missing.join(", ")}` });
        o = e2.outcome;
        unmatched ||= e2.unmatched.length > 0;
        env = e2.env;
      }
      updateOutcome = { o, checked: run.checker };
      newExpect = unmatched ? null : updatedExpect(c, o, run.checker, env);
    }
  }
  // f09 4.3 item 1: a case with no `expect` differs in `outcome`.
  if (c.rawExpect === undefined && updateOutcome !== undefined) {
    found.set("outcome", { field: "outcome", expected: "an expect", found: "an outcome", e: "nothing", f: jsonForm(outcomeWhole(updateOutcome.o, updateOutcome.checked, textLimit(c))) });
  }
  const diffs = [...found.values()].sort((a, b) => fieldRank(a.field) - fieldRank(b.field));
  return diffs.length === 0 ? v("pass", { newExpect: newExpect ?? null }) : v("fail", { differences: diffs, newExpect: newExpect ?? null });
}

/** The order of the names of differences (03 3.10.8 item 2, with the names packages add). */
const FIELD_ORDER = ["outcome", "analysis", "description", "type", "schema", "entries", "sites", "value", "json", "truthy", "diagnostics", "rendered", "steps", "allocated", "functions"];

function fieldRank(f: string): number {
  const i = FIELD_ORDER.indexOf(f);
  return i < 0 ? FIELD_ORDER.length : i;
}

/** The differences of one run, each with its E and F (f09 6.2). */
function differences(c: Case, o: Outcome, unmatched: Unmatched[], checked: boolean): Difference[] {
  const diffs = compare(c, o).map((d) => withForms(c, o, d, checked));
  if (unmatched.length > 0) {
    const u = unmatched[0];
    // The arguments are values of the run: written as a value too large to write is (f09 6.2 item 4).
    const f = boundedValueForm(u.args, CLASSIFIER, opaqueOf, textLimit(c)) ?? TOO_LARGE;
    diffs.push({ field: "functions", expected: "a row for every call", found: u.name, e: u.name, f });
  }
  return diffs;
}

/** The text limit of a case, in units: its `jsonLimit`, or the default of the JSON text function (f06 11.2 item 6, f09 6.2 item 4). */
function textLimit(c: Case): number {
  return c.jsonLimit ?? DEFAULT_SIZE_LIMIT;
}

function opaqueOf(x: unknown): OpaqueLike | null {
  return x instanceof OpaqueRef ? x : null;
}

export interface Execution {
  outcome: Outcome;
  /** Stubs that a call matched no row of (03 3.10.4). */
  unmatched: Unmatched[];
  /** Package F9: whether the fixtures were tested, and the one that failed (f09 2). */
  fixtureTested?: boolean;
  fixture?: { path: (string | number)[]; message: string };
  /** Library entries this build lacks, when the run needed them; else null. */
  missing: string[] | null;
  /** The case's environment, when it was built. */
  env: Env | null;
}

/** Run a case's steps (03 3.10.5), with or without step 5. Judges nothing. */
export function executeCase(c: Case, run: boolean, checker = true, testFixtures = false, ctx: { base?: Env; vars?: (name: string) => unknown } = {}): Execution {
  // Step 2: declare.
  const unmatched: Unmatched[] = [];
  let env: Env | undefined;
  const cls = () => envClassifier(env!);
  const base = ctx.base;
  const be = base === undefined ? undefined : envOf(base);
  // 03 3.10.4: a stub with no type keeps the base environment's signature.
  const baseSig = (sig: SigNode | undefined) => (sig === undefined || be === undefined ? undefined : printSignature(sig, be.opaque, be.named));
  const opaque: Record<string, OpaqueType> = {};
  for (const t of c.opaque ?? []) opaque[t] = { test: (x) => x instanceof OpaqueRef && x.type === t, methods: {} };
  for (const [key, st] of Object.entries(c.methods ?? {})) {
    const dot = key.indexOf(".");
    const t = key.slice(0, dot);
    const m = key.slice(dot + 1);
    // A method of a type that `opaque` does not declare: let declare report it, or add it to the base's type.
    if (opaque[t] === undefined) opaque[t] = base !== undefined && be!.opaque.has(t) ? ({ methods: {} } as unknown as OpaqueType) : { test: () => false, methods: {} };
    opaque[t].methods![m] = stubFunction(st, cls, unmatched, key, baseSig(be?.methods.get(key)?.sig));
  }
  const functions: Record<string, HostFunction> = {};
  for (const [k, st] of Object.entries(c.functions ?? {})) functions[k] = stubFunction(st, cls, unmatched, k, baseSig(be?.functions.get(k)?.sig));
  applyDocs(c, functions, opaque);
  const done = (outcome: Outcome): Execution => ({ outcome, unmatched, missing: null, env: env ?? null });
  let compiled: ReturnType<typeof tryCompile>;
  let loadType: Type | null = null;
  // 03 3.10.3: limits.source is the source limit of the parse, not a limit of the environment.
  const { source: sourceLimit = SOURCE_LIMIT, ...envLimits } = c.limits ?? {};
  const limits = c.limits === undefined ? undefined : envLimits;
  try {
    const options = {
      version: c.version, varRecord: c.env, opaque, functions, reject: c.reject, limits, opaqueNames: c.opaque ?? [], without: c.removed,
      namedTypes: c.types as NamedType[] | undefined,
      groups: c.groups,
      varSchemas: c.schemas as Record<string, { schema: unknown; options?: SchemaOption[] }> | undefined,
      someNotNull: c.facts,
    };
    // 03 3.10.9: every case runs in a child of the base environment; each limit given replaces the base's.
    // 05 20.8 items 5 and 6: the child of a host's base has no check deadline either, whatever the base's.
    env = base === undefined
      ? buildEnv(options)
      : childEnv(base, { ...options, opaqueNames: c.opaque ?? [], limits: { ...(limits === undefined ? {} : { ...be!.limits, ...limits }), checkDeadlineMs: null } });
    // f10 10.1: the expected result by schema.
    const expected: Expectation | undefined = c.returnsSchema !== undefined ? { schema: c.returnsSchema.schema, options: c.returnsSchema.options as SchemaOption[] | undefined } : c.returns;
    // Steps 3 and 4: parse (a template in its mode, f02 4.1), then the check (or the static rules alone).
    let input: string | Expr = c.source;
    if (c.template !== undefined) {
      const t = parseTemplateText(c.source, sourceLimit);
      if (!t.ok) return done({ kind: "failure", phase: "parse", diagnostics: t.diagnostics, source: t.source });
      input = newExpr(t.template.source, templateProgram(t.template, c.template));
    }
    compiled = tryCompile(env, input, { check: checker, expected, entryExpected: c.entryReturns }, sourceLimit, true);
    if (c.load === true) loadType = envExpectedType(env, expected!);
  } catch (x) {
    if (!(x instanceof RisorError)) throw x;
    return done({ kind: "failure", phase: "declare", diagnostics: declared(x) });
  }
  if (!compiled.ok) {
    return done({ kind: "failure", phase: compiled.diagnostics[0].phase, diagnostics: compiled.diagnostics, source: compiled.source });
  }
  const prog = compiled.program;
  const typeInfo = {
    type: prog.checkResult?.type.toString() ?? null,
    checked: prog.checkResult?.type,
    sites: prog.checkResult === null ? [] : lineSitesOf(prog.checkResult),
    entries: prog.entries(),
  };
  // Step 5: run (or Call stage when `entry` is set, f16 12.10 item 4).
  if (!run) return done({ kind: "result", ran: false, ...typeInfo });
  if (programMissing(compiled.program).size > 0) return { outcome: { kind: "result", ran: false }, unmatched, missing: [...programMissing(compiled.program)].sort(), env };
  // f09 2.2: the fixture test, between steps 4 and 5.
  if (testFixtures) {
    const f = fixtureTest(c, env);
    if (f !== null) return { ...done({ kind: "result", ran: false }), fixtureTested: true, fixture: f };
  }
  const vars = c.vars ?? {};
  const varFn = (name: string) => (Object.prototype.hasOwnProperty.call(vars, name) ? hostValue(vars[name]) : ctx.vars?.(name));
  if (c.entry !== undefined) {
    const o =
      c.input !== undefined
        ? executeEntryRecord(compiled.program, c.entry, hostValue(c.input.value), varFn)
        : executeEntry(compiled.program, c.entry, (c.args ?? []).map(hostValue), varFn);
    if (o.ok) return { ...done({ kind: "result", ran: true, value: o.value, usage: o.usage, ...typeInfo }), fixtureTested: testFixtures };
    const phase = o.diagnostics[0].phase;
    return {
      ...done({ kind: "failure", phase, diagnostics: o.diagnostics, source: programSource(compiled.program), usage: phase === "run" ? o.usage : undefined, ...typeInfo }),
      fixtureTested: testFixtures,
    };
  }
  const o = execute(compiled.program, varFn);
  // f10 10.2 item 4: step 5a, the conformance function on the value of a load, with a maximum of 1.
  if (o.ok && loadType !== null) {
    const fs = conformAllWalk(o.value, loadType, envClassifier(env), 1);
    if (fs.length > 0) {
      const f = fs[0];
      const { trace: _, ...d } = conformDiagnostic(f, envClassifier(env)) as Diagnostic & { trace?: unknown };
      return { ...done({ kind: "failure", phase: "run", diagnostics: [d], source: programSource(compiled.program), usage: o.usage, ...typeInfo }), fixtureTested: testFixtures };
    }
  }
  return {
    ...done(
      o.ok
        ? { kind: "result", ran: true, value: o.value, usage: o.usage, ...typeInfo }
        : { kind: "failure", phase: o.diagnostic.phase, diagnostics: [o.diagnostic], source: programSource(compiled.program), usage: o.diagnostic.phase === "run" ? o.usage : undefined, ...typeInfo },
    ),
    fixtureTested: testFixtures,
  };
}

/** The fixture test (f09 2): vars, then functions, then methods, each in code point order; the first failure. */
function fixtureTest(c: Case, env: Env): { path: (string | number)[]; message: string } | null {
  const e = envOf(env);
  const cls = envClassifier(env);
  const test = (value: Json, t: Type, place: (string | number)[]) => {
    // Each value is one call of the conformance function, with its own count (f04 7.3).
    const f = conformWalk(hostValue(value), t, freeCtx(cls));
    if (f === null) return null;
    // A limit (f04 7.3, f17 12.7) has its own message and no path.
    return { path: [...place, ...f.path], message: conformDiagnostic(f, cls).message };
  };
  for (const k of Object.keys(c.vars ?? {}).sort(compareText)) {
    const t = e.variableTypes.get(k);
    if (t === undefined) continue;
    const r = test(c.vars![k], t, ["vars", k]);
    if (r !== null) return r;
  }
  // f14 10.2: each host fact whose members vars all supplies, in order: one of them is not null.
  const vars = c.vars ?? {};
  for (let i = 0; i < (c.facts ?? []).length; i++) {
    const ms = c.facts![i];
    if (!ms.every((m) => Object.prototype.hasOwnProperty.call(vars, m))) continue;
    if (ms.every((m) => vars[m] === null)) return { path: ["facts", i], message: `at least one of ${ms.join(", ")} must not be null` };
  }
  const stubs = (kind: "functions" | "methods", table: Record<string, Stub> | undefined, sigOf: (k: string) => SigNode | undefined) => {
    for (const k of Object.keys(table ?? {}).sort(compareText)) {
      const sig = sigOf(k);
      if (sig === undefined) continue;
      const rows = table![k].calls;
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i];
        if (row.result !== undefined) {
          // f09 2.1 item 5: each type variable read as any.
          const t = fromNode(sig.result, { opaque: e.opaque, named: e.named, variable: () => ANY });
          const r = test(row.result.value, t, [kind, k, "calls", i, "result"]);
          if (r !== null) return r;
        }
        if (row.error !== undefined && !sig.canFail) {
          return { path: [kind, k, "calls", i, "error"], message: "the signature has no !, so the stub may not return an error" };
        }
      }
    }
    return null;
  };
  return stubs("functions", c.functions, (k) => e.functions.get(k)?.sig) ?? stubs("methods", c.methods, (k) => e.methods.get(k)?.sig);
}

function compareRenderings(want: Renderings, ds: RenderDiagnostic[], source: string | null, prefix?: string): Difference[] {
  const out: Difference[] = [];
  const name = (k: string) => (prefix === undefined ? k : `${prefix}.${k}`);
  if (want.line !== undefined && renderLine(ds) !== want.line) out.push({ field: name("line"), expected: want.line, found: renderLine(ds) });
  if (want.detail !== undefined && renderDetail(ds, source) !== want.detail) out.push({ field: name("detail"), expected: want.detail, found: renderDetail(ds, source) });
  if (want.json !== undefined && renderJSON(ds, CLASSIFIER) !== want.json) out.push({ field: name("json"), expected: want.json, found: renderJSON(ds, CLASSIFIER) });
  return out;
}

/** The diagnostics of a render case, as given (f08 7.4). */
export function renderCaseDiagnostics(c: Case): RenderDiagnostic[] {
  return c.render!.diagnostics.map((d) => {
    const r: RenderDiagnostic = { phase: d.phase as string, code: d.code as string, message: d.message as string };
    if (typeof d.class === "string") r.class = d.class;
    if (Array.isArray(d.span)) r.span = d.span as [number, number, number, number];
    if (Array.isArray(d.path)) r.path = d.path as (string | number)[];
    if ("data" in d) r.data = hostValue(d.data);
    if (Array.isArray(d.trace)) r.trace = d.trace as unknown as RenderDiagnostic["trace"];
    return r;
  });
}

function renderCase(c: Case, v: (verdict: VerdictKind, extra?: Partial<Verdict>) => Verdict): Verdict {
  const ex = c.expect as Renderings;
  const d = compareRenderings(ex, renderCaseDiagnostics(c), c.render!.source ?? null);
  return d.length === 0 ? v("pass") : v("fail", { differences: d });
}

/** The field of the case's `expect` as written, or undefined. */
function rawField(c: Case, k: string): Json | undefined {
  const r = c.rawExpect;
  return isObject(r) && k in r ? r[k] : undefined;
}

/** The columns a phase may write for a diagnostic (f09 4.4). */
const COLUMNS: Record<string, string[]> = {
  declare: ["code"],
  parse: ["code", "span", "message"],
  check: ["code", "class", "span", "message"],
  run: ["code", "class", "span", "path", "message", "data", "trace"],
};

/**
 * A diagnostic as case-file data, with these columns, those it has (f09 4.4).
 * A `data` whose JSON form passes the text limit `limit` is not written: the
 * diagnostic has `"large": true` in its place, as an outcome has for its value
 * (f09 6.2 item 4), and update mode writes no such diagnostic (4.3).
 */
function diagData(d: Diagnostic, columns: string[], source: Source | undefined, limit: number): Json {
  const out: { [k: string]: Json } = Object.create(null);
  const limitCode = LIMIT_CODES.has(d.code);
  for (const col of columns) {
    switch (col) {
      case "code":
        out.code = d.code;
        break;
      case "class":
        if (d.class !== undefined) out.class = d.class;
        break;
      case "span":
        if (d.span !== undefined && !limitCode && source !== undefined) out.span = source.lineSpan(d.span);
        break;
      case "message":
        if (d.phase !== "declare") out.message = d.message;
        break;
      case "path":
        if (d.code === "not-conforming" && d.path !== undefined) out.path = d.path;
        break;
      case "data":
        if (d.code === "failed") {
          const v = writable(d.data, limit);
          if (v.ok) out.data = v.data;
          else if (v.large) out.large = true;
          else out.data = null;
        }
        break;
      case "trace":
        if (!limitCode && d.trace !== undefined && source !== undefined) out.trace = d.trace.map((t) => ({ index: t.index, name: t.name, span: source.lineSpan(t.span) }));
        break;
    }
  }
  return out;
}

/** The diagnostics of a failure written with these columns: the first for parse and declare (f09 4.4). */
function diagsData(o: Extract<Outcome, { kind: "failure" }>, columns: string[] | null, limit: number): Json[] {
  const list = o.phase === "parse" || o.phase === "declare" ? o.diagnostics.slice(0, 1) : o.diagnostics;
  const cols = columns ?? COLUMNS[o.phase].filter((c) => c !== "trace");
  return list.map((d) => diagData(d, cols, o.source, limit));
}

/** Whether diagnostics written by `diagsData` hold a `data` too large to write. */
function holdsLarge(ds: Json[]): boolean {
  return ds.some((d) => isObject(d) && d.large === true);
}

/**
 * The outcome as an `expect` written whole (f09 4.4). A value whose JSON form
 * passes the text limit `limit` is not written: the outcome has `"large": true`
 * and no `value`, as the line of the `outcome` command has it (6.2 item 4).
 */
function outcomeWhole(o: Outcome, checked: boolean, limit: number): Json {
  if (o.kind === "failure") return { diagnostics: diagsData(o, null, limit), phase: o.phase };
  const out: { [k: string]: Json } = Object.create(null);
  if (checked && o.type != null) out.type = o.type;
  if (o.ran) {
    const v = writable(o.value, limit);
    if (v.ok) out.value = v.data;
    else if (v.large) out.large = true;
    else out.value = null;
    if (o.usage !== undefined) {
      out.steps = o.usage.steps;
      out.allocated = o.usage.allocated;
    }
  }
  return out;
}

/** The columns of an expected list of diagnostics: `code` and every field one of them has (f09 4.4). */
function expectedColumns(c: Case): string[] {
  const raw = rawField(c, "diagnostics");
  const cols = new Set(["code"]);
  if (Array.isArray(raw)) for (const d of raw) if (isObject(d)) for (const k of Object.keys(d)) cols.add(k);
  return ["code", "class", "span", "path", "message", "data", "trace"].filter((k) => cols.has(k));
}

/** E and F of a difference (f09 6.2). */
function withForms(c: Case, o: Outcome, d: Difference, checked: boolean): Difference {
  const raw = (k: string) => {
    const r = rawField(c, k);
    return r === undefined ? "null" : jsonForm(r);
  };
  const vf = (v: unknown) => valueForm(v, CLASSIFIER, opaqueOf);
  const limit = textLimit(c);
  let e = jsonForm((d.expected ?? null) as Json);
  let f = "null";
  switch (d.field) {
    case "outcome":
      e = c.rawExpect === undefined ? "nothing" : jsonForm(c.rawExpect);
      f = jsonForm(outcomeWhole(o, checked, limit));
      break;
    case "type":
      e = raw("type");
      f = o.type == null ? "null" : jsonString(o.type);
      break;
    case "schema":
      e = raw("schema");
      f = jsonForm((d.found ?? null) as Json);
      break;
    case "entries":
      e = raw("entries");
      f = jsonForm((d.found ?? null) as Json);
      break;
    case "sites":
      e = raw("sites");
      f = jsonForm((o.sites ?? []).map((x) => ({ class: x.class, span: x.span })) as Json);
      break;
    case "value":
      e = raw("value");
      // f09 6.2 item 4: the writer stops at the case's text limit.
      f = o.kind === "result" ? (boundedValueForm(o.value, CLASSIFIER, opaqueOf, limit) ?? TOO_LARGE) : "null";
      break;
    case "truthy":
      e = raw("truthy");
      f = o.kind === "result" ? String(truthy(o.value, CLASSIFIER)) : "null";
      break;
    case "json": {
      // f09 6.2 item 5: E is the field the case states, the text of `json` or
      // the code of `jsonFails`; F the text the function gave, or the code it failed with.
      const fails = rawField(c, "json") === undefined && rawField(c, "jsonFails") !== undefined;
      e = raw(fails ? "jsonFails" : "json");
      const found = isObject(d.found as Json) ? (d.found as { jsonFails: string | null }).jsonFails : d.found;
      f = found === null || found === undefined ? "null" : jsonString(String(found));
      break;
    }
    case "description":
      e = raw("description");
      f = d.found === undefined ? "null" : vf(d.found);
      break;
    case "diagnostics":
      e = raw("diagnostics");
      f = o.kind === "failure" ? jsonForm(diagsData(o, expectedColumns(c), limit)) : "null";
      break;
    case "rendered":
      e = raw("rendered");
      f = jsonForm(d.found as Json);
      break;
    case "steps":
    case "allocated":
      e = raw(d.field);
      f = o.usage === undefined ? "null" : String(o.usage[d.field]);
      break;
  }
  return { ...d, e, f };
}

/** The lines of a case in the report (f09 6.1). */
export function reportLines(v: Verdict, status: string = v.verdict): string {
  const name = visibleText(v.name);
  switch (status) {
    case "fail": {
      let out = `  FAIL ${name}\n`;
      for (const d of v.differences ?? []) {
        if (d.field === "functions") out += `    functions: no row of ${d.e} matches ${d.f}\n`;
        else out += `    ${d.field}: expected ${d.e ?? jsonForm((d.expected ?? null) as Json)}, found ${d.f ?? JSON.stringify(d.found ?? null)}\n`;
      }
      return out;
    }
    case "invalid":
      return `  INVALID ${name}\n    fixture ${pathText(v.fixture ?? [])}: ${visibleText(v.message ?? "")}\n`;
    case "skip":
      return `  SKIP ${name}: ${visibleText(v.reason ?? "")}\n`;
    case "updated":
      return `  UPDATED ${name}\n`;
  }
  return "";
}

/** The three answers of a conform case (f04 9.3), or its declare failure. */
export type ConformRun =
  | { ok: false; diagnostics: Diagnostic[] }
  /** f04 9.3 item 6: the function ended with steps-exceeded; no run is made. */
  | { ok: "limit"; diagnostic: Diagnostic; all: Diagnostic[] | null }
  | {
      ok: true;
      fn: Diagnostic | null;
      asRun: { ok: true; value: unknown; steps: number } | { ok: false; diagnostic: Diagnostic; steps: number };
      isRun: { ok: true; value: unknown; steps: number } | { ok: false; diagnostic: Diagnostic; steps: number };
      value: unknown;
      /** ConformAll's list, when the case has `max` (f08 7.5). */
      all: Diagnostic[] | null;
    };

export function runConform(c: Case): ConformRun {
  const cf = c.conform!;
  const opaque: Record<string, OpaqueType> = {};
  for (const t of c.opaque ?? []) opaque[t] = { test: (x) => x instanceof OpaqueRef && x.type === t, methods: {} };
  try {
    // Steps 1 and 2: declare, then resolve the type as declared text.
    const env = buildEnv({ version: c.version, opaque, opaqueNames: c.opaque ?? [], namedTypes: c.types as NamedType[] | undefined });
    const type = env.parseType(cf.type);
    const value = hostValue(cf.value);
    // Step 3: the function, with the case's step limit (f04 9.2 `limit`).
    const options = cf.limit === undefined ? undefined : { steps: cf.limit };
    const fn = conform(value, type, options) as Diagnostic | null;
    if (fn !== null && fn.code === "steps-exceeded") {
      return { ok: "limit", diagnostic: fn, all: cf.max === undefined ? null : (conformAll(value, type, cf.max, options) as Diagnostic[]) };
    }
    // Step 4: two runs in a child that declares `v: any`, with the static rules alone.
    const child = env.with({ vars: { v: "any" } });
    const runOf = (form: string) => {
      const r = tryCompile(child, `v ${form} ${cf.type}`, { check: false });
      if (!r.ok) throw new Error(`the conformance case does not compile: ${r.diagnostics[0].message}`);
      const o = execute(r.program, { v: value });
      return o.ok ? { ok: true as const, value: o.value, steps: o.usage.steps } : { ok: false as const, diagnostic: o.diagnostic, steps: o.usage.steps };
    };
    const all = cf.max === undefined ? null : (conformAll(value, type, cf.max, options) as Diagnostic[]);
    return { ok: true, fn, asRun: runOf("as"), isRun: runOf("is"), value, all };
  } catch (x) {
    if (!(x instanceof RisorError)) throw x;
    return { ok: false, diagnostics: declared(x) };
  }
}

function conformCase(c: Case, v: (verdict: VerdictKind, extra?: Partial<Verdict>) => Verdict, update = false): Verdict {
  const r = runConform(c);
  const ex = c.expect;
  if (update) {
    const verdict = conformCase(c, v);
    return { ...verdict, newExpect: verdict.verdict === "pass" ? null : conformExpect(c, r) };
  }
  if (r.ok === "limit") {
    // f04 9.3 item 6: the outcome alone; with max, ConformAll gives that one diagnostic (f08 7.5 item 4).
    const o: Outcome = { kind: "failure", phase: "run", diagnostics: [r.diagnostic] };
    if (r.all !== null && (r.all.length !== 1 || r.all[0].code !== "steps-exceeded")) {
      return v("fail", { differences: [{ field: "outcome", expected: "ConformAll gives steps-exceeded alone", found: r.all.map((x) => x.code) }] });
    }
    if (ex.kind === "failure") return finish(c, o, [], v);
    return v("fail", { differences: [{ field: "outcome", expected: "a conform result", found: describeFailure(o) }] });
  }
  if (!r.ok) {
    if (ex.kind === "failure") return finish(c, { kind: "failure", phase: "declare", diagnostics: r.diagnostics }, [], v);
    return v("fail", { differences: [{ field: "outcome", expected: "a conform result", found: describeFailure({ kind: "failure", phase: "declare", diagnostics: r.diagnostics }) }] });
  }
  if (ex.kind !== "conform") return v("fail", { differences: [{ field: "outcome", expected: `failure of phase ${ex.kind === "failure" ? ex.phase : "?"}`, found: "a conform result" }] });
  const d: Difference[] = [];
  const asOk = r.asRun.ok && plainEqual(r.asRun.value, r.value, CLASSIFIER);
  const isOk = r.isRun.ok && r.isRun.value === true;
  const fnOk = r.fn === null;
  // A run that failed by something other than not-conforming is a disagreement too.
  const asDiag = r.asRun.ok ? null : r.asRun.diagnostic;
  const agree = asOk === isOk && isOk === fnOk && (r.isRun.ok) && (asOk || asDiag?.code === "not-conforming");
  if (!agree || fnOk !== ex.conforms) {
    d.push({ field: "conforms", expected: ex.conforms, found: { function: fnOk, as: r.asRun.ok ? asOk : asDiag, is: r.isRun.ok ? r.isRun.value : r.isRun.diagnostic } });
  }
  if (ex.path !== undefined) {
    const same = (p: unknown) => JSON.stringify(p) === JSON.stringify(ex.path);
    if (!same(r.fn?.path) || !same(asDiag?.path)) d.push({ field: "path", expected: ex.path, found: { function: r.fn?.path, as: asDiag?.path } });
  }
  if (ex.message !== undefined) {
    if (r.fn?.message !== ex.message || asDiag?.message !== ex.message) d.push({ field: "message", expected: ex.message, found: { function: r.fn?.message, as: asDiag?.message } });
  }
  if (r.all !== null) {
    // f08 7.5 item 2: empty exactly when it conforms; the first entry is the function's.
    const first = r.all[0];
    const agrees = (r.all.length === 0) === fnOk && (fnOk || (JSON.stringify(first.path) === JSON.stringify(r.fn!.path) && first.message === r.fn!.message));
    if (!agrees && !d.some((x) => x.field === "conforms")) d.push({ field: "conforms", expected: ex.conforms, found: { conformAll: r.all.map((x) => ({ path: x.path, message: x.message })) } });
  }
  if (ex.steps !== undefined && (r.asRun.steps !== ex.steps || r.isRun.steps !== ex.steps)) {
    d.push({ field: "steps", expected: ex.steps, found: { as: r.asRun.steps, is: r.isRun.steps } });
  }
  if (ex.failures !== undefined && r.all !== null) {
    const all = r.all;
    const entry = (f: { path?: (string | number)[]; code?: string }, x: Diagnostic) =>
      f.code !== undefined ? x.path === undefined && x.code === f.code : x.path !== undefined && JSON.stringify(f.path) === JSON.stringify(x.path);
    const same = all.length === ex.failures.length && ex.failures.every((f, i) => entry(f, all[i]) && (f.message === undefined || f.message === all[i].message));
    if (!same) d.push({ field: "failures", expected: ex.failures, found: all.map(failureEntry) });
  }
  return d.length === 0 ? v("pass") : v("fail", { differences: d });
}

/** The report of the analysis of a case's text, or its parse failure (f02 3, 4.2). */
export function analysisOf(c: Case): { ok: true; report: Analysis; source: Source } | { ok: false; diagnostics: Diagnostic[]; source: Source } {
  const lim = c.limits?.source;
  if (lim !== undefined && (!Number.isInteger(lim) || lim < 0 || lim > SOURCE_LIMIT)) {
    return { ok: false, diagnostics: [], source: new Source("") };
  }
  const sourceLimit = lim ?? SOURCE_LIMIT;
  if (c.template !== undefined) {
    const t = parseTemplateText(c.source, sourceLimit);
    if (!t.ok) return t;
    return { ok: true, report: newTemplate(t.template).analyze(c.template), source: t.template.source };
  }
  const p = parse(c.source, sourceLimit);
  if (!p.ok) return p;
  return { ok: true, report: newExpr(p.source, p.program).analyze(), source: p.source };
}

function analysisCase(c: Case, v: (verdict: VerdictKind, extra?: Partial<Verdict>) => Verdict): Verdict {
  const ex = c.expect as { analysis: JsonObject };
  const a = analysisOf(c);
  if (!a.ok) {
    return v("fail", { differences: [{ field: "outcome", expected: "a result", found: describeFailure({ kind: "failure", phase: "parse", diagnostics: a.diagnostics, source: a.source }) }] });
  }
  const found = JSON.parse(a.report.json()) as Record<string, unknown>;
  let same = true;
  for (const [k, want] of Object.entries(ex.analysis)) {
    if (k === "literal") {
      const lit = a.report.literal;
      if (want === false || lit === false) same &&= want === false && lit === false;
      else same &&= plainEqual(lit.value, hostValue((want as JsonObject).value), CLASSIFIER);
    } else same &&= canonicalJson(found[k]) === canonicalJson(want);
  }
  return same ? v("pass") : v("fail", { differences: [{ field: "analysis", expected: ex.analysis, found }] });
}

/** JSON text with the keys of every object sorted: the keys of a JSON object have no order. */
function canonicalJson(v: unknown): string {
  return JSON.stringify(v, (_k, x: unknown) => {
    if (x === null || typeof x !== "object" || Array.isArray(x)) return x;
    const o = x as Record<string, unknown>;
    return Object.fromEntries(Object.keys(o).sort().map((k) => [k, o[k]]));
  });
}

function finish(c: Case, o: Outcome, unmatched: string[], v: (verdict: VerdictKind, extra?: Partial<Verdict>) => Verdict): Verdict {
  const diffs = compare(c, o);
  if (unmatched.length > 0) diffs.push({ field: "functions", expected: "a row for every call", found: `no row matched a call of ${unmatched.join(", ")}` });
  return diffs.length === 0 ? v("pass") : v("fail", { differences: diffs });
}

/** The binding's JSON text function on a case's value, with the case's text limit (f06 11.2 items 1 and 6): its text, or the code it fails with. */
function jsonOf(c: Case, value: unknown): { text: string | null; code: string | null } {
  try {
    return { text: jsonText(value, { limit: c.jsonLimit }), code: null };
  } catch (e) {
    return { text: null, code: e instanceof RisorError ? e.diagnostics[0].code : null };
  }
}

function compare(c: Case, o: Outcome): Difference[] {
  const ex = c.expect;
  if (ex.kind === "result") {
    if (o.kind !== "result") {
      return [{ field: "outcome", expected: "a result", found: describeFailure(o) }];
    }
    const d: Difference[] = [];
    if (ex.description !== undefined) {
      // f01 7.2: compared as JSON data.
      const found = CURRENT_ENV?.describe();
      if (found === undefined || !plainEqual(found, hostValue(ex.description.value), CLASSIFIER)) {
        d.push({ field: "description", expected: ex.description.value, found });
      }
    }
    if (ex.type !== undefined) {
      let same = false;
      try {
        // f17 12.6 item 5: a name that is no opaque type of the case is an atom, compared by its spelling.
        const atoms = new Map<string, Ref>();
        same = o.type != null && CURRENT_ENV !== null && typeEqual(envTypeOfText(CURRENT_ENV, ex.type, atoms), envTypeOfText(CURRENT_ENV, o.type, atoms));
      } catch {
        same = false;
      }
      if (!same) d.push({ field: "type", expected: ex.type, found: o.type });
    }
    if (ex.schema !== undefined) {
      const r = schemaLaw(o.checked, ex.schema.value);
      if (!r.ok) d.push({ field: "schema", expected: ex.schema.value, found: r.found });
    }
    if (ex.entries !== undefined) {
      const got = o.entries ?? [];
      const typeMatches = (wantText: string, foundType: HostType | null): boolean => {
        if (foundType === null || CURRENT_ENV === null) return false;
        try {
          const atoms = new Map<string, Ref>();
          return typeEqual(envTypeOfText(CURRENT_ENV, wantText, atoms), envTypeOfText(CURRENT_ENV, foundType.toString(), atoms));
        } catch {
          return false;
        }
      };
      let same = got.length === ex.entries.length;
      if (same) {
        for (let i = 0; i < ex.entries.length; i++) {
          const w = ex.entries[i];
          const g = got[i];
          if (w.name !== g.name) { same = false; break; }
          if (w.doc !== undefined && w.doc !== g.doc) { same = false; break; }
          if (w.params !== undefined) {
            if (g.params.length !== w.params.length) { same = false; break; }
            for (let j = 0; j < w.params.length; j++) {
              const wp = w.params[j];
              const gp = g.params[j];
              if (wp.name !== gp.name || wp.optional !== gp.optional || (wp.doc !== undefined && wp.doc !== gp.doc) || !typeMatches(wp.type, gp.type)) {
                same = false;
                break;
              }
            }
            if (!same) break;
          }
          if (w.input !== undefined) {
            if (w.input === null ? g.inputType !== null : !typeMatches(w.input, g.inputType)) { same = false; break; }
          }
          if (w.inputSchema !== undefined) {
            if (g.inputType === null) {
              if (w.inputSchema.value !== null) { same = false; break; }
            } else {
              const r = schemaLaw(g.inputType, w.inputSchema.value);
              if (!r.ok) { same = false; break; }
            }
          }
          if (w.result !== undefined && !typeMatches(w.result, g.resultType)) { same = false; break; }
        }
      }
      if (!same) {
        const foundEntries = got.map((g) => ({
          name: g.name,
          doc: g.doc,
          params: g.params.map((p) => ({ name: p.name, type: p.type.toString(), doc: p.doc, optional: p.optional })),
          input: g.inputType?.toString() ?? null,
          inputSchema: g.inputType === null ? null : schemaFound(g.inputType).found,
          result: g.resultType?.toString() ?? null,
        }));
        d.push({ field: "entries", expected: ex.entries, found: foundEntries });
      }
    }
    if (ex.sites !== undefined) {
      const found = o.sites ?? [];
      const same = found.length === ex.sites.length && ex.sites.every((x, i) => x.class === found[i].class && x.span.every((n, j) => n === found[i].span[j]));
      if (!same) d.push({ field: "sites", expected: ex.sites, found });
    }
    if (ex.value !== undefined && !plainEqual(o.value, hostValue(ex.value.value), CLASSIFIER)) {
      // f09 6.2 item 4: a value too large to write is not walked.
      d.push({ field: "value", expected: ex.value.value, found: valueFormFits(o.value, CLASSIFIER, opaqueOf, textLimit(c)) ? show(o.value) : TOO_LARGE });
    }
    if (ex.json !== undefined || ex.jsonFails !== undefined) {
      // f06 11.2: the binding's JSON text of the value, with the case's text
      // limit, code point by code point; or, for `jsonFails`, its failure's
      // code (item 7). The value of such a case is given to the JSON text
      // function and to nothing else (item 8).
      const r = jsonOf(c, o.value);
      if (ex.json !== undefined && r.text !== ex.json) d.push({ field: "json", expected: ex.json, found: r.text ?? { jsonFails: r.code } });
      if (ex.jsonFails !== undefined && r.code !== ex.jsonFails) d.push({ field: "json", expected: { jsonFails: ex.jsonFails }, found: r.text ?? { jsonFails: r.code } });
    }
        if (ex.truthy !== undefined && truthy(o.value, CLASSIFIER) !== ex.truthy) d.push({ field: "truthy", expected: ex.truthy, found: !ex.truthy });
    if (ex.steps !== undefined && o.usage?.steps !== ex.steps) d.push({ field: "steps", expected: ex.steps, found: o.usage?.steps });
    if (ex.allocated !== undefined && o.usage?.allocated !== ex.allocated) d.push({ field: "allocated", expected: ex.allocated, found: o.usage?.allocated });
    return d;
  }
  if (ex.kind === "conform") return [{ field: "outcome", expected: "a conform result", found: "a case with a program" }];
  if (ex.kind !== "failure") return [{ field: "outcome", expected: "another kind of case", found: "a case with a program" }];
  if (o.kind !== "failure" || o.phase !== ex.phase) {
    return [{ field: "outcome", expected: `failure of phase ${ex.phase}`, found: o.kind === "result" ? "a result" : describeFailure(o) }];
  }
  const found = o.diagnostics.map((d) => foundDiag(d, o.source));
  let ok: boolean;
  if (ex.phase === "parse") {
    ok = ex.diagnostics.length <= found.length && ex.diagnostics.every((e, i) => diagMatches(e, found[i]));
  } else if (ex.phase === "declare") {
    // 03-host 3.10.7 item 6: a name error may come with errors in type text
    // that are not specified, so further reported ones are not compared for it.
    const nameError = ex.diagnostics.length > 0 && DECLARE_NAME_CODES.has(ex.diagnostics[0].code);
    ok = (nameError ? ex.diagnostics.length <= found.length : ex.diagnostics.length === found.length) && matchUnordered(ex.diagnostics, found);
  } else {
    ok = ex.diagnostics.length === found.length && ex.diagnostics.every((e, i) => diagMatches(e, found[i]));
  }
  const d: Difference[] = ok ? [] : [{ field: "diagnostics", expected: ex.diagnostics, found: shownDiags(c, ex.diagnostics, found) }];
  if (ex.rendered !== undefined) {
    // f08 7.3: parse renders its first diagnostic; check the whole list; run its one.
    const list = ex.phase === "parse" ? o.diagnostics.slice(0, 1) : o.diagnostics;
    const rd = compareRenderings(ex.rendered, list.map((x) => renderable(x, o.source)), renderSource(o));
    if (rd.length > 0) {
      const found: { [k: string]: Json } = Object.create(null);
      const ds = list.map((x) => renderable(x, o.source));
      if (ex.rendered.line !== undefined) found.line = renderLine(ds);
      if (ex.rendered.detail !== undefined) found.detail = renderDetail(ds, renderSource(o));
      if (ex.rendered.json !== undefined) found.json = renderJSON(ds, CLASSIFIER);
      d.push({ field: "rendered", expected: ex.rendered, found });
    }
  }
  if (ex.phase === "run" && !found.some((f) => LIMIT_CODES.has(f.code))) {
    if (ex.steps !== undefined && o.usage?.steps !== ex.steps) d.push({ field: "steps", expected: ex.steps, found: o.usage?.steps });
    if (ex.allocated !== undefined && o.usage?.allocated !== ex.allocated) d.push({ field: "allocated", expected: ex.allocated, found: o.usage?.allocated });
  }
  return d;
}

/**
 * The found diagnostics of a difference, for debugging: with the data of
 * `failed` only when an expected diagnostic states `data`, and not walked past
 * the case's text limit (f09 6.2 item 4).
 */
function shownDiags(c: Case, expected: ExpectDiagnostic[], found: FoundDiag[]): FoundDiag[] {
  if (!expected.some((e) => e.data !== undefined)) return found;
  return found.map((f) => (f.code !== "failed" ? f : { ...f, data: valueFormFits(f.rawData, CLASSIFIER, opaqueOf, textLimit(c)) ? show(f.rawData) : TOO_LARGE }));
}

/** Opaque values of a case are OpaqueRef objects: classified by this test. */
const CLASSIFIER_TESTS: [string, (v: unknown) => boolean][] = [];
import { Classifier as ClassifierClass } from "../value/value.ts";
export const CLASSIFIER: ClassifierClass = new (class extends ClassifierClass {
  override opaqueName(v: unknown): string | null {
    return v instanceof OpaqueRef ? v.type : super.opaqueName(v);
  }
  override kind(v: unknown) {
    return v instanceof OpaqueRef ? ("opaque" as const) : super.kind(v);
  }
})(CLASSIFIER_TESTS);

/** A value as JSON, for a report. */
export function show(v: unknown, depth = 0): unknown {
  if (depth > 50) return "...";
  if (v instanceof OpaqueRef) return { $opaque: { type: v.type, id: v.id } };
  if (Array.isArray(v)) return v.map((x) => show(x, depth + 1));
  if (v instanceof Map) return Object.fromEntries([...v].map(([k, x]) => [k, show(x, depth + 1)]));
  if (typeof v === "object" && v !== null) return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, show(x, depth + 1)]));
  return v;
}

function describeFailure(o: Outcome): string {
  if (o.kind !== "failure") return "a result";
  const d = o.diagnostics[0];
  const span = d.span !== undefined && o.source !== undefined ? ` at ${JSON.stringify(o.source.lineSpan(d.span))}` : "";
  return `failure of phase ${o.phase}: ${d.code}${span} (${d.message})`;
}

/** Whether `class` is compared for every code (03 3.10.7 item 8). */
let RUN_CHECKED = true;
/** The environment of the case being judged, to read its expected `type`. */
let CURRENT_ENV: Env | null = null;

const CHECK_DEPENDENT: ReadonlySet<string> = new Set(["null-operand", "wrong-kind", "missing-field", "no-match", "not-conforming", "function-error"]);

interface FoundDiag {
  trace?: { span: [number, number, number, number]; name: string; index: number | null }[];
  class?: string;
  /** A debugging form of the data, made only for a difference that shows it (`shownDiags`). */
  data?: unknown;
  /** The data of `failed`, as the run gave it. Not enumerable: never walked to show a diagnostic. */
  rawData?: unknown;
  code: string;
  span?: [number, number, number, number];
  message: string;
  path?: (string | number)[];
}

function foundDiag(d: Diagnostic, source?: Source): FoundDiag {
  const f: FoundDiag = { code: d.code, message: d.message };
  if (d.span !== undefined && source !== undefined) f.span = source.lineSpan(d.span);
  if (d.path !== undefined) f.path = d.path;
  if (d.class !== undefined) f.class = d.class;
  // The data is a value of the run: it is compared, when a case states it, and walked for nothing else.
  if (d.code === "failed") Object.defineProperty(f, "rawData", { value: d.data, enumerable: false });
  if (d.trace !== undefined && source !== undefined) f.trace = d.trace.map((t) => ({ span: source.lineSpan(t.span), name: t.name, index: t.index }));
  return f;
}

/** A diagnostic as the renderings read it (f08 5). */
function renderable(d: Diagnostic, source?: Source): RenderDiagnostic {
  const r: RenderDiagnostic = { phase: d.phase, code: d.code, message: d.message };
  if (d.class !== undefined) r.class = d.class;
  if (d.span !== undefined && source !== undefined) r.span = source.lineSpan(d.span);
  if (d.path !== undefined) r.path = d.path;
  if (d.code === "failed") r.data = d.data;
  if (d.phase === "run") r.trace = (d.trace ?? []).map((t) => ({ span: source!.lineSpan(t.span), name: t.name, index: t.index }));
  // Package F19: a cause that is a Risor diagnostic (f19 5.2).
  const cause = (d as { cause?: unknown }).cause;
  if (isRisorDiagnostic(cause)) r.cause = renderForm(cause);
  return r;
}

/** The text a case's diagnostics are rendered with: the source, or the template text (f08 7.3 item 3). */
function renderSource(o: Outcome): string | null {
  return o.kind === "failure" && o.source !== undefined ? o.source.slice(0, o.source.length) : null;
}

function diagMatches(e: ExpectDiagnostic, f: FoundDiag | undefined): boolean {
  if (f === undefined) return false;
  if (e.code !== f.code) return false;
  // 03 3.10.7 item 8: `class` is compared, except for the five codes whose class
  // depends on the check, since this runner does not check.
  if (e.class !== undefined && (RUN_CHECKED || !CHECK_DEPENDENT.has(e.code)) && e.class !== f.class) return false;
  // f10 10.2 item 5: "span": null says the diagnostic has no span.
  if (e.span === null) {
    if (f.span !== undefined) return false;
  } else if (e.span !== undefined && !LIMIT_CODES.has(e.code)) {
    if (f.span === undefined || e.span.some((n, i) => n !== f.span![i])) return false;
  }
  if (e.message !== undefined && e.message !== f.message) return false;
  if (e.data !== undefined && !plainEqual(f.rawData, hostValue(e.data.value), CLASSIFIER)) return false;
  // f08 7.2: the trace, entry by entry; not for a limit code.
  if (e.trace !== undefined && !LIMIT_CODES.has(e.code)) {
    const t = f.trace ?? [];
    if (t.length !== e.trace.length) return false;
    for (let i = 0; i < t.length; i++) {
      const x = e.trace[i];
      if (x.name !== t[i].name || x.index !== t[i].index || x.span.some((n, j) => n !== t[i].span[j])) return false;
    }
  }
  if (e.path !== undefined) {
    if (f.path === undefined || f.path.length !== e.path.length || e.path.some((s, i) => s !== f.path![i])) return false;
  }
  return true;
}

/** The declare codes of a refused name (03-host 3.3.4 item 4). */
const DECLARE_NAME_CODES = new Set(["reserved-namespace", "bad-name", "name-clash"]);

function matchUnordered(es: ExpectDiagnostic[], fs: FoundDiag[]): boolean {
  const used = new Array<boolean>(fs.length).fill(false);
  const go = (k: number): boolean => {
    if (k === es.length) return true;
    for (let j = 0; j < fs.length; j++) {
      if (!used[j] && diagMatches(es[k], fs[j])) {
        used[j] = true;
        if (go(k + 1)) return true;
        used[j] = false;
      }
    }
    return false;
  };
  return go(0);
}

// ---- files and directories -------------------------------------------------

/**
 * Run a case file. A catalog file (`library.json`, `messages.json`: a list of
 * records that each hold `cases`) runs each record's cases as one headerless
 * list (03 3.10.1 item 3).
 */
export function runFile(path: string, opts: RunnerOptions): Verdict[] {
  const file = basename(path);
  let json: Json;
  try {
    json = readJson(readFileSync(path, "utf8"));
  } catch (e) {
    if (e instanceof JsonError || (e as NodeJS.ErrnoException).code !== undefined) {
      return [{ file, name: "(file)", verdict: "invalid", reason: (e as Error).message }];
    }
    throw e;
  }
  if (Array.isArray(json) && json.length > 0 && json.every((r) => isObject(r) && !("expect" in r)) && json.some((r) => isObject(r) && "cases" in r)) {
    // f08 7.8 item 2: every case of messages-check.json is run once, checked.
    if (basename(path) === "messages-check.json") opts = { ...opts, checkOnly: true };
    // f16 8 item 3: the cases of messages-entry-points.json run checked, with the static codes of f16 3.1 item 11.
    if (basename(path) === "messages-entry-points.json") opts = { ...opts, checkOnly: true, staticCodes: ENTRY_POINTS_STATIC };
    // f17 8 item 5: the cases of messages-recursion.json run checked, with the static codes of suite/recursion/.
    if (basename(path) === "messages-recursion.json") opts = { ...opts, checkOnly: true, staticCodes: RECURSION_STATIC };
    // f19 6 item 1: the cases of messages-feedback.json run checked.
    if (basename(path) === "messages-feedback.json") opts = { ...opts, checkOnly: true };
    const out: Verdict[] = [];
    for (const r of json as { [k: string]: Json }[]) {
      if (!("cases" in r)) continue;
      const label = typeof r.name === "string" ? r.name : typeof r.code === "string" ? r.code : "?";
      out.push(...verdictsOf(validateCaseFile(r.cases, join(path, "..")), `${file} ${label}`, opts));
    }
    return out;
  }
  // 03 3.11: a file `until-fNN-` is not run when this implementation offers package NN.
  const until = /^until-f(\d\d)-/.exec(basename(path));
  if (until !== null && OFFERED_PACKAGES.has(Number(until[1]))) return [];
  // f01 7.3 item 1: every case of suite/host-types/ is run checked, once.
  // 03 3.11: in a package directory, a file ending `-check.json` is run checked, once.
  const dir = basename(dirname(path));
  const packageDir = basename(dirname(dirname(path))) === "suite" && dir !== "core-run" && dir !== "core-check";
  const checkOnly = opts.checkOnly ?? (["core-check", "host-types"].includes(dir) || (packageDir && basename(path).endsWith("-check.json")));
  const staticCodes = staticCodesOf(dir);
  // f02 4.7: suite/templates/ runs as suite/core-run/ does; an analysis case runs once.
  return verdictsOf(loadCaseFile(path), file, { ...opts, checkOnly, staticCodes });
}

function verdictsOf(cf: CaseFile, file: string, opts: RunnerOptions): Verdict[] {
  if (!cf.ok) {
    const names = cf.names.length > 0 ? cf.names : ["(file)"];
    return names.map((name) => ({ file, name, verdict: "invalid" as const, reason: cf.error }));
  }
  return cf.cases.map((c) => runCase(c, file, opts));
}

/** The packages this implementation offers: F1 to F14, F16 as far as slice D3 (f16 1.4, 11), F17 (f17 1.4), and F19. */
export const OFFERED_PACKAGES: ReadonlySet<number> = new Set([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 16, 17, 19]);

/** Every `.json` file under a directory, in sorted order. */
export function caseFiles(dir: string): string[] {
  const out: string[] = [];
  const walk = (d: string) => {
    for (const name of readdirSync(d).sort()) {
      const p = join(d, name);
      if (statSync(p).isDirectory()) walk(p);
      else if (name.endsWith(".json")) out.push(p);
    }
  };
  walk(dir);
  return out;
}

/** The library function names from a `library.json`. */
export function libraryFunctionNames(libraryJson: string): Set<string> {
  const json = readJson(readFileSync(libraryJson, "utf8"));
  const names = new Set<string>();
  if (Array.isArray(json)) {
    for (const e of json) {
      if (isObject(e) && typeof e.name === "string" && (e.receiver === undefined || e.receiver === null)) names.add(e.name);
    }
  }
  return names;
}

export function countVerdicts(vs: Verdict[]): Record<VerdictKind, number> {
  const n: Record<VerdictKind, number> = { pass: 0, fail: 0, skip: 0, invalid: 0 };
  for (const v of vs) n[v.verdict]++;
  return n;
}

/** Whether the outcome has the shape of the old `expect`: both results, or both failures of one phase (f09 4.4). */
function sameShape(c: Case, o: Outcome): boolean {
  if (c.rawExpect === undefined) return false;
  const ex = c.expect;
  if (ex.kind === "result") return o.kind === "result";
  if (ex.kind === "failure") return o.kind === "failure" && o.phase === ex.phase;
  return false;
}

/**
 * A value of the run as case-file data, or why it cannot be written (f09 4.3):
 * `large` when the size of its JSON form passes `limit` units (6.2 item 4),
 * found before any of it is copied; otherwise it holds a map keyed `$opaque`.
 */
function writable(v: unknown, limit: number): { ok: true; data: Json } | { ok: false; large: boolean } {
  if (!valueFormFits(v, CLASSIFIER, opaqueOf, limit)) return { ok: false, large: true };
  const w = valueData(v, CLASSIFIER, opaqueOf);
  return w.ok ? w : { ok: false, large: false };
}

/** The `expect` update mode writes for a case, or null when it writes none (f09 4.3, 4.4). */
function updatedExpect(c: Case, o: Outcome, checked: boolean, env: Env | null): Json | null {
  const raw = c.rawExpect;
  const limit = textLimit(c);
  if (o.kind === "failure" && o.phase === "declare") {
    if (!(isObject(raw) && raw.phase === "declare")) return null;
    if (o.diagnostics.length > 1) return null;
  }
  if (!sameShape(c, o)) {
    // f09 4.3: a new `expect` that would hold a value too large to write, or a map keyed `$opaque`, is not written.
    if (o.kind === "result" && o.ran && !writable(o.value, limit).ok) return null;
    const whole = outcomeWhole(o, checked, limit);
    if (o.kind === "failure" && holdsLarge((whole as JsonObject).diagnostics as Json[])) return null;
    return whole;
  }
  const out: { [k: string]: Json } = Object.create(null);
  if (o.kind === "result") {
    for (const k of Object.keys(raw as JsonObject)) {
      switch (k) {
        case "type":
          if (o.type != null) out.type = o.type;
          break;
        case "sites":
          out.sites = (o.sites ?? []).map((x) => ({ class: x.class, span: x.span })) as Json;
          break;
        case "schema": {
          // f16 11.8: made anew from the checked type; a case whose law fails is not updated.
          const r = schemaFound(o.checked);
          if (r.law !== null) return null;
          out.schema = r.found;
          break;
        }
        case "value": {
          if (!o.ran) break;
          const w = writable(o.value, limit);
          if (!w.ok) return null;
          out.value = w.data;
          break;
        }
        case "truthy":
          if (o.ran) out.truthy = truthy(o.value, CLASSIFIER);
          break;
        case "steps":
        case "allocated":
          if (o.usage !== undefined) out[k] = o.usage[k];
          break;
        case "json":
        case "jsonFails":
          // f09 4.4: an old `expect` with either gets the one the outcome has:
          // `json` with the text the function gives, `jsonFails` with the code it fails with.
          if (o.ran) {
            const r = jsonOf(c, o.value);
            if (r.text !== null) out.json = r.text;
            else if (r.code !== null) out.jsonFails = r.code;
            else return null;
          }
          break;
        case "description": {
          const d = env?.describe();
          if (d === undefined) return null;
          // The description is the environment's, not a value of the run.
          const w = valueData(d, CLASSIFIER, opaqueOf);
          if (!w.ok) return null;
          out.description = w.data;
          break;
        }
        default:
          // A field update mode does not make (analysis) is kept as written.
          out[k] = (raw as JsonObject)[k];
      }
    }
    // f06 11.2: `jsonFails` beside `value` makes the file invalid, so such an `expect` is not written.
    if ("jsonFails" in out && "value" in out) return null;
    return out;
  }
  out.phase = o.phase;
  const diags = diagsData(o, expectedColumns(c), limit);
  // f09 4.3: a `data` too large to write is not written.
  if (holdsLarge(diags)) return null;
  out.diagnostics = diags;
  const limitCode = o.diagnostics.some((d) => LIMIT_CODES.has(d.code));
  if (isObject(raw) && !limitCode && o.usage !== undefined) {
    if ("steps" in raw) out.steps = o.usage.steps;
    if ("allocated" in raw) out.allocated = o.usage.allocated;
  }
  const rr = rawField(c, "rendered");
  if (isObject(rr) && !limitCode) {
    const list = o.phase === "parse" ? o.diagnostics.slice(0, 1) : o.diagnostics;
    const ds = list.map((x) => renderable(x, o.source));
    const r: { [k: string]: Json } = Object.create(null);
    if ("line" in rr) r.line = renderLine(ds);
    if ("detail" in rr) r.detail = renderDetail(ds, renderSource(o));
    if ("json" in rr) r.json = renderJSON(ds, CLASSIFIER);
    out.rendered = r;
  }
  return out;
}

/** The `expect` update mode writes for a conform case, or null when its three ways disagree (f09 4.3, 4.4). */
function conformExpect(c: Case, r: ConformRun): Json | null {
  if (r.ok === "limit") {
    // f04 9.3 item 6: the function's steps-exceeded, written as the failure a conform case may expect.
    // With max, ConformAll must give that one diagnostic; otherwise the ways disagree.
    if (r.all !== null && (r.all.length !== 1 || r.all[0].code !== "steps-exceeded")) return null;
    return { phase: "run", diagnostics: [{ code: r.diagnostic.code, message: r.diagnostic.message }] };
  }
  if (r.ok !== true) return null;
  const asOk = r.asRun.ok && plainEqual(r.asRun.value, r.value, CLASSIFIER);
  const isOk = r.isRun.ok && r.isRun.value === true;
  const fnOk = r.fn === null;
  const asDiag = r.asRun.ok ? null : r.asRun.diagnostic;
  const agree = asOk === isOk && isOk === fnOk && r.isRun.ok && (asOk || asDiag?.code === "not-conforming") && r.asRun.steps === r.isRun.steps;
  if (!agree) return null;
  const raw = c.rawExpect;
  const same = isObject(raw) && "conforms" in raw;
  const out: { [k: string]: Json } = Object.create(null);
  const has = (k: string) => !same || (raw as JsonObject)[k] !== undefined;
  out.conforms = fnOk;
  if (!fnOk && has("path")) out.path = r.fn!.path as Json;
  if (!fnOk && has("message")) out.message = r.fn!.message;
  if (has("steps")) out.steps = r.asRun.steps;
  if (same && "failures" in raw && r.all !== null) {
    out.failures = r.all.map(failureEntry);
  }
  return out;
}

/** The inner file of a runner case, read in the directory of the file that holds it (f09 3.2). */
function innerFile(c: Case): CaseFile {
  const dir = c.dir ?? ".";
  const opts = { noExpect: c.update === true && c.program !== true };
  if (typeof c.runner === "string") {
    if (c.program === true) return programCaseFile(c.runner, dir);
    let json: Json;
    try {
      json = readJson(c.runner);
    } catch (e) {
      if (e instanceof JsonError) return { ok: false, error: `not JSON: ${e.message}`, names: [] };
      throw e;
    }
    return validateCaseFile(json, dir, opts);
  }
  return validateCaseFile(c.runner!, dir, opts);
}

/** The update status of a case and its verdict (f09 4.3). */
export function updateStatus(v: Verdict): string {
  if (v.verdict === "skip" || v.verdict === "invalid" || v.verdict === "pass") return v.verdict;
  return v.newExpect === null || v.newExpect === undefined ? "fail" : "updated";
}

/** Run the cases of a file, with the verdicts and the update statuses (f09 3, 4). */
export function runCases(cf: Extract<CaseFile, { ok: true }>, file: string, opts: RunnerOptions, fileIsArray = false): { verdicts: Verdict[]; statuses: string[] } {
  const verdicts = cf.cases.map((x) => runCase(x, file, opts));
  for (const v of verdicts) if (v.newExpect !== undefined && v.newExpect !== null && tooDeep(fileIsArray, v.newExpect)) v.newExpect = null;
  const statuses = verdicts.map((v, i) => (opts.update === true && cf.cases[i].runner === undefined && cf.cases[i].render === undefined ? updateStatus(v) : v.verdict));
  return { verdicts, statuses };
}

/** The verdict of a case of a runner case's inner file, as 3.4 writes it. */
export interface RunnerEntry {
  name: string;
  status: string;
  differs?: string[];
  fixture?: (string | number)[];
  message?: string;
}

/** What a runner case finds (f09 3.3): its inner file is invalid, or the verdicts, the report and the text. */
export type RunnerResult = { invalid: true; reason: string } | { invalid: false; verdicts: RunnerEntry[]; report: string; text: string | null };

/** Run the inner file of a runner case (f09 3.2). */
export function runnerResult(c: Case, opts: RunnerOptions = {}): RunnerResult {
  const cf = innerFile(c);
  if (!cf.ok) return { invalid: true, reason: cf.error };
  // f09 5.4 item 1: a program case file is run as in an ordinary run, even in update mode.
  const inner: RunnerOptions = { update: c.update === true && c.program !== true };
  const isArray = typeof c.runner === "string" ? c.runner.trimStart().startsWith("[") : Array.isArray(c.runner);
  const { verdicts, statuses } = runCases(cf, "", inner, isArray);
  const entries = verdicts.map((x, i): RunnerEntry => {
    const e: RunnerEntry = { name: x.name, status: statuses[i] };
    if (statuses[i] === "fail") e.differs = (x.differences ?? []).map((y) => y.field);
    if (statuses[i] === "invalid" && x.fixture !== undefined) {
      e.fixture = x.fixture;
      e.message = x.message;
    }
    return e;
  });
  const report = verdicts.map((x, i) => reportLines(x, statuses[i])).join("");
  const text = typeof c.runner === "string" ? (inner.update === true ? updatedText(c.runner, cf, verdicts, statuses) : null) ?? c.runner : null;
  return { invalid: false, verdicts: entries, report, text };
}

/** A runner case (f09 3): its inner file's verdicts, report and updated text against what it expects. */
function runnerCase(c: Case, v: (verdict: VerdictKind, extra?: Partial<Verdict>) => Verdict, opts: RunnerOptions): Verdict {
  const ex = c.expect as Extract<Case["expect"], { kind: "runner" }>;
  const r = runnerResult(c, opts);
  if (r.invalid) {
    return ex.invalid === true ? v("pass") : v("fail", { differences: [{ field: "invalid", expected: false, found: r.reason, e: "false", f: "true" }] });
  }
  if (ex.invalid === true) return v("fail", { differences: [{ field: "invalid", expected: true, found: false, e: "true", f: "false" }] });
  const d: Difference[] = [];
  const want = ex.verdicts ?? [];
  const got = r.verdicts;
  const same =
    got.length === want.length &&
    want.every((w, i) => {
      const g = got[i];
      if (w.name !== g.name || w.status !== g.status) return false;
      if (w.differs !== undefined && JSON.stringify(w.differs) !== JSON.stringify(g.differs ?? [])) return false;
      if (w.fixture !== undefined && JSON.stringify(w.fixture) !== JSON.stringify(g.fixture)) return false;
      if (w.message !== undefined && w.message !== g.message) return false;
      return true;
    });
  if (!same) d.push({ field: "verdicts", expected: want, found: got });
  if (ex.report !== undefined && r.report !== ex.report) d.push({ field: "report", expected: ex.report, found: r.report });
  if (ex.text !== undefined && r.text !== ex.text) d.push({ field: "text", expected: ex.text, found: r.text });
  return d.length === 0 ? v("pass") : v("fail", { differences: d });
}

/** A JSON value of a text, with the offsets of its first and last code units (end exclusive). */
interface Spot {
  start: number;
  end: number;
  members?: { key: string; value: Spot }[];
  elements?: Spot[];
}

/** Scan JSON text that has been read already, keeping where each value stands (f09 4.5). */
function scanJson(text: string): Spot {
  let i = 0;
  const ws = () => {
    while (i < text.length && " \t\n\r".includes(text[i])) i++;
  };
  const str = (): string => {
    const start = i;
    i++;
    while (text[i] !== '"') i += text[i] === "\\" ? 2 : 1;
    i++;
    return JSON.parse(text.slice(start, i)) as string;
  };
  const value = (): Spot => {
    ws();
    const start = i;
    const ch = text[i];
    if (ch === "{") {
      i++;
      const members: { key: string; value: Spot }[] = [];
      ws();
      if (text[i] === "}") i++;
      else {
        for (;;) {
          ws();
          const key = str();
          ws();
          i++; // :
          members.push({ key, value: value() });
          ws();
          if (text[i++] === "}") break;
        }
      }
      return { start, end: i, members };
    }
    if (ch === "[") {
      i++;
      const elements: Spot[] = [];
      ws();
      if (text[i] === "]") i++;
      else {
        for (;;) {
          elements.push(value());
          ws();
          if (text[i++] === "]") break;
        }
      }
      return { start, end: i, elements };
    }
    if (ch === '"') {
      str();
      return { start, end: i };
    }
    while (i < text.length && !" \t\n\r,]}".includes(text[i])) i++;
    return { start, end: i };
  };
  return value();
}

/** The case objects of a scanned file, in order: the elements of an array, or of the member `cases`. */
function caseSpots(root: Spot): { spots: Spot[]; depth: number } {
  if (root.elements !== undefined) return { spots: root.elements, depth: 2 };
  const cases = root.members?.find((m) => m.key === "cases")?.value;
  return { spots: cases?.elements ?? [], depth: 3 };
}

/** The nesting of data: 0 for a scalar, one more for each array or object around the deepest. */
function nesting(v: Json): number {
  let max = 0;
  const stack: [Json, number][] = [[v, 0]];
  while (stack.length > 0) {
    const [cur, d] = stack.pop()!;
    if (Array.isArray(cur)) {
      const next = d + 1;
      if (next > max) max = next;
      for (let i = 0; i < cur.length; i++) {
        const el = cur[i];
        if (typeof el === "object" && el !== null) stack.push([el, next]);
      }
    } else if (isObject(cur)) {
      const next = d + 1;
      if (next > max) max = next;
      for (const k in cur) {
        const el = cur[k];
        if (typeof el === "object" && el !== null) stack.push([el, next]);
      }
    }
  }
  return max;
}

/** f09 4.3: a new `expect` that would nest the file deeper than 03 3.10.1 item 4 allows is not written. */
export function tooDeep(fileIsArray: boolean, e: Json): boolean {
  return (fileIsArray ? 2 : 3) + nesting(e) > 1024;
}

/** The text of a file after update mode, or null when nothing is written (f09 4.5). */
export function updatedText(text: string, _cf: Extract<CaseFile, { ok: true }> | null, verdicts: Verdict[], statuses: string[]): string | null {
  if (!statuses.includes("updated")) return null;
  const { spots } = caseSpots(scanJson(text));
  const edits: { at: number; end: number; text: string }[] = [];
  statuses.forEach((st, k) => {
    if (st !== "updated") return;
    const spot = spots[k];
    const form = jsonForm(verdicts[k].newExpect as Json);
    const member = spot.members!.find((m) => m.key === "expect");
    if (member !== undefined) edits.push({ at: member.value.start, end: member.value.end, text: form });
    else {
      // After the last member in the order of the text.
      const last = spot.members![spot.members!.length - 1].value;
      edits.push({ at: last.end, end: last.end, text: `, "expect": ${form}` });
    }
  });
  edits.sort((a, b) => b.at - a.at);
  let out = text;
  for (const e of edits) out = out.slice(0, e.at) + e.text + out.slice(e.end);
  return out;
}

/** A program case file (f09 5.2): parse, check in the default environment, run, then read the value as JSON. */
export function programCaseFile(text: string, dir: string, readOpts?: ReadOptions): CaseFile {
  const bad = (error: string): CaseFile => ({ ok: false, error, names: [] });
  const env = buildEnv({ limits: { deadlineMs: null } });
  const compiled = tryCompile(env, text, { check: true });
  if (!compiled.ok) return bad(`the program does not compile: ${compiled.diagnostics[0].code}: ${compiled.diagnostics[0].message}`);
  const o = execute(compiled.program);
  if (!o.ok) return bad(`the program fails: ${o.diagnostic.code}: ${o.diagnostic.message}`);
  // 5.2 item 4 (R437): bound the value by the JSONText default text limit
  // (1,000,000 units = 64,000,063 UTF-16 code units) and depth 1,024 (03 3.10.1 item 4).
  const cls = envClassifier(env);
  const deepErr = Symbol("too deep");
  const notData = Symbol("not data");
  let notDataKind = "";
  const hooks: JsonHooks = {
    kind: (v) => cls.kind(v),
    opaque: (v) => {
      notDataKind = cls.kind(v);
      throw notData;
    },
    badNumber: () => {
      notDataKind = "number";
      throw notData;
    },
    maxDepth: 1024,
    deep: () => {
      throw deepErr;
    },
  };
  try {
    if (!jsonFits(o.value, hooks, maxWeight(DEFAULT_SIZE_LIMIT))) {
      return bad(`the value exceeds the JSON text limit of ${DEFAULT_SIZE_LIMIT} units`);
    }
  } catch (e) {
    if (e === deepErr) return bad("the value nests deeper than 1,024 levels");
    if (e === notData) return bad(`the value holds a ${notDataKind}, which is not data`);
    throw e;
  }
  // 5.3: from the value to the JSON. A function cannot be data.
  const walk = (x: unknown): Json => {
    x = readHost(x);
    switch (cls.kind(x)) {
      case "null":
        return null;
      case "bool":
        return x as boolean;
      case "number":
        return x as number;
      case "string":
        return x as string;
      case "list":
        return (x as unknown[]).map(walk);
      case "map": {
        const out: JsonObject = Object.create(null);
        const mk = sortedMapKeys(x as object);
        for (let i = 0; i < mk.keys.length; i++) {
          const wf = mk.keys[i];
          const raw = mk.raw === null ? wf : mk.raw[i];
          out[wf] = walk(mapGet(x as object, raw));
        }
        return out;
      }
      default:
        return null;
    }
  };
  return validateCaseFile(walk(o.value), dir, readOpts);
}

// ---- package F12: the tools (f12 7) -------------------------------------------

/** A format, completion or hover case (f12 7.1 to 7.3). */
function toolCase(c: Case, v: (verdict: VerdictKind, extra?: Partial<Verdict>) => Verdict): Verdict {
  const t = c.tool!;
  if (t.kind === "format" || t.kind === "formatTemplate") {
    const d = formatDifferences(c);
    return d.length === 0 ? v("pass") : v("fail", { differences: d });
  }
  const r = assistOutcome(c);
  const ex = c.expect;
  if (!r.ok) {
    const o: Outcome = { kind: "failure", phase: "declare", diagnostics: r.diagnostics };
    const d = ex.kind === "failure" ? compare(c, o) : [{ field: "outcome", expected: t.kind, found: describeFailure(o) }];
    return d.length === 0 ? v("pass") : v("fail", { differences: d });
  }
  if (ex.kind === "failure") return v("fail", { differences: [{ field: "outcome", expected: `failure of phase ${ex.phase}`, found: t.kind }] });
  if (ex.kind === "completion") {
    const got = r.completion!;
    const same =
      JSON.stringify(got.span) === JSON.stringify(ex.span) &&
      got.items.length === ex.items.length &&
      ex.items.every((w, i) => {
        const g = got.items[i];
        return w.label === g.label && w.kind === g.kind && (w.detail === undefined || w.detail === g.detail) && (w.insert === undefined || w.insert === g.insert);
      });
    return same ? v("pass") : v("fail", { differences: [{ field: "completion", expected: { span: ex.span, items: ex.items }, found: got }] });
  }
  if (ex.kind === "hover") {
    const got = r.hover ?? null;
    let same: boolean;
    if (ex.hover === null || got === null) same = ex.hover === got;
    else {
      const w = ex.hover;
      same = Object.entries(w).every(([k, x]) => JSON.stringify(x) === JSON.stringify((got as unknown as Record<string, unknown>)[k]));
    }
    return same ? v("pass") : v("fail", { differences: [{ field: "hover", expected: ex.hover, found: got }] });
  }
  return v("fail", { differences: [{ field: "outcome", expected: "a result of the tools", found: t.kind }] });
}

/** The completion or hover of a case, in its environment (f12 7.2 item 1). */
export function assistOutcome(c: Case): { ok: true; completion?: CompletionResult; hover?: HoverResult | null } | { ok: false; diagnostics: Diagnostic[] } {
  const t = c.tool!;
  const opaque: Record<string, OpaqueType> = {};
  for (const n of c.opaque ?? []) opaque[n] = { test: () => false, methods: {} };
  for (const [key, st] of Object.entries(c.methods ?? {})) {
    const dot = key.indexOf(".");
    const ty = key.slice(0, dot);
    if (opaque[ty] === undefined) opaque[ty] = { test: () => false, methods: {} };
    opaque[ty].methods![key.slice(dot + 1)] = { type: st.type ?? "() => any", call: () => null };
  }
  const functions: Record<string, HostFunction> = {};
  for (const [k, st] of Object.entries(c.functions ?? {})) functions[k] = { type: st.type ?? "() => any", call: () => null };
  applyDocs(c, functions, opaque);
  let env: Env;
  try {
    env = buildEnv({ version: c.version, varRecord: c.env, opaque, opaqueNames: c.opaque ?? [], functions, without: c.removed, groups: c.groups, namedTypes: c.types as NamedType[] | undefined });
    if (c.returns !== undefined && c.returns !== "condition") envDeclaredType(env, c.returns);
  } catch (x) {
    if (!(x instanceof RisorError)) throw x;
    return { ok: false, diagnostics: declared(x) };
  }
  const caret = [...t.text].indexOf("\u2038");
  const text = [...t.text].filter((ch) => ch !== "\u2038").join("");
  const src = new Source(text);
  const pos = src.position(Math.min(caret, src.length));
  // f12 7.2: of limits, completion and hover use source alone.
  const limit = c.limits?.source ?? SOURCE_LIMIT;
  if (t.kind === "complete") return { ok: true, completion: complete(env, text, pos, c.returns, limit) };
  return { ok: true, hover: hover(env, text, pos, c.returns, limit) };
}

/** Whether a source nests deeper than 96 levels, where the idempotent law does not hold (f12 2.2 item 4). */
function nearLimit(text: string, isT: boolean): boolean {
  if (isT) {
    const t = parseTemplateText(text);
    return t.ok && t.template.segments.some((s) => s.kind !== "text" && deepestLevel(s.expr) > 96);
  }
  const p = parse(text);
  return p.ok && deepestLevel(p.program) > 96;
}

/** The differences of a format case (f12 7.1 items 3 to 5). */
function formatDifferences(c: Case): Difference[] {
  const t = c.tool!;
  const isT = t.kind === "formatTemplate";
  const fmt = (s: string, limit = SOURCE_LIMIT) => (isT ? formatTemplate(s, limit) : formatProgram(s, limit));
  // f12 7.1: of limits, the formatter uses source alone. The laws read the formatted text at the default.
  const r = fmt(t.text, c.limits?.source);
  const ex = c.expect;
  const d: Difference[] = [];
  if (!r.ok) {
    const o: Outcome = { kind: "failure", phase: "parse", diagnostics: r.diagnostics, source: isT ? parseTemplateSource(t.text) : new Source(t.text) };
    if (ex.kind === "failure") d.push(...compare(c, o));
    else d.push({ field: "outcome", expected: "a format result", found: describeFailure(o) });
    return d;
  }
  if (ex.kind === "failure") d.push({ field: "outcome", expected: `failure of phase ${ex.phase}`, found: "a format result" });
  else if (ex.kind === "formatted" && ex.formatted !== r.text) d.push({ field: "formatted", expected: ex.formatted, found: r.text });
  // The laws (f12 2.2, 7.1 item 4).
  const again = fmt(r.text);
  if (!again.ok || (again.text !== r.text && !nearLimit(t.text, isT))) d.push({ field: "idempotent", expected: r.text, found: again.ok ? again.text : "a parse failure" });
  if (!sameTree(t.text, r.text, isT)) d.push({ field: "tree", expected: "the tree of the source", found: "another tree" });
  if (c.vars !== undefined && !isT) {
    const a = lawRun(c, t.text);
    const b = lawRun(c, r.text);
    if (a !== b) d.push({ field: "run", expected: a, found: b });
  }
  return d;
}

function parseTemplateSource(text: string): Source {
  return new Source(text, { keepBom: true });
}

/** The outcome of a law run: phase, type, value, code, class, message, steps and units. */
function lawRun(c: Case, text: string): string {
  try {
    const env = buildEnv({ varRecord: c.env });
    const r = tryCompile(env, text);
    if (!r.ok) return JSON.stringify(["compile", r.diagnostics.map((x) => [x.phase, x.code, x.class ?? null, x.message])]);
    const vars = c.vars ?? {};
    const o = execute(r.program, (name) => (Object.prototype.hasOwnProperty.call(vars, name) ? hostValue(vars[name]) : undefined));
    // A value too large to write is not walked: two such runs compare equal in it (f09 6.2 item 4).
    if (o.ok) return JSON.stringify(["value", r.program.checkResult?.type.toString() ?? null, boundedValueForm(o.value, CLASSIFIER, opaqueOf, DEFAULT_SIZE_LIMIT) ?? "large", o.usage.steps, o.usage.allocated]);
    return JSON.stringify(["run", r.program.checkResult?.type.toString() ?? null, o.diagnostic.code, o.diagnostic.class ?? null, o.diagnostic.message, o.usage.steps, o.usage.allocated]);
  } catch (x) {
    if (x instanceof RisorError) return JSON.stringify(["declare", x.diagnostics.map((y) => y.code)]);
    throw x;
  }
}

/** Two texts parse to equal trees (f12 2.2 item 1); for a template, equal segments. */
function sameTree(a: string, b: string, template: boolean): boolean {
  if (template) {
    const x = parseTemplateText(a);
    const y = parseTemplateText(b);
    if (!x.ok || !y.ok) return false;
    const sx = x.template.segments;
    const sy = y.template.segments;
    return sx.length === sy.length && sx.every((s, i) => (s.kind === "text" ? sy[i].kind === "text" && s.value === (sy[i] as { value: string }).value : sy[i].kind === "part" && treeEqual(s.expr, (sy[i] as { expr: unknown }).expr)));
  }
  const x = parse(a);
  const y = parse(b);
  return x.ok && y.ok && treeEqual(x.program, y.program);
}

/** The diagnostics of a RisorError of phase `declare`, which carry no span. */
function declared(x: RisorError): Diagnostic[] {
  return x.diagnostics.map(({ span: _s, trace: _t, ...d }) => d) as Diagnostic[];
}

/** An entry of ConformAll's list as `failures` states it (f08 7.5): a failure by its path, the limit diagnostic by its code. */
function failureEntry(x: Diagnostic): { [k: string]: Json } {
  return x.path === undefined ? { code: x.code, message: x.message } : { path: x.path as Json, message: x.message };
}
