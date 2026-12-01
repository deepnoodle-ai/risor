package types

import (
	"fmt"
	"math/rand"
	"sort"
	"testing"
)

// The tag paths (pick, subFlat, uniteInsert, and the tag paths of
// WithoutType, HitAll and fitsMap) stand for rules that test each variant
// or make a union from its variants. These tests compare each with its
// rule on random unions: tags of one or two strings, in order or not;
// a lesser key that becomes a tag of some of the variants; fields shared,
// optional, of one type as written or of equal types made apart, with a
// description, or of one variant only.

// sameShape gives why two types differ, or "": by Equal, and for a union,
// its tag, its variants in order, its tag type and its flat.
func sameShape(a, b *Type) string {
	if !Equal(a, b) {
		return fmt.Sprintf("types: %s / %s", a, b)
	}
	if (a.uni == nil) != (b.uni == nil) {
		return fmt.Sprintf("union: %v / %v", a.uni != nil, b.uni != nil)
	}
	if (a.rec == nil) != (b.rec == nil) {
		return "record"
	}
	if a.rec != nil && !sameRec(nil, a.rec, b.rec) {
		return fmt.Sprintf("flat: %s / %s", RecType(a.rec), RecType(b.rec))
	}
	if a.rec != nil {
		// Equal does not read descriptions; the flat keeps them as its rule
		// does.
		for i, f := range a.rec.Fields {
			g := b.rec.Fields[i]
			if f.Doc != g.Doc || hasDocs(nil, f.Type) != hasDocs(nil, g.Type) {
				return fmt.Sprintf("descriptions of %s", f.Key)
			}
		}
	}
	if a.uni == nil {
		return ""
	}
	if a.uni.Tag != b.uni.Tag {
		return fmt.Sprintf("tag: %s / %s", a.uni.Tag, b.uni.Tag)
	}
	if len(a.uni.Variants) != len(b.uni.Variants) {
		return "variant count"
	}
	for i := range a.uni.Variants {
		if !sameRec(nil, a.uni.Variants[i], b.uni.Variants[i]) {
			return fmt.Sprintf("variant %d", i)
		}
	}
	if !Equal(a.uni.tagType, b.uni.tagType) {
		return fmt.Sprintf("tag type: %s / %s", a.uni.tagType, b.uni.tagType)
	}
	return statsOK(a)
}

// statsOK gives why a union's stats are not those of its variants, or "".
func statsOK(t *Type) string {
	u := t.uni
	if u == nil || u.stats == nil {
		return ""
	}
	r, st, ok := flatPlainStats(nil, u.Variants, u.Tag, u.tagType)
	if !ok {
		return "stats on a flat not made key by key"
	}
	if !sameRec(nil, r, t.rec) {
		return fmt.Sprintf("flat with stats: %s / %s", RecType(t.rec), RecType(r))
	}
	if len(st) != len(u.stats) {
		return "stats count"
	}
	for i := range st {
		a, b := st[i], u.stats[i]
		// A same that the variants do not bear out is wrong; one left
		// unset only makes a flat again.
		if a.n != b.n || a.opt != b.opt || (b.same && !a.same) {
			return fmt.Sprintf("stats of %s: %+v / %+v", r.Fields[i].Key, b, a)
		}
		// Classes left unset only make a flat again; classes set count
		// each variant that has the key in exactly one of them (#767).
		if b.cls != nil {
			key, sum := r.Fields[i].Key, int32(0)
			counts := make([]int32, len(b.cls))
			for _, v := range u.Variants {
				f, ok := v.field(key)
				if !ok {
					continue
				}
				in := -1
				for k, cl := range b.cls {
					if f.Type == cl.t || (!hasMarks(nil, f.Type) && identical(nil, f.Type, cl.t)) {
						if in >= 0 {
							return fmt.Sprintf("classes of %s: %s in classes %d and %d", key, f.Type, in, k)
						}
						in = k
					}
				}
				if in < 0 {
					return fmt.Sprintf("classes of %s: %s in no class", key, f.Type)
				}
				counts[in]++
				sum++
			}
			for k, cl := range b.cls {
				if counts[k] != cl.n {
					return fmt.Sprintf("class %s of %s: %d variants, counted %d", cl.t, key, counts[k], cl.n)
				}
			}
			if sum != b.n {
				return fmt.Sprintf("classes of %s: %d variants, %d in the classes", key, b.n, sum)
			}
		}
	}
	return ""
}

