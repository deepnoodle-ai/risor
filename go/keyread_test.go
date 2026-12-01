package risor

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/check"
)

// A read r[s] of a record by a key that is not a literal joins the field
// types in batches (check.PlainIndex off), not one at a time (05-types.md
// 20.7). Random records mix fields of every kind: literals, long literals,
// null, any, lists, records, maps and records with a rest, a union, a
// recursive type, and large shared types whose Joins pass the limit or
// not, in keys whose code point order is not the order written, with a
// rest or none. The check with batches gives the diagnostics and type of
// the check with none. suite/core-check/check-size-index.json has the
// cases where a Join on the way passes the limit before a field of type
// any, and where it comes first.
func TestKeyReadMatchesPlainRule(t *testing.T) {
	e, err := NewEnv(
		Var("s", "string"), Var("x", "any"), Var("m", "map<string>"), Var("w", "map<any>"),
		Var("v", "{...int}"), Var("n", "{q: int} | null"), Var("c", "bool"),
		Var("u", `{kind: "a", p: int} | {kind: "b", q: string}`),
	)
	assert.NoError(t, err)
	var pre strings.Builder
	pre.WriteString("type Tree = {v: int, kids: Tree[]};\nconst t = x as Tree;\n")
	for _, p := range []struct{ name, leaf string }{{"a", "1"}, {"b", `"z"`}, {"d", "true"}} {
		fmt.Fprintf(&pre, "const %s0 = {l: %s, r: %s};\n", p.name, p.leaf, p.leaf)
		for k := 1; k <= 14; k++ {
			fmt.Fprintf(&pre, "const %s%d = {l: %s%d, r: %s%d};\n", p.name, k, p.name, k-1, p.name, k-1)
		}
	}
	long := `"` + strings.Repeat("y", 70) + `"`
	pool := []string{
		`"a"`, `"b"`, `"c"`, `""`, long, `"` + strings.Repeat("w", 90) + `"`, "1", "true", "null", "x", "s",
		"m", "w", "v", "n", "u", "t", "[t]", "t.kids", "c ? t : null",
		"[1]", "[a13]", "{q: 1}", `{q: "a"}`, "{f: a13}", "{f: b13}", "{f: d13}",
		"a14", "b14", "d14", "a13", "b13", "d12", "{...m, q: 1}", "{...v}", "{l: a13, r: b13}",
		// A Join with a rest counts it once for each field it meets, so
		// these pass the limit beside each other (check-size-index.json).
		"{k0: a12, k1: a12, k2: a12, k3: a12}", "{[s]: b12}", "{[s]: a12}", "{k0: d12, k1: d12}",
	}
	keys := []string{"k0", "k1", "k2", "k10", "a", "b", "z", "Z", "_", "é", "ÿ", "😀", "a b"}
	rests := []string{"", "...m, ", "...w, ", "...v, "}
	rng := rand.New(rand.NewSource(766))
	trials := 1500
	if testing.Short() {
		trials = 100
	}
	defer func() { check.PlainIndex = false }()
	for trial := 0; trial < trials; trial++ {
		ks := append([]string(nil), keys...)
		rng.Shuffle(len(ks), func(i, j int) { ks[i], ks[j] = ks[j], ks[i] })
		var b strings.Builder
		b.WriteString("{" + rests[rng.Intn(len(rests))])
		for i, k := range ks[:1+rng.Intn(len(ks))] {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%q: %s", k, pool[rng.Intn(len(pool))])
		}
		b.WriteString("}")
		read := "r[s]"
		if rng.Intn(2) == 0 {
			read = "r?.[s]"
		}
		src := pre.String() + "const r = " + b.String() + ";\n" + read
		check.PlainIndex = true
		want := checkConds(t, e, src, false)
		check.PlainIndex = false
		got := checkConds(t, e, src, false)
		name := b.String() + " " + read
		assert.Equal(t, got.diags, want.diags, "%s", name)
		sameType(t, got.head, want.head, name)
	}
}
