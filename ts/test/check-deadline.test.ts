// The check deadline and cancellation (05-types.md 20.8, R423, R431): the
// limit `checkDeadlineMs` of an environment, 1,000 ms when not given, and a
// signal given to check, compile and load. A check past either fails with one
// diagnostic, `check-limit`, of phase `check`, with no span; completion and
// hover give their empty result.

import { describe, mock, test } from "node:test";
import assert from "node:assert/strict";
import {
  createEnv, DEFAULT_CHECK_DEADLINE_MS, Env, loadValue, LoadError, parse, parseTemplate, RisorError,
} from "../src/index.ts";
import { envCheckDeadlineMs } from "../src/host/api.ts";
import type { Case } from "../src/suite/casefile.ts";
import { assistOutcome, executeCase } from "../src/suite/runner.ts";
import { caseFile, caseFileText } from "../src/testing.ts";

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

  test("it covers the load and templates; the test runner takes none, even with a base that has one", () => {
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
    // 20.8 items 5 and 6: the test runner is a runner of cases, and the child of the base it builds has no
    // deadline. Before: the case failed with the base's.
    const f = caseFile([{ name: "a", source: "1 + 2", expect: { value: 3 } }], { update: false, base: env });
    const v = f.cases[0].run();
    assert.equal(v.status, "pass", v.report);
    // The base keeps its own.
    assert.deepEqual(diagnostics(() => env.check(parse("1 + 2"))), [PASSED]);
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

  test("staticRules (type lines, annotations, as/is) runs inside withCheckBudget (#6.1)", () => {
    const env = createEnv({ vars: { x: "any" } });
    // Compare signal reads: with staticRules inside withCheckBudget, resolving a large type line
    // polls the signal BEFORE check() starts; outside withCheckBudget, staticRules does all the
    // work unpolled and signal is only read in check().
    const heavyTypes = ands(48, (j) => `type U${j} = ` + ands(256, (i) => `{k: "a${i}", v: int}`, " | ") + ";", " ") + " 1";
    const heavy = parse(heavyTypes);
    const countHeavy = abortedAtRead(Infinity);
    env.check(heavy, undefined, undefined, { signal: countHeavy.signal });
    const countPlain = abortedAtRead(Infinity);
    env.check(parse("1"), undefined, undefined, { signal: countPlain.signal });
    // 48 * 256 union variants resolved in staticRules must tick many times more than checking `1` alone.
    assert.ok(countHeavy.reads() > countPlain.reads() + 10, `expected staticRules to poll signal: heavy=${countHeavy.reads()}, plain=${countPlain.reads()}`);

    // Pre-aborted signal aborts during staticRules in check() and compile() on the first poll,
    // without resolving all 48 * 256 union variants.
    const t0 = performance.now();
    const s1 = abortedAtRead(1);
    assert.deepEqual(diagnostics(() => env.check(heavy, undefined, undefined, { signal: s1.signal })), [CANCELLED]);
    const ms1 = performance.now() - t0;
    assert.equal(s1.reads(), 1);
    assert.ok(ms1 < 25, `pre-aborted check on 48x256 type lines took ${ms1.toFixed(1)} ms`);

    const t1 = performance.now();
    const s2 = abortedAtRead(1);
    assert.deepEqual(diagnostics(() => env.compile(heavy, { signal: s2.signal })), [CANCELLED]);
    const ms2 = performance.now() - t1;
    assert.equal(s2.reads(), 1);
    assert.ok(ms2 < 25, `pre-aborted compile on 48x256 type lines took ${ms2.toFixed(1)} ms`);
  });
});

