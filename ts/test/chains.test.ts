// 01 13.3: a chain of the tree has at most 256 links, counted when the text has
// parsed. The suite pins +, *, &&, ||, ??, steps, stars, as, is, ? : and else
// if. These pin the forms it does not, the places that count besides parse,
// the cost of the count, and the count against the plain rule on random trees.

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { err, ok } from "./helpers.ts";
import type * as A from "../src/syntax/ast.ts";
import { MAX_LINKS, overChain } from "../src/syntax/chains.ts";
import { parse } from "../src/syntax/parser.ts";
import { parseTemplateText } from "../src/syntax/template.ts";

/** The span of the whole of a one-line text, as [line, column, line, column]. */
const whole = (src: string): [number, number, number, number] => [1, 1, 1, src.length + 1];

describe("01 13.3: a chain has at most 256 links", () => {
  test("as, in, not in and a comparison in parentheses are links of one chain of level 6", () => {
    ok("c" + " as any in [true]".repeat(128));
    const over = "c" + " as any in [true]".repeat(128) + " as any";
    err(over, "nesting-exceeded", whole(over));
    ok("c not in [true]" + " as any not in [true]".repeat(127) + " as any");
    const notIn = "c not in [true]" + " as any not in [true]".repeat(128);
    err(notIn, "nesting-exceeded", whole(notIn));
    ok("(c < 1)" + " as any".repeat(255));
    const cmp = "(c < 1)" + " as any".repeat(256);
    err(cmp, "nesting-exceeded", whole(cmp));
    // A comparison of level 5 is a chain of its own.
    ok("c" + " as any".repeat(256) + " == true");
  });

  test("each kind of step is a link: optional members, optional indexes and optional calls", () => {
    for (const step of ["?.a", "?.[0]", "?.f()", "[0]", ".f()"]) {
      ok("x" + step.repeat(256));
      const over = "x" + step.repeat(257);
      err(over, "nesting-exceeded", whole(over));
    }
  });

  test("an optional chain ends a chain of steps, written in parentheses", () => {
    ok("(x?.a" + ".a".repeat(255) + ")" + ".a".repeat(256));
    const one = "x?.a" + ".a".repeat(256);
    err(one, "nesting-exceeded", whole(one));
  });

  test("the reads of a later star are a chain of their own, and the star is one link", () => {
    // The first star, 254 reads and the later star: 256 links. Its 256 reads: a chain of their own.
    ok("rs[*]" + ".a".repeat(254) + "[*]" + ".a".repeat(256));
    // The later star as link 257: the `Each` spans to the end of the projection.
    const star = "rs[*]" + ".a".repeat(255) + "[*].b.map(x => x)";
    err(star, "nesting-exceeded", [1, 1, 1, star.length - ".map(x => x)".length + 1]);
    // Read 257 of the later star: its step span (f07 2.4 item 2).
    const pre = "rs[*]" + ".a".repeat(254) + "[*]" + ".a".repeat(257);
    err(pre + ".map(x => x)", "nesting-exceeded", whole(pre));
    // An index read holds a chain of its own.
    ok("rs[*][x" + ".a".repeat(256) + "].b");
  });

  test("a right operand, an argument, an index and a test are chains of their own", () => {
    const inner = "x" + ".a".repeat(256);
    ok("f(" + inner + ")" + ".g()".repeat(255));
    ok("x" + "[0]".repeat(255) + "[" + inner + "]");
    ok(Array.from({ length: 257 }, () => inner).join(" + "));
    ok("x" + " && x".repeat(256) + " ? 1 : 2");
    ok("if (x" + " && x".repeat(256) + ") { 1 } else { 2 }");
  });

  test("of two chains too long that start together, the one whose link 257 ends first", () => {
    const steps = "x" + ".a".repeat(257);
    err(steps + " + 1".repeat(257), "nesting-exceeded", whole(steps));
    // A conditional is counted from the outermost: link 257 of the run is the 257th `?`.
    const run = "c ? 1 : ".repeat(257) + "2";
    err("(" + run + ") + 1", "nesting-exceeded", [1, 2 + 8 * 256, 1, run.length + 2]);
  });

  test("another parse diagnostic comes first, a level past the limit among them", () => {
    const src = "1" + " + 1".repeat(256) + " + " + "(".repeat(101) + "1" + ")".repeat(101);
    const r = parse(src);
    assert.equal(r.ok, false);
    if (r.ok) return;
    const d = r.diagnostics[0];
    assert.equal(d.code, "nesting-exceeded");
    assert.match(d.message, /levels of nesting/);
    // The right operand of the last `+` is level 1, so the 100th `(` opens level 101.
    const at = src.indexOf("(") + 99;
    assert.deepEqual(d.span, { start: at, end: at + 1 });
  });

  test("a chain of any length is counted with no cost to the stack", () => {
    const t0 = performance.now();
    const n = 100_000;
    err("1" + " + 1".repeat(n), "nesting-exceeded", [1, 1, 1, 2 + 4 * 257]);
    err("x" + ".a".repeat(n), "nesting-exceeded", [1, 1, 1, 2 + 2 * 257]);
    const conds = "c ? 1 : ".repeat(n / 2) + "2";
    err(conds, "nesting-exceeded", [1, 1 + 8 * 256, 1, conds.length + 1]);
    const ifs = "if (c) { 1 } " + "else if (c) { 1 } ".repeat(n / 4) + "else { 2 }";
    err(ifs, "nesting-exceeded", [1, 1 + 13 + 18 * 255 + 5, 1, ifs.length + 1]);
    // Parentheses join the chains of 99 levels: 20,000 links in one chain.
    const joined = "(".repeat(99) + "1" + (" + 1".repeat(200) + ")").repeat(99) + " + 1".repeat(200);
    const pre = "(".repeat(99) + "1" + " + 1".repeat(200) + ")" + " + 1".repeat(57);
    err(joined, "nesting-exceeded", [1, 99, 1, pre.length + 1]);
    const ms = performance.now() - t0;
    assert.ok(ms < 3000, `${ms.toFixed(0)} ms`);
  });

  test("the parts of a template are counted when every part has parsed", () => {
    const over = "x" + ".a".repeat(257);
    const fail = (text: string) => {
      const r = parseTemplateText(text);
      assert.equal(r.ok, false, text.slice(0, 40));
      return r.ok ? null : r.diagnostics[0];
    };
    // A later part's own parse diagnostic comes first.
    assert.equal(fail("a ${{ " + over + " }} b ${{ ) }}")!.code, "unexpected-token");
    // Of two parts too long, the first.
    const d = fail("a ${{ " + over + " }} b ${{ " + over + " }}")!;
    assert.equal(d.code, "nesting-exceeded");
    assert.deepEqual(d.span, { start: 6, end: 6 + over.length });
    assert.equal(parseTemplateText("a ${{ " + "x" + ".a".repeat(256) + " }} b ${{ " + "x" + ".a".repeat(256) + " }}").ok, true);
  });
});

