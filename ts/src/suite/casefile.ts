// Case files (03 3.10): reading, the header rule, and validation.

import { readFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import { JsonError, isObject, readJson } from "./json.ts";
import type { Json, JsonObject } from "./json.ts";
import { parseType } from "../types/typetext.ts";
import { COUNT_LIMITS, MAX_DEPTH } from "../host/env.ts";
import { SOURCE_LIMIT } from "../syntax/source.ts";

export type LineSpan = [number, number, number, number];

export interface StubRow {
  args?: Json[];
  /** Present when the row answers with a value. */
  result?: { value: Json };
  /** A string: the text of an error. An object: a Risor diagnostic (3.10.4 item 5). */
  error?: string | StubDiagnostic;
  charge: number;
  allocate: number;
}

/** A stub row's error that is a diagnostic object (03 3.10.4 item 5): a nested run's failure. */
export interface StubDiagnostic {
  code: string;
  message: string;
  /** Package F19: for `failed`, the object's `data`, or null when it has none (f19 5.3). */
  data?: Json;
}

export interface Stub {
  type?: string;
  calls: StubRow[];
}

export interface ExpectDiagnostic {
  code: string;
  class?: string;
  /** Null in a load case: the diagnostic has no span (f10 10.2 item 5). */
  span?: LineSpan | null;
  path?: (string | number)[];
  message?: string;
  data?: { value: Json };
  /** Package F8: the trace of a run failure (f08 7.2). */
  trace?: TraceEntry[];
}

export interface TraceEntry {
  span: LineSpan;
  name: string;
  index: number | null;
}

/** An entry of `verdicts` (f09 3.4). */
export interface RunnerVerdict {
  name: string;
  status: string;
  differs?: string[];
  fixture?: (string | number)[];
  message?: string;
}

/** Package F8: the three renderings (f08 7.3, 7.4). */
export interface Renderings {
  line?: string;
  detail?: string;
  json?: string;
}

/** Package F16 slice D2: expected parameter of an entry point (f16 12.10). */
export interface ExpectEntryParam {
  name: string | null;
  type: string;
  doc?: string | null;
  optional: boolean;
}

/** Package F16 slice D2: expected entry point metadata (f16 12.10). */
export interface ExpectEntry {
  name: string;
  doc?: string | null;
  params?: ExpectEntryParam[];
  input?: string | null;
  inputSchema?: { value: Json };
  result?: string;
}

export type Expect =
  | {
      kind: "result";
      type?: string;
      /** Package F16 slice D3: SchemaOf of the checked type, null for a refusal (f16 11.8). */
      schema?: { value: Json };
      /** Package F16 slice D2: expected Entries of the checked program (f16 12.10). */
      entries?: ExpectEntry[];
      /** Package F1: the description of the case's environment (f01 7.2). */
      description?: { value: Json };
      /** Package F6: the JSON text of the run's value (f06 11.2). */
      json?: string;
      /** Package F6: the code the JSON text function fails with on the run's value (f06 11.2 item 7). */
      jsonFails?: string;
      /** Package F2: the expected report of the analysis (f02 4.2). */
      analysis?: JsonObject;
      sites?: { class: string; span: LineSpan }[];
      value?: { value: Json };
      truthy?: boolean;
      steps?: number;
      allocated?: number;
    }
  | {
      /** Package F4: a conform result (f04 9.2). */
      kind: "conform";
      conforms: boolean;
      path?: (string | number)[];
      message?: string;
      steps?: number;
      /** Package F8: the failures of ConformAll (f08 7.5). */
      failures?: { path?: (string | number)[]; code?: string; message?: string }[];
    }
  | ({ kind: "render" } & Renderings)
  | {
      /** Package F12: a format result (f12 7.1). */
      kind: "formatted";
      formatted: string;
    }
  | {
      /** Package F12: a completion result (f12 7.2). */
      kind: "completion";
      span: LineSpan;
      items: { label: string; kind: string; detail?: string | null; insert?: string }[];
    }
  | {
      /** Package F12: a hover result (f12 7.3). */
      kind: "hover";
      hover: null | { kind: string; span: LineSpan; type?: string | null; signature?: string | null; doc?: string | null; declaration?: LineSpan | null };
    }
  | {
      /** Package F9: the verdicts a runner gives the inner file (f09 3.3). */
      kind: "runner";
      invalid?: true;
      verdicts?: RunnerVerdict[];
      report?: string;
      text?: string;
    }
  | {
      kind: "failure";
      phase: "declare" | "parse" | "check" | "run";
      diagnostics: ExpectDiagnostic[];
      steps?: number;
      allocated?: number;
      /** Package F8 (f08 7.3). */
      rendered?: Renderings;
    };

export interface Case {
  name: string;
  source: string;
  version?: string;
  env?: string;
  opaque?: string[];
  methods?: Record<string, Stub>;
  functions?: Record<string, Stub>;
  /** Package F16 slice D3: the Doc of host declarations, by function name, `Type.method` or opaque name (f16 11.8). */
  docs?: Record<string, string>;
  reject?: string[];
  returns?: string;
  /** Package F10: the expected result by schema (f10 10.1). */
  returnsSchema?: { schema: Json; options?: string[] };
  /** Package F16 slice D2: entry point name, positional args, record input, per-entry expected results (f16 12.10). */
  entry?: string;
  args?: Json[];
  input?: { value: Json };
  entryReturns?: Record<string, string>;
  /** Package F10: the case is run as a load, steps 0 to 4 (f10 10.2). */
  load?: boolean;
  /** Package F14: host facts someNotNull, each the list of its members (f14 10.1). */
  facts?: string[][];
  vars?: JsonObject;
  /** `source` is the source limit of the parse (03 3.6.1 item 5, 3.10.3). */
  limits?: { steps?: number; allocation?: number; depth?: number; chain?: number; variants?: number; merges?: number; source?: number };
  precondition?: boolean;
  /** 03 3.10.3: library entries the environment removes (`len`, `string.repeat`). */
  removed?: string[];
  /** Package F6: the groups the case's environment turns on (f06 11.1). */
  groups?: string[];
  /** Package F6: the text limit the runner gives the JSON text function, in units (f06 11.2 item 6). */
  jsonLimit?: number;
  /** Package F4: named types, in order (f04 9.1). */
  types?: ({ name: string; type: string } | { name: string; schema: Json; options?: string[] })[];
  /** Package F4: a case of the second kind (f04 9.2); `max` of package F8 (f08 7.5). */
  conform?: { type: string; value: Json; max?: number; limit?: number };
  /** Package F8: a case of the third kind (f08 7.4). */
  render?: { diagnostics: JsonObject[]; source?: string };
  /** Package F9: a runner case, its inner file as data or text (f09 3.1). */
  runner?: Json;
  /** Package F12: a case of the tools, its kind and its text (f12 7). */
  tool?: { kind: "format" | "formatTemplate" | "complete" | "hover"; text: string };
  update?: boolean;
  program?: boolean;
  /** The case's `expect` as written, for the report and for update mode (f09 4, 6). */
  rawExpect?: Json;
  /** The directory of the file that holds the case (f09 3.2 item 1). */
  dir?: string;
  /** 03 3.10.3: false compiles the case with the static rules alone. */
  check?: boolean;
  /** Package F2: the text is a template, in this mode (f02 4.1). */
  template?: "string" | "value";
  /** Package F1: variables declared by JSON Schema (f01 7.1). */
  schemas?: Record<string, { schema: Json; options?: string[] }>;
  skip?: string;
  expect: Expect;
}

export type CaseFile =
  | { ok: true; cases: Case[] }
  | { ok: false; error: string; names: string[] };

export class InvalidFile extends Error {}

const STATIC_CODE_SET = new Set([
  "undefined-name", "undefined-function", "call-of-parameter", "lambda-to-lambda", "not-a-value",
  "arity", "duplicate-name", "shadows-namespace", "duplicate-key", "duplicate-case", "unreachable-arm",
  "recursion-needs-types",
]);

/** f04 6.1 item 4: in suite/conversion/, two more codes are static at a program type. */
export const CONVERSION_STATIC: ReadonlySet<string> = new Set([...STATIC_CODE_SET, "untagged-union", "check-limit"]);

/** The static codes of suite/config/ (f10 10.3 item 3): Core's and `untagged-union`. */
export const CONFIG_STATIC: ReadonlySet<string> = new Set([...STATIC_CODE_SET, "untagged-union"]);

/** The static codes of suite/entry-points/ (f16 3.1 item 11, 12.3 item 5): Core's, the two of a program type, `name-clash` and `bad-export`. */
export const ENTRY_POINTS_STATIC: ReadonlySet<string> = new Set([...CONVERSION_STATIC, "name-clash", "bad-export"]);

/**
 * The static codes of suite/recursion/ and of suite/messages-recursion.json (f17 8 item 5): those of F16 3.1 item 11,
 * `circular-type`, and `arg-mismatch`, which step E3 makes static at one place (f17 13.2 item 5).
 */
export const RECURSION_STATIC: ReadonlySet<string> = new Set([...ENTRY_POINTS_STATIC, "circular-type", "arg-mismatch"]);

/** The static codes of the case files in a directory of the suite. */
export function staticCodesOf(dirName: string): ReadonlySet<string> | undefined {
  if (dirName === "conversion" || dirName === "unions" || dirName === "facts") return CONVERSION_STATIC;
  if (dirName === "config") return CONFIG_STATIC;
  if (dirName === "entry-points") return ENTRY_POINTS_STATIC;
  if (dirName === "recursion") return RECURSION_STATIC;
  return undefined;
}

const LIMIT_CODES = new Set(["steps-exceeded", "allocation-exceeded", "deadline-exceeded", "depth-exceeded", "cancelled"]);

/** The fields a header and a case share (03 3.10.3; f16 12.10). `precondition` is 3.10.3 too. */
const SHARED = ["source", "file", "version", "env", "opaque", "methods", "functions", "reject", "returns", "returnsSchema", "entry", "args", "input", "entryReturns", "load", "facts", "vars", "limits", "precondition", "check", "schemas", "template", "removed", "types", "conform", "groups", "jsonLimit"];

/** The codes `jsonFails` may hold (f06 11.2 item 7). */
const JSON_FAILS = new Set(["allocation-exceeded", "wrong-kind", "depth-exceeded", "number-range"]);
const HEADER_FIELDS = new Set(["cases", ...SHARED, "docs"]);
const CASE_FIELDS = new Set(["name", ...SHARED, "docs", "skip", "expect", "render", "runner", "update", "program", "format", "formatTemplate", "complete", "hover"]);

/** Package F12: the fields of a case of the tools (f12 7.1 to 7.3). */
const TOOL_FIELDS = ["format", "formatTemplate", "complete", "hover"] as const;
const FORMAT_ALLOWED = ["name", "format", "formatTemplate", "env", "vars", "limits", "skip", "expect"];
const ASSIST_ALLOWED = ["name", "version", "env", "opaque", "methods", "functions", "docs", "removed", "groups", "types", "returns", "limits", "skip", "expect"];

/** Package F16 slice D3: `docs` (f16 11.8): each key names a declaration of the case, each value a string. */
function checkDocs(merged: JsonObject, where: string): Record<string, string> | undefined {
  if (!("docs" in merged)) return undefined;
  const d = merged.docs;
  if (!isObject(d)) fail(`${where}: docs is not an object`);
  const fns = isObject(merged.functions) ? Object.keys(merged.functions) : [];
  const ms = isObject(merged.methods) ? Object.keys(merged.methods) : [];
  const op = Array.isArray(merged.opaque) ? (merged.opaque as Json[]).filter((x): x is string => typeof x === "string") : [];
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(d)) {
    if (typeof v !== "string") fail(`${where}: the doc of ${k} is not a string`);
    if (!fns.includes(k) && !ms.includes(k) && !op.includes(k)) fail(`${where}: docs names ${k}, which the case does not declare`);
    out[k] = v;
  }
  return out;
}
const CANDIDATE_KINDS = new Set(["name", "lambda", "variable", "function", "namespace", "field", "method", "constant", "key", "literal", "type"]);
// f16 7.3: the hover kind `type`.
const HOVER_KINDS = new Set(["name", "lambda", "variable", "function", "namespace", "field", "method", "constant", "type"]);

