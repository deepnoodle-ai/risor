// Unit tests of the binding of package F9 (f09 7.3): what the suite's runner
// cases do not reach, the base environment, the host's variables and the
// writing of a file in place.

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createEnv } from "../src/host/api.ts";
import { caseFile, caseFileText, defineCases, loadCaseFile } from "../src/testing.ts";

describe("defineCases (f09 7.3 items 1 and 2)", () => {
  test("one test for each case; a failure throws the lines of 6.1; skip goes to test.skip", () => {
    const f = caseFile({ cases: [
      { name: "ok", source: "1 + 1", expect: { value: 2 } },
      { name: "bad", source: "1", expect: { value: 2 } },
      { name: "later", source: "1", skip: "not yet", expect: { value: 1 } },
    ] }, { update: false });
    const ran: string[] = [];
    const errors: string[] = [];
    const skipped: string[] = [];
    const t = Object.assign((name: string, fn: () => void) => {
      ran.push(name);
      try {
        fn();
      } catch (e) {
        errors.push((e as Error).message);
      }
    }, { skip: (name: string) => void skipped.push(name) });
    defineCases(t, f);
    assert.deepEqual(ran, ["ok", "bad"]);
    assert.deepEqual(skipped, ["later"]);
    assert.deepEqual(errors, ["  FAIL bad\n    value: expected 2, found 1\n"]);
  });
  test("an invalid file throws", () => {
    assert.throws(() => caseFileText('[{"name": "a", "source": "1", "expect": {"vlaue": 1}}]', false, { update: false }), /invalid case file/);
    assert.throws(() => caseFileText("{cases: [}", true), /invalid case file/);
  });
});

describe("the base environment and the host's variables (03 3.10.9 item 3)", () => {
  const base = createEnv({ varRecord: "{n: int}", functions: { twice: { type: "(x: int) => int", call: (_h, x) => (x as number) * 2 } } });
  test("the host's function and variable are used where the file gives none", () => {
    const f = caseFile([{ name: "a", env: "{n: int}", source: "twice(n)", expect: { value: 8 } }], { update: false, base, vars: (k) => (k === "n" ? 4 : undefined) });
    assert.equal(f.cases[0].run().status, "pass");
  });
  test("a stub with no type keeps the base's signature", () => {
    const f = caseFile([{ name: "a", source: "twice(1)", functions: { twice: { calls: [{ args: [1], result: 5 }] } }, expect: { value: 5, type: "int" } }], { update: false, base });
    assert.equal(f.cases[0].run().status, "pass");
  });
});

describe("update mode (f09 4, 7.3 item 4)", () => {
  test("updatedText gives the new text, and null when nothing is written", () => {
    const f = caseFileText('[{"name": "a", "source": "1 + 2"}]', false, { update: true });
    assert.equal(f.cases[0].run().status, "updated");
    assert.equal(f.updatedText(), '[{"name": "a", "source": "1 + 2", "expect": {"allocated":0,"steps":1,"type":"int","value":3}}]');
    const g = caseFileText('[{"name": "a", "source": "1", "expect": {"value": 1}}]', false, { update: true });
    g.cases[0].run();
    assert.equal(g.updatedText(), null);
  });
  test("loadCaseFile writes the file in place once every case has run; a program file is never written", () => {
    const dir = mkdtempSync(join(tmpdir(), "risor-testing-"));
    const path = join(dir, "a.test.json");
    writeFileSync(path, '{"cases": [{"name": "a", "source": "2 * 3", "expect": {"value": 0}}, {"name": "b", "source": "1", "skip": "x"}]}');
    const f = loadCaseFile(path, { update: true });
    f.cases[0].run();
    assert.equal(readFileSync(path, "utf8"), '{"cases": [{"name": "a", "source": "2 * 3", "expect": {"value":6}}, {"name": "b", "source": "1", "skip": "x"}]}');
    const p = join(dir, "b.test.risor");
    writeFileSync(p, '{cases: [{name: "a", source: "1", expect: {value: 2}}]}');
    const g = loadCaseFile(p, { update: true });
    assert.equal(g.cases[0].run().status, "fail");
    assert.equal(g.updatedText(), null);
  });
  test("a filter selects cases by a part of the name", () => {
    const f = caseFileText('[{"name": "gold one", "source": "1", "expect": {"value": 1}}, {"name": "two", "source": "1", "expect": {"value": 1}}]', false, { filter: "gold" });
    assert.deepEqual(f.cases.map((c) => c.name), ["gold one"]);
  });
});

