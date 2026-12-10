# AGENTS.md

This file provides guidance to coding agents when working with code in this
repository.

## This is Risor v3

`main` holds Risor v3, released as 3.0.0. Within 3.x, releases only add
(`docs/versioning.md`). Risor v2 is maintained on the `v2` branch.

v3 is a new language and a new code base. It is not a revision of v2.

**Status: Core and the follow-on packages F1 to F14 are built.** The design
is written. The specification is in `spec/`: Core in `spec/core/`, and one
chapter for each follow-on package in `spec/packages/`. The conformance suite
is in `suite/`. All three implementations pass Core with the type checker,
and offer the packages F1 to F14 in their fixed order (`spec/core/03-host.md`
3.11): Go in `go/`, TypeScript in `ts/` and Rust in `rust/`.
`experiments/v3/design/14-implementation-plan.md` is the plan: what Core is,
what follows it, and the order. Its section 5.3 orders the work after the
alpha as tracks A to F: Core amendments first, then annotations, recursion
and function parameters, entry points, and author feedback. Plans `17` to
`21` describe that work. Built so far, in all three implementations: the Core
amendments (track B); F17, including `match` guards, `walk`, typed
self-recursion, function parameters and recursive named types
(`spec/packages/f17-recursion.md`); F19
(`spec/packages/f19-author-feedback.md`); and F16 slices D1, D3 and D2,
including type annotations, `type` lines, descriptions and `export const` entry
points (`spec/packages/f16-entry-points.md`).

## What v3 is

Risor v3 is a small expression language that a host program embeds. A host
gives it data and gets a value back. Typical uses are a condition in a workflow
step, a template, a query over JSON, and a config file.

- **A specification, not one implementation.** The language is defined by a
  specification and a conformance suite of data files. There are three
  independent implementations: Go, Rust and TypeScript.
- **A program is `const` bindings followed by one expression.** There are no
  statements, no loops and no reassignment. `if`, `match` and `try` are
  expressions.
- **Values cannot be changed.** They are null, bool, number, string, list, map
  and opaque host values. Host data is read in place.
- **Checked before it runs.** A static checker is part of the language. A
  checked program cannot fail with an unknown name, a missing field, a null or
  a wrong kind.
- **Bounded.** Steps, allocation units, a deadline and a depth limit are part
  of the language. The counts are exact, so a program reaches a limit at the
  same point in every implementation.
- **No bytecode and no virtual machine.** The Go implementation compiles the
  AST to closures. `experiments/v3/README.md` has the measurement behind this.

```js
// Summarize a test run. `fetch` is data from the host.
const failed = fetch.tests.filter(t => t.status == "fail");
const rate = len(failed) / len(fetch.tests);
const verdict = if (!failed) { "pass" }
  else if (rate < 0.1) { "flaky" }
  else { "fail" };
{
  verdict,
  summary: `${len(failed)} of ${len(fetch.tests)} failed`,
  names: failed[*].name,
  slowest: failed.sortBy(t => t.ms, "desc").slice(0, 3)
    .map(({name, ms}) => `${name} ${ms}ms`),
  owner: try { fetch.owner as string } catch { "unknown" },
}
```

This is not v2 syntax. v2 has `let`, `function`, statements and loops.

## Goals

The project owner set these constraints. Every design choice is judged against
them.

| # | Constraint |
| --- | --- |
| C1 | The language is not tied to Go. There are three implementations: Go, Rust and TypeScript. |
| C2 | Least surprise, all else equal. |
| C3 | A preference for expressions over many statements. |
| C4 | Expressiveness and the author's experience must be high. A design that is safe but austere misses the goal. |
| C5 | Memory allocation and run duration can be controlled and limited. |
| C6 | Lean toward TypeScript's syntax, all else equal, without JavaScript's historical baggage. |
| C7 | Compatibility with expr and with Risor v1 and v2 carries little weight. A more robust v3 is worth a break. |

C1 has a consequence for all work: a rule that only Go can implement cheaply is
a defect in the design. Do not define behavior by what a Go standard library
function does.

### Scope and name (D59, D60)

The project keeps the name **Risor v3** (D60). Risor v3 is an embedded
expression language (D59, `experiments/v3/design/21-scope.md` 1): a file may
hold several named entry points, and a host calls one at a time. Nothing
outlives a run: no closure kept by the host, no event loop, no mutation, no
loops. Scripting stays on Risor v2. Every proposal must pass two tests:

- Does it make writing, checking or running an expression over host data
  better? If a host can do it, the host does it.
- Can a TypeScript programmer read it without an explanation?

## Where the design is

The design is in `experiments/v3/design/`. Read `00-overview.md` first.

