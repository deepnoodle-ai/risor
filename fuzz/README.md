# The fuzzers

This directory holds three fuzzers of Risor v3, in one command.

- The **differential** fuzzer makes programs, runs each one in every
  implementation, and reports each difference.
- The **soundness** fuzzer (`-sound`) tests the promise of the checker,
  `spec/core/05-types.md` 18.4, in each implementation on its own.
- The **cost** fuzzer (`-cost`) measures the time and memory each
  implementation spends on each case, one case in one process, and reports a
  case that is too costly. Its generator of scaled shapes makes small sources
  that cost a lot. It compares outcomes too.

The language promises exact agreement. Two implementations give the same value,
or the same failure with the same code, span, class and message. They charge the
same steps and allocation units, so a run reaches a limit at the same point
everywhere. The fuzzer tests that promise on programs that no one wrote by hand.

It is its own Go module, with no dependency outside the standard library and
none on any implementation. It is not in `go.work`. Run Go here with
`GOWORK=off`.

## How it works

1. **Generate.** For each round, the generator makes a case file of `03-host.md`
   3.10, with no `expect`. Each case has a program and an environment: `env`,
   `vars`, and sometimes an opaque type with stubbed methods, stubbed host
   functions, and small limits. The seed, the round and the case's index fix
   every choice, so a run can be repeated.
2. **Run.** Each implementation runs the file through its `outcome` command
   (`suite/README.md`). Each command writes one JSON line for each case.
3. **Compare.** The lines for one case are compared as `suite/README.md` says:
   equal apart from the spelling of a number, across every field written on the
   line. That covers `description`, `type`, `sites` (in order, with their
   spans), `phase`, `value`, `large`, every diagnostic and its fields (`code`, `span`,
   `class`, `message`, `path`, `trace`, and any extra field), `steps`, `units`,
   `analysis`, conform fields (including `conforms`, `path`, `message`, `agree`
   and full `failures` lists), render fields (`line`, `detail`, `json`), runner
   fields (`invalid`, `verdicts`, `report`, `text`), tools fields (`formatted`,
   `completion`, `hover`), and any other top-level field. Numbers compare as
   doubles, so `2` and `2.0` agree. For a run failure of class `limit`, only the
   fixed fields (`code`, `class`, `message`) are compared: `span`, `trace`,
   `steps` and `units` are not fixed (`03-host.md` 3.6.1, 3.6.3;
   `f08-errors.md` 8). A `declare` failure is compared by the set of its
   codes, not by their count or messages: for an environment with several
   bad types, `03-host.md` 3.3.4 lets an implementation report one
   `bad-type` for each component or one for each named type. A line with `"large": true` (a value too large to
   write, `suite/README.md`) agrees only with another such line. A field
   whose value is longer than 64 KB written in a canonical form (a large
   value, or the sites and the analysis of a large program) is not decoded
   but kept as a digest of that form: numbers as the doubles they read as,
   strings as their decoded text, objects as sets of keys. So every spelling
   of one value (`2` and `2.0`, `a` and `\u0061`, keys in any order) falls on
   the same side of 64 KB and has the same digest. A long `type` is
   first checked as a string and long `sites` as an array, so a digest hides
   no field of the wrong kind, and two long types compare by their digests. The soundness judge
   cannot read a digest, and is undecided on a value, a type or sites kept
   so. A crash, a timeout, a run past the memory guard or the output guard,
   a status other than 0 and a missing line are differences too.
4. **Shrink.** Each difference is made smaller while it stays the same
   difference, and written to `findings/`.

Each implementation compiles a case with the type check. A share of cases, 20%
by default, carries `"check": false` and is compiled with the static rules
alone, so that the unchecked path is compared too. A variable is declared with
the type of its value most often; sometimes `any`; sometimes a wider type (a
field made optional, `| null` added, an open record); and sometimes a type the
value does not conform to, with `"precondition": false`. About one case in
twelve removes one or two library entries with the field `removed` (`03-host.md`
3.3.1 item 6), and its program may still call them.

The generator has three modes, mixed by weight:

