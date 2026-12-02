// Unit tests of `tokens`, the colours of a text (src/tools/tokens.ts).

import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { caseFiles } from "../src/suite/runner.ts";
import { tokens } from "../src/tools/tokens.ts";
import type { ColourToken } from "../src/tools/tokens.ts";

const SUITE = join(import.meta.dirname, "..", "..", "suite");

/** Each range as `class:text`, for short assertions. */
function show(text: string): string[] {
  const cps = Array.from(text);
  return tokens(text).map((t) => `${t.class}:${cps.slice(t.start, t.end).join("")}`);
}

/** The ranges are in order, do not overlap, and cover every code point that is not white space or a leading BOM. */
function assertCovers(text: string, ts: ColourToken[]): void {
  const cps = Array.from(text);
  let at = cps[0] === "\uFEFF" ? 1 : 0;
  for (const t of ts) {
    if (t.start < at) assert.fail(`range ${t.start} overlaps the one before it in ${JSON.stringify(text)}`);
    if (t.end <= t.start) assert.fail(`empty range at ${t.start} in ${JSON.stringify(text)}`);
    for (let i = at; i < t.start; i++) {
      if (!/^[ \t\r\n]$/.test(cps[i])) assert.fail(`code point ${i} is in no range in ${JSON.stringify(text)}`);
    }
    at = t.end;
  }
  assert.ok(at <= cps.length);
  for (let i = at; i < cps.length; i++) assert.match(cps[i], /^[ \t\r\n]$/);
}

