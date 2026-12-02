// The JSON form of package F9 (f09 1.1): no white space, keys in code point
// order, numbers in the rendering of 01 6.3, an opaque value written as a case
// file writes it. Used by the report (f09 6) and by update mode (f09 4.5).

import { boundedJson, jsonFits, maxWeight } from "../value/bounded.ts";
import type { JsonHooks } from "../value/bounded.ts";
import { numberToText } from "../value/number.ts";
import { BAD_NUMBER, Classifier, compareText, jsonString, mapGet, readHost, sortedMapKeys } from "../value/value.ts";
import type { Json } from "./json.ts";

/** An opaque value of a case file: its type and id (03 3.10.3 item 7). */
export interface OpaqueLike {
  readonly type: string;
  readonly id: number;
}

/** The JSON form of case-file data. */
export function jsonForm(v: Json): string {
  if (v === null) return "null";
  if (typeof v === "boolean") return String(v);
  if (typeof v === "number") return numberToText(v);
  if (typeof v === "string") return jsonString(v);
  if (Array.isArray(v)) return "[" + v.map(jsonForm).join(",") + "]";
  const keys = Object.keys(v).sort(compareText);
  return "{" + keys.map((k) => jsonString(k) + ":" + jsonForm(v[k])).join(",") + "}";
}

/** The JSON form of a value of the language. `opaqueOf` tells an opaque value of a case file. */
export function valueForm(v: unknown, cls: Classifier, opaqueOf: (x: unknown) => OpaqueLike | null): string {
  v = readHost(v);
  if (v === BAD_NUMBER) return "null";
  const o = opaqueOf(v);
  if (o !== null) return `{"$opaque":{"id":${numberToText(o.id)},"type":${jsonString(o.type)}}}`;
  switch (cls.kind(v)) {
    case "null":
      return "null";
    case "bool":
      return String(v);
    case "number":
      return numberToText(v as number);
    case "string":
      return jsonString(v as string);
    case "list":
      return "[" + (v as unknown[]).map((x) => valueForm(x, cls, opaqueOf)).join(",") + "]";
    case "map": {
      const mk = sortedMapKeys(v as object);
      return "{" + mk.keys.map((wf, i) => jsonString(wf) + ":" + valueForm(mapGet(v as object, mk.raw === null ? wf : mk.raw[i]), cls, opaqueOf)).join(",") + "}";
    }
    default:
      return "null";
  }
}

/** The words a report writes for a value too large to write (f09 6.2 item 4). */
export const TOO_LARGE = "a value too large to write";

/**
 * Lists and maps nested this deep in a value are written `null` by the bounded
 * forms, as the line of the `outcome` command writes them: their writer's
 * recursion stays within the host stack.
 */
const FORM_DEPTH = 1101;

function formHooks(cls: Classifier, opaqueOf: (x: unknown) => OpaqueLike | null): JsonHooks {
  return {
    kind: (x) => (opaqueOf(x) !== null ? "opaque" : cls.kind(x)),
    opaque: (x) => {
      const o = opaqueOf(x);
      return o === null ? "null" : `{"$opaque":{"id":${numberToText(o.id)},"type":${jsonString(o.type)}}}`;
    },
    badNumber: () => "null",
    maxDepth: FORM_DEPTH,
    deep: () => "null",
  };
}

/**
 * The JSON form of a value of the language, or null when its size passes
 * `limit` units (f09 6.2 item 4). The writer stops at the limit: it does not
 * walk the rest of the value.
 */
export function boundedValueForm(v: unknown, cls: Classifier, opaqueOf: (x: unknown) => OpaqueLike | null, limit: number): string | null {
  return boundedJson(v, formHooks(cls, opaqueOf), maxWeight(limit));
}

/** Whether the size of a value's JSON form is at most `limit` units (f09 6.2 item 4). It makes no text. */
export function valueFormFits(v: unknown, cls: Classifier, opaqueOf: (x: unknown) => OpaqueLike | null, limit: number): boolean {
  return jsonFits(v, formHooks(cls, opaqueOf), maxWeight(limit));
}

/**
 * A value of the language as case-file data, or null when it holds a map keyed
 * `$opaque` (f09 4.3). A list or map nested as deep as the bounded forms stop
 * is written `null`, as they write it: so a cyclic or very deep host value
 * ends, and its data nests deeper than a case file may (`03-host.md` 3.10.1
 * item 4), which update mode refuses.
 */
export function valueData(v: unknown, cls: Classifier, opaqueOf: (x: unknown) => OpaqueLike | null): { ok: true; data: Json } | { ok: false } {
  let bad = false;
  const walk = (x: unknown, depth: number): Json => {
    x = readHost(x);
    if (x === BAD_NUMBER) return null;
    const o = opaqueOf(x);
    if (o !== null) return { $opaque: { type: o.type, id: o.id } };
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
        if (depth >= FORM_DEPTH) return null;
        return (x as unknown[]).map((y) => walk(y, depth + 1));
      case "map": {
        if (depth >= FORM_DEPTH) return null;
        const out: { [k: string]: Json } = Object.create(null);
        const mk = sortedMapKeys(x as object);
        for (let i = 0; i < mk.keys.length; i++) {
          const wf = mk.keys[i];
          const raw = mk.raw === null ? wf : mk.raw[i];
          if (wf === "$opaque") bad = true;
          out[wf] = walk(mapGet(x as object, raw), depth + 1);
        }
        return out;
      }
      default:
        bad = true;
        return null;
    }
  };
  const data = walk(v, 0);
  return bad ? { ok: false } : { ok: true, data };
}