| Mode | What it makes | For |
| --- | --- | --- |
| typed | Programs that are well formed and mostly well kinded. The generator tracks a rough kind for each subexpression. | Values, deep evaluation and exact counts |
| loose | Any tree the grammar allows, kinds mostly ignored, with breaks of the static rules and bad declarations | Run failures of every code, `check` and `declare` |
| mangled | A program with a token deleted, doubled, swapped or replaced, a character changed, the text cut short, a byte order mark, deep nesting, or a comment | The lexer and the first `parse` diagnostic |

It also writes the string forms of package F3 (`spec/packages/f03-strings.md`):
raw strings `r"..."` and `r'...'`, text blocks and raw text blocks, with several
closing indentations. They stand as string operands, map keys, keys of map
patterns and literals of `match` arms, and inside the interpolations of
templates and text blocks, nested. The mangled mode adds their broken forms:
text on the opening or closing line, bad indentation, a missing close, `r'''`, a
raw string cut short, and line ends written CR or CR LF. `-nof3` leaves the
package out.

It also writes the forms of packages F4 and F5
(`spec/packages/f04-conversion.md`, `spec/packages/f05-unions.md`):

- `x as T` and `x is T`, with program types: the primitive types, literal sets,
  lists, exact and open records, `map<T>`, nullable types, tagged unions of
  records and unions with no tag, and named types;
- named types declared by the case field `types` (a union `Shape`, a record
  `Item`, a list `Items`), and, in loose cases, declarations that fail;
- variables whose declared type is a tagged union, nullable at times, with a
  value that conforms;
- tests of a tag with `==`, `!=`, `in`, `not in` and `match` that narrow a union
  and read a field of the variant; `v is T ? e : d`, where `e` uses `v` as `T`,
  and two tests of `is` joined by `||`;
- a map literal against a union, as the expected result (`returns`) and as the
  subject of `as`;
- in the mangled mode, their broken forms: an operator after a program type, a
  `!` operand, a word that is no type, a key twice, an unclosed type, records
  with no tag. `-nof4` leaves both packages out.

And the forms of packages F6 and F7 (`spec/packages/f06-groups.md`,
`spec/packages/f07-queries.md`), from their records in
`suite/library-groups.json` and `suite/library-queries.json`:

- the groups `json`, `time`, `math` and `base64`, turned on by the case field
  `groups` in about one case in three: calls of their functions with valid and
  invalid text, and the constants `math.pi` and `math.e`. The correctly rounded
  functions of F13 are not generated. Loose cases call a group that is off, name
  a group that does not exist, and declare a variable named like a group that is
  on;
- the projection `xs[*]`, `xs[*].f` and `xs?.[*]`;
- the six methods `minBy`, `maxBy`, `uniqueBy`, `indexBy`, `countBy` and
  `mapValues`, and `sortBy` with a direction.

And the forms of package F17, step E0 (`spec/packages/f17-recursion.md`):

- guards on `match` arms, `1 if (c) => e` and `_ if (c) => e`: on some arms of
  about one `match` in three, a guarded `_` before the last plain `_`, and in a
  typed program a plain arm after a guarded one that lists its literals again;
  loose programs put a guarded arm after a plain `_`;
- calls of `walk`: a walk bounded by its depth parameter, `(n, k) => k < K ?
  [...] : null`, that visits at most 15 nodes; a walk of `any` data by a field
  of each node or by the node; and in loose programs a wrong count, a value at
  `children`, a lambda at `root`, a callback with three parameters, a result of
  any kind, and a walk with no bound.

`-nof17` leaves the package out.

And the forms of package F16, slice D1 (`spec/packages/f16-entry-points.md`):

- annotations on the parameters and the result of about one `const`-bound
  lambda in three, on the parameters and the result of about one callback in
  five, and on about one value `const` line in six. In a typed program an
  annotation is the generator's own type of the value: `int`, `float`,
  `string`, `bool`, `null`, `any`, an opaque type, a list, or an open record
  `{a: T, ...}`; so most fit. In a loose program one in four is another type,
  or a name no type has, so the checker's mismatches are tried too;
- type lines, `type Tl0 = T;`: about one record annotation in three is
  written as a type line and named.

`-nof16` leaves the package out.