/** Read and validate a case file on disk. */
export interface ReadOptions {
  /** Accept cases with no `expect` (the outcome command, suite/README.md item 1). */
  noExpect?: boolean;
  /** f09 7.1: the host's reader for `file`; by default a path relative to the file's directory. */
  read?: (ref: string) => string;
  /** 03 3.10.9 item 3: whether the base environment declares a host function, or a method `T.m`. */
  declares?: (name: string) => boolean;
}

export function loadCaseFile(path: string, opts: ReadOptions = {}): CaseFile {
  let text: string;
  try {
    text = readFileSync(path, "utf8");
  } catch (e) {
    return { ok: false, error: `cannot read ${path}: ${(e as Error).message}`, names: [] };
  }
  let json: Json;
  try {
    json = readJson(text);
  } catch (e) {
    if (e instanceof JsonError) return { ok: false, error: `not JSON: ${e.message}`, names: [] };
    throw e;
  }
  return validateCaseFile(json, dirname(path), opts);
}

/** Validate a parsed case file: an object with `cases`, or an array of cases. */
export function validateCaseFile(json: Json, dir: string, opts: ReadOptions = {}): CaseFile {
  try {
    let header: JsonObject = Object.create(null);
    let cases: Json;
    if (Array.isArray(json)) {
      cases = json;
    } else if (isObject(json) && "cases" in json) {
      header = json;
      cases = json.cases;
      for (const k of Object.keys(header)) {
        if (!HEADER_FIELDS.has(k)) throw new InvalidFile(`the header has a field ${k} that 3.10.3 does not list`);
      }
      checkShared(header, "the header");
      if (!Array.isArray(cases)) throw new InvalidFile("`cases` is not an array");
    } else {
      throw new InvalidFile("the file is neither an object with `cases` nor an array");
    }
    const out: Case[] = [];
    const seen = new Set<string>();
    for (const raw of cases) {
      if (!isObject(raw)) throw new InvalidFile("a case is not an object");
      const c = buildCase(header, raw, dir, opts);
      if (seen.has(c.name)) throw new InvalidFile(`the name ${JSON.stringify(c.name)} is used twice`);
      seen.add(c.name);
      out.push(c);
    }
    return { ok: true, cases: out };
  } catch (e) {
    if (e instanceof InvalidFile) return { ok: false, error: e.message, names: caseNames(json) };
    throw e;
  }
}

function caseNames(json: Json): string[] {
  const list = Array.isArray(json) ? json : isObject(json) && Array.isArray(json.cases) ? json.cases : [];
  return list.map((c, i) => (isObject(c) && typeof c.name === "string" ? c.name : `#${i + 1}`));
}

function fail(msg: string): never {
  throw new InvalidFile(msg);
}

function isInt(v: Json | undefined, min: number): v is number {
  return typeof v === "number" && Number.isInteger(v) && v >= min;
}

function stringArray(v: Json, what: string): string[] {
  if (!Array.isArray(v) || !v.every((x) => typeof x === "string")) fail(`${what} is not a list of strings`);
  return v as string[];
}