// plain runs f with the tag paths off.
func plain(f func()) {
	plainOnly = true
	defer func() { plainOnly = false }()
	f()
}

type unionGen struct {
	rng    *rand.Rand
	shared []*Type
}

func newUnionGen(seed int64) *unionGen {
	doc := Rec([]Field{{Key: "d", Type: Int, Doc: "a description"}}, nil)
	return &unionGen{
		rng: rand.New(rand.NewSource(seed)),
		shared: []*Type{Int, String, Lit("x"), Lit("y"), Rec([]Field{{Key: "p", Type: Int}}, nil), doc, Lit("x", "y"),
			innerUnion(true)},
	}
}

// innerUnion is a union for a field of a variant, with a description or
// none: the two are the same by structure.
func innerUnion(doc bool) *Type {
	d := ""
	if doc {
		d = "an inner description"
	}
	return MapOfVariants([]*Record{
		Rec([]Field{{Key: "d", Type: Int, Doc: d}, {Key: "t", Type: Lit("i")}}, nil).rec,
		Rec([]Field{{Key: "t", Type: Lit("j")}}, nil).rec,
	})
}

func (g *unionGen) fieldType() *Type {
	switch g.rng.Intn(6) {
	case 0: // equal to a shared one, made apart
		return Lit([]string{"x", "y", "zz"}[g.rng.Intn(3)])
	case 1:
		return Rec([]Field{{Key: "p", Type: Int}}, nil)
	case 2: // the same by structure as a shared one with a description
		if g.rng.Intn(2) == 0 {
			return Rec([]Field{{Key: "d", Type: Int}}, nil)
		}
		return innerUnion(false)
	}
	return g.shared[g.rng.Intn(len(g.shared))]
}

// variants gives n records with tag k and disjoint tag sets.
func (g *unionGen) variants(n int, ordered bool) []*Record {
	var strs []string
	for i := 0; len(strs) < 2*n; i++ {
		strs = append(strs, fmt.Sprintf("t%03d", i))
	}
	if !ordered {
		g.rng.Shuffle(len(strs), func(i, j int) { strs[i], strs[j] = strs[j], strs[i] })
	}
	vs := make([]*Record, n)
	next := 0
	for i := range vs {
		size := 1 + g.rng.Intn(2)
		set := strs[next : next+size]
		next += size
		fs := []Field{{Key: "k", Type: Lit(set...)}}
		if g.rng.Intn(3) == 0 {
			// A lesser key with few strings: a tag of some subsets.
			fs = append(fs, Field{Key: "a", Type: Lit([]string{"p", "q", "r", "s"}[g.rng.Intn(4)])})
		}
		if g.rng.Intn(4) != 0 {
			fs = append(fs, Field{Key: "v", Type: g.fieldType(), Optional: g.rng.Intn(5) == 0})
		}
		if g.rng.Intn(3) == 0 {
			fs = append(fs, Field{Key: "w", Type: g.fieldType(), Optional: g.rng.Intn(2) == 0})
		}
		if g.rng.Intn(3) == 0 {
			fs = append(fs, Field{Key: fmt.Sprintf("z%d", i), Type: Int})
		}
		vs[i] = Rec(fs, nil).rec
	}
	return vs
}

// union gives a union type, perhaps beside null or a string.
func (g *unionGen) union() *Type {
	for {
		n := 2 + g.rng.Intn(7)
		x := MapOfVariants(g.variants(n, g.rng.Intn(4) != 0))
		if x.uni == nil {
			continue
		}
		switch g.rng.Intn(4) {
		case 0:
			x = WithNull(x)
		case 1:
			x = Join(x, Lit("s"))
		}
		return x
	}
}

func (g *unionGen) subset(n int) []int {
	var keep []int
	for i := 0; i < n; i++ {
		if g.rng.Intn(3) != 0 {
			keep = append(keep, i)
		}
	}
	return keep
}

