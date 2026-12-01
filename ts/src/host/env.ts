// The environment (03 3.3) and its declaration errors (03 3.3.4, 05 19.5).
//
// An implementation with no type checker parses every type text by the
// grammar (03 3.3.1 item 2) and applies the rules of names. The rules beyond the
// grammar (two records, an undeclared type name, depth, a key written twice)
// need the type checker and are not applied here.

import type { Diagnostic } from "../syntax/diagnostic.ts";
import { isName, isReserved } from "../syntax/token.ts";
import { parseEnvRecord, parseSignature, parseType } from "../types/typetext.ts";
import type { SigNode, TypeNode } from "../types/typetext.ts";
import { ANY, depth, fromNode, PairLimit, refsReached, refType, sameType, SIZE_LIMIT, soleRef, typeSize, TypeError as TypeRuleError, variantsOver } from "../types/type.ts";
import type { Ref, Type } from "../types/type.ts";
import { SchemaError, typeOfSchema, variableRootName } from "../types/schema.ts";
import { resolveList } from "../types/list.ts";
import type { ListItem } from "../types/list.ts";
import type { TypeDiag } from "../types/resolve.ts";
import { FUNCTIONS, GROUP_CONSTANTS, GROUP_FUNCTIONS, GROUPS, METHODS } from "../library/registry.ts";
import type { SchemaOption } from "../types/schema.ts";
import { opaqueNamesIn } from "./type.ts";

/** The newest version of the specification this implementation offers. */
export const VERSION = "3.0";
export const SUPPORTED_VERSIONS: ReadonlySet<string> = new Set(["3.0"]);

/** The six check classes (05 17). */
export const CHECK_CLASSES: ReadonlySet<string> = new Set(["constant-condition", "dynamic", "index", "divide", "value", "host"]);

/** Namespaces reserved for the library (03 3.3.3 item 3). */
export const RESERVED_NAMESPACES: ReadonlySet<string> = new Set(["json", "time", "math", "base64", "regexp"]);

export interface Limits {
  steps: number | null; // null: off
  allocation: number | null;
  depth: number;
  /** The links of one chain the check allows (03 3.6.1, 05 20.9): 1 to 256. */
  chain: number;
  /** The variants of one union in a program type (03 3.6.1, f05 2.6): 1 to 256. */
  variants: number;
  /** The spreads and computed keys of one map literal (03 3.6.1, 05 20.9): 0 to 32. */
  merges: number;
}

export const DEFAULT_LIMITS: Limits = { steps: 1_000_000, allocation: 1_000_000, depth: 200, chain: 256, variants: 256, merges: 32 };

/** The largest depth limit a host may set (03 3.6.1). */
export const MAX_DEPTH = 400;

/** The range a host may set for each of the three counts of 05 20.9 (03 3.6.1): the default is the most. */
export const COUNT_LIMITS: Readonly<Record<"chain" | "variants" | "merges", { min: number; max: number }>> = {
  chain: { min: 1, max: 256 },
  variants: { min: 1, max: 256 },
  merges: { min: 0, max: 32 },
};

/**
 * The names a signature's type text is read against: the opaque type names
 * and the named types (f04 3.3).
 */
export interface TypeScope {
  opaque: ReadonlySet<string>;
  named: ReadonlyMap<string, Type>;
}

export interface FunctionDecl {
  name: string; // with its namespace, as `geo.distance`
  namespace: string | null;
  sig: SigNode;
  signature: string;
  /**
   * For a function a child environment inherits, the names of the
   * environment that declared it: its signature keeps the types it had there
   * (f04 3.4 item 1). Absent, the environment's own names.
   */
  scope?: TypeScope;
}

export interface MethodDecl {
  type: string;
  name: string;
  sig: SigNode;
  signature: string;
  /** As FunctionDecl.scope, for a method a child environment inherits. */
  scope?: TypeScope;
}