/** Check the JSON types of the fields a header and a case share. */
function checkShared(o: JsonObject, where: string): void {
  const str = (k: string) => {
    if (k in o && typeof o[k] !== "string") fail(`${where}: ${k} is not a string`);
  };
  str("source");
  str("env");
  str("returns");
  str("entry");
  if ("args" in o && !Array.isArray(o.args)) fail(`${where}: args is not an array`);
  if ("entryReturns" in o) {
    const er = o.entryReturns;
    if (!isObject(er) || !Object.values(er).every((x) => typeof x === "string")) fail(`${where}: entryReturns is not an object of strings`);
  }
  if ("returnsSchema" in o) {
    // f10 10.1: an object with `schema` and the optional `options`.
    const r = o.returnsSchema;
    if (!isObject(r) || !("schema" in r) || !Object.keys(r).every((k) => k === "schema" || k === "options")) fail(`${where}: returnsSchema is not an object with schema and options`);
    if ("options" in r) {
      const op = r.options;
      const names = ["closed", "absent-is-null", "defaults-applied"];
      if (!Array.isArray(op) || !op.every((x) => typeof x === "string" && names.includes(x)) || new Set(op).size !== op.length) fail(`${where}: the options of returnsSchema`);
    }
  }
  if ("load" in o && typeof o.load !== "boolean") fail(`${where}: load is not true or false`);
  if ("facts" in o) {
    // f14 10.1: a list of objects with exactly the key someNotNull, a list of strings.
    const fs = o.facts;
    if (!Array.isArray(fs)) fail(`${where}: facts is not an array`);
    for (const x of fs) {
      if (!isObject(x) || Object.keys(x).length !== 1 || !("someNotNull" in x)) fail(`${where}: a host fact is not an object with the one key someNotNull`);
      stringArray(x.someNotNull, `${where}: someNotNull`);
    }
  }
  if ("file" in o && (typeof o.file !== "string" || o.file.length === 0)) fail(`${where}: file is not a non-empty string`);
  if ("version" in o && (typeof o.version !== "string" || !/^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/.test(o.version))) {
    fail(`${where}: version is not of the form major.minor`);
  }
  if ("opaque" in o) stringArray(o.opaque, `${where}: opaque`);
  if ("reject" in o) stringArray(o.reject, `${where}: reject`);
  if ("methods" in o) {
    const m = o.methods;
    if (!isObject(m)) fail(`${where}: methods is not an object`);
    for (const [k, v] of Object.entries(m)) {
      if (!/^[A-Z][A-Za-z0-9_]+\.[A-Za-z_][A-Za-z0-9_]*$/.test(k)) fail(`${where}: methods has the key ${k}`);
      checkStub(v, `${where}: methods.${k}`);
    }
  }
  if ("functions" in o) {
    const f = o.functions;
    if (!isObject(f)) fail(`${where}: functions is not an object`);
    for (const [k, v] of Object.entries(f)) checkStub(v, `${where}: functions.${k}`);
  }
  if ("vars" in o && !isObject(o.vars)) fail(`${where}: vars is not an object`);
  if ("limits" in o) {
    const l = o.limits;
    if (!isObject(l)) fail(`${where}: limits is not an object`);
    for (const [k, v] of Object.entries(l)) {
      if (k === "steps" || k === "allocation") {
        if (!isInt(v, 0)) fail(`${where}: limits.${k} is not a whole number of 0 or more`);
      } else if (k === "depth") {
        if (!isInt(v, 1) || v > MAX_DEPTH) fail(`${where}: limits.depth is not from 1 to ${MAX_DEPTH}`);
      } else if (k === "chain" || k === "variants" || k === "merges") {
        const { min, max } = COUNT_LIMITS[k];
        if (!isInt(v, min) || v > max) fail(`${where}: limits.${k} is not from ${min} to ${max}`);
      } else if (k === "source") {
        if (!isInt(v, 0) || v > SOURCE_LIMIT) fail(`${where}: limits.source is not from 0 to ${SOURCE_LIMIT}`);
      } else fail(`${where}: limits has a field ${k}`);
    }
  }
  if ("precondition" in o && typeof o.precondition !== "boolean") fail(`${where}: precondition is not a boolean`);
  if ("check" in o && typeof o.check !== "boolean") fail(`${where}: check is not a boolean`);
  if ("types" in o) {
    // f04 9.1: the invalid-file rules of `types`.
    const ts = o.types;
    if (!Array.isArray(ts)) fail(`${where}: types is not an array`);
    for (const t of ts) {
      if (!isObject(t)) fail(`${where}: an entry of types is not an object`);
      for (const k of Object.keys(t)) if (!["name", "type", "schema", "options"].includes(k)) fail(`${where}: an entry of types has the field ${k}`);
      if (typeof t.name !== "string") fail(`${where}: an entry of types has no name, or a name that is not a string`);
      if (("type" in t) === ("schema" in t)) fail(`${where}: an entry of types needs exactly one of type and schema`);
      if ("type" in t && typeof t.type !== "string") fail(`${where}: the type of an entry of types is not a string`);
      if ("options" in t) {
        const op = t.options;
        const names = ["closed", "absent-is-null", "defaults-applied"];
        if ("type" in t || !Array.isArray(op) || !op.every((x) => typeof x === "string" && names.includes(x)) || new Set(op).size !== op.length) {
          fail(`${where}: the options of an entry of types`);
        }
      }
    }
  }
  if ("groups" in o) {
    // f06 11.1 item 4.
    const g = o.groups;
    if (!Array.isArray(g) || !g.every((x) => typeof x === "string") || new Set(g).size !== g.length) fail(`${where}: groups is not a list of strings, each once`);
  }
  // f06 11.2 item 7.
  if ("jsonLimit" in o && !isInt(o.jsonLimit, 0)) fail(`${where}: jsonLimit is not a whole number of 0 or more`);
  if ("conform" in o) {
    const cf = o.conform;
    if (!isObject(cf) || typeof cf.type !== "string" || !("value" in cf) || !Object.keys(cf).every((k) => k === "type" || k === "value" || k === "max" || k === "limit")) fail(`${where}: conform is not an object of type and value`);
    if ("max" in cf && !isInt(cf.max, 1)) fail(`${where}: conform.max is not a whole number of 1 or more`);
    // f04 9.2: the function's step limit.
    if ("limit" in cf && !isInt(cf.limit, 0)) fail(`${where}: conform.limit is not a whole number of 0 or more`);
  }
  if ("removed" in o && !(Array.isArray(o.removed) && o.removed.every((x) => typeof x === "string"))) fail(`${where}: removed is not a list of strings`);
  if ("template" in o && o.template !== "string" && o.template !== "value") fail(`${where}: template is not "string" or "value"`);
  if ("schemas" in o) {
    // f01 7.1: the invalid-file rules of `schemas`.
    const sc = o.schemas;
    if (!isObject(sc)) fail(`${where}: schemas is not an object`);
    for (const [k, v] of Object.entries(sc)) {
      if (!isObject(v) || !("schema" in v)) fail(`${where}: schemas.${k} is not an object with schema`);
      for (const f of Object.keys(v)) if (f !== "schema" && f !== "options") fail(`${where}: schemas.${k} has the field ${f}`);
      if ("options" in v) {
        const op = v.options;
        const names = ["closed", "absent-is-null", "defaults-applied"];
        if (!Array.isArray(op) || !op.every((x) => typeof x === "string" && names.includes(x)) || new Set(op).size !== op.length) {
          fail(`${where}: schemas.${k}.options is not a list of the three option names, each once`);
        }
      }
    }
  }
}

function checkStub(v: Json, where: string): void {
  if (typeof v === "string") return;
  if (!isObject(v)) fail(`${where} is neither a string nor an object`);
  for (const k of Object.keys(v)) if (k !== "type" && k !== "calls") fail(`${where} has a field ${k}`);
  if ("type" in v && typeof v.type !== "string") fail(`${where}.type is not a string`);
  if ("calls" in v) {
    if (!Array.isArray(v.calls)) fail(`${where}.calls is not a list`);
    for (const row of v.calls) {
      if (!isObject(row)) fail(`${where}: a row is not an object`);
      for (const k of Object.keys(row)) {
        if (!["args", "result", "error", "charge", "allocate"].includes(k)) fail(`${where}: a row has a field ${k}`);
      }
      if ("args" in row && !Array.isArray(row.args)) fail(`${where}: args is not a list`);
      if ("error" in row && typeof row.error !== "string" && !isStubDiagnostic(row.error)) fail(`${where}: error is neither a string nor a diagnostic object`);
      if (("result" in row) === ("error" in row)) fail(`${where}: a row needs exactly one of result and error`);
      if ("charge" in row && !isInt(row.charge, 0)) fail(`${where}: charge is not a whole number of 0 or more`);
      if ("allocate" in row && !isInt(row.allocate, 0)) fail(`${where}: allocate is not a whole number of 0 or more`);
    }
  }
}

