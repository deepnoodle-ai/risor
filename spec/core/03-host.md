# 3. The host

This chapter specifies what every host binding of Risor offers in Core, and
the case-file format that the conformance suite and every runner use. A
binding is the API of one implementation in its own language. This chapter
names no type or function of any binding. Each binding chooses its own
spellings for the operations here.

Other chapters: `01-language.md` (syntax, values and their rules),
`02-evaluation.md` (evaluation, costs and the meaning of each limit),
`04-library.md` (the library and `library.json`), `05-types.md` (types, type
text and the checker).

## 3.1 Terms

| Term | Meaning |
| --- | --- |
| Host | The program that embeds an implementation and runs Risor programs |
| Binding | The API an implementation gives a host |
| Environment | A set of declarations that a program is checked, compiled and run against (3.3) |
| Host value | A value that the host supplies: a variable's value, or a host function's result |
| Diagnostic | One problem found by a stage, in the one shape of 3.7 |
| Case file | A JSON file of test cases in the format of 3.10 |
| Runner | The part of a binding that runs a case file |

## 3.2 Stages

### 3.2.1 The four stages

| Stage | Takes | Gives | Fails with a list of diagnostics of phase |
| --- | --- | --- | --- |
| Parse | The source text of a program, and a source limit (3.6.1) | A parsed program | `parse` |
| Check | A parsed program, an environment, an expected result (3.2.3), and a cancellation signal (`05-types.md` 20.8) | The result type, the sites, and the diagnostics found | `check` |
| Compile | A parsed program, an environment, an expected result, and a cancellation signal | A runnable program | `check`, or `declare` for `no-implementation` |
| Run | A runnable program, a supply of variables (3.4.1), and a cancellation signal | A value, or exactly one diagnostic; and the usage (3.6.3) in both cases | `run` |

1. Parse needs no environment. A text gives the same parsed program, or the
   same `parse` diagnostics, in every environment, given the same source
   limit.
2. Check is specified by `05-types.md`. Check gives a result type, a list of
   sites, and a list of diagnostics. The program checks when the list of
   diagnostics is empty.
3. Compile checks by default, in every binding. Compile with a check fails
   exactly when that check fails, with the same diagnostics. The check alone,
   which gives the type, the sites and the diagnostics and no runnable
   program, is a call of its own.
4. Compiling without a check is an explicit option of the compile call. A
   program may be compiled without a check. "Without a check" means without
   the type rules, never without the static rules. Every implementation, with
   or without a type checker, applies the static rules of `01-language.md`
   when it compiles, and reports each in phase `check`, as `05-types.md` says
   in its section on the static rules alone. So a name that is read and that
   nothing binds or declares is `undefined-name` in every implementation.
5. A run of a program compiled without a check reports classes by the rule for
   an unchecked program (3.7.6).
6. Compile fails with the `declare` code `no-implementation` when the
   environment declares a function or a method that has no implementation.
7. Compile does not call a host function, and evaluates nothing that can call
   one.
8. A run's limits come from the environment of the compile (3.6).

### 3.2.2 Sharing

1. An environment, a parsed program and a runnable program do not change
   after they are built.
2. Each may be used by several runs at the same time. The state of a run
   belongs to that run only.

### 3.2.3 The expected result

Check and compile take an expected result. It is one of three things.

| Expected result | Accepted results | Reported |
| --- | --- | --- |
| Nothing | A result of any type | Nothing |
| A type, in type text | A result whose type fits it, by the rules of `05-types.md` | `result-mismatch`, at each place of failure that `05-types.md` gives |
| `condition` | A result of any type | `always-truthy` or `always-falsy` at the result expression, as `05-types.md` gives, while the check class `constant-condition` is rejected |

1. The expected result is an argument of each check and each compile. It is
   not a declaration of the environment.
2. The expected result does not change the run. The compiled program does not
   keep it, and the run does not convert its value.
3. `condition` is not a type. In data it is the word `condition` in the place
   of a type text.
4. An expected type whose text the grammar of `05-types.md` does not accept is
   the error `bad-type`, of phase `declare` (`05-types.md`).

### 3.2.4 Two functions on a result

Every binding offers these two functions. Neither is a run. Neither charges
steps or units to a run.

| Function | Takes | Gives |
| --- | --- | --- |
| Truthiness test | Any value a run can return, including one that shares memory with host data | `false` for null, `false`, zero, the empty string, an empty list and an empty map. `true` for every other value, an opaque value included. It cannot fail |
| JSON text | A value a run returned | The JSON form of `01-language.md`: keys in code point order, numbers in the rendering of `01-language.md`. It fails with `wrong-kind` and no span on an opaque value. It fails with `depth-exceeded` and no span on nesting deeper than the default depth limit, 200. It fails with `allocation-exceeded` and no span when the text passes the text limit (item 1) |

A host does not use its own language's truthiness in place of the truthiness
test, and does not write its own list of falsy values.

1. **The text limit.** A value that a run built for a few units can have a
   text of any length: with `const a = [b, b]` at each of 30 levels the parts
   are shared, and the text is written at the size of the tree. So the JSON
   text function takes a limit in units, which a host gives as it gives the
   allocation limit (3.6.1): a whole number, or off. Given none, it is the
   default allocation limit, 1,000,000 units.
2. The function fails when the size of the text (`02-evaluation.md` 4 item
   2) is greater than the limit. With the default, a text may weigh 64,000,063
   at most. The function stops when the text written so far passes the limit,
   so its work and its memory are bounded by the limit, and not by the value.
   The diagnostic is the one of a run that passes its allocation limit
   (`02-evaluation.md` 8.2): phase `run`, class `limit`, and the message of
   `allocation-exceeded` with the text limit as its `limit`.
   A value whose text passes the limit may also have another failure of
   this function: an opaque value, nesting past 200, a number out of range.
   The function reports the one it meets first, and which it meets first is
   a binding rule: a function may refuse a map that cannot fit before it
   reads the map's entries.
3. A host that writes a result for another party, as a command line and a
   service do, gives the function the allocation limit it gave the run.
   `spec/packages/f10-config.md` 9.2 says so for `eval`.
4. Every other way a binding writes or copies a whole value outside a run
   has a limit of the same kind: the decode (F10 6.1 item 12) and the
   rendering that `eval` writes (F10 9.2). A binding offers no function that
   writes or copies a whole value with no limit. A value that a host walks
   with its own code is the host's to bound (`15-build-rulings.md` R419).

### 3.2.5 Hosts that live long (informative)

This section adds no rule. It shows how a host that lives longer than one run,
such as a user interface or a server that handles events, builds on the rules
of this chapter. Core has 19 run codes (3.7.4), and this section needs no
other.

| The pattern | The rule it rests on |
| --- | --- |
| The host owns all state. A program holds none between runs | The state of a run belongs to that run only (3.2.2) |
| Each event is one run, with the state and the event as variables: `{state: State, ev: Tap}` | 3.4.1 |
| The result is data: the next state, and a list of actions. A tagged union of follow-on F5 types the actions: `{kind: "openDialog", title: string} \| {kind: "setText", widget: Label, text: string}` | The run never changes a host value (3.4.2) |
| The host applies the actions through its own code. An opaque value in an action, such as `widget`, is one the host gave the run | The host owns an opaque value's state (3.4.6 item 6) |
| Limits apply to each event, so a slow handler cannot freeze the host | 3.6 |
| One compiled program serves every event, so a run per event costs no compile | 3.2.2 |

**The poisoned run.** A host that must cut a run off from the host at once,
without waiting for the next test of the cancellation signal, keeps a flag
for the run.

1. A host function that must cut the run off sets the flag and returns an
   error.
2. Every later host call of that run returns an error at once, and does
   nothing else.
3. When the run ends, the host discards its outcome, whatever it is, if the
   flag is set.
4. The flag does not stop the run. A `catch` may catch the first error
   (3.5.3), and the program may then go on computing. Nothing it does reaches
   the host.
5. Cancellation stops the run, within one test interval of steps (3.6.1 item
   3), so the host also cancels it. Without cancellation the run ends where
   its limits end it. A host that turns the step limit off and sets no
   deadline has no bound on that.

**The nested run.** A host function that runs another program, such as a
tool that calls another tool, gives the nested run what its caller has left.
Then the two runs together cannot pass the caller's budget, and the caller
pays for the nested run's work.

1. The function reads `remaining()` (3.5.2 item 7).
2. It runs the nested program in a child environment (3.3.2) whose step and
   allocation limits are those counts. A count of 0 is a limit of zero, and a
   limit that is off stays off. The other limits stay those of the nested
   program's own environment.
3. It passes its cancellation signal to the nested run, so a cancellation of
   the caller stops the nested run too.
4. When the nested run ends, the function charges the nested run's usage
   (3.6.3) to the caller: its steps with `charge`, then its units with
   `allocate`.
5. When the nested run failed with `steps-exceeded` or
   `allocation-exceeded`, the function then charges more than is left of
   that budget, and returns the error of that charge. The caller ends with
   the same code, and `catch` does not catch it (3.6.1 item 2). The nested
   run's failure of any other code is returned as an error, so the caller
   sees `function-error` (3.5.3 items 5 to 7).

In Go:

```go
tool := func(c *risor.Call, args []any) (any, error) {
	child, err := toolEnv.With(risor.Budget(c.Remaining()))
	if err != nil {
		return nil, err
	}
	p, err := child.Compile(toolExpr)
	if err != nil {
		return nil, err
	}
	v, used, runErr := p.Measure(c.Context(), toolVars)
	if err := c.Charge(used.Steps); err != nil {
		return nil, err
	}
	if err := c.Allocate(used.Allocated); err != nil {
		return nil, err
	}
	var e *risor.Error
	if errors.As(runErr, &e) {
		switch e.Diagnostics[0].Code {
		case "steps-exceeded":
			return nil, c.Charge(math.MaxInt64) // step 5
		case "allocation-exceeded":
			return nil, c.Allocate(math.MaxInt64)
		}
	}
	return v, runErr
}
```

With a step limit of 20,000, a caller that has charged 6,000 steps when it
calls the tool gives the nested run a step limit of 14,000. A nested run that
uses 4,505 steps leaves the caller 9,495 after the charge back.

| Matter | Holds |
| --- | --- |
| The caller's usage | Exact when both runs succeed: the caller's own usage and the nested run's (3.6.3 item 2) |
| Where the caller stops | It fails with `steps-exceeded` or `allocation-exceeded` at the same call as when the function charges the same work itself. The nested run fails exactly when its work needs more than the counts of step 1 |
| Depth | Not shared. The nested run counts its depth from 0, against its own environment's limit |
| The deadline | Not shared, unless the host puts it on the signal (3.5.2 item 9) |
| The nested run's usage after a limit failure | Not fixed (3.6.3 item 3). The caller then fails with a limit code too, and its usage is not fixed either |

## 3.3 The environment

### 3.3.1 Declarations

An environment is a set of declarations. Core has these kinds.

| Declaration | States | Portable form |
| --- | --- | --- |
| Version | The specification version the environment wants (3.9) | `major.minor` as text |
| Variable | A name and a type | The type in type text (`05-types.md`) |
| Function | A name, a signature, an implementation, and documentation | The signature in type text. The implementation is host code. The documentation is not normative |
| Opaque type | A name for a kind of host value that has behaviour, and its methods | The name. Each method is a name and a signature in type text, with the opaque type as its receiver |
| Removed entry | A library entry that the environment does not have | The entry's name: a function by its name, `len`; a method by its receiver's kind, a dot and its name, `string.repeat`, `list.map`, `map.keys`. The kind words are `string`, `list` and `map` (`04-library.md` 1.1) |
| Rejected classes | The check classes whose findings are errors (`05-types.md`) | Class names: the classes added to the default set, and the classes taken out of it |
| Limits | The limits of 3.6 | Numbers |

