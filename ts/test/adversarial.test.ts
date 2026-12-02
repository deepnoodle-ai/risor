// Adversarial regression tests for limits, the host boundary, nested runs with
// remaining(), host data conformance, and editor tools (issue #704).

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import {
  conform,
  conformAll,
  createEnv,
  decode,
  Env,
  format,
  formatTemplate,
  HostError,
  jsonText,
  parse,
  parseTemplate,
  renderJSON,
  RisorError,
  typeInt,
  listType,
  type HostFunction,
} from "../src/index.ts";
import { execute } from "../src/host/api.ts";
import { tokens } from "../src/tools/tokens.ts";

function errorCode(fn: () => unknown): string {
  try {
    fn();
  } catch (e) {
    if (e instanceof RisorError && e.diagnostics.length > 0) return e.diagnostics[0].code;
    throw e;
  }
  assert.fail("expected RisorError");
}

describe("adversarial: limits and OOM-before-charge", () => {
  const env = createEnv({
    groups: ["time", "json", "base64", "math"],
    varRecord: "{ s: string, xs: any[], m: map<any>, x: any }",
  });

  test("exponential string/list blowups stop at step or allocation limit", () => {
    const vars = { s: "a", xs: [], m: {}, x: null };
    assert.equal(errorCode(() => env.compile(parse(`"a".repeat(1000000000000000)`)).run(vars)), "steps-exceeded");
    assert.equal(errorCode(() => env.compile(parse(`range(1000000000000000)`)).run(vars)), "steps-exceeded");
    assert.equal(errorCode(() => env.compile(parse(`2 ** 10000`)).run(vars)), "number-range");

    const tiny = env.with({ limits: { steps: 10_000_000, allocation: 5 } });
    // String concatenation blowup: 2^20 chars.
    const dbl = Array.from({ length: 20 }, (_, i) =>
      i === 0 ? `const a0 = "0123456789abcdef";` : `const a${i} = a${i - 1} + a${i - 1};`,
    ).join("\n") + "\na19";
    assert.equal(errorCode(() => tiny.compile(parse(dbl)).run(vars)), "allocation-exceeded");
  });

  test("OOM-before-charge: json.parse, string.split, replaceAll, slice, padStart, Rendering", () => {
    const tiny = env.with({ limits: { steps: 10_000_000, allocation: 5 } });
    const bigJson = "[" + Array(50_000).fill("1").join(",") + "]";
    assert.equal(
      errorCode(() => tiny.compile(parse("json.parse(s)")).run({ s: bigJson, xs: [], m: {}, x: null })),
      "allocation-exceeded",
    );

    const bigCsv = "a,".repeat(100_000);
    assert.equal(
      errorCode(() => tiny.compile(parse(`s.split(",")`)).run({ s: bigCsv, xs: [], m: {}, x: null })),
      "allocation-exceeded",
    );
    assert.equal(
      errorCode(() => tiny.compile(parse(`s.replaceAll(",", "XXXXXXXXXX")`)).run({ s: bigCsv, xs: [], m: {}, x: null })),
      "allocation-exceeded",
    );
    assert.equal(
      errorCode(() => tiny.compile(parse(`s.slice(0, 50000)`)).run({ s: bigCsv, xs: [], m: {}, x: null })),
      "allocation-exceeded",
    );
    assert.equal(
      errorCode(() => tiny.compile(parse(`"x".padStart(100000, s)`)).run({ s: "a".repeat(100_000), xs: [], m: {}, x: null })),
      "allocation-exceeded",
    );

    const manyStrings = Array(10_000).fill("abcdef0123456789");
    assert.equal(
      errorCode(() => tiny.compile(parse("`${xs}`")).run({ s: "", xs: manyStrings, m: {}, x: null })),
      "allocation-exceeded",
    );
    assert.equal(
      errorCode(() => tiny.compile(parse("json.stringify(xs)")).run({ s: "", xs: manyStrings, m: {}, x: null })),
      "allocation-exceeded",
    );
    // Rendering past the 64 KB buffer cap still produces exact text when the budget allows.
    const bigRender = env.with({ limits: { steps: 1_000_000, allocation: 100_000 } });
    const rendered = bigRender.compile(parse("`${xs}`")).run({ s: "", xs: manyStrings, m: {}, x: null }) as string;
    assert.ok(rendered.length > 150_000);
    assert.equal(rendered.startsWith(`["abcdef0123456789"`), true);
  });

  test("time.duration and time.parse stay linear on pathological inputs", () => {
    const dur = "0." + "0".repeat(10_000) + "1s" + "1s".repeat(10_000);
    const t0 = performance.now();
    const got = env.compile(parse("time.duration(s)")).run({ s: dur, xs: [], m: {}, x: null });
    assert.equal(got, 10_000);
    assert.ok(performance.now() - t0 < 2_000, "time.duration took too long");

    // Huge fraction uses fixed-column scratch memory and charges 0 allocation units.
    const zeroAlloc = env.with({ limits: { steps: 1_000_000, allocation: 0 } });
    const hugeFrac = "1." + "0".repeat(200_000) + "5s";
    const measured = zeroAlloc.compile(parse("time.duration(s)")).measure({ s: hugeFrac, xs: [], m: {}, x: null });
    assert.equal(measured.value, 1);
    assert.equal(measured.usage.allocated, 0);

    // Large carry sums propagate without dropping high digits.
    const prog = env.compile(parse("time.duration(s)"));
    const evalDur = (s: string) => prog.run({ s, xs: [], m: {}, x: null }) as number;
    assert.equal(evalDur("1d".repeat(200_000)), 17_280_000_000);
    assert.equal(evalDur("100000000d".repeat(2_000)), 1.728e16);
    assert.equal(errorCode(() => evalDur("1" + "0".repeat(308) + "s" + "1" + "0".repeat(308) + "s")), "number-range");

    // Exact midpoint tiebreaking around 1 + 2^-53 (midpoint between 1 and 1 + 2^-52).
    const nextUp = 1 + Number.EPSILON;
    const midExact = "1.00000000000000011102230246251565404236316680908203125";
    const belowMid = "1.00000000000000011102230246251565404236316680908203124" + "9".repeat(1120 - 53) + "s";
    const tiny = "0." + "0".repeat(1120) + "1s";
    assert.equal(evalDur(`${midExact}s0.${"0".repeat(200_000)}1s`), nextUp);
    assert.equal(evalDur(belowMid + tiny.repeat(9)), 1);
    assert.equal(evalDur(belowMid + tiny.repeat(10)), 1);
    assert.equal(evalDur(belowMid + tiny.repeat(11)), nextUp);
    const ninesWin = `0.${"0".repeat(1120)}${"9".repeat(1024)}s`;
    const tiny2 = `0.${"0".repeat(2144)}1s`;
    assert.equal(evalDur(belowMid + ninesWin + tiny2.repeat(10)), 1);
    assert.equal(evalDur(belowMid + ninesWin + tiny2.repeat(11)), nextUp);

    const ts = "2020-01-01T00:00:00." + "1".repeat(50_000) + "Z";
    const t1 = performance.now();
    const parsed = env.compile(parse("time.parse(s)")).run({ s: ts, xs: [], m: {}, x: null }) as number;
    assert.ok(Math.abs(parsed - 1577836800.1111112) < 1e-6);
    assert.ok(performance.now() - t1 < 2_000, "time.parse took too long");

    // Negative epoch with long fractional seconds exercises borrow path.
    const preEpoch = "1969-12-31T23:59:59." + "5" + "0".repeat(20_000) + "Z";
    assert.equal(env.compile(parse("time.parse(s)")).run({ s: preEpoch, xs: [], m: {}, x: null }), -0.5);
  });

  test("source-size limit enforced across all entry points", () => {
    const over = "1" + " ".repeat(1_048_576);
    assert.equal(errorCode(() => parse(over)), "source-too-large");
    assert.equal(errorCode(() => parseTemplate(over)), "source-too-large");
    assert.equal(errorCode(() => format(over)), "source-too-large");
    assert.equal(errorCode(() => formatTemplate(over)), "source-too-large");
    assert.deepEqual(env.complete(over, { line: 1, column: 2 }).items, []);
    assert.equal(env.hover(over, { line: 1, column: 2 }), null);
  });

  test("parser nesting, type depth, and checker type-size DAG bounds", () => {
    assert.equal(errorCode(() => parse("(".repeat(500))), "nesting-exceeded");
    const dag = Array.from({ length: 25 }, (_, i) =>
      i === 0 ? "const a0 = {x: 1, y: 1};" : `const a${i} = {x: a${i - 1}, y: a${i - 1}};`,
    ).join("\n") + "\na24";
    assert.equal(errorCode(() => env.compile(parse(dag))), "check-limit");
    assert.equal(errorCode(() => createEnv({ varRecord: `{ x: ${"int" + "[]".repeat(65)} }` })), "bad-type");
  });

  test("deadline stops tight step loops promptly", () => {
    const dl = createEnv({ limits: { steps: null, allocation: null, deadlineMs: 25 } });
    const t0 = performance.now();
    const code = errorCode(() => dl.compile(parse("const xs = range(10000); xs.map(x => xs.map(y => x + y))")).run({}));
    assert.equal(code, "deadline-exceeded");
    assert.ok(performance.now() - t0 < 2_000, "deadline took too long");
  });

  test("depth limit across recursion and walk", () => {
    const rec = createEnv({ limits: { depth: 20 } });
    assert.equal(
      errorCode(() => rec.compile(parse("const f = (n: int): int => n <= 0 ? 0 : f(n - 1); f(100)")).run({})),
      "depth-exceeded",
    );
    assert.equal(
      errorCode(() => rec.compile(parse("walk(0, (n, d) => d < 50 ? [n + 1] : null)")).run({})),
      "depth-exceeded",
    );
  });
});

