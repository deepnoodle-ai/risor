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
 * `RegExp`, non-finite numbers, and cyclic/deep objects without throwing.
 */
export function varsKey(v: unknown): string {
  const seen = new Map<object, number>();
  const ser = (x: unknown, depth: number): string => {
    if (x === undefined) return "u";
    if (x === null) return "n";
    switch (typeof x) {
      case "boolean":
        return x ? "t" : "f";
      case "number":
        return Object.is(x, -0) ? "num:-0" : `num:${x}`;
      case "bigint":
        return `bi:${x}`;
      case "string":
        return `s:${JSON.stringify(x)}`;
      case "symbol":
        return `sym:${String(x)}`;
      case "function":
        return "fn";
    }
    const obj = x as object;
    const prev = seen.get(obj);
    if (prev !== undefined) return `ref:${prev}`;
    if (depth >= 200) return "deep";
    seen.set(obj, seen.size);
    if (Array.isArray(obj)) {
      const parts: string[] = [];
      for (let i = 0; i < obj.length; i++) parts.push(ser(obj[i], depth + 1));
      return `[${parts.join(",")}]`;
    }
    if (obj instanceof Map) {
      const parts: string[] = [];
      for (const [k, val] of obj) parts.push(`${ser(k, depth + 1)}:${ser(val, depth + 1)}`);
      return `M[${parts.join(",")}]`;
    }
    if (obj instanceof Set) {
      const parts: string[] = [];
      for (const val of obj) parts.push(ser(val, depth + 1));
      return `S[${parts.join(",")}]`;
    }
    if (obj instanceof Date) return `D:${obj.getTime()}`;
    if (obj instanceof RegExp) return `R:${obj.toString()}`;
    const rec = obj as Record<string, unknown>;
    const keys = Object.keys(rec).sort();
    const parts: string[] = [];
    for (const k of keys) parts.push(`${JSON.stringify(k)}:${ser(rec[k], depth + 1)}`);
    return `O{${parts.join(",")}}`;
  };
  return ser(v, 0);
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
      const currentVars = varsRef.current ?? {};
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