describe("jsonLimit and jsonFails (f06 11.2 items 6 to 8)", () => {
  const shared = (n: number) => {
    let src = "const a0 = [1, 2];";
    for (let i = 1; i <= n; i++) src += ` const a${i} = [a${i - 1}, a${i - 1}];`;
    return `${src} a${n}`;
  };
  test("a text, or another code, where a case states jsonFails, is the difference json", () => {
    const f = caseFile([
      { name: "fails", source: shared(30), expect: { jsonFails: "allocation-exceeded" } },
      { name: "text", source: "[1]", jsonLimit: 0, expect: { jsonFails: "allocation-exceeded" } },
      { name: "code", source: '"a".repeat(200)', groups: ["json"], jsonLimit: 0, expect: { jsonFails: "wrong-kind" } },
      { name: "json past the limit", source: '"a".repeat(126)', jsonLimit: 1, expect: { json: `"${"a".repeat(126)}"` } },
    ], { update: false });
    const [fails, text, code, past] = f.cases.map((c) => c.run());
    assert.equal(fails.status, "pass");
    assert.equal(text.status, "fail");
    assert.deepEqual(text.differences, [{ name: "json", expected: '"allocation-exceeded"', found: '"[1]"' }]);
    assert.deepEqual(code.differences, [{ name: "json", expected: '"wrong-kind"', found: '"allocation-exceeded"' }]);
    // f09 6.2 item 5: F is the code the function failed with where the case states json.
    assert.deepEqual(past.differences, [{ name: "json", expected: `"\\"${"a".repeat(126)}\\""`, found: '"allocation-exceeded"' }]);
  });
  test("a program case file is bounded by the JSONText default text limit (f09 5.2 item 4, R437)", () => {
    // a0 = ["x"] has JSON length 5; a_k has JSON length 2^k * 8 - 3.
    // a23 is 67,108,861 UTF-16 code units (> 64,000,063 = 1,000,000 units).
    let src = 'const a0 = ["x"];';
    for (let i = 1; i <= 23; i++) src += ` const a${i} = [a${i - 1}, a${i - 1}];`;
    const t0 = performance.now();
    assert.throws(() => caseFileText(`${src} {cases: [{name: "a", source: "1", expect: {value: a23}}]}`, true), /JSON text limit of 1000000 units/);
    assert.ok(performance.now() - t0 < 2_000);
    // 980 rows of 1,000 63-char strings: under 1,000,000 decode copy units (~981,961) but > 64,000,063 UTF-16 code units (~64.68M).
    const overText = 'const s = "a".repeat(63); const row = range(1000).map(_ => s); const big = range(980).map(_ => row); {cases: [{name: "a", source: "1", expect: {value: big}}]}';
    assert.throws(() => caseFileText(overText, true), /JSON text limit of 1000000 units/);
    assert.equal(caseFileText(`${src} {cases: [{name: "a", source: "1", expect: {value: a2}}]}`, true).cases.length, 1);
  });
  test("update mode handles a 200,000-element list in nesting without stack overflow", () => {
    const f = caseFileText(JSON.stringify([{ name: "big", source: "range(200000)" }]), false, { update: true });
    const v = f.cases[0].run();
    assert.equal(v.status, "updated");
    const updated = f.updatedText();
    assert.ok(updated !== null && updated.includes('"value":[0,1,2,'));
  });
  test("loadCaseFile and caseFileText forward options.base and options.read for .test.risor files", () => {
    const base = createEnv({ functions: { twice: { type: "(x: int) => int", call: (_h, x) => (x as number) * 2 } } });
    const withStub = '{cases: [{name: "stub", source: "twice(1)", functions: {twice: {calls: [{args: [1], result: 5}]}}, expect: {value: 5, type: "int"}}]}';
    const withFile = '{cases: [{name: "ref", file: "virtual.risor", expect: {value: 42}}]}';
    const read = (ref: string) => (ref === "virtual.risor" ? "40 + 2" : "");
    assert.equal(caseFileText(withStub, true, { base }).cases[0].run().status, "pass");
    assert.equal(caseFileText(withFile, true, { read }).cases[0].run().status, "pass");
    const dir = mkdtempSync(join(tmpdir(), "risor-testing-prog-"));
    const pStub = join(dir, "stub.test.risor");
    const pFile = join(dir, "file.test.risor");
    writeFileSync(pStub, withStub);
    writeFileSync(pFile, withFile);
    assert.equal(loadCaseFile(pStub, { base }).cases[0].run().status, "pass");
    assert.equal(loadCaseFile(pFile, { read }).cases[0].run().status, "pass");
  });
  test("update mode writes the one of json and jsonFails the outcome has (f09 4.4)", () => {
    const f = caseFileText(JSON.stringify([
      { name: "a", source: shared(30), expect: { jsonFails: "wrong-kind" } },
      { name: "b", source: "[1]", expect: { jsonFails: "allocation-exceeded" } },
      { name: "c", source: shared(30), expect: { json: "1" } },
    ]), false, { update: true });
    assert.deepEqual(f.cases.map((c) => c.run().status), ["updated", "updated", "updated"]);
    const text = f.updatedText() ?? "";
    assert.match(text, / a30","expect":\{"jsonFails":"allocation-exceeded"\}\},\{"name":"b"/);
    assert.match(text, /"\[1\]","expect":\{"json":"\[1\]"\}\}/);
    assert.match(text, / a30","expect":\{"jsonFails":"allocation-exceeded"\}\}\]$/);
  });
  test("an expect with value is not given jsonFails: the file would be invalid (f06 11.2 item 7)", () => {
    const f = caseFileText(JSON.stringify({
      env: "{t: Token}",
      opaque: ["Token"],
      cases: [{ name: "o", source: "t", vars: { t: { $opaque: { type: "Token", id: 1 } } }, expect: { value: 1, json: "1" } }],
    }), false, { update: true });
    const v = f.cases[0].run();
    assert.equal(v.status, "fail");
    assert.deepEqual(v.differences.map((d) => [d.name, d.found]), [["value", '{"$opaque":{"id":1,"type":"Token"}}'], ["json", '"wrong-kind"']]);
    assert.equal(f.updatedText(), null);
  });
});

describe("values too large to write (f09 6.2 item 4)", () => {
  const defs = (n: number) => {
    let src = "const a0 = [1, 2];";
    for (let i = 1; i <= n; i++) src += ` const a${i} = [a${i - 1}, a${i - 1}];`;
    return src;
  };
  const time = <T>(f: () => T): T => {
    const t0 = performance.now();
    const r = f();
    assert.ok(performance.now() - t0 < 2_000, "the runner stops at the limit");
    return r;
  };
  test("a report writes the words for the value, and an outcome with large", () => {
    const f = caseFileText(JSON.stringify([
      { name: "value", source: `${defs(30)} a30`, expect: { value: 1 } },
      { name: "limit", source: `"${"a".repeat(130)}"`, jsonLimit: 0, expect: { value: "b" } },
      { name: "fits", source: `"${"a".repeat(130)}"`, jsonLimit: 2, expect: { value: "b" } },
      { name: "outcome", source: `${defs(30)} a30`, vars: {}, expect: { phase: "check", diagnostics: [{ code: "wrong-kind" }] } },
    ]), false, { update: false });
    const [value, limit, fits, outcome] = time(() => f.cases.map((c) => c.run()));
    assert.deepEqual(value.differences, [{ name: "value", expected: "1", found: "a value too large to write" }]);
    assert.deepEqual(limit.differences, [{ name: "value", expected: '"b"', found: "a value too large to write" }]);
    assert.deepEqual(fits.differences, [{ name: "value", expected: '"b"', found: `"${"a".repeat(130)}"` }]);
    assert.equal(outcome.differences[0].found, `{"allocated":93,"large":true,"steps":0,"type":"int${"[]".repeat(31)}"}`);
  });
  test("the arguments of a call no row matches, and the data of failed, stop at the limit", () => {
    const f = caseFileText(JSON.stringify([
      { name: "args", source: `${defs(30)} f(a30)`, functions: { f: { type: "(x: any) => int", calls: [{ args: [1], result: 1 }] } }, expect: { value: 1 } },
      { name: "data", source: `${defs(30)} fail("no", a30)`, expect: { phase: "run", diagnostics: [{ code: "failed", message: "yes", data: 1 }] } },
      { name: "data passes", source: `${defs(30)} fail("no", a30)`, expect: { phase: "run", diagnostics: [{ code: "failed", message: "no" }] } },
    ]), false, { update: false });
    const [args, data, passes] = time(() => f.cases.map((c) => c.run()));
    assert.deepEqual(args.differences.at(-1), { name: "functions", expected: "f", found: "a value too large to write" });
    assert.deepEqual(data.differences, [{ name: "diagnostics", expected: '[{"code":"failed","data":1,"message":"yes"}]', found: '[{"code":"failed","large":true,"message":"no"}]' }]);
    assert.equal(passes.status, "pass");
  });
  test("update mode writes no value or data too large to write, and writes the other fields", () => {
    const f = caseFileText(JSON.stringify([
      { name: "whole", source: `${defs(30)} a30` },
      { name: "value", source: `${defs(30)} a30`, expect: { value: 1 } },
      { name: "data", source: `${defs(30)} fail("no", a30)`, expect: { phase: "run", diagnostics: [{ code: "failed", data: 1 }] } },
      { name: "data whole", source: `${defs(30)} fail("no", a30)` },
      { name: "type", source: `${defs(30)} a30`, expect: { type: "int" } },
    ]), false, { update: true });
    const vs = time(() => f.cases.map((c) => c.run()));
    assert.deepEqual(vs.map((v) => v.status), ["fail", "fail", "fail", "fail", "updated"]);
    assert.match(vs[3].differences[0].found, /^\{"diagnostics":\[\{"class":"value","code":"failed","large":true,"message":"no","span":/);
    const text = f.updatedText() ?? "";
    assert.equal(text.split('"expect"').length - 1, 3);
    assert.match(text, /"expect":\{"type":"int(\[\]){31}"\}\}\]$/);
  });
  test("a format law run compares a value too large to write without walking it (f12 7.1 item 4)", () => {
    const src = `${defs(30)} a30`.replaceAll(" = ", "=");
    const f = caseFileText(JSON.stringify([{ name: "law", format: src, env: "{n: int}", vars: { n: 1 }, expect: { formatted: "x" } }]), false, { update: false });
    const v = time(() => f.cases[0].run());
    assert.deepEqual(v.differences.map((d) => d.name), ["formatted"]);
  });
  test("the data of failed is walked only for a case that states it, and only to the case's limit", () => {
    const f = caseFileText(JSON.stringify([
      { name: "passes", source: `${defs(22)} fail("no", a22)`, jsonLimit: 0, expect: { phase: "run", diagnostics: [{ code: "failed", message: "no" }] } },
      { name: "states data", source: `${defs(22)} fail("no", a22)`, jsonLimit: 0, expect: { phase: "run", diagnostics: [{ code: "failed", data: 1 }] } },
    ]), false, { update: false });
    const t0 = performance.now();
    const [passes, states] = f.cases.map((c) => c.run());
    assert.ok(performance.now() - t0 < 1_000, "a22 is not walked");
    assert.equal(passes.status, "pass");
    assert.deepEqual(states.differences, [{ name: "diagnostics", expected: '[{"code":"failed","data":1}]', found: '[{"code":"failed","large":true}]' }]);
    const g = caseFileText(JSON.stringify([
      { name: "passes", source: `${defs(22)} fail("no", a22)`, jsonLimit: 0, expect: { phase: "run", diagnostics: [{ code: "failed", message: "yes" }] } },
    ]), false, { update: true });
    const t1 = performance.now();
    assert.equal(g.cases[0].run().status, "updated");
    assert.ok(performance.now() - t1 < 1_000, "a22 is not walked in update mode");
  });
  test("a cyclic or very deep host value ends, and update mode does not write it", () => {
    const list: unknown[] = [];
    list.push(list);
    const map: Record<string, unknown> = {};
    map.m = map;
    const base = createEnv({ vars: { list: "any", map: "any" } });
    const vars = (name: string) => (name === "list" ? list : map);
    for (const name of ["list", "map"]) {
      const f = caseFileText(JSON.stringify([{ name: "whole", source: name }, { name: "value", source: name, expect: { value: 1 } }]), false, { update: true, base, vars });
      const [whole, value] = time(() => f.cases.map((c) => c.run()));
      assert.equal(whole.status, "fail");
      assert.equal(value.status, "fail");
      assert.equal(f.updatedText(), null);
      // The report writes 1,101 levels and then null, as the outcome command does.
      const open = name === "list" ? "[" : '{"m":';
      assert.ok(value.differences[0].found.startsWith(open.repeat(1101) + "null"), value.differences[0].found.slice(0, 40));
      assert.ok(whole.differences[0].found.includes(open.repeat(1101) + "null"));
    }
  });
});
