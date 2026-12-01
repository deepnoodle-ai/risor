// The outcome command (suite/README.md): `node scripts/outcome.ts FILE` writes one
// line of JSON for each case of a case file, in order. Status 0 when every
// case has its line; status 2, with a message on standard error, when the
// file is invalid (03 3.10.10). It sets no deadline and reads no clock. A
// value whose text passes the case's `jsonLimit`, or 1,000,000 units, is
// written as `"large": true` with no `value` (suite/README.md, item 4 of the
// lines): the writer stops at the limit and walks no further.

import { once } from "node:events";
import { loadCaseFile } from "../src/suite/casefile.ts";
import { outcomeLine } from "../src/suite/outcome.ts";

const path = process.argv[2];
if (path === undefined) {
  process.stderr.write("usage: node scripts/outcome.ts FILE\n");
  process.exit(2);
}
const file = loadCaseFile(path, { noExpect: true });
if (!file.ok) {
  process.stderr.write(`invalid case file: ${file.error}\n`);
  process.exit(2);
}
// Each line, then its line end: a long line is written as it is, with no copy of it made to add the end.
// When the reader falls behind, the next case waits for the pipe to drain, so no more than a line is held.
for (const c of file.cases) {
  const a = process.stdout.write(outcomeLine(c));
  const b = process.stdout.write("\n");
  if (!a || !b) await once(process.stdout, "drain");
}