1. An environment with no version declaration has the newest version the
   implementation offers.
2. Every implementation parses the type text of every declaration whose name
   it accepts, by the grammar of `05-types.md`, whether or not it has a type
   checker. An implementation needs the names of the variables and the count
   of parameters of each function. Text that the grammar does not accept is
   `bad-type`, or `bad-signature` for a signature, in every implementation.
   The rules of `05-types.md` beyond the grammar (two record alternatives, an
   undeclared type name, type depth (`05-types.md` 2.5), a key written twice)
   need the type checker. For a declaration whose name is refused, 3.3.4 item
   4 applies.
3. Check uses the types of variables. A run uses only their names.
4. An environment with no rejected-classes declaration rejects the default
   set, which is `constant-condition` alone. A name that is not one of the six
   check classes of `05-types.md` is the `declare` error `bad-class`.
5. An environment with no limits declaration has the default limits of 3.6.1.
6. A removed entry is absent from the environment, in every compile, checked
   or not:
   - A call of a removed function is `undefined-function`, a static rule
     (`05-types.md`), unless a host function of the environment has taken the
     name. A host function may take the name of a removed function, and that
     is no `name-clash` (3.3.4).
   - A call of a removed method, where the checker knows the receiver's kind,
     is the diagnostic of a method that the kind does not have: `no-method`
     on the method's name (`05-types.md` 13.3; `04-library.md` 2.3).
   - In a run that reaches a call of a removed method, in a program compiled
     without a check or on a receiver of type `any`, the call fails as a call
     of a method that the value's kind does not have: `wrong-kind`, template
     `method` of the shape test (`04-library.md` 2.2), with the same code,
     class, span, message and usage as for a name that no entry has.
   - A removed method is not a library method of that name for the sites that
     a call on an `any` receiver records (`05-types.md` 13.3): it adds no
     `value` site.
   - A suggestion that a diagnostic's `help` makes never names a removed
     entry.
   - The other entries are unchanged: the same results, the same failures and
     the same steps and units. Removing `min` removes the function `min` and
     not the method `list.min`.
7. A binding may derive a signature from its own language's types. The
   signature is still type text in the portable form.

### 3.3.2 Child environments

A child environment adds declarations to a parent environment and does not
change the parent.

1. A child that declares a name its parent declares replaces the parent's
   declaration, in the child only.
2. A child's rejected-classes declaration and limits declaration apply in the
   child only.
3. A child may remove further entries. It cannot bring back an entry its
   parent removed. Removing an entry that the parent already removed is no
   error.

### 3.3.3 Names

1. A variable name, a function name and a namespace are each a `Name` of
   `01-language.md`.
2. A function name may have one namespace prefix, as in `geo.distance`. The
   namespace is not a value: a program that reads `geo` alone fails to check.
3. The namespaces `json`, `time`, `math`, `base64` and `regexp` are reserved
   for the library. A host function may not be declared in them, whatever the
   environment enables. `regexp` has no entries yet: it is held for a package
   of regular expressions.
4. An opaque type name is an upper-case letter followed by one or more of
   `A` to `Z`, `a` to `z`, `0` to `9` and `_`.
5. A lambda parameter, a `const` name or a `catch` name equal to a name of the
   environment is not a clash: it shadows (`01-language.md`).
6. A field of a variable's type may have any name, a reserved word included.

### 3.3.4 Declaration errors

The environment is built when its declarations are given. Errors are reported
then, with phase `declare`, except `no-implementation`, which compile reports.

| Situation | Code |
| --- | --- |
| Two declarations of one name in one environment: two variables, two host functions, or a variable and a host function. A key written twice in the record of `env` (`{a: int, a: int}`) is two variables of one name, in every implementation | `name-clash` |
| A variable, or a host function, named like a namespace that a host function of the environment uses: a variable or a function `geo` beside `geo.distance` | `name-clash` |
| A host function named like a library function that the environment has. A removed function is not one it has (3.3.1, item 6). A host function named like a library method (`trim`) does not clash, and `geo.len` is a different name from `len` | `name-clash` |
| Two opaque types with one name in one environment | `name-clash` |
| A host function in the namespace `json`, `time`, `math`, `base64` or `regexp` | `reserved-namespace` |
| A variable, a function or a namespace named with a reserved word of `01-language.md` | `bad-name` |
| A variable, a function or a namespace whose name is not a `Name` of `01-language.md`, such as a field `"a-b"` of `env`, a variable or function `_`, or a function with two namespace prefixes (`a.b.c`) | `bad-name` |
| An opaque type name not of the form of 3.3.3, item 4. One upper-case letter alone is a type variable of a signature | `bad-name` |
| Any error in the text of a host function's signature or of a method: text that is malformed, a parameter of a function type, a type name no declaration gives, two record alternatives, or any other text `05-types.md` refuses there. A method whose receiver names no declared opaque type, in every implementation | `bad-signature` |
| Any error in a variable's type or in the expected result's type: text that is malformed, that nests past the 64 levels of `05-types.md`, that names a type no declaration gives, or that `05-types.md` otherwise refuses there | `bad-type` |
| An `env` record with an optional field (`{a?: int}`) or a rest (`{a: int, ...}`), or `env` text that is not a record by the grammar, parentheses included (`({a: int})`). In every implementation | `bad-type` |
| A removed entry whose name names no entry of the library, in the version the environment has: `lenn`, `repeat` (a method is named with its kind), `string.map`, `list`, `number.abs`. Removing one entry twice, in one environment or in a child, is no error | `bad-name` |
| A rejected class that is not a check class | `bad-class` |
| A step or allocation limit that is negative or not a whole number, a negative deadline or check deadline, or a depth limit that is not a whole number from 1 to 400, a source limit that is not a whole number from 0 to 1,048,576, a chain length or union variant limit that is not a whole number from 1 to 256, or a map merge limit that is not a whole number from 0 to 32 (3.6.1). A binding whose types cannot hold such a limit never reports it | `bad-limit` |
| A version the implementation does not offer (3.9) | `unsupported-version` |
| A compile against an environment that has a function or a method with no implementation | `no-implementation` |

The code says where the text stands, and the message says what is wrong:
every error in a host function's signature or in a method's text is
`bad-signature`, and every error in a variable's type or in the expected
result's type is `bad-type`. Which of these an implementation with no type
checker reports is 3.3.1, item 2. `05-types.md` gives the full list of errors
in declared type text.

1. A type name and a variable, function or namespace name never clash. A type
   name is read only where a type is written.
2. A variable named like a library function is allowed (`{type: string}`,
   `{max: int}`). A library entry is not a host function for the first row.
   The variable shadows the library function, as a `const` of that name
   would: a call `type(x)` in that environment is `call-of-parameter`.
3. A method of an opaque type may be named with a reserved word
   (`Time.if`): after `.` it is a word like any other.
4. An implementation reports every `declare` error it finds, in no specified
   order, with one exception. A declaration may have a refused name
   (`reserved-namespace`, `bad-name` or `name-clash`) and bad type text
   (`bad-type` or `bad-signature`). Whether the implementation parses that
   text and reports its error is then unspecified:

   | The name error | What is reported |
   | --- | --- |
   | `reserved-namespace` or `bad-name` | The name error. The error in the type text may be reported too |
   | `name-clash` | At least one of the two errors |

   The environment is refused either way. A case pins only what every
   implementation reports (3.10.7, item 6).
5. A `declare` diagnostic has a code, a phase and a message. It has no span.

## 3.4 Variables and values

### 3.4.1 Supplying variables

1. The host supplies variables to each run, by name.
2. A run asks only for the names that the program reads on the path it takes.
   It asks for each name at most once. So a host may compute a value only when
   it is asked for.
3. A declared variable that is read and that the host does not supply fails
   the run with `missing-variable`, at the span of the read. `catch` does not
   catch it.

### 3.4.2 Host values are read in place

1. A run reads a host value where it is. Nothing is copied or converted when a
   run starts or when a value is supplied.
2. A host value is not charged to the allocation budget.
3. A run never changes a host value.
4. A result may share memory with host values. The host treats a result as
   read-only. The `data` of a `failed` diagnostic leaves a run in the same way.

### 3.4.3 Which host values enter the language

| Kind of value | A host may supply | Rule |
| --- | --- | --- |
| null | Its own value for nothing | A field that is absent is not null. Each binding says which host values count as absent |
| bool | Its boolean | None |
| number | Any of its number types | A value of a host integer type whose magnitude is over 2^53 − 1, a NaN and an infinity cannot enter. A finite value of a host floating type always enters (3.4.4) |
| string | Its text | Length and positions are in code points. Text that is not valid enters as 3.4.5 says |
| list | An ordered sequence | Read through, not copied |
| map | A mapping with string keys, or an object with named fields | Keys are visited in code point order (`01-language.md`). The binding must be able to report, for the value, its kind, its size, a field by name, and its keys |
| opaque | Any other host value | 3.4.6 |
| function | Never | No function value crosses the boundary, in either direction |

1. A binding must tell an empty host list or map from a non-empty one in
   bounded work.
2. A host value is presented as a map, read by its fields, or as an opaque
   value, used by its methods. No value is both.

### 3.4.4 Numbers that cannot enter

**An integer past 2^53 − 1 enters as a string.** A number of the language is a
binary64 value, and a whole number has a magnitude of at most 2^53 − 1,
9007199254740991 (`01-language.md` 6.2). This is the same in every
implementation, TypeScript among them. So a host passes an integer of a
larger magnitude as a string, both as a variable or a result and inside JSON
text: an int64 SQL id such as `"9223372036854775807"`, and a timestamp in
nanoseconds such as `"1700000000123456789"`. Given as a host integer, such a
value fails where it is read (item 3). Written as an integer in JSON text that
a program parses, it fails too (follow-on F6: `json.parse` gives
`invalid-argument`, form `integer-range`). A program can compare such strings
with `==`, use them as keys and render them, as any text.

1. Three kinds of host number cannot enter the language: a value of a host
   integer type whose magnitude is over 2^53 − 1, a NaN, and an infinity.
2. A value of a host floating type enters whenever it is finite, whatever its
   size. So `1e20` given as a floating value enters, and is a number that is
   not whole (`01-language.md`).
3. A run fails where it reads a number that cannot enter, with the code
   `number-range` and the class `environment`, at the span of the node that
   read it.
4. A host number is **read** when an operation yields it as a value: a
   variable read, a field or index read, a pattern binding, an element handed
   to a callback, an element that a library entry or a walk tests, compares,
   adds or renders, and an argument passed to a host function. Handing the
   result to the host is not a read: the run makes no walk of its result. A
   binding's own conversion of a result (to JSON, to a host number) is
   outside the run; where it meets a number that cannot enter, it reports its
   own error with the code `number-range`.
5. An operation that copies or measures a container without looking at its
   elements does not read them: `len`, a spread, `slice`, `reverse` and
   `concat` among them.
6. A host `-0.0` reads as zero.
7. `catch` catches this failure.
8. A host passes an identifier that does not fit as a string.

### 3.4.5 Text that is not valid

1. Host text that is not a valid sequence of Unicode scalar values reads with
   U+FFFD in place of each ill-formed part, by the practice Unicode
   recommends: in UTF-8, one U+FFFD for each maximal subpart of an ill-formed
   sequence. The bytes `E2 82` followed by `41` read as one U+FFFD and `A`.
2. In UTF-16, each unpaired surrogate reads as one U+FFFD.
3. **Source text.** A host passes the source text of a program as text of its
   own language, or as bytes in UTF-8. A binding that takes bytes decodes them
   by item 1. A binding that takes UTF-16 text decodes it by item 2. Positions
   are counted in the decoded text (3.7.7), and so is its size
   (`01-language.md` 2.1 item 4).