describe("adversarial: opaque values, prototype isolation, and host functions", () => {
  test("prototype properties cannot leak or pollute maps", () => {
    const env = createEnv({ groups: ["json"], varRecord: "{ m: map<any> }" });
    assert.equal(env.compile(parse(`m["__proto__"] ?? "safe"`)).run({ m: {} }), "safe");
    assert.equal(env.compile(parse(`m["constructor"] ?? "safe"`)).run({ m: {} }), "safe");
    assert.equal(env.compile(parse(`m["toString"] ?? "safe"`)).run({ m: {} }), "safe");
    assert.equal(env.compile(parse(`m["hasOwnProperty"] ?? "safe"`)).run({ m: {} }), "safe");

    const lit = env.compile(parse(`{"__proto__": {polluted: 1}, "constructor": 2}`)).run({ m: {} });
    const decoded = decode(lit) as Record<string, unknown>;
    assert.equal(Object.getPrototypeOf(decoded), Object.prototype);
    assert.equal(Object.prototype.hasOwnProperty.call(decoded, "__proto__"), true);
    assert.equal(({} as Record<string, unknown>).polluted, undefined);

    const parsed = decode(env.compile(parse(`json.parse("{\\"__proto__\\":{\\"polluted\\":1}}")`)).run({ m: {} })) as Record<string, unknown>;
    assert.equal(Object.getPrototypeOf(parsed), Object.prototype);
    assert.equal(Object.prototype.hasOwnProperty.call(parsed, "__proto__"), true);
    assert.equal(({} as Record<string, unknown>).polluted, undefined);
  });

  test("call.charge and call.allocate sanitize fractional, negative, NaN, and non-finite counts", () => {
    const f: HostFunction = {
      type: "() => int !",
      call(h) {
        h.charge(-10);
        h.charge(NaN);
        h.allocate(-5);
        h.allocate(NaN);
        h.charge(1.5); // rounds up to 2
        h.allocate(1.2); // rounds up to 2
        const rem = h.remaining();
        assert.equal(Number.isInteger(rem.steps), true);
        assert.equal(Number.isInteger(rem.allocation), true);
        const child = createEnv({ limits: rem });
        return child.compile(parse("1 + 1")).run({});
      },
    };
    const env = createEnv({ limits: { steps: 100, allocation: 100 }, functions: { f } });
    const res = env.compile(parse("f()")).measure({});
    assert.equal(res.value, 2);
    assert.deepEqual(res.usage, { steps: 3, allocated: 2 });

    // Non-finite charge when steps limit is off must not poison steps or deadline checks.
    const inf: HostFunction = {
      type: "() => int !",
      call(h) {
        h.charge(Infinity);
        h.allocate(Infinity);
        return 1;
      },
    };
    const unlimited = createEnv({ limits: { steps: null, allocation: null }, functions: { inf } });
    const out = unlimited.compile(parse("inf()")).measure({});
    assert.equal(out.value, 1);
    assert.equal(Number.isFinite(out.usage.steps), true);
    assert.equal(Number.isFinite(out.usage.allocated), true);

    // Non-finite charge when steps limit is finite still triggers steps-exceeded.
    const limited = createEnv({ limits: { steps: 100 }, functions: { inf } });
    assert.equal(errorCode(() => limited.compile(parse("inf()")).run({})), "steps-exceeded");
  });

  test("host panic is uncatchable and nested cause chain renders to depth 8", () => {
    const crash: HostFunction = {
      type: "() => int !",
      call() {
        throw "not-an-error";
      },
    };
    const e1 = createEnv({ functions: { crash } });
    assert.equal(errorCode(() => e1.compile(parse("try { crash() } catch { 0 }")).run({})), "function-panic");

    // 12 nested host calls wrapping RisorError: JSON rendering caps cause depth at 8.
    let inner = createEnv({
      functions: { leaf: { type: "() => int !", call() { throw new HostError("boom"); } } },
    });
    for (let i = 0; i < 12; i++) {
      const nextEnv = inner;
      const callExpr = parse(i === 0 ? "leaf()" : `c${i - 1}()`);
      inner = createEnv({
        functions: {
          [`c${i}`]: {
            type: "() => int !",
            call(h) {
              return nextEnv.with({ limits: h.remaining() }).compile(callExpr).run({});
            },
          },
        },
      });
    }
    try {
      inner.compile(parse("c11()")).run({});
      assert.fail("expected error");
    } catch (e) {
      assert.ok(e instanceof RisorError);
      let d = JSON.parse(renderJSON(e.diagnostics)) as Record<string, unknown>;
      let depth = 0;
      while (d.cause !== undefined) {
        depth++;
        d = d.cause as Record<string, unknown>;
      }
      assert.equal(depth, 8);
    }
  });
});

