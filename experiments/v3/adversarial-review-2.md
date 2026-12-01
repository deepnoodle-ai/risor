# Second Adversarial Review: Crashes, Check Cost and Soundness

This report records a second adversarial review of Risor v3, made on 2026-11-30
at commit `530e27a0` (3.0.0-rc.2). It follows `adversarial-review.md`, which
covered limits and the host boundary and whose fixes are merged.

It combines two independent audits:

- **The Claude audit.** Two agents. One looked for CPU and memory use that the
  limits were meant to prevent. One looked for holes in the checker, crashes,
  disagreement between implementations and leaks at the host boundary. Each
  finding came with a reproduction the agent ran.
- **The Gemini audit.** It reports each finding as verified by reading the code.
  It kept no reproductions.

No fix is part of this review: the findings below describe commit `530e27a0`.

## Status on 2026-12-01

The fixes are merged on `main` at `0c7536d1`. Each finding's text below is
kept as it was written, so a reproduction that worked then does not work now.

| Findings | Issue | Fixed by | What changed |
| --- | --- | --- | --- |
| 1, 18, 19 | #747 | #760 | Rules for recursive type declarations; a declaration the checker cannot bound is rejected |
| 2 | #754 | #759 | Rust's stack use in conditional chains |
| 3, 15, 16, 17 | #750 | #757 to #759 | Host types, inherited signatures and the typed layer |
| 4 | #748 | #760 | A limit on the text of a lambda checked again at each use |
| 5, 6, 7, 8 | #752 | #762 to #764, #766 | Check algorithms; long text counts toward type size; a read by a computed key is size-tested; a check deadline and cancellation |
| 9, 10, 11, 12 | #753 | #757 to #759 | Linear `split` and `replaceAll`; string weights kept, not scanned for |
| 13, 14 | #749 | #761 | A size limit on values that leave a run (R419); a Go argument copy is charged to the run (R420) |
| 20 | #751 | #757 to #759 | Formatter |

Issue #756 tracks the set. The rulings are R412 to R426 in
`design/15-build-rulings.md`.

