package types

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

// The fast paths of issue #752 against the rules they replace, on random
// types from a fixed seed: flatPlain against the fold of flatOf, and
// listParen against the test of the printed text.

// foldFlat is flatOf as it was: the Join of the variants as records,
// folded from the left.
func foldFlat(vs []*Record) *Record {
	r := vs[0]
	for _, v := range vs[1:] {
		r = joinRec(nil, r, v)
	}
	return r
}

// oldListParen is the rule listParen replaced: the element's text has
// " | " outside brackets and strings.
func oldListParen(t *Type) bool { return strings.Contains(topLevel(t.String()), " | ") }

// describe prints what a comparison of two types must see: the text, the
// tested marks, and for a record its marks, descriptions and rest.
func describe(t *Type, depth int) string {
	if t == nil {
		return "nil"
	}
	s := fmt.Sprintf("%s|tested=%v|", t.String(), t.tested)
	if depth < 4 {
		if t.rec != nil {
			s += describeRec(t.rec, depth+1)
		}
		if t.list != nil {
			s += "[" + describe(t.list, depth+1) + "]"
		}
	}
	return s
}

func describeRec(r *Record, depth int) string {
	s := fmt.Sprintf("{closable=%v rest=%s", r.Closable, describe(r.Rest, depth))
	for _, f := range r.Fields {
		s += fmt.Sprintf(" %s?%v:%s doc=%q", f.Key, f.Optional, describe(f.Type, depth), f.Doc)
	}
	return s + "}"
}

func TestFlatPlainIsTheFold(t *testing.T) {
	shared := Lit("p", "q")
	inner := RecType(&Record{Fields: []Field{{Key: "z", Type: Int}}, Rest: Never})
	innerDoc := RecType(&Record{Fields: []Field{{Key: "z", Type: Int, Doc: "a description"}}, Rest: Never})
	testedRec := MarkTested(RecType(&Record{Fields: []Field{{Key: "z", Type: Lit("m")}}, Rest: Never}))
	pool := []*Type{
		Lit("a"), Lit("b"), Lit("a", "c"), Lit("x"), Lit("y"), shared, shared,
		Int, Float, String, Null, Join(Lit("a"), Null), &Type{list: Lit("a")},
		inner, inner, innerDoc, innerDoc, testedRec, testedRec, MarkTested(inner),
	}
	keys := []string{"a", "b", "c", "tag"}
	rng := rand.New(rand.NewSource(752))
	plain := 0
	for it := 0; it < 50_000; it++ {
		n := 2 + rng.Intn(5)
		exact := rng.Intn(8) != 0
		vs := make([]*Record, n)
		for i := range vs {
			var fs []Field
			for _, k := range keys {
				if rng.Intn(4) == 0 {
					continue
				}
				f := Field{Key: k, Type: pool[rng.Intn(len(pool))], Optional: rng.Intn(5) == 0}
				if rng.Intn(6) == 0 {
					f.Doc = "d"
				}
				fs = append(fs, f)
			}
			r := &Record{Fields: fs, Rest: Never}
			if !exact && rng.Intn(2) == 0 {
				// An open or closable record takes the fold.
				if rng.Intn(2) == 0 {
					r.Rest = Int
				} else {
					r.Closable = true
				}
			}
			vs[i] = r
		}
		want := foldFlat(vs)
		if got, ok := flatPlain(nil, vs); ok {
			plain++
			assert.Equal(t, describeRec(got, 0), describeRec(want, 0))
			assert.True(t, got.Rest == want.Rest)
		}
		assert.Equal(t, describeRec(flatOf(nil, vs), 0), describeRec(want, 0))
	}
	assert.True(t, plain > 30_000)
}

func TestListParenIsTheTextRule(t *testing.T) {
	strs := []string{"a", "b", "a|b", "x (y", `"q"`, `back\slash`, "{", " | ", "]"}
	names := []string{"Time", "A|B", "C(", "D", "E]"}
	keys := []string{"a", "b c", "x|y", "(k"}
	rng := rand.New(rand.NewSource(752))
	pick := func(pool []string, most int) []string {
		seen := map[string]bool{}
		for i := rng.Intn(most + 1); i > 0; i-- {
			seen[pool[rng.Intn(len(pool))]] = true
		}
		var out []string
		for s := range seen {
			out = append(out, s)
		}
		return out
	}
	var gen func(depth int) *Type
	gen = func(depth int) *Type {
		if rng.Intn(12) == 0 {
			return Any
		}
		t := &Type{null: rng.Intn(3) == 0, boolean: rng.Intn(4) == 0}
		switch rng.Intn(3) {
		case 1:
			t.num = numInt
		case 2:
			t.num = numFloat
		}
		switch rng.Intn(4) {
		case 1:
			t.str = strAll
		case 2:
			if ls := pick(strs, 3); len(ls) > 0 {
				t.str, t.lit0 = strLits, Lit(ls...).lits()
			}
		}
		if depth > 0 && rng.Intn(4) == 0 {
			t.list = gen(depth - 1)
		}
		if depth > 0 {
			switch rng.Intn(5) {
			case 1:
				var fs []Field
				for _, k := range pick(keys, 2) {
					fs = append(fs, Field{Key: k, Type: gen(depth - 1), Optional: rng.Intn(3) == 0})
				}
				rest := Never
				if rng.Intn(3) == 0 {
					rest = gen(depth - 1)
				}
				m := MapOfVariants([]*Record{{Fields: sortFields(fs), Rest: rest}})
				t.rec = m.rec
			case 2:
				var vs []*Record
				for i := 0; i < 2+rng.Intn(2); i++ {
					vs = append(vs, &Record{Fields: []Field{{Key: "k", Type: Lit(fmt.Sprint("t", i))}, {Key: "v", Type: gen(depth - 1)}}, Rest: Never})
				}
				m := MapOfVariants(vs)
				t.rec, t.uni = m.rec, m.uni
			}
		}
		t.opaque = Lit(pick(names, 2)...).lits()
		if rng.Intn(4) == 0 {
			t.vars = Lit(pick(names, 1)...).lits()
		}
		if rng.Intn(5) == 0 {
			for _, n := range Lit(pick(names, 2)...).lits() {
				t.refs = append(t.refs, NewNamed(n))
			}
		}
		return t
	}
	for it := 0; it < 50_000; it++ {
		ty := gen(2)
		assert.Equal(t, ty.listParen(nil), oldListParen(ty), ty.String())
	}
}

func sortFields(fs []Field) []Field {
	for i := 1; i < len(fs); i++ {
		for j := i; j > 0 && fs[j].Key < fs[j-1].Key; j-- {
			fs[j], fs[j-1] = fs[j-1], fs[j]
		}
	}
	return fs
}
