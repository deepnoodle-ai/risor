// The check deadline and cancellation (05-types.md 20.8, R423): the limit
// `checkDeadlineMs` of an environment, and a signal given to check, compile
// and load. A check past either fails with one diagnostic, `check-limit`, of
// phase `check`, with no span; completion and hover give their empty result.

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { createEnv, loadValue, LoadError, parse, parseTemplate, RisorError } from "../src/index.ts";
import { caseFile } from "../src/testing.ts";
import type { Env } from "../src/index.ts";

const PASSED = { phase: "check", code: "check-limit", message: "the check passed its deadline" };
const CANCELLED = { phase: "check", code: "check-limit", message: "the host cancelled the check" };

/** The diagnostics of a call that throws RisorError, or [] when it does not throw. */
function diagnostics(f: () => unknown): unknown[] {
  try {
    f();
  } catch (e) {
    assert.ok(e instanceof RisorError, String(e));
    return e.diagnostics.map((d) => ({ ...d }));
  }
  return [];
}

/** A signal whose `aborted` turns true at its nth read: the check reads it while it runs. */
function abortedAtRead(n: number): { signal: AbortSignal; reads: () => number } {
  let reads = 0;
  const signal = {
    get aborted() {
      reads++;
      return reads >= n;
    },
  } as unknown as AbortSignal;
  return { signal, reads: () => reads };
}

// Programs whose check takes a long time with no deadline (the shapes of the corpus of #752 and #767). A union
// has at most 256 variants and a chain at most 256 links (05 20.9, 01 13.3), so each program repeats a tagged
// union of 256 variants, read under 256 facts about its tag, over many const lines of one line of text. Each
// took 2 to 6 s before #767 at one union of 8,000 to 12,000 variants; at these sizes, 0.2 to 0.5 s.
const ands = (n: number, f: (i: number) => string, op: string) => Array.from({ length: n }, (_, i) => f(i)).join(op);
const unionJ = (j: number) => `type Un${j} = ` + ands(256, (i) => `{k: "a${i}", v: int}`, " | ") + `; const u${j} = x as Un${j}; `;
const SLOW: Record<string, string> = {
  or_tag: ands(48, (j) => unionJ(j) + `const r${j} = if (` + ands(255, (i) => `u${j}.k == "a${i}"`, " || ") + `) { u${j}.v } else { u${j}.v };`, " ") +
    " const u = u0; if (" + ands(255, (i) => `u.k == "a${i}"`, " || ") + ") { u.v } else { u.v }",
  match_tag: ands(64, (j) => unionJ(j) + `const r${j} = match u${j}.k {` + ands(256, (i) => `"a${i}" => u${j}.v`, ", ") + "};", " ") + " r0",
  elseif_tag: ands(64, (j) => unionJ(j) + `const r${j} = if (u${j}.k == "a0") { u${j}.v }` + ands(254, (i) => ` else if (u${j}.k == "a${i + 1}") { u${j}.v }`, "") + ` else { u${j}.v };`, " ") + " r0",
};

/** Check x in env; the time it took and its diagnostics. */
function timed(env: Env, src: string): { ms: number; diags: unknown[] } {
  const x = parse(src);
  const t0 = performance.now();
  const diags = diagnostics(() => env.check(x));
  return { ms: performance.now() - t0, diags };
}

