package types

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

// The fast paths of issue #767 against the rules they replace, on random
// inputs from a fixed seed.

// plainWithout is the rule withoutLits replaced: the test of each string
// of a, and the text of those kept, saturated.
func plainWithout(a, drop []string) ([]string, int) {
	var left []string
	kept := 0
	for _, l := range a {
		if !contains(drop, l) {
			left = append(left, l)
			kept = sat(kept + StrSize(l))
		}
	}
	return left, kept
}

func randLits(r *rand.Rand, n, of int, long bool) []string {
	seen := map[string]bool{}
	var out []string
	for len(out) < n {
		s := fmt.Sprintf("s%d", r.Intn(of))
		if long && r.Intn(4) == 0 {
			s += strings.Repeat("x", 64*(1+r.Intn(40)))
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func TestWithoutLits(t *testing.T) {
	r := rand.New(rand.NewSource(767))
	check := func(lits, drop []string, known bool) {
		a := &Type{str: strLits, lit0: lits}
		if known {
			litText(nil, a)
		}
		want, wantText := plainWithout(lits, drop)
		got := withoutLits(nil, a, drop)
		if len(want) == 0 {
			assert.True(t, got == nil, lits, drop)
			return
		}
		assert.True(t, got != nil)
		assert.Equal(t, got.lits(), want)
		assert.Equal(t, litText(nil, got), wantText)
		fresh := &Type{str: strLits, lit0: append([]string(nil), got.lits()...)}
		assert.Equal(t, litText(nil, fresh), wantText)
		if len(want) == len(lits) {
			assert.True(t, got == a, "a set that loses nothing is kept")
		}
	}
	for i := 0; i < 4000; i++ {
		of := 1 + r.Intn(60)
		lits := randLits(r, 1+r.Intn(of), of, i%3 == 0)
		drop := randLits(r, r.Intn(of+1), of+10, i%3 == 0)
		check(lits, drop, i%2 == 0)
	}
	// Large sets, past the pieces of 1,024 the copy is made in.
	for i := 0; i < 20; i++ {
		lits := randLits(r, 3000+r.Intn(2000), 6000, false)
		drop := randLits(r, r.Intn(5), 6000, false)
		check(lits, drop, i%2 == 0)
	}
	// A set whose text is saturated.
	big := strings.Repeat("y", 64*40000)
	lits := []string{"a" + big, "b" + big, "c" + big, "d"}
	check(lits, []string{"a" + big}, true)
	check(lits, []string{"d"}, true)
	check(lits, []string{"a" + big, "b" + big}, false)
}

// classGen makes unions whose keys take types of few classes: types made
// apart that are the same by structure, at most one with a map
// alternative, and now and then a type the classes cannot stand for.
type classGen struct{ rng *rand.Rand }

func (g classGen) fieldType() *Type {
	switch g.rng.Intn(16) {
	case 0:
		return Int
	case 1:
		return String
	case 2:
		return Lit("x")
	case 3:
		return Lit("x", "y")
	case 4:
		return List(Int)
	case 5:
		return WithNull(Int)
	case 6:
		return Join(Int, String)
	case 7, 8:
		return Rec([]Field{{Key: "p", Type: Int}}, nil) // made apart, one class
	case 9:
		return List(Rec([]Field{{Key: "p", Type: Int}}, nil))
	case 10:
		return List(Lit("y"))
	case 11:
		return Float
	case 12:
		return Bool
	case 13: // a second map alternative: no classes
		if g.rng.Intn(4) == 0 {
			return Rec([]Field{{Key: "q", Type: String}}, nil)
		}
		return Lit("z")
	case 14: // a description: no classes
		if g.rng.Intn(4) == 0 {
			return Rec([]Field{{Key: "p", Type: Int, Doc: "a description"}}, nil)
		}
		return Null
	}
	return Lit("x", "y", "zz")
}

func (g classGen) union() *Type {
	for {
		n := 2 + g.rng.Intn(40)
		vs := make([]*Record, n)
		for i := range vs {
			fs := []Field{{Key: "k", Type: Lit(fmt.Sprintf("t%03d", 2*i))}}
			if g.rng.Intn(5) != 0 {
				fs = append(fs, Field{Key: "v", Type: g.fieldType(), Optional: g.rng.Intn(5) == 0})
			}
			if g.rng.Intn(5) < 2 {
				fs = append(fs, Field{Key: "w", Type: g.fieldType(), Optional: g.rng.Intn(2) == 0})
			}
			if g.rng.Intn(6) == 0 {
				fs = append(fs, Field{Key: fmt.Sprintf("z%d", i), Type: Int})
			}
			vs[i] = Rec(fs, nil).rec
		}
		if x := MapOfVariants(vs); x.uni != nil {
			return x
		}
	}
}

// The flat that pick makes through the classes of each key (subFlat) is
// the flat made from the variants left (flatOfUnion), over picks of any
// variants, of one variant less at a time, of a run of variants (whose
// slices pick shares), and of a union a record was put into
// (uniteInsert).
func TestPickClassesMatchFlat(t *testing.T) {
	g := classGen{rand.New(rand.NewSource(7670))}
	withClasses := 0
	for trial := 0; trial < 3000; trial++ {
		x := g.union()
		for step := 0; step < 8 && x.uni != nil; step++ {
			for _, s := range x.uni.stats {
				if s.cls != nil {
					withClasses++
				}
			}
			n := len(x.uni.Variants)
			var keep []int
			switch g.rng.Intn(4) {
			case 3: // a run of them, which shares the union's slices
				lo := g.rng.Intn(n)
				hi := lo + 1 + g.rng.Intn(n-lo)
				if g.rng.Intn(2) == 0 { // one less at either end
					lo, hi = 0, n-1
					if g.rng.Intn(2) == 0 {
						lo, hi = 1, n
					}
				}
				for i := lo; i < hi; i++ {
					keep = append(keep, i)
				}
			case 0: // any of them
				for i := 0; i < n; i++ {
					if g.rng.Intn(4) != 0 {
						keep = append(keep, i)
					}
				}
			case 1: // one less, as an arm of a match takes
				drop := g.rng.Intn(n)
				for i := 0; i < n; i++ {
					if i != drop {
						keep = append(keep, i)
					}
				}
			default: // a record put in between, then one less
				i := g.rng.Intn(n)
				tag := tagSet(nil, x.uni.Variants[i], "k")[0] + "m"
				fs := []Field{{Key: "k", Type: Lit(tag)}}
				if g.rng.Intn(4) != 0 {
					fs = append(fs, Field{Key: "v", Type: g.fieldType()})
				}
				y := Unite(x, Rec(fs, nil))
				if y.uni == nil {
					continue
				}
				var want *Type
				plain(func() { want = Unite(x, Rec(fs, nil)) })
				if d := sameShape(y, want); d != "" {
					t.Fatalf("trial %d step %d: unite: %s\nx = %s", trial, step, d, x)
				}
				x, n = y, len(y.uni.Variants)
				drop := g.rng.Intn(n)
				for i := 0; i < n; i++ {
					if i != drop {
						keep = append(keep, i)
					}
				}
			}
			var left []*Record
			for _, i := range keep {
				left = append(left, x.uni.Variants[i])
			}
			got, want := (*Meter)(nil).pick(x, keep), MapOfVariants(left)
			if d := sameShape(got, want); d != "" {
				t.Fatalf("trial %d step %d: %s\nx = %s\nkeep %v", trial, step, d, x, keep)
			}
			hasDeepRefs(nil, x)
			hasDocs(nil, x)
			walksKept(t, got)
			x = got
			if g.rng.Intn(2) == 0 {
				x = MarkTested(x)
				walksKept(t, x)
			}
		}
	}
	t.Logf("%d keys with classes", withClasses)
	assert.True(t, withClasses > 10000)
}

// walksKept fails when a type carries a finding of hasDeepRefs or hasDocs
// (keepWalks) that a walk of its parts does not make.
func walksKept(t *testing.T, x *Type) {
	t.Helper()
	c := x.clone() // a clone keeps no finding of either walk
	if x.deep == 1 {
		assert.True(t, !hasDeepRefs(nil, c), "kept: no reference in %s", x)
	}
	if x.docs == 1 {
		assert.True(t, !hasDocs(nil, c), "kept: no description in %s", x)
	}
}

// A union of 256 variants whose key v has four shapes, narrowed one tag
// at a time as the arms of a match narrow it: each pick makes its flat
// from the classes of v (subFlat), not from the variants left, and keeps
// what the walks found. A pick of a run of variants shares the union's
// slices.
func TestPickTakesClasses(t *testing.T) {
	shapes := []*Type{Int, String, Rec([]Field{{Key: "w", Type: Int}}, nil), List(Int)}
	vs := make([]*Record, 256)
	for i := range vs {
		// Each shape made apart, as a type text makes it.
		v := shapes[i%4]
		switch i % 4 {
		case 2:
			v = Rec([]Field{{Key: "w", Type: Int}}, nil)
		case 3:
			v = List(Int)
		}
		vs[i] = Rec([]Field{{Key: "k", Type: Lit(fmt.Sprintf("a%d", i))}, {Key: "p", Type: Int}, {Key: "v", Type: v}}, nil).rec
	}
	x := MapOfVariants(vs)
	assert.True(t, x.uni != nil && x.uni.ordered)
	hasDeepRefs(nil, x)
	hasDocs(nil, x)
	for i := 0; i < 255; i++ {
		u := x.uni
		at := findVariant(u, fmt.Sprintf("a%d", i))
		var keep []int
		for j := range u.Variants {
			if j != at {
				keep = append(keep, j)
			}
		}
		got := (*Meter)(nil).pick(x, keep)
		if len(keep) == 1 {
			break
		}
		_, _, ok := subFlat(nil, x.rec, u.stats, got.uni, []*Record{u.Variants[at]})
		assert.True(t, ok, "step %d: the flat is made again", i)
		if d := sameShape(got, MapOfVariants(got.uni.Variants)); d != "" {
			t.Fatalf("step %d: %s", i, d)
		}
		assert.Equal(t, got.deep, int32(1))
		assert.Equal(t, got.docs, int32(1))
		walksKept(t, got)
		if at == 0 {
			assert.True(t, &got.uni.Variants[0] == &u.Variants[1], "step %d: a run shares the variants", i)
		}
		x = MarkTested(got)
		walksKept(t, x)
	}
}

// A literal set is disjoint from another by the strings of the smaller
// one sought in the larger, the same as the test of each string of the
// first.
func TestDisjointLitsEitherWay(t *testing.T) {
	r := rand.New(rand.NewSource(7671))
	for i := 0; i < 3000; i++ {
		a := randLits(r, 1+r.Intn(30), 60, false)
		b := randLits(r, 1+r.Intn(30), 60, false)
		want := true
		for _, l := range a {
			if contains(b, l) {
				want = false
			}
		}
		ta, tb := Lit(a...), Lit(b...)
		assert.Equal(t, Disjoint(ta, tb), want, a, b)
		assert.Equal(t, Disjoint(tb, ta), want, a, b)
	}
}

// minusSorted is a without the strings of drop, both sorted.
func minusSorted(a, drop []string) []string {
	var out []string
	for _, s := range a {
		if !contains(drop, s) {
			out = append(out, s)
		}
	}
	return out
}

// A literal set that keeps the set it was taken from and the strings taken
// out (litLess) gives, to each read of its strings and to each rule that
// reads them, what the plain set of the same strings gives: over chains of
// withoutLits on random sets, below and past lessMin, with "" and long
// strings, compared with random types.
func TestLitLessMatchesPlainSet(t *testing.T) {
	r := rand.New(rand.NewSource(7672))
	other := func() *Type {
		switch r.Intn(6) {
		case 0:
			return String
		case 1:
			return Join(Lit(randLits(r, 1+r.Intn(5), 300, false)...), Int)
		case 2:
			return Lit("")
		case 3:
			return Join(Lit("", "s1"), Null)
		}
		return Lit(randLits(r, 1+r.Intn(200), 300, r.Intn(4) == 0)...)
	}
	// unread is a copy of a set less a few strings that has not been made
	// whole, so that each read goes through base and drop.
	unread := func(x *Type) *Type {
		if x.less == nil {
			return x
		}
		return &Type{str: strLits, less: &litLess{base: x.less.base, drop: x.less.drop}, litx: atomic.LoadInt32(&x.litx)}
	}
	compare := func(got *Type, model []string) {
		t.Helper()
		p := &Type{str: strLits, lit0: append([]string(nil), model...)}
		u := unread(got)
		assert.Equal(t, litLen(u), len(model))
		assert.Equal(t, firstLit(u), model[0])
		for i := 0; i < 8; i++ {
			s := model[r.Intn(len(model))]
			if r.Intn(2) == 0 {
				s = fmt.Sprintf("s%d", r.Intn(400))
			}
			assert.Equal(t, hasLit(u, s), contains(model, s), s)
		}
		var seen []string
		stop := r.Intn(len(model) + 2)
		all := eachLit(u, func(s string) bool { seen = append(seen, s); return len(seen) < stop })
		assert.Equal(t, seen, model[:min(max(stop, 1), len(model))])
		assert.Equal(t, all, len(model) < stop)
		bare := &Type{str: strLits, lit0: got.lit0} // its text not known
		if got.less != nil {
			bare = unread(got)
			bare.litx = 0
		}
		assert.Equal(t, litText(nil, bare), litText(nil, p))
		assert.Equal(t, litText(nil, got), litText(nil, p))
		assert.Equal(t, Size(unread(got)), Size(p))
		assert.True(t, Equal(unread(got), p))
		assert.Equal(t, unread(got).String(), p.String())
		for i := 0; i < 2; i++ {
			x := other()
			assert.Equal(t, Disjoint(unread(got), x), Disjoint(p, x), x)
			assert.Equal(t, Disjoint(x, unread(got)), Disjoint(x, p), x)
			assert.Equal(t, Overlap(unread(got), x), Overlap(p, x), x)
			assert.Equal(t, SurelyFits(unread(got), x), SurelyFits(p, x), x)
			assert.Equal(t, SurelyFits(x, unread(got)), SurelyFits(x, p), x)
			assert.Equal(t, Equal(unread(got), x), Equal(p, x), x)
			assert.Equal(t, Join(unread(got), x).String(), Join(p, x).String(), x)
			assert.Equal(t, WithoutType(unread(got), x).String(), WithoutType(p, x).String(), x)
			assert.Equal(t, WithoutType(x, unread(got)).String(), WithoutType(x, p).String(), x)
		}
		assert.Equal(t, Truthy(unread(got)).String(), Truthy(p).String())
		assert.Equal(t, Falsy(unread(got)).String(), Falsy(p).String())
		assert.Equal(t, got.lits(), model) // made whole, once
		assert.Equal(t, got.lits(), model)
	}
	kept := 0
	for trial := 0; trial < 120; trial++ {
		base := randLits(r, 1+r.Intn(250), 400, trial%5 == 0)
		if r.Intn(4) == 0 && base[0] != "" {
			base = append([]string{""}, base...) // sorted: "" is the least
		}
		cur := &Type{str: strLits, lit0: base}
		model := append([]string(nil), base...)
		var chain []*Type
		for step := 0; step < 16; step++ {
			var drop []string
			switch r.Intn(4) {
			case 0: // one string of the set
				drop = []string{model[r.Intn(len(model))]}
			case 1: // a few, some not in the set
				drop = randLits(r, 1+r.Intn(4), 400, false)
			case 2: // many
				drop = randLits(r, 1+r.Intn(len(model)), 400, false)
			default:
				drop = Lit(model[r.Intn(len(model))], model[0], "zz").lits()
			}
			if r.Intn(4) == 0 {
				cur = unread(cur)
			}
			got := withoutLits(nil, cur, drop)
			model = minusSorted(model, drop)
			if len(model) == 0 {
				assert.True(t, got == nil)
				break
			}
			if got.less != nil {
				kept++
			}
			compare(got, model)
			chain = append(chain, got)
			cur = got
		}
		// Sets of one chain, which may share a base, with one another.
		for i := range chain {
			j := r.Intn(len(chain))
			assert.Equal(t, Equal(unread(chain[i]), unread(chain[j])), chain[i].String() == chain[j].String())
		}
	}
	// The same strings taken out of one base in two orders: one set.
	for i := 0; i < 50; i++ {
		base := randLits(r, 100+r.Intn(100), 400, false)
		drop := randLits(r, 1+r.Intn(30), 400, false)
		a, b := &Type{str: strLits, lit0: base}, &Type{str: strLits, lit0: base}
		for k := range drop {
			if x := withoutLits(nil, a, drop[k:k+1]); x != nil {
				a = x
			}
			if x := withoutLits(nil, b, drop[len(drop)-1-k:len(drop)-k]); x != nil {
				b = x
			}
		}
		assert.True(t, Equal(a, b))
		assert.True(t, eqLits(nil, a, b))
		assert.True(t, !Equal(a, &Type{str: strLits, lit0: base}) || len(minusSorted(base, drop)) == len(base))
	}
	t.Logf("%d sets kept their base", kept)
	assert.True(t, kept > 300)
}

// The loops over the strings of a set taken from a larger one test the
// meter, and a stop leaves nothing made in part: not the strings made
// whole, not the text of the set (05-types.md 20.8).
func TestLitLessStops(t *testing.T) {
	base := make([]string, 5000)
	for i := range base {
		base[i] = fmt.Sprintf("s%05d", i)
	}
	stopped := func() *Meter {
		m := &Meter{}
		m.stop.Store(stopDeadline)
		return m
	}
	stops := func(f func()) (ok bool) {
		defer func() {
			_, ok = recover().(*Stopped)
		}()
		f()
		return false
	}
	a := withoutLits(nil, &Type{str: strLits, lit0: base}, base[:10])
	assert.True(t, a.less != nil)
	b := unreadCopy(a)
	assert.True(t, stops(func() { b.litsM(stopped()) }))
	assert.True(t, b.less.whole.Load() == nil)
	assert.True(t, stops(func() { stopped().Lits(b) }))
	assert.True(t, b.less.whole.Load() == nil)
	assert.True(t, stops(func() { litText(stopped(), b) }))
	assert.Equal(t, atomic.LoadInt32(&b.litx), int32(0))
	assert.True(t, stops(func() { withoutLits(stopped(), b, base[20:30]) }))
	assert.True(t, stops(func() { withoutLits(stopped(), b, base[:4000]) })) // copied
	assert.True(t, stops(func() { eqLits(stopped(), b, &Type{str: strLits, lit0: base[10:]}) }))
	assert.True(t, b.less.whole.Load() == nil)
	// A tag set taken from a larger one, made whole by the union rules.
	r := &Record{Fields: []Field{{Key: "k", Type: b}}}
	assert.True(t, stops(func() { tagSet(stopped(), r, "k") }))
	assert.True(t, stops(func() { tagLits(stopped(), RecType(r), "k") }))
	assert.True(t, b.less.whole.Load() == nil)
	assert.Equal(t, b.lits(), base[10:])
	assert.Equal(t, litText(nil, b), litText(nil, &Type{str: strLits, lit0: base[10:]}))
}

// unreadCopy is a copy of a set less a few that has not been made whole
// and whose text is not known.
func unreadCopy(x *Type) *Type {
	return &Type{str: strLits, less: &litLess{base: x.less.base, drop: x.less.drop}}
}

// A union whose tag is the empty key keeps no classes for its tag, as a
// union of any other tag: the flat tells a tagged union from an untagged
// one by its tag type, not by the tag's name. With classes for the tag, a
// pick kept the class of each variant gone.
func TestPickEmptyKeyTag(t *testing.T) {
	var vs []*Record
	for _, s := range []string{"a", "b", "c", "d"} {
		vs = append(vs, &Record{Fields: []Field{{Key: "", Type: Lit(s)}, {Key: "v", Type: Int}}, Rest: Never})
	}
	vs[1].Fields[1].Type = String
	x := MapOfVariants(vs)
	assert.True(t, x.uni != nil && x.uni.Tag == "" && x.uni.stats != nil)
	assert.True(t, x.uni.stats[0].cls == nil) // "" sorts first
	assert.Equal(t, statsOK(x), "")
	for _, keep := range [][]int{{0, 2}, {0, 2, 3}, {1, 3}, {0, 1}} {
		var left []*Record
		for _, i := range keep {
			left = append(left, vs[i])
		}
		got := (*Meter)(nil).pick(x, keep)
		assert.Equal(t, sameShape(got, MapOfVariants(left)), "", keep)
		assert.Equal(t, statsOK(got), "", keep)
	}
}

// statsOK refuses classes that leave a variant out or count it twice,
// though each class's count and their sum agree.
func TestStatsOKClasses(t *testing.T) {
	x := MapOfVariants([]*Record{
		{Fields: []Field{{Key: "k", Type: Lit("a")}, {Key: "v", Type: Int}}, Rest: Never},
		{Fields: []Field{{Key: "k", Type: Lit("b")}, {Key: "v", Type: String}}, Rest: Never},
	})
	assert.Equal(t, statsOK(x), "")
	st := x.uni.stats[1]
	assert.True(t, st.cls != nil)
	for _, cls := range [][]tclass{
		{{t: Int, n: 1}, {t: Int, n: 1}},       // the string variant in none
		{{t: String, n: 1}, {t: String, n: 1}}, // the int variant in none
	} {
		u := *x.uni
		u.stats = append([]keyStat(nil), x.uni.stats...)
		u.stats[1].cls = cls
		y := &Type{rec: x.rec, uni: &u}
		assert.True(t, statsOK(y) != "", cls)
	}
}
