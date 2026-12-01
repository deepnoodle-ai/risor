package risor

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/check"
)

// mapCheckOutcome is what a check gives, as text: the diagnostics of the
// error, or the result type and the sites.
func mapCheckOutcome(t *testing.T, e *Env, src string, opts ...CheckOption) string {
	t.Helper()
	x, err := Parse(src)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, src)
	}
	r, err := e.Check(x, opts...)
	if err != nil {
		var re *Error
		if !errors.As(err, &re) {
			t.Fatalf("check: %v", err)
		}
		return fmt.Sprintf("%+v", re.Diagnostics)
	}
	return fmt.Sprintf("%s %+v", r.Type, r.Sites)
}

// The pool of the map literal tests: operands of a spread, values of an
// entry, and keys, with records that give a key surely, maybe or not at all,
// records with a rest, any, null and never.
var (
	mapFitVars = []Decl{
		Var("a", "any"), Var("n", "null"), Var("r1", "{p: int, q?: string}"),
		Var("r2", "{p: string, ...int}"), Var("r3", "map<any>"), Var("r4", "map<int>"),
		Var("r5", "{q: int} | null"), Var("r6", "{p: int, q: int}"), Var("r7", "{s?: any}"),
		Var("s", "string"),
	}
	mapFitSpreads = []string{"a", "a", "a", "a", "n", "r1", "r1", "r2", "r3", "r4", "r4", "r5", "r6", "r6", "r7", "{p: 1}", "{}", `{q: "x"}`}
	mapFitValues  = []string{"1", `"x"`, "null", "a", "true", "r6.p"}
	mapFitKeys    = []string{"p", "q", "s", "t", "k"}
)

// mapLitText writes a random map literal of the pool, each key written
// once.
func mapLitText(rng *rand.Rand, computed bool) string {
	keys := append([]string(nil), mapFitKeys...)
	rng.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
	var b strings.Builder
	b.WriteString("{")
	for i, n := 0, rng.Intn(9); i < n; i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		switch k := rng.Intn(10); {
		case k < 5:
			fmt.Fprintf(&b, "...%s", mapFitSpreads[rng.Intn(len(mapFitSpreads))])
		case k == 5 && computed:
			fmt.Fprintf(&b, "[s]: %s", mapFitValues[rng.Intn(len(mapFitValues))])
		case len(keys) > 0:
			fmt.Fprintf(&b, "%s: %s", keys[0], mapFitValues[rng.Intn(len(mapFitValues))])
			keys = keys[1:]
		default:
			b.WriteString("...a")
		}
	}
	b.WriteString("}")
	return b.String()
}

// A map literal fitted to a record or a map finds the contributors of each
// key from an index of the entries built once, and visits a spread of any
// only where the visit changes something (check.PlainFit off), not by a scan
// of every entry for each key (05-types.md 15.1). Random literals of entries
// and spreads of every sort, fitted to random records and maps as the
// result (a fit through any is a site) and as an annotation (a fit through
// any fails), give the outcome of the plain rule.
func TestMapFitMatchesPlainRule(t *testing.T) {
	e, err := NewEnv(mapFitVars...)
	assert.NoError(t, err)
	wants := []string{
		"{p: int, q?: string}", "{p: int, q: int, ...string}", "map<int>", "map<any>",
		"{p?: int, s: string}", "{p: any, q: int}", "map<string>", "{p: int}", "{}",
		"{p?: any, q?: any, s?: any, t?: any, k?: any}", "{p: int, ...any}",
		`{k: "a", p: int} | {k: "b", q: string}`,
	}
	rng := rand.New(rand.NewSource(767))
	trials := 3000
	if testing.Short() {
		trials = 200
	}
	defer func() { check.PlainFit = false }()
	for trial := 0; trial < trials; trial++ {
		lit := mapLitText(rng, false)
		want := wants[rng.Intn(len(wants))]
		src, opts := lit, []CheckOption{Expect(want)}
		if rng.Intn(2) == 0 {
			src, opts = "const r: "+want+" = "+lit+";\nr", nil
		}
		check.PlainFit = true
		plain := mapCheckOutcome(t, e, src, opts...)
		check.PlainFit = false
		got := mapCheckOutcome(t, e, src, opts...)
		assert.Equal(t, got, plain, "%s against %s", src, want)
	}
}

// The record type of a map literal notes a merge with any (4.3) and makes
// the fields any once, at the next merge with a record or at the end
// (check.PlainMapLit off), not for each spread. Random literals of entries,
// computed keys and spreads give the type and diagnostics of the plain
// rule, and so do literals that spread any between their entries.
func TestMapLitMatchesPlainRule(t *testing.T) {
	e, err := NewEnv(mapFitVars...)
	assert.NoError(t, err)
	rejecting, err := NewEnv(append(append([]Decl(nil), mapFitVars...), Reject("dynamic"))...)
	assert.NoError(t, err)
	rng := rand.New(rand.NewSource(768))
	trials := 3000
	if testing.Short() {
		trials = 200
	}
	defer func() { check.PlainMapLit = false }()
	for trial := 0; trial < trials; trial++ {
		src := mapLitText(rng, true)
		env := e
		if rng.Intn(4) == 0 {
			env = rejecting
		}
		check.PlainMapLit = true
		plain := mapCheckOutcome(t, env, src)
		check.PlainMapLit = false
		got := mapCheckOutcome(t, env, src)
		assert.Equal(t, got, plain, "%s", src)
	}
}