/** What a case or a host declares (03 3.3.1), in its portable form. */
export interface Declarations {
  version?: string;
  env?: string; // one record type: the variables
  /** Variables each declared by its own type text, as a description gives them (f01 5.4). */
  variableTexts?: Record<string, string>;
  /** Variables declared by JSON Schema (f01 2). */
  schemas?: Record<string, { schema: unknown; options?: SchemaOption[] }>;
  /** Variables each declared by a type the host built (05 Part E, E.3 `varType`). */
  varTypes?: Record<string, Type>;
  /** Library entries the environment does not have (03 3.3.1). */
  removed?: string[];
  /** Package F6: the opt-in groups that are on (f06 2.1). */
  groups?: string[];
  /** Variables a child environment keeps from its parent, with their types (03 3.3.2). */
  inherited?: ReadonlyMap<string, { node: TypeNode; type: Type | undefined }>;
  opaque?: string[];
  /** Package F4: named types, in the order declared (f04 3.1). */
  types?: NamedTypeDecl[];
  /** Named types a child environment keeps from its parent, resolved (f04 3.4). */
  inheritedTypes?: ReadonlyMap<string, Type>;
  methods?: Record<string, string>;
  functions?: Record<string, string>; // name -> signature
  /** The functions a child environment inherits, by name: the names their signatures are read against (f04 3.4). */
  functionScopes?: ReadonlyMap<string, TypeScope>;
  /** As functionScopes, for the methods a child inherits, by `Type.method`. */
  methodScopes?: ReadonlyMap<string, TypeScope>;
  reject?: string[];
  returns?: string;
  limits?: Partial<Limits>;
  /** Package F14: host facts of the kind someNotNull, each the list of its members (f14 2). */
  facts?: string[][];
  /** Host facts a child environment keeps from its parent (f14 2.6). */
  inheritedFacts?: string[][];
}

/** A named type by type text, or by JSON Schema with F1's options (f04 3.1, 9.1). */
export type NamedTypeDecl = { name: string; type: string } | { name: string; schema: unknown; options?: SchemaOption[] } | { name: string; typeOf: Type };

export interface Environment {
  version: string;
  variables: Map<string, TypeNode>;
  /** The variables' types, by the checker's rules (05 19.5). */
  variableTypes: Map<string, Type>;
  /** The library entries removed (03 3.3.1). */
  removed: Set<string>;
  /** Package F6: the groups that are on (f06 2.1). */
  groups: Set<string>;
  functions: Map<string, FunctionDecl>;
  namespaces: Set<string>;
  opaque: Set<string>;
  /** Package F4: the named types, in the order declared, each resolved (f04 3.1). */
  named: Map<string, Type>;
  /** Package F17: the recursive types the declarations reach, one for each name (f17 12.4). */
  recursive: Map<string, Ref>;
  methods: Map<string, MethodDecl>; // key "Type.method"
  reject: Set<string>;
  limits: Limits;
  /** The expected result: a type, the word condition, or nothing. */
  returns: TypeNode | "condition" | null;
  /** The library functions the environment has. */
  library: ReadonlySet<string>;
  /** Package F14: the host facts someNotNull, each the list of its members as declared (f14 2). */
  facts: string[][];
}

export type DeclareResult = { ok: true; env: Environment } | { ok: false; diagnostics: Diagnostic[] };

function diag(code: string, message: string): Diagnostic {
  return { phase: "declare", code, message };
}

/** Why a named type of a list fails (f17 12.2), as the message of its bad-type. */
function listMessage(d: TypeDiag): string {
  switch (d.code) {
    case "undefined-name": return `${String(d.params.name)} is not a declared type`;
    case "circular-type":
      switch (d.template) {
        case "union": return `the reference ${String(d.params.name)} stands beside a type of its kind`;
        case "field": return `the reference ${String(d.params.name)} shares a kind with another type of the same field in another variant`;
        case "any": return `${String(d.params.name)} refers to itself, but its type is any`;
      }
      return `${String(d.params.name)} is itself with no list, record or map between`;
    case "untagged-union": return "records that form no tagged union in one type";
    case "check-limit":
      switch (d.template) {
        case "depth": return "a type deeper than 64";
        case "variants": return "a union of more than 256 variants";
        case "size": return "a type larger than 100,000";
      }
      return "a comparison of types went past 4,096 pairs";
  }
  return String(d.params.message ?? d.code);
}

