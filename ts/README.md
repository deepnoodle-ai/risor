# risor

> Within 3.x, releases only add to the language and this API. See the
> [versioning policy](https://github.com/deepnoodle-ai/risor/blob/main/docs/versioning.md).

Risor is a small expression language that a host program embeds. The host
gives it data and gets a value back. Typical uses are a condition in a
workflow step, a template, a query over JSON, and a config file.

This package is the TypeScript implementation. It has no dependencies. Its
main entry, `@deepnoodle/risor`, and `@deepnoodle/risor/tokens` import no
Node module, and run in Node 22.18 and later, Deno, Bun and browsers.
`@deepnoodle/risor/testing`, the runner for case files, reads files and needs
Node. The same language has implementations in Go and Rust; a conformance
suite makes the three agree.

```sh
npm install @deepnoodle/risor
```

## Run a program

```ts
import { createEnv, parse } from "@deepnoodle/risor";

const env = createEnv({ vars: { order: "{total: float, items: {sku: string}[]}" } });
const program = env.compile(parse(`order.total > 100 && len(order.items) > 0`));

program.run({ order: { total: 120, items: [{ sku: "A1" }] } }); // true
```

`parse` reads the text, and `compile` checks the program against the declared
variables. Given variables that have their declared types, a checked program
cannot fail with an unknown name, a missing field, a null or a wrong kind. A
program that does not parse or check throws a `RisorError` with its
diagnostics:

```ts
import { RisorError } from "@deepnoodle/risor";

try {
  env.compile(parse(`order.totl > 100`));
} catch (e) {
  if (e instanceof RisorError) console.log(e.diagnostics[0].code); // "no-field"
}
```

## Limits

Steps, allocation, a deadline and a depth limit bound every run. The depth
limit is 200 unless set, and can be set to a whole number from 1 to 400:

```ts
const env = createEnv({ vars: { n: "int" }, limits: { steps: 10_000, allocation: 100_000, deadlineMs: 50 } });
try {
  env.compile(parse("range(n).map(i => i * i)")).run({ n: 1_000_000 });
} catch (e) {
  if (e instanceof RisorError) console.log(e.diagnostics[0].code); // "steps-exceeded": a limit error, never a hung page
}
```

A source text has at most 1,048,576 code points. A longer one is the parse
error `source-too-large`, found before the text is read. Each call that takes
source text (`parse`, `parseTemplate`, `format`, `formatTemplate`,
`env.complete`, `env.hover` and `loadValue`) takes a lower limit as an option:

```ts
parse(text, { sourceLimit: 10_000 });
env.complete(text, { line: 1, column: 4 }, undefined, { sourceLimit: 10_000 });
```

## Tools for editors

| Call | Does |
| --- | --- |
| `format(text)` | The one formatted text of a program |
| `env.complete(text, { line, column })` | Completion candidates at a position of a text that need not parse |
| `env.hover(text, { line, column })` | The type, signature and doc of the name at a position: a host function's, method's or opaque type's `doc`, or the description a `/** ... */` comment gives a field, a `const` line, a parameter or a type line |
| `schemaOf(type)`, `schemaText(type)` | A type as a JSON Schema, with each field's description, and its canonical JSON text |
| `env.describe()`, `Env.fromDescription(json)` | An environment as JSON, so a browser can check text against a server's environment |
| `tokens(text)`, from `@deepnoodle/risor/tokens` | Coloured ranges for an editor, from the lexer only (about 12 KB gzipped). A call of this binding, not of the specification |

Positions count code points, not UTF-16 units.

## Links

- Specification and conformance suite: https://github.com/deepnoodle-ai/risor/tree/main/spec
- Go implementation: `github.com/deepnoodle-ai/risor/v3`
- License: Apache-2.0
