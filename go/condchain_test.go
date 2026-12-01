package risor

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/check"
	"github.com/deepnoodle-ai/risor/go/v3/internal/static"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
)

// condOutcome is what a check gives for a program whose result is r, the
// value of one chain of conditionals: the diagnostics, the type, and, for
// the assist stage, the recorded type of each Cond and of each branch, in
// text order.
type condOutcome struct {
	diags    []string
	head     *types.Type
	conds    []*types.Type // nil for a Cond with no recorded type
	branches []*types.Type
}

// checkConds checks src as Check does, or as the assist stage does. A
// diagnostic on a Cond names its place in the text, cond#i, so that two
// programs that write the same chain differently can be compared.
func checkConds(t *testing.T, e *Env, src string, assist bool) condOutcome {
	t.Helper()
	f := syntax.NewFile(src)
	prog, perr := syntax.Parse(f)
	if perr != nil {
		t.Fatalf("parse: %v\n%s", perr, src)
	}
	var conds []*syntax.Cond
	at := map[syntax.Span]int{}
	syntax.Walk(prog, func(n syntax.Node) bool {
		if cn, ok := n.(*syntax.Cond); ok {
			at[cn.Span()] = len(conds)
			conds = append(conds, cn)
		}
		return true
	})
	names, varNames := e.staticNames()
	res := static.Check(prog, names)
	var cr *check.Result
	var ty *check.Types
	if assist {
		cr, ty = check.CheckTypes(prog, res, e.checkEnv(names, varNames), check.Expect{}, nil)
	} else {
		cr = check.Check(prog, res, e.cached().checkEnv(e), check.Expect{}, nil)
	}
	var out condOutcome
	text := []rune(src)
	for _, d := range cr.Diags {
		where := string(text[d.Span.Start:d.Span.End])
		if i, ok := at[d.Span]; ok {
			where = fmt.Sprintf("cond#%d", i)
		}
		out.diags = append(out.diags, fmt.Sprintf("%s %s %v at %s", d.Code, d.Tmpl, d.Params, where))
	}
	sort.Strings(out.diags)
	out.head = cr.Type
	if ty != nil {
		out.conds = make([]*types.Type, len(conds))
		for i, cn := range conds {
			out.conds[i] = ty.Nodes[cn]
			out.branches = append(out.branches, ty.Nodes[cn.Then])
		}
		out.branches = append(out.branches, ty.Nodes[conds[len(conds)-1].Else])
	}
	return out
}

// sameType compares two types of two checks, which share no part: by
// structure, not by printing, as a type of the doubling chain prints in
// megabytes.
func sameType(t *testing.T, got, want *types.Type, msg string) {
	t.Helper()
	if (got == nil) != (want == nil) || (got != nil && !types.Equal(got, want)) {
		show := func(x *types.Type) string {
			if x == nil {
				return "<none>"
			}
			return types.CutText(x)
		}
		t.Fatalf("%s: got %s, want %s", msg, show(got), show(want))
	}
}

// chainText writes branches as an else-if chain: each Cond after the first
// is the else of the one before (20.7), and the check joins the chain in a
// loop with its shortcuts.
func chainText(bs []string) string {
	var b strings.Builder
	for i, br := range bs[:len(bs)-1] {
		if i > 0 {
			b.WriteString(" else ")
		}
		fmt.Fprintf(&b, "if (c) { %s }", br)
	}
	fmt.Fprintf(&b, " else { %s }", bs[len(bs)-1])
	return b.String()
}

// nestedText writes the same branches with each inner conditional in a
// block of its own, which a const line keeps a Block: each Cond is then
// checked alone, by the plain rule.
func nestedText(bs []string) string {
	if len(bs) == 2 {
		return fmt.Sprintf("if (c) { %s } else { %s }", bs[0], bs[1])
	}
	return fmt.Sprintf("if (c) { %s } else { const z%d = 0; %s }", bs[0], len(bs), nestedText(bs[1:]))
}