function hasFn(t: SigNode): boolean {
  return t.params.some((p) => p.type.t === "fn");
}

function hasVar(n: TypeNode): boolean {
  switch (n.t) {
    case "var": return true;
    case "list": return hasVar(n.elem);
    case "map": return hasVar(n.rest);
    case "record": return n.fields.some((f) => hasVar(f.type)) || (typeof n.rest !== "string" && hasVar(n.rest));
    case "union": return n.alts.some(hasVar);
    default: return false;
  }
}

/**
 * 05 19.2, 19.5, R434: in a parameter type of a host function or opaque method
 * signature, a `Type` union that contains a `Var` at any depth may have no
 * alternative beside it other than the literal keyword `null`.
 */
function validParamVars(n: TypeNode): boolean {
  switch (n.t) {
    case "list": return validParamVars(n.elem);
    case "map": return validParamVars(n.rest);
    case "record": return n.fields.every((f) => validParamVars(f.type)) && (typeof n.rest === "string" || validParamVars(n.rest));
    case "union": {
      if (!n.alts.some(hasVar)) return true;
      const nonNull = n.alts.filter((a) => !(a.t === "word" && a.word === "null"));
      return nonNull.length === 1 && validParamVars(nonNull[0]);
    }
    default: return true;
  }
}

/**
 * Build a child of the base environment from declarations. `library` is the
 * set of library function names the environment has.
 */