4. **Host map keys.** Items 1 and 2 apply to host map keys on every key path
   (`keys`, `entries`, spreads, `json.stringify`, `JSONText`, equality,
   conformance, and decode), ordered by code point of their well-formed text
   (`15-build-rulings.md` R439).

### 3.4.6 Opaque values

1. An opaque value can be bound to a name, passed to a host function, put in a
   list or map, compared with `==`, tested, and used through the methods its
   opaque type declares. Nothing else.
2. An opaque value is always truthy.
3. The binding must be able to tell, for any host value, whether it is opaque
   and under which declared name. How it tells is the binding's matter.
4. **The identity test.** The binding must be able to tell whether two opaque
   values are the same host value. Two opaque values are `==` exactly when this
   test says they are the same (`01-language.md`). The test cannot fail and
   charges nothing beyond what `==` charges (`02-evaluation.md`).
5. Opaque types and their declared methods are in Core.
6. **The host owns an opaque value's state.** An opaque value stands for host
   state. A method or a host function may change that state. A host may keep
   an opaque value, from a variable, an argument or a result, across runs. The
   run never changes it (3.4.2 item 3); the host does, through its own code.
   The duties of 3.5.4 that keep values read-only and not kept apply to
   language values, not to an opaque value's state or lifetime. A host call is
   never cached (3.5.2 item 5), so `const a = w.text(); const _ =
   w.setText("x"); w.text()` calls `text` twice, and the second call may give
   another value.

### 3.4.7 Nesting past the limit

Host data may be nested without bound, and may be cyclic. Every walk over a
value counts its nesting against the depth limit (`02-evaluation.md`): `==`,
rendering and encoding among them. A walk that passes the limit fails the run
with `depth-exceeded`. No walk over host data loops for ever.

### 3.4.8 A value that breaks its declared type

1. A declared type is a promise the run does not trust.
2. Where a run reads a value that does not fit its declared type, the run
   fails with the code of what it found: `null-operand`, `wrong-kind`,
   `missing-field`, `number-range` or `no-match`. It never crashes and never
   gives a wrong value, except a coalesced read under `??` (`01-language.md`
   6.6), which gives the default for an absent key whatever the declared type
   says. On a host record declared `{id: int}` that lacks `id`, `x.id ?? 0`
   gives 0 and no `missing-field`. The value given is the author's own
   default, not a value made from data. The rule cannot be limited to fields
   the type calls optional: it would then depend on a type, and a checked and
   an unchecked run must give the same value (3.7.6 item 3).
3. The run finds such a value only where it reads it.
4. The class of the failure is given by 3.7.6.

## 3.5 Host functions

### 3.5.1 Declaration

1. A host function is declared with a name, a signature in type text, and an
   implementation. Example signature: `(s: string, n?: int) => string !`.
2. `!` after the result type marks a function that can fail.
3. A parameter may not have a function type. Such a signature is
   `bad-signature`. A lambda is passed only to a library entry.
4. A method of an opaque type is a host function whose receiver is a value of
   that type. Every rule of this section applies to it.
5. A binding may let a function carry host code that computes its result type
   at each call site. Its portable form is its declared signature only.

### 3.5.2 The call

1. A call of a host function is synchronous. The function returns before the
   run continues.
2. The function receives the argument values and a call handle.
3. The call handle gives four things: the run's cancellation signal;
   `charge(steps)`, which charges steps to the run; `allocate(units)`, which
   charges allocation units to the run; and `remaining()`, which gives what
   is left of the run's budget (item 7). A charge that the budget cannot
   cover ends the run with `steps-exceeded` or `allocation-exceeded`.
4. A call costs the one step of any call, plus what the function charges
   (`02-evaluation.md`).
5. A host function is never called at compile time, and its result is never
   cached, even when every argument is a literal.
6. The call handle is valid until the function returns. A use of it after
   that charges nothing and changes no run: `charge` and `allocate` refuse,
   `remaining()` gives 0 for each count, and the cancellation signal reads as
   cancelled. A binding in which the handle cannot outlive the call meets
   this rule by construction.
7. **What is left.** `remaining()` gives two counts: the step limit less the
   steps the run has charged, and the allocation limit less the units it has
   charged. What the run has charged includes the one step of this call
   (item 4) and each charge the function has made. A limit that is off gives
   no count, in the form the binding uses to turn a limit off (3.6.1), so a
   host can declare the result as the limits of a nested run as it is.
   Reading it charges nothing.

| Case | `remaining()` gives |
| --- | --- |
| A step limit of 100 and an allocation limit of 50; the call is the run's first charge | 99 steps and 50 units |
| The same, after the function charges 5 steps and 3 units | 94 steps and 47 units |
| A limit is off | No count for that limit |
| After a charge that failed | The counts before that charge: a charge that fails charges nothing |
| After the function returned | 0 and 0 (item 6) |

8. The counts are deterministic. The usage at a call of a host function is
   the same in every implementation (`02-evaluation.md` 10.1 item 2), so
   `remaining()` gives the same counts in every implementation. The units
   of item 10 are the one exception: they are charged only by a binding
   that copies. So a function that acts on what `remaining()` gives, where
   an argument was copied, can act differently in two bindings.
9. `remaining()` gives no time. The deadline and cancellation reach the
   function through the cancellation signal (item 3), which the host passes
   to a nested run. A deadline limit of the environment (3.6.1) is measured
   by the run from its own start and is not on the signal: a host that needs
   a nested run to end by the caller's deadline gives it that time itself.
   3.2.5 shows the use: a nested run that cannot pass the caller's budget.
10. **An argument that a binding copies.** A binding may give the function
    its arguments as host values of the function's own types, copied from the
    run's values before the function is called. That copy is work of the run.
    It charges allocation units by the count of the decode (F10 6.1 item 12),
    before it copies: 1 + `n` for a list of `n` elements, 1 + `n` for a map
    of `n` entries, and the size of each string and key. Here a string or a
    key that the binding shares with the run counts nothing. The copy tests
    the deadline and the cancellation signal as often as the run does
    (`02-evaluation.md` 8.3). So a call whose argument is too large fails
    with `allocation-exceeded`, `deadline-exceeded` or `cancelled`, and the
    function is not called. An argument that is not a list or a map charges
    nothing. A function that takes the run's values as they are copies
    nothing and charges nothing here: the stubs of a case are such functions,
    so no case's counts change (`15-build-rulings.md` R420).

### 3.5.3 What a host function returns

| The function | The run sees | Class | `catch` |
| --- | --- | --- | --- |
| Returns a value | The value, as a host value (3.4) | — | — |
| Returns an error that is a Risor diagnostic (item 5) | `function-error`, at the span of the call. The message is the message of the inner diagnostic, whole, with nothing added. The inner diagnostic is the diagnostic's `cause` | As the next row | Catches |
| Returns any other error | `function-error`, at the span of the call. The message is the text of the host's error, as the binding gives it. The host's error is the diagnostic's `cause` | `host` at a `host` site; in a checked program, `environment` when the signature has no `!` (3.7.6) | Catches |
| Crashes: a panic, or a thrown value that is not an error | `function-panic`, at the span of the call | `host` | Passes |

1. A value that a host function returns is read as any host value is. A
   result that does not fit the declared result type fails where it is read,
   as 3.4.8 says.
2. A host function's error carries no `data`, also when it is a Risor
   diagnostic whose own `data` is not null. With package F19 it carries the
   inner diagnostic's `data` (`spec/packages/f19-author-feedback.md` 5.1).
3. What counts as an error and what counts as a crash is the binding's matter.
4. The mark `!` is a promise. A function or method whose signature has no `!`
   returns no error. When one does, the run fails with `function-error` as
   above, and in a checked program its class is `environment`: the host broke
   its promise, as when a value breaks its declared type (`05-types.md` 18.4).
5. **A Risor diagnostic as an error.** A host function may fail with a
   failure of a binding of Risor: the failure of a nested run, or of any other
   stage (3.2.1), or one the binding builds in its own type for such a
   failure. That failure is a list of one or more diagnostics. Its first
   diagnostic is the **inner diagnostic**. How a binding tells such an error
   from any other is the binding's matter, as in item 3.
6. Only the message changes. The code stays `function-error`, `catch` catches
   it, and its class, span and `data` are those of the row "Returns any other
   error", but for the `data` of package F19 (item 2). The inner
   diagnostic's code, class, span and path do not reach the run.
7. The message is taken from the inner diagnostic, one level down. When the
   inner diagnostic is itself a `function-error` of a nested run, its message
   is already the message below it, so a chain of nested runs gives the
   innermost message. The binding's own text for its failure type, which may
   hold a code and a span, is never the message. So a rendering of the outer
   diagnostic (follow-on F8) does not repeat the inner one's code and span:
   `error[function-error] 5:38-5:66: unknown city "Atlantis"`.

### 3.5.4 Duties of a host function

| Duty | Effect when it is not met |
| --- | --- |
| Treat the arguments that are language values (null, bool, number, string, list, map) as read-only, and do not keep them after the call returns. An opaque argument's state and lifetime are the host's (3.4.6 item 6) | Values shared between runs may change. Nothing checks this duty |
| Until the run ends, do not change host memory that the run has already read in place as a language value (3.4.2), or received as a result of a host function or method, nor memory reachable from such a value. A method that changes its opaque value's state has this duty too | A `const` changes under the program. `const xs = w.items(); const _ = w.add(1); xs` must give the list as `w.items()` returned it. Nothing checks this duty |
| Call `charge` in proportion to the work done: one step for each element visited, and text at the rate of `02-evaluation.md` | The step budget does not bound the run |
| Call `allocate` before building a result whose size depends on the input | The allocation budget does not bound the run |
| Stop when the cancellation signal says so, if the function can wait | The run cannot be interrupted while the function waits |

A host function that charges nothing costs the one step of its call. The
limits cover a host function exactly as far as it charges.

The second duty keeps values unchangeable (`01-language.md` 6.1 item 3) where
the host's own memory stands behind them: a result may share memory with host
data (3.4.2 item 4), and a method may change its object (3.4.6 item 6). So a
method that gives a view of an opaque value's state, such as `w.items()`,
gives memory that no later call of the same run changes: a copy, or a
snapshot that a change replaces rather than edits. The duty does not cover a
variable the run has not yet asked for (3.4.1): the run gets the value the
host supplies when it asks.

## 3.6 Limits and usage

### 3.6.1 The limits

`02-evaluation.md` gives the meaning of each limit and how it is counted. A
host sets the limits as a declaration of the environment.

| Limit | Default | The host may | Code when passed |
| --- | --- | --- | --- |
| Steps | 1,000,000 | Set a whole number, or turn it off | `steps-exceeded` |
| Allocation | 1,000,000 units | Set a whole number, or turn it off | `allocation-exceeded` |
| Deadline | Off | Give it as a duration of wall-clock time, measured from the start of the run, or turn it off | `deadline-exceeded` |
| Check deadline | 1 second | Give it as a duration of wall-clock time, measured from the start of a check, or turn it off (`05-types.md` 20.8) | `check-limit`, of phase `check` |
| Depth | 200 | Set a whole number from 1 to 400. It cannot be turned off | `depth-exceeded` |
| Source nesting | 100 levels | Nothing. It is fixed | `nesting-exceeded`, of phase `parse` |
| Chain length | 256 links (`01-language.md` 13.3) | Set a whole number from 1 to 256. It cannot be raised past the default or turned off | `nesting-exceeded`, of phase `parse`, past 256; `check-limit`, template `chain`, past a lower limit (`05-types.md` 20.9) |
| Union variants | 256 (`spec/packages/f05-unions.md` 2.6) | Set a whole number from 1 to 256. It cannot be raised past the default or turned off | `check-limit`, template `variants` |
| Map merges | 32 spreads and computed keys in one map literal (`05-types.md` 20.9) | Set a whole number from 0 to 32. It cannot be raised past the default or turned off | `check-limit`, template `merges` |
| Source size | 1,048,576 code points | Set a whole number from 0 to 1,048,576. It cannot be raised past the default or turned off | `source-too-large`, of phase `parse` |

