import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { renderToString } from "react-dom/server";
import { localService } from "@deepnoodle/risor-service";
import { RisorEditor, RisorProvider, RisorResult, RisorValue, useRisorRun } from "../src/index.ts";
import { prepareVars, varsKey } from "../src/hooks.ts";

describe("server rendering", () => {
  test("the editor renders its text in a <pre> before it mounts", () => {
    const html = renderToString(
      <RisorProvider service={localService()}>
        <RisorEditor value={"order.total > 100"} singleLine />
      </RisorProvider>,
    );
    assert.match(html, /<pre class="risor-editor-fallback"[^>]*>order.total &gt; 100<\/pre>/);
  });

  test("a forced colour scheme names its class; auto names none", () => {
    const render = (colorScheme?: "light" | "dark" | "auto") =>
      renderToString(
        <RisorProvider service={localService()}>
          <RisorEditor value="1" colorScheme={colorScheme} />
        </RisorProvider>,
      ).match(/class="(risor-editor[^"]*)"/)![1];
    assert.equal(render("dark"), "risor-editor risor-editor-dark");
    assert.equal(render("light"), "risor-editor risor-editor-light");
    assert.equal(render("auto"), "risor-editor");
    assert.equal(render(), "risor-editor");
  });

  test("a result: the value as a tree, its type and its usage", () => {
    const html = renderToString(<RisorResult result={{ ok: true, json: `{"a":[1,2]}`, type: "{a: int[]}", usage: { steps: 3, allocated: 4 }, ms: 0.2 }} />);
    assert.match(html, /risor-v-key/);
    assert.match(html, /\{a: int\[\]\}/);
    assert.match(html, /3 steps/);
  });

  test("a large value renders one page of a list, and no closed branch", () => {
    const json = JSON.stringify({ big: Array.from({ length: 1000 }, (_, i) => i), deep: { a: { b: "needle" } } });
    const html = renderToString(<RisorValue json={json} />);
    assert.equal((html.match(/risor-v-number/g) ?? []).length, 200);
    assert.match(html, /Show 200 more of 800/);
    assert.doesNotMatch(html, /needle/); // below openDepth: closed, so not rendered
    assert.doesNotMatch(html, /role="tree/);
  });

  test("a value whose tree passes its limit is not shown, nor its text", () => {
    // A list of 1,000 counts 1,001 units as a tree.
    const json = JSON.stringify(Array.from({ length: 1000 }, (_, i) => i));
    const html = renderToString(<RisorValue json={json} limit={1000} />);
    assert.match(html, /risor-value-large/);
    assert.match(html, /too large to show/);
    assert.doesNotMatch(html, /999/);
    assert.match(renderToString(<RisorValue json={json} limit={1001} />), /risor-v-number/);
  });

  test("a failed run: its problems with a caret under the line", () => {
    const html = renderToString(
      <RisorResult text={"a +"} result={{ ok: false, stage: "compile", problems: [{ phase: "parse", code: "unexpected-end", message: "the text ends", from: 3, to: 3, line: 1, column: 4 }] }} />,
    );
    assert.match(html, /Does not compile/);
    assert.match(html, /unexpected-end/);
    assert.match(html, /a \+\n {3}\^/);
  });
});

describe("varsKey and useRisorRun", () => {
  test("varsKey handles bigint, Map, and cyclic objects cleanly", () => {
    assert.notEqual(varsKey({ n: 1n }), varsKey({ n: 1 }));
    assert.notEqual(varsKey({ n: 1n }), varsKey({ n: "1" }));
    assert.equal(varsKey({ n: 42n }), varsKey({ n: 42n }));
    assert.notEqual(varsKey({ m: new Map([["a", 1]]) }), varsKey({ m: new Map([["a", 2]]) }));
    assert.notEqual(varsKey({ m: new Map([["a", 1]]) }), varsKey({ m: new Map() }));
    assert.equal(varsKey({ m: new Map([["a", 1]]) }), varsKey({ m: new Map([["a", 1]]) }));
    const cyc: Record<string, unknown> = { a: 1 };
    cyc.self = cyc;
    const cyc2: Record<string, unknown> = { a: 1 };
    cyc2.self = cyc2;
    assert.equal(varsKey({ cyc }), varsKey({ cyc: cyc2 }));

    // Deep nesting past 200 levels produces distinct keys without stack overflow.
    const makeDeep = (leaf: number) => {
      let cur: unknown = leaf;
      for (let i = 0; i < 205; i++) cur = { n: cur };
      return { root: cur };
    };
    assert.notEqual(varsKey(makeDeep(1)), varsKey(makeDeep(2)));
    assert.equal(varsKey(makeDeep(1)), varsKey(makeDeep(1)));
  });

  test("prepareVars normalizes Date and drops functions while preserving bigint and Map", async () => {
    const when = new Date("2026-01-02T03:04:05.000Z");
    const prepared = prepareVars({
      when,
      fn: () => 123,
      id: 42n,
      m: new Map([["a", 7]]),
      arr: [1, () => 2, when],
    });
    assert.equal(prepared.when, "2026-01-02T03:04:05.000Z");
    assert.equal("fn" in prepared, false);
    assert.equal(prepared.id, 42n);
    assert.ok(prepared.m instanceof Map);
    assert.deepEqual(prepared.arr, [1, null, "2026-01-02T03:04:05.000Z"]);

    const svc = localService();
    const env = svc.environment({
      version: "3.0",
      variables: { when: "string", id: "int", m: "map<int>" },
      functions: {},
      opaque: {},
      removed: [],
      reject: ["constant-condition"],
      limits: { steps: 1_000_000, allocation: 1_000_000, depth: 200, chain: 256, variants: 256, merges: 32 },
    });
    try {
      const r1 = await env.run("when", prepared);
      assert.equal(r1.ok, true);
      if (r1.ok) assert.equal(JSON.parse(r1.json), "2026-01-02T03:04:05.000Z");
      const r2 = await env.run("id + (m.a ?? 0)", prepared);
      assert.equal(r2.ok, true);
      if (r2.ok) assert.equal(JSON.parse(r2.json), 49);
    } finally {
      env.release();
      svc.dispose();
    }
  });

  test("useRisorRun renders without throwing for bigint, Map, and cyclic vars", () => {
    function Harness({ vars }: { vars: Record<string, unknown> }) {
      const { running } = useRisorRun({ code: "1", vars });
      return <span>{String(running)}</span>;
    }
    const cyc: Record<string, unknown> = {};
    cyc.self = cyc;
    for (const vars of [{ n: 1n }, { m: new Map([["a", 1]]) }, { cyc }]) {
      const html = renderToString(
        <RisorProvider service={localService()}>
          <Harness vars={vars} />
        </RisorProvider>,
      );
      assert.equal(html, "<span>false</span>");
    }
  });
});