And the function parameters of package F17, step E3
(`spec/packages/f17-recursion.md` 13), in about one `const` line in fourteen:
a block with a typed lambda that takes a function and a call of it. The lambda
calls its function parameter, gives it to `map`, `filter`, `reduce` or
`sortBy`, calls it in a lambda it gives to `map`, or gives it on to another
such lambda. The call gives a lambda written there, the name of a
`const`-bound lambda that fits, or a lambda that calls the helper again, as
`apply(y => apply(z => z, y + 10), 1)`. A loose program breaks one static
rule in three: the function type left out, a value at the function parameter,
the parameter read as a value, a call with another count, or the lambda given
to `map`. `-noe3` leaves the forms out, and `-nof16` does too.

And the recursive named types of package F17, step E2
(`spec/packages/f17-recursion.md` 12), in about one `const` line in twelve:
type lines that name themselves and one another, values of those types, field
reads, joins of two names with one structure, `as` and `is`, and typed
recursive lambdas that walk the data. A loose program also writes a cycle with
no guard, a reference beside a type of its kind, a wrong field, or a value
that does not fit. `-noe2` leaves the forms out, and `-nof16` does too.

And the `export const` entry points and Call stage of package F16, slice D2
(`spec/packages/f16-entry-points.md` 12), in about one case in ten: an exported
`const`-bound lambda with zero to two typed parameters (including single record
parameters and optional defaults), with or without a result expression, called
positionally (`args`) or by record (`input`), with optional `entryReturns`. A
loose program also writes `bad-export` forms, unknown entry names, wrong
arities, and non-conforming arguments. `-nod2` leaves the forms out, and
`-nof16` does too.

The generator reaches all of Core: every operator and precedence level, `const`
lines with patterns and defaults, lambdas and calls, `if`, `match`, blocks,
`try`, `catch` and `fail`, nested templates, list and map literals with spreads
and computed keys, chains with `?.` and indexes, `in` and `not in`, and calls of
every entry of `suite/library.json`. It reads the entries, their parameters,
callbacks and types from that file.

A share of cases gets a small step, unit or depth limit. At most one of the step
limit and the unit limit is small in one case, so that a finding points at one
count.

About one case in fifty has its result wrapped in a flat chain: links that
open no level of nesting, so their length must cost an implementation no
stack (`spec/core/01-language.md` 13.2 item 6). The links are calls of `map`,
each on the chain before it or on a projection `[*]` of it (a call on a
projection counts two links, the call and the `Each`), and then a run of `as
any`; or `as any` alone, which also counts the level-6 run of the value it
wraps. A chain has at most 256 links (13.3), so most flat chains have 128 to
256, and about one in six of those has 256. One flat chain in twenty has 257
links, just over the limit, so the implementations are compared on the
refusal, `nesting-exceeded` at link 257 (a mangled case whose text has
another parse error reports that error instead); and one in twenty has 1,000 to
20,000, which the parser and the count must read with no cost to the stack
before they refuse it (13.3 item 8). An implementation that overflows its
stack on one gives no outcome, which is a finding. `-flat P` sets the share.

## Running it

From this directory:

```
GOWORK=off go run ./cmd/fuzz -seed 1 -cases 500 -rounds 40
```

This makes 40 case files of 500 cases each. It builds the Go and Rust `outcome`
programs once, then runs the built programs. TypeScript runs with `node
scripts/outcome.ts`. Each command runs in its own directory.

At the end it prints, for each mode and implementation, the share of cases that
gave a value, a run failure, a check failure, a parse failure and a declare
failure. Then it lists each distinct difference with its count, and the totals.
The status is 1 when there was any finding, else 0.