describe("adversarial: nested runs with remaining() and host conformance", () => {
  test("nested runs cannot amplify budget across catch or loops", () => {
    const childEnv = createEnv();
    const sub: HostFunction = {
      type: "() => int !",
      call(h) {
        const child = childEnv.with({ limits: h.remaining() });
        const o = execute(child.compile(parse("range(20).map(x => x + 1)")), {}, { signal: h.signal });
        h.charge(o.usage.steps);
        h.allocate(o.usage.allocated);
        if (!o.ok && o.diagnostic.code === "steps-exceeded") h.charge(Number.MAX_SAFE_INTEGER);
        if (!o.ok && o.diagnostic.code === "allocation-exceeded") h.allocate(Number.MAX_SAFE_INTEGER);
        if (!o.ok) throw new HostError(o.diagnostic.message);
        return 1;
      },
    };
    const env = createEnv({ limits: { steps: 100, allocation: 100 }, functions: { sub } });
    assert.equal(errorCode(() => env.compile(parse("try { range(10).map(_ => sub()) } catch { [] }")).run({})), "steps-exceeded");
  });

  test("cyclic host objects, huge lists, bad numbers, and lone surrogates", () => {
    const cyc: Record<string, unknown> = {};
    cyc.self = cyc;
    const recEnv = createEnv({ namedTypes: [{ name: "Node", type: "{ self: Node }" }], varRecord: "{ x: any }" });
    assert.equal(errorCode(() => recEnv.compile(parse("x as Node")).run({ x: cyc })), "depth-exceeded");
    const nodeType = recEnv.check(parse("x as Node")).type;
    assert.equal(conform(cyc, nodeType)?.code, "depth-exceeded");
    assert.equal(conformAll(cyc, nodeType, 10)[0]?.code, "depth-exceeded");
    assert.equal(errorCode(() => jsonText(cyc)), "depth-exceeded");

    // Huge list stops at conform step limit and caps errors.
    const bigBad = Array(10_000).fill("bad");
    const ds = conformAll(bigBad, listType(typeInt), 5, { steps: 20 });
    assert.equal(ds.length, 5);

    // Bad host numbers and lone surrogates.
    const env = createEnv({ varRecord: "{ x: any, s: string }" });
    assert.equal(errorCode(() => env.compile(parse("x")).run({ x: NaN, s: "" })), "number-range");
    assert.equal(errorCode(() => env.compile(parse("x")).run({ x: Infinity, s: "" })), "number-range");
    assert.equal(errorCode(() => env.compile(parse("x")).run({ x: 9007199254740992n, s: "" })), "number-range");
    assert.equal(Object.is(env.compile(parse("x")).run({ x: -0, s: "" }), 0), true);
    assert.equal(env.compile(parse("s")).run({ x: 0, s: "a\uD800b" }), "a\uFFFDb");
  });
});

describe("adversarial: editor tools on hostile text", () => {
  const env = createEnv({ varRecord: "{ a: int, s: string }" });

  test("tokens() stays linear on repeated unclosed block comments and nested templates", () => {
    const cases = [
      "/*\n".repeat(10_000),
      "`${\n".repeat(10_000),
      "const x = 1; /*\n".repeat(10_000),
      '"""\n'.repeat(10_000),
    ];
    for (const text of cases) {
      const t0 = performance.now();
      const out = tokens(text);
      assert.ok(out.length > 0);
      assert.ok(performance.now() - t0 < 2_000, `tokens() took too long on ${JSON.stringify(text.slice(0, 20))}`);
    }

    // Unterminated template tail scanned via local index in templateText()
    // must count toward the recovery budget so the line-by-line fallback trips.
    const longTail = "`${\n".repeat(1_000) + "`" + "a".repeat(200_000);
    const tTail = performance.now();
    const tailOut = tokens(longTail);
    assert.ok(tailOut.length > 0);
    assert.ok(performance.now() - tTail < 500, `tokens() took too long on long template tail (${performance.now() - tTail}ms)`);
  });

  test("tokens() pins colours after the line-by-line recovery fallback trips", () => {
    // 200 unclosed `${\n` lines burn past max(4096, 4 * length), switching the
    // remainder to line-by-line lexing: single-line tokens keep exact colour,
    // while multi-line constructs lose multi-line colour (opener line is invalid).
    const prefix = "`${\n".repeat(200);
    const tail = "const ok = 1 + 2;\n/* multi\nline */\n`hello\nworld`";
    const text = prefix + tail;
    const tailTokens = tokens(text)
      .filter((t) => t.start >= prefix.length)
      .map((t) => [t.class, text.slice(t.start, t.end)]);

    assert.deepEqual(tailTokens, [
      ["keyword", "const"],
      ["name", "ok"],
      ["operator", "="],
      ["number", "1"],
      ["operator", "+"],
      ["number", "2"],
      ["punctuation", ";"],
      ["invalid", "/* multi"],
      ["name", "line"],
      ["operator", "*"],
      ["operator", "/"],
      ["invalid", "`hello"],
      ["invalid", "world`"],
    ]);
  });

  test("format, complete, and hover handle truncated and pathological inputs without hanging", () => {
    const hostile = [
      "(".repeat(5_000),
      "{".repeat(5_000),
      "[".repeat(5_000),
      "const a = ; ".repeat(5_000),
      "a + ".repeat(10_000),
      "if (1) { ".repeat(500),
      '"""\n' + "a".repeat(20_000),
      "const a = 1;\0\0\0a.",
    ];
    for (const text of hostile) {
      const t0 = performance.now();
      env.complete(text, { line: 1, column: text.length + 1 });
      env.hover(text, { line: 1, column: 2 });
      try {
        format(text);
      } catch (e) {
        assert.ok(e instanceof RisorError);
      }
      assert.ok(performance.now() - t0 < 2_000, `editor tools took too long on ${JSON.stringify(text.slice(0, 20))}`);
    }
  });
});