describe("the check deadline is one second by default (05 20.8 item 1, R431)", () => {
  /**
   * Run f under a clock that moves on `step` ms at each read: the check
   * deadline reads it when a check starts and at each of its tests. A
   * small check reads it twice more, at its first node and as its last
   * test, so it passes its deadline exactly when two steps are the
   * deadline or more, whatever the speed of the machine.
   */
  function underClock<T>(step: number, f: () => T): T {
    let reads = 0;
    const m = mock.method(performance, "now", () => reads++ * step);
    try {
      return f();
    } finally {
      m.mock.restore();
    }
  }

  const deadlineOf = (env: Env) => envCheckDeadlineMs(env);
  const vars = { n: "int" };

  test("an environment that gives none has 1,000 ms; null, 0 and a duration are kept", () => {
    assert.equal(DEFAULT_CHECK_DEADLINE_MS, 1_000);
    assert.equal(deadlineOf(createEnv()), 1_000);
    assert.equal(deadlineOf(createEnv({ limits: {} })), 1_000);
    // A key whose value is undefined is not given: the default, not off.
    assert.equal(deadlineOf(createEnv({ limits: { checkDeadlineMs: undefined } })), 1_000);
    assert.equal(deadlineOf(createEnv({ limits: { checkDeadlineMs: null } })), null);
    assert.equal(deadlineOf(createEnv({ limits: { checkDeadlineMs: 0 } })), 0);
    assert.equal(deadlineOf(createEnv({ limits: { checkDeadlineMs: 2_500 } })), 2_500);
    // It is not described, so an environment from a description has the default.
    const off = createEnv({ vars, limits: { checkDeadlineMs: null } });
    assert.equal("checkDeadlineMs" in off.describe().limits, false);
    assert.equal(deadlineOf(Env.fromDescription(off.describe())), 1_000);
  });

  test("a check that reaches 1,000 ms by the clock at its last test fails under the default, and passes with null or a longer one", () => {
    const x = parse("n + 1");
    const dflt = createEnv({ vars });
    assert.equal(underClock(499, () => dflt.check(x).type.toString()), "int");
    assert.deepEqual(underClock(500, () => diagnostics(() => dflt.check(x))), [PASSED]);
    assert.equal(underClock(1e9, () => createEnv({ vars, limits: { checkDeadlineMs: null } }).check(x).type.toString()), "int");
    const set = createEnv({ vars, limits: { checkDeadlineMs: 5_000 } });
    assert.equal(underClock(2_499, () => set.check(x).type.toString()), "int");
    assert.deepEqual(underClock(2_500, () => diagnostics(() => set.check(x))), [PASSED]);
    // A deadline of zero fails every check, even under a clock that stands still.
    assert.deepEqual(underClock(0, () => diagnostics(() => createEnv({ vars, limits: { checkDeadlineMs: 0 } }).check(x))), [PASSED]);
  });

  test("a check of many nodes, whose clock passes a second, is refused under the default and checked with null", () => {
    // About 1,500 nodes: the clock is read at the first node and then at least once in each 256 (05 20.8
    // item 3), so at 600 ms a read the check passes one second by its third read.
    const src = "[" + Array.from({ length: 500 }, (_, i) => `n + ${i}`).join(", ") + "]";
    const x = parse(src);
    assert.deepEqual(underClock(600, () => diagnostics(() => createEnv({ vars }).compile(x))), [PASSED]);
    assert.equal(underClock(600, () => createEnv({ vars, limits: { checkDeadlineMs: null } }).check(x).type.toString()), "int[]");
    assert.equal(underClock(600, () => createEnv({ vars, limits: { checkDeadlineMs: 3_600_000 } }).check(x).type.toString()), "int[]");
  });

  test("with a deadline alone, the clock is read at the first node and at least once in each 256 nodes (05 20.8 item 3)", () => {
    const x = parse("[" + Array.from({ length: 500 }, (_, i) => `n + ${i}`).join(", ") + "]");
    // With a signal, it is read at each node: the count of the node tests.
    let tests = 0;
    const signal = { get aborted() { tests++; return false; } } as unknown as AbortSignal;
    createEnv({ vars, limits: { checkDeadlineMs: null } }).check(x, undefined, undefined, { signal });
    const env = createEnv({ vars });
    let reads = 0;
    const m = mock.method(performance, "now", () => {
      reads++;
      return 0;
    });
    try {
      env.check(x);
    } finally {
      m.mock.restore();
    }
    // One read when the check starts, then the tests.
    assert.ok(tests > 1_000, `${tests} node tests`);
    assert.ok(reads - 1 >= Math.ceil(tests / 256), `${reads} reads for ${tests} node tests`);
    // Not at each node: a read of the clock costs more than a count.
    assert.ok(reads < tests / 8, `${reads} reads for ${tests} node tests`);
  });

  test("everything that checks uses the default: check, compile, load, a template, completion and hover", () => {
    const env = createEnv({ vars });
    underClock(1_000, () => {
      assert.deepEqual(diagnostics(() => env.check(parse("n + 1"))), [PASSED]);
      assert.deepEqual(diagnostics(() => env.compile(parse("n + 1"))), [PASSED]);
      try {
        loadValue(env, "{port: 80}", { expected: "{port: int}" });
        assert.fail("loaded");
      } catch (e) {
        assert.ok(e instanceof LoadError, String(e));
        assert.equal(e.step, 2);
        assert.deepEqual(e.diagnostics.map((d) => ({ ...d })), [PASSED]);
      }
      assert.deepEqual(diagnostics(() => env.compile(parseTemplate("a ${{ n + 2 }} b").program("string"))), [PASSED]);
      // Not the test runner: a case runs in a child of the host's base with no deadline (20.8 item 6).
      const v = caseFile([{ name: "a", source: "1 + 2", expect: { value: 3 } }], { update: false, base: env }).cases[0].run();
      assert.equal(v.status, "pass", v.report);
      assert.deepEqual(env.complete("n + ", { line: 1, column: 5 }).items, []);
      assert.equal(env.hover("n + 1", { line: 1, column: 1 }), null);
    });
    // With null, under the same clock, each gives its result.
    const off = createEnv({ vars, limits: { checkDeadlineMs: null } });
    underClock(1_000, () => {
      assert.equal(off.compile(parse("n + 1")).run({ n: 1 }), 2);
      assert.deepEqual(loadValue(off, "{port: 80}", { expected: "{port: int}" }), { port: 80 });
      assert.equal(off.compile(parseTemplate("a ${{ n + 2 }} b").program("string")).run({ n: 1 }), "a 3 b");
      assert.equal(caseFile([{ name: "a", source: "1 + 2", expect: { value: 3 } }], { update: false, base: off }).cases[0].run().status, "pass");
      assert.ok(off.complete("n + ", { line: 1, column: 5 }).items.length > 0);
      assert.equal(off.hover("n + 1", { line: 1, column: 1 })?.type, "int");
    });
  });

  test("a runner of suite cases turns it off in every environment it builds (05 20.8 items 5 and 6)", () => {
    underClock(1e9, () => {
      // The test runner with no base: the default environment, with the deadline off.
      const v = caseFile([{ name: "a", source: "n + 2", env: "{n: int}", vars: { n: 1 }, expect: { value: 3 } }], { update: false }).cases[0].run();
      assert.equal(v.status, "pass", v.report);
      // With a host's base, whatever its deadline: the child of it that a case runs in has none.
      for (const ms of [undefined, 0, 5_000]) {
        const base = createEnv({ vars, limits: { checkDeadlineMs: ms } });
        const w = caseFile([{ name: "a", source: "1 + 2", expect: { value: 3 } }], { update: false, base }).cases[0].run();
        assert.equal(w.status, "pass", `${ms}: ${w.report}`);
      }
      // The child keeps the base's other limits.
      const stepped = createEnv({ vars, limits: { checkDeadlineMs: 0, steps: 5 } });
      const child = executeCase({ name: "s", source: "1", expect: {} } as unknown as Case, true, true, false, { base: stepped }).env;
      assert.ok(child !== null);
      assert.equal(envCheckDeadlineMs(child), null);
      assert.equal(child.describe().limits.steps, 5);
      assert.equal(envCheckDeadlineMs(stepped), 0);
      // A program case file is checked when it is loaded.
      const p = caseFileText('[{name: "b", source: "1 + 2", expect: {value: 3}}]', true, { update: false });
      assert.equal(p.cases[0].run().status, "pass");
      // A completion case.
      const c = assistOutcome({ name: "c", source: "", expect: {}, tool: { kind: "complete", text: "n + ‸" }, env: "{n: int}" } as unknown as Case);
      assert.ok(c.ok && c.completion !== undefined && c.completion.items.some((i) => i.label === "n"));
      // A run case of the suite, as scripts/outcome.ts and test/suite.test.ts run it.
      const e = executeCase({ name: "d", source: "n * 2", env: "{n: int}", vars: { n: 4 }, expect: {} } as unknown as Case, true);
      assert.ok(e.env !== null);
      assert.equal(envCheckDeadlineMs(e.env), null);
    });
  });

  test("a child keeps its parent's setting unless it gives one", () => {
    const dflt = createEnv({ vars });
    assert.equal(deadlineOf(dflt.with({})), 1_000);
    assert.equal(deadlineOf(dflt.with({ vars: { m: "int" }, limits: { steps: 10 } })), 1_000);
    assert.deepEqual(underClock(1_000, () => diagnostics(() => dflt.with({ vars: { m: "int" } }).check(parse("m")))), [PASSED]);
    const off = createEnv({ vars, limits: { checkDeadlineMs: null } });
    assert.equal(deadlineOf(off.with({})), null);
    assert.equal(deadlineOf(off.with({ limits: { steps: 10 } })), null);
    assert.equal(deadlineOf(off.with({ limits: { checkDeadlineMs: undefined } })), null);
    assert.equal(deadlineOf(off.with({}).with({ vars: { m: "int" } })), null);
    assert.equal(underClock(1e9, () => off.with({ vars: { m: "int" } }).check(parse("m + n")).type.toString()), "int");
    const set = createEnv({ vars, limits: { checkDeadlineMs: 2_500 } });
    assert.equal(deadlineOf(set.with({})), 2_500);
    assert.equal(deadlineOf(set.with({ limits: { checkDeadlineMs: null } })), null);
    assert.equal(deadlineOf(dflt.with({ limits: { checkDeadlineMs: null } })), null);
    assert.equal(deadlineOf(off.with({ limits: { checkDeadlineMs: 0 } })), 0);
    assert.equal(deadlineOf(off.with({ limits: { checkDeadlineMs: 7_000 } }).with({})), 7_000);
  });
});