// fact gives a type for a fact about x.
func (g *unionGen) fact(x *Type) *Type {
	vs := x.uni.Variants
	strsOf := func() []string {
		var ss []string
		for _, v := range vs {
			if g.rng.Intn(3) == 0 {
				ss = append(ss, tagSet(nil, v, "k")[0])
			}
		}
		if g.rng.Intn(3) == 0 {
			ss = append(ss, "absent")
		}
		if len(ss) == 0 {
			ss = []string{tagSet(nil, vs[0], "k")[0]}
		}
		return ss
	}
	switch g.rng.Intn(11) {
	case 0:
		return vs[g.rng.Intn(len(vs))].altType()
	case 1:
		var sub []*Record
		for _, i := range g.subset(len(vs)) {
			sub = append(sub, vs[i])
		}
		return MapOfVariants(sub)
	case 2:
		return Rec([]Field{{Key: "k", Type: Lit(strsOf()...)}}, Any)
	case 3:
		return Rec([]Field{{Key: "k", Type: Lit(strsOf()...)}, {Key: "v", Type: Int}}, nil)
	case 4:
		return Rec([]Field{{Key: "k", Type: Lit(strsOf()...), Optional: true}}, Any)
	case 5:
		return Rec([]Field{{Key: "k", Type: String}}, Any)
	case 6:
		return Null
	case 7:
		return Join(Lit("s"), vs[0].altType())
	case 8:
		return Any
	case 9:
		return Rec([]Field{{Key: "a", Type: Lit("p")}, {Key: "k", Type: Lit(strsOf()...)}}, Any)
	}
	return MapOfVariants([]*Record{
		Rec([]Field{{Key: "k", Type: Lit(strsOf()...)}}, nil).rec,
		Rec([]Field{{Key: "k", Type: Lit("other")}}, nil).rec,
	})
}

func TestPickMatchesMapOfVariants(t *testing.T) {
	g := newUnionGen(1)
	for trial := 0; trial < 3000; trial++ {
		x := g.union()
		for step := 0; step < 3 && x.uni != nil; step++ {
			keep := g.subset(len(x.uni.Variants))
			var left []*Record
			for _, i := range keep {
				left = append(left, x.uni.Variants[i])
			}
			got, want := (*Meter)(nil).pick(x, keep), MapOfVariants(left)
			if d := sameShape(got, want); d != "" {
				t.Fatalf("trial %d step %d: %s\nx = %s\nkeep %v", trial, step, d, x, keep)
			}
			x = got
		}
	}
}

func TestWithoutTypeByTag(t *testing.T) {
	g := newUnionGen(2)
	for trial := 0; trial < 3000; trial++ {
		x := g.union()
		for step := 0; step < 4; step++ {
			if x.uni == nil {
				break
			}
			f := g.fact(x)
			got := WithoutType(x, f)
			var want *Type
			plain(func() { want = WithoutType(x, f) })
			if d := sameShape(got, want); d != "" {
				t.Fatalf("trial %d step %d: %s\nx = %s\nfact = %s", trial, step, d, x, f)
			}
			x = got
		}
	}
}

func TestHitAllByTag(t *testing.T) {
	g := newUnionGen(3)
	for trial := 0; trial < 3000; trial++ {
		x := g.union()
		var ss []string
		for _, v := range x.uni.Variants {
			set := tagSet(nil, v, "k")
			if g.rng.Intn(3) == 0 {
				ss = append(ss, set[g.rng.Intn(len(set))])
			}
		}
		if g.rng.Intn(3) == 0 {
			ss = append(ss, "absent")
		}
		hit, all := HitAll(x, "k", ss)
		var hit0, all0 *Type
		plain(func() { hit0, all0 = HitAll(x, "k", ss) })
		if d := sameShape(hit, hit0); d != "" {
			t.Fatalf("trial %d: hit: %s\nx = %s\ns = %v", trial, d, x, ss)
		}
		if d := sameShape(all, all0); d != "" {
			t.Fatalf("trial %d: all: %s\nx = %s\ns = %v", trial, d, x, ss)
		}
	}
}