// With no facts in force before a spine of && and ||, the facts for the
// right operands are the facts of the left ones, one list extended once
// (check.PlainSpineFacts off), not two lists each extended. Random chains of
// tests and reads that the tests narrow, at the top and under a test, give
// the outcome of the plain rule.
func TestSpineFactsMatchPlainRule(t *testing.T) {
	e, err := NewEnv(
		Var("x", "any"), Var("n", "{q: int} | null"), Var("m", "any"), Var("c", "bool"),
		Var("u", `{kind: "a", p: int} | {kind: "b", q: string}`),
	)
	assert.NoError(t, err)
	pool := []string{
		"x is int", "x is string", "x != null", "x + 1 > 0", "x.length > 0", "n != null", "n.q > 0",
		"n?.q == 1", `u.kind == "a"`, `u.kind != "a"`, "u.p > 0", `u.q == "z"`, "m.a is int",
		"m.a + 1 > 0", "m.b != null", "m.b.c == 1", "c", "!c", "(x is int || x is string)",
		"(m.a is int && m.b is int)", "!(x is int)",
	}
	rng := rand.New(rand.NewSource(769))
	trials := 2000
	if testing.Short() {
		trials = 200
	}
	defer func() { check.PlainSpineFacts = false }()
	for trial := 0; trial < trials; trial++ {
		var b strings.Builder
		for i, n := 0, 1+rng.Intn(7); i < n; i++ {
			if i > 0 {
				b.WriteString([]string{" && ", " && ", " || "}[rng.Intn(3)])
			}
			b.WriteString(pool[rng.Intn(len(pool))])
		}
		var src string
		switch rng.Intn(3) {
		case 0:
			src = b.String()
		case 1:
			src = "if (" + b.String() + ") { [x, n, m.a, u] } else { [x, n, m.b, u] }"
		default:
			src = "x != null && (" + b.String() + ")"
		}
		check.PlainSpineFacts = true
		plain := mapCheckOutcome(t, e, src)
		check.PlainSpineFacts = false
		got := mapCheckOutcome(t, e, src)
		assert.Equal(t, got, plain, "%s", src)
	}
}

// A fact added after the same facts as before is the same appFact
// (check.PlainApplied off), so two lists of facts that are one list share
// the memos of apply and the types it gives. Random lists whose items
// repeat a few chains of tests, under a common history of tests, give the
// outcome of the plain rule.
func TestAppliedFactsMatchPlainRule(t *testing.T) {
	e, err := NewEnv(Var("x", "any"), Var("y", "any"), Var("n", "{q: int} | null"))
	assert.NoError(t, err)
	pre := `type Un = {k: "a", v: int} | {k: "b", v: string} | {k: "c", w: int} | {k: "d", v: bool} | {k: "e"};
const u = x as Un;
`
	tests := []string{
		`u.k != "a"`, `u.k != "b"`, `u.k == "c"`, `u.k != "d"`, `u.k == "a" || u.k == "b"`, `u.k != "e"`,
		"y is int", "y is string", "!(y is int)", "y != null", "n != null", "n.q > 0", "u is {k: \"a\", v: int}",
	}
	reads := []string{"u.v", "u", "u.k", "y", "n", "u.w", "y + 1", "n.q"}
	rng := rand.New(rand.NewSource(770))
	trials := 1500
	if testing.Short() {
		trials = 150
	}
	defer func() { check.PlainApplied = false }()
	for trial := 0; trial < trials; trial++ {
		chain := func(n int) string {
			var b strings.Builder
			for i := 0; i < n; i++ {
				b.WriteString(tests[rng.Intn(len(tests))] + " && ")
			}
			return b.String()
		}
		arms := make([]string, 1+rng.Intn(3))
		for i := range arms {
			arms[i] = chain(rng.Intn(4))
		}
		var items []string
		for i, n := 0, 1+rng.Intn(8); i < n; i++ {
			items = append(items, arms[rng.Intn(len(arms))]+reads[rng.Intn(len(reads))])
		}
		src := pre + chain(rng.Intn(4)) + "[" + strings.Join(items, ", ") + "]"
		if rng.Intn(2) == 0 {
			src = pre + "if (" + chain(rng.Intn(3)) + "true) { [" + strings.Join(items, ", ") + "] } else { [" + strings.Join(items, ", ") + "] }"
		}
		check.PlainApplied = true
		plain := mapCheckOutcome(t, e, src)
		check.PlainApplied = false
		got := mapCheckOutcome(t, e, src)
		assert.Equal(t, got, plain, "%s", src)
	}
}
