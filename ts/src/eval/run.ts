// The state of one run: usage, the four limits, slots, frames, variables (02 sections 5, 6, 8; f17 11.5).

import type { Span } from "../syntax/source.ts";
import { BAD_NUMBER, Classifier, LONG, RMap, mapGet, mapIsEmpty, mapKeys, readHost, truthy, wellFormed } from "../value/value.ts";
import type { Kind } from "../value/value.ts";
import { RunFailure } from "./failure.ts";
import type { WalkCtx } from "./conform.ts";

export interface RunLimits {
  /** null: off. */
  steps: number | null;
  allocation: number | null;
  depth: number;
  /** Wall-clock milliseconds for the run, or null. */
  deadlineMs: number | null;
}

/** How the run asks the host for a variable: ABSENT_VAR when it is not supplied. */
export const ABSENT_VAR: unique symbol = Symbol("absent variable");
export type VarSupply = (name: string) => unknown;

/** The variables a host gives a run: a function, a Map or a plain object. */
export type VarSource = ((name: string) => unknown) | ReadonlyMap<string, unknown> | Record<string, unknown> | undefined;

/** A variable not yet asked for in this run. */
const UNSET: unique symbol = Symbol("unset");
/** A variable whose host value cannot enter the language: each read fails. */
const BAD_VAR: unique symbol = Symbol("bad variable");

const hasOwn = Object.prototype.hasOwnProperty;

function supplied(vars: VarSource, name: string): unknown {
  if (vars === undefined) return ABSENT_VAR;
  let v: unknown;
  if (typeof vars === "function") v = vars(name);
  else if (vars instanceof Map) v = vars.get(name);
  else v = hasOwn.call(vars, name) ? (vars as Record<string, unknown>)[name] : undefined;
  return v === undefined ? ABSENT_VAR : v;
}

/**
 * The frame of the program: its names are the run's slots, so it holds only
 * a link to nothing (f17 11.5). Its elements are of the kind every frame's
 * are, so a read of a frame sees one kind of array.
 */
const PROGRAM_FRAME: unknown[] = [null];

export class Run {
  steps = 0;
  units = 0;
  /** The depth count of the calls in progress (02 8.4). */
  depth = 0;
  /**
   * The frame of the call in progress (f17 11.5): the names its lambda binds,
   * at index 1 and up, and at index 0 the frame of the call in which the
   * lambda was evaluated, or null for a lambda of the program. The program's
   * own names are in `slots`.
   */
  frame: unknown[] = PROGRAM_FRAME;
  readonly stepLimit: number;
  readonly unitLimit: number;
  readonly depthLimit: number;
  readonly slots: unknown[];
  readonly cls: Classifier;
  private readonly deadline: number | null;
  readonly signal: AbortSignal | undefined;
  private nextCheck = 1024;
  private readonly vars: VarSource;
  /** Where the variables start in `slots`: each variable of the program, by its index, holds its value once read, UNSET or BAD_VAR. */
  private readonly varBase: number;

  constructor(limits: RunLimits, slotCount: number, cls: Classifier, vars: VarSource, varCount: number, signal?: AbortSignal) {
    this.stepLimit = limits.steps ?? Infinity;
    this.unitLimit = limits.allocation ?? Infinity;
    this.depthLimit = limits.depth;
    this.deadline = limits.deadlineMs === null ? null : Date.now() + limits.deadlineMs;
    this.signal = signal;
    const n = slotCount + varCount;
    const slots = new Array<unknown>(n);
    for (let i = 0; i < slotCount; i++) slots[i] = null;
    for (let i = slotCount; i < n; i++) slots[i] = UNSET;
    this.slots = slots;
    this.varBase = slotCount;
    this.cls = cls;
    this.vars = vars;
    if (signal !== undefined || this.deadline !== null) this.checkTime();
  }