**The fuzzer now measures cost** (#755, #765): `fuzz/` has a cost mode that
times each case and measures its memory in each implementation, and a
generator of the shapes of findings 4 to 8 at scale.

**What remains** (#767). Run on `main` at `0c7536d1`, the cost mode finds 9
shapes over a budget of 1 second and 300 MB for one check; before the fixes
to #752 it found 37 (ran: `go run ./cmd/fuzz -cost -seed 755 -cases 100
-rounds 4 -for 9m -maxrss 2048`, 400 cases). Most are tagged unions of 1,200
to 3,400 variants that differ in shape, at 1 to 5 seconds. A host bounds
them with the check deadline, which is off by default.

## How to read the status of a claim

| Mark | Meaning |
| --- | --- |
| `ran` | Reproduced for this report, on the tools below |
| `agent` | Measured by a Claude audit agent with a reproduction it ran. Not run again for this report |
| `read` | Taken from reading the code. Not run |

Every claim of the Gemini audit that is a finding in sections 1 to 7 was run
for this report first. Section 8 lists its claims that did not reproduce, were
not run, or were judged too small to be findings; where a finding mentions one
of them, it says so.

A mark is for what was observed. The cause and the line numbers under a finding
are the audit's reading of the code. A sample of them was checked against the
source for this report, and a cause taken whole from the Gemini audit is marked
`read`.

## Environment and tools

Every claim marked `ran` was measured on macOS (`darwin/arm64`) with:

- Go `go1.26.2 darwin/arm64`
- Node.js `v22.22.3`
- Rust `rustc 1.99.0 (b940084d7 2026-09-28)`, release build

Case files ran through each implementation's `outcome` command
(`suite/README.md`): the Go command built from `go/cmd/outcome`,
`rust/target/release/outcome`, and `node scripts/outcome.ts` in `ts/`. Host
programs used the public API of each implementation. Times are wall time on a
machine doing other work. Memory is peak resident size from `/usr/bin/time -l`.

Unless a finding says otherwise, limits are the defaults: 1,000,000 steps,
1,000,000 allocation units, depth 200. For scale, 600,000 steps of ordinary work
take about 0.01 s in Go and Rust (`agent`).

## Summary

Three points stand out.

1. **The check has no budget.** Steps, allocation and the deadline cover the
   run. The check has two limits of its own, on lambda body checks
   (`spec/core/05-types.md` 20.3) and on the size of one type (20.7). Neither
   bounds the total work or the total memory of a check. A source of 599
   bytes held a core for 8 to 13 seconds, and two more levels take four
   times as long (finding 4). A few kilobytes can take gigabytes. Both hold
   in all three implementations (findings 4 to 8).
2. **A three-line program overflows the stack in every implementation**
   (finding 1). Go and Rust end the process; TypeScript throws a `RangeError`
   that is not a `RisorError`. It is a `type` line and one member read.
3. **One operation can run far past the deadline.** Several library calls and
   reads cost time in proportion to a string's length and charge one step
   (findings 9 to 13).

| # | Finding | Go | Rust | TS | Status | Source |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | A recursive tagged union overflows the checker's stack | fatal | abort | uncaught | `ran` | Gemini |
| 2 | A recursive lambda overflows the stack Rust documents as enough | | abort | | `ran` | Claude |
| 3 | `ConformAll` and `JSONText` panic on a typed-nil pointer under `omitzero` | panic | | | `ran` | Gemini |
| 4 | Nested `reduce` doubles check time at each level | yes | yes | yes | `ran` | Claude |
| 5 | Check memory and Join work have no total bound | yes | yes | part | `ran` | both |
| 6 | A diagnostic formats a whole type before it cuts it to 64 code points | yes | yes | uncaught | `ran` | Gemini |
| 7 | Narrowing a large tagged union by its tag | yes | yes | yes | `ran` | Claude |
| 8 | Flat source that checks in quadratic or cubic time | worst | some | some | `ran`, `agent` | both |
| 9 | `split` and `replaceAll` are quadratic for a long separator | | | yes | `ran` | Claude |
| 10 | A string's weight is found by a scan, before any charge | yes | yes | | `ran` | Claude |
| 11 | The typed layer scans a whole host string at each `==` | yes | | | `ran` | Gemini |
| 12 | A read out of a container validates the whole string | | | yes | `ran` | Claude |
| 13 | `risor.Func` decodes its arguments with no charge | yes | | | `ran` | both |
| 14 | A value that leaves a run is written at tree size (R324) | yes | yes | yes | `ran` | both |
| 15 | A child environment retypes what it inherits | yes | yes | yes | `ran` | Claude |
| 16 | `TypeOf` gives a non-null type to pointers whose nil arrives | yes | | | `ran` | both |
| 17 | The typed layer lets NaN and infinities into a run | yes | | | `ran` | Claude |
| 18 | A recursive type that unfolds to `any` is typed three ways | differs | differs | differs | `ran` | Gemini |
| 19 | `x is A \|\| x is B` over recursive records | rejects | rejects | accepts | `ran` | Gemini |
| 20 | The formatter changes a program or writes one that does not parse | | minor | yes | `ran` | Gemini |

## 1. Crashes

### Finding 1: a recursive tagged union overflows the checker's stack

- **Status:** `ran`. **Source:** Gemini.
- **Program**, in the environment `{v: any}`. Two variants give the field `x`
  different types: one is the union itself, the other is a record that also has
  a field `x`.

  ```js
  type Root = {k: "a", x: Root} | {k: "b", x: {x: int}};
  const r = v as Root;
  r.x.x
  ```

- **Observed:**

  | Implementation | Result |
  | --- | --- |
  | Go | `fatal error: stack overflow` (`goroutine stack exceeds 1000000000-byte limit`). No `recover` can catch it. The process ends |
  | Rust | `thread 'main' has overflowed its stack`, `fatal runtime error: stack overflow, aborting`, exit 134 |
  | TypeScript | `RangeError: Maximum call stack size exceeded`, thrown from `joinRecG` in `ts/src/types/type.ts`, not a `RisorError` |

- **Where it fails:** the `type` line alone compiles. So does `r.k`. So does
  `r.x`, whose type is the union of the record and `Root`. The second `.x` is
  what fails. The crash is in the check: nothing runs.
- **Promised:** any input gives a diagnostic. `rust/src/lib.rs` says that a
  stack overflow aborts the process and that no limit of the language can catch
  it.
- **Cause (`read`, the Gemini audit's):** the record of all variants is computed
  while `Root` is not yet complete. Joining the reference with `{x: int}` gives
  a type that holds both a record and a reference to `Root`, and unfolding it
  enters itself with a new pair count each time, so the bound of 4,096 pairs
  (R268) never applies. Cited: `go/internal/types/union.go` 108-129,
  `go/internal/types/rec.go` 89-130 and 357-413, `rust/src/check/ty.rs` 223-260,
  `rust/src/check/ty/refs.rs` 267-303. The Gemini audit says TypeScript avoids
  the crash; it does not.
- **Direction of a fix:** compute the record of all variants after every
  definition is complete, and count pairs across the whole unfolding.

### Finding 2: a recursive lambda overflows the stack Rust documents as enough

- **Status:** `ran`. **Source:** Claude.
- **Program (620 bytes):** `const f = (n: int): int => ` followed by `n < 0 ? 0
  : ` 47 times, then `n == 0 ? 0 : f(n - 1); f(199)`.
- **Observed:** on a thread with 1,024 KiB of stack, at the default depth of
  200, the process aborts with a stack overflow (exit 134). With 2,048 KiB it
  runs and charges 10,000 steps. At depth 400 with `f(399)` it aborts on 2,048
  KiB. Go and TypeScript run it.
- **Promised:** the table in `rust/src/lib.rs` (lines 29 to 32) gives 1 MiB for
  depth 200 and 2 MiB for depth 400 in an optimized build. A thread that Rust
  spawns has 2 MiB, so the default depth on a default thread survives; a host
  that follows the table does not.
- **Cause:** the closure of a conditional calls the closure of its `else` branch
  (`rust/src/eval/code.rs` 327-340), so a chain of 48 conditionals is 48 native
  frames for each level of the program's recursion. The stack test recurses only
  through small bodies.
- **Direction of a fix:** loop over the `else` chain inside one closure, and add
  this form to the stack test.

### Finding 3: `ConformAll` and `JSONText` panic on a typed-nil pointer

- **Status:** `ran`. **Source:** Gemini.
- **Setup (Go):** a struct with a field `When any` tagged `json:"when,omitzero"`
  that holds `(*time.Time)(nil)`.
- **Observed:** `risor.ConformAll(v, t, 5)` and `risor.JSONText(v)` panic with
  `value method time.Time.IsZero called using nil *Time pointer`. The panic
  reaches the host. Inside a run, `len(r)` on the same value fails with
  `internal-error`, a recovered panic.
- **Cause:** `isZeroValue` (`go/internal/value/hosttypes.go` 244-252) tests for
  a nil pointer on the field's own kind. The field's kind is interface, so the
  test is false, and the method call dereferences the nil pointer inside.
- **Direction of a fix:** test the dynamic value for a nil pointer before the
  call.

## 2. Check cost

No step, allocation or deadline limit applies before a run. Go's `Compile` takes
no context, so a host cannot cancel a check. The one bound on the input is the
source limit of 1,048,576 code points (`spec/core/01-language.md` 1,
`spec/core/03-host.md` 3.6.1). Every program below is far smaller.

### Finding 4: nested `reduce` doubles check time at each level

- **Status:** `ran`. **Source:** Claude.
- **Program:** `xs.reduce((a0, x0) => "s", 0)`, nested: each outer callback's
  body is the next `reduce`. The environment is `{xs: int[]}`. The seed is an
  `int` and the body is a string, so the seed rule checks the body again.
- **Observed:**

  | Levels | Bytes | Go | Rust | TS | |
  | --- | --- | --- | --- | --- | --- |
  | 18 | 487 | 0.81 s | 0.50 s | 0.70 s | `ran` |
  | 20 | 543 | 3.26 s | 1.95 s | 2.55 s | `ran` |
  | 22 | 599 | 13.25 s | 7.81 s | 9.57 s | `agent` |

- **Scale:** the run charges 2 steps. The nesting limit admits 99 levels. `walk`
  nests the same way (`agent`).
- **Cause:** `spec/core/05-types.md` 13.5 step 3a discards a check and makes it
  again. The sites are `go/internal/check/call.go` 1038, `ts/src/types/check.ts`
  1849 and `rust/src/check/mod.rs` 3481. The limit of 20.3 counts the uses of
  const-bound lambdas only.
- **Direction of a fix:** count each check that the seed rule discards against a
  check limit, or check the body once under the joined seed.

### Finding 5: check memory and Join work have no total bound

- **Status:** `ran`. **Source:** both.
- **Shared types joined on each line.** 28 lines build two types of 32,767 parts
  each: `const a0 = {l: 1, r: 1};` then `const ak = {l: a(k-1), r: a(k-1)};` up
  to `a13`, and the same for `b` with `"s"` as the leaf. Then N lines `const jN
  = c ? a13 : b13;`. The environment is `{c: bool}`.

  | N | Bytes | Go | Rust | TS | |
  | --- | --- | --- | --- | --- | --- |
  | 50 | 2,117 | 493 MB | 1,900 MB | 100 MB | `ran` |
  | 100 | 3,467 | 1,327 MB | 3,795 MB | 100 MB | `ran` (Go), `agent` |
  | 200 | 6,300 | 2,555 MB | 7,583 MB | 100 MB | `agent` |

- **A type copied at each node of a chain.** `x ?? "a0" ?? "a1" ...` with 8,000
  terms (71 KB), environment `{x: "q" | null}`: Go 907 MB, Rust 1,429 MB,
  TypeScript 1,039 MB (`ran`).
- **A list of references to one shared type (Rust).** After `a14` is built as
  above, `len([a14, a14, ...])` takes 1.74 s for 100 elements and 6.94 s for 400
  (2,421 bytes): 17 ms for each 5-byte element. Go takes 0.00 s and TypeScript
  0.12 s (`ran`).
- **Cause:** 20.7 bounds one type at 100,000 parts and nothing bounds the sum.
  Join keeps no memo in Go (`go/internal/types/types.go` 452-472) or Rust
  (`rust/src/check/ty/pairs.rs` 462-480 and 538-619, where the equality test is
  skipped for two types with no references). TypeScript keeps one by identity
  (`ts/src/types/type.ts` 564). `experiments/v3/design/03-types.md` says an
  implementation must intern or memoize; the specification does not require it.
- **Direction of a fix:** a `check-limit` on the total size of the types one
  check builds, and Join, Fits and Equal memoized by identity.

### Finding 6: a diagnostic formats a whole type before it cuts it

- **Status:** `ran`. **Source:** Gemini.
- **Program:** `const a0 = {l: "xxx...", r: 1};` with a long string literal,
  then `const ak = {l: a(k-1), r: a(k-1)};` up to `a12`, then `a12 + 1`. The
  type of `a12` holds the literal 4,096 times and has a size of 16,383, well
  inside 20.7, which counts 1 for a string whatever its length. With a literal
  of 64 KB the source is 65,900 bytes.
- **Observed:** the result is one `kind` diagnostic whose message shows 64 code
  points of the type.

  | Literal | Go | Rust | TS |
  | --- | --- | --- | --- |
  | 1 KB | 27 MB | 27 MB | 161 MB |
  | 16 KB | 242 MB, 0.26 s | 392 MB, 0.20 s | 1,254 MB, 1.37 s |
  | 64 KB | 941 MB, 0.85 s | 1,955 MB, 0.83 s | uncaught `RangeError: Invalid array length` after 2.88 s and 2,692 MB |

- **Growth:** two more levels make each figure four times as large.
- **Cause:** the whole type is written as text, and the text is then cut to 64
  code points. TypeScript's `cut` (`ts/src/eval/failure.ts` 58) turns the whole
  text into an array first.
- **Not reproduced:** the Gemini audit also reports a crash on a program with no
  diagnostic, through the text key of a narrowing fact (`ts/src/types/check.ts`
  558). A tag test over a variant that holds `a12` took 0.13 s. Its claims for
  completion, hover and `SchemaOf` were not run (section 8).
- **Direction of a fix:** a writer that stops at the cut, and a string's length
  counted in a type's size.

### Finding 7: narrowing a large tagged union by its tag

- **Status:** `ran`. **Source:** Claude.
- **Program:** `type Un = {k: "a0", v: int} | {k: "a1", v: int} | ...;` then
  `const u = x as Un; match u.k {"a0" => u.v, "a1" => u.v, ...}`. The
  environment is `{x: any}`.
- **Observed:** with 200 variants (7,020 bytes): Go 4.63 s, TypeScript 4.88 s,
  Rust 14.46 s, for a run of 7 steps. With 100 variants: Go 0.43 s, Rust 1.28 s,
  TypeScript 0.56 s (`agent`), so time grows about tenfold for each doubling.
- **Cause:** each read of the path replays every fact and builds the union
  again: `go/internal/check/check.go` 281-298, `rust/src/check/mod.rs`
  2379-2383, `ts/src/types/type.ts` 1725.
- **Direction of a fix:** keep the narrowed type of a path as facts are added.

### Finding 8: flat source that checks in quadratic or cubic time

- **Status:** `ran` for the first two rows, `agent` for the rest. **Source:**
  both.

  | Shape | Where | Measured | |
  | --- | --- | --- | --- |
  | `c&&c&&...`, 2,000 terms (6 KB) | Go | 16.62 s; 1,000 terms 2.49 s. Rust 0.00 s | `ran` |
  | A map literal with 16,000 keys (165 KB) | Go | 8.67 s; 8,000 keys 2.04 s. Rust 0.01 s, TS 0.18 s | `ran` |
  | `match` with 32,000 string arms | Go | 4.5 s | `agent` |
  | A list of 100,000 distinct string literals | Rust | over 20 s | `agent` |
  | `x is any is any...`, 20,000 links | Go, TS | Go 8.5 s, TS over 30 s | `agent` |
  | `m.a0!=null&&m.a1!=null...` | Rust, TS | Rust 22 s at 32,000 terms; TS over 30 s at 16,000 | `agent` |
  | Completion after 90 open `if(c){` in a 156 KB text | all | 9 to 16 s | `agent` |

- **Cause:** for the `&&` chain, `go/internal/check/expr.go` 403-412 gathers the
  facts of the whole left spine at each step. For the map literal,
  `go/internal/check/expr.go` 327 calls `SetField`, which copies and sorts every
  earlier field (`go/internal/types/types.go` 822-832).
- **Direction of a fix:** carry facts along the spine, and build a literal's
  type once.

## 3. Run cost

Each program below stays inside the step and allocation limits. One operation
does work in proportion to a string's or a value's size and charges a constant.
The deadline is tested between operations, so it cannot stop one.

### Finding 9: `split` and `replaceAll` are quadratic for a long separator

- **Status:** `ran`. **Source:** Claude. TypeScript only.
- **Program:**

  ```js
  const s = "a".repeat(400000);
  const sep = "aaaaaaaaaab" + "a".repeat(200000);
  len(s.split(sep))
  ```

- **Observed:** TypeScript takes 11.96 s for 18,756 steps, and 3.07 s at half
  the size: four times the time for twice the input. Go takes 0.00 s. It is one
  native call, so it also blocks the event loop.
- **Cause:** `ts/src/library/core.ts` 420, 432, 451 and 464 call
  `String.prototype.indexOf` with the whole separator. `in` and `indexOf`
  already use a linear search past 64 units (`ts/src/eval/ops.ts` 211).
  `spec/core/04-library.md` 3.5 requires linear work.
- **Direction of a fix:** use the linear search in both.

### Finding 10: a string's weight is found by a scan, before any charge

- **Status:** `ran`. **Source:** Claude. Go and Rust.
- **`join` over references to one string.** Go runs the program below for 12.64
  s and then fails with `steps-exceeded`. With a deadline of 100 ms it returns
  after 11.81 s.

  ```js
  const s = "a".repeat(8000000);
  const xs = range(4000).map(_ => s);
  xs.join("")
  ```

- **One-step calls that scan the string:** `range(1000).map(_ =>
  s.repeat(0))[0]` on a string of 16,000,000 takes 5.87 s in Go for 254,005
  steps. `s.startsWith("b")` in the same loop takes 7.88 s in Rust.
- **Also affected (`agent`):** `sort`, `sortBy`, `unique`, `min`, `max`,
  `groupBy`, `countBy`, `indexBy`, `toMap` and templates over such a list; and
  in Go, `x is string` on a long string, which validates its UTF-8 at each test
  (`go/internal/eval/conform.go` 133).
- **Cause:** a string's weight is an uncached scan of its whole length
  (`go/internal/value/value.go` 594-612, `rust/src/value.rs` 44-56), made before
  the charge and also where the charge does not use it
  (`go/internal/eval/lib.go` 1243-1259, `rust/src/eval/lib.rs` 888).
  `spec/core/04-library.md` 4.4 rule 3 prescribes the pass.
- **Direction of a fix:** keep a string's weight with the string, or stop the
  pass when it passes the budget that remains.

### Finding 11: the typed layer scans a whole host string at each `==`

- **Status:** `ran`. **Source:** Gemini. Go only.
- **Setup:** `type Doc struct { S string }` with the tag `json:"s"`, declared
  with `VarType("d", TypeOf[Doc])`. `d.S` holds 10 MB. The program is
  `len(range(8000).filter(_ => d.s == "a"))`.
- **Observed:**

  | Comparisons | Typed layer on | Typed layer off |
  | --- | --- | --- |
  | 2,000 | 4.87 s | 0 ms |
  | 8,000 | 19.39 s | 1 ms |

- **For each comparison:** 2.4 ms. With a deadline of 100 ms the run returns
  after 662 ms.
- **Cause:** `typedStrEq` (`go/internal/eval/typed.go` 488 onward) validates the
  string at each comparison and does not use the read that the run keeps. R174
  and R193 say the typed layer changes no result; it changes the cost.
- **Direction of a fix:** use the run's kept read of the string.

### Finding 12: a read out of a container validates the whole string

- **Status:** `ran` for strings, `agent` for host objects. **Source:** Claude.
  TypeScript only.
- **Program:** `const xs = ["€".repeat(16000000)]; range(1000).map(_ =>
  xs[0])[0] == ""`.
- **Observed:** TypeScript 4.49 s for 254,006 steps. Go 0.02 s. Index, member,
  `first`, `last`, `find`, a callback's parameter and `[*]` all pay it
  (`agent`).
- **Host objects (`agent`):** `len`, truthiness and `==` on a host object with
  100,000 keys cost 8 to 10 ms each. 5,000 calls of `len` took 46 s for 20,004
  steps.
- **Cause:** `ts/src/eval/run.ts` 150-154 calls `readHost`, which runs
  `isWellFormed()` on the string, for strings the run made as well as the
  host's. `mapSize` builds the key array at each call (`ts/src/value/value.ts`
  124-140).
- **Direction of a fix:** validate a host string once where it enters, never one
  the run made, and keep a host object's size for the run.

### Finding 13: `risor.Func` decodes its arguments with no charge

- **Status:** `ran`. **Source:** both. Go only. Documented as behaviour.
- **Shared tree:** a host function `func(t Tree) int` and the program `const a0
  = {kids: []}; const ak = {kids: [a(k-1), a(k-1)]}; count(a20)`. The call takes
  0.77 s and allocates 2,808 MB for 1 step and 124 units.
- **Repeated call:** 200 calls that each pass a list of 300,000 take 2.12 s,
  about 11 ms for each call. A call charges 3 steps (`agent`). With a deadline
  of 100 ms a run of such calls returned after 2.66 s (`agent`).
- **Cause:** `go/bind.go` 796-808 builds a decoder and copies the argument to
  the Go type. Its doc comment says an adapted function "charges nothing beyond
  the step of its call". R324 accepts an unmetered decode for a config load,
  which is outside a run; this decode is inside one.
- **Direction of a fix:** charge the decode and test the deadline in it.

## 4. Values that leave a run

### Finding 14: a value that leaves a run is written at tree size

- **Status:** `ran` for the CLI, `agent` and `read` as marked. **Source:** both.
- **Documented.** R324 (`experiments/v3/design/15-build-rulings.md`): the decode
  and the JSON text of a result stay unmetered, accepted by the owner on
  2026-11-25. It is listed here because the measured cost is large and because
  two shipped programs do it by default.
- **The CLI (`ran`):** `const a0 = [1, 2];` then `const ak = [a(k-1), a(k-1)];`
  up to `a24`, then `a24`, is 570 bytes. Run as `risor eval FILE --steps 1000
  --allocation 1000`, it writes 128 MB and peaks at 761 MB. Two more levels make
  both four times as large.
- **The web service (`read`):** `web/packages/service/src/engine.ts` 159 calls
  `jsonText` on the value of a measured run.
- **Typed places (`agent`):** `risor::load::<Vec<String>>` of 50 references to
  one string of 6.4 MB takes 970 MB for about 100,000 units. R324 relies on step
  4 to bound typed places, but a `string` place costs 1 step whatever its
  length.
- **Direction of a fix:** give the JSON writer and the decode a size cap that
  fails cleanly, as `Conform` has a step budget
  (`spec/packages/f04-conversion.md` 7.3).

## 5. Soundness and host types

### Finding 15: a child environment retypes what it inherits

- **Status:** `ran` in Go and TypeScript, `agent` in Rust. **Source:** Claude.
- **Setup:** the parent declares the named type `Order = {id: int}`, the
  variables `order: Order` and `orders: Order[]`, and the function `mk: () =>
  Order`, which returns `{id: 7}`. The child is the parent plus the named type
  `Order = {id: string}`.
- **Observed in the child:**

  | Program | Go | TypeScript and Rust |
  | --- | --- | --- |
  | `mk().id.trim()` | passes the check; the run fails with `wrong-kind` | the same |
  | `mk().id + 1` | check error `kind` | the same |
  | `order.id.trim()` | passes the check; the run fails with `wrong-kind` | check error `no-method` |
  | `order.id + 1` | check error `kind` | 6 |

- **Promised:** `spec/packages/f04-conversion.md` 3.4 item 1: "The child's
  replaces it in the child only. A type of the parent that used the name keeps
  the type it had." A checked program must not fail with a wrong kind
  (`spec/core/05-types.md` 18.4).
- **Cause:** Go drops the parent's types when the scope of type names changes
  and resolves every inherited declaration again (`go/check.go` 142-146;
  `go/envcache.go` 39-41 says so). TypeScript and Rust keep a variable's
  resolved type but resolve an inherited function's signature text again
  (`ts/src/host/api.ts` 1169, `rust/src/env.rs` 965-1006).
- **Direction of a fix:** carry the parent's resolved types into the child.

### Finding 16: `TypeOf` gives a non-null type to pointers whose nil arrives

- **Status:** `ran`. **Source:** both. Go only.
- **Text types (Claude):** for `struct { Name string; Pattern *regexp.Regexp;
  Limit *big.Int }`, `TypeOf` gives `{limit: string, name: string, pattern:
  string}`. `len(cfg.pattern) + len(cfg.limit)` passes the check with no site.
  With the zero value of the struct the run fails: `wrong-kind`, "len cannot
  take a value of kind null". `ConformAll` of that value against its own derived
  type reports two failures.
- **Opaque types (Gemini):** for `type Session struct` with `func (*Session)
  OpaqueType() string`, `TypeOf[*Session]` is `Session`. With `(*Session)(nil)`,
  `s != null` is `true`, and `s.userName()` fails with `function-panic`.
- **Cause:** `go/hosttypes.go` 329-339 gives the text row and the opaque row to
  a pointer type before the row that makes `*T` into `T | null`. A nil text
  pointer is presented as null (`go/internal/value/hosttypes.go` 296-300); a nil
  opaque pointer is presented as an opaque value.
- **Direction of a fix:** derive `T | null` for these pointer types, and present
  a nil opaque pointer as null.

### Finding 17: the typed layer lets NaN and infinities into a run

- **Status:** `ran`. **Source:** Claude. Go only.
- **Setup:** a struct field `F float64` that holds NaN, declared with
  `VarType("r", TypeOf[Reading])`.
- **Observed with the typed layer on:** `r.f` hands NaN to the host. `r.f ==
  r.f` is `false`. `string(r.f)` is `"N.aN"`. `fixed(r.f, 2)` fails with
  `internal-error`, a recovered panic. `r.f + 1` fails with `number-range` of
  class `range`, which blames the program. With the layer off, each of these
  fails with `number-range` of class `environment`, as in TypeScript and Rust.
- **Promised:** `spec/core/03-host.md` 3.4.4: a NaN and an infinity cannot
  enter.
- **Cause:** `go/internal/eval/typed.go` 158-161 takes the fast return for any
  `float64` that is not zero.
- **Direction of a fix:** take the fast return only for a finite value.

## 6. Disagreement between implementations

### Finding 18: a recursive type that unfolds to `any`

- **Status:** `ran`. **Source:** Gemini.
- **Observed**, with the environment `{blob: any}`:

  | Program | Go | Rust | TS |
  | --- | --- | --- | --- |
  | `type Weird = any \| Weird[]; const x: Weird = blob; 1` | `result-mismatch` | `result-mismatch` | 1 |
  | `type Weird = any \| Bad[]; type Bad = {x: Weird \| int}; 1` | `circular-type` | 1 | 1 |
  | `type Weird = any \| Weird[]; const f = (y: Weird \| int) => y; f(1)`, the result's type | `any` | `int \| Weird` | `any` |

- **Cause (`read`, the Gemini audit's):** the reference to `Weird` is not itself
  `any`, though its unfolding is. Fits tests the type as written
  (`spec/packages/f17-recursion.md` 12.5 item 3 step 1), and the implementations
  disagree on whether `any` shares a kind with another type.
- **Direction of a fix:** a rule in F17 12.5 for a reference whose unfolding is
  `any`, with a suite case for each row above.

### Finding 19: `x is A || x is B` over recursive records

- **Status:** `ran`. **Source:** Gemini.
- **Program**, with the environment `{x: any}`:

  ```js
  type A1 = {tag: "a", kids: A1[]};
  type B1 = {tag: "b", kids: B1[], n: int};
  if (x is A1 || x is B1) { if (x.tag == "b") { x.n } else { 0 } } else { 0 }
  ```

- **Observed:** TypeScript gives 4 for `{tag: "b", kids: [], n: 4}`. Go and Rust
  reject it: `maybe-absent`, "field "n" may be absent from `{kids: any[], n?:
  int, tag: "a" | "b"}`".
- **Cause:** two conforms facts combine by Unite (`spec/packages/f05-unions.md`
  4.5). F17 12.5 does not name Unite. Its first sentence says a rule that reads
  a type's variants reads its unfolding, which is what TypeScript does. Go and
  Rust fall back to Join when a type has a reference.
- **Direction of a fix:** a ruling on which reading is right, a line for Unite
  in F17 12.5, and a suite case.

## 7. Formatter

### Finding 20: formatted text that differs in value or does not parse

- **Status:** `ran`. **Source:** Gemini. TypeScript, and one case in Rust.
- **A text block is emptied (TypeScript).** Go and Rust indent the block of the
  source below and keep its lines. TypeScript writes the block with no content
  lines, so the program's value changes from `"a \\ b\nc"` to `""`.

  ```js
  const f = {
  const s = """
    a ${r"\"} b
    c
    """;
  s
  };
  f
  ```

- **Output that does not parse (TypeScript).** `match ({a: [1]}.a[*].sum()) { 1
  => 1, _ => 2 }` formats to `match {a: [1]}.a[*].sum() { 1 => 1, _ => 2 }`,
  which fails with `needs-parentheses`.
- **Two passes (TypeScript).** `if (c) { 1 } else { (if (c) { 2 } else { 3 }) }`
  formats to `else { if ... }`, and formatting that gives `else if ...`. Go and
  Rust give `else if` at once.
- **Different output (Rust).** `match (({a: [1]}.a[*])[0]) { ... }` keeps both
  pairs of parentheses in Rust. Go and TypeScript drop the outer pair.
- **Promised:** the laws of `spec/packages/f12-tools.md` 2.2: the formatted text
  parses to the same tree, the two texts run to the same value, and formatting a
  formatted text changes nothing.
- **Cause (`read`, the Gemini audit's):** `textBlock` in
  `ts/src/tools/format.ts` 298-368 scans an interpolation by character and takes
  `\` in a raw string as an escape; `subjectNeedsParens` at 1045-1052 calls
  `receiverNeedsParens` without its second argument; `rust/src/format.rs`
  1218-1225 skips the receiver's parentheses for every `[*]` chain.
- **Direction of a fix:** scan a text block's interpolations with the lexer, as
  Go and Rust do, and add each case above to `suite/tools/`.

## 8. Claims of the Gemini audit that are not findings here

The numbers are the Gemini audit's own.

| Claim | Outcome |
| --- | --- |
| 3: a program with no diagnostic crashes TypeScript through the text key of a narrowing fact | Not reproduced. See finding 6 |
| 3: completion, hover and `SchemaOf` format large types | Not run |
| 4.1: Rust's type depth walks every path of a shared type | Not reproduced through `type` lines: 16, 22 and 26 levels each give `check-limit` at once. The path through a host's type text was not run |
| 4.4: Rust and TypeScript fold record unions in quadratic time | Not run. Finding 8 has a Rust list measured by the Claude audit |
| 5.2, 5.3: a library call copies a host list, or builds its result, before the charge | Not run. The work is bounded by a list that is already in memory |
| 5.4: Rust's map pattern with a rest scans its names for each entry | Not run |
| 6: a `closed` JSON Schema admits undeclared properties in TypeScript after a recursive definition | Not run |
| 8.1: `padStart` on `wasm32` cuts its length to 32 bits before the charge | Not run. No `wasm32` build was made |
| 8.2: Rust turns an out-of-range host number into null in `to_data` | `read`: `rust/src/value.rs` 521 maps it to null. Whether a load reaches that line with such a number was not run |
| 8.3: Rust's `Value::from_data` recurses with no bound | Not run. The data is the host's |
| 9.1: `env.with` throws a `TypeError` for an opaque type named `constructor`, `toString` or `valueOf` | Reproduced. `createEnv` gives `bad-name` for the same input. The name is the host's, so it is not listed as a finding |
| 9.2: a variable named `__proto__` is lost | Not reproduced. It is declared, described, and `__proto__ + y` gives 3 |
| 10.1: an earlier tag test changes what a later `is` test narrows in TypeScript | Not reproduced. 30 programs, each with and without an earlier test: no difference between implementations and none from the order |
| 10.2, 10.3: Rust and TypeScript drop facts across `&&` and `\|\|` that Go keeps | Not reproduced. One program for each claim, and all three agree |
| 12.2: binding a polymorphic host signature differs three ways | Not run |
| 13.1: Rust charges the units of `catch (err)` in two parts | `read`: two calls at `rust/src/eval/mod.rs` 3359-3370. It shows only in the units of a limit failure, which are not fixed (`03-host.md` 3.6.1) |
| 13.2: an ill-formed host map key enters a run | Part reproduced in TypeScript: `m.keys()` returns the lone surrogate. Its length is 1, not 0 as claimed. Go was not run |
| 14.1: a nested template in a text block's interpolation | Not reproduced. The raw string form is finding 20 |

The Gemini audit's own findings 1 and 2 are the ruling R324. Findings 13 and 14
of this report carry what was measured of them.

## 9. What held

The Claude audit also reported these attack lines as holding. All are `agent`.

- **Soundness.** No checked program failed in a way the checker promises it
  cannot, across narrowing through shadowing, block consts, `match`, `try`,
  `filter`, `find` and `reduce` seeds; annotations against `any`; 96 host-fact
  programs; 83 function-parameter programs; recursive named types built to
  poison a Fits cache; and 56 entry-point cases.
- **Agreement on values.** About 6,800 cases with no difference: number format,
  parse, rounding, modulo and `**`; Unicode strings, case mapping, sort and key
  order; JSON, time, base64 and math; `__proto__` and `constructor` as keys.
- **Malformed input.** 7,949 mangled sources, 2,250 templates and 1,725 format
  cases: no panic, abort or uncaught exception, and the same diagnostics.
- **The host boundary.** In Go, 6,240 pooled concurrent runs under `-race` kept
  results and inputs intact, and no host slice or map changed. In TypeScript,
  about 30 hostile host values leaked no prototype, inherited or non-enumerable
  property. Rust forbids unsafe code and presents a `HashMap` in a fixed order.
- **Limits.** Depth holds for nested maps, lists, `try`, `if` blocks and unary
  chains inside a recursive lambda. A value nested 300,000 deep builds,
  compares, renders and drops in all three. The counters saturate. Limit
  validation rejects bad values. Entry-point arguments are metered. No cache
  grows across runs.

Not tested by either audit: the REPL and the testing runner of F9.

## 10. Questions for the owner

These were open when the report was written, and the report settled none of
them. Each now has an outcome, marked **Outcome**. The rulings named are
build rulings, made with the fixes under the rule of issue #756: where a
choice has a tradeoff, the fix refuses the edge case cleanly. None carries a
"settled by the owner" line.

1. **A budget for the check.** Findings 4 to 8 share one cause: the check's work
   and memory are bounded only by two narrow limits. A limit on the total work
   of a check, or on the total size of the types it builds, would be a new rule
   in `spec/core/05-types.md` 20 and a new decision.
   **Outcome:** no limit on total work. The check has a deadline and a
   cancellation signal (R423, 20.8), off by default; long text counts toward
   the size of a type (R422); and the shapes found were made fast. Shapes
   still over budget are in #767, where a limit is one of the choices.
2. **R324.** The owner accepted on 2026-11-25 that the JSON text and the decode
   stay unmetered. Finding 14 shows the CLI and the web service write such a
   value by default, and finding 13 shows a decode inside a run. Does the ruling
   stand as it is, or do the writer and the decode get a size cap?
   **Outcome:** they get one. R419 reverses R324 for the JSON text, the
   decode and what `eval` writes, and R420 charges a Go argument copy to the
   run (#761).
3. **Recursive types.** Findings 1, 18 and 19 are in F17's rules for a
   reference: a union whose variants give one field a reference and a record, a
   reference whose unfolding is `any`, and Unite. Each needs a rule or a ruling
   before a fix can be the same in three implementations.
   **Outcome:** R412 and R413 make the first two `circular-type`, and R414
   gives Unite's rule (#760).