/**
 * 3.10.4 item 5: an object with the keys `code`, a code by the pattern of 3.10.11, and `message`, a string.
 * Package F19: it may have a third key, `data`, when its code is `failed` (f19 5.3).
 */
function isStubDiagnostic(v: Json | undefined): boolean {
  if (!isObject(v)) return false;
  const keys = Object.keys(v);
  if (!("code" in v) || !("message" in v)) return false;
  if (keys.length !== 2 && !(keys.length === 3 && "data" in v && v.code === "failed")) return false;
  return typeof v.code === "string" && /^[a-z]+(-[a-z0-9]+)*$/.test(v.code) && typeof v.message === "string";
}

function toStub(v: Json): Stub {
  if (typeof v === "string") return { type: v, calls: [] };
  const o = v as JsonObject;
  const calls: StubRow[] = ((o.calls as Json[] | undefined) ?? []).map((r) => {
    const row = r as JsonObject;
    const out: StubRow = { charge: (row.charge as number | undefined) ?? 0, allocate: (row.allocate as number | undefined) ?? 0 };
    if ("args" in row) out.args = row.args as Json[];
    if ("result" in row) out.result = { value: row.result };
    if ("error" in row) {
      const er = row.error as JsonObject;
      out.error = typeof row.error === "string" ? row.error : { code: er.code as string, message: er.message as string, ...(er.code === "failed" ? { data: er.data ?? null } : {}) };
    }
    return out;
  });
  return { type: o.type as string | undefined, calls };
}