| Flag | Meaning |
| --- | --- |
| `-seed N` | The seed. The same seed and flags give the same cases, byte for byte |
| `-cases K`, `-rounds R` | Cases in a round, and rounds |
| `-impls go,ts,rust` | The implementations to compare |
| `-typed`, `-loose`, `-mangled` | The weight of each mode: 5, 3 and 2 by default |
| `-limits P` | The percent of cases with a small limit, 25 by default; -1 for none |
| `-nocheck P` | The percent of cases with `"check": false`, 20 by default; -1 for none |
| `-flat P` | The percent of cases whose result is wrapped in a flat chain, 2 by default; -1 for none |
| `-sound` | The soundness mode (below). `-cases` is then programs a round |
| `-nof3` | Leave out the string forms of package F3 |
| `-nof4` | Leave out the forms of packages F4 and F5 |
| `-nof6`, `-nof7` | Leave out the opt-in groups of F6, or the projection and methods of F7 |
| `-nof17` | Leave out the guards and the calls of `walk` of F17 |
| `-nof16` | Leave out the type lines and annotations of F16 |
| `-noe1`, `-noe2`, `-noe3` | Leave out the typed recursive lambdas of F17's step E1, the recursive type lines of its step E2, or the function parameters of its step E3 |
| `-nod2` | Leave out the `export const` entry points and Call stage of F16's slice D2 |
| `-known=false` | Report the known differences (packages offered) as findings too |
| `-exclude a,b` | Library entries not to call |
| `-cmd name=command` | The `outcome` command of an implementation. The file is added at the end |
| `-build name=command` | A command run once before the first file |
| `-nobuild` | Build nothing. Go runs with `go run`, unless `-cmd go=` names a program; Rust runs the program built before. The cost mode builds Go even so (below) |
| `-timeout D` | The time one command may take on one file, 60s by default |
| `-maxrss MB` | The memory guard of every run of an `outcome` command: a run whose resident memory passes it is stopped, and counts as `fail:memory`. 2048 by default; 0 for none |
| `-for D` | Start no round (in the cost mode, no batch) after this long; 0, the default, for no limit |
| `-scaled P` | The percent of cases made by the generator of scaled shapes (below). By default 100 in the cost mode and 0 otherwise |
| `-families a,b` | The families of scaled shapes to draw from; all by default |
| `-cost` | The cost mode (below) |
| `-noshrink`, `-max N` | Do not shrink; write at most N findings for each distinct difference |
| `-noprobe` | Do not probe which library entries each implementation has |
| `-emit DIR` | Write the case files to DIR and run nothing |
| `-replay FILE` | Run one finding, or one case file, and print each line |
| `-case R:I` | Make and run only case I of round R |
| `-v` | Print each round, and the count of outcomes by code |

