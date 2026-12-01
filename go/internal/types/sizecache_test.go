package types

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// scratchSize is the size of 20.7 computed from the structure of t alone:
// it reads none of the sizes kept with a type (size, litx, keyx). It is
// memoized by type, which only spares the work on shared parts.
func scratchSize(t *Type, memo map[*Type]int) int {
	if n, ok := memo[t]; ok {
		return n
	}
	n := 0
	add := func(k int) { n = min(n+k, MaxSize+1) }
	if t.any {
		n = 1
	} else {
		for _, b := range []bool{t.null, t.boolean, t.num != numNone, t.str == strAll} {
			if b {
				add(1)
			}
		}
		if t.str == strLits {
			for _, s := range t.lits() {
				add(1 + StrSize(s))
			}
		}
		if t.list != nil {
			add(1 + scratchSize(t.list, memo))
		}
		if t.rec != nil {
			for _, r := range ownVariants(t) {
				add(1)
				for _, f := range r.Fields {
					add(StrSize(f.Key) + StrSize(f.Doc) + scratchSize(f.Type, memo))
				}
				if !r.Rest.IsNever() {
					add(scratchSize(r.Rest, memo))
				}
			}
		}
		for _, o := range t.opaque {
			add(1 + StrSize(o))
		}
		add(len(t.vars))
		for _, r := range t.refs {
			add(1 + StrSize(r.Name))
		}
		if n == 0 {
			n = 1
		}
	}
	memo[t] = n
	return n
}

