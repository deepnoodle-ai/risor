package types

import "sort"

// This file is the tagged union of package F5 (spec/packages/f05-unions.md):
// two or more records told apart by a key each requires with its own
// strings.

// Union is a tagged union: its variants, in code point order of the least
// string of each tag set, and its tag.
type Union struct {
	Variants []*Record
	Tag      string
	tagType  *Type
}

// Union returns the tagged union of t's map alternative, or nil.
func (t *Type) Union() *Union { return t.u().uni }

// variants are the variants of t's map alternative: of a union its
// variants, of a record that record alone.
func variants(t *Type) []*Record { return ownVariants(t.u()) }

// ownVariants are the variants of t's own map alternative, not those of
// its references.
func ownVariants(t *Type) []*Record {
	if t.uni != nil {
		return t.uni.Variants
	}
	if t.rec != nil {
		return []*Record{t.rec}
	}
	return nil
}

// Variants is variants(t), for the checker.
func Variants(t *Type) []*Record { return variants(t) }

// litOnly reports whether a type is a literal set and nothing else: a tag
// set (2.1 item 1.2).
func litOnly(t *Type) bool {
	return !t.any && len(t.refs) == 0 && t.str == strLits && !t.null && !t.boolean && t.num == numNone &&
		t.list == nil && t.rec == nil && len(t.opaque) == 0 && len(t.vars) == 0
}

// FindTag finds the tag of records (2.1): the least key that each requires
// with a literal set and nothing else, no string in two of them.
func FindTag(recs []*Record) (string, bool) {
	if len(recs) < 2 {
		return "", false
	}
	for _, f := range recs[0].Fields { // sorted by key: the first that holds is the least
		if f.Optional || f.Fill != nil || !litOnly(f.Type) {
			continue
		}
		seen := map[string]bool{}
		ok := true
		for _, r := range recs {
			// A key that any record fills is no tag (F5 8.1 item 6, 8.3
			// item 8).
			g, has := r.field(f.Key)
			if !has || g.Optional || g.Fill != nil || !litOnly(g.Type) {
				ok = false
				break
			}
			for _, l := range g.Type.lits {
				if seen[l] {
					ok = false
					break
				}
				seen[l] = true
			}
			if !ok {
				break
			}
		}
		if ok {
			return f.Key, true
		}
	}
	return "", false
}

// tagSet is the tag set of a variant.
func tagSet(r *Record, tag string) []string {
	f, _ := r.field(tag)
	return f.Type.lits
}

// newUnion makes the union of records that form one, or false.
func newUnion(recs []*Record) (*Union, bool) {
	tag, ok := FindTag(recs)
	if !ok {
		return nil, false
	}
	vs := append([]*Record(nil), recs...)
	sort.Slice(vs, func(i, j int) bool { return tagSet(vs[i], tag)[0] < tagSet(vs[j], tag)[0] })
	u := &Union{Variants: vs, Tag: tag}
	var all []string
	for _, v := range vs {
		all = append(all, tagSet(v, tag)...)
	}
	u.tagType = Lit(all...)
	return u, true
}

// flatOf is flat(U) (2.3): the Join of the variants as records, folded from
// the left, each Join of the fold a computation of its own (F17 12.5).
func flatOf(vs []*Record) *Record {
	if r, ok := flatPlain(vs); ok {
		return r
	}
	r := vs[0]
	for _, v := range vs[1:] {
		r = joinRec(r, v)
	}
	return r
}

