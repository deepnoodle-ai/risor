// Values (01 section 6, 03 3.4).
//
// A value of the language is a JavaScript value, read in place:
//
// | Kind   | Held as |
// | ------ | ------- |
// | null   | `null`; `undefined` where a host value is read (an array hole, a result) |
// | bool   | `boolean` |
// | number | `number` (see number.ts); a host `bigint` in the safe range is read as a number |
// | string | `string`, always well formed: host text is made well formed where it is read |
// | list   | an `Array`, the run's own or the host's |
// | map    | an `RMap` (a map the run created), a host `Map` with string keys, or a host plain object |
// | opaque | any other object, or one that a declared opaque type's test accepts |
//
// A host plain object is a map of its own enumerable string keys. A property
// that holds `undefined` is absent. Nothing from the prototype chain is read.
// The run never changes a value.

/** A map the run created. Its keys are strings and its values are values. */
export class RMap extends Map<string, unknown> {}

export type Kind = "null" | "bool" | "number" | "string" | "list" | "map" | "opaque";

/** A host number that cannot enter the language (03 3.4.4). */
export const BAD_NUMBER: unique symbol = Symbol("bad number");
/** A key that a map does not hold. */
export const ABSENT: unique symbol = Symbol("absent");

/** Read a host value: what enters the language, or BAD_NUMBER. */
export function readHost(v: unknown): unknown {
  switch (typeof v) {
    case "undefined":
      return null;
    case "number":
      if (!Number.isFinite(v)) return BAD_NUMBER;
      return v + 0;
    case "bigint":
      if (v > 9007199254740991n || v < -9007199254740991n) return BAD_NUMBER;
      return Number(v);
    case "string":
      return wellFormed(v);
    default:
      return v;
  }
}

/** Host text made well formed (03 3.4.5): each unpaired surrogate as U+FFFD. */
export function wellFormed(s: string): string {
  return s.isWellFormed() ? s : s.toWellFormed();
}

/**
 * The weight from which a string read out of a container is checked once in
 * a run rather than at each read (03 3.4.5). The check of a shorter string
 * costs at most a constant, which the step of the read covers.
 */
export const LONG = 256;

/**
 * What values the run holds add to a container it builds of them (Run.built):
 * 1 when one of them is a string of weight LONG or more, else 0. A value the
 * run holds was read or made by the run, so its text is well formed.
 */
export function heldLong(xs: unknown[]): number {
  for (let i = 0; i < xs.length; i++) {
    const v = xs[i];
    if (typeof v === "string" && v.length >= LONG) return 1;
  }
  return 0;
}

/** Tells the kind of a value, and the declared opaque type of a host object. */
const OBJECT_PROTO = Object.prototype;

export class Classifier {
  private readonly tests: [string, (v: unknown) => boolean][];
  private readonly cache = new WeakMap<object, string | null>();
  /** No opaque type has a test: a host plain object is always a map. */
  readonly plain: boolean;

  constructor(tests: [string, (v: unknown) => boolean][] = []) {
    this.tests = tests;
    this.plain = tests.length === 0;
  }

  kind(v: unknown): Kind {
    if (v === null || v === undefined) return "null";
    switch (typeof v) {
      case "boolean":
        return "bool";
      case "number":
      case "bigint":
        return "number";
      case "string":
        return "string";
      case "object":
        if (Array.isArray(v)) return "list";
        if (this.plain) {
          const p = Object.getPrototypeOf(v);
          if (p === OBJECT_PROTO || p === null || v instanceof Map) return "map";
          return "opaque";
        }
        if (v instanceof RMap) return "map";
        if (this.tests.length > 0 && this.opaqueName(v) !== null) return "opaque";
        if (v instanceof Map) return "map";
        {
          const p = Object.getPrototypeOf(v);
          if (p === null || p === Object.prototype) return "map";
        }
        return "opaque";
      default:
        return "opaque";
    }
  }