  /** Charge steps (02 8.2). */
  charge(n: number): void {
    if (n === 0) return;
    if (this.steps + n > this.stepLimit) {
      throw new RunFailure("steps-exceeded", undefined, "default", { limit: this.stepLimit });
    }
    this.steps = Math.min(this.steps + n, Number.MAX_SAFE_INTEGER);
    if (this.steps >= this.nextCheck) {
      this.nextCheck = Math.min(this.steps + 1024, Number.MAX_SAFE_INTEGER);
      this.checkTime();
    }
  }

  /** Charge allocation units (02 8.2). */
  alloc(n: number): void {
    if (n === 0) return;
    if (this.units + n > this.unitLimit) {
      throw new RunFailure("allocation-exceeded", undefined, "default", { limit: this.unitLimit });
    }
    this.units = Math.min(this.units + n, Number.MAX_SAFE_INTEGER);
  }

  /** The deadline and the cancellation signal (02 8.3). */
  checkTime(): void {
    if (this.signal?.aborted) throw new RunFailure("cancelled", undefined, "default");
    if (this.deadline !== null && Date.now() > this.deadline) throw new RunFailure("deadline-exceeded", undefined, "default");
  }

  private walk: WalkCtx | null = null;

  /** The context of a conformance walk in this run (f04 5.3, 5.4). */
  walkCtx(): WalkCtx {
    if (this.walk === null) {
      const r = this;
      this.walk = {
        cls: this.cls,
        charge: (n) => r.charge(n),
        enter: () => {
          r.testDepth(r.depth + 1);
          r.depth++;
        },
        leave: () => {
          r.depth--;
        },
      };
    }
    return this.walk;
  }

  /** Test a depth count against the limit (02 8.4). */
  testDepth(count: number): void {
    if (count > this.depthLimit) {
      throw new RunFailure("depth-exceeded", undefined, "default", { limit: this.depthLimit });
    }
  }

  kind(v: unknown): Kind {
    return this.cls.kind(v);
  }

  /** Read a value that enters the run from the host, not out of a container (03 3.4.4). */
  read(v: unknown, span: Span): unknown {
    const r = readHost(v);
    if (r === BAD_NUMBER) throw new RunFailure("number-range", span, "host");
    return r;
  }

  // ---- reads out of containers ------------------------------------------------
  //
  // Host text is made well formed where it is read (03 3.4.5). A container may
  // be the host's, or the run's own holding copies of host values (`slice`, a
  // spread), so a read out of one checks the text it finds. The check of a
  // long string costs time in proportion to its weight, and a read charges one
  // step, so the run checks each long string once: it keeps the read of each
  // long string by container and key, and it skips the check for a container
  // it built from values it holds, whose strings are all well formed already.

  /** Containers this run built that hold no ill-formed string of weight LONG or more. */
  private wellFormedIn: WeakSet<object> | null = null;
  /** The reads of long strings out of other containers: by key, the string when it was well formed, else the raw string and its read. */
  private longReads: WeakMap<object, Map<string | number, string | { raw: string; read: string }>> | null = null;
  /** The sizes of host maps, kept for the run; -1 for a map known not to be empty. */
  private sizes: WeakMap<object, number> | null = null;

  /** Read `v`, the value under key `k` of the container `c` (03 3.4.4). */
  readAt(c: object, k: string | number, v: unknown, span: Span): unknown {
    if (typeof v === "string") return v.length < LONG ? wellFormed(v) : this.readLong(c, k, v);
    const r = readHost(v);
    if (r === BAD_NUMBER) throw new RunFailure("number-range", span, "host");
    return r;
  }

  /** Read the long string `s` under key `k` of the container `c`, checking it at most once in the run. */
  private readLong(c: object, k: string | number, s: string): string {
    if (this.wellFormedIn !== null && this.wellFormedIn.has(c)) return s;
    const all = (this.longReads ??= new WeakMap());
    let reads = all.get(c);
    if (reads === undefined) {
      reads = new Map();
      all.set(c, reads);
    }
    const kept = reads.get(k);
    if (kept !== undefined) {
      // The same string object as before in all but a host that changed its data during the run.
      if (kept === s) return s;
      if (typeof kept !== "string" && kept.raw === s) return kept.read;
    }
    const read = wellFormed(s);
    reads.set(k, read === s ? s : { raw: s, read });
    return read;
  }

