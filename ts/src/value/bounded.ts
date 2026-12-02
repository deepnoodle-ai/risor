// A JSON writer with a limit of size (03-host.md 3.2.4 items 1 and 2).
//
// A run can build, for a few units, a value whose parts are shared: with
// `const a = [b, b]` at each of 30 levels the text is written at the size of
// the tree. So the writer takes the most UTF-16 code units its text may weigh
// and stops as soon as the text passes it: its work and its memory are bounded
// by the limit, not by the value.
//
// It makes two passes. The first counts the weight of the text and keeps none
// of it. It remembers the weight of each list and map it has counted, so a part
// that stands at many places is counted once: the 30-level list is refused
// after some 30 lists are counted. The second pass writes the text, and is made
// only when the first found that it fits. It counts again, so a host value that
// changes while it is read (a getter, a Proxy) still cannot pass the limit.
//
// The first pass meets each failure (an opaque value, nesting too deep, a host
// number that cannot enter the language) at the place the second would, and
// passes the limit at the place the second would: a remembered part is used
// only where it cannot reach the depth limit, and it holds no failure, or its
// count would not have ended.
//
// Host data is bounded the same way. A string is tested by its length before
// it is read, since making it well formed keeps its length. A map is refused
// before its keys are collected and sorted when they alone cannot fit: each
// entry weighs at least its key's length and 5 (two quotes, a colon, a value of
// one code unit, a comma or a brace). So a map that cannot fit may be refused
// before an opaque value or a depth inside it is met (03 3.2.4 item 2).

import { numberToText } from "./number.ts";
import { BAD_NUMBER, jsonString, mapGet, readHost, sortedMapKeysWithin } from "./value.ts";
import type { Kind, MapKeys } from "./value.ts";

/** The default text limit and copy limit: the default allocation limit, in units (03 3.2.4 item 1). */
export const DEFAULT_SIZE_LIMIT = 1_000_000;

/** The most a text may weigh under a limit of size in units (02-evaluation.md 4): 64 L + 63. Infinity when off. */
export function maxWeight(limit: number): number {
  return limit === Infinity ? Infinity : 64 * limit + 63;
}

/** How a writer reads a value, and what it writes or throws where the JSON form has no text. */
export interface JsonHooks {
  /** The kind of a value read from the host (`readHost`), never BAD_NUMBER. */
  kind(v: unknown): Kind;
  /** The text of an opaque value, or throws. */
  opaque(v: unknown): string;
  /** The text of a host number that cannot enter the language, or throws. */
  badNumber(): string;
  /** A list or map at this depth, or deeper, calls `deep`. The value given is at depth 0. */
  readonly maxDepth: number;
  /** The text of a list or map nested too deep, or throws. */
  deep(): string;
}

/** The weight of a string's JSON form (01 12), without making it. */
export function quotedWeight(s: string): number {
  let n = s.length + 2;
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c < 0x20) n += c === 0x08 || c === 0x0c || c === 0x0a || c === 0x0d || c === 0x09 ? 1 : 5;
    else if (c === 0x22 || c === 0x5c) n += 1;
  }
  return n;
}

/** Thrown inside a pass when the text passes the most it may weigh. */
const PAST: unique symbol = Symbol("past the limit");

/**
 * The keys of a map in code point order, when a text with `room` code units
 * left can hold them: its text weighs at least 1 + the sum of each key's length
 * + 5. Throws PAST otherwise, before the rest of the keys are read.
 */
function keysIn(o: object, room: number): MapKeys {
  const mk = sortedMapKeysWithin(o, room - 1, (k) => k.length + 5);
  if (mk === null) throw PAST;
  return mk;
}

/** A list or map whose text weighs less than this is counted again at each place it stands. */
const MEMO_MIN = 64;
/** The most lists and maps the first pass remembers, so its memory is bounded too. */
const MEMO_MAX = 1 << 20;

/**
 * The JSON text of a value (01 12): keys in code point order, no white space.
 * Null when the text would weigh more than `max` code units: nothing is kept
 * then. A failure of the hooks is thrown as it is.
 */
export function boundedJson(value: unknown, hooks: JsonHooks, max: number): string | null {
  if (max !== Infinity && !fits(value, hooks, max)) return null;
  return write(value, hooks, max);
}

/**
 * Whether the JSON text of a value would weigh at most `max` code units, with
 * no text made: the first pass alone. A failure of the hooks is thrown as it is.
 */
export function jsonFits(value: unknown, hooks: JsonHooks, max: number): boolean {
  return max === Infinity || fits(value, hooks, max);
}