// The type of each Cond of an else-if chain is the Join of its own
// branches, tested at it (05-types.md 20.7): the shortcuts that join a part
// of a chain at once give what the plain rule gives, one Cond at a time.
// Random chains mix any, string, literals, records with a rest, and large
// shared types, whose Joins pass the limit or not. The plain rule is the
// same branches with each inner conditional in a block of its own, so
// that each Cond is checked alone and its type recorded. A Cond inside a
// chain has no recorded type, as nothing reads it; the chain's head and
// branches have the types of the plain rule.
func TestCondChainShortcutsMatchPlainRule(t *testing.T) {
	env, err := NewEnv(Var("c", "bool"), Var("x", "any"), Var("s", "string"), Var("v", "{...int}"))
	assert.NoError(t, err)
	var pre strings.Builder
	// a_k and b_k are records of 2^(k+2) - 1 parts, one over int leaves and
	// one over a literal; a Join of the two is larger than either.
	for _, p := range []struct{ name, leaf string }{{"a", "1"}, {"b", `"z"`}} {
		fmt.Fprintf(&pre, "const %s0 = {l: %s, r: %s};\n", p.name, p.leaf, p.leaf)
		for k := 1; k <= 14; k++ {
			fmt.Fprintf(&pre, "const %s%d = {l: %s%d, r: %s%d};\n", p.name, k, p.name, k-1, p.name, k-1)
		}
	}
	pool := []string{
		"x", "s", "1", "null", "true", `"a"`, `"b"`, "v", "[x]", "[a13]",
		"{f: x}", "{f: 1}", "{f: s}", `{f: "a"}`, "{f: v}",
		"{f: {k0: a14}}", "{f: {k1: a14}}", "{f: {k0: a13}}", "{f: {k1: a13}}", "{f: {k2: a13}}",
		"{k0: a14}", "{k1: a14}", "{k2: a12}", "a14", "a13", "b13",
		"{...v, k0: 1}", "{...v, k1: a12}", "{[s]: b12}", "{[s]: a12}",
		"{k0: a12, k1: a12, k2: a12, k3: a12}", "{k0: a12, k1: b12}",
	}
	fixed := [][]string{
		// The cases of suite/core-check/check-size-chain.json.
		{"{f: x}", "{f: {k0: a14}}", "{f: {k1: a14}}"},
		{"{f: x}", "{f: 1}", "{f: {k0: a14}}", "{f: {k1: a14}}"},
		// A rest joined into each field of the other record: the Join is
		// larger than its parts together.
		{"x", "{k0: a12, k1: a12, k2: a12, k3: a12}", "{[s]: b12}"},
		{"{k0: a12, k1: a12, k2: a12, k3: a12}", "{[s]: b12}"},
		// Three sizes that add up past the limit, with a small Join.
		{"{f: {k0: a13}}", "{f: {k1: a13}}", "{f: {k2: a13}}", "{f: {k0: a13}}"},
		{"s", `"a"`, "{f: {k0: a14}}", "x", "{f: {k1: a14}}"},
	}
	rng := rand.New(rand.NewSource(752))
	trials := 1000
	if testing.Short() {
		trials = 60
	}
	for trial := 0; trial < len(fixed)+trials; trial++ {
		var bs []string
		if trial < len(fixed) {
			bs = fixed[trial]
		} else {
			bs = make([]string, 2+rng.Intn(6))
			for i := range bs {
				bs[i] = pool[rng.Intn(len(pool))]
			}
		}
		chain := pre.String() + "const r = " + chainText(bs) + ";\nr"
		nested := pre.String() + "const r = " + nestedText(bs) + ";\nr"
		plain := checkConds(t, env, nested, true)
		name := strings.Join(bs, " | ")
		assert.Equal(t, len(plain.conds), len(bs)-1, "%s", name)
		for _, got := range []struct {
			how string
			o   condOutcome
		}{
			{"check of the chain", checkConds(t, env, chain, false)},
			{"check of the blocks", checkConds(t, env, nested, false)},
			{"assist of the chain", checkConds(t, env, chain, true)},
		} {
			assert.Equal(t, got.o.diags, plain.diags, "%s: %s", got.how, name)
			sameType(t, got.o.head, plain.head, got.how+": "+name)
			if got.o.conds == nil {
				continue
			}
			sameType(t, got.o.conds[0], plain.conds[0], got.how+": cond#0: "+name)
			for i := 1; i < len(got.o.conds); i++ {
				if got.o.conds[i] != nil {
					t.Fatalf("%s: cond#%d has a recorded type: %s", got.how, i, name)
				}
			}
			for i := range got.o.branches {
				sameType(t, got.o.branches[i], plain.branches[i], fmt.Sprintf("%s: branch %d: %s", got.how, i, name))
			}
		}
	}
}