function buildCase(header: JsonObject, raw: JsonObject, dir: string, opts: ReadOptions): Case {
  for (const k of Object.keys(raw)) {
    if (!CASE_FIELDS.has(k)) fail(`a case has a field ${k} that 3.10.3 does not list`);
  }
  if (typeof raw.name !== "string") fail("a case has no name, or its name is not a string");
  const name = raw.name;
  const where = `case ${JSON.stringify(name)}`;
  checkShared(raw, where);
  if ("skip" in raw && typeof raw.skip !== "string") fail(`${where}: skip is not a string`);
  if (!("expect" in raw) && !opts.noExpect) fail(`${where} has no expect`);
  // f09 9.2 items 1 to 6: a runner case.
  for (const k of ["update", "program"]) {
    if (k in raw && typeof raw[k] !== "boolean") fail(`${where}: ${k} is not true or false`);
    if (k in raw && !("runner" in raw)) fail(`${where}: ${k} in a case with no runner`);
    if (raw[k] === true && typeof raw.runner !== "string") fail(`${where}: ${k} true beside a runner that is not a string`);
  }
  if ("runner" in raw) {
    const r = raw.runner;
    if (typeof r !== "string" && !Array.isArray(r) && !isObject(r)) fail(`${where}: runner is not a string, an object or an array`);
    const merged: JsonObject = Object.create(null);
    for (const [k, v] of Object.entries(header)) if (!["cases", "source", "file", "conform"].includes(k)) merged[k] = v;
    for (const [k, v] of Object.entries(raw)) merged[k] = v;
    for (const k of Object.keys(merged)) {
      if (!["name", "runner", "update", "program", "skip", "expect"].includes(k)) fail(`${where}: a runner case has the field ${k}`);
    }
    const c: Case = { name, source: "", expect: "expect" in raw ? runnerExpect(raw.expect, raw.update === true, where) : { kind: "runner" }, runner: r, dir };
    if (raw.update === true) c.update = true;
    if (raw.program === true) c.program = true;
    if ("skip" in raw) c.skip = raw.skip as string;
    if ("expect" in raw) c.rawExpect = raw.expect;
    return c;
  }

  // f12 7: a format, completion or hover case.
  const tools = TOOL_FIELDS.filter((k) => k in raw);
  if (tools.length > 0) return toolCase(header, raw, tools, where, dir, opts);

  // The header rule (3.10.2): a field of the case replaces the header's.
  const merged: JsonObject = Object.create(null);
  for (const [k, v] of Object.entries(header)) if (k !== "cases") merged[k] = v;
  // f10 10.1 item 1: returns and returnsSchema count as one field for the header rule.
  if ("returns" in raw || "returnsSchema" in raw) {
    delete merged.returns;
    delete merged.returnsSchema;
  }
  // f16 12.10 item 1: args and input count as one field for the header rule.
  if ("args" in raw || "input" in raw) {
    delete merged.args;
    delete merged.input;
  }
  if ("source" in raw || "file" in raw || "conform" in raw || "render" in raw) {
    delete merged.source;
    delete merged.file;
    delete merged.conform;
  }
  for (const [k, v] of Object.entries(raw)) merged[k] = v;

  const hasSource = "source" in merged;
  const hasFile = "file" in merged;
  const hasConform = "conform" in merged;
  const hasRender = "render" in merged;
  if (Number(hasSource) + Number(hasFile) + Number(hasConform) + Number(hasRender) !== 1) fail(`${where} needs exactly one of source, file, conform and render`);
  let source = "";
  if (hasRender) {
    // f08 7.4.
    for (const k of Object.keys(merged)) {
      if (!["name", "opaque", "render", "skip", "expect"].includes(k)) fail(`${where}: a render case has the field ${k}`);
    }
    checkRender(merged.render, (merged.opaque as string[] | undefined) ?? [], where);
  } else if (hasConform) {
    // f04 9.2 item 2: the fields a conform case may have.
    for (const k of Object.keys(merged)) {
      if (!["name", "version", "opaque", "types", "conform", "skip", "expect"].includes(k)) fail(`${where}: a conform case has the field ${k}`);
    }
  } else if (hasFile) {
    try {
      source = opts.read !== undefined ? opts.read(merged.file as string) : readFileSync(join(dir, ...(merged.file as string).split("/")), "utf8");
    } catch {
      fail(`${where}: the file ${merged.file as string} cannot be read`);
    }
  } else if (hasSource) {
    source = merged.source as string;
  }

  const c: Case = { name, source, expect: "expect" in raw ? buildExpect(raw.expect, where, hasRender) : { kind: "result" } };
  if ("version" in merged) c.version = merged.version as string;
  if ("env" in merged) c.env = merged.env as string;
  if ("opaque" in merged) c.opaque = merged.opaque as string[];
  if ("methods" in merged) {
    c.methods = {};
    for (const [k, v] of Object.entries(merged.methods as JsonObject)) {
      const stub = toStub(v);
      if (stub.type === undefined && opts.declares?.(k) !== true) fail(`${where}: the method stub ${k} has no type and the base environment does not declare it`);
      c.methods[k] = stub;
    }
  }
  if ("functions" in merged) {
    c.functions = {};
    for (const [k, v] of Object.entries(merged.functions as JsonObject)) {
      const stub = toStub(v);
      // 3.10.10 item 11: the base environment declares no host function.
      if (stub.type === undefined && opts.declares?.(k) !== true) fail(`${where}: the stub ${k} has no type and the base environment does not declare it`);
      c.functions[k] = stub;
    }
  }
  if ("reject" in merged) c.reject = merged.reject as string[];
  const docs = checkDocs(merged, where);
  if (docs !== undefined) c.docs = docs;
  if ("returns" in merged) c.returns = merged.returns as string;
  if ("facts" in merged) c.facts = (merged.facts as JsonObject[]).map((x) => [...(x.someNotNull as string[])]);
  if ("returnsSchema" in merged) c.returnsSchema = merged.returnsSchema as Case["returnsSchema"];
  if (c.returns !== undefined && c.returnsSchema !== undefined) fail(`${where}: both returns and returnsSchema`);
  // f16 12.10: entry, args, input, entryReturns.
  if ("entry" in merged) c.entry = merged.entry as string;
  if ("args" in merged) c.args = merged.args as Json[];
  if ("input" in merged) c.input = { value: merged.input };
  if ("entryReturns" in merged) c.entryReturns = merged.entryReturns as Record<string, string>;
  if ((c.args !== undefined || c.input !== undefined) && c.entry === undefined) fail(`${where}: args or input without entry`);
  if (c.args !== undefined && c.input !== undefined) fail(`${where}: both args and input`);
  if (merged.load === true) {
    // f10 10.2 items 1 and 2.
    c.load = true;
    if (c.returnsSchema === undefined && (c.returns === undefined || c.returns === "condition")) fail(`${where}: load with no expected type`);
    if (merged.check === false) fail(`${where}: load with "check": false`);
  }
  // f10 10.2 item 5, f16 12.10 item 5: "span": null in a load case, or in a run diagnostic of an entry case.
  if (c.expect.kind === "failure" && c.expect.diagnostics.some((d) => d.span === null)) {
    const allowed = c.load === true || (c.entry !== undefined && c.expect.phase === "run");
    if (!allowed) fail(`${where}: "span": null in a case that is not a load or entry call`);
  }
  if ("vars" in merged) c.vars = merged.vars as JsonObject;
  if ("limits" in merged) c.limits = { ...(merged.limits as object) };
  if ("precondition" in merged) c.precondition = merged.precondition as boolean;
  if ("removed" in merged) c.removed = merged.removed as string[];
  if ("schemas" in merged) c.schemas = merged.schemas as Record<string, { schema: Json; options?: string[] }>;
  if ("template" in merged) c.template = merged.template as "string" | "value";
  if ("types" in merged) c.types = merged.types as Case["types"];
  if ("groups" in merged) c.groups = merged.groups as string[];
  if ("jsonLimit" in merged) c.jsonLimit = merged.jsonLimit as number;
  if (hasConform) c.conform = merged.conform as { type: string; value: Json; max?: number; limit?: number };
  if (hasRender) c.render = merged.render as { diagnostics: JsonObject[]; source?: string };
  if (c.expect.kind === "render" && !hasRender) fail(`${where}: a render result in a case without render`);
  if (hasRender && "expect" in raw && c.expect.kind !== "render") fail(`${where}: a render case expects no renderings`);
  if (c.expect.kind === "conform" && c.expect.failures !== undefined && c.conform?.max === undefined) fail(`${where}: failures without max`);
  // f04 9.2 item 5: a conform result only in a conform case; a conform case expects one or a declare failure.
  if (c.expect.kind === "conform" && !hasConform) fail(`${where}: a conform result in a case without conform`);
  // f04 9.2 item 3: or the function's steps-exceeded, which states only its code and message.
  const stepsFailure = (e: Expect) =>
    e.kind === "failure" && e.phase === "run" && e.diagnostics.length === 1 && e.diagnostics[0].code === "steps-exceeded" &&
    Object.keys(e.diagnostics[0]).every((k) => k === "code" || k === "message" || (e.diagnostics[0] as unknown as Record<string, unknown>)[k] === undefined);
  if (hasConform && "expect" in raw && c.expect.kind !== "conform" && !(c.expect.kind === "failure" && c.expect.phase === "declare") && !stepsFailure(c.expect)) {
    fail(`${where}: a conform case expects neither a conform result nor a declare failure`);
  }
  // f02 4.2 item 3, 4.5 item 3: an analysis case has none of these fields.
  if (c.expect.kind === "result" && c.expect.analysis !== undefined) {
    for (const k of ["env", "opaque", "methods", "functions", "reject", "returns", "returnsSchema", "entry", "args", "input", "entryReturns", "load", "facts", "vars", "limits", "check", "precondition", "version"]) {
      if (k in merged) fail(`${where}: an analysis case has the field ${k}`);
    }
  }
  if ("check" in merged) {
    c.check = merged.check as boolean;
    // 03 3.10.10: a case compiled without a check states no type or sites, and expects static check codes only.
    const ex = c.expect;
    if (c.check === false) {
      if (ex.kind === "result" && (ex.type !== undefined || ex.sites !== undefined)) fail(`${where}: "check": false with type or sites`);
      // f16 11.8 item 1, 12.10 item 1.
      if (ex.kind === "result" && ex.schema !== undefined) fail(`${where}: "check": false with schema`);
      if (ex.kind === "result" && ex.entries !== undefined) fail(`${where}: "check": false with entries`);
      const staticCodes = staticCodesOf(basename(dir)) ?? STATIC_CODE_SET;
      if (ex.kind === "failure" && ex.phase === "check" && ex.diagnostics.some((d) => !staticCodes.has(d.code))) {
        fail(`${where}: "check": false and a check code that is not static`);
      }
    }
  }
  if ("skip" in raw) c.skip = raw.skip as string;
  if ("expect" in raw) c.rawExpect = raw.expect;
  c.dir = dir;

  // 3.10.3 items 7 and 9: opaque values.
  const declared = new Set(c.opaque ?? []);
  const opaqueOk = (v: Json, at: string) => checkOpaque(v, declared, `${where}: ${at}`);
  if (c.vars !== undefined) opaqueOk(c.vars, "vars");
  if (c.args !== undefined) opaqueOk(c.args, "args");
  if (c.input !== undefined) opaqueOk(c.input.value, "input");
  for (const st of [...Object.values(c.functions ?? {}), ...Object.values(c.methods ?? {})]) {
    for (const row of st.calls) {
      if (row.args !== undefined) opaqueOk(row.args, "a stub's args");
      if (row.result !== undefined) opaqueOk(row.result.value, "a stub's result");
      // f19 5.3: a `failed` error's data is read as vars are.
      if (typeof row.error === "object" && row.error.data !== undefined) opaqueOk(row.error.data, "a stub's error data");
    }
  }
  if (c.expect.kind === "result" && c.expect.value !== undefined) opaqueOk(c.expect.value.value, "the expected value");
  if (c.conform !== undefined) opaqueOk(c.conform.value, "the conform value");

  // 3.10.10 item 9: a key of vars that is not a field of env.
  if (c.vars !== undefined) {
    const keys = Object.keys(c.vars);
    if (keys.length > 0) {
      const schemaVars = new Set(Object.keys(c.schemas ?? {}));
      const t = c.env === undefined ? null : parseType(c.env);
      // A malformed env is the declare error bad-type, not an invalid file.
      if (t === null || (t.ok && t.node.t === "record")) {
        const fields = new Set(t === null ? [] : (t as { node: { fields: { key: string }[] } }).node.fields.map((f) => f.key));
        // f01 7.1 item 5: a key of vars may name a variable of schemas.
        for (const k of keys) if (!fields.has(k) && !schemaVars.has(k)) fail(`${where}: vars gives ${k}, which is not a field of env or a key of schemas`);
      }
    }
  }
  return c;
}

/** Every `$opaque` object is of the form of 3.10.3 item 7, with a declared type. */
function checkOpaque(v: Json, declared: ReadonlySet<string>, where: string): void {
  const stack: Json[] = [v];
  while (stack.length > 0) {
    const x = stack.pop()!;
    if (Array.isArray(x)) stack.push(...x);
    else if (isObject(x)) {
      if ("$opaque" in x) {
        const o = x.$opaque;
        const ok =
          Object.keys(x).length === 1 && isObject(o) && Object.keys(o).length === 2 &&
          typeof o.type === "string" && declared.has(o.type) && isInt(o.id, 0);
        if (!ok) fail(`${where}: a $opaque object is not of the form of 3.10.3 item 7, or names an undeclared type`);
        continue;
      }
      stack.push(...Object.values(x));
    }
  }
}