describe("the check deadline (05 20.8)", () => {
  test("a deadline of zero fails every check, with one diagnostic and no span", () => {
    const env = createEnv({ vars: { n: "int" }, limits: { checkDeadlineMs: 0 } });
    assert.deepEqual(diagnostics(() => env.check(parse("n + 1"))), [PASSED]);
    assert.deepEqual(diagnostics(() => env.compile(parse("n + 1"))), [PASSED]);
    // Even a check with errors of its own: the stop is its only diagnostic.
    assert.deepEqual(diagnostics(() => env.check(parse("nope + 1"))), [PASSED]);
    assert.deepEqual(diagnostics(() => env.check(parse('n + "a"'))), [PASSED]);
    // An unchecked compile has no check to stop.
    assert.equal(env.compile(parse("n + 1"), { check: false }).run({ n: 1 }), 2);
    // A parse error comes before the check.
    assert.equal((diagnostics(() => env.check(parse("n +")))[0] as { phase: string }).phase, "parse");
  });

  test("it covers the load, templates and the test runner", () => {
    const env = createEnv({ limits: { checkDeadlineMs: 0 } });
    try {
      loadValue(env, "{port: 80}", { expected: "{port: int}" });
      assert.fail("loaded");
    } catch (e) {
      assert.ok(e instanceof LoadError, String(e));
      assert.equal(e.step, 2);
      assert.deepEqual(e.diagnostics.map((d) => ({ ...d })), [PASSED]);
    }
    assert.deepEqual(diagnostics(() => env.compile(parseTemplate("a ${1 + 2} b").program("string"))), [PASSED]);
    const f = caseFile([{ name: "a", source: "1 + 2", expect: { value: 3 } }], { update: false, base: env });
    const v = f.cases[0].run();
    assert.equal(v.status, "fail");
    assert.match(v.report, /the check passed its deadline/);
  });

  test("a child keeps the deadline; null turns it off; a check within it is unchanged", () => {
    const env = createEnv({ vars: { n: "int" }, limits: { checkDeadlineMs: 0 } });
    assert.deepEqual(diagnostics(() => env.with({ limits: { steps: 10 } }).check(parse("n"))), [PASSED]);
    assert.equal(env.with({ limits: { checkDeadlineMs: null } }).check(parse("n")).type.toString(), "int");
    const roomy = createEnv({ vars: { n: "int" }, limits: { checkDeadlineMs: 60_000 } });
    const plain = createEnv({ vars: { n: "int" } });
    for (const src of ["n + 1", 'n + "a"', "[n, null][0] ?? 2", "nope"]) {
      assert.deepEqual(diagnostics(() => roomy.check(parse(src))), diagnostics(() => plain.check(parse(src))), src);
    }
    assert.equal(roomy.check(parse("{a: n}")).type.toString(), plain.check(parse("{a: n}")).type.toString());
    // A check that stopped leaves nothing behind: the next check of another environment has no deadline.
    assert.deepEqual(diagnostics(() => env.check(parse("n"))), [PASSED]);
    assert.equal(plain.check(parse("n")).type.toString(), "int");
  });

  test("a child inherits the limits the parent was made with, not a later change to the caller's object", () => {
    const options = { vars: { n: "int" }, limits: { checkDeadlineMs: 0 as number | null, steps: 5 } };
    const parent = createEnv(options);
    options.limits.checkDeadlineMs = null;
    options.limits.steps = 1_000;
    assert.deepEqual(diagnostics(() => parent.check(parse("n"))), [PASSED]);
    const child = parent.with({});
    assert.deepEqual(diagnostics(() => child.check(parse("n"))), [PASSED]);
    // A child's own null still turns it off; the parent's steps stand.
    const off = parent.with({ limits: { checkDeadlineMs: null } });
    assert.equal(off.check(parse("n")).type.toString(), "int");
    assert.throws(() => off.compile(parse("[1, 2, 3, 4, 5, 6].map(x => x + 1)")).run({ n: 1 }), (e: unknown) => e instanceof RisorError && e.diagnostics[0].code === "steps-exceeded");
  });

  test("a bad deadline is bad-limit", () => {
    for (const ms of [-1, Number.NaN, Infinity, "5" as unknown as number]) {
      assert.deepEqual(diagnostics(() => createEnv({ limits: { checkDeadlineMs: ms } })), [
        { phase: "declare", code: "bad-limit", message: "the check deadline must be a number of milliseconds of 0 or more, or off" },
      ]);
    }
  });

  test("a deadline of 50 ms ends a slow check within a second and under 500 MB", () => {
    const env = createEnv({ vars: { x: "any" }, limits: { checkDeadlineMs: 50 } });
    for (const [name, src] of Object.entries(SLOW)) {
      const { ms, diags } = timed(env, src);
      assert.deepEqual(diags, [PASSED], name);
      assert.ok(ms < 1000, `${name}: ${ms.toFixed(0)} ms`);
      const rss = process.memoryUsage().rss / 2 ** 20;
      assert.ok(rss < 500, `${name}: ${rss.toFixed(0)} MB`);
    }
  });

  test("completion and hover give their empty result past the deadline", () => {
    const env = createEnv({ vars: { n: "int", x: "any" }, limits: { checkDeadlineMs: 0 } });
    assert.deepEqual(env.complete("n + ", { line: 1, column: 5 }), { span: { start: { line: 1, column: 5 }, end: { line: 1, column: 5 } }, items: [] });
    assert.equal(env.hover("n + 1", { line: 1, column: 1 }), null);
    // A path that checks nothing: the repair fails on the leading `)`, and the names of the library are
    // offered without a check. Before: `len` past a deadline of zero.
    assert.deepEqual(env.complete(") le", { line: 1, column: 5 }), { span: { start: { line: 1, column: 5 }, end: { line: 1, column: 5 } }, items: [] });
    assert.ok(createEnv().complete(") le", { line: 1, column: 5 }).items.some((i) => i.label === "len"));
    // A slow program, with a deadline it passes.
    const slow = env.with({ limits: { checkDeadlineMs: 50 } });
    const src = SLOW.or_tag;
    const t0 = performance.now();
    // The position of `v` in the last `u.v`: with no deadline, a field of u, after a long check.
    const at = { line: 1, column: src.length - 2 };
    assert.deepEqual(slow.complete(src, at), { span: { start: at, end: at }, items: [] });
    assert.equal(slow.hover(src, at), null);
    assert.ok(performance.now() - t0 < 2000);
    // With no deadline they work as before.
    const plain = createEnv({ vars: { n: "int" } });
    assert.ok(plain.complete("n + ", { line: 1, column: 5 }).items.length > 0);
    assert.equal(plain.hover("n + 1", { line: 1, column: 1 })?.type, "int");
  });
});