  /** The declared opaque type name of a host object, or null. */
  opaqueName(v: unknown): string | null {
    if (typeof v !== "object" || v === null || Array.isArray(v) || v instanceof RMap) return null;
    let n = this.cache.get(v);
    if (n === undefined) {
      n = null;
      for (const [name, test] of this.tests) {
        if (test(v)) {
          n = name;
          break;
        }
      }
      this.cache.set(v, n);
    }
    return n;
  }
}

// ---- maps -------------------------------------------------------------------

const hasOwn = Object.prototype.hasOwnProperty;
const isEnum = Object.prototype.propertyIsEnumerable;

/** The raw value under a key of a map, or ABSENT. */
export function mapGet(m: object, key: string): unknown {
  if (m instanceof Map) {
    const v = m.get(key);
    return v === undefined ? ABSENT : v;
  }
  if (!hasOwn.call(m, key) || !isEnum.call(m, key)) return ABSENT;
  const v = (m as Record<string, unknown>)[key];
  return v === undefined ? ABSENT : v;
}

/** The keys of a map, in no order. */
export function mapKeys(m: object): string[] {
  if (m instanceof RMap) return [...m.keys()];
  if (m instanceof Map) {
    const out: string[] = [];
    for (const [k, v] of m) if (typeof k === "string" && v !== undefined) out.push(k);
    return out;
  }
  const out: string[] = [];
  for (const k of Object.keys(m)) if ((m as Record<string, unknown>)[k] !== undefined) out.push(k);
  return out;
}

/**
 * The keys of a map normalized to well-formed text (03 3.4.5 item 4, R439).
 * When every key is already well formed (always true for RMap, and the common
 * case for host maps), `raw` is `null` and `keys[i]` is both the well-formed
 * key and the raw key to pass to `mapGet`. When any host key was ill formed,
 * `raw` holds the raw host keys parallel to `keys`.
 */
export interface MapKeys {
  readonly keys: string[];
  readonly raw: string[] | null;
}

function normalizeKeys(m: object, raw: string[]): MapKeys {
  if (m instanceof RMap) return { keys: raw, raw: null };
  let bad = -1;
  for (let i = 0; i < raw.length; i++) {
    if (!raw[i].isWellFormed()) {
      bad = i;
      break;
    }
  }
  if (bad < 0) return { keys: raw, raw: null };
  const keys = raw.slice();
  for (let i = bad; i < keys.length; i++) keys[i] = wellFormed(keys[i]);
  return { keys, raw };
}

function orderMapKeys(mk: MapKeys): MapKeys {
  if (mk.raw === null) {
    sortKeys(mk.keys);
    return mk;
  }
  const { keys, raw } = mk;
  const idx = Array.from({ length: keys.length }, (_, i) => i);
  idx.sort((a, b) => compareText(keys[a], keys[b]) || compareText(raw[a], raw[b]));
  return { keys: idx.map((i) => keys[i]), raw: idx.map((i) => raw[i]) };
}

/** The normalized keys of a map, in no order (03 3.4.5 item 4). */
export function mapKeysNormalized(m: object): MapKeys {
  return normalizeKeys(m, mapKeys(m));
}

/** The normalized keys of a map, ordered by code point of their well-formed text (03 3.4.5 item 4). */
export function sortedMapKeys(m: object): MapKeys {
  return orderMapKeys(mapKeysNormalized(m));
}

/**
 * A lookup from well-formed key to raw host key for the ill-formed keys of a
 * host map, used lazily when a lookup for a key containing U+FFFD misses.
 */
export function hostLookupMap(m: object): Map<string, string> {
  const out = new Map<string, string>();
  if (m instanceof RMap) return out;
  for (const raw of mapKeys(m)) {
    if (!raw.isWellFormed()) {
      const wf = raw.toWellFormed();
      if (!out.has(wf)) out.set(wf, raw);
    }
  }
  return out;
}

/**
 * The keys of a map, in no order, while their costs fit `room`: `cost(k)` is
 * what a key adds to a count, and the keys are read one at a time. Null as soon
 * as the costs pass `room`; the keys after that point are never read, so a
 * writer or a copier with a limit does work and keeps memory in proportion to
 * its limit, not to the map. A host `Map` and the language's map are read
 * lazily; for a plain object the engine lists its own keys.
 */