1. A host cancels a run through the cancellation signal it passed to the run.
   A cancelled run fails with `cancelled`.
2. The five codes `steps-exceeded`, `allocation-exceeded`, `deadline-exceeded`,
   `depth-exceeded` and `cancelled` have the class `limit`. `catch` catches
   none of them.
3. The run tests the deadline and the cancellation signal at the interval
   of steps that `02-evaluation.md` gives.
4. The position of a limit error is not specified. Its span is not compared
   by a case.
5. **The source limit is not a declaration of the environment.** Parse needs
   no environment (3.2.1 item 1). The source limit is an option of each call
   that takes source text: parse, the parse of a template, and the formatter,
   completion, hover and the load of the packages. A call given no source
   limit uses the default. A source limit outside 0 to 1,048,576 is the error
   `bad-limit`, of phase `declare`; completion and hover, which never fail,
   give their empty result for it. An environment's description (package F1)
   does not hold the source limit. Type text that a host declares takes no
   source limit (`01-language.md` 2.1 item 6).
6. `source-too-large` is not a run code. It has no class, and no program can
   catch it.
7. **The three counts bound the work of a check.** Chain length, union
   variants and map merges are the counts of `05-types.md` 20.9. Each default
   is the most the specification allows, and a host that runs programs it
   does not trust may set a lower one. A lower limit holds for the program
   only: type text and schemas the host declares are held to the defaults
   (`spec/packages/f05-unions.md` 2.6). The check applies a lower limit; the
   parse applies only the default chain length, so a program compiled
   without a check is held to the defaults.

### 3.6.2 Determinism

Steps, allocation and depth are deterministic. The deadline and cancellation
are not, and neither is the check deadline.

Determinism covers the run's **interactions** with the host, in the order the
run makes them:

| Interaction | Holds |
| --- | --- |
| A read | The name of a variable the run asks the host for (3.4.1) |
| A call | The host function's name, with its namespace, or the opaque type and the name for a method; the argument values, the receiver first for a method; each `charge` and `allocate` the function made, in order; and its outcome: a value, an error with its text, or a crash |

1. Given the same program, version, environment, limits and variable values,
   the interactions of a run are fixed by the outcomes and charges of the
   calls before them. Two implementations make the same reads and the same
   calls, with `==` arguments, in the same order, up to the first call that
   differs in outcome or in charges.
2. This holds up to the first failure of class `limit`. A run stopped by its
   deadline or by cancellation makes a prefix of the interactions; where it
   stops is not fixed (`02-evaluation.md` 9 item 3).
3. A host may build on this rule. A journal of the host's own calls, given
   back with their outcomes and their charges, gives the same run.
   `02-evaluation.md` 9 item 6 states it for the evaluator.

### 3.6.3 Usage

1. Every run reports its usage: the steps it charged and the allocation units
   it charged. A run reports its usage whether it succeeds or fails.
2. For a run that succeeds, and for a run that fails with a code that is not
   a limit code, the usage is exact: the same in every implementation and in
   every version of the specification. The units a binding charges for an
   argument it copies (3.5.2 item 10) are apart from this: they are the
   binding's, and a run that calls such a function reports them.
3. For a run that fails with one of the five limit codes, the usage is not
   fixed. An implementation may merge charges (`02-evaluation.md`), so it may
   stop at a different point inside the operation in progress.

## 3.7 Diagnostics

### 3.7.1 The one shape

Every stage reports a failure as a list of diagnostics. Every diagnostic of
the list has the same phase. A run fails with exactly one diagnostic.

| Field | Holds | Present | Specified |
| --- | --- | --- | --- |
| `phase` | `declare`, `parse`, `check` or `run` | Always | Yes |
| `code` | The kind of problem, from 3.7.3 | Always | Yes |
| `class` | For a `run` diagnostic: its class (3.7.6). For a `check` diagnostic that exists because its check class is rejected: that class | When the rule gives one | Yes |
| `span` | Where the problem is in the source text (3.7.7) | For `parse`, `check` and `run`, except where 3.2.4 says otherwise, and for `source-too-large`, which has none (`01-language.md` 2.1) | Yes. For a limit code it is present and not specified |
| `message` | One sentence (3.8) | Always | Yes |
| `path` | For `not-conforming`: the place of the failure in the tested value (3.7.8) | For `not-conforming` only | Yes |
| `data` | For `failed`: the second argument of `fail`, or null when it had none | For `failed` only | Yes |
| `help` | What to write instead | Optional | No |
| `expected`, `found` | Two types in type text | Optional | No |
| `fix` | A span and its replacement text | Optional | No |
| `cause` | The host's own error, for `function-error`. When that error is a Risor diagnostic, the inner diagnostic (3.5.3 item 5) | Optional | No |
| An offset | A position in a unit of the implementation's choice | Optional | No |

1. A diagnostic may carry further fields that a later package of the
   specification defines. A binding, a runner and a host ignore a field they
   do not know.
2. There is no severity. Every diagnostic is an error.
3. A program never sees a diagnostic. It sees the error value of
   `02-evaluation.md`, which has `code`, `message`, `path` and `data`, and no
   class and no span.

### 3.7.2 Phases

| Phase | Reported by | Diagnostics in one failure |
| --- | --- | --- |
| `declare` | Building an environment; compile, for `no-implementation` | One or more. Their order is not specified |
| `parse` | Parse | One or more. The first is specified: its code and its span. The rest are not specified, and a parser may stop after the first |
| `check` | Check, and compile with or without a check (3.2.1) | One or more, in the order of `05-types.md`. The whole list is specified: each code and span |
| `run` | Run | Exactly one. Its code, class, span, message, path and data are specified |

In Core the message of a `declare`, `parse` or `check` diagnostic is not
specified. Its code and span are. A later package adds the templates of those
phases to the catalog (3.11).

### 3.7.3 The codes of Core

A code is never renamed or reused within a major version. Core has these
codes.

| Phase | Number | Codes |
| --- | ---: | --- |
| `declare` | 9 | `name-clash`, `reserved-namespace`, `bad-name`, `bad-signature`, `bad-type`, `bad-class`, `bad-limit`, `unsupported-version`, `no-implementation` |
| `parse` | 16 | `source-too-large`, `unexpected-token`, `unexpected-character`, `unterminated-string`, `unterminated-comment`, `bad-escape`, `line-continuation`, `bad-number`, `literal-range`, `text-block-open`, `text-block-close`, `text-block-indent`, `nesting-exceeded`, `bad-type-text`, `reserved-word`, `chained-comparison` |
| `check` | — | The codes of `05-types.md` |
| `run` | 19 | 3.7.4 |

1. `01-language.md` says which text gives each `parse` code, and its span.
2. Text that a later package gives a targeted `parse` code is reported in
   Core with the general code that fits, `unexpected-token` among them, at the
   span the targeted code will have (`01-language.md`).

### 3.7.4 The run codes

| Code | Raised when | Class | `catch` |
| --- | --- | --- | --- |
| `steps-exceeded` | A charge passes the step limit | `limit` | Passes |
| `allocation-exceeded` | A charge passes the allocation limit | `limit` | Passes |
| `depth-exceeded` | A call or a walk passes the depth limit | `limit` | Passes |
| `deadline-exceeded` | The run passes its deadline | `limit` | Passes |
| `cancelled` | The host cancels the run | `limit` | Passes |
| `missing-variable` | A declared variable is read, and the host did not supply it (3.4.1) | `environment` | Passes |
| `function-panic` | A host function crashes (3.5.3) | `host` | Passes |
| `internal-error` | The implementation itself fails | None | Passes |
| `function-error` | A host function returns an error (3.5.3) | 3.7.6 | Catches |
| `number-range` | A result of arithmetic or of a library entry is out of range or not finite (`01-language.md`); or a host number that cannot enter the language is read (3.4.4) | `range` for arithmetic and library results. `environment` for a host number | Catches |
| `not-conforming` | A value does not conform to a type it is tested against | 3.7.6 | Catches |
| `invalid-argument` | A library entry is given a value it cannot use (`04-library.md`) | `value` | Catches |
| `failed` | The program calls `fail` | `value` | Catches |
| `null-operand` | A null stands where an operation needs a value (`01-language.md`) | 3.7.6 | Catches |
| `wrong-kind` | A value of the wrong kind stands where an operation needs another kind (`01-language.md`) | 3.7.6 | Catches |
| `missing-field` | A read finds no field or key (`01-language.md`) | 3.7.6 | Catches |
| `index-range` | A plain index is outside its list or string (`01-language.md`) | `index` | Catches |
| `divide-by-zero` | A divisor is zero (`01-language.md`) | `divide` | Catches |
| `no-match` | A `match` finds no arm (`01-language.md`) | 3.7.6 | Catches |

1. `catch` decides by the code alone. The last column is that rule. The
   catalog carries it as the field `caught` (3.8).
2. Eight codes pass through `catch`: the five limit codes, `missing-variable`,
   `function-panic` and `internal-error`. The other eleven are caught.
3. A run code is never also a `check` code.
4. No code is added to this list in a later minor version. A later package may
   raise a code of this list at a new place.

### 3.7.5 Codes that no template words

The message of `failed` is the first argument of `fail`, whole and not cut.
The message of `function-error` is the text of the host's error, as the
binding gives it, or, when that error is a Risor diagnostic, the message of the
inner diagnostic (3.5.3), whole and not cut. Every other code has its message
from the catalog (3.8).

### 3.7.6 The class of a run diagnostic

The class depends on whether the program was checked. A failure is **at** a
site as `05-types.md` 18.3 defines it: the site is on the failing node, or on
a node that is its operand, receiver, index, computed key or argument.

| Failure | Class in a checked program | Class in a program compiled without a check |
| --- | --- | --- |
| `null-operand`, `wrong-kind`, `missing-field`, at a `dynamic` site (`05-types.md`) | `dynamic` | `dynamic` |
| `null-operand`, `wrong-kind`, `missing-field`, anywhere else | `environment` | `dynamic` |
| `no-match` | `environment` | `dynamic` |
| `not-conforming`, at a `value` site | `value` | `value` |
| `not-conforming`, anywhere else | `environment` | `value` |
| `function-error`, at a `host` site | `host` | `host` |
| `function-error`, anywhere else | `environment` | `host` |
| `number-range`, from a host number | `environment` | `environment` |
| `number-range`, from arithmetic or a library result | `range` | `range` |
| `missing-variable` | `environment` | `environment` |
| Every other code | As 3.7.4 gives | As 3.7.4 gives |

1. `internal-error` has no class. The field is absent.
2. In a checked program, the class `environment` means that a host value broke
   its declared type, that the host did not supply a declared variable, or
   that a host function or method not marked `!` returned an error.
3. A program cannot see the class. A checked run and an unchecked run of one
   program on the same values give the same value, the same usage, and on
   failure the same code, span and message.

### 3.7.7 Positions and spans

1. A position is a line and a column. Both count from 1.
2. A line ends at U+000A and at nothing else. U+000D is an ordinary
   character.
3. A column counts code points. A tab is one column. A code point above
   U+FFFF is one column.
4. A span is a start position and an end position in the source text. The end
   is exclusive: it is the position just after the last code point of the
   span.
5. A span is written as four numbers: start line, start column, end line, end
   column. Example: `[1, 7, 1, 11]`.