// flatPlain is the fold of flatOf, key by key, for exact records with no
// fill and no reference at any depth, when there are two or more. Then a
// step of the fold joins the types of each key apart: a key in both has the
// Join of its two types and is optional when either is; a key in one only
// keeps its type and is optional; the rest is the second's never; and no
// step is closable. With no reference no Join enters a pair, so each Join
// is the same in any computation. The Joins of a key whose types are all
// literal sets are one union of sets: a fold of Joins of literal sets gives
// the set of all their strings once its two sides are two types. Then a
// union of N variants told apart by a key of literal sets costs N log N,
// not a set of each size from 1 to N.
func flatPlain(vs []*Record) (*Record, bool) {
	if len(vs) < 2 {
		return nil, false
	}
	for _, v := range vs {
		if !v.Rest.IsNever() || v.Closable {
			return nil, false
		}
		for _, f := range v.Fields {
			if f.Fill != nil || hasDeepRefs(f.Type) {
				return nil, false
			}
		}
	}
	type acc struct {
		t    *Type
		lits []string // when set, the strings of the Join so far, unsorted
		n    int      // the variants that have the key
		opt  bool
	}
	keys := map[string]*acc{}
	var order []string
	lit := func(t *Type) bool { return litOnly(t) && len(t.lits) > 0 }
	for _, v := range vs {
		for _, f := range v.Fields {
			a := keys[f.Key]
			if a == nil {
				keys[f.Key] = &acc{t: f.Type, n: 1, opt: f.Optional}
				order = append(order, f.Key)
				continue
			}
			a.n++
			a.opt = a.opt || f.Optional
			switch {
			case a.lits != nil && lit(f.Type):
				a.lits = append(a.lits, f.Type.lits...)
			case a.lits != nil:
				a.t = Join(&Type{str: strLits, lits: sortedSet(a.lits)}, f.Type)
				a.lits = nil
			case a.t != f.Type && lit(a.t) && lit(f.Type):
				// Two types, so the Join is a new set, not either one.
				a.lits = append(append([]string(nil), a.t.lits...), f.Type.lits...)
			default:
				a.t = Join(a.t, f.Type)
			}
		}
	}
	sort.Strings(order)
	fs := make([]Field, len(order))
	for i, k := range order {
		a := keys[k]
		t := a.t
		if a.lits != nil {
			t = &Type{str: strLits, lits: sortedSet(a.lits)}
		}
		fs[i] = Field{Key: k, Type: t, Optional: a.opt || a.n < len(vs)}
	}
	return &Record{Fields: fs, Rest: vs[len(vs)-1].Rest}, true
}