/** The first pass: whether the text weighs at most `max`. */
function fits(value: unknown, hooks: JsonHooks, max: number): boolean {
  const memo = new Map<object, { w: number; h: number }>();
  let total = 0;
  // The texts `deep` gave: a part that holds one is not remembered, since its text depends on its depth.
  let deeps = 0;
  const add = (n: number): void => {
    total += n;
    if (total > max) throw PAST;
  };
  const text = (s: string): void => {
    // Escapes only add weight, so a string too long as it stands is past the limit.
    if (total + s.length + 2 > max) throw PAST;
    add(quotedWeight(s));
  };
  // The height of v: 0 for a scalar, 1 more than its highest part for a list or map.
  const count = (v: unknown, depth: number): number => {
    // Making a host string well formed keeps its length: test it before it is read.
    if (typeof v === "string" && total + v.length + 2 > max) throw PAST;
    v = readHost(v);
    if (v === BAD_NUMBER) {
      add(hooks.badNumber().length);
      return 0;
    }
    const kind = hooks.kind(v);
    switch (kind) {
      case "null":
        add(4);
        return 0;
      case "bool":
        add(v ? 4 : 5);
        return 0;
      case "number":
        add(numberToText(Number(v)).length);
        return 0;
      case "string":
        text(v as string);
        return 0;
      case "opaque":
        add(hooks.opaque(v).length);
        return 0;
    }
    const o = v as object;
    const m = memo.get(o);
    if (m !== undefined && depth + m.h <= hooks.maxDepth) {
      add(m.w);
      return m.h;
    }
    if (depth >= hooks.maxDepth) {
      add(hooks.deep().length);
      deeps++;
      return 0;
    }
    const start = total;
    const d0 = deeps;
    let h = 0;
    add(1);
    if (kind === "list") {
      const xs = o as unknown[];
      for (let i = 0; i < xs.length; i++) {
        if (i > 0) add(1);
        h = Math.max(h, count(xs[i], depth + 1));
      }
    } else {
      const mk = keysIn(o, max - start);
      for (let i = 0; i < mk.keys.length; i++) {
        if (i > 0) add(1);
        const k = mk.keys[i];
        const raw = mk.raw === null ? k : mk.raw[i];
        text(k);
        add(1);
        h = Math.max(h, count(mapGet(o, raw), depth + 1));
      }
    }
    add(1);
    h += 1;
    const w = total - start;
    if (deeps === d0 && w >= MEMO_MIN && memo.size < MEMO_MAX) memo.set(o, { w, h });
    return h;
  };
  try {
    count(value, 0);
    return true;
  } catch (e) {
    if (e === PAST) return false;
    throw e;
  }
}

/** The pieces the second pass joins into one flat string at a time. */
const CHUNK = 4096;

/** The second pass: the text, or null when it passes `max` after all. */
function write(value: unknown, hooks: JsonHooks, max: number): string | null {
  // Pieces are joined a chunk at a time: one string grown by `+=` keeps a node
  // for every piece until it is read, several times the text's own size.
  const chunks: string[] = [];
  let pieces: string[] = [];
  let length = 0;
  const put = (s: string): void => {
    length += s.length;
    if (length > max) throw PAST;
    pieces.push(s);
    if (pieces.length === CHUNK) {
      chunks.push(pieces.join(""));
      pieces = [];
    }
  };
  const text = (s: string): void => {
    if (length + s.length + 2 > max) throw PAST;
    put(jsonString(s));
  };
  const walk = (v: unknown, depth: number): void => {
    if (typeof v === "string" && length + v.length + 2 > max) throw PAST;
    v = readHost(v);
    if (v === BAD_NUMBER) return put(hooks.badNumber());
    const kind = hooks.kind(v);
    switch (kind) {
      case "null":
        return put("null");
      case "bool":
        return put(v ? "true" : "false");
      case "number":
        return put(numberToText(Number(v)));
      case "string":
        return text(v as string);
      case "opaque":
        return put(hooks.opaque(v));
    }
    if (depth >= hooks.maxDepth) return put(hooks.deep());
    const o = v as object;
    if (kind === "list") {
      const xs = o as unknown[];
      put("[");
      for (let i = 0; i < xs.length; i++) {
        if (i > 0) put(",");
        walk(xs[i], depth + 1);
      }
      put("]");
      return;
    }
    const mk = keysIn(o, max - length);
    put("{");
    for (let i = 0; i < mk.keys.length; i++) {
      if (i > 0) put(",");
      const k = mk.keys[i];
      const raw = mk.raw === null ? k : mk.raw[i];
      text(k);
      put(":");
      walk(mapGet(o, raw), depth + 1);
    }
    put("}");
  };
  try {
    walk(value, 0);
    chunks.push(pieces.join(""));
    return chunks.length === 1 ? chunks[0] : chunks.join("");
  } catch (e) {
    if (e === PAST) return null;
    throw e;
  }
}