export function mapKeysWithin(m: object, room: number, cost: (k: string) => number): string[] | null {
  const out: string[] = [];
  let used = 0;
  if (m instanceof RMap) {
    for (const k of m.keys()) {
      used += cost(k);
      if (used > room) return null;
      out.push(k);
    }
    return out;
  }
  if (m instanceof Map) {
    for (const [k, v] of m) {
      if (typeof k !== "string" || v === undefined) continue;
      used += cost(k);
      if (used > room) return null;
      out.push(k);
    }
    return out;
  }
  for (const k in m) {
    if (!hasOwn.call(m, k) || (m as Record<string, unknown>)[k] === undefined) continue;
    used += cost(k);
    if (used > room) return null;
    out.push(k);
  }
  return out;
}

/** As `mapKeysWithin`, with host map keys normalized to well-formed text (03 3.4.5 item 4). */
export function mapKeysWithinNormalized(m: object, room: number, cost: (k: string) => number): MapKeys | null {
  const raw = mapKeysWithin(m, room, cost);
  return raw === null ? null : normalizeKeys(m, raw);
}

/** As `mapKeysWithinNormalized`, ordered by code point of the well-formed keys. */
export function sortedMapKeysWithin(m: object, room: number, cost: (k: string) => number): MapKeys | null {
  const mk = mapKeysWithinNormalized(m, room, cost);
  return mk === null ? null : orderMapKeys(mk);
}

export function mapSize(m: object): number {
  return m instanceof RMap ? m.size : mapKeys(m).length;
}

export function mapIsEmpty(m: object): boolean {
  if (m instanceof RMap) return m.size === 0;
  if (m instanceof Map) {
    for (const [k, v] of m) if (typeof k === "string" && v !== undefined) return false;
    return true;
  }
  for (const k in m) {
    if (hasOwn.call(m, k) && (m as Record<string, unknown>)[k] !== undefined) return false;
  }
  return true;
}

// ---- text -------------------------------------------------------------------

/** The weight of a string (02 4): its UTF-16 length. */
export function weight(s: string): number {
  return s.length;
}

/**
 * floor(n / 64) for a whole number n: a shift for a 32-bit integer, so the
 * optimizer never speculates that a division by 64 is exact.
 */
export function div64(n: number): number {
  return (n | 0) === n ? n >> 6 : Math.floor(n / 64);
}

/** The size of a string (02 4). */
export function size(s: string): number {
  return div64(s.length);
}

/** The most code points of a rendered message parameter (03 3.8.3 item 1). */
export const PARAM_LIMIT = 64;

/** A rendering cut to `limit` code points (03 3.8.3 item 1, f12 3.12 item 1): one longer than `limit` code points is its first `limit - 3` and `...`. */
export function cutText(s: string, limit: number = PARAM_LIMIT): string {
  if (s.length <= limit || cpLength(s) <= limit) return s;
  const cps = Array.from(s);
  return cps.slice(0, limit - 3).join("") + "...";
}

/** The number of code points of a well-formed string. */
export function cpLength(s: string): number {
  let n = s.length;
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c >= 0xd800 && c <= 0xdbff) n--;
  }
  return n;
}

/** The one-code-point string at position i, or null. */
export function cpAt(s: string, i: number): string | null {
  if (i < 0) return null;
  let k = 0;
  for (let j = 0; j < s.length; j++) {
    const c = s.charCodeAt(j);
    const pair = c >= 0xd800 && c <= 0xdbff;
    if (k === i) return pair ? s.slice(j, j + 2) : s[j];
    if (pair) j++;
    k++;
  }
  return null;
}

/** The weight of the longest common prefix of two strings, in code points. */
export function lcpWeight(a: string, b: string): number {
  const n = Math.min(a.length, b.length);
  let i = 0;
  while (i < n && a.charCodeAt(i) === b.charCodeAt(i)) i++;
  // Do not count half of a surrogate pair.
  if (i > 0 && i < n) {
    const c = a.charCodeAt(i - 1);
    if (c >= 0xd800 && c <= 0xdbff) i--;
  } else if (i > 0 && i === n && i < Math.max(a.length, b.length)) {
    const c = a.charCodeAt(i - 1);
    if (c >= 0xd800 && c <= 0xdbff) i--;
  }
  return i;
}