/** The forms of an expected analysis (f02 4.3, 4.5 item 4). */
function checkAnalysis(v: Json, where: string): void {
  const w = `${where}: analysis`;
  if (!isObject(v)) fail(`${w} is not an object`);
  const exact = (o: Json, keys: string[], what: string): JsonObject => {
    if (!isObject(o) || Object.keys(o).length !== keys.length || !keys.every((k) => k in o)) fail(`${w}: ${what} is not of its form`);
    return o;
  };
  const strings = (x: Json, what: string) => {
    if (!Array.isArray(x) || !x.every((s) => typeof s === "string")) fail(`${w}: ${what} is not a list of strings`);
  };
  for (const [k, x] of Object.entries(v)) {
    switch (k) {
      case "names":
        strings(x, "names");
        break;
      case "refs":
        if (!Array.isArray(x)) fail(`${w}: refs is not a list`);
        for (const r of x) {
          const o = exact(r, ["name", "path", "span"], "a ref");
          if (typeof o.name !== "string") fail(`${w}: a ref's name`);
          // f07 9.3: a step is a string or {"star": true}.
          if (!Array.isArray(o.path) || !o.path.every((p) => typeof p === "string" || (isObject(p) && Object.keys(p).length === 1 && p.star === true))) fail(`${w}: a ref's path`);
          checkSpan(o.span, w);
        }
        break;
      case "calls":
        if (!Array.isArray(x)) fail(`${w}: calls is not a list`);
        for (const c of x) {
          const o = exact(c, ["name", "namespace", "span", "args", "lambda"], "a call");
          if (typeof o.name !== "string" || (o.namespace !== null && typeof o.namespace !== "string") || typeof o.lambda !== "boolean") fail(`${w}: a call`);
          checkSpan(o.span, w);
          if (!Array.isArray(o.args)) fail(`${w}: a call's args`);
          for (const a of o.args) checkSpan(a, w);
        }
        break;
      case "literal":
        if (x !== false) exact(x, ["value"], "literal");
        break;
      case "segments":
        if (x === null) break;
        if (!Array.isArray(x)) fail(`${w}: segments is not a list`);
        for (const g of x) {
          if (isObject(g) && "text" in g) {
            const o = exact(g, ["text", "span"], "a segment");
            if (typeof o.text !== "string") fail(`${w}: a segment's text`);
            checkSpan(o.span, w);
          } else {
            const o = exact(g, ["part", "span"], "a segment");
            checkSpan(o.part, w);
            checkSpan(o.span, w);
          }
        }
        break;
      default:
        fail(`${w} has the field ${k}`);
    }
  }
}

/** The `expect` of a runner case (f09 3.3, 9.2 items 5 and 6). */
function runnerExpect(v: Json, update: boolean, where: string): Expect {
  if (!isObject(v)) fail(`${where}: expect is not an object`);
  if ("invalid" in v) {
    if (v.invalid !== true || Object.keys(v).length !== 1) fail(`${where}: invalid is not true alone`);
    return { kind: "runner", invalid: true };
  }
  if (!("verdicts" in v)) fail(`${where}: a runner case expects neither invalid nor verdicts`);
  for (const k of Object.keys(v)) if (!["verdicts", "report", "text"].includes(k)) fail(`${where}: a runner expect has the field ${k}`);
  if (!Array.isArray(v.verdicts)) fail(`${where}: verdicts is not a list`);
  const statuses = ["pass", "fail", "skip", "invalid", ...(update ? ["updated"] : [])];
  const verdicts = v.verdicts.map((e): RunnerVerdict => {
    if (!isObject(e) || typeof e.name !== "string" || typeof e.status !== "string" || !statuses.includes(e.status)) fail(`${where}: an entry of verdicts`);
    for (const k of Object.keys(e)) if (!["name", "status", "differs", "fixture", "message"].includes(k)) fail(`${where}: an entry of verdicts has the field ${k}`);
    const out: RunnerVerdict = { name: e.name, status: e.status };
    if ("differs" in e) {
      if (e.status !== "fail" || !Array.isArray(e.differs) || !e.differs.every((x) => typeof x === "string")) fail(`${where}: differs`);
      out.differs = e.differs as string[];
    }
    if ("fixture" in e) {
      if (e.status !== "invalid" || !Array.isArray(e.fixture) || e.fixture.length > 64 || !e.fixture.every((x) => typeof x === "string" || isInt(x, 0))) fail(`${where}: fixture`);
      out.fixture = e.fixture as (string | number)[];
    }
    if ("message" in e) {
      if (e.status !== "invalid" || typeof e.message !== "string") fail(`${where}: message`);
      out.message = e.message;
    }
    return out;
  });
  const out: Expect = { kind: "runner", verdicts };
  if ("report" in v) {
    if (typeof v.report !== "string") fail(`${where}: report is not a string`);
    out.report = v.report;
  }
  if ("text" in v) {
    if (typeof v.text !== "string" || !update) fail(`${where}: text`);
    out.text = v.text;
  }
  return out;
}

/** A trace of f08 7.2. */
function traceOf(v: Json, where: string): TraceEntry[] {
  if (!Array.isArray(v)) fail(`${where}: trace is not a list`);
  return v.map((e) => {
    if (!isObject(e) || Object.keys(e).length !== 3 || typeof e.name !== "string" || !(e.index === null || isInt(e.index, 0))) fail(`${where}: a trace entry is not of its form`);
    return { span: checkSpan(e.span, where), name: e.name, index: e.index as number | null };
  });
}

/** An object of renderings (f08 7.3). */
function renderings(v: Json, where: string): Renderings {
  if (!isObject(v) || Object.keys(v).length === 0) fail(`${where}: rendered is not an object of renderings`);
  const out: Renderings = {};
  for (const [k, x] of Object.entries(v)) {
    if ((k !== "line" && k !== "detail" && k !== "json") || typeof x !== "string") fail(`${where}: rendered has the field ${k}`);
    out[k] = x;
  }
  return out;
}

/** The field `render` (f08 7.4). */
function checkRender(v: Json, opaque: string[], where: string): void {
  if (!isObject(v) || !Object.keys(v).every((k) => k === "diagnostics" || k === "source")) fail(`${where}: render is not of its form`);
  if ("source" in v && typeof v.source !== "string") fail(`${where}: render.source is not a string`);
  const ds = v.diagnostics;
  if (!Array.isArray(ds) || ds.length === 0) fail(`${where}: render.diagnostics is not a non-empty list`);
  const lines = typeof v.source === "string" ? v.source.replace(/^\uFEFF/, "").split("\n") : null;
  for (const d of ds) {
    if (!isObject(d) || typeof d.phase !== "string" || typeof d.code !== "string" || typeof d.message !== "string") fail(`${where}: a rendered diagnostic`);
    for (const k of Object.keys(d)) if (!["phase", "code", "message", "class", "span", "path", "data", "trace"].includes(k)) fail(`${where}: a rendered diagnostic has the field ${k}`);
    if ("span" in d) {
      const sp = checkSpan(d.span, where);
      // f08 7.4 item 3: a span inside the source text.
      const ok = (l: number, c: number) => lines !== null && l <= lines.length && c <= [...lines[l - 1]].length + 1;
      if (lines !== null && (!ok(sp[0], sp[1]) || !ok(sp[2], sp[3]))) fail(`${where}: a span outside the source text`);
    }
    if ("data" in d) {
      if (d.code !== "failed") fail(`${where}: data on a code other than failed`);
      checkOpaque(d.data, new Set(opaque), where);
    }
    if ("path" in d && d.code !== "not-conforming") fail(`${where}: path on a code other than not-conforming`);
    if ("class" in d && typeof d.class !== "string") fail(`${where}: class is not a string`);
    if ("trace" in d) {
      if (d.phase !== "run") fail(`${where}: trace on a phase other than run`);
      traceOf(d.trace, where);
    }
  }
}

function checkSpan(v: Json, where: string): LineSpan {
  if (!Array.isArray(v) || v.length !== 4 || !v.every((x) => isInt(x, 1))) fail(`${where}: a span is not four whole numbers of 1 or more`);
  return v as LineSpan;
}

const DIAG_CLASSES = new Set(["constant-condition", "dynamic", "index", "divide", "value", "host", "environment", "range", "limit"]);
const SITE_CLASSES = new Set(["dynamic", "index", "divide", "value", "host"]);