| File | Subject |
| --- | --- |
| `00-overview.md` | Constraints, every decision (`D1` and up), the roadmap. **It is the authority: where another file disagrees, this file wins.** |
| `01-prior-art.md` | Other embedded languages and what to take from them |
| `02-language.md` | Grammar, node kinds, values, semantics, parse errors |
| `03-types.md` | Types, the checker, check errors |
| `04-runtime.md` | Evaluation, step and allocation costs, limits |
| `05-host-api.md` | The API a host uses, in each of the three languages; error codes; the CLI |
| `06-stdlib.md` | The library of functions and methods |
| `07` to `13` | One feature each: checked conversion (`as`, `is`), strings, tagged unions, errors, testing, config files, queries |
| `14-implementation-plan.md` | Core and the follow-on packages, the milestones, the rules of the work |
| `15-build-rulings.md` | Every ruling made while building: decisions taken, design rules changed, new rules |
| `17` to `20` | One feature each, from the review of issues #640, #641 and #644: entry points and annotations; recursion, function parameters and `match` guards; host calls and opaque values; feedback to authors |
| `21-scope.md` | The scope of v3 (settled, D59) and name (settled, D60), and sketches of the next expression features: `glob`, moving off expr |

A plan (`07` to `13`, `17` to `20`) is the authority for its feature. `02` to
`06` carry its rules and cite it. There is no `16`: regular expressions were
withdrawn (D52). Plans `17` to `20` describe changes the specification does
not have yet; each track of `14` 5.3 brings its part into `spec/` as it
lands.

## The specification, the suite and the implementations

| Path | Holds |
| --- | --- |
| `spec/core/` | The Core specification, five chapters: language, evaluation, host, library, types. Normative text only. |
| `spec/packages/` | One chapter for each follow-on package. A package only adds: its chapter is the home of its rules, and the Core chapters point to it. |
| `suite/` | Data every implementation shares: the library's records, the message templates, the case mapping, and case files in `suite/core-run/`, `suite/core-check/` and one directory for each package. `suite/README.md` lists them. `spec/core/03-host.md` 3.10 defines the case format. |
| `go/` | The Go implementation: the module `github.com/deepnoodle-ai/risor/go/v3`, with no external dependencies, `internal/`, `risortest/`, `risorcli/`, `cmd/outcome/` and the separate CLI module `github.com/deepnoodle-ai/risor/go/cmd/risor/v3` in `go/cmd/risor/`. Library release tags use `go/v3.x.y`; CLI release tags use `go/cmd/risor/v3.x.y`. |
| `ts/` | The TypeScript implementation. No run-time dependencies. |
| `rust/` | The Rust implementation. No library dependencies. |
| `fuzz/` | The fuzzers that compare the three implementations with one another and test the checker's promise. Its own Go module. |

- **The specification wins.** Where `spec/` and a design document `00` to `13`
  disagree, the specification is right and `15` records why.
- **An implementer of one language does not read another implementation's
  source.** The specification and the suite are the contract. This is how the
  project tests that the language is not tied to one platform (C1).
- **Behaviour that matters gets a suite case,** not only a unit test.
- **A case you believe is wrong is a question, not a case to skip or edit.**
- **Lexers and parsers are written by hand,** as Pratt parsers. No parser
  generator and no parsing library.

`experiments/v3/lab/` holds the small Go measurements that the documents cite.
`experiments/v3/spike/` and `bench/` are the first experiment: an evaluator
with no VM, measured against v2 and expr.

## Decisions

The project owner decides. Section 4 of the overview lists each decision and
its state: settled by the owner, or a recommendation that the owner has not
yet confirmed.

- Do not settle an open decision as a side effect of other work. Write to the
  recommendation, say that it is open, and put the question to the owner.
- Do not reverse a settled decision. If you find a reason to, state the reason
  and ask.
- When two documents disagree, do not pick one silently. Find which document
  owns the rule, fix the other, and report it.
- A new decision gets the next `D` number and a row in the overview.

## Editing the design documents

- **Keep the counts in step.** The documents state the number of node kinds,
  error codes, library entries and reserved words in several places. A change
  to one of them is a change to every file that states it. Search for the old
  number before you finish.
- **Say how you know.** The documents mark a claim as measured, as run
  (`ran`, with the tool and version), as inference, or as "from memory". Keep
  that practice. Do not state an untested claim about TypeScript, Rust or
  another language as fact.
- **Cite exactly.** A rule is cited by document and section (`02` 2.8), a
  decision by its number (`D47`, or `09-4` inside a plan).
- **Style.** Plain, exact English. Short sentences. Tables for rules. Prose
  wrapped at 80 columns.
- **This repository is public.** Cite only public repositories.

## Order of work

Section 5.2 of the overview has the full list, as it was planned before Core
was built. The work after the alpha is ordered in `14` section 5.3. In short,
the original order was:

1. The owner settles the decisions that are still open.
2. The conformance format and first cases; a Go lexer, parser and AST.
3. A Go reference evaluator with all limits and a core subset of the library.
4. A TypeScript lexer, parser and evaluator, written from the specification
   and the suite only.