describe("tokens", () => {
  test("words, numbers, strings and operators", () => {
    assert.deepEqual(show(`const x = 1.5; x > 2 && name != "a"`), [
      "keyword:const", "name:x", "operator:=", "number:1.5", "punctuation:;",
      "name:x", "operator:>", "number:2", "operator:&&", "name:name", "operator:!=", 'string:"a"',
    ]);
  });

  test("constants, calls and properties", () => {
    assert.deepEqual(show(`len(order.items) == null || true`), [
      "function:len", "punctuation:(", "name:order", "punctuation:.", "property:items",
      "punctuation:)", "operator:==", "constant:null", "operator:||", "constant:true",
    ]);
    assert.deepEqual(show(`a?.b`), ["name:a", "operator:?.", "property:b"]);
  });

  test("package F16: type is a keyword where it begins a type line, and a name elsewhere", () => {
    assert.deepEqual(show(`const a = 1; type Id = string; a`), [
      "keyword:const", "name:a", "operator:=", "number:1", "punctuation:;",
      "keyword:type", "name:Id", "operator:=", "name:string", "punctuation:;", "name:a",
    ]);
    assert.deepEqual(show(`type Id = int; 1`)[0], "keyword:type");
    // Not a type line: a call, a name, a lower-case word, or a line in a block.
    assert.deepEqual(show(`type(1)`)[0], "function:type");
    assert.deepEqual(show(`const type = 1; type`).slice(-1), ["name:type"]);
    assert.deepEqual(show(`type foo = int; 1`)[0], "name:type");
    assert.deepEqual(show(`{ const a = 1; type Id = int; a }`)[6], "name:type");
    // The words of an annotation are names, as the words of `as` are.
    assert.deepEqual(show(`const f = (x: Order): int => x`).slice(3, 9), ["punctuation:(", "name:x", "punctuation::", "name:Order", "punctuation:)", "punctuation::"]);
  });

  test("package F16 slice D2: export is a keyword where it begins a top-level export const, and a name elsewhere", () => {
    assert.deepEqual(show(`export const f = () => 1;`), [
      "keyword:export", "keyword:const", "name:f", "operator:=", "punctuation:(", "punctuation:)", "operator:=>", "number:1", "punctuation:;",
    ]);
    assert.deepEqual(show(`const a = 1; export /* c */ const f = () => a;`), [
      "keyword:const", "name:a", "operator:=", "number:1", "punctuation:;",
      "keyword:export", "comment:/* c */", "keyword:const", "name:f", "operator:=", "punctuation:(", "punctuation:)", "operator:=>", "name:a", "punctuation:;",
    ]);
    // Not a top-level export const: a call, a name, a property, another statement, or inside a block.
    assert.deepEqual(show(`export(1)`)[0], "function:export");
    assert.deepEqual(show(`const export = 1; export`).slice(-1), ["name:export"]);
    assert.deepEqual(show(`a.export`), ["name:a", "punctuation:.", "property:export"]);
    assert.deepEqual(show(`export default 1`)[0], "name:export");
    assert.deepEqual(show(`{ const a = 1; export const b = () => 1; b() }`)[6], "name:export");
  });

  test("package F17: a function parameter is a name, and its function type has F16's words (f17 13.7 item 5)", () => {
    assert.deepEqual(show(`const apply = (f: (x: int) => unknown) => f(1); apply(y => y)`), [
      "keyword:const", "name:apply", "operator:=", "punctuation:(", "name:f", "punctuation::",
      "punctuation:(", "name:x", "punctuation::", "name:int", "punctuation:)", "operator:=>", "name:unknown",
      "punctuation:)", "operator:=>", "function:f", "punctuation:(", "number:1", "punctuation:)", "punctuation:;",
      "function:apply", "punctuation:(", "name:y", "operator:=>", "name:y", "punctuation:)",
    ]);
  });

  test("a template and its interpolations", () => {
    assert.deepEqual(show("`n ${a + 1} of ${b}!`"), [
      "template:`n ", "interpolation:${", "name:a", "operator:+", "number:1", "interpolation:}",
      "template: of ", "interpolation:${", "name:b", "interpolation:}", "template:!`",
    ]);
  });

  test("nested templates", () => {
    assert.deepEqual(show("`a${`b${c}`}`"), [
      "template:`a", "interpolation:${", "template:`b", "interpolation:${", "name:c",
      "interpolation:}", "template:`", "interpolation:}", "template:`",
    ]);
  });

  test("comments", () => {
    assert.deepEqual(show("// one\nx /* two */ + 1 // three"), [
      "comment:// one", "name:x", "comment:/* two */", "operator:+", "number:1", "comment:// three",
    ]);
  });

  test("a text that does not lex is coloured to the error, and again from the next line", () => {
    assert.deepEqual(show(`x + "open\ny`), ["name:x", "operator:+", 'invalid:"open', "name:y"]);
  });

  test("after an error, colouring starts again after a lone CR, and after CR LF", () => {
    assert.deepEqual(show(`x + "open\ry`), ["name:x", "operator:+", 'invalid:"open', "name:y"]);
    assert.deepEqual(show(`x + "open\r\ny`), ["name:x", "operator:+", 'invalid:"open', "name:y"]);
  });

  test("templates nested thousands deep do not exhaust the stack", () => {
    const n = 20_000;
    const text = "`${".repeat(n) + "1" + "}`".repeat(n);
    const ts = tokens(text);
    assertCovers(text, ts);
    assert.ok(ts.some((t) => t.class === "number"));
  });

  test("a rejected token", () => {
    assert.deepEqual(show(`a === b`), ["name:a", "invalid:===", "name:b"]);
  });

  test("offsets count code points", () => {
    const ts = tokens(`"😀" + x`);
    assert.deepEqual(ts.map((t) => [t.start, t.end]), [[0, 3], [4, 5], [6, 7]]);
  });

  test("a leading byte order mark is in no range; offsets count it", () => {
    assert.deepEqual(tokens("\uFEFFx + 1"), [
      { class: "name", start: 1, end: 2 },
      { class: "operator", start: 3, end: 4 },
      { class: "number", start: 5, end: 6 },
    ]);
  });

  test("the empty text, and white space only", () => {
    assert.deepEqual(tokens(""), []);
    assert.deepEqual(tokens(" \n\t"), []);
  });

  test("an unclosed template in the middle of typing", () => {
    const text = "const a = `x ${b\nc";
    assertCovers(text, tokens(text));
  });

  test("every program of the suite is covered exactly, with no invalid range when it lexes", () => {
    const sources: string[] = [];
    const collect = (x: unknown): void => {
      if (Array.isArray(x)) x.forEach(collect);
      else if (x !== null && typeof x === "object") {
        const o = x as Record<string, unknown>;
        if (typeof o.source === "string") sources.push(o.source);
        for (const v of Object.values(o)) if (typeof v === "object") collect(v);
      }
    };
    for (const f of caseFiles(SUITE)) collect(JSON.parse(readFileSync(f, "utf8")));
    assert.ok(sources.length > 1000, `only ${sources.length} sources`);
    for (const s of sources) assertCovers(s, tokens(s));
  });
});