function buildExpect(v: Json, where: string, render = false): Expect {
  if (!isObject(v)) fail(`${where}: expect is not an object`);
  if ("phase" in v) {
    for (const k of Object.keys(v)) {
      if (!["phase", "diagnostics", "steps", "allocated", "rendered"].includes(k)) {
        fail(`${where}: expect is a failure and has the field ${k}`);
      }
    }
    const phase = v.phase;
    if (phase !== "declare" && phase !== "parse" && phase !== "check" && phase !== "run") fail(`${where}: bad phase`);
    if (!Array.isArray(v.diagnostics) || v.diagnostics.length === 0) fail(`${where}: diagnostics is not a non-empty list`);
    const diagnostics = v.diagnostics.map((d) => buildDiag(d, where));
    // 3.10.10 item 16.
    if ((phase === "parse" || phase === "declare") && diagnostics.length > 1) fail(`${where}: an expect of phase ${phase} states more than one diagnostic`);
    const out: Expect = { kind: "failure", phase, diagnostics };
    for (const k of ["steps", "allocated"] as const) {
      if (k in v) {
        if (phase !== "run") fail(`${where}: ${k} in an expect whose phase is not run`);
        if (!isInt(v[k], 0)) fail(`${where}: ${k} is not a whole number of 0 or more`);
        out[k] = v[k] as number;
      }
    }
    if ("rendered" in v) {
      // f08 7.3, 7.6 item 3.
      if (phase === "declare") fail(`${where}: rendered in a declare failure`);
      if (diagnostics.some((d) => LIMIT_CODES.has(d.code))) fail(`${where}: rendered of a limit failure`);
      out.rendered = renderings(v.rendered, where);
    }
    for (const d of diagnostics) {
      if (d.trace !== undefined && phase !== "run") fail(`${where}: trace in a diagnostic of phase ${phase}`);
      if (d.message !== undefined && phase === "declare") fail(`${where}: message in a declare diagnostic`);
    }
    // 03 3.10.10: a case that expects a limit code states no counts.
    if ((out.steps !== undefined || out.allocated !== undefined) && diagnostics.some((d) => LIMIT_CODES.has(d.code))) {
      fail(`${where}: a case that expects a limit code states steps or allocated`);
    }
    return out;
  }
  if (render) return { kind: "render", ...renderings(v, where) };
  if ("conforms" in v) {
    // f04 9.2: a conform result.
    for (const k of Object.keys(v)) if (!["conforms", "path", "message", "steps", "failures"].includes(k)) fail(`${where}: a conform result has the field ${k}`);
    if (typeof v.conforms !== "boolean") fail(`${where}: conforms is not a boolean`);
    const out: Expect = { kind: "conform", conforms: v.conforms };
    if ("path" in v) {
      if (!Array.isArray(v.path) || !v.path.every((x) => typeof x === "string" || isInt(x, 0))) fail(`${where}: path is not a path`);
      out.path = v.path as (string | number)[];
    }
    if ("message" in v) {
      if (typeof v.message !== "string") fail(`${where}: message is not a string`);
      out.message = v.message;
    }
    if (v.conforms && (out.path !== undefined || out.message !== undefined)) fail(`${where}: path or message beside conforms true`);
    if ("steps" in v) {
      if (!isInt(v.steps, 0)) fail(`${where}: steps is not a whole number of 0 or more`);
      out.steps = v.steps as number;
    }
    if ("failures" in v) {
      // f08 7.5.
      const fs = v.failures;
      if (!Array.isArray(fs)) fail(`${where}: failures is not a list`);
      // An entry has a path, or the code of the limit diagnostic that ends the list.
      out.failures = fs.map((x, i) => {
        if (!isObject(x) || !Object.keys(x).every((k) => k === "path" || k === "code" || k === "message")) fail(`${where}: a failure is not of its form`);
        if ("path" in x === "code" in x) fail(`${where}: a failure has neither or both of path and code`);
        if ("path" in x && !Array.isArray(x.path)) fail(`${where}: a failure's path is not a list`);
        if ("code" in x && (typeof x.code !== "string" || !LIMIT_CODES.has(x.code))) fail(`${where}: a failure's code is not a limit code`);
        if ("code" in x && i !== fs.length - 1) fail(`${where}: a failure with a code is not the last`);
        if ("message" in x && typeof x.message !== "string") fail(`${where}: a failure's message`);
        return {
          ...("path" in x ? { path: x.path as (string | number)[] } : { code: x.code as string }),
          ...(typeof x.message === "string" ? { message: x.message } : {}),
        };
      });
    }
    return out;
  }
  const out: Expect = { kind: "result" };
  for (const [k, val] of Object.entries(v)) {
    switch (k) {
      case "type":
        if (typeof val !== "string") fail(`${where}: type is not a string`);
        out.type = val;
        break;
      case "schema":
        // f16 11.8: a JSON Schema, or null for a refusal.
        out.schema = { value: val };
        break;
      case "entries":
        // f16 12.10: expected Entries of the checked program.
        if (!Array.isArray(val)) fail(`${where}: entries is not a list`);
        out.entries = val.map((item): ExpectEntry => {
          if (!isObject(item)) fail(`${where}: an entry is not an object`);
          for (const ek of Object.keys(item)) {
            if (!["name", "doc", "params", "input", "inputSchema", "result"].includes(ek)) fail(`${where}: an entry has the field ${ek}`);
          }
          if (typeof item.name !== "string") fail(`${where}: an entry has no string name`);
          const e: ExpectEntry = { name: item.name };
          if ("doc" in item) {
            if (item.doc !== null && typeof item.doc !== "string") fail(`${where}: an entry's doc`);
            e.doc = item.doc as string | null;
          }
          if ("params" in item) {
            if (!Array.isArray(item.params)) fail(`${where}: an entry's params is not a list`);
            e.params = item.params.map((p): ExpectEntryParam => {
              if (!isObject(p)) fail(`${where}: an entry param is not an object`);
              for (const pk of Object.keys(p)) {
                if (!["name", "type", "doc", "optional"].includes(pk)) fail(`${where}: an entry param has the field ${pk}`);
              }
              if ((p.name !== null && typeof p.name !== "string") || typeof p.type !== "string" || typeof p.optional !== "boolean") {
                fail(`${where}: an entry param's name, type or optional`);
              }
              const ep: ExpectEntryParam = { name: p.name as string | null, type: p.type, optional: p.optional };
              if ("doc" in p) {
                if (p.doc !== null && typeof p.doc !== "string") fail(`${where}: an entry param's doc`);
                ep.doc = p.doc as string | null;
              }
              return ep;
            });
          }
          if ("input" in item) {
            if (item.input !== null && typeof item.input !== "string") fail(`${where}: an entry's input`);
            e.input = item.input as string | null;
          }
          if ("inputSchema" in item) e.inputSchema = { value: item.inputSchema };
          if ("result" in item) {
            if (typeof item.result !== "string") fail(`${where}: an entry's result`);
            e.result = item.result;
          }
          return e;
        });
        break;
      case "sites":
        if (!Array.isArray(val)) fail(`${where}: sites is not a list`);
        out.sites = val.map((s) => {
          if (!isObject(s)) fail(`${where}: a site is not an object`);
          for (const sk of Object.keys(s)) if (sk !== "class" && sk !== "span") fail(`${where}: a site has the field ${sk}`);
          if (typeof s.class !== "string" || !SITE_CLASSES.has(s.class)) fail(`${where}: a site has a bad class`);
          return { class: s.class, span: checkSpan(s.span, where) };
        });
        break;
      case "value":
        out.value = { value: val };
        break;
      case "analysis":
        if (Object.keys(v).length !== 1) fail(`${where}: an expect with analysis has another field`);
        checkAnalysis(val, where);
        out.analysis = val as JsonObject;
        break;
      case "description":
        out.description = { value: val };
        break;
      case "json":
        if (typeof val !== "string") fail(`${where}: json is not a string`);
        out.json = val;
        break;
      case "jsonFails":
        // f06 11.2 item 7: one of four codes, and never beside json or value.
        if (typeof val !== "string" || !JSON_FAILS.has(val)) fail(`${where}: jsonFails is not allocation-exceeded, wrong-kind, depth-exceeded or number-range`);
        if ("json" in v || "value" in v) fail(`${where}: jsonFails beside json or value`);
        out.jsonFails = val;
        break;
      case "truthy":
        if (typeof val !== "boolean") fail(`${where}: truthy is not a boolean`);
        out.truthy = val;
        break;
      case "steps":
      case "allocated":
        if (!isInt(val, 0)) fail(`${where}: ${k} is not a whole number of 0 or more`);
        out[k] = val;
        break;
      default:
        fail(`${where}: expect has the field ${k}`);
    }
  }
  return out;
}