5. A Rust lexer, parser and evaluator, the same way.
6. The checker in Go.
7. The full host binding and library in Go.
8. Acceptance: a real host ported to v3.
9. The checker and library in TypeScript and Rust; tools.

Steps 4 and 5 are early on purpose. They test C1 before the checker and the
library are built on rules that might not hold in three languages.

## Branches

| Branch | Holds |
| --- | --- |
| `main` | Risor v3. 3.x releases are cut from it. |
| `v2` | Risor v2. v2 releases are cut from it. |
| `v1` | Risor v1, kept for reference. |

- **v3 work lands on `main`.** Branch from `main` and open the pull request
  against `main`.
- **A fix for v2 goes to `v2`,** on a branch from `v2`, with `--base v2`. v2's
  rules (compatibility, resource limits, `make test`) are in the `AGENTS.md`
  on that branch.
- **Pull requests are squash-merged.** The title becomes the commit message.
- **Do not rebase or force-push `main` or `v2`.**

`.github/workflows/ci.yml` runs the three implementations and the fuzzer's own
tests on every push and pull request that touches Go code, `ts/`, `rust/`,
`fuzz/` or `suite/`.

## Go code

The Go implementation is the module in `go/`. It has no external dependencies
(D23). `go/cmd/risor/`, `fuzz/` and `experiments/v3/` are modules of their own;
`go/cmd/risor/` holds the CLI and its Wonton dependencies. There is no
`go.work`. Run these in `go/`:

```bash
go build ./...
go vet ./...
go test ./...            # includes the conformance suite in suite/
go generate ./internal/... # after a change to suite/library*.json, messages*.json or casemap.json
```

Run `go build ./...`, `go vet ./...` and `go test ./...` in `go/cmd/risor/`
for CLI changes.

Tests in `go/` use the standard library (`testing` and the zero-dependency
`internal/assert` helper). Do not add `require` directives to `go/go.mod`.

## Changelog

Pull requests do not edit `CHANGELOG.md`. Every PR edits the same `Unreleased`
section, so each merge makes the other open PRs conflict.

Instead, describe the user-visible change in the PR title and description.

## Releasing

v3 releases of the Go module are tagged `go/v3.x.y` on `main`: the Go module in
`go/` takes its versions from tags with that prefix (R200). **Never push a bare
`v3.*` tag.** With no `go.mod` at the root, Go lists such a tag as a broken
version of the old path `github.com/deepnoodle-ai/risor/v3`, and `go list -m
-versions` and `@latest` fail there. The GitHub release is made from the
`go/` tag and is the **only** release marked `Latest`: `homebrew-core`'s
`risor` formula tracks GitHub's `Latest` release (`strategy :github_latest`)
to auto-bump from `go/v3.x.y`. Always create `npm-v*`, `rust-v*`, and `v2.*`
GitHub releases with `--latest=false` (as `.github/workflows/release-npm.yml`
does) so they do not displace `go/v3.x.y`.

CLI releases (`module github.com/deepnoodle-ai/risor/go/cmd/risor/v3` in
`go/cmd/risor/`) are tagged `go/cmd/risor/v3.x.y`. The `/v3` in the module
path is required: Go refuses a `v2` or higher tag on a path without the
matching suffix. Because `go install ...@latest` rejects modules with a
`replace` directive, tag `go/v3.x.y` first, pin
`github.com/deepnoodle-ai/risor/go/v3` to that version in `go/cmd/risor/go.mod`
without the local `replace` directive for the release commit, and tag
`go/cmd/risor/v3.x.y`.

The npm packages (`@deepnoodle/risor` and `@deepnoodle/risor-*`) release
together on the tag `npm-v<version>`: set the version with `node
web/scripts/version.ts <version>`, merge that, then push the tag.
`.github/workflows/release-npm.yml` stages them; each version goes live when
a maintainer approves it with 2FA on npmjs.com (Staged Packages).

The Rust crates (`risor` and `risor-derive`) release together to crates.io on
the tag `rust-v<version>`: set the version with `./rust/scripts/version.sh
<version>`, merge that, then push the tag. `.github/workflows/release-rust.yml`
verifies the tag and workspace versions, runs fmt/clippy/test/doc, publishes
`risor-derive` first, waits for crates.io index propagation, and publishes
`risor`. It signs in through crates.io trusted publishing, so no token is
stored: each crate's settings on crates.io name this repository and
`release-rust.yml` as a trusted publisher. After changing any
`suite/library*.json`, `suite/messages*.json`, `suite/casemap.json`,
`suite/foreign-names.json`, or `LICENSE`, run `./rust/scripts/sync-data.sh` to
update the bundled copies in `rust/data/`. See `docs/versioning.md` for the
full 3.x stability promise, versioning policy, and v2 support window.

v2 releases are cut from the `v2` branch; see `docs/guides/releasing.md`
there.
