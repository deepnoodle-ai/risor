import { useCallback, useEffect, useRef, useState } from "react";
import type { CheckOptions, Description, Problem, RunResult } from "@deepnoodle/risor-service";
import { useRisorEnvironment, useRisorService } from "./context.tsx";

export interface UseRisorCheckOptions extends CheckOptions {
  code: string;
  environment?: Description;
  /** The pause after a change before the check, in milliseconds. Default 300. */
  debounce?: number;
}

/**
 * The problems of a text, checked after each pause in typing. `validate`
 * checks the text as it is now, for a form's submit.
 */
export function useRisorCheck({ code, environment, expected, debounce = 300 }: UseRisorCheckOptions) {
  const env = useRisorEnvironment(environment);
  const service = useRisorService();
  const [problems, setProblems] = useState<Problem[]>([]);
  const [checking, setChecking] = useState(false);
  useEffect(() => {
    if (!env) return;
    let live = true;
    setChecking(true);
    const t = setTimeout(async () => {
      const ps = await env.check(code, { expected });
      if (!live || ps === null) return;
      setProblems(ps);
      setChecking(false);
    }, debounce);
    return () => {
      live = false;
      clearTimeout(t);
    };
  }, [env, code, expected, debounce]);
  const validate = useCallback(async () => {
    // Before the first effect there is no environment yet: open one for this call.
    const e = env ?? service.environment(environment);
    try {
      const ps = await e.validate(code, { expected });
      setProblems(ps);
      return ps;
    } finally {
      if (!env) e.release();
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [env, service, code, expected]);
  return { problems, checking, validate };
}

/** Run a program on the host's server instead of in the worker: it returns the service's RunResult shape. */
export type RunCallback = (code: string, vars: Record<string, unknown>) => Promise<RunResult>;

export interface UseRisorRunOptions extends CheckOptions {
  code: string;
  environment?: Description;
  vars?: Record<string, unknown>;
  /** The pause after a change before the run, in milliseconds. Default 400. */
  debounce?: number;
  /** The deadline of a run in the worker. Default 2,000 ms. */
  timeoutMs?: number;
  /** Run on the host's server instead, for an environment with host functions. */
  run?: RunCallback;
  /** Run after each pause in typing. Default true. When false, call `rerun`. */
  auto?: boolean;
}

function isRunResult(r: unknown): r is RunResult {
  if (typeof r !== "object" || r === null) return false;
  const o = r as Record<string, unknown>;
  return o.ok === true ? typeof o.json === "string" : o.ok === false && Array.isArray(o.problems);
}

/**
 * Stable dependency key for `vars` that handles `bigint`, `Map`, `Set`, `Date`,
 * `RegExp`, non-finite numbers, cycles, and arbitrary nesting depth iteratively.
 */
export function varsKey(v: unknown): string {
  const seen = new Map<object, number>();
  const out: string[] = [];
  type Task = { kind: "val"; x: unknown } | { kind: "lit"; s: string };
  const stack: Task[] = [{ kind: "val", x: v }];

  while (stack.length > 0) {
    const task = stack.pop()!;
    if (task.kind === "lit") {
      out.push(task.s);
      continue;
    }
    const x = task.x;
    if (x === undefined) {
      out.push("u");
      continue;
    }
    if (x === null) {
      out.push("n");
      continue;
    }
    switch (typeof x) {
      case "boolean":
        out.push(x ? "t" : "f");
        continue;
      case "number":
        out.push(Object.is(x, -0) ? "num:-0" : `num:${x}`);
        continue;
      case "bigint":
        out.push(`bi:${x}`);
        continue;
      case "string":
        out.push(`s:${JSON.stringify(x)}`);
        continue;
      case "symbol":
        out.push(`sym:${String(x)}`);
        continue;
      case "function":
        out.push("fn");
        continue;
    }
    const obj = x as object;
    const prev = seen.get(obj);
    if (prev !== undefined) {
      out.push(`ref:${prev}`);
      continue;
    }
    seen.set(obj, seen.size);
    if (Array.isArray(obj)) {
      out.push("[");
      stack.push({ kind: "lit", s: "]" });
      for (let i = obj.length - 1; i >= 0; i--) {
        stack.push({ kind: "val", x: obj[i] });
        if (i > 0) stack.push({ kind: "lit", s: "," });
      }
      continue;
    }
    if (obj instanceof Map) {
      out.push("M[");
      stack.push({ kind: "lit", s: "]" });
      const entries = Array.from(obj.entries());
      for (let i = entries.length - 1; i >= 0; i--) {
        stack.push({ kind: "val", x: entries[i][1] });
        stack.push({ kind: "lit", s: ":" });
        stack.push({ kind: "val", x: entries[i][0] });
        if (i > 0) stack.push({ kind: "lit", s: "," });
      }
      continue;
    }
    if (obj instanceof Set) {
      out.push("S[");
      stack.push({ kind: "lit", s: "]" });
      const vals = Array.from(obj.values());
      for (let i = vals.length - 1; i >= 0; i--) {
        stack.push({ kind: "val", x: vals[i] });
        if (i > 0) stack.push({ kind: "lit", s: "," });
      }
      continue;
    }
    if (obj instanceof Date) {
      out.push(`D:${obj.getTime()}`);
      continue;
    }
    if (obj instanceof RegExp) {
      out.push(`R:${obj.toString()}`);
      continue;
    }
    const rec = obj as Record<string, unknown>;
    const keys = Object.keys(rec).sort();
    out.push("O{");
    stack.push({ kind: "lit", s: "}" });
    for (let i = keys.length - 1; i >= 0; i--) {
      const k = keys[i];
      stack.push({ kind: "val", x: rec[k] });
      stack.push({ kind: "lit", s: `${JSON.stringify(k)}:` });
      if (i > 0) stack.push({ kind: "lit", s: "," });
    }
  }
  return out.join("");
}

/**
 * Normalize `vars` for a run: converts `Date` via `toJSON()`, drops `function`,
 * `symbol`, and `undefined` object properties (so `postMessage` never throws
 * `DataCloneError`), and preserves `bigint`, `Map`, and cyclic references.
 */
export function prepareVars(vars: Record<string, unknown>): Record<string, unknown> {
  const seen = new Map<object, unknown>();
  const copy = (x: unknown): unknown => {
    if (x === null || typeof x !== "object") {
      if (typeof x === "function" || typeof x === "symbol" || x === undefined) return undefined;
      return x;
    }
    if (x instanceof Date) return x.toJSON();
    if (seen.has(x)) return seen.get(x);
    if (Array.isArray(x)) {
      const arr: unknown[] = new Array(x.length);
      seen.set(x, arr);
      for (let i = 0; i < x.length; i++) {
        const v = copy(x[i]);
        arr[i] = v === undefined ? null : v;
      }
      return arr;
    }
    if (x instanceof Map) {
      const m = new Map<unknown, unknown>();
      seen.set(x, m);
      for (const [k, val] of x) {
        const cv = copy(val);
        if (cv !== undefined) m.set(k, cv);
      }
      return m;
    }
    const out: Record<string, unknown> = {};
    seen.set(x, out);
    for (const [k, val] of Object.entries(x as Record<string, unknown>)) {
      const cv = copy(val);
      if (cv !== undefined) {
        Object.defineProperty(out, k, { value: cv, enumerable: true, configurable: true, writable: true });
      }
    }
    return out;
  };
  return (copy(vars) as Record<string, unknown>) ?? {};
}

/** The result of running a text, after each pause in typing. Only the newest run's result is kept. */
export function useRisorRun({ code, environment, vars, expected, debounce = 400, timeoutMs, run, auto = true }: UseRisorRunOptions) {
  const env = useRisorEnvironment(environment);
  const [result, setResult] = useState<RunResult | null>(null);
  const [running, setRunning] = useState(false);
  const generation = useRef(0);
  const runRef = useRef(run);
  runRef.current = run;
  const varsRef = useRef(vars);
  varsRef.current = vars;
  const key = varsKey(vars ?? {});

  const rerun = useCallback(async () => {
    const g = ++generation.current;
    if (!runRef.current && !env) return null;
    setRunning(true);
    let r: RunResult;
    try {
      const currentVars = prepareVars(varsRef.current ?? {});
      r = runRef.current
        ? await runRef.current(code, currentVars)
        : await env!.run(code, currentVars, { expected, timeoutMs });
      if (!isRunResult(r)) throw new Error("the run callback did not return a RunResult");
    } catch (e) {
      r = { ok: false, stage: "run", problems: [{ phase: "service", code: "run-callback", message: String((e as Error)?.message ?? e) }] };
    }
    if (g !== generation.current) return r;
    setResult(r);
    setRunning(false);
    return r;
  }, [env, code, key, expected, timeoutMs]);

  useEffect(() => {
    if (!auto) return;
    const t = setTimeout(() => void rerun(), debounce);
    return () => clearTimeout(t);
  }, [auto, rerun, debounce]);

  return { result, running, rerun };
}