// sortedSet sorts strings and drops repeats, in place.
func sortedSet(ss []string) []string {
	sort.Strings(ss)
	out := ss[:0]
	for _, s := range ss {
		if len(out) == 0 || s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

// MapOfVariants is "the type of V" (4.5 item 2) for records that form a
// union or are one record: a record, a union, or never. Records that form no
// union give the record Join of them.
func MapOfVariants(vs []*Record) *Type {
	switch len(vs) {
	case 0:
		return Never
	case 1:
		return RecType(vs[0])
	}
	if u, ok := newUnion(vs); ok {
		return &Type{rec: flatOf(u.Variants), uni: u}
	}
	return RecType(flatOf(vs))
}

// FormUnion is the map alternative of records that form a tagged union, or
// false when they form none (3.1, 8.1).
func FormUnion(vs []*Record) (*Type, bool) {
	if len(vs) == 1 {
		return RecType(vs[0]), true
	}
	if _, ok := newUnion(vs); !ok {
		return nil, false
	}
	return MapOfVariants(vs), true
}

// WithMap replaces the map alternative of t by that of m.
func WithMap(t, m *Type) *Type {
	c := t.clone()
	c.rec, c.uni = m.rec, m.uni
	return c
}

// WithoutMap is t with no map alternative.
func WithoutMap(t *Type) *Type {
	t = t.u()
	if t.rec == nil {
		return t
	}
	c := t.clone()
	c.rec, c.uni = nil, nil
	return c
}

// sameRec reports whether two records are the same by structure (2.5): the
// keys of both in code point order, each field's mark before its type, then
// the rests (F17 12.5 item 6). It stops at the first that differs.
func sameRec(a, b *Record) bool { return (&rctx{}).sameRec(a, b) }

func (c *rctx) sameRec(a, b *Record) bool {
	for i := 0; i < len(a.Fields) && i < len(b.Fields); i++ {
		// The fields are sorted by key, so the first index whose keys
		// differ holds the least key that only one record has.
		f, g := a.Fields[i], b.Fields[i]
		if f.Key != g.Key || f.Optional != g.Optional || !c.equal(f.Type, g.Type) {
			return false
		}
	}
	if len(a.Fields) != len(b.Fields) {
		return false
	}
	return c.equal(a.Rest, b.Rest)
}

// sameUnion compares two unions as sets of records.
func sameUnion(a, b *Union) bool { return (&rctx{}).sameUnion(a, b) }

func (c *rctx) sameUnion(a, b *Union) bool {
	if a == b {
		return true
	}
	if len(a.Variants) != len(b.Variants) {
		return false
	}
	used := make([]bool, len(b.Variants))
	for _, v := range a.Variants {
		found := false
		for j, w := range b.Variants {
			if !used[j] && c.sameRec(v, w) {
				used[j], found = true, true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Unite is Join, except that the map alternatives keep their variants and
// form a union when they can (4.5). It is made of named computations (F17
// 12.5 item 9): the whole Join of a and b, one computation, also when its
// map alternative is then replaced; one Equal for each test of two
// variants; and the Joins of the union's flat, each its own (flatOf). With
// a reference at the top of a or b, a Join decided before step 8 of 12.5
// item 4 is the result. Otherwise the variants are those of a and b with
// the references unfolded that step 8 unfolded; a reference it kept stands
// beside the result and gives no variant. Past the bound of pairs it panics
// with PairLimit, as Join does.
func Unite(a, b *Type) *Type {
	if len(a.refs) == 0 && len(b.refs) == 0 {
		return uniteMap(Join(a, b), a, b)
	}
	switch {
	case a.any || b.any:
		return Any
	case a.IsNever():
		return b
	case b.IsNever():
		return a
	}
	j, at8 := (&rctx{}).joinRefsAt(a, b)
	if !at8 {
		return j
	}
	ap, _ := splitRefs(a, b)
	bp, _ := splitRefs(b, a)
	return uniteMap(j, ap, bp)
}

// uniteMap gives j, the Join of a and b, F5's map alternative of Unite: the
// variants of a's map alternative and of b's, in that order, each dropped
// that is the same by structure as one taken before, when two or more are
// left and form a tagged union (4.5). Each test of two variants and each
// Join of the flat is a computation of its own (F17 12.5 item 9).
func uniteMap(j, a, b *Type) *Type {
	if a.any || b.any || a.rec == nil || b.rec == nil {
		return j
	}
	var vs []*Record
	todo := append(append([]*Record(nil), variants(a)...), variants(b)...)
	if !hasDeepRefs(a) {
		// a's own variants are not the same as one another: a union's tag
		// sets are disjoint, and a record is one variant. With no reference
		// in them, a test of two of them enters no pair and cannot pass the
		// bound, so it is false, and is not made. Then a chain of Unites
		// that adds one variant at a time tests each new one only.
		vs = append(vs, variants(a)...)
		todo = todo[len(vs):]
	}
	for _, v := range todo {
		dup := false
		for _, w := range vs {
			if sameRec(v, w) {
				dup = true
				break
			}
		}
		if !dup {
			vs = append(vs, v)
		}
	}
	if len(vs) >= 2 {
		if u, ok := newUnion(vs); ok {
			c := j.clone()
			c.rec, c.uni = flatOf(u.Variants), u
			return c
		}
	}
	return j
}

// keyType is the type of a key in a record: its field's type, else the
// rest (4.5 item 1).
func keyType(r *Record, k string) *Type {
	if f, ok := r.field(k); ok {
		return f.Type
	}
	return r.Rest
}

// HitAll gives the types of hit(M, f, S) and all(M, f, S) (4.5). hit is the
// variants in which the type of f is not disjoint from the literal set of
// S; all is the variants that list f as a required field whose type surely
// fits that set. The two serve the rules of facts: when a test of either, or
// the flat of the variants either leaves, passes the bound of pairs, both
// are never, so the test of the field gives no fact, true or false (F17
// 12.5 item 10).
func HitAll(t *Type, f string, s []string) (hit, all *Type) {
	lit := Lit(s...)
	var hs, as []*Record
	limit := Guard(func() {
		for _, v := range variants(t) {
			if !Disjoint(keyType(v, f), lit) {
				hs = append(hs, v)
			}
		}
		for _, v := range variants(t) {
			if g, ok := v.field(f); ok && !g.Optional && SurelyFits(g.Type, lit) {
				as = append(as, v)
			}
		}
		hit, all = MapOfVariants(hs), MapOfVariants(as)
	})
	if limit {
		return Never, Never
	}
	return hit, all
}

// TagType is the tag type of a union: every string of every tag set.
func TagType(u *Union) *Type { return u.tagType }

// VariantOf is the variant whose tag set holds s, or nil.
func VariantOf(u *Union, s string) *Record {
	for _, v := range u.Variants {
		if contains(tagSet(v, u.Tag), s) {
			return v
		}
	}
	return nil
}

// MarkTested marks a type that a test of a field narrowed (F5 5.2 item 3):
// a record it leaves still gives facts.
func MarkTested(t *Type) *Type {
	if t.rec == nil || t.tested {
		return t
	}
	c := t.clone()
	c.tested = true
	return c
}

// Tested reports the mark of MarkTested.
func (t *Type) Tested() bool { return t.tested }