export function declare(d: Declarations, library: ReadonlySet<string>): DeclareResult {
  const errs: Diagnostic[] = [];
  const env: Environment = {
    version: VERSION,
    variables: new Map(),
    variableTypes: new Map(),
    removed: new Set(d.removed ?? []),
    groups: new Set(),
    functions: new Map(),
    namespaces: new Set(),
    opaque: new Set(),
    named: new Map(),
    recursive: new Map(),
    methods: new Map(),
    reject: new Set(["constant-condition"]),
    limits: { ...DEFAULT_LIMITS, ...(d.limits ?? {}) },
    returns: null,
    library,
    facts: [],
  };

  // 03 3.3.4: `bad-limit`.
  for (const [k, v] of Object.entries(d.limits ?? {})) {
    if (k === "depth") {
      if (typeof v !== "number" || !Number.isSafeInteger(v) || v < 1 || v > MAX_DEPTH) {
        errs.push(diag("bad-limit", `the depth limit must be a whole number from 1 to ${MAX_DEPTH}`));
      }
    } else if (k === "chain" || k === "variants" || k === "merges") {
      const { min, max } = COUNT_LIMITS[k];
      if (typeof v !== "number" || !Number.isSafeInteger(v) || v < min || v > max) {
        errs.push(diag("bad-limit", `the ${k} limit must be a whole number from ${min} to ${max}`));
      }
    } else if (v !== null && (typeof v !== "number" || !Number.isSafeInteger(v) || v < 0)) {
      errs.push(diag("bad-limit", `the ${k} limit must be a whole number of 0 or more, or off`));
    }
  }

  if (d.version !== undefined) {
    if (!SUPPORTED_VERSIONS.has(d.version)) errs.push(diag("unsupported-version", `version ${d.version} is not offered`));
    else env.version = d.version;
  }

  // A removed entry is named `len` or `string.repeat` (03 3.3.1); any other name is `bad-name` (03 3.3.4).
  for (const name of d.removed ?? []) {
    const dot = name.indexOf(".");
    // f06 2.6 item 2: an entry or a constant of a group by its full name.
    const ok = dot < 0
      ? FUNCTIONS.has(name)
      : GROUP_FUNCTIONS.has(name) || GROUP_CONSTANTS.has(name) || METHODS.get(name.slice(0, dot))?.has(name.slice(dot + 1)) === true;
    if (!ok) errs.push(diag("bad-name", `${name} is no entry of the library`));
  }

  // f06 2.1 item 3: a name that is not one of the four groups is bad-name.
  for (const g of d.groups ?? []) {
    if (!GROUPS.has(g)) errs.push(diag("bad-name", `${JSON.stringify(g)} is not a group`));
    else env.groups.add(g);
  }

  for (const name of d.opaque ?? []) {
    if (!/^[A-Z][A-Za-z0-9_]+$/.test(name)) errs.push(diag("bad-name", `${name} is not an opaque type name`));
    else if (env.opaque.has(name)) errs.push(diag("name-clash", `the opaque type ${name} is declared twice`));
    else env.opaque.add(name);
  }

  // Package F4: named types, each resolved in its turn (f04 3.1, 3.2).
  for (const [name, t] of d.inheritedTypes ?? []) {
    // f04 3.4 item 2: a child's opaque type with the name of a parent's named type.
    if (env.opaque.has(name)) errs.push(diag("name-clash", `${name} is a named type and an opaque type`));
    else env.named.set(name, t);
  }
  // Package F17: the named types form one list (f17 12.4), so a named type may name itself and any other.
  const childNamed = new Set<string>();
  const items: ListItem[] = [];
  const failedTypes = new Set<string>();
  for (const nt of d.types ?? []) {
    const name = nt.name;
    if (!/^[A-Z][A-Za-z0-9_]+$/.test(name)) {
      errs.push(diag("bad-name", `${name} is not a type name`));
      continue;
    }
    if (childNamed.has(name) || env.opaque.has(name) || (env.named.has(name) && !d.inheritedTypes?.has(name))) {
      errs.push(diag("name-clash", `the type name ${name} is declared twice`));
      continue;
    }
    childNamed.add(name);
    try {
      if ("type" in nt) {
        const p = parseType(nt.type);
        if (!p.ok) throw new TypeRuleError(p.message);
        items.push({ name, node: p.node });
        continue;
      }
      let t: Type;
      if ("typeOf" in nt) {
        t = nt.typeOf;
        for (const n of opaqueNamesIn(t)) if (!env.opaque.has(n)) throw new TypeRuleError(`${n} is not a declared opaque type`);
      } else {
        // f17 12.4 item 2: a recursive root takes the named type's name.
        t = typeOfSchema(nt.schema, nt.options ?? [], name);
      }
      if (depth(t, 70) > 64) throw new TypeRuleError("a type deeper than 64");
      if (variantsOver(t)) throw new TypeRuleError("a union of more than 256 variants");
      if (typeSize(t) > SIZE_LIMIT) throw new TypeRuleError("a type larger than 100,000");
      items.push({ name, fixed: t });
    } catch (e) {
      if (!(e instanceof TypeRuleError) && !(e instanceof SchemaError)) throw e;
      failedTypes.add(name);
      errs.push(diag("bad-type", `the named type ${name}: ${e.message}`));
    }
  }
  {
    // f17 12.2 item 1: a name names the environment's own named type of that name; any other names a type outside.
    const index = new Map(items.map((it, i) => [it.name, i]));
    const outer = { opaque: env.opaque, named: new Map(env.named) };
    const r = resolveList(items, (name) => index.get(name) ?? (failedTypes.has(name) ? null : env.opaque.has(name) || env.named.has(name) ? -1 : null), outer);
    for (let i = 0; i < items.length; i++) {
      const name = items[i].name;
      const t = r.types[i];
      if (t === undefined) {
        // f17 12.4: each error of 12.2 is bad-type, one for each named type it fails.
        const why = r.diagnostics[i].length > 0 ? listMessage(r.diagnostics[i][0]) : "another named type it is resolved with fails";
        env.named.delete(name);
        errs.push(diag("bad-type", `the named type ${name}: ${why}`));
        continue;
      }
      env.named.set(name, t);
    }
  }

  // A child's inherited variables: their types were given when the parent was built.
  const inheritedVars = new Set<string>();
  for (const [name, v] of d.inherited ?? []) {
    env.variables.set(name, v.node);
    if (v.type !== undefined) {
      env.variableTypes.set(name, v.type);
      inheritedVars.add(name);
    }
  }

  if (d.env !== undefined) {
    const t = parseEnvRecord(d.env);
    if (!t.ok) errs.push(diag("bad-type", `the variables' type: ${t.message}`));
    else if (t.node.t !== "record") errs.push(diag("bad-type", "the variables are not declared as one record type"));
    else {
      for (const f of t.node.fields) {
        if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(f.key) || !isName(f.key)) {
          errs.push(diag("bad-name", `${JSON.stringify(f.key)} is not a name`));
        } else if (env.variables.has(f.key)) {
          errs.push(diag("name-clash", `the variable ${f.key} is declared twice`));
        } else {
          env.variables.set(f.key, f.type);
        }
      }
    }
  }

  const variableName = (name: string): boolean => {
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name) || !isName(name)) {
      errs.push(diag("bad-name", `${JSON.stringify(name)} is not a name`));
      return false;
    }
    if (env.variables.has(name)) {
      errs.push(diag("name-clash", `the variable ${name} is declared twice`));
      return false;
    }
    return true;
  };
  for (const [name, text] of Object.entries(d.variableTexts ?? {})) {
    const t = parseType(text);
    if (!t.ok) {
      errs.push(diag("bad-type", `the type of ${name}: ${t.message}`));
      continue;
    }
    if (variableName(name)) env.variables.set(name, t.node);
  }
  // f01 2: a variable declared by schema; its type is mapped now, the schema not kept.
  const schemaVars = inheritedVars;
  for (const [name, decl] of Object.entries(d.schemas ?? {})) {
    if (!variableName(name)) continue;
    env.variables.set(name, { t: "word", word: "any" });
    schemaVars.add(name);
    try {
      // f17 12.4 item 2: a recursive root takes the variable's name, its first letter upper-cased.
      env.variableTypes.set(name, typeOfSchema(decl.schema, decl.options ?? [], variableRootName(name)));
    } catch (e) {
      if (!(e instanceof SchemaError)) throw e;
      errs.push(diag("bad-type", `the schema of ${name}: ${e.message}`));
    }
  }

  // 05 Part E, E.3: a variable declared by a type the host built; it may name only declared opaque types.
  for (const [name, t] of Object.entries(d.varTypes ?? {})) {
    if (!variableName(name)) continue;
    env.variables.set(name, { t: "word", word: "any" });
    schemaVars.add(name);
    const bad = [...opaqueNamesIn(t)].find((n) => !env.opaque.has(n));
    if (bad !== undefined) errs.push(diag("bad-type", `the type of ${name}: ${bad} is not a declared opaque type`));
    else if (depth(t, 70) > 64) errs.push(diag("bad-type", `the type of ${name}: a type deeper than 64`));
    else if (variantsOver(t)) errs.push(diag("bad-type", `the type of ${name}: a union of more than 256 variants`));
    else if (typeSize(t) > SIZE_LIMIT) errs.push(diag("bad-type", `the type of ${name}: a type larger than 100,000`));
    else env.variableTypes.set(name, t);
  }

  for (const [full, signature] of Object.entries(d.functions ?? {})) {
    const parts = full.split(".");
    if (parts.length > 2 || !parts.every((p) => /^[A-Za-z_][A-Za-z0-9_]*$/.test(p) && p !== "_")) {
      errs.push(diag("bad-name", `${full} is not a function name`));
      continue;
    }
    if (parts.some((p) => isReserved(p))) {
      errs.push(diag("bad-name", `${full} uses a reserved word`));
      continue;
    }
    const namespace = parts.length === 2 ? parts[0] : null;
    if (namespace !== null && RESERVED_NAMESPACES.has(namespace)) {
      errs.push(diag("reserved-namespace", `the namespace ${namespace} is reserved for the library`));
      continue;
    }
    const s = parseSignature(signature);
    if (!s.ok) {
      errs.push(diag("bad-signature", `the signature of ${full}: ${s.message}`));
      continue;
    }
    if (hasFn(s.node)) {
      errs.push(diag("bad-signature", `${full} has a parameter of a function type`));
      continue;
    }
    if (namespace === null && library.has(full)) {
      errs.push(diag("name-clash", `${full} is a library function`));
      continue;
    }
    if (env.variables.has(full) && namespace === null) {
      errs.push(diag("name-clash", `${full} is declared as a variable and a function`));
      continue;
    }
    const scope = d.functionScopes?.get(full);
    env.functions.set(full, { name: full, namespace, sig: s.node, signature, ...(scope !== undefined ? { scope } : {}) });
    if (namespace !== null) env.namespaces.add(namespace);
  }
  for (const ns of env.namespaces) {
    if (env.variables.has(ns)) errs.push(diag("name-clash", `the variable ${ns} has the name of a namespace`));
    if (env.functions.has(ns)) errs.push(diag("name-clash", `the function ${ns} has the name of a namespace`));
  }
  // f06 2.2: a variable or a function with no namespace named like a group that is on.
  for (const g of env.groups) {
    if (env.variables.has(g)) errs.push(diag("name-clash", `the variable ${g} has the name of a group that is on`));
    if (env.functions.has(g)) errs.push(diag("name-clash", `the function ${g} has the name of a group that is on`));
  }

  for (const [key, signature] of Object.entries(d.methods ?? {})) {
    const dot = key.indexOf(".");
    const type = key.slice(0, dot);
    const name = key.slice(dot + 1);
    const s = parseSignature(signature);
    if (!s.ok) {
      errs.push(diag("bad-signature", `the method ${key}: ${s.message}`));
      continue;
    }
    if (hasFn(s.node)) {
      errs.push(diag("bad-signature", `the method ${key} has a parameter of a function type`));
      continue;
    }
    if (!env.opaque.has(type)) {
      errs.push(diag("bad-signature", `the receiver of ${key} is not a declared opaque type`));
      continue;
    }
    const scope = d.methodScopes?.get(key);
    env.methods.set(key, { type, name, sig: s.node, signature, ...(scope !== undefined ? { scope } : {}) });
  }

  if (d.reject !== undefined) {
    env.reject = new Set();
    for (const c of d.reject) {
      if (!CHECK_CLASSES.has(c)) errs.push(diag("bad-class", `${c} is not a check class`));
      else env.reject.add(c);
    }
  }

  if (d.returns !== undefined) {
    if (d.returns === "condition") env.returns = "condition";
    else {
      const t = parseType(d.returns);
      if (!t.ok) errs.push(diag("bad-type", `the expected result: ${t.message}`));
      else env.returns = t.node;
    }
  }

  // The errors in declared type text that only a type checker finds (05 19.5).
  const typeOf = (n: TypeNode, vars: boolean): Type => {
    const t = fromNode(n, { opaque: env.opaque, named: env.named, variable: vars ? () => ANY : undefined });
    if (depth(t, 70) > 64) throw new TypeRuleError("a type deeper than 64");
    if (variantsOver(t)) throw new TypeRuleError("a union of more than 256 variants");
    if (typeSize(t) > SIZE_LIMIT) throw new TypeRuleError("a type larger than 100,000");
    return t;
  };
  const nodesOf = (sig: SigNode): TypeNode[] => [
    ...sig.params.flatMap((p) => (p.type.t === "fn" ? [...p.type.params.map((q) => q.type), ...(p.type.result === "unknown" ? [] : [p.type.result])] : [p.type])),
    sig.result,
  ];
  for (const [name, node] of env.variables) {
    if (schemaVars.has(name)) continue;
    try {
      env.variableTypes.set(name, typeOf(node, false));
    } catch (e) {
      // f17 12.5 item 7: a computation past the bound of 4,096 pairs in an environment is bad-type.
      if (!(e instanceof TypeRuleError) && !(e instanceof PairLimit)) throw e;
      errs.push(diag("bad-type", `the type of ${name}: ${e.message}`));
    }
  }
  for (const fn of [...env.functions.values(), ...env.methods.values()]) {
    // An inherited signature was read against its own names when the parent was built.
    if (fn.scope !== undefined) continue;
    let bad = false;
    for (const p of fn.sig.params) {
      if (p.type.t !== "fn" && !validParamVars(p.type)) {
        errs.push(diag("bad-signature", `the signature of ${fn.name}: a type variable in a parameter union may stand only beside null`));
        bad = true;
        break;
      }
    }
    if (bad) continue;
    for (const n of nodesOf(fn.sig)) {
      try {
        typeOf(n, true);
      } catch (e) {
        if (!(e instanceof TypeRuleError) && !(e instanceof PairLimit)) throw e;
        // 03 3.3.4: every error in a host signature or a method's text is bad-signature.
        errs.push(diag("bad-signature", `the signature of ${fn.name}: ${e.message}`));
        break;
      }
    }
  }
  if (env.returns !== null && env.returns !== "condition") {
    try {
      typeOf(env.returns, false);
    } catch (e) {
      if (!(e instanceof TypeRuleError) && !(e instanceof PairLimit)) throw e;
      errs.push(diag("bad-type", `the expected result: ${e.message}`));
    }
  }

  // f17 12.4: the recursive types the declarations reach. Two of one name are one type, or name-clash.
  {
    // One walk from every root: each type is visited once, however many roots reach it. An
    // environment's own signatures reach only its named types; an inherited one may reach a
    // recursive type of its parent that the child's names no longer hold.
    const inheritedSigs: Type[] = [];
    for (const fn of [...env.functions.values(), ...env.methods.values()]) {
      if (fn.scope === undefined) continue;
      for (const n of nodesOf(fn.sig)) inheritedSigs.push(fromNode(n, { opaque: fn.scope.opaque, named: fn.scope.named, variable: () => ANY }));
    }
    const reached = refsReached([...env.named.values(), ...env.variableTypes.values(), ...inheritedSigs]);
    const same = (a: Ref, b: Ref): boolean => {
      if (a === b) return true;
      try {
        return sameType(refType(a), refType(b));
      } catch (e) {
        if (e instanceof PairLimit) return false;
        throw e;
      }
    };
    // A name is name-clash once, however many types bear it (item 2, R305).
    const clashed = new Set<string>();
    for (const r of reached) {
      if (r.def === undefined) continue;
      const known = env.recursive.get(r.name);
      if (known === undefined) env.recursive.set(r.name, r);
      else if (!clashed.has(r.name) && !same(known, r)) {
        clashed.add(r.name);
        errs.push(diag("name-clash", `two recursive types are named ${r.name}`));
      }
    }
    for (const [name, r] of env.recursive) {
      if (clashed.has(name)) continue;
      // One with an opaque type's name is name-clash, as a named type with one is (item 2, F4 3.2, R315).
      if (env.opaque.has(name)) {
        clashed.add(name);
        errs.push(diag("name-clash", `the recursive type ${name} has the name of an opaque type`));
        continue;
      }
      const t = env.named.get(name);
      if (t === undefined) continue;
      const s = soleRef(t);
      if (s === null || s.name !== name || !same(s, r)) {
        clashed.add(name);
        errs.push(diag("name-clash", `the recursive type ${name} has the name of a named type`));
      }
    }
  }

  // f14 2.5: a host fact names one or more variables of the environment, each once.
  env.facts.push(...(d.inheritedFacts ?? []));
  for (const members of d.facts ?? []) {
    let ok = true;
    if (members.length === 0) {
      errs.push(diag("bad-name", "a host fact names no variable"));
      ok = false;
    }
    const seen = new Set<string>();
    for (const m of members) {
      if (!env.variables.has(m)) {
        errs.push(diag("bad-name", `the host fact names ${JSON.stringify(m)}, which is no variable of the environment`));
        ok = false;
      } else if (seen.has(m)) {
        errs.push(diag("bad-name", `the host fact names the variable ${m} twice`));
        ok = false;
      }
      seen.add(m);
    }
    if (ok) env.facts.push([...members]);
  }

  return errs.length > 0 ? { ok: false, diagnostics: errs } : { ok: true, env };
}