6. Which node or token a span covers is given by `01-language.md` for `parse`
   and `run` codes, and by `05-types.md` for `check` codes.

### 3.7.8 Paths

1. A path is a list of steps from the tested value to the place of a failure.
2. A step is a key, as a string, or a list index, as a whole number from 0.
3. An empty path means that the tested value itself failed.
4. A path has at most 64 steps.

## 3.8 Messages

### 3.8.1 The catalog

1. A message is built from the catalog, `suite/messages.json`, which is part
   of this specification. No implementation writes a message by hand. Each
   generates its table from the file.
2. In Core the catalog has the 19 codes of phase `run`, with 64 templates in
   all. Five templates of `wrong-kind` are the shape test of a method call
   whose method is found only at run time, in this order: `method`, `count`,
   `callback`, `not-callback` and `parameters` (`04-library.md`). In
   `callback` and `not-callback`, `{count}` is the argument's position,
   counted from 1 and not counting the receiver. In `parameters`, it is the
   number of arguments the entry calls the function with. Entries for the other
   phases come with a later package. Each entry has a `phase`, so those entries
   are added without changing the run entries.
3. A run message is a value a program can read and is charged for. It is the
   same in every implementation.
4. A message is one sentence with no full stop at its end.

### 3.8.2 The file

The file is a JSON array. Each element is an entry for one code.

| Field | Holds | Present |
| --- | --- | --- |
| `code` | The code | Always |
| `phase` | `declare`, `parse`, `check` or `run` | Always |
| `since` | The specification version that added the code, as `"3.0"` | Always |
| `caught` | `true` when `catch` catches the code | For a `run` code only |
| `params` | An object that maps each parameter name to its kind (3.8.3) | Always. `{}` when there is none |
| `templates` | An object that maps a template name to its template text | Always |
| `when` | An object that maps each template name to the condition that selects it, in words | When there are two templates or more |
| `cases` | A list of cases in the format of 3.10, with no header | Optional |

1. One code has one entry. Two entries never have the same code.
2. An entry with one template names it `default`.
3. An entry for `failed` or `function-error` has `templates` equal to `{}`
   (3.7.5).
4. A template's name is fixed with its text.
5. Each `fails` line of a library entry in `library.json` names its code, and
   names its template when that code's entry has two templates or more
   (`04-library.md`). A `number-range` failure of an entry names `entry`. An
   `invalid-argument` failure names one of the 14 forms. A `wrong-kind` or
   `missing-field` failure of an entry's own test names the template whose
   condition fits it: `argument`, `whole`, `unordered`, `element`, `result`,
   `key`, `text` or `field`.
6. A template is text with holes. A hole is `{name}`, where `name` is a key of
   `params`. No other brace stands in a template.
7. A parameter is used in a template only when the template's condition gives
   it a value.

### 3.8.3 Kinds of parameter

| Kind | Rendering |
| --- | --- |
| `word` | A name or a field word of the program or of the environment, as written. An operator, by its canonical text: `not in` with one space, whatever stands between the two words in the program |
| `string` | A string, in its JSON form (`01-language.md`), with the quotes |
| `value` | A null, a bool, a number or a string in its JSON form. For any other value, the word `list`, `map` or `opaque` |
| `kind` | What `type(x)` gives for the value (`04-library.md`): `null`, `bool`, `number`, `string`, `list`, `map` or `opaque` |
| `type` | Type text, printed as `05-types.md` prints it |
| `number` | The rendering of a number in `01-language.md` |
| `token` | In the `parse` phase: the token at the span as written, or `end of input` |

1. A rendering longer than 64 code points is cut to its first 61 code points,
   followed by `...`.
2. A parameter is taken from a value, or from the text of the program or of
   the environment. It is never taken from an inferred type.
3. A message does not hold a path, a span, or a suggestion found by search.
   A fix taken by exact text from a table of the specification is not a
   suggestion found by search (`spec/packages/f19-author-feedback.md` 3.4).

### 3.8.4 Stability

1. A `run` message does not change within a major version.
2. A message of another phase may change in a minor version.

## 3.9 Safety and versions

### 3.9.1 The safety contract

A program can read the variables its environment declares, call the functions
and methods its environment declares, and build new values. It can do nothing
else.

| Property | Guaranteed | Not guaranteed |
| --- | --- | --- |
| No I/O | The language and its library read no file, network, clock, environment or random source | What a host function does |
| No mutation | The run never writes to a value it did not create | That a host function does not change its arguments. A result may share memory with host data |
| Determinism | The same program, version, values, host function results and charges, and limits give the same reads and calls of the host, in the same order (3.6.2), and the same value, or the same failure with its code, span and message, and the same usage | A run stopped by its deadline or by cancellation. The span of a limit error |
| Steps | The work of the language and its library is proportional to the steps charged. The run stops at the same point in every implementation and version | The time one step takes. Work in a host function beyond what it charges |
| Allocation | The units of every value the language and its library create in a run never pass the budget. The charge comes before the memory is taken, except where `02-evaluation.md` 6.2 item 3 allows a library entry to build first | Live memory. Host data. What a host function builds without charging |
| Deadline | A run that passes its deadline, or that is cancelled, stops within one test interval of steps | That a blocked host function returns |
| Depth | The implementation's own stack does not overflow on any program or any data | — |
| No crash | A run does not crash or hang on any program or any values. A crash in host code is `function-panic`. A failure inside the implementation is `internal-error` | — |

The limits make accidents cheap. They are not a sandbox for hostile code.

**The stack a binding needs.** Each binding documents the stack that an
optimized build needs to parse a program at the source nesting limit, and to
run at the default depth limit, 200, and at the largest, 400 (3.6.1). It has a
stack test. The test runs each of the deepest cases below at both depth
limits, on a thread whose stack is the documented stack divided by 1.5, and
passes. A binding never answers a program or data within the limits with a
stack overflow. This specification fixes no number of bytes for all bindings.

| Deepest case | What it reaches |
| --- | --- |
| Parse | A program that opens 100 levels of nesting (`01-language.md` 13.1), of every kind of level |
| Calls by name | A chain of `const`-bound lambdas, each calling the one before by name, whose depth count passes the depth limit (`02-evaluation.md` 8.4) |
| Calls that a library entry makes of a lambda | The same chain, where each link calls the one before through `map`, and in a second case through `flatMap`, at a cost of 1 to the depth count for each link: `const f1 = x => [x].map(f0)[0];`, `const f1 = x => [x].flatMap(f0);`. The depth count passes the depth limit |
| A walk | A value nested to the depth limit, compared with `==` and rendered (`02-evaluation.md` 8.4 item 5) |
| Self-recursion, with package F17 | A typed lambda that calls itself by name, and one that gives its own name to `map`, and to `flatMap`, at a cost of 1 to the depth count for each call: `const d = (n: int): int => n <= 0 ? 0 : d(n - 1); d(N)` and the two forms of `spec/packages/f17-recursion.md` 11.6. With N one less than the depth limit the run reaches the limit; with N the limit it passes it |
| Calls through a function parameter, with package F17 | A recursion that goes through a call of a function parameter at every level, `const down = (f: (x: int) => int, n: int): int => n <= 0 ? 0 : f(n - 1); const d = (n: int): int => down(d, n); d(N)`, and a chain of lambdas given at function parameters, each calling the one before, `const r = (f: (x: int) => int, n: int): int => n == 0 ? f(0) : r(y => f(y), n - 1); r(x => x, N)` (`spec/packages/f17-recursion.md` 13.4 item 6). With N the largest whose depth count stays within the limit the run gives its value; with N one more it passes the limit |

The calls through a library entry are in the list because an evaluator spends
more of its own stack on them than on a call by name (informative). Measured on
`main` before they were listed: the TypeScript binding overflowed the default
stack of Node at a depth of about 600 through `map`, and at about 435 in a
browser's Web Worker, and the Rust binding aborted on a thread of 2 MiB at a
depth of 1,000 through `map`. Only calls by name had been tested.

### 3.9.2 Versions

1. A version is one number, `major.minor`, for the grammar, the semantics,
   the cost table, the library and the run messages. Core is version `3.0`.
2. A minor version only adds. It never changes the result or the usage of a
   program that was valid before it.
3. An implementation offers every minor version of its major version, up to
   its newest.
4. An environment states the version it wants (3.3.1). An implementation that
   does not offer it refuses with `unsupported-version`. It never substitutes
   another version.
5. In an environment of an earlier version, the library entries and the
   syntax that a later version added do not exist.

## 3.10 Case files

A case file holds test cases for programs. The conformance suite is a set of
case files, and every implementation runs it with its runner. This section is
the one contract for all runners.

### 3.10.1 The file

1. A case file is JSON text in UTF-8.
2. The file is one JSON object, which is a header and the field `cases`, a list
   of cases. Or the file is one JSON array, which is a list of cases with no
   header.
3. The `cases` of a catalog entry in `messages.json`, and of an entry in
   `library.json`, are a list of cases with no header.
4. A case file nests JSON at most 1,024 levels deep. The top value is level
   1, and each array or object adds one level for the values inside it. A
   reader accepts every file within that depth. A deeper file is invalid.

### 3.10.2 The header

1. The header is every field of the file object except `cases`.
2. The header may hold any field of a case except `name`, `skip` and `expect`.
3. A case is the header with the case's own fields laid over it. A field of
   the case replaces the header's field of the same name, whole. Nothing is
   merged.
4. `source` and `file` count as one field for this rule. A case that gives
   either replaces the header's `source` or `file`.
### 3.10.3 The fields of a case

| Field | Holds | When absent |
| --- | --- | --- |
| `name` | The case's name, a string. Unique in the file | The file is invalid |
| `source` | The program text | Exactly one of `source` and `file` is present after the header rule |
| `file` | A path to a file that holds the program text, relative to the directory of the case file, with `/` between its parts. Spans are positions in that text | |
| `version` | The specification version, as `"3.0"` | The base environment's |
| `env` | One record type in type text. Each field is a declared variable, with its type. Text that is a type but not a record by the grammar of `05-types.md`, such as `"int"`, is `bad-type`, in every implementation | No variable is declared |
| `opaque` | A list of opaque type names | No opaque type is declared |
| `methods` | An object that maps `Type.method` to a stub of that method (3.10.4). The stub's signature is the method's, in type text, without the receiver. A `Type` that `opaque` does not declare is not an invalid file: it is the `declare` error `bad-signature` (3.3.4), and a case may expect it | No method is declared |
| `functions` | Host functions, as stubs (3.10.4) | No function is declared |
| `removed` | A list of the names of removed entries, each written as 3.3.1 says: `["len", "string.repeat", "list.map"]`. A string that names no entry is the `declare` failure `bad-name` (3.3.4), not an invalid file | No entry is removed |
| `reject` | The whole set of rejected check classes, as a list of names | The base environment's set |
| `returns` | The expected result (3.2.3): a type text, or the word `condition` | Nothing is expected |
| `vars` | An object: the value of each variable the case supplies | No variable is supplied |
| `limits` | An object with any of `steps`, `allocation`, `depth`, `chain`, `variants`, `merges` and `source`, each a whole number. Each of the first six given replaces the base environment's limit: `chain`, `variants` and `merges` are the chain length, union variant and map merge limits of 3.6.1. `source` is the source limit of the parse (3.6.1 item 5), from 0 to 1,048,576 | The base environment's limits, and the default source limit |
| `check` | `true` or `false`. `false` says that the case's program is one the type rules reject, on purpose. Every runner then compiles it with the static rules alone (3.2.1, item 4), never with the type rules. Such a case has no `type` or `sites` in `expect`, and a `check` failure it expects has static codes only (3.10.13) | `true` |
| `precondition` | `false`, or `true`. `false` says that the case breaks the precondition on purpose (`05-types.md` 18.4): a value in `vars` or a stub's `result` that breaks its declared type, or a stub with `error` whose signature has no `!` | `true` |
| `skip` | A reason, as a string. The case is not run | The case is run |
| `expect` | What is expected (3.10.6) | The file is invalid |