// ---- the plain rule ----------------------------------------------------------

const LEVELS: Record<string, number> = { "??": 2, "||": 3, "&&": 4, "==": 5, "!=": 5, "<": 6, "<=": 6, ">": 6, ">=": 6, in: 6, "not-in": 6, "+": 7, "-": 7, "*": 8, "/": 8, "%": 8 };

type N = A.Node & { [k: string]: unknown };

/** Every node of a tree, by any field that holds one: a walk that knows no node kind. */
function nodes(root: A.Node): N[] {
  const out: N[] = [];
  const seen = new Set<object>();
  const visit = (v: unknown): void => {
    if (v === null || typeof v !== "object" || v instanceof Map || seen.has(v)) return;
    seen.add(v);
    if (Array.isArray(v)) {
      for (const x of v) visit(x);
      return;
    }
    const o = v as { kind?: unknown; span?: unknown };
    if (typeof o.kind === "string" && typeof o.span === "object") out.push(o as N);
    for (const x of Object.values(o)) visit(x);
  };
  visit(root);
  return out;
}

/**
 * 01 13.3 as written, by recursion: each node's link in its chain, then link
 * `limit + 1` of the least span.
 */
function plainRule(root: A.Node, limit: number): A.Node | null {
  const all = nodes(root);
  const level = (n: A.Node): number => (n.kind === "Binary" ? (LEVELS[n.op] ?? 0) : n.kind === "As" ? 6 : 0);
  const isRead = (n: A.Node): boolean => (n.kind === "Member" || n.kind === "Index") && n.x.kind === "Bad";
  const isStep = (n: A.Node): boolean =>
    !isRead(n) && (n.kind === "Member" || n.kind === "Index" || n.kind === "MethodCall" || (n.kind === "Each" && n.x !== null));
  const link = new Map<A.Node, number>();
  // Operators: from the innermost.
  const opLink = (n: A.Binary | A.As): number => (level(n.x) === level(n) ? opLink(n.x as A.Binary) + 1 : 1);
  // Steps: from the innermost; an Each counts itself, then each read.
  const stepEnd = (n: A.Node): number => {
    if (!isStep(n)) return 0;
    const s = n as A.Member | A.Index | A.MethodCall | A.Each;
    const own = stepEnd(s.x!) + 1;
    link.set(s, own);
    if (s.kind === "Each") {
      s.reads.forEach((r, j) => link.set(r, own + 1 + j));
      return own + s.reads.length;
    }
    return own;
  };
  for (const n of all) {
    if (level(n) > 0) link.set(n, opLink(n as A.Binary));
    else if (isStep(n)) stepEnd(n);
  }
  // A later star's reads: a chain of their own.
  for (const n of all) if (n.kind === "Each" && n.x === null) n.reads.forEach((r, j) => link.set(r, 1 + j));
  // Conditionals: from the outermost.
  const elseOf = new Set<A.Node>();
  for (const n of all) if (n.kind === "Cond" && n.else.kind === "Cond") elseOf.add(n.else);
  for (const n of all) {
    if (n.kind !== "Cond" || elseOf.has(n)) continue;
    let k = 1;
    for (let c: A.Expr = n; c.kind === "Cond"; c = c.else) link.set(c, k++);
  }
  let best: A.Node | null = null;
  for (const [n, k] of link) {
    if (k !== limit + 1) continue;
    if (best === null || n.span.start < best.span.start || (n.span.start === best.span.start && n.span.end < best.span.end)) best = n;
  }
  return best;
}