// The second adversarial review (#750, #751, #753): one operation that charges
// a constant must not do work in proportion to a string's weight or a host
// map's keys. Each bound below is many times what the fixed code needs.
describe("adversarial: one step of work for a long string or a large host map", () => {
  function timed<T>(fn: () => T): [T, number] {
    const t0 = performance.now();
    const v = fn();
    return [v, performance.now() - t0];
  }

  test("split and replaceAll find a long separator in linear time", () => {
    const env = createEnv({ varRecord: "{ s: string, sep: string }" });
    // Before: about 3.6 s for each (quadratic in the platform's search); after: a few ms.
    const vars = { s: "a".repeat(200_000), sep: "aaaaaaaaaab" + "a".repeat(100_000) };
    const [parts, ms1] = timed(() => env.compile(parse("len(s.split(sep))")).run(vars));
    assert.equal(parts, 1);
    assert.ok(ms1 < 1_000, `split took ${ms1} ms`);
    const [same, ms2] = timed(() => env.compile(parse("s.replaceAll(sep, \"-\") == s")).run(vars));
    assert.equal(same, true);
    assert.ok(ms2 < 1_000, `replaceAll took ${ms2} ms`);

    // The search of its own finds the same occurrences, left to right without overlap.
    const split = env.compile(parse("s.split(sep)"));
    const replace = env.compile(parse("s.replaceAll(sep, \"-\")"));
    const long = "ab".repeat(40);
    for (const s of [long.repeat(3), long + "x" + long, "a" + long + long.slice(1) + long, "ab".repeat(119), long + "€".repeat(70)]) {
      assert.deepEqual(split.run({ s, sep: long }), s.split(long));
      assert.equal(replace.run({ s, sep: long }), s.replaceAll(long, "-"));
    }
  });

  test("a long string read out of a container is checked once in a run", () => {
    const long = "€".repeat(4_000_000);
    const env = createEnv({ varRecord: "{ s: string, a: any, hl: string[], hm: {a: string} }" });
    const vars = { s: long, a: long, hl: [long], hm: { a: long } };
    // Each read once checked the whole string: about 0.5 s for each program before, a few ms after.
    const reads = [
      "const xs = [s]; range(500).map(_ => xs[0])",
      "range(500).map(_ => [s][0])",
      "range(500).map(_ => {a: s}.a)",
      "range(500).map(_ => [s].first())",
      "range(500).map(_ => [s].find(v => true))",
      "range(500).map(_ => [[s]].map(([a]) => a))",
      "range(500).map(_ => [{a: s}][*].a)",
      "range(500).map(_ => [s] == [\"x\"])",
      "range(500).map(_ => hl[0])",
      "range(500).map(_ => hm.a)",
      "range(500).map(_ => hl.slice(0)[0])",
      "range(500).map(_ => [...hl][0])",
      "range(500).map(_ => {...hm}.a)",
      "const ys = range(500).map(_ => s); ys.map(y => y)",
      "range(500).map(_ => a is string)",
    ];
    for (const src of reads) {
      const [out, ms] = timed(() => env.compile(parse(`len(${src.includes(";") ? `{ ${src} }` : src})`)).run(vars));
      assert.equal(out, 500);
      assert.ok(ms < 200, `${src} took ${ms} ms`);
    }
  });

  test("an ill-formed long host string still reads well formed, through every container", () => {
    const raw = "\uD800" + "€".repeat(300);
    const fixed = "�" + "€".repeat(300);
    const env = createEnv({ varRecord: "{ f: string, hl: string[], hm: {a: string}, hll: string[][] }" });
    const vars = { f: fixed, hl: [raw, raw], hm: { a: raw }, hll: [[raw]] };
    const reads = [
      "hl[0]",
      "hl[1]",
      "hl.first()",
      "hl.last()",
      "hl.map(x => x)[0]",
      "hl.slice(1)[0]",
      "hl.reverse()[0]",
      "[...hl][0]",
      "[f, ...hl][1]",
      "(hl[*])[0]",
      "(hll[*][0])[0]",
      "hll.flat()[0]",
      "hll.flatMap(x => x)[0]",
      "hm.a",
      "{...hm}.a",
      "hm.values()[0]",
      "hm.entries()[0].value",
      "([{key: \"k\", value: hl[0]}].toMap().k ?? \"\")",
      "{ const [a, ...rest] = hl; rest[0] }",
      "{ const {...rest} = hm; rest.a }",
    ];
    const prog = env.compile(parse(`[${reads.join(", ")}].map(x => x == f)`));
    // Twice: the second time with the reads the run kept.
    assert.deepEqual(prog.run(vars), reads.map(() => true));
    assert.equal(env.compile(parse(`[${reads.join(", ")}, ${reads.join(", ")}].every(x => x == f)`)).run(vars), true);
  });

  test("host data that changes between runs reads as it is in each run", () => {
    const env = createEnv({ varRecord: "{ hl: string[], ho: map<int> }" });
    const prog = env.compile(parse("[hl[0], len(ho), ho ? 1 : 0, ho == {a: 1}]"));
    const a = "x".repeat(300);
    const b = "€".repeat(300);
    const hl = [a];
    const ho: Record<string, number> = {};
    assert.deepEqual(prog.run({ hl, ho }), [a, 0, 0, false]);
    hl[0] = b;
    ho.a = 1;
    assert.deepEqual(prog.run({ hl, ho }), [b, 1, 1, true]);
    hl[0] = "\uDC00" + b;
    ho.b = 2;
    assert.deepEqual(prog.run({ hl, ho }), ["�" + b, 2, 1, false]);
  });

  test("len, truthiness and == of a large host map do not count its keys at each use", () => {
    const n = 20_000;
    const ho = Object.fromEntries(Array.from({ length: n }, (_, i) => ["a" + i, i]));
    const hm = new Map(Array.from({ length: n }, (_, i) => ["a" + i, i]));
    const env = createEnv({ varRecord: "{ ho: map<int>, hm: map<int> }" });
    // Before: 0.1 to 0.4 s for each program; after: a few ms.
    for (const src of [
      "range(1000).map(_ => len(ho))",
      "range(1000).map(_ => ho ? 1 : 2)",
      "range(1000).map(_ => ho == {a: 1})",
      "range(1000).map(_ => len(hm))",
      "range(1000).map(_ => hm == {a: 1})",
      "range(1000).map(_ => bool(ho))",
    ]) {
      const [out, ms] = timed(() => env.compile(parse(`len(${src})`)).run({ ho, hm }));
      assert.equal(out, 1000);
      assert.ok(ms < 100, `${src} took ${ms} ms`);
    }
    assert.deepEqual(env.compile(parse("[len(ho), len(hm), ho == hm]")).run({ ho, hm }), [n, n, true]);
  });
});