1. A field that this table does not have makes the file invalid.
2. A case cannot give a deadline.
3. The case's environment is a child of the base environment (3.10.9). Its
   declarations are those of `version`, `env`, `opaque`, `methods`,
   `functions`, `removed`, `reject` and `limits`, except `limits.source`,
   which the runner passes to the parse (3.6.1 item 5).
4. A runner supplies each value of `vars` as a host value: a JSON object as a
   map, an array as a list, and a string, a number, `true`, `false` and `null`
   as the language value of that kind. A key of `vars` whose value is `null`
   supplies null. A field of `env` that `vars` does not name is not supplied.
5. Every JSON number in a case file is read by the rule of text to number in
   `01-language.md`, so it is a floating value. A runner must not read it into
   a 64-bit integer type first. So `1e20` in `vars` enters as a number that is
   not whole, and `9007199254740993` enters as `9007199254740992`. A number
   that reads as an infinity makes the file invalid. So a case cannot hold a
   host number that cannot enter the language.
6. A Core runner accepts `precondition` and does nothing with it. It does not
   test the values of `vars`, or the results of stubs, against their declared
   types. A later package adds that test, which `"precondition": false` turns
   off (3.11). So a case that breaks the precondition on purpose carries
   `"precondition": false` from the start.
7. **Opaque values.** Wherever a case file holds a host value, and wherever it
   holds an expected `value`, a JSON object with exactly one key, `"$opaque"`,
   stands for an opaque value. The host values are the values of `vars`, and
   the `args` and the `result` of a stub's row, at any depth inside a list or a
   map. The value of `"$opaque"` is an object with exactly two keys: `"type"`,
   a name that the case's `opaque` declares, and `"id"`, a whole number of 0
   or more. Example: `{"$opaque": {"type": "Token", "id": 1}}`.
8. Two such objects stand for the same host value exactly when their `type`
   and their `id` are equal. That is the identity test of 3.4.6. So `==` on
   two opaque values in the run, the match of a stub row's `args`, and the
   comparison of a result with `value` all use it.
9. A JSON object that has the key `"$opaque"` and is not of the form of item 7
   makes the file invalid, and so does one whose `type` the case does not
   declare in `opaque`. So a case cannot supply a map whose only key is
   `$opaque`.
10. A runner supplies each opaque value as a host value of the declared
    opaque type, as a binding would (3.4.6). It is read in place like any
    other host value.

This complete case file supplies an opaque value, calls a stubbed method on
it, and passes it to a stubbed host function.

```json
{
  "env": "{tok: Token}",
  "opaque": ["Token"],
  "methods": {
    "Token.owner": {"type": "() => string",
                    "calls": [{"args": [{"$opaque": {"type": "Token", "id": 1}}],
                               "result": "ana"}]}
  },
  "functions": {
    "renew": {"type": "(t: Token) => Token",
              "calls": [{"args": [{"$opaque": {"type": "Token", "id": 1}}],
                         "result": {"$opaque": {"type": "Token", "id": 2}}}]}
  },
  "vars": {"tok": {"$opaque": {"type": "Token", "id": 1}}},
  "cases": [
    {"name": "a method of an opaque type", "source": "tok.owner()",
     "expect": {"value": "ana"}},
    {"name": "an opaque result, compared by identity", "source": "renew(tok)",
     "expect": {"value": {"$opaque": {"type": "Token", "id": 2}}}},
    {"name": "an opaque value is not equal to another one",
     "source": "renew(tok) == tok", "expect": {"value": false}}
  ]
}
```

### 3.10.4 Stubs

A stub is a host function given as a table of rows. The field `functions` maps
a function name to a stub.

| Matter | Rule |
| --- | --- |
| Form | A signature text alone, which is a stub with no rows. Or an object `{"type": signature, "calls": [row, ...]}`. `type` may be left out when the base environment declares the name. `calls` may be left out, which gives no rows |
| A row | An object. `args`: a list of JSON values, optional. Exactly one of `result`, a JSON value, and `error`, a string or a diagnostic object (item 5). Optional: `charge` and `allocate`, two whole numbers of 0 or more |
| Matching | At each call the rows are tried in order. A row with no `args` matches every call. A row with `args` matches when the call has that many arguments and each argument is `==` to the row's value (`01-language.md`). The first row that matches answers |
| Answer | The stub passes the row's `charge` to `charge(steps)`, then the row's `allocate` to `allocate(units)`, then answers. With `result`, it returns the value, supplied as a host value as `vars` are. With `error` a string, it returns an error whose text is the string. With `error` an object, it returns an error that is a Risor diagnostic (3.5.3 item 5): the failure of a run, in the binding's own type for one, with one diagnostic of phase `run`, the object's `code` and `message`, and no span |
| No row matches | The stub returns an error. The case's verdict is `fail` with the difference `functions`, whatever the run then gives. A `try` in the program does not change this |
| Where it is declared | In the case's environment. A name the base environment declares is replaced in the child only. With no `type`, the base's signature is kept and only the implementation is replaced |
| Cost | Matching is the runner's work and charges nothing. A stubbed call costs the one step of any call, plus its row's `charge` steps, plus its row's `allocate` units. So the usage of a case does not depend on the implementation |

1. A stub with `error` gives the run `function-error`, with the class of
   3.7.6: `host` when its signature has `!`. Its message is the string of
   `error`, or the `message` of its object. A stub with `error` whose
   signature has no `!` breaks the precondition, so its case carries
   `"precondition": false` (3.10.3).
2. **A method's stub.** A method of an opaque type, in `methods`, is stubbed
   like a host function, with one difference: the receiver is the first value
   of a row's `args`, and the method's arguments follow it. So a row of a
   method that takes `n` arguments matches a call when its `args` has `n` + 1
   values. A row with no `args` matches every call.
3. A stub's `type` may be left out for a method only when the base
   environment declares that method.
4. A case cannot describe a function that crashes, or one that waits until it
   is cancelled. Each binding tests those with tests of its own.
5. **A diagnostic object** is a JSON object with exactly two keys: `code`, a
   string of lower-case words joined by `-` (the pattern of a code in
   3.10.11), and `message`, a string. Example: `{"error": {"code": "failed",
   "message": "unknown city \"Atlantis\""}}`. It stands for the failure of a
   nested run, so a case can test 3.5.3 items 5 to 7. The code need not be a
   code of 3.7.3: it does not reach the run.
   Package F19 adds a third key, `data` (`spec/packages/f19-author-feedback.md`
   5.3).

### 3.10.5 How a case is run

| Step | What happens | A failure here gives |
| --- | --- | --- |
| 1. Read | The file is read and checked against 3.10.3 and 3.10.11. Each case is laid over the header | The verdict `invalid` for every case of the file |
| 2. Declare | The case's environment is built, as a child of the base environment | The outcome: a failure of phase `declare` |
| 3. Parse | The program is parsed, with the source limit of `limits` | The outcome: a failure of phase `parse` |
| 4. Check | The program is checked against the case's environment, with `returns` as the expected result. With `"check": false`, the static rules alone are applied (3.2.1, item 4), and the type rules are not | The outcome: a failure of phase `check`. Otherwise the check gives a type and sites; the static rules alone give no type and no sites |
| 5. Run | Only when the case has `vars`, or `expect` has `value`, `truthy`, `steps` or `allocated`, or `expect` is a failure of phase `run`. The program is compiled and run, with the values of `vars` | The outcome: a value and its usage, or a failure of phase `run` and its usage |
| 6. Compare | The outcome is compared with `expect` (3.10.7) | The verdict `fail` |

1. A case that does not reach step 5 is only checked. Its outcome is a
   result, with a type and sites and no value.
2. Each case is run on its own. Nothing of one case reaches another.

### 3.10.6 What is expected

`expect` is a result or a failure. A failure has the field `phase`. A result
does not.

| Field of a result | Compared with | How |
| --- | --- | --- |
| `type` | The type the check gives | Both are parsed as type text and compared by structure (`05-types.md`). With package F17, a `Name` that is not an opaque type of the case is compared by its spelling, as an atom (`spec/packages/f17-recursion.md` 12.6) |
| `sites` | The sites the check gives, each an object with `class` and `span` | The whole list, in order |
| `value` | The value of the run | With the language's `==` (`01-language.md`) |
| `truthy` | The truthiness test (3.2.4) applied to the value | Equal, `true` or `false` |
| `steps` | The steps the run charged | Equal |
| `allocated` | The allocation units the run charged | Equal |

| Field of a failure | Compared with | How |
| --- | --- | --- |
| `phase` | The phase of the failure | Equal. A difference is the difference `outcome` |
| `diagnostics` | The diagnostics of the failure | 3.10.7 |
| `steps` | For phase `run`, when the code is not a limit code: the steps the failed run charged | Equal |
| `allocated` | For phase `run`, when the code is not a limit code: the allocation units the failed run charged | Equal |

Each element of `diagnostics` is an object with these fields.

| Field | Required | Compared with |
| --- | --- | --- |
| `code` | Yes | The code. Equal |
| `class` | No | The class. Equal |
| `span` | No | The span, as `[line, column, end line, end column]` in the source text. Equal |
| `path` | No | The path. Equal, step by step |
| `message` | No | The message, whole. Equal, code point by code point |
| `data` | No | The `data`, with the language's `==` |

1. `expect` with `phase` and any of `type`, `sites`, `value` and `truthy` makes
   the file invalid.
2. `steps` and `allocated` in an `expect` whose `phase` is not `run` make the
   file invalid.
3. `steps` and `allocated` in an `expect` whose diagnostic has a limit code
   make the file invalid. The limit codes are `steps-exceeded`,
   `allocation-exceeded`, `depth-exceeded`, `deadline-exceeded` and
   `cancelled`. The usage of such a run is not fixed (3.6.3), and no runner
   compares it.
4. A case that expects an error writes `expect` as a failure:
   `{"phase": "run", "diagnostics": [{"code": "divide-by-zero"}]}`.

### 3.10.7 How the outcome is compared

1. **A field present in `expect` is compared. A field absent from `expect` is
   not.** So `"expect": {}` means: the program checks, and the outcome is a
   result.
2. The outcome kind is compared first. A result where a failure is expected,
   a failure where a result is expected, and a failure of another phase are
   each the difference `outcome`. When `outcome` differs, no other field is
   compared.
3. Numbers compare by value: `2` and `2.0` are equal. The order of keys in a
   map does not matter. Both follow from `==`.
4. `diagnostics` for phase `check` or `run` is compared whole: the same
   number of diagnostics, and each expected one with the actual one at the
   same position. A run failure has one.
5. `diagnostics` for phase `parse` has exactly one element (3.10.10, item
   16). It is compared with the first diagnostic the parser reported. Further
   reported diagnostics are not compared.
6. `diagnostics` for phase `declare` has exactly one element (3.10.10, item
   16). When its code is `reserved-namespace`, `bad-name` or `name-clash`, it
   is compared with each diagnostic reported, in any order, and one of them
   must match it. Further reported diagnostics are not compared, because a
   refused name may come with errors in type text that are not specified
   (3.3.4, item 4). For any other code, the environment has exactly one
   error, and the expected diagnostic is compared with the one reported.
7. For a limit code, `span` is not compared, even when the case gives it.
8. `class` is compared for every code, with one exception. A case states the
   class of the checked program. In a run with the static rules alone
   (3.10.8, items 5 and 6), `class` is not compared for the six codes whose
   class depends on the check (3.7.6): `null-operand`, `wrong-kind`,
   `missing-field`, `no-match`, `not-conforming` and `function-error`. A case
   with `"check": false` states instead the class of the column "not checked" of
   `05-types.md` 18.5, and every runner compares it for every code.