  /**
   * What a list `out` the run builds holds, from `xs[from]` to `xs[to - 1]`
   * copied out of `xs` without being read (a spread, `slice`): 0 for no long
   * string, 1 for long strings that are all well formed, 2 for an ill-formed
   * one. Each long string of `xs` is checked as `readAt` checks it, so the
   * work is the copy's plus the checks the run has not made before.
   */
  copied(xs: unknown[], from = 0, to = xs.length): number {
    if (this.wellFormedIn !== null && this.wellFormedIn.has(xs)) return 1;
    let found = 0;
    for (let i = from; i < to; i++) {
      const v = xs[i];
      if (typeof v === "string" && v.length >= LONG) {
        if (this.readLong(xs, i, v) !== v) return 2;
        found = 1;
      }
    }
    return found;
  }

  /** As `copied`, for the values under `keys` of a map, copied out of it without being read. */
  copiedValues(m: object, keys: string[]): number {
    if (this.wellFormedIn !== null && this.wellFormedIn.has(m)) return 1;
    let found = 0;
    for (const k of keys) {
      const v = mapGet(m, k);
      if (typeof v === "string" && v.length >= LONG) {
        if (this.readLong(m, k, v) !== v) return 2;
        found = 1;
      }
    }
    return found;
  }

  /** As `copiedValues`, for the value under one key. */
  copiedValue(m: object, k: string): number {
    if (this.wellFormedIn !== null && this.wellFormedIn.has(m)) return 1;
    const v = mapGet(m, k);
    if (typeof v !== "string" || v.length < LONG) return 0;
    return this.readLong(m, k, v) === v ? 1 : 2;
  }

  /** Note the container `c` the run built, given what its values are (`heldLong`, `copied`): with 1, no read of it checks a long string. */
  built<T extends object>(c: T, what: number): T {
    if (what === 1) (this.wellFormedIn ??= new WeakSet()).add(c);
    return c;
  }

  /** The number of entries of a map, a host map's counted once in the run (03 3.4.3 item 1). */
  mapSize(m: object): number {
    if (m instanceof RMap) return m.size;
    const sizes = (this.sizes ??= new WeakMap());
    let n = sizes.get(m);
    if (n === undefined || n < 0) {
      n = mapKeys(m).length;
      sizes.set(m, n);
    }
    return n;
  }

  /** Whether a map has no entries: a host map's answer is kept for the run. */
  mapIsEmpty(m: object): boolean {
    if (m instanceof RMap) return m.size === 0;
    const sizes = (this.sizes ??= new WeakMap());
    let n = sizes.get(m);
    if (n === undefined) {
      n = mapIsEmpty(m) ? 0 : -1;
      sizes.set(m, n);
    }
    return n === 0;
  }

  /** The language's truthiness (01 6.5), with the emptiness of a host map kept for the run. */
  truthy(v: unknown): boolean {
    if (typeof v === "boolean") return v;
    if (typeof v !== "object" || v === null || Array.isArray(v) || v instanceof RMap) return truthy(v, this.cls);
    // A host map, or an opaque value, which is always truthy (03 3.4.6).
    return this.cls.kind(v) === "map" ? !this.mapIsEmpty(v) : true;
  }

  /** Read variable `i` of the program, named `name`, asking the host at most once (03 3.4.1). */
  variable(i: number, name: string, span: Span): unknown {
    const at = this.varBase + i;
    const v = this.slots[at];
    if (v !== UNSET && v !== BAD_VAR) return v;
    if (v === BAD_VAR) throw new RunFailure("number-range", span, "host");
    const raw = supplied(this.vars, name);
    if (raw === ABSENT_VAR) throw new RunFailure("missing-variable", span, "default", { name });
    const r = readHost(raw);
    if (r === BAD_NUMBER) {
      this.slots[at] = BAD_VAR;
      throw new RunFailure("number-range", span, "host");
    }
    this.slots[at] = r;
    return r;
  }
}
