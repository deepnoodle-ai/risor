package risor

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/check"
)

// A run of || or ?? in a left spine is joined at once (check.PlainRuns
// off), and each node of it is not tested alone. The type of each node is
// Join(Truthy(a), b) or Join(Nonnull(a), b), tested at it (05-types.md
// 20.6, 20.7), and with constant-condition rejected the left operand of
// each || is tested (4.4). Random spines mix operands of every kind:
// null, "", empty lists and records, records with a rest, a union, and
// large shared types whose Joins pass the limit or not. The check with
// runs gives the diagnostics and type of the check with none, with
// constant-condition rejected and not.
func TestSpineRunsMatchPlainRule(t *testing.T) {
	vars := []Decl{
		Var("c", "bool"), Var("x", "any"), Var("s", "string"), Var("v", "{...int}"),
		Var("n", "{q: int} | null"), Var("u", `{kind: "a", p: int} | {kind: "b", q: string}`),
		Var("o", `{q?: int}`), Var("l", "int[]"),
	}
	rejecting, err := NewEnv(vars...)
	assert.NoError(t, err)
	open, err := NewEnv(append(vars, Reject())...)
	assert.NoError(t, err)
	var pre strings.Builder
	for _, p := range []struct{ name, leaf string }{{"a", "1"}, {"b", `"z"`}} {
		fmt.Fprintf(&pre, "const %s0 = {l: %s, r: %s};\n", p.name, p.leaf, p.leaf)
		for k := 1; k <= 14; k++ {
			fmt.Fprintf(&pre, "const %s%d = {l: %s%d, r: %s%d};\n", p.name, k, p.name, k-1, p.name, k-1)
		}
	}
	pool := []string{
		"x", "s", "1", "0", "null", "true", "false", `"a"`, `""`, "v", "n", "u", "o", "l",
		"[x]", "[]", "{}", "[a13]", "n.q", "n?.q", "u.kind", "o.q",
		"{f: x}", "{f: 1}", "{f: s}", `{f: "a"}`, "{f: v}", "{q: 1}", "{q: 2, r: 1}",
		"{f: {k0: a14}}", "{f: {k1: a14}}", "{f: {k0: a13}}", "{f: {k1: a13}}", "{f: {k2: a13}}",
		"{k0: a14}", "{k1: a14}", "{k2: a12}", "a14", "a13", "b13",
		"{...v, k0: 1}", "{[s]: b12}", "{k0: a12, k1: a12, k2: a12, k3: a12}",
		`{kind: "a", p: 1}`, `{kind: "c"}`, "{}.zz",
	}
	// ?? does not mix with || and && without parentheses (02 2.8).
	families := [][]string{{"||", "||", "||", "&&", "+"}, {"??"}, {"??", "??", "+"}}
	fixed := [][]string{
		// The run starts after a nullable left operand.
		{"n", "||", "{a0: 1}", "||", "{a1: 1}", "||", "{a2: 1}"},
		{"n", "??", "{a0: 1}", "??", "{a1: 1}", "??", "{a2: 1}"},
		// Records that each require a key: each || but the last is
		// always truthy until a Join makes the key optional.
		{"{q: 1}", "||", "{q: 2, r: 1}", "||", "{q: 3}", "||", "{r: 1}", "||", "{q: 1}"},
		// A left operand of type never is not tested; the Join after it is.
		{"{}.zz", "||", "{q: 1}", "||", "{q: 2}", "||", "1"},
		// Sizes that add up past the limit, with a Join that does or not.
		{"{f: {k0: a13}}", "||", "{f: {k1: a13}}", "||", "{f: {k2: a13}}", "||", "{f: {k0: a13}}"},
		{"{k0: a14}", "??", "{k1: a14}", "??", "1"},
		{"{k0: a12, k1: a12, k2: a12, k3: a12}", "||", "{[s]: b12}", "||", "x"},
	}
	rng := rand.New(rand.NewSource(762))
	trials := 1500
	if testing.Short() {
		trials = 100
	}
	defer func() { check.PlainRuns = false }()
	for trial := 0; trial < len(fixed)+trials; trial++ {
		var parts []string
		if trial < len(fixed) {
			parts = fixed[trial]
		} else {
			parts = []string{pool[rng.Intn(len(pool))]}
			ops := families[rng.Intn(len(families))]
			op := ops[rng.Intn(len(ops))]
			for k := 1 + rng.Intn(8); k > 0; k-- {
				if rng.Intn(4) == 0 {
					op = ops[rng.Intn(len(ops))]
				}
				parts = append(parts, op, pool[rng.Intn(len(pool))])
			}
		}
		src := pre.String() + strings.Join(parts, " ")
		for _, e := range []*Env{rejecting, open} {
			check.PlainRuns = true
			want := checkConds(t, e, src, false)
			check.PlainRuns = false
			got := checkConds(t, e, src, false)
			name := strings.Join(parts, " ")
			assert.Equal(t, got.diags, want.diags, "%s", name)
			sameType(t, got.head, want.head, name)
		}
	}
}