9. For `function-error`, the message is the string of the stub's `error`, or
   the `message` of its diagnostic object. For `failed`, it is the text given
   to `fail`.
10. Step and unit counts are exact, for a result and for a run failure whose
    code is not a limit code. A case states them as whole numbers in `steps`
    and `allocated`. A case may leave either out, and then it is not compared.
    A case that expects a limit code does not state them (3.10.6, item 3).
    An author who wants only a bound gives `limits` instead: a run that
    passes it fails with `steps-exceeded` or `allocation-exceeded`.
11. No field states a tolerance.

### 3.10.8 Verdicts and what a runner reports

1. The verdict of a case is `pass`, `fail`, `skip` or `invalid`.
2. A `fail` carries the list of what differed. Its names are, in this order:
   `outcome`, `type`, `sites`, `value`, `truthy`, `diagnostics`, `steps`,
   `allocated`, `functions`. `diagnostics` is one name for the whole list.
3. A runner reports, for each case, its name and its verdict, and for a
   `fail` the list of what differed. For each difference it should also show
   what was expected and what was found.
4. A case with `skip` has the verdict `skip`, whatever else it holds, if the
   file is valid.
5. **A runner with a type checker** runs each case in one of three ways:
   - A case with `"check": false` is run once, with the static rules alone.
   - A case of `suite/core-check/`, and any case whose `expect` has `type` or
     `sites` or expects a failure of phase `check` with a code that is not
     static (3.10.13), is run once, checked.
   - Every other case, in `suite/core-run/`, in `library.json` and in
     `messages.json`, is run twice: once checked, and once with the static
     rules alone. Both runs are compared with `expect` in full, except
     `class` as 3.10.7 item 8 says. The verdict is `pass` only when both
     runs pass. A `fail` lists every name that differed in either run, once,
     in the order of item 2.
6. **A runner with no type checker,** the lesser case, does not run the
   directory `suite/core-check/`. In any other case file it gives the verdict
   `skip` to a case whose `expect` has `type` or `sites`, or expects a failure
   of phase `check` with a code that is not static. It runs every other case
   once, with the static rules alone, and compares `class` as 3.10.7 item 8
   says.
7. Each implementation publishes, for each directory of the suite, the number
   of cases of each verdict. The counts are of cases, not of runs.

### 3.10.9 The base environment

1. Every case runs in a child of a base environment.
2. The suite's base environment is the default environment: the newest
   version, the default limits, the whole Core library, no variable, no host
   function, no opaque type, and the default set of rejected classes.
3. A binding may let a host run a case file against its own environment as
   the base. Its own host functions are then used except those the file
   stubs, and its own variables are supplied for names that `vars` does not
   give.

### 3.10.10 When a file is invalid

Each of these makes the file invalid, and every case of the file has the
verdict `invalid`.

1. Text that is not JSON, or an object that repeats a key.
2. A file that is neither an object with `cases` nor an array.
3. A field that 3.10.3 does not list, in the header, in a case, in `expect`,
   in a diagnostic, in a stub or in a row. The fields of each are exactly those
   this section names.
4. A field of the wrong JSON type, as the schema of 3.10.11 gives.
5. A case with no `name`, or a name used twice in the file.
6. A case with no `expect`.
7. A case with neither `source` nor `file`, or with both, after the header
   rule.
8. A `file` that cannot be read.
9. A key of `vars` that is not a field of `env`.
10. A stub row with both `result` and `error`, or with neither. An `error`
    that is neither a string nor a diagnostic object of 3.10.4 item 5.
11. A stub with no `type`, for a function or a method the base environment
    does not declare. A stub with no `type` whose name is a library entry is
    among these: a library entry is not a host function.
12. An `expect` that breaks 3.10.6, item 1, 2 or 3: a failure with `type`,
    `sites`, `value` or `truthy`; `steps` or `allocated` on a failure whose
    phase is not `run`; or `steps` or `allocated` on a failure whose
    diagnostic has a limit code.
13. A JSON number that reads as an infinity.
14. A JSON object with the key `"$opaque"`, where a host value or `value`
    stands, that is not of the form of 3.10.3, item 7, or whose `type` the case
    does not declare in `opaque` (3.10.3, item 9).
15. JSON nested deeper than 1,024 levels (3.10.1, item 4).
16. An `expect` of phase `parse` or `declare` whose `diagnostics` has more than
    one element. Only the first `parse` diagnostic is specified, and the order
    of `declare` diagnostics is not. A case that expects phase `declare` pins
    one error of its environment (3.10.7, item 6).
17. A case with `"check": false` whose `expect` has `type` or `sites`, or
    expects a failure of phase `check` with a code that is not static
    (3.10.13).
18. A `removed` that is not a list of strings.

### 3.10.11 JSON Schema of a case file