/** A small random generator, mulberry32. */
function random(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

/**
 * Random programs of every form that makes or ends a chain. An operand that is
 * not an atom is written in parentheses, which join the chains of one level.
 */
function program(r: () => number): string {
  const pick = <T>(xs: readonly T[]): T => xs[Math.floor(r() * xs.length)];
  const len = () => 1 + Math.floor(r() * 5);
  const ATOMS = ["x", "1", "c", "s", "[1, x]", "{a: x}", "f(x)", "xs"];
  const atom = () => pick(ATOMS);
  const operand = (d: number): string => (d <= 0 || r() < 0.4 ? atom() : "(" + expr(d - 1) + ")");
  const body = (d: number): string => {
    const e = expr(d - 1);
    return e.startsWith("{") ? "(" + e + ")" : e;
  };
  const OPS: readonly (readonly string[])[] = [
    ["??"], ["||"], ["&&"], ["==", "!="], ["<", "<=", ">", ">=", "in", "not in", "as", "is"], ["+", "-"], ["*", "/", "%"],
  ];
  const TYPES = ["int", "any", "string[]", "{a: int}"];
  const isCmp = (op: string) => op !== "as" && op !== "is" && !["??", "||", "&&", "+", "-", "*", "/", "%"].includes(op);
  const ops = (d: number): string => {
    const level = pick(OPS);
    let s = operand(d);
    let prevCmp = false;
    for (let i = 0, k = len(); i < k; i++) {
      const op = pick(level);
      if ((prevCmp && (isCmp(op) || op === "as" || op === "is")) || r() < 0.25) s = "(" + s + ")";
      s += op === "as" || op === "is" ? ` ${op} ${pick(TYPES)}` : ` ${op} ${operand(d)}`;
      prevCmp = isCmp(op);
    }
    return s;
  };
  const steps = (d: number): string => {
    let s = pick(["x", "xs", "(" + expr(d - 1) + ")", "[x, 1]"]);
    for (let i = 0, k = len() + 1; i < k; i++) {
      const step = pick([".a", "?.a", "[0]", "?.[0]", "[*]", "?.[*]", ".f()", "?.f(x)", "IDX", "CALL"]);
      if (step === "IDX") s += "[" + expr(d - 1) + "]";
      else if (step === "CALL") s += ".g(y => " + body(d) + ", " + expr(d - 1) + ")";
      else s += step;
      if (r() < 0.2) s = "(" + s + ")";
    }
    return s;
  };
  const cond = (d: number): string => {
    if (d <= 0) return "c ? 1 : 2";
    let s = "";
    for (let i = 0, k = len(); i < k; i++) {
      const then = r() < 0.3 ? cond(d - 1) : operand(d);
      if (r() < 0.25) {
        s += operand(d) + " ? " + then + " : (";
        return s + cond(d - 1) + ")";
      }
      s += operand(d) + " ? " + then + " : ";
    }
    return s + (r() < 0.2 ? ifs(d - 1) : operand(d));
  };
  const branch = (d: number): string =>
    r() < 0.2 ? "{ const k = " + expr(d - 1) + "; " + body(d) + " }" : "{ " + body(d) + " }";
  const ifs = (d: number): string => {
    if (d <= 0) return "if (c) { 1 } else { 2 }";
    let s = "if (" + expr(d - 1) + ") " + branch(d);
    for (let i = 1, k = len(); i < k; i++) s += " else if (" + expr(d - 1) + ") " + branch(d);
    const last = r();
    if (d > 0 && last < 0.25) return s + " else { " + ifs(d - 1) + " }";
    if (d > 0 && last < 0.4) return s + " else { " + cond(d - 1) + " }";
    if (d > 0 && last < 0.5) return s + " else { const k = 1; " + ifs(d - 1) + " }";
    return s + " else " + branch(d);
  };
  const expr = (d: number): string => {
    if (d <= 0) return atom();
    switch (pick(["ops", "ops", "steps", "steps", "cond", "if", "match", "try", "list", "map", "template", "unary", "call", "pow", "lambda"])) {
      case "ops":
        return ops(d);
      case "steps":
        return steps(d);
      case "cond":
        return cond(d);
      case "if":
        return ifs(d);
      case "match":
        return "match x { 1 => " + operand(d) + ", 2 if (" + expr(d - 1) + ") => " + operand(d) + ", _ => " + operand(d) + " }";
      case "try":
        return "try { " + body(d) + " } catch (e) { " + body(d) + " }";
      case "list":
        return "[" + expr(d - 1) + ", ..." + operand(d) + "]";
      case "map":
        return "{a: " + expr(d - 1) + ", [" + expr(d - 1) + "]: " + expr(d - 1) + ", ...m}";
      case "template":
        return "`a${" + expr(d - 1) + "}b${" + expr(d - 1) + "}`";
      case "unary":
        return "!" + operand(d);
      case "call":
        return "f(" + expr(d - 1) + ", (p = " + expr(d - 1) + ") => " + body(d) + ")";
      case "pow":
        return operand(d) + " ** " + operand(d);
      default:
        return "{ const {q = " + expr(d - 1) + "} = m; const [w = " + expr(d - 1) + "] = xs; " + "q }";
    }
  };
  const lines = Math.floor(r() * 3);
  let s = "";
  for (let i = 0; i < lines; i++) s += "const v" + i + " = " + expr(3) + ";\n";
  return s + expr(4);
}

describe("01 13.3: the count against the plain rule", () => {
  test("random programs, with low limits", () => {
    let programs = 0;
    let found = 0;
    for (let seed = 1; seed <= 300; seed++) {
      const src = program(random(seed));
      const p = parse(src);
      assert.ok(p.ok, `seed ${seed}: ${src}\n${p.ok ? "" : JSON.stringify(p.diagnostics[0])}`);
      if (!p.ok) continue;
      programs++;
      for (const limit of [1, 2, 3, 4, 6, 9, MAX_LINKS]) {
        const want = plainRule(p.program, limit);
        const got = overChain([p.program], limit);
        if (got !== null) found++;
        assert.equal(got, want, `seed ${seed}, limit ${limit}: got ${got?.kind} ${JSON.stringify(got?.span)}, want ${want?.kind} ${JSON.stringify(want?.span)}\n${src}`);
      }
    }
    assert.equal(programs, 300);
    assert.ok(found > 600, `${found} programs with a chain over a limit`);
  });
});