/** Order strings by code point (01 6.7 rule 4). */
export function compareText(a: string, b: string): number {
  const n = Math.min(a.length, b.length);
  for (let i = 0; i < n; i++) {
    let x = a.charCodeAt(i);
    let y = b.charCodeAt(i);
    if (x !== y) {
      // Surrogates (D800-DFFF) encode code points above every BMP unit.
      if (x >= 0xd800) x = x >= 0xe000 ? x - 0x800 : x + 0x2000;
      if (y >= 0xd800) y = y >= 0xe000 ? y - 0x800 : y + 0x2000;
      return x - y;
    }
  }
  return a.length - b.length;
}

export function sortKeys(keys: string[]): string[] {
  return keys.sort(compareText);
}

/** The JSON form of a string (01 12). */
export function jsonString(s: string): string {
  let out = '"';
  let from = 0;
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    let e: string | null = null;
    if (c === 0x22) e = '\\"';
    else if (c === 0x5c) e = "\\\\";
    else if (c < 0x20) {
      switch (c) {
        case 0x08: e = "\\b"; break;
        case 0x0c: e = "\\f"; break;
        case 0x0a: e = "\\n"; break;
        case 0x0d: e = "\\r"; break;
        case 0x09: e = "\\t"; break;
        default: e = "\\u00" + c.toString(16).padStart(2, "0");
      }
    }
    if (e !== null) {
      out += s.slice(from, i) + e;
      from = i + 1;
    }
  }
  return out + s.slice(from) + '"';
}

// ---- truthiness and plain equality -------------------------------------------

/** The language's truthiness test (01 6.5, 03 3.2.4). It never fails. */
export function truthy(v: unknown, cls: Classifier = DEFAULT_CLASSIFIER): boolean {
  switch (cls.kind(v)) {
    case "null":
      return false;
    case "bool":
      return v as boolean;
    case "number":
      return typeof v === "bigint" ? v !== 0n : v !== 0 && !Number.isNaN(v);
    case "string":
      return (v as string).length > 0;
    case "list":
      return (v as unknown[]).length > 0;
    case "map":
      return !mapIsEmpty(v as object);
    default:
      return true;
  }
}

export const DEFAULT_CLASSIFIER = new Classifier();

/**
 * Equality with no charge (01 6.7), for the runner and for stubs. Host values
 * are read as a run reads them. Gives false past `depth` levels.
 */
export function plainEqual(a: unknown, b: unknown, cls: Classifier = DEFAULT_CLASSIFIER, depth = 1000): boolean {
  a = readHost(a);
  b = readHost(b);
  const ka = cls.kind(a);
  if (ka !== cls.kind(b)) return false;
  switch (ka) {
    case "null":
      return true;
    case "bool":
    case "number":
    case "string":
      return a === b;
    case "opaque":
      return a === b;
    case "list": {
      const x = a as unknown[];
      const y = b as unknown[];
      if (x.length !== y.length) return false;
      if (depth <= 0) return false;
      for (let i = 0; i < x.length; i++) if (!plainEqual(x[i], y[i], cls, depth - 1)) return false;
      return true;
    }
    case "map": {
      const mka = mapKeysNormalized(a as object);
      if (mka.keys.length !== mapSize(b as object)) return false;
      if (depth <= 0) return false;
      let bLookup: Map<string, string> | null = null;
      for (let i = 0; i < mka.keys.length; i++) {
        const k = mka.keys[i];
        const ra = mka.raw === null ? k : mka.raw[i];
        let w = mapGet(b as object, k);
        if (w === ABSENT && !(b instanceof RMap) && k.indexOf("\uFFFD") >= 0) {
          bLookup ??= hostLookupMap(b as object);
          const rb = bLookup.get(k);
          if (rb !== undefined) w = mapGet(b as object, rb);
        }
        if (w === ABSENT || !plainEqual(mapGet(a as object, ra), w, cls, depth - 1)) return false;
      }
      return true;
    }
  }
}