Before the first round the fuzzer runs the cases of `library.json` in each
implementation. An entry that one implementation reports it does not have
(`undefined-function`, or a method the receiver's kind lacks) is left out of
generation, and the fuzzer says so. A difference of that kind found later is
counted apart, not as a finding.

The implementations may offer different packages (`03-host.md` 3.11), and the
`outcome` command cannot turn a package off. A package gives some texts that
Core rejects a meaning, or a targeted parse code of its own. A difference that
comes only from that is counted apart, by name, so that anything new stands out.
Every implementation offers F1 to F8, and some offer more. The generator writes
forms that every implementation offers, the guards, `walk`, typed recursive
lambdas and function parameters of F17 and the annotations of F16 among them.
No difference is known (`cmd/fuzz/known.go`): every one is a finding. With F8 a parse or check diagnostic carries a message, and a run
diagnostic a trace; each is compared among the implementations that write it
(`spec/packages/f08-errors.md` 8).

If a build fails and a program built before exists, the fuzzer says so and runs
the old program.

## The soundness mode

```
GOWORK=off go run ./cmd/fuzz -sound -seed 1 -cases 300 -rounds 40
```

Each program has an environment of declared types, made at random: the primitive
types, literal sets, `| null`, lists, records with optional fields, open
records, `map<T>`, `any` at the top and at depth, tagged unions (F5), named
types (F4), and an opaque type. For each program there are five value sets, each
of which conforms to the declared types (18.1, and for a union `f05-unions.md`
7.1). They favour the edges: null where the type allows it, optional keys
absent, the empty list, map and string, zero, `false`, the ends of the whole
range, extra keys on an open record. Host functions and methods are stubbed,
with results that conform to their result types; those that can fail are marked
`!`.

Half of the programs are careful: they use a value only as its type allows. The
other half are careless: they use an `any` value, a nullable value, an optional
field, one of several kinds or one variant of a union as if it were known. Both
write `x as T` (a `value` site), `x is T ? e : d` (a fact that narrows), and
tests of a union's tag (facts that narrow to variants). The checker decides
which programs check clean. A clean program is run on each value set, and the
fuzzer decides from the outcome line alone whether the promise holds:

| Outcome | Holds when |
| --- | --- |
| `null-operand`, `wrong-kind`, `missing-field` | At a `dynamic` site (promise 1) |
| `index-range`, `divide-by-zero` | At an `index` or a `divide` site (promise 2) |
| `invalid-argument`, `failed` | At a `value` site (promise 2) |
| `not-conforming` (a failed `as`) | At the `value` site of that `as` (promise 2) |
| `function-error` | At a `host` site (promise 2) |
| `number-range`, a limit, `function-panic` | Always (promise 3) |
| Any other run code | Never: the values conform, so nothing else can fail |
| A value | It conforms to the reported `type` (promise 4); for a union, by its tag first |

"At a site" is 18.3: a site of that class on the failing node, or on its
operand, receiver, index or argument; for a pattern, on its key or name or on
the value bound. The fuzzer knows the span of every node of the program it
printed, and compares spans: no two nodes of a Core program that could differ in
the answer share one span. It also reports a failure at a site whose `class` in
the line is not the site's class. A failure whose span is no node of the program
is counted as undecided.

At the end it prints, for each implementation, how many programs checked clean
(careful and careless apart), the sites of each class those programs recorded,
and the outcomes of their runs. Each violation is shrunk, with every value still
conforming to its type, and written to `findings/sound-<seed>-<n>.json`. A
violation that every implementation shares points at the chapter or at this
fuzzer; a violation in one implementation points at that implementation. The
summary keeps the two apart.

## The cost mode

```
GOWORK=off go run ./cmd/fuzz -cost -seed 1 -cases 100 -rounds 20 -for 10m
```

The differential mode compares outcomes and never looks at what a case cost.
A case can agree everywhere and still take seconds or gigabytes: a small
source the checker spends quadratic time on, or a cheap run whose value is
huge. The cost mode measures that.

For each case and each implementation it records the wall time and the peak
resident memory of the process (from the child's resource usage), net of what
the implementation spends on a trivial case, which it measures at start-up as
the median of five runs. That baseline is node's start for TypeScript, so the
budget is the same for every implementation and nothing is hard-coded. It also
records the size of the source and the steps and units the outcome reports.

A case is a finding when, after it is measured again (below):

| Rule | When | Default |
| --- | --- | --- |
| `budget:time`, `budget:memory` | An implementation passes the budget | 1 s and 300 MB (`-budget`, `-budgetmem`) |
| `ratio:time`, `ratio:memory` | An implementation spends far more than the cheapest that completed on the same case, above a floor that keeps noise out | 20 times (`-ratio`), above 500 ms and 200 MB (`-floor`, `-floormem`) |
| `charge:time`, `charge:memory` | The cost is far out of line with the work the case asks for: its code points, the bytes of its host values, and the steps and units of its run. Seconds of time for a few thousand steps and a small source | 5 µs and 4 KB a unit of work (`-rate`, `-memrate`), above the floors |
| `budget:output` | An implementation wrote more than the output cap, and was stopped | 256 MB |

The outcomes are compared as in the differential mode, among the
implementations no guard stopped; a difference is a finding too. It is
shrunk over the same implementations: each candidate runs in them only, and
is signed over them. The case left is then run once in every
implementation, under the guards of the differential mode (`-timeout`,
`-maxrss`), so the file holds a line of each, and its field `compared` names
the implementations the difference is over.

**One case in one process.** Most cases are cheap, and node takes a tenth of a
second to start, so the cases are first run in batches of `-costbatch` (50).
A batch that stays under the screen, half the least threshold of any rule,
clears every case in it: a case alone costs no more than the batch it is in.
A batch over the screen is stopped and split in two, down to single cases,
which are measured alone; when one implementation is over the screen alone,
the others are measured alone too, so the ratio rule compares numbers of one
case. So every number in a finding belongs to one case in one process. Runs
alone go one at a time, so a heavy run shares neither its numbers nor the
machine's memory with another heavy run. A number within twice its limit is
measured twice more, and the least of the three is kept: a number noise can
explain does not make a finding.

**Guards.** Every run of an `outcome` command, in every mode, has a time guard
and a memory guard (`-maxrss`): the fuzzer reads the child's resident memory
every 100 ms (`/proc` on Linux, `ps` on macOS) and stops it when it passes.
A run alone in the cost mode is stopped after `-costkill` (5 s); a batch, as
soon as it passes the screen. No guard of the cost mode is looser than
`-maxrss` or `-costkill`: the screen and every probe of shrinking are held
under both. A rule is judged on the numbers a run reached, and a run a
guard stopped reached at least them: so a stop breaks a rule only when its
numbers are past the rule's threshold, and a stop by a guard set below the
threshold (by `-costkill` or `-maxrss`) decides nothing. A stopped run is
charged the most work its case could do (its step and allocation limits),
since its own steps are unknown. A run a guard stopped, or one that crashed,
is not the reference of a ratio rule; with no other implementation that
completed, the ratio rule is undecided. A run's standard output is capped at
256 MB.

The guards watch the process the fuzzer starts, so the cost mode needs an
`outcome` command that is the program itself. It builds the Go program even
with `-nobuild`, and refuses a command run through a launcher (`go run`,
`cargo run`, `npx`).

**Shrinking.** A finding is shrunk while it still breaks its rule in the same
implementation. A scaled case is shrunk by its sizes: each part it can do
without is left out, and each size is searched on a log scale to within a
fifth, in at most 24 tests, each stopped as soon as it is surely over (at the
budget plus the start, for `budget:time`). A probe is over only on the
numbers it reached, as above: a probe stopped by a guard that `-costkill` or
`-maxrss` held under the rule's threshold is not over, nor is a probe of a
ratio rule with no reference. Each size
is then kept a fourth above the least size that was over, so that the case
is still over when it is measured again. A part's choices hang on its own
seed, so a case without one of its parts is the same program with less in
it. A case whose source is then under 4,096 code points is shrunk further by
its text or tree, as in the differential mode; when no smaller text keeps
the finding, the case keeps its shape. At most `-max` findings of each kind
are shrunk and written.

**Flags of the cost mode.**

| Flag | Meaning |
| --- | --- |
| `-budget D`, `-budgetmem MB` | The budget of one case, net of the trivial case: 1s and 300 |
| `-ratio X`, `-floor D`, `-floormem MB` | The ratio rule: 20, above 500ms and 200 |
| `-rate D`, `-memrate B` | The charge rule: the time and memory allowed for a unit of work, 5µs and 4096. Its floors are `-floor` and `-floormem` |
| `-costkill D` | The time guard of one case alone, 5s |
| `-costbatch N` | Cases in a batch of the screen, 50; 1 runs every case alone |
| `-costlog FILE` | Write each case's numbers to FILE, one JSON line a case. A number with `"alone": false` is its batch's, an upper bound. A failed write or close of FILE makes the status 2 |

At the end it prints the baseline, the count of cases, for each
implementation the cases measured alone and the five costliest, each distinct
finding with its count (by its rule, the implementations and the families of
the case as generated), and the findings written, grouped by the shape left
after shrinking, where composed shapes with one cause meet. The status is 1
when there was any finding.

### Scaled shapes

The generator of scaled shapes makes the kinds of program that the review of
#752 found by hand: small sources that took seconds or gigabytes, and cheap
runs whose values were huge. A case is one part (six in ten), two or three.
Each part is a family with one or more sizes and its own random choices, and a
later part may take the value of an earlier one as its operand, so the
families compose: a spine whose operands are a shared record, a list of
references to a long string, a union whose arms read a doubled value. The
families:

| Family | Sizes | What it makes |
| --- | --- | --- |
| `spine` | terms, 4 to 32,000 | An operator spine: `&&`, `\|\|`, `??`, `? :`, a mix of `&&` and `\|\|`, or a chain of `is`. The operands are string, number, record (`{a7: 1}`, so a join of all of them has thousands of optional keys), tagged record, list, `null`, member reads, an earlier part's value, or tests: `c`, `m.a7 != null`, `m.a7 == null`, `v is {tag: "t7"}`, `w != "a7"`, `y is "a7"`. A `??` or `\|\|` spine starts at a nullable variable of the operands' type. `{a7: 1}` and the `is` test of a record are drawn three times as often as the other operands. Past 256 links the spine is `const` lines of at most 256 links, each starting at the line before (for `? :`, ending at the line after), so the checker still joins every term |
| `literal` | items, 4 to 60,000 | A large literal or a long form of many parts: a list, a map, a map of spreads or of computed keys (at most 32, spaced evenly among n entries), a `match` of n arms on a string or a number, an `if` chain (past 256 links, `const` lines), n `const` lines, a template, a test of `in` |
| `union` | variants, 2 to 4,000 | Tagged unions of at most 256 variants each, the n variants split evenly among them, each declared by a type line or the case field `types`, whose variants share a field, have one each, or give the field four kinds; narrowed by an exhaustive `match`, a `match` with `_`, an `if` chain of tag tests, a test of `\|\|`, a chain of `!=` joined by `&&`, an `if` chain of `is`, or `in`, then a field read; with more than one union, a list of the narrowed values |
| `doubling` | depth 2 to 30, uses 1 to 2,000, leaf 1 to 65,536 | A record or list type built by doubling (`const a1 = {l: a0, r: a0}`), with leaves of several kinds, a long string among them, and then joined (`c ? a : b`), listed, tested with `is`, spread, given to `as`, compared with `==` against a twin, printed in a diagnostic, read down in a template, given to `string`, `json.stringify` or `fail`, or made the result |
| `chain` | links, 16 to 200,000 | Chains of member reads or indexes, plain, `?.` or mixed, of at most 256 links each, the n links split evenly among them, each read from one variable under a fact about another value or about the chain itself; with more than one, a list of them |
| `rectype` | variants or types 2 to 400, depth 1 to 120 | Recursive types: a union whose variants (at most 256) give one field different types (a reference, a list of it, a type of another kind; or a record or a map beside the reference, which is `circular-type`); a recursive type with `any` inside; n recursive types of one shape under `is` and `\|\|` and joined; a cycle of n types; a JSON-like type. A host value nested to the depth is read with `as`, `is`, a typed recursive lambda, `match`, or joined. Tests of `\|\|` and joins of `? :` past 256 links are `const` lines |
| `longstr` | length 16 to 262,144, references 2 to 20,000 | One long string, of ASCII, two-byte or astral characters, written as a literal, made with `repeat`, or given as host data, referenced many times: in a list, through `join`, `repeat`, `split`, `replaceAll`, `startsWith`, `indexOf`, `sort`, `unique`, `groupBy`, `json.stringify`, in templates and `+` (past 256 links, `const` lines), as a map key, compared by `==` with an equal string built apart, in `in`, against a literal arm of `match` |
| `shared` | depth 4 to 40, leaf 1 to 4,096 | A value built by doubling, by `const` lines or at run time by a typed callback of `reduce`, made the result, the data of `fail`, caught as an error, a field of the result, or the subject of `json.stringify`, `string` or a template, so that what writes the result is measured |

**Sizes.** Each size is drawn from its range on a log scale bent toward the
low end (the uniform draw is raised to the power 1.5), so most cases are cheap
and some are near the top: about half the sources are under 2,000 code
points, and one in ten is over 100,000. The sizes are not tuned to the shapes
known to be slow. After the draw, the largest size is halved until the source
fits the source limit of 1,048,576 code points and the host values a
mebibyte.

**Fixed limits.** The language fixes three counts: a chain has at most 256
links (`spec/core/01-language.md` 13.3), a tagged union at most 256 variants
(`spec/packages/f05-unions.md` 2.6), and a map literal at most 32 entries that
are a spread or a computed key (`spec/core/05-types.md` 20.9). A part keeps
inside them, and a large size grows what the language does not limit: `const`
lines, lists, map entries, arms, separate chains and separate unions. So the
cost of a case near the top of its sizes is the cost the limits allow, not a
refusal. One part in twenty that has such a form, fixed by the part's seed,
puts one of them just over its limit: a chain of 257 links, a union of 257
variants, or a map literal of 33 merges. The implementations are then
compared on the refusal (`nesting-exceeded`, `check-limit` or `bad-type`).
Its description ends in `over`, so its findings are counted apart.

Other fields of a scaled case: one in four has the case field `jsonLimit`
(`spec/packages/f06-groups.md` 11.2 item 6), from 0 to 5,000,000 units, so the
`outcome` command writes `"large": true` at several sizes; one in ten has a
small step or unit limit; and `-nocheck` applies. The result field
`jsonFails` is part of an expectation, which the `outcome` command ignores,
so the fuzzer does not write it. A case remembers its shape, and its source
is built from it, so that shrinking can change a size and build it again.

**Switches.** The package switches and the entries left out reach scaled
cases. A family that needs what they leave out is not drawn: `union` under
`-nof4`, `rectype` under `-nof4`, `-nof16` or `-noe2`, and `longstr` when
`repeat` is left out. Within a family, a choice that needs it is not drawn:
`is` and `as` under `-nof4`, a type line under `-nof16` (a union is then
declared by `types`), a typed `reduce` callback under `-nof16`, the typed
recursive `walk` of `rectype` under `-noe1`, `json.stringify` and the case field `jsonLimit` under `-nof6`,
and a call of an entry left out by `-exclude` or by the probe. A family named
by `-families` that needs what is left out is an error at the start, and so
is a run with no family left. With nothing left out, a seed makes the same
cases as before.

## Reading a finding

A finding is `findings/<seed>-<n>.json`. The directory is ignored by git.

| Field | Holds |
| --- | --- |
| `seed`, `round`, `index`, `mode` | Where the case came from |
| `difference` | For each pair of implementations, the first field where their lines differ, or nothing when they agree |
| `case` | The shrunk case, as a case of a case file |
| `lines` | Each implementation's line for the shrunk case, or `{"failure": ...}` |
| `original` | The case as it was generated |

The fields of a difference are `phase`, `large`, `value`,
`diagnostics.count`, `diagnostics.code`, `diagnostics.span`,
`diagnostics.class`, `diagnostics.message`, `steps` and `units`. A failure is
`fail:status`, `fail:timeout`, `fail:memory`, `fail:output`, `fail:missing
line` or `fail:bad-line`.

The one-line summary names the file, the mode, the start of the program, and
what each implementation gave: `value`, or the phase and the code.

A finding of the cost mode is `findings/cost-<seed>-<round>-<index>.json`
(`-outcome.json` for a difference of outcomes, which reads as above):

| Field | Holds |
| --- | --- |
| `finding` | The worst rule the case broke, as generated: the rule, the implementation, the number and its limit, as `budget:time rust 5.00s > 1.00s` |
| `rules`, `confirmed` | Every rule the shrunk case breaks when it is measured again, and whether the worst one is among them |
| `shape`, `source_size` | The shrunk case's families, choices and sizes, and its code points |
| `cost` | For each implementation, the shrunk case measured alone: `ms` and `mb` net of the baseline, `killed` when a guard stopped it, the outcome, `steps` and `units` |
| `original_shape`, `original_source_size`, `original_rules`, `original_cost` | The same for the case as generated |
| `baseline` | Each implementation's time and memory on a trivial case |
| `lines` | Each implementation's line for the shrunk case; a line over 2,000 bytes as `{"cut": text}`, its first 2,000 bytes |
| `case` | The shrunk case, as a case of a case file |
| `original` | The case as generated, which may be a mebibyte |

The one-line summary names the file, the worst rule and the shrunk shape.
`-replay` runs the shrunk case of a finding, or the case as generated when
`confirmed` is false, and prints each implementation's time and peak memory
(not net of the baseline).

## Replaying

To run a finding again in every implementation:

```
GOWORK=off go run ./cmd/fuzz -replay findings/7-3.json
```

To make one generated case again, give the seed and the mode weights of the
first run, and the round and index of the finding:

```
GOWORK=off go run ./cmd/fuzz -seed 7 -case 19:354
```

The library entries left out change what is generated. A replay by seed needs
the same `-exclude` list, and the same probe result: the fuzzer prints the
entries the probe left out.

## Tests

```
GOWORK=off go test ./...
```

The tests cover the printer (hand-made trees, 20,000 random trees read back by a
small parser written from the grammar, and the spans of nodes), the comparer on
canned lines (`large`, `declare` codes and digests of long fields among them),
the reducer on a fake difference, the reducer by sizes, that one seed gives
one file, that every family of scaled shapes builds at both ends of its sizes
within the source limit, that generated chains, unions and map literals keep
inside the fixed limits but for the share just over them (counted in the tree
of a differential case and in the text of a scaled case), type text read and
printed and the conformance of values (18.1), that every value set conforms,
the judge of the promise on canned lines, the rules of the cost mode on canned
numbers, and the time and memory guards on a child that sleeps or takes
memory.

## Campaign records

- [CAMPAIGN.md](CAMPAIGN.md) — Pre-3.0 freeze differential and checker-soundness
  campaign (#703): 50,500 differential cases, 35,000 soundness programs
  (175,000 runs), full suite replay, and all 9 findings fixed.
- [CAMPAIGN.md, cost campaign](CAMPAIGN.md#cost-campaign-755) — the first
  cost-mode campaign (#755): 600 scaled cases, 37 findings, the join of record
  types and the narrowing of large unions among them.