func TestUniteInsertMatchesUniteMap(t *testing.T) {
	g := newUnionGen(4)
	for trial := 0; trial < 3000; trial++ {
		x := g.union()
		for step := 0; step < 4; step++ {
			// A new record: a fresh tag, one of x's, or a string between.
			var tag *Type
			switch g.rng.Intn(6) {
			case 0:
				tag = x.uni.tagType
			case 1:
				tag = Lit(tagSet(nil, x.uni.Variants[g.rng.Intn(len(x.uni.Variants))], "k")[0])
			case 2:
				// Strings that fall among those of x's variants.
				lo := tagSet(nil, x.uni.Variants[g.rng.Intn(len(x.uni.Variants))], "k")[0] + "x"
				tag = Lit(lo)
				if g.rng.Intn(2) == 0 {
					tag = Lit(lo, "t999")
				}
			case 3:
				tag = Lit("s000", fmt.Sprintf("t%03d", g.rng.Intn(20)))
			default:
				tag = Lit(fmt.Sprintf("t%03d", 100+trial%7+step), fmt.Sprintf("u%d", step))
				if g.rng.Intn(2) == 0 {
					tag = Lit(fmt.Sprintf("t%03d", 100+trial%7+step))
				}
			}
			fs := []Field{{Key: "k", Type: tag}}
			if g.rng.Intn(2) == 0 {
				fs = append(fs, Field{Key: "v", Type: g.fieldType(), Optional: g.rng.Intn(4) == 0})
			}
			if g.rng.Intn(3) == 0 {
				fs = append(fs, Field{Key: fmt.Sprintf("y%d", step), Type: g.fieldType()})
			}
			b := Rec(fs, nil)
			if g.rng.Intn(6) == 0 {
				b = WithNull(b)
			}
			got := Unite(x, b)
			var want *Type
			plain(func() { want = Unite(x, b) })
			if d := sameShape(got, want); d != "" {
				t.Fatalf("trial %d step %d: %s\nx = %s\nb = %s", trial, step, d, x, b)
			}
			if got.uni == nil {
				break
			}
			x = got
		}
	}
}

func TestFitsMapByTag(t *testing.T) {
	g := newUnionGen(5)
	for trial := 0; trial < 3000; trial++ {
		x := g.union()
		var s *Type
		switch g.rng.Intn(4) {
		case 0:
			s = x.uni.Variants[g.rng.Intn(len(x.uni.Variants))].altType()
		case 1:
			s = g.union()
		case 2:
			keep := g.subset(len(x.uni.Variants))
			s = (*Meter)(nil).pick(x, keep)
		default:
			s = g.fact(x)
		}
		for _, pair := range [][2]*Type{{s, x}, {x, s}} {
			ok, used := Fits(pair[0], pair[1])
			var ok0, used0 bool
			plain(func() { ok0, used0 = Fits(pair[0], pair[1]) })
			if ok != ok0 || used != used0 {
				t.Fatalf("trial %d: Fits(%s, %s) = %v %v, want %v %v", trial, pair[0], pair[1], ok, used, ok0, used0)
			}
		}
	}
}

// A narrowing that drops one variant at a time, as a match or an else-if
// chain on the tag does, keeps the union's stats in step with its
// variants.
func TestNarrowingChainKeepsStats(t *testing.T) {
	var vs []*Record
	for i := 0; i < 60; i++ {
		fs := []Field{{Key: "k", Type: Lit(fmt.Sprintf("a%d", i))}, {Key: fmt.Sprintf("v%d", i), Type: Int}}
		if i%3 == 0 {
			fs = append(fs, Field{Key: "w", Type: String, Optional: i%2 == 0})
		}
		vs = append(vs, Rec(fs, nil).rec)
	}
	x := MapOfVariants(vs)
	order := rand.New(rand.NewSource(6)).Perm(len(vs))
	sort.Ints(order[:10])
	for _, i := range order[:len(order)-1] {
		f := vs[i].altType()
		got := WithoutType(x, f)
		var want *Type
		plain(func() { want = WithoutType(x, f) })
		if d := sameShape(got, want); d != "" {
			t.Fatalf("after dropping a%d: %s", i, d)
		}
		x = got
	}
}

// The case of the review: variants "b" and "d" whose payloads are one
// union with a description, and a variant "a" inserted before them whose
// payload is the same by structure with none. The flat is made in the
// order of the tags, so its payload is "a"'s, as uniteMap makes it.
func TestUniteInsertKeepsTheFlatsDescriptions(t *testing.T) {
	v := func(tag string, doc bool) *Type {
		return Rec([]Field{{Key: "k", Type: Lit(tag)}, {Key: "v", Type: innerUnion(doc)}}, nil)
	}
	x := Unite(v("b", true), v("d", true))
	if x.uni == nil {
		t.Fatal("no union")
	}
	for _, doc := range []bool{false, true} {
		got := Unite(x, v("a", doc))
		var want *Type
		plain(func() { want = Unite(x, v("a", doc)) })
		if d := sameShape(got, want); d != "" {
			t.Fatalf("doc %v: %s", doc, d)
		}
	}
}