The schema gives the shape of the file. The rules of 3.10.2 and 3.10.10 that
it cannot express still apply: the header rule, the one of `source` and `file`
after it, unique names, keys of `vars`, stubs without `type`, the `type` of
an opaque value being a name the case declares, the depth of 3.10.1, item 4,
and the rules for `"check": false` when `check` stands in the header, and for
the static codes.

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "Risor case file, Core",
  "oneOf": [
    {"type": "array", "items": {"$ref": "#/$defs/case"}},
    {"allOf": [
      {"$ref": "#/$defs/fields"},
      {"type": "object",
       "required": ["cases"],
       "properties": {
         "cases": {"type": "array", "items": {"$ref": "#/$defs/case"}}},
       "propertyNames": {"enum": [
         "cases", "source", "file", "version", "env", "opaque", "methods",
         "functions", "reject", "returns", "vars", "limits",
         "precondition", "check", "removed"]}}
    ]}
  ],
  "$defs": {
    "fields": {
      "type": "object",
      "properties": {
        "source": {"type": "string"},
        "file": {"type": "string", "minLength": 1},
        "version": {"type": "string", "pattern": "^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$"},
        "env": {"type": "string"},
        "opaque": {"type": "array", "items": {"type": "string"}},
        "methods": {
          "type": "object",
          "propertyNames": {"pattern": "^[A-Z][A-Za-z0-9_]+\\.[A-Za-z_][A-Za-z0-9_]*$"},
          "additionalProperties": {"$ref": "#/$defs/stub"}},
        "functions": {
          "type": "object",
          "additionalProperties": {"$ref": "#/$defs/stub"}},
        "reject": {"type": "array", "items": {"type": "string"}},
        "returns": {"type": "string"},
        "vars": {"type": "object",
                 "additionalProperties": {"$ref": "#/$defs/hostValue"}},
        "limits": {"$ref": "#/$defs/limits"},
        "precondition": {"type": "boolean"},
        "check": {"type": "boolean"},
        "removed": {"type": "array", "items": {"type": "string"}}
      }
    },
    "case": {
      "allOf": [
        {"$ref": "#/$defs/fields"},
        {"type": "object",
         "required": ["name", "expect"],
         "properties": {
           "name": {"type": "string"},
           "skip": {"type": "string"},
           "expect": {"$ref": "#/$defs/expect"}},
         "propertyNames": {"enum": [
           "name", "source", "file", "version", "env", "opaque", "methods",
           "functions", "reject", "returns", "vars", "limits",
           "precondition", "check", "removed", "skip", "expect"]}},
        {"if": {"type": "object", "required": ["check"],
                "properties": {"check": {"const": false}}},
         "then": {"properties": {"expect": {"not": {"anyOf": [
           {"required": ["type"]}, {"required": ["sites"]}]}}}}}
      ]
    },
    "limits": {
      "type": "object",
      "properties": {
        "steps": {"type": "integer", "minimum": 0},
        "allocation": {"type": "integer", "minimum": 0},
        "depth": {"type": "integer", "minimum": 1, "maximum": 400},
        "chain": {"type": "integer", "minimum": 1, "maximum": 256},
        "variants": {"type": "integer", "minimum": 1, "maximum": 256},
        "merges": {"type": "integer", "minimum": 0, "maximum": 32},
        "source": {"type": "integer", "minimum": 0, "maximum": 1048576}
      },
      "additionalProperties": false
    },
    "stub": {
      "oneOf": [
        {"type": "string"},
        {"type": "object",
         "properties": {
           "type": {"type": "string"},
           "calls": {"type": "array", "items": {"$ref": "#/$defs/row"}}},
         "additionalProperties": false}
      ]
    },
    "row": {
      "type": "object",
      "properties": {
        "args": {"type": "array", "items": {"$ref": "#/$defs/hostValue"}},
        "result": {"$ref": "#/$defs/hostValue"},
        "error": {"oneOf": [
          {"type": "string"},
          {"type": "object",
           "required": ["code", "message"],
           "properties": {
             "code": {"type": "string", "pattern": "^[a-z]+(-[a-z0-9]+)*$"},
             "message": {"type": "string"}},
           "additionalProperties": false}]},
        "charge": {"type": "integer", "minimum": 0},
        "allocate": {"type": "integer", "minimum": 0}
      },
      "oneOf": [
        {"required": ["result"], "not": {"required": ["error"]}},
        {"required": ["error"], "not": {"required": ["result"]}}
      ],
      "additionalProperties": false
    },
    "span": {
      "type": "array",
      "items": {"type": "integer", "minimum": 1},
      "minItems": 4,
      "maxItems": 4
    },
    "count": {"type": "integer", "minimum": 0},
    "hostValue": {
      "if": {"type": "object", "required": ["$opaque"]},
      "then": {"$ref": "#/$defs/opaque"},
      "else": {"anyOf": [
        {"type": ["null", "boolean", "number", "string"]},
        {"type": "array", "items": {"$ref": "#/$defs/hostValue"}},
        {"type": "object",
         "additionalProperties": {"$ref": "#/$defs/hostValue"}}]}
    },
    "opaque": {
      "type": "object",
      "required": ["$opaque"],
      "additionalProperties": false,
      "properties": {
        "$opaque": {
          "type": "object",
          "required": ["type", "id"],
          "additionalProperties": false,
          "properties": {
            "type": {"type": "string", "pattern": "^[A-Z][A-Za-z0-9_]+$"},
            "id": {"type": "integer", "minimum": 0}}}}
    },
    "limitCode": {"enum": [
      "steps-exceeded", "allocation-exceeded", "depth-exceeded",
      "deadline-exceeded", "cancelled"]},
    "noUsage": {"not": {"anyOf": [
      {"required": ["steps"]}, {"required": ["allocated"]}]}},
    "expect": {
      "oneOf": [
        {"$ref": "#/$defs/result"},
        {"$ref": "#/$defs/failure"}
      ]
    },
    "result": {
      "type": "object",
      "properties": {
        "type": {"type": "string"},
        "sites": {
          "type": "array",
          "items": {
            "type": "object",
            "required": ["class", "span"],
            "properties": {
              "class": {"enum": ["dynamic", "index", "divide", "value", "host"]},
              "span": {"$ref": "#/$defs/span"}},
            "additionalProperties": false}},
        "value": {"$ref": "#/$defs/hostValue"},
        "truthy": {"type": "boolean"},
        "steps": {"$ref": "#/$defs/count"},
        "allocated": {"$ref": "#/$defs/count"}
      },
      "additionalProperties": false
    },
    "failure": {
      "type": "object",
      "required": ["phase", "diagnostics"],
      "properties": {
        "phase": {"enum": ["declare", "parse", "check", "run"]},
        "diagnostics": {
          "type": "array",
          "minItems": 1,
          "items": {"$ref": "#/$defs/diagnostic"}},
        "steps": {"$ref": "#/$defs/count"},
        "allocated": {"$ref": "#/$defs/count"}
      },
      "allOf": [
        {"if": {"properties": {"phase": {"not": {"const": "run"}}}},
         "then": {"$ref": "#/$defs/noUsage"}},
        {"if": {"properties": {"phase": {"enum": ["parse", "declare"]}}},
         "then": {"properties": {"diagnostics": {"maxItems": 1}}}},
        {"if": {"properties": {"diagnostics": {"contains": {
           "type": "object", "required": ["code"],
           "properties": {"code": {"$ref": "#/$defs/limitCode"}}}}}},
         "then": {"$ref": "#/$defs/noUsage"}}
      ],
      "additionalProperties": false
    },
    "diagnostic": {
      "type": "object",
      "required": ["code"],
      "properties": {
        "code": {"type": "string", "pattern": "^[a-z]+(-[a-z0-9]+)*$"},
        "class": {"enum": [
          "constant-condition", "dynamic", "index", "divide", "value", "host",
          "environment", "range", "limit"]},
        "span": {"$ref": "#/$defs/span"},
        "path": {
          "type": "array",
          "maxItems": 64,
          "items": {"oneOf": [
            {"type": "string"},
            {"type": "integer", "minimum": 0}]}},
        "message": {"type": "string"},
        "data": true
      },
      "additionalProperties": false
    }
  }
}
```

### 3.10.12 Five example cases

This is one complete case file. Its header declares two variables and one
stubbed host function. Each case lays its own fields over the header.

```json
{
  "env": "{order: {total: float, coupon: string | null}, d: int}",
  "functions": {
    "rate": {"type": "(code: string) => float !",
             "calls": [{"args": ["SAVE10"], "result": 0.1},
                       {"error": "unknown coupon"}]}
  },
  "returns": "float",
  "cases": [
    {"name": "a known coupon gives its rate",
     "source": "order.total * (1 - rate(order.coupon ?? \"none\"))",
     "vars": {"order": {"total": 200, "coupon": "SAVE10"}, "d": 1},
     "expect": {"type": "float", "value": 180}},

    {"name": "an unknown coupon fails the run with the stub's text",
     "source": "order.total * (1 - rate(order.coupon ?? \"none\"))",
     "vars": {"order": {"total": 200, "coupon": "NOPE"}, "d": 1},
     "expect": {"phase": "run",
                "diagnostics": [{"code": "function-error", "class": "host",
                                 "message": "unknown coupon"}]}},

    {"name": "a caught error is charged for its value and its message",
     "source": "try { 1 / d } catch (err) { err.message }",
     "returns": "float | string",
     "vars": {"d": 0},
     "expect": {"type": "float | string",
                "value": "the divisor of / is zero",
                "steps": 3, "allocated": 10}},

    {"name": "a misspelled field is a check error",
     "source": "order.totl * 2",
     "expect": {"phase": "check",
                "diagnostics": [{"code": "no-field", "span": [1, 7, 1, 11]}]}},

    {"name": "a reserved word cannot be bound",
     "source": "const match = 1; match",
     "returns": "int",
     "expect": {"phase": "parse",
                "diagnostics": [{"code": "reserved-word",
                                 "span": [1, 7, 1, 12]}]}}
  ]
}
```

1. The first case states no counts, so none is compared.
2. The second case states the class `host`. A runner compares it only after
   a check.
3. The third case states exact counts. `02-evaluation.md` gives them: one step
   for `/`, one step and one unit for a message under 64 units of weight, nine
   units for the error value's map, and one step for the read of
   `err.message`.
4. The fourth case is only checked: it has no `vars`, and its `expect` names
   nothing that only a run gives.
5. The fifth case gives a `parse` failure. It states the code, which is a Core
   code, and the span, and leaves the message out: the catalog's `parse`
   templates come with a later package.

### 3.10.13 The suite's directories

The Core cases of the suite are in two directories, by what a case needs.

| Directory | Holds |
| --- | --- |
| `suite/core-run/` | Cases that every Core implementation passes with no type checker, and those with `"check": false` |
| `suite/core-check/` | Every Core case that needs the type checker |

A case belongs in `suite/core-run/` only when all of these hold:

1. Its `expect` has neither `type` nor `sites`.
2. A failure of phase `check` that it expects has static codes only.
3. A failure of phase `declare` that it expects is one that the grammar of
   type text alone finds (3.3.1, item 2).
4. Its program, checked by the full checker against its environment, has no
   diagnostic other than those it expects. This rule does not bind a case
   with `"check": false`.

The **static codes** are the twelve codes of the static rules of
`01-language.md`: `undefined-name`, `undefined-function`, `call-of-parameter`,
`lambda-to-lambda`, `not-a-value`, `arity`, `duplicate-name`,
`shadows-namespace`, `duplicate-key`, `duplicate-case`, `unreachable-arm` and
`recursion-needs-types`.
`arity` is static for a call by name only. On a method call it is a type rule,
so a case that expects `arity` on a method call belongs in
`suite/core-check/`. A package's chapter may name more static codes for its own
directory, as F4 6.1 item 4, F16 3.1 item 11 and F17 13.8 do.

## 3.11 What packages add

These parts of the host contract and of the case format are not in Core. Each
comes with a package of the specification, and adds without changing anything
above. A package's chapter is the home of its rules: this table only points.

| Package | Adds | Chapter |
| --- | --- | --- |
| F1, host types | The declaration of a variable's type by JSON Schema (a row of 3.3.1), the environment's description, the contract for a type taken from a host type. The case field `schemas`, the result field `description` | `spec/packages/f01-host-types.md` |
| F2, templates and analysis | The stages of template parsing and of analysis. The case field `template`, the result field `analysis` | `spec/packages/f02-templates-analysis.md` |
| F3, string forms | Nothing in the host contract. Its cases use Core's format | `spec/packages/f03-strings.md` |
| F4, checked conversion | The declaration of a named type, and the case field `types`. The conformance function and its step limit, and the case of the second kind, with the field `conform` and its `limit` | `spec/packages/f04-conversion.md` |
| F5, tagged unions | Nothing in the case format. A union in declared type text, from the branches of a schema, and in a description | `spec/packages/f05-unions.md` |
| F6, opt-in groups | The declaration that turns a group on: `json`, `time`, `math`, `base64`. The case field `groups`, and the result field `json`, which compares the binding's JSON text of a result (3.2.4) | `spec/packages/f06-groups.md` |
| F7, queries | Three run-phase templates, in a catalog file of their own, `suite/messages-queries.json`. A package's templates never enter `suite/messages.json` | `spec/packages/f07-queries.md` 11 |
| F10, config files | The expected result given by a JSON Schema, with the option `closed`; the load of a config and the decode of its result into host types. The case fields `returnsSchema` and `load`, and `"span": null` in an expected diagnostic of a load | `spec/packages/f10-config.md` |
| F13, math functions | Nothing in the host contract: eleven entries of the group `math` | `spec/packages/f13-math.md` |
| F8, errors, second part | The trace of a run diagnostic, and the field `trace` in an expected diagnostic. The three renderings, the field `rendered` and the `render` case. The `parse` and `check` templates of the catalog, in `suite/messages-parse.json` and `suite/messages-check.json`, and `message` in an expected parse or check diagnostic. `ConformAll`, with `max` and `failures` in a conform case | `spec/packages/f08-errors.md` |
| F9, testing for authors | Testing the fixtures of a case against their declared types, which `"precondition": false` turns off. Cases that test a runner: the fields `runner`, `update` and `program`, and an `expect` of verdicts. Update mode. Case files written as programs. The report text. The command `risor test` | `spec/packages/f09-testing.md` |
| F14, host facts | The declaration of a host fact: a statement about the values of an environment's variables beyond their types, part of the precondition. Its one kind, `someNotNull`. The case field `facts`, and a key of the description | `spec/packages/f14-host-facts.md` |
| F16, entry points | Slice D1: type lines and annotations; the check code `name-clash`, in `suite/messages-entry-points.json`; with F12, the hover kind `type`. Slice D3: doc comments as descriptions; `SchemaOf`; `Doc` on a host function, a method and an opaque type; the case field `docs` and the result field `schema` (F16 11.8). Slice D2: `export const` entry points, programs with no result, the Call stage, `Entries`, the check code `bad-export` (four templates), the `declare` codes `no-result` and `no-input-record`, and the case fields `entry`, `args`, `input`, `entryReturns` and result field `entries` (F16 12) | `spec/packages/f16-entry-points.md` |
| F17, recursion and guards | Nothing in the host contract or the case format. A guard on a `match` arm, and the library function `walk`, whose record is in `suite/library-recursion.json`. A typed lambda that calls itself, and three deepest cases of the stack test of 3.9.1. Parameters with a function type, two more deepest cases of that test, and five check templates in a catalog file of its own, `suite/messages-recursion.json`; in its directory and that file, `arg-mismatch` is a static code. Recursive named types in an environment and in its description, with the check code `circular-type` and the template `check-limit` `pairs` in that file (F17 12.4, 9) | `spec/packages/f17-recursion.md` |
| F19, feedback to authors | Hints in four check messages, from the `wrong` lists of the library and the table `suite/foreign-names.json`; the parse codes `async-await` and `statement-sequence`; the templates of `maybe-absent` `pattern`, in a catalog file of its own, `suite/messages-feedback.json`. The `data` of a host error that is a Risor diagnostic, the key `cause` in the JSON form, and the key `data` of a stub's diagnostic object (3.10.4 item 5) | `spec/packages/f19-author-feedback.md` |
| F12, tools | The formatter and the assist stage (completion and hover), each a call in every binding. The case fields `format`, `formatTemplate`, `complete` and `hover`, and the results `formatted`, `completion` and `hover`. The contract of the command line program | `spec/packages/f12-tools.md` |

1. The cases of a package are in a directory of their own, and its library
   records in a file of their own; `suite/README.md` lists them. A runner
   reports each directory by itself (3.10.8).
2. A runner runs only the directories of the packages its implementation
   offers. The packages are offered in a fixed order, each only with all
   before it: F3, F1, F2, F4, F5, F6, F7, F8, F9, F10, F11, F13, F14, F16
   slice D1, F17, F16 slice D3, F19, F16 slice D2, F12. So a package's cases
   may use what an earlier package adds. F16 holds slices D1, D3 and D2 of its
   plan. A later slice of F16 takes a place of its own after F17, in the order
   the slices are built, and a later step of F17 extends F17 in its place
   (`spec/packages/f16-entry-points.md` 1.4,
   `spec/packages/f17-recursion.md` 1.4). F11 is a binding's typed layer: a
   faster path for the binding's own typed data, which changes no result. It
   has no chapter, no row above and no cases. A binding that reads its host's
   data in place has nothing to add, and offers F11 when it offers F10.
3. For a runner, a field of a package it does not offer is a field 3.10.3
   does not list, so a file that uses it is invalid (3.10.10).
4. **Files named `until-fNN-`.** A case whose outcome package `NN` changes
   stands in a file whose name begins `until-fNN-`, in the directory where the
   case belongs. A runner whose implementation offers package `NN` does not
   run that file. Every other runner runs it as any file of its directory.
   So a case holds for exactly the implementations it is true of, and an
   implementation that has not reached a package keeps the cases that pin
   what it does.
5. Package `NN` holds a case with the same text for each case of an
   `until-fNN-` file, with the package's outcome. An `until-fNN-` file is
   deleted when every implementation offers package `NN`.
6. No other case is removed or changed by a package.
7. In a package's directory, a file whose name ends `-check.json` holds the
   cases that need the type rules, as `suite/core-check/` does for Core:
   each is run once, checked. A case that expects a code which is static
   elsewhere, such as `arity` on a method call, stands there. Every other
   file of the directory is run as `suite/core-run/` is (3.10.8).