// The sizes kept with each type (its size, the text of its literal set and
// of its keys) are those its structure gives, after random sequences of
// Join, JoinAll, narrowing (WithoutType, HitAll, Truthy, Falsy, Nonnull),
// removal of variants, Unite and the marks: an operation that clones a
// type and changes its strings, keys or variants must not keep a size
// made for the type before. Each input is measured first at random, so a
// kept size is there to go stale.
func TestKeptSizesMatchStructure(t *testing.T) {
	rng := rand.New(rand.NewSource(766))
	long := func(c byte) string { return strings.Repeat(string(c), 64+rng.Intn(300)) }
	var pool []*Type
	add := func(x *Type) {
		if rng.Intn(2) == 0 {
			Size(x)
		}
		pool = append(pool, x)
	}
	for _, x := range []*Type{Int, String, Null, Bool, Lit("a"), Lit(long('x')), Lit(long('y'), "b"),
		Join(Int, Lit(long('z'))), Join(Null, Lit(long('w'), long('v'))),
		Rec([]Field{{Key: long('k'), Type: Int, Doc: long('d')}}, nil), Rec([]Field{{Key: "k", Type: Lit(long('q')), Doc: long('e')}}, Any),
		MapOfVariants([]*Record{
			Rec([]Field{{Key: "t", Type: Lit("a")}, {Key: long('p'), Type: Lit(long('r')), Doc: long('d')}}, nil).rec,
			Rec([]Field{{Key: "t", Type: Lit("b", long('s'))}, {Key: "n", Type: Int, Doc: long('e')}}, nil).rec,
			Rec([]Field{{Key: "t", Type: Lit("c")}}, nil).rec,
		})} {
		add(x)
	}
	pick := func() *Type { return pool[rng.Intn(len(pool))] }
	ops := []func() (string, *Type){
		func() (string, *Type) { return "Join", Join(pick(), pick()) },
		func() (string, *Type) {
			ts := make([]*Type, 2+rng.Intn(4))
			for i := range ts {
				ts[i] = pick()
			}
			return "JoinAll", JoinAll(ts)
		},
		func() (string, *Type) { return "WithoutType", WithoutType(pick(), pick()) },
		func() (string, *Type) { return "Truthy", Truthy(pick()) },
		func() (string, *Type) { return "Falsy", Falsy(pick()) },
		func() (string, *Type) { return "Nonnull", Nonnull(pick()) },
		func() (string, *Type) { return "WithNull", WithNull(pick()) },
		func() (string, *Type) { return "List", List(pick()) },
		func() (string, *Type) { return "Unite", Unite(pick(), pick()) },
		func() (string, *Type) { return "MarkTested", MarkTested(pick()) },
		func() (string, *Type) {
			x := pick()
			doc := ""
			if rng.Intn(2) == 0 {
				doc = long('d')
			}
			return "record", Rec([]Field{{Key: long('f'), Type: x, Doc: doc}, {Key: "g", Type: pick()}}, nil)
		},
		func() (string, *Type) {
			x := pick()
			if x.uni == nil {
				return "variant", x
			}
			var keep []int
			for i := range x.uni.Variants {
				if rng.Intn(2) == 0 {
					keep = append(keep, i)
				}
			}
			return "pick", (*Meter)(nil).pick(x, keep)
		},
		func() (string, *Type) {
			x := pick()
			if x.uni == nil {
				return "HitAll", x
			}
			hit, all := HitAll(x, x.uni.Tag, []string{"a", "b"})
			if rng.Intn(2) == 0 {
				return "HitAll", hit
			}
			return "HitAll", all
		},
		func() (string, *Type) {
			// A union with long tags and keys, made from records in the pool.
			tag := fmt.Sprintf("u%d", rng.Intn(3))
			var vs []*Record
			for i := 0; i < 2+rng.Intn(3); i++ {
				vs = append(vs, Rec([]Field{{Key: tag, Type: Lit(fmt.Sprintf("%s%d", long('m'), i))}, {Key: long('n'), Type: pick()}}, nil).rec)
			}
			return "MapOfVariants", MapOfVariants(vs)
		},
	}
	for step := 0; step < 4000; step++ {
		name, x := ops[rng.Intn(len(ops))]()
		if x == nil {
			continue
		}
		want := scratchSize(x, map[*Type]int{})
		if got := Size(x); got != want {
			t.Fatalf("step %d, %s: kept size %d, structure %d: %s", step, name, got, want, CutText(x))
		}
		if x.str == strLits {
			text := 0
			for _, s := range x.lits() {
				text = sat(text + StrSize(s))
			}
			if got := litText(nil, x); got != text {
				t.Fatalf("step %d, %s: kept text %d, structure %d", step, name, got, text)
			}
		}
		if x.rec != nil {
			for _, r := range append(ownVariants(x), x.rec) {
				text := 0
				dtext := 0
				for _, f := range r.Fields {
					text = sat(text + StrSize(f.Key))
					dtext = sat(dtext + StrSize(f.Doc))
				}
				if got := keyText(nil, r); got != text {
					t.Fatalf("step %d, %s: kept key text %d, structure %d", step, name, got, text)
				}
				if got := docText(nil, r); got != dtext {
					t.Fatalf("step %d, %s: kept doc text %d, structure %d", step, name, got, dtext)
				}
			}
		}
		if Size(x) <= MaxSize {
			add(x)
		}
	}
}

// The case of the review: JoinAll takes the strings off a clone of
// int | "x…" whose text was kept, and joins them back: the text counts
// once.
func TestJoinAllCountsTextOnce(t *testing.T) {
	x := Join(Int, Lit(strings.Repeat("x", 4096)))
	Size(x)
	j := JoinAll([]*Type{x, Lit("x"), Lit("y")})
	assert := scratchSize(j, map[*Type]int{})
	if Size(j) != assert {
		t.Fatalf("size %d, structure %d", Size(j), assert)
	}
}

// WithoutType takes strings off the literal set of an alternative, which
// may hold the strings of a reference's definition beside the type's own:
// the text kept is that of the strings left, not the type's text less
// the strings taken.
func TestWithoutTypeKeepsTheTextLeft(t *testing.T) {
	n := NewNamed("T")
	n.SetDef(Join(Lit(strings.Repeat("p", 100), strings.Repeat("q", 100)), List(Ref(n))))
	x := Join(Ref(n), Lit("c"))
	Size(x)
	w := WithoutType(x, Lit("c"))
	want := scratchSize(w, map[*Type]int{})
	if Size(w) != want {
		t.Fatalf("size %d, structure %d: %s", Size(w), want, w)
	}
}