// Issue #752: no limit applies to a check, so its work must not grow faster
// than the source. Each program below took seconds, or gigabytes, to check
// before; the fixed checker needs a small part of each bound.
//
// Only the check is timed, not the parse. CI runs the test files side by side
// on four cores, where a check takes 8 to 10 times as long as on the machine
// the bounds were set on: the optimizing compiler gets little time there, and
// the collector shares the cores (#766). Run with `node --no-opt`, three copies
// at once, the checks take 2 to 4 times as long, and CI took 1.8 to 2.3 times
// as long again. Each bound is at least 2 times that estimate of CI, and below
// the time the check took before the fix, on the machine the bound was set on.
describe("adversarial: the cost of a check", () => {
  function timed<T>(fn: () => T): [T, number] {
    const t0 = performance.now();
    const v = fn();
    return [v, performance.now() - t0];
  }

  /** The type text of a checked program, or the code and message of its first diagnostic; and the time of the check. */
  function checkTimed(varRecord: string, src: string, expected?: string): [string, number] {
    // The check deadline is off: each test bounds the time itself, past the default of 1,000 ms (05 20.8).
    const env = createEnv({ varRecord, limits: { checkDeadlineMs: null } });
    const x = parse(src);
    return timed(() => {
      try {
        return String(env.check(x, expected).type);
      } catch (e) {
        if (e instanceof RisorError) return `${e.diagnostics[0].code}: ${e.diagnostics[0].message}`;
        throw e;
      }
    });
  }

  function check(varRecord: string, src: string): string {
    return checkTimed(varRecord, src)[0];
  }

  function within(varRecord: string, src: string, want: string, ms: number, what: string, expected?: string): void {
    const [got, took] = checkTimed(varRecord, src, expected);
    assert.equal(got, want, what);
    assert.ok(took < ms, `${what} took ${took} ms`);
  }

  const ands = (n: number, f: (i: number) => string, op: string) => Array.from({ length: n }, (_, i) => f(i)).join(op);
  const union = (n: number, more = (_: number) => "") => "type Un = " + ands(n, (i) => `{k: "a${i}", v: int${more(i)}}`, " | ") + "; const u = x as Un; ";
  // A chain has at most 256 links (01 13.3) and a union at most 256 variants (05 20.9). A program that was one long
  // chain before is k const lines of a chain each, z0 to z(k-1), then `last`; each z is the same type.
  const lines = (k: number, f: (j: number) => string, last = " z0") => ands(k, (j) => `const z${j} = ${f(j)};`, " ") + last;
  // The jth of several tagged unions of 256 variants, Un0, Un1 and so on, and a variable u0, u1 and so on of it.
  const unionJ = (j: number, v = (_: number) => "v: int") => `type Un${j} = ` + ands(256, (i) => `{k: "a${i}", ${v(i)}}`, " | ") + `; const u${j} = x as Un${j}; `;

  test("a type in a message is written only as far as the cut", () => {
    // A record of 2^12 copies of a string. Before: with a 64 KB string, each message
    // wrote the whole type first; 3 to 8 s and 2 GB, then a RangeError or no memory.
    // Text now counts in the size of a type (05 20.7), so that record has more than
    // 100,000 parts and the check stops at once; a short string keeps the messages.
    const dagOf = (n: number) => `const a0 = {l: "${"x".repeat(n)}", r: 1}; ` + ands(12, (i) => `const a${i + 1} = {l: a${i}, r: a${i}};`, " ") + " ";
    within("{}", dagOf(65_536) + "a12 + 1", "check-limit: the type here has more than 100000 parts", 2_000, "64 KB");
    const dag = dagOf(8);
    const cut = "{l: {l: {l: {l: {l: {l: {l: {l: {l: {l: {l: {l: {l: \"xxxxxxxx...";
    within("{}", dag + "a12 + 1", `kind: + cannot take a value of type ${cut}`, 2_000, "kind");
    within("{}", dag + "a12 == 1", `never-equal: a value of type ${cut} is never equal to a value of type int`, 2_000, "never-equal");
    within("{c: bool}", dag + "const b = c ? a12 : {q: 1}; b.q",
      `maybe-absent: field "q" may be absent from {l?: {l: {l: {l: {l: {l: {l: {l: {l: {l: {l: {l: {l: "xxxxxxx...: read it with ?., add ?? and a default, or test for it first`,
      2_000, "maybe-absent");
    // Each test that is always true quoted the whole operand before it was cut. Before: 8 s, for a chain of
    // 10,000; now 40 lines of 250.
    const [got, took] = checkTimed("{x: any}", lines(40, () => "x" + " is any".repeat(250)));
    assert.match(got, /^always-truthy: /);
    assert.ok(took < 2_000, `is any chain took ${took} ms`);
  });

  test("the facts of a long condition are gathered once", () => {
    // Each chain of 8,000 to 16,000 tests is now on lines of 250 (01 13.3), and each union of 300 variants has 256
    // (05 20.9).
    const cases: [string, string, string, string][] = [
      // Before: 9 s, over 30 s and 12 s.
      ["{m: any}", lines(32, (j) => ands(250, (i) => `m.a${j * 250 + i} != null`, " && ")), "bool", "!= null chain"],
      ["{m: any}", lines(64, (j) => "if (" + ands(250, (i) => `m.a${j * 250 + i} == null`, " || ") + `) { 1 } else { m.a${j * 250} }`), "any", "== null chain"],
      ["{m: any}", lines(32, (j) => ands(250, (i) => `m.a${j * 250 + i} is string`, " && ") + ` && [m.a${j * 250}, m.a${j * 250 + 249}] != null`), "bool", "is chain"],
      // A union of tagged records narrowed in each arm. Before: 4 to 27 s each.
      ["{x: any}", union(256) + "match u.k {" + ands(256, (i) => `"a${i}" => u.v`, ", ") + "}", "int", "match on a tag"],
      ["{x: any}", union(256, (i) => `, f${i}: int`) + "match u.k {" + ands(256, (i) => `"a${i}" => u.f${i}`, ", ") + "}", "int", "match on a tag, a field each"],
      ["{x: any}", union(150) + ands(150, (i) => `if (u.k == "a${i}") { u.v } else `, "") + "{ 0 }", "int", "else if on a tag"],
      ["{x: any}", union(256) + "if (" + ands(256, (i) => `u.k == "a${i}"`, " || ") + ") { u.v } else { 0 }", "int", "|| on a tag"],
      ["{v: any}", lines(4, (j) => "if (" + ands(250, (i) => `v is {tag: "t${j * 250 + i}"}`, " || ") + ") { 1 } else { 2 }"), "int", "|| of is"],
    ];
    for (const [vars, src, want, what] of cases) within(vars, src, want, 3_000, what);
  });

  test("a chain of string literals shares them from node to node", () => {
    const lits = (n: number, from = 0) => Array.from({ length: n }, (_, i) => `"a${from + i}"`);
    // 32 lines of 250 literals, each line's chain from the line before (01 13.3).
    const chain = (op: string) => lines(32, (j) => `${j === 0 ? "x" : `z${j - 1}`} ${op} ${lits(250, j * 250).join(` ${op} `)}`, " z31");
    // Before: 1.3 s and 1 GB for one chain of 8,000, each node a copy of the literals before it.
    within("{x: \"q\" | null}", chain("??"), [...lits(8_000), '"q"'].sort().join(" | "), 2_000, "?? chain");
    // Before: 14 s and 1.4 GB, each message after the first printing a copy.
    const [got, took] = checkTimed("{x: \"q\" | null}", chain("||"));
    assert.match(got, /^always-truthy: /);
    assert.ok(took < 2_000, `|| chain took ${took} ms`);
  });

  test("astral text and types in a message are cut by code points, at and around the cut", () => {
    // The text of a span and a printed type are cut after 64 code points (03 3.8.3 item 1); an emoji is one code
    // point and two UTF-16 units. Each expected message is what the checker gave before the text and the type were
    // written only up to the cut.
    const E = "\u{1F600}";
    const cut = (s: string) => (Array.from(s).length <= 64 ? s : Array.from(s).slice(0, 61).join("") + "...");
    for (const n of [63, 64, 65]) {
      for (const body of [E.repeat(n - 2), "a" + E.repeat(n - 3)]) {
        const lit = `"${body}"`;
        assert.equal(Array.from(lit).length, n);
        const shown = cut(lit);
        assert.equal(check("{}", `if (${lit}) { 1 } else { 2 }`), `always-truthy: ${shown} is always truthy: its type is ${shown}`);
        assert.equal(check("{}", `${lit} + 1`), `kind: + cannot take values of types ${shown} and int`);
        assert.equal(check("{s: string}", `match s { ${lit} => 1, ${lit} => 2, _ => 3 }`), `duplicate-case: ${shown} is listed twice in this match`);
        // A key that is not a word is printed as a JSON string, after `{`.
        assert.equal(check(`{x: {${lit}: int}}`, "x + 1"), `kind: + cannot take a value of type ${cut(`{${lit}: int}`)}`);
      }
    }
  });

  test("a map literal of many spreads does not copy its fields at each", () => {
    // Before: 10 s, for 16,000 spreads each with a key. A map literal has at most 32 spreads and computed keys
    // (05 7.5): 32 spreads, each with 500 keys.
    const src = "len({" + ands(32, (j) => "...m, " + ands(500, (i) => `a${j * 500 + i}: 1`, ", "), ", ") + "})";
    within("{m: {z: int}}", src, "int", 2_000, "spreads");
  });

  test("a chain of Joins of records shares their fields from node to node", () => {
    // Each Join of the chain adds a key after the keys before it, or before them; the record of
    // each node shares the fields of the one before. Before: 9 to 14 s; ?? and || out of memory.
    // The chains of 16,000 are on 64 lines of 250, each line's chain from the line before (01 13.3).
    const recs = (n: number, from = 0) => Array.from({ length: n }, (_, i) => `{a${from + i}: 1}`);
    const prev = (j: number, first: string) => (j === 0 ? first : `z${j - 1}`);
    within("{}", `len([${recs(16_000).join(", ")}])`, "int", 2_000, "list of records");
    within("{c: bool}", lines(64, (j) => recs(250, j * 250).map((r) => `c ? ${r} : `).join("") + prev(j, "{z: 1}"), " len(z63)"), "int", 2_000, "?: of records");
    within("{x: {q: int} | null}", lines(64, (j) => `${prev(j, "x")} ?? ${recs(250, j * 250).join(" ?? ")}`, " len(z63)"), "int", 2_000, "?? of records");
    within("{x: {q: int} | null}", lines(64, (j) => `${prev(j, "x")} || ${recs(250, j * 250).join(" || ")}`, " len(z63)"), "int", 2_000, "|| of records");
  });

  test("a fact about a long path is found in time for each step", () => {
    // Before: 5.5 s for the check, 11 s with the parse; each step read and compared a key as long as its path.
    // After: 0.3 s; 0.8 s with --no-opt, 3 at once; CI took 3.7 s with the parse, which is most of it there.
    // A check of a quarter of the source first, so that a check on CI is less often run cold. A chain has at most
    // 256 links (01 13.3): a path of 255 steps of a longer name, on as many lines as give the source its length.
    const path = "b" + ".xxxxxxxx".repeat(255);
    const src = (k: number) => lines(k, () => `${path} != null ? ${path} : null`);
    within("{b: any}", src(40), "any", 4_000, "a fact about a path, a quarter of the source");
    within("{b: any}", src(170), "any", 4_000, "a fact about a path");
  });

  test("a union grown by each || of is is not made again", () => {
    // Before: 5.2 s each for the check; each Unite made the union, its flat and its tag again.
    // After: 0.12 s; 0.15 s with --no-opt, 3 at once. CI took 3.8 s before the Join of the tags was shared.
    // The chain of 4,000 is on 16 lines of 250 (01 13.3), each line's tags its own.
    const tests = (j: number) => ands(250, (i) => `v is {tag: "t${j * 250 + i}"}`, " || ");
    within("{v: any}", lines(16, (j) => `if (${tests(j)}) { 1 } else { 2 }`), "int", 3_000, "|| of is");
    within("{v: any}", lines(16, (j) => `if (${tests(j)}) { len(v.tag) } else { 0 }`), "int", 3_000, "|| of is, then a read");
  });

  test("narrowed unions of 256 tagged records share the parts of the union they came from", () => {
    // Before: 1.8 to 4.4 s each for the check of one union of 2,000 variants; each arm made a union of the
    // variants left, its flat and its tag again. After: 0.1 s; 0.26 s with --no-opt, 3 at once. CI took 3.1 s for
    // `||` before the || on a tag was kept as one union of the tags tested. A union has at most 256 variants
    // (05 20.9) and a chain at most 256 links (01 13.3): 8 unions of 256, each read on a line of its own.
    const each = (f: (j: number) => string, last = " r0") => ands(8, (j) => f(j), " ") + last;
    const cases: [string, string, string][] = [
      [each((j) => unionJ(j) + `const r${j} = match u${j}.k {` + ands(256, (i) => `"a${i}" => u${j}.v`, ", ") + "};"), "int", "match on a tag"],
      [each((j) => unionJ(j, (i) => `v${i}: int`) + `const r${j} = match u${j}.k {` + ands(256, (i) => `"a${i}" => u${j}.v${i}`, ", ") + "};"), "int", "match on a tag, a field each"],
      [each((j) => unionJ(j) + `const r${j} = ` + ands(255, (i) => `if (u${j}.k == "a${i}") { u${j}.v } else `, "") + `{ u${j}.v };`), "int", "else if on a tag"],
      [each((j) => unionJ(j) + `const r${j} = if (` + ands(255, (i) => `u${j}.k == "a${i}"`, " || ") + `) { u${j}.v } else { u${j}.v };`), "int", "|| on a tag"],
      [each((j) => unionJ(j) + `const r${j} = ` + ands(255, (i) => `u${j}.k != "a${i}"`, " && ") + ` && u${j}.v == 1;`), "bool", "!= and && on a tag"],
    ];
    for (const [src, want, what] of cases) within("{x: any}", src, want, 1_500, what);
  });

  test("unions of 256 variants of four shapes: each arm and test keeps the parts of the union", () => {
    // Issue #767: a union whose key v has four types took out the variants of each arm, else if, || and is by the
    // Join of all those left, and tested each `is` against every variant. Before: 1.6 s, 0.9 s, 0.6 s and 0.4 s.
    // After: 130, 70, 90 and 100 ms.
    const shapes = ["int", "string", "{w: int}", "int[]"];
    const each = (f: (j: number) => string) => ands(16, (j) => unionJ(j, (i) => `v: ${shapes[i % 4]}`) + f(j), " ") + " r0";
    const four = "int | string | int[] | {w: int}";
    within("{x: any}", each((j) => `const r${j} = match u${j}.k {` + ands(256, (i) => `"a${i}" => u${j}.v`, ", ") + "};"), four, 2_000, "match on a tag");
    within("{x: any}", each((j) => `const r${j} = ` + ands(255, (i) => `if (u${j}.k == "a${i}") { u${j}.v } else `, "") + `{ u${j}.v };`), four, 2_000, "else if on a tag");
    // One union, read on 48 lines: the union of the tags tested is made once.
    const or = unionJ(0, (i) => `v: ${shapes[i % 4]}`) + lines(48, () => "if (" + ands(256, (i) => `u0.k == "a${i}"`, " || ") + ") { 1 } else { 0 }");
    within("{x: any}", or, "int", 2_000, "|| on a tag");
    const [got, took] = checkTimed("{x: any}", each((j) => `const r${j} = ` + ands(256, (i) => `u${j} is {k: "a${i}"} ? ${i} : `, "") + "-1;"));
    assert.match(got, /^always-falsy: u0 is \{k: "a0"\} is always false for a value of type /);
    assert.ok(took < 2_000, `is chain took ${took} ms`);
  });

  test("a chain of is tests on a union of 4,001 literals shares the literals left", () => {
    // Issue #767: each test left a new set of the literals not yet tested, so memory grew as the tests times the
    // literals. Before: 1.3 s and 670 MB of heap for 32 lines; 160 lines ran out of memory. After: 80 ms and 40 MB.
    const s = ands(4001, (i) => `"s${i}"`, " | ");
    const src = lines(32, (j) => ands(255, (i) => `s is "s${(j * 255 + i) % 4001}" ? ${i} : `, "") + "-1");
    const h0 = process.memoryUsage().heapUsed;
    within(`{s: ${s}}`, src, "int", 2_000, "is chain on literals");
    const grew = (process.memoryUsage().heapUsed - h0) / 2 ** 20;
    assert.ok(grew < 300, `is chain on literals: the heap grew ${grew.toFixed(0)} MB`);
  });

  test("a union of more than 256 variants is refused before its work", () => {
    // 05 20.9. Before the limit: a match on a union of 20,000 variants ran out of memory.
    const src = "type Un = " + ands(20_000, (i) => `{k: "a${i}", v: int}`, " | ") + "; const u = x as Un; match u.k {" + ands(20_000, (i) => `"a${i}" => u.v`, ", ") + "}";
    within("{x: any}", src, "check-limit: the union here has more than 256 variants", 2_000, "a union of 20,000 variants");
  });

  test("a map literal of many keys is fitted to an expected map in time for each key", () => {
    // Before: 5.6 s; each key looked through every entry of the literal for the ones that give it.
    // After: 25 ms; 40 ms with --no-opt, 3 at once.
    const n = 20_000;
    const src = `const m: map<int> = {${Array.from({ length: n }, (_, i) => `a${i}: ${i === n - 1 ? '"x"' : "1"}`).join(", ")}}; m`;
    within("{}", src, 'result-mismatch: expected int, found "x"', 1_500, "a map literal of 20,000 keys");
  });

  test("a test of a wide record by is is settled at the first key that settles it, once for each pair", () => {
    // A record of 20,000 fields, tested against a record type 4,000 times. Before: 3 s, and 4.9 s where the key that
    // settles it comes late in key order; each test made a set of the required keys of both. After: 35 ms; 63 ms
    // with --no-opt, 3 at once.
    const a = "{a: {" + Array.from({ length: 20_000 }, (_, i) => `k${i}: int`).join(", ") + "}}";
    const tests = "[" + Array(4_000).fill("a is Tt").join(", ") + "]";
    const falsy = /^always-falsy: a is Tt is always false for a value of type \{k0: int, k1: int, k10: int, /;
    for (const tt of ["{k0: string, ...}", "{k9999: string, ...}"]) {
      const [got, took] = checkTimed(a, `type Tt = ${tt}; ${tests}`);
      assert.match(got, falsy, tt);
      assert.ok(took < 1_500, `a is ${tt} took ${took} ms`);
    }
  });

  test("a map literal of spreads and keys is fitted, and merged, in time for each entry", () => {
    // Before: 4.5 s, 9.2 s and 4.5 s, for 16,000 spreads each with a key; each key looked at every spread, and each
    // Merge with any copied every field. After: 160 ms, 60 ms and 30 ms; 210, 110 and 45 ms with --no-opt, 3 at
    // once. A map literal has at most 32 spreads and computed keys (05 7.5): 32 spreads, each with 500 keys.
    const lit = (spread: string, value: string) => "{" + ands(32, (j) => `...${spread}, ` + ands(500, (i) => `a${j * 500 + i}: ${value}`, ", "), ", ") + "}";
    within("{m: {q: string}}", lit("m", '"x"'), 'result-mismatch: expected int, found "x"', 1_500, "spreads of a record, fitted to map<int>", "map<int>");
    within("{y: any}", lit("y", '"x"'), 'result-mismatch: expected int, found "x"', 1_500, "spreads of any, fitted to map<int>", "map<int>");
    within("{y: any}", `len(${lit("y", "1")})`, "int", 1_500, "spreads of any");
  });

  test("a read by a computed key of a record of many literal fields Joins them in time for each", () => {
    // 05 20.7: the fields in key order, then the rest, with a size test after each Join. A literal set grows
    // by one string at each Join here, and is shared, not copied. 30 ms; 55 ms with --no-opt, 3 at once.
    const n = 20_000;
    const src = `const r = {${Array.from({ length: n }, (_, i) => `a${i}: "v${i}"`).join(", ")}}; r[s]`;
    const [got, took] = checkTimed("{s: string}", src);
    assert.match(got, /^maybe-absent: the key may be absent from \{a0: "v0", a1: "v1", /);
    assert.ok(took < 1_500, `a read of 20,000 literal fields took ${took} ms`);
    const [got2] = checkTimed("{s: string}", src.replace(/r\[s\]$/, "r?.[s]"));
    const want = [...Array.from({ length: n }, (_, i) => `"v${i}"`).sort(), "null"].join(" | ");
    assert.ok(got2 === want, got2.slice(0, 200));
    // An open record: every field is joined, then the rest, any.
    const [got3, took3] = checkTimed("{s: string, m: map<any>}", src.replace("const r = {", "const r = {...m, "));
    assert.equal(got3, "any");
    assert.ok(took3 < 1_500, `a read of 20,000 literal fields and a rest took ${took3} ms`);
  });
});

describe("adversarial: R439 host map keys normalized on every key path", () => {
  test("keys, values, entries, spreads, rest, mapValues, json.stringify, JSONText, ==, conform, decode", () => {
    const env = createEnv({ varRecord: "{ m: map<int>, m2: map<int> }", groups: ["json"] });
    const m = { "\uD800": 1 };
    const ma = { "\uD800a": 1 };
    const ordered = { "\uD800": 1, "\uFFFE": 2 };

    // keys() returned directly and indexed: well-formed U+FFFD, len 1, ordered by well-formed code points.
    assert.deepEqual(env.compile(parse("m.keys()")).run({ m, m2: ordered }), ["\uFFFD"]);
    assert.deepEqual(
      env.compile(parse('const k = m.keys()[0]; [k == "\\u{FFFD}", len(k)]')).run({ m, m2: ordered }),
      [true, 1],
    );
    assert.deepEqual(
      env.compile(parse('const k = m.keys()[0]; [k == "\\u{FFFD}a", k[0] == "\\u{FFFD}", len(k)]')).run({ m: ma, m2: ordered }),
      [true, true, 2],
    );
    // Ordering: well-formed "\uFFFD" sorts before "\uFFFE" (raw "\uD800" sorted after "\uFFFE").
    assert.deepEqual(env.compile(parse("m2.keys()")).run({ m, m2: ordered }), ["\uFFFD", "\uFFFE"]);
    assert.deepEqual(env.compile(parse("m2.values()")).run({ m, m2: ordered }), [1, 2]);
    // entries() returns normalized key and preserves value.
    assert.deepEqual(
      env.compile(parse('const e = m.entries()[0]; [e.key == "\\u{FFFD}", len(e.key), e.value]')).run({ m, m2: ordered }),
      [true, 1, 1],
    );
    assert.equal((env.compile(parse("m.entries()")).run({ m, m2: ordered }) as Map<string, unknown>[])[0].get("key"), "\uFFFD");
    // mapValues passes well-formed key to callback (not raw "\uD800" with len 0 or 2-unit "\uD800a").
    assert.deepEqual(
      env.compile(parse('m.mapValues((_, k) => [k == "\\u{FFFD}", len(k)])?.["\\u{FFFD}"]')).run({ m, m2: ordered }),
      [true, 1],
    );
    assert.deepEqual(
      env.compile(parse('m.mapValues((_, k) => [k[0] == "\\u{FFFD}", len(k)])?.["\\u{FFFD}a"]')).run({ m: ma, m2: ordered }),
      [true, 2],
    );
    // mapValues on a host map with an ill-formed key of length >= 256 must NOT poison Run.wellFormedIn (#758).
    const longBadKey = "\uD800" + "a".repeat(300);
    const longGoodKey = "\uFFFD" + "a".repeat(300);
    const mLong = { [longBadKey]: 1 };
    const mapped = env.compile(parse("const r = m.mapValues((_, k) => k); const v = r.values()[0]; [v == r.keys()[0], len(v), v[0]]")).run({ m: mLong, m2: ordered });
    assert.deepEqual(mapped, [true, 301, "\uFFFD"]);
    const mapValuesOut = env.compile(parse("m.mapValues((_, k) => k)")).run({ m: mLong, m2: ordered }) as Map<string, unknown>;
    assert.equal(mapValuesOut.get(longGoodKey), longGoodKey);

    // Spreads and rest patterns normalize keys.
    assert.deepEqual(env.compile(parse('({...m})?.["\\u{FFFD}"]')).run({ m, m2: ordered }), 1);
    assert.deepEqual(env.compile(parse('const {...rest} = m; rest?.["\\u{FFFD}"]')).run({ m, m2: ordered }), 1);

    // json.stringify and JSONText agree and emit well-formed U+FFFD in well-formed code-point order.
    assert.equal(env.compile(parse("json.stringify(m)")).run({ m, m2: ordered }), '{"\uFFFD":1}');
    assert.equal(jsonText(m), '{"\uFFFD":1}');
    assert.equal(env.compile(parse("json.stringify(m2)")).run({ m, m2: ordered }), '{"\uFFFD":1,"\uFFFE":2}');
    assert.equal(jsonText(ordered), '{"\uFFFD":1,"\uFFFE":2}');

    // Equality is symmetric between host map with lone surrogate key and map with U+FFFD key.
    assert.equal(env.compile(parse('m == {"\\u{FFFD}": 1}')).run({ m, m2: ordered }), true);
    assert.equal(env.compile(parse('{"\\u{FFFD}": 1} == m')).run({ m, m2: ordered }), true);
    assert.equal(env.compile(parse("m == m2")).run({ m: { "\uD800": 1 }, m2: { "\uD801": 1 } }), true);

    // Conformance normalizes extra/rest keys and orders by well-formed key.
    const exactEmpty = env.parseType("{}");
    const c1 = conform(ordered, exactEmpty);
    assert.ok(c1 !== null);
    assert.deepEqual(c1.path, ["\uFFFD"]);
    const cAll = conformAll(ordered, exactEmpty, 10);
    assert.deepEqual(cAll.map((d) => d.path), [["\uFFFD"], ["\uFFFE"]]);
    const cRest = conform({ "\uD800": "bad" }, env.parseType("map<int>"));
    assert.ok(cRest !== null);
    assert.deepEqual(cRest.path, ["\uFFFD"]);

    // decode normalizes host map keys.
    assert.deepEqual(decode(m), { "\uFFFD": 1 });
    assert.deepEqual(decode(new Map([["\uD800", 1]])), { "\uFFFD": 1 });
  });
});

describe("adversarial: prototype-safe name tables (#14.2)", () => {
  test("host functions and opaque methods named __proto__ survive createEnv, with, describe, and fromDescription", () => {
    const fnMap: Record<string, HostFunction> = Object.create(null);
    fnMap["__proto__"] = { type: "() => int", call: () => 42 };
    const methodMap: Record<string, HostFunction> = Object.create(null);
    methodMap["__proto__"] = { type: "() => int", call: () => 99 };
    class Box {}
    const env = createEnv({
      vars: { b: "Box" },
      functions: fnMap,
      opaque: { Box: { test: (v) => v instanceof Box, methods: methodMap } },
    });
    assert.equal(env.compile(parse("__proto__()")).run({ b: new Box() }), 42);
    assert.equal(env.compile(parse("b.__proto__()")).run({ b: new Box() }), 99);

    const child = env.with({ vars: { x: "int" } });
    assert.equal(child.compile(parse("__proto__() + b.__proto__() + x")).run({ b: new Box(), x: 1 }), 142);

    const desc = child.describe();
    assert.equal(Object.hasOwn(desc.functions, "__proto__"), true);
    assert.equal(desc.functions["__proto__"], "() => int");
    assert.equal(Object.hasOwn(desc.opaque.Box, "__proto__"), true);
    assert.equal(desc.opaque.Box["__proto__"], "() => int");

    const restored = Env.fromDescription(desc);
    assert.equal(restored.check(parse("__proto__() + b.__proto__()")).type.toString(), "int");
    const desc2 = restored.describe();
    assert.equal(Object.hasOwn(desc2.functions, "__proto__"), true);
    assert.equal(Object.hasOwn(desc2.opaque.Box, "__proto__"), true);
  });

  test("env.with({ opaque: { constructor: { methods: {} } } }) reports bad-name cleanly", () => {
    const env = createEnv({});
    assert.equal(errorCode(() => env.with({ opaque: { constructor: { methods: {} } } })), "bad-name");
    assert.equal(errorCode(() => createEnv({ opaque: { constructor: { test: () => false, methods: {} } } })), "bad-name");
  });
});

describe("adversarial: completion prefix filter and 256-code-point detail cut (#6.3 / R440)", () => {
  test("14-level shared record DAG across 200 bindings completes fast and cuts matching detail to 256 code points", () => {
    const env = createEnv({ limits: { checkDeadlineMs: null } });
    const lines: string[] = ['const d0 = {a: "\\u{0000}", b: "\\u{0000}"};'];
    for (let i = 1; i <= 14; i++) lines.push(`const d${i} = {l: d${i - 1}, r: d${i - 1}};`);
    for (let i = 0; i < 200; i++) lines.push(`const b${i} = d14;`);
    const prefixSrc = lines.join("\n") + "\n";

    // Non-matching prefix `z`: filters before formatting any detail, completes quickly without OOM.
    const t0 = performance.now();
    const miss = env.complete(prefixSrc + "z", { line: lines.length + 1, column: 2 });
    const msMiss = performance.now() - t0;
    assert.deepEqual(miss.items, []);
    assert.ok(msMiss < 2_000, `non-matching completion took ${msMiss.toFixed(0)} ms`);

    // Matching prefix `b0`: stops type printer at 256 code points (first 253 + "...").
    const t1 = performance.now();
    const hit = env.complete(prefixSrc + "b0", { line: lines.length + 1, column: 3 });
    const msHit = performance.now() - t1;
    const b0 = hit.items.find((it) => it.label === "b0");
    assert.ok(b0 !== undefined && b0.detail !== null);
    assert.equal(Array.from(b0.detail).length, 256);
    assert.ok(b0.detail.endsWith("..."));
    assert.ok(msHit < 2_000, `matching completion took ${msHit.toFixed(0)} ms`);
  });
});