describe("cancelling a check (05 20.8)", () => {
  test("a signal aborted before the call stops check, compile and load", () => {
    const env = createEnv({ vars: { n: "int" } });
    const ac = new AbortController();
    ac.abort();
    assert.deepEqual(diagnostics(() => env.check(parse("n + 1"), undefined, undefined, { signal: ac.signal })), [CANCELLED]);
    assert.deepEqual(diagnostics(() => env.compile(parse("n + 1"), { signal: ac.signal })), [CANCELLED]);
    try {
      loadValue(createEnv(), "{port: 80}", { expected: "{port: int}", signal: ac.signal });
      assert.fail("loaded");
    } catch (e) {
      assert.ok(e instanceof LoadError, String(e));
      assert.equal(e.step, 2);
      assert.deepEqual(e.diagnostics.map((d) => ({ ...d })), [CANCELLED]);
    }
    // A signal not aborted changes nothing.
    assert.equal(env.compile(parse("n + 1"), { signal: new AbortController().signal }).run({ n: 1 }), 2);
  });

  test("a signal aborted while the check runs stops it at its next test", () => {
    const env = createEnv({ vars: { x: "any" } });
    const s = abortedAtRead(4);
    const x = parse(SLOW.match_tag);
    const t0 = performance.now();
    assert.deepEqual(diagnostics(() => env.compile(x, { signal: s.signal })), [CANCELLED]);
    assert.equal(s.reads(), 4);
    assert.ok(performance.now() - t0 < 1000);
  });

  test("a short program reads the signal at each node it checks, and once more after the last", () => {
    // Before: the signal was read once in 1,024 tests, so a short program finished unread.
    const env = createEnv({ vars: { n: "int" } });
    const x = parse("[n, n + 1, n * 2, [n]]");
    // A signal that is never set: count the reads of one check.
    const count = abortedAtRead(Infinity);
    assert.equal(env.check(x, undefined, undefined, { signal: count.signal }).type.toString(), "(int | int[])[]");
    const reads = count.reads();
    assert.ok(reads >= 9, `${reads} reads for 8 nodes`);
    // Set at any read from the second to the last, the check is cancelled.
    for (let k = 2; k <= reads; k++) {
      assert.deepEqual(diagnostics(() => env.check(x, undefined, undefined, { signal: abortedAtRead(k).signal })), [CANCELLED], `set at read ${k}`);
    }
  });

  test("the deadline and the signal: the first to stop the check names it", () => {
    const env = createEnv({ vars: { x: "any" }, limits: { checkDeadlineMs: 0 } });
    const ac = new AbortController();
    ac.abort();
    // The signal is read first.
    assert.deepEqual(diagnostics(() => env.compile(parse("1"), { signal: ac.signal })), [CANCELLED]);
    assert.deepEqual(diagnostics(() => env.compile(parse("1"), { signal: abortedAtRead(1_000_000).signal })), [PASSED]);
  });
});