function buildDiag(v: Json, where: string): ExpectDiagnostic {
  if (!isObject(v)) fail(`${where}: a diagnostic is not an object`);
  if (typeof v.code !== "string" || !/^[a-z]+(-[a-z0-9]+)*$/.test(v.code)) fail(`${where}: a diagnostic has no valid code`);
  const d: ExpectDiagnostic = { code: v.code };
  for (const [k, val] of Object.entries(v)) {
    switch (k) {
      case "code":
        break;
      case "class":
        if (typeof val !== "string" || !DIAG_CLASSES.has(val)) fail(`${where}: a diagnostic has a bad class`);
        d.class = val;
        break;
      case "span":
        d.span = val === null ? null : checkSpan(val, where);
        break;
      case "path":
        if (!Array.isArray(val) || val.length > 64 || !val.every((s) => typeof s === "string" || isInt(s, 0))) {
          fail(`${where}: a diagnostic has a bad path`);
        }
        d.path = val as (string | number)[];
        break;
      case "message":
        if (typeof val !== "string") fail(`${where}: a message is not a string`);
        d.message = val;
        break;
      case "data":
        d.data = { value: val };
        break;
      case "trace":
        d.trace = traceOf(val, where);
        break;
      default:
        fail(`${where}: a diagnostic has the field ${k}`);
    }
  }
  return d;
}

/** A case of package F12 (f12 7.1 to 7.4). */
function toolCase(header: JsonObject, raw: JsonObject, tools: string[], where: string, dir: string, opts: ReadOptions): Case {
  if (tools.length > 1) fail(`${where}: more than one of format, formatTemplate, complete and hover`);
  const kind = tools[0] as "format" | "formatTemplate" | "complete" | "hover";
  const text = raw[kind];
  if (typeof text !== "string") fail(`${where}: ${kind} is not a string`);
  // 7.4 item 1: the field counts with source, file, template, conform, render and runner as one.
  const merged: JsonObject = Object.create(null);
  for (const [k, v] of Object.entries(header)) if (!["cases", "source", "file", "template", "conform", "render", "runner"].includes(k)) merged[k] = v;
  for (const [k, v] of Object.entries(raw)) merged[k] = v;
  const allowed = kind === "format" || kind === "formatTemplate" ? FORMAT_ALLOWED : [...ASSIST_ALLOWED, kind];
  for (const k of Object.keys(merged)) if (!allowed.includes(k)) fail(`${where}: a ${kind} case has the field ${k}`);
  if ((kind === "complete" || kind === "hover") && [...text].filter((c) => c === "\u2038").length !== 1) fail(`${where}: the caret does not stand exactly once`);
  let expect: Expect = { kind: "result" };
  if ("expect" in raw) expect = toolExpect(raw.expect, kind, where);
  const c: Case = { name: raw.name as string, source: "", expect, tool: { kind, text }, dir };
  if ("env" in merged) c.env = merged.env as string;
  if ("vars" in merged) c.vars = merged.vars as JsonObject;
  if ("version" in merged) c.version = merged.version as string;
  if ("opaque" in merged) c.opaque = merged.opaque as string[];
  if ("methods" in merged) {
    c.methods = {};
    for (const [k, v] of Object.entries(merged.methods as JsonObject)) c.methods[k] = toStub(v);
  }
  if ("functions" in merged) {
    c.functions = {};
    for (const [k, v] of Object.entries(merged.functions as JsonObject)) c.functions[k] = toStub(v);
  }
  if ("removed" in merged) c.removed = merged.removed as string[];
  if ("groups" in merged) c.groups = merged.groups as string[];
  if ("types" in merged) c.types = merged.types as Case["types"];
  if ("returns" in merged) c.returns = merged.returns as string;
  const docs = checkDocs(merged, where);
  if (docs !== undefined) c.docs = docs;
  // f12 7.1, 7.2: of limits, a tool uses source alone.
  if ("limits" in merged) c.limits = { ...(merged.limits as object) };
  if ("skip" in raw) c.skip = raw.skip as string;
  if ("expect" in raw) c.rawExpect = raw.expect;
  void opts;
  return c;
}

function toolExpect(v: Json, kind: string, where: string): Expect {
  if (!isObject(v)) fail(`${where}: expect is not an object`);
  const format = kind === "format" || kind === "formatTemplate";
  if ("phase" in v) {
    const e = buildExpect(v, where);
    if (e.kind !== "failure" || e.phase !== (format ? "parse" : "declare")) fail(`${where}: a ${kind} case expects a failure of another phase`);
    return e;
  }
  const keys = Object.keys(v);
  if (format) {
    if (keys.length !== 1 || typeof v.formatted !== "string") fail(`${where}: a format result is an object with formatted`);
    return { kind: "formatted", formatted: v.formatted };
  }
  if (kind === "complete") {
    if (keys.length !== 1 || !isObject(v.completion)) fail(`${where}: a completion result is an object with completion`);
    const c = v.completion;
    if (!Object.keys(c).every((k) => k === "span" || k === "items") || !Array.isArray(c.items)) fail(`${where}: a completion has span and items`);
    const span = checkSpan(c.span, where);
    const items = c.items.map((it) => {
      if (!isObject(it)) fail(`${where}: a candidate is not an object`);
      for (const k of Object.keys(it)) if (!["label", "kind", "detail", "insert"].includes(k)) fail(`${where}: a candidate has the field ${k}`);
      if (typeof it.label !== "string" || typeof it.kind !== "string" || !CANDIDATE_KINDS.has(it.kind)) fail(`${where}: a candidate's label or kind`);
      if ("detail" in it && it.detail !== null && typeof it.detail !== "string") fail(`${where}: a candidate's detail`);
      if ("insert" in it && typeof it.insert !== "string") fail(`${where}: a candidate's insert`);
      const out: { label: string; kind: string; detail?: string | null; insert?: string } = { label: it.label, kind: it.kind };
      if ("detail" in it) out.detail = it.detail as string | null;
      if ("insert" in it) out.insert = it.insert as string;
      return out;
    });
    return { kind: "completion", span, items };
  }
  if (keys.length !== 1 || !("hover" in v)) fail(`${where}: a hover result is an object with hover`);
  const h = v.hover;
  if (h === null) return { kind: "hover", hover: null };
  if (!isObject(h)) fail(`${where}: hover is not an object or null`);
  for (const k of Object.keys(h)) if (!["kind", "span", "type", "signature", "doc", "declaration"].includes(k)) fail(`${where}: a hover record has the field ${k}`);
  if (typeof h.kind !== "string" || !HOVER_KINDS.has(h.kind)) fail(`${where}: a hover record's kind`);
  const out: { kind: string; span: LineSpan; type?: string | null; signature?: string | null; doc?: string | null; declaration?: LineSpan | null } = { kind: h.kind, span: checkSpan(h.span, where) };
  for (const k of ["type", "signature", "doc"] as const) {
    if (k in h) {
      if (h[k] !== null && typeof h[k] !== "string") fail(`${where}: a hover record's ${k}`);
      out[k] = h[k] as string | null;
    }
  }
  if ("declaration" in h) out.declaration = h.declaration === null ? null : checkSpan(h.declaration, where);
  return { kind: "hover", hover: out };
}
