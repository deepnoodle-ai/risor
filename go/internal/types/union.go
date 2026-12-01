package types

import (
	"slices"
	"sort"
	"strings"
	"sync/atomic"
)

// This file is the tagged union of package F5 (spec/packages/f05-unions.md):
// two or more records told apart by a key each requires with its own
// strings.

// Union is a tagged union: its variants, in code point order of the least
// string of each tag set, and its tag.
type Union struct {
	Variants []*Record
	Tag      string
	tagType  *Type
	// ordered is set when each tag set's strings come after those of the
	// variant before, so the variant of a string is found by a binary
	// search (findVariant).
	ordered bool
	// stats are how the variants give each field of the flat record, by
	// index, when the flat was made key by key (flatPlainTag); else nil.
	// A union with one variant more or fewer then makes its flat from this
	// one's (pick, uniteInsert), not from all its variants again.
	stats []keyStat
}

// plainOnly turns the tag paths off (uniteInsert, the tag paths of
// WithoutType, HitAll and fitsMap), for the tests that compare them with
// the rules they stand for.
var plainOnly bool

// keyStat is how the variants of a union give one key of its flat record.
type keyStat struct {
	n   int32 // the variants that have the key
	opt int32 // of those, the ones in which it is optional
	// same is set when each of them has one type, the same as written,
	// with no description: the flat's type of the key, which a Join of it
	// with itself does not change.
	same bool
	// cls, when same is not set, are the types the variants give the key,
	// each once by structure, with the number of variants that give each
	// (classes); nil when the classes cannot stand for the types.
	cls []tclass
}

// tclass is one type that variants of a union give a key, and the number
// of those variants.
type tclass struct {
	t *Type
	n int32
}

// maxClasses bounds the classes of a key.
const maxClasses = 16

// Classes. A key's type in the flat is the fold of the Joins of the types
// the variants give it (flatPlainStats). The classes of a key let the flat
// of a union with some variants gone keep a key's type when every class
// still has a variant, and make it from the classes left when one has
// none, not from every variant left (subFlat). This holds when the fold of
// the types in any order, each any number of times, is the Join of the
// classes: when the Join of two types is the same in either order, of a
// type with itself is that type, and of three is the same however they
// are grouped. A Join of types with no reference, no description and no
// mark of a schema has those three laws unless two records of distinct
// types meet in it, which may form a union or not by which of them meet
// first. So the classes are kept only when at most one of them has a map
// alternative at any depth, none has a reference at any depth (as
// flatPlainStats asks), and none has a description or a mark (hasMarks).
// TestPickClassesMatchFlat compares the flats so made with flatOfUnion.

// litSet reports whether a type is a literal set of one or more strings
// and nothing else.
func litSet(t *Type) bool { return litOnly(t) && litLen(t) > 0 }

// hasMarks reports whether t has, at any depth, a description, a record
// marked closable, or a field with a fill or a base (package F1 4.4): marks
// that Equal and identical do not compare.
func hasMarks(m *Meter, t *Type) bool {
	for t.list != nil && t.rec == nil {
		t = t.list
	}
	if t.list != nil && hasMarks(m, t.list) {
		return true
	}
	for _, r := range ownVariants(t) {
		m.Tick()
		if r.Closable {
			return true
		}
		for _, f := range r.Fields {
			m.Tick()
			if f.Doc != "" || f.Fill != nil || f.Base != nil || hasMarks(m, f.Type) {
				return true
			}
		}
		if r.Rest != nil && hasMarks(m, r.Rest) {
			return true
		}
	}
	return false
}

// hasMap reports whether t has a map alternative at any depth: its own,
// or one of the element of its list.
func hasMap(t *Type) bool {
	for ; t != nil; t = t.list {
		if t.rec != nil {
			return true
		}
	}
	return false
}

// classOf is the index of the class of cls that t falls in, or -1: the
// class whose type is t, or one the same as t by structure (identical)
// when t has no mark. No type of a class has a mark.
func classOf(m *Meter, cls []tclass, t *Type) int {
	for i, c := range cls {
		if c.t == t {
			return i
		}
	}
	if hasMarks(m, t) {
		return -1
	}
	for i, c := range cls {
		m.Tick()
		if identical(m, c.t, t) {
			return i
		}
	}
	return -1
}

// newClass reports whether t may be a class of its own beside cls: it has
// no mark, cls has fewer than maxClasses, and t has no map alternative or
// no class has one.
func newClass(m *Meter, cls []tclass, t *Type) bool {
	if len(cls) >= maxClasses || hasMarks(m, t) {
		return false
	}
	if hasMap(t) {
		for _, c := range cls {
			if hasMap(c.t) {
				return false
			}
		}
	}
	return true
}

// withClass is a copy of cls with t counted once more, or nil when t
// falls in no class and may not be one of its own.
func withClass(m *Meter, cls []tclass, t *Type) []tclass {
	if i := classOf(m, cls, t); i >= 0 {
		out := append([]tclass(nil), cls...)
		out[i].n++
		return out
	}
	if !newClass(m, cls, t) {
		return nil
	}
	return append(append(make([]tclass, 0, len(cls)+1), cls...), tclass{t: t, n: 1})
}

// joinClasses is the fold of flatPlainStats over the types of the classes,
// in their order.
func joinClasses(m *Meter, cls []tclass) *Type {
	t := cls[0].t
	var lits []string
	for _, c := range cls[1:] {
		m.Tick()
		f := c.t
		switch {
		case lits != nil && litSet(f):
			lits = append(lits, f.litsM(m)...)
		case lits != nil:
			t = m.Join(&Type{str: strLits, lit0: sortedSet(m, lits)}, f)
			lits = nil
		case t != f && litSet(t) && litSet(f):
			lits = append(append([]string(nil), t.litsM(m)...), f.litsM(m)...)
		default:
			t = m.Join(t, f)
		}
	}
	if lits != nil {
		t = &Type{str: strLits, lit0: sortedSet(m, lits)}
	}
	return t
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
func FindTag(recs []*Record) (string, bool) { return findTag(nil, recs) }

func findTag(m *Meter, recs []*Record) (string, bool) {
	if len(recs) < 2 {
		return "", false
	}
	for _, f := range recs[0].Fields { // sorted by key: the first that holds is the least
		m.Tick() // before the filter: a record of many keys none of which is a tag
		if f.Optional || f.Fill != nil || !litOnly(f.Type) {
			continue
		}
		if tagOf(m, recs, f.Key) {
			return f.Key, true
		}
	}
	return "", false
}

// tagOf reports whether key k is a tag of recs: each requires it with a
// literal set and nothing else, and no string is in two of the sets. While
// the sets come in increasing order, as those of a union's variants do, no
// string can repeat; otherwise the strings are sorted to find one that
// does.
func tagOf(m *Meter, recs []*Record, k string) bool {
	inOrder, n := true, 0
	var last string
	for i, r := range recs {
		m.Tick()
		// A key that any record fills is no tag (F5 8.1 item 6, 8.3 item 8).
		g, has := r.field(k)
		if !has || g.Optional || g.Fill != nil || !litOnly(g.Type) {
			return false
		}
		ls := g.Type.litsM(m) // sorted, each once
		if i > 0 && ls[0] <= last {
			inOrder = false
		}
		last = ls[len(ls)-1]
		n += len(ls)
	}
	if inOrder {
		return true
	}
	all := make([]string, 0, n)
	for _, r := range recs {
		m.Tick()
		g, _ := r.field(k)
		all = append(all, g.Type.litsM(m)...)
	}
	sortStrings(m, all)
	for i := 1; i < len(all); i++ {
		if i&1023 == 0 {
			m.Tick()
		}
		if all[i] == all[i-1] {
			return false
		}
	}
	return true
}

// tagSet is the tag set of a variant. A set taken from a larger one is
// made whole once, a test of m in each 1,024 strings.
func tagSet(m *Meter, r *Record, tag string) []string {
	f, _ := r.field(tag)
	return f.Type.litsM(m)
}

// newUnion makes the union of records that form one, or false.
func newUnion(m *Meter, recs []*Record) (*Union, bool) {
	tag, ok := findTag(m, recs)
	if !ok {
		return nil, false
	}
	// The variants by the least string of each tag set. Records that come
	// in that order already, as a part of a union's variants does, are not
	// sorted again.
	inOrder, n := true, 0
	prev := ""
	for i, r := range recs {
		m.Tick()
		set := tagSet(m, r, tag)
		if i > 0 && set[0] < prev {
			inOrder = false
		}
		prev = set[0]
		n += len(set)
	}
	vs := append(make([]*Record, 0, len(recs)), recs...)
	if !inOrder {
		type variant struct {
			r   *Record
			set []string
		}
		byTag := make([]variant, len(vs))
		for i, r := range vs {
			if i&1023 == 0 {
				m.Tick()
			}
			byTag[i] = variant{r, tagSet(m, r, tag)}
		}
		slices.SortFunc(byTag, func(a, b variant) int { m.Tick(); return strings.Compare(a.set[0], b.set[0]) })
		for i, v := range byTag {
			vs[i] = v.r
		}
	}
	u := &Union{Variants: vs, Tag: tag}
	all := make([]string, 0, n)
	disjoint := true // each set's strings after those of the set before
	for i, v := range vs {
		m.Tick()
		set := tagSet(m, v, tag)
		if i > 0 && set[0] < all[len(all)-1] {
			disjoint = false
		}
		all = append(all, set...)
	}
	if disjoint {
		// Distinct and in order: the literal set as it is.
		u.tagType = &Type{str: strLits, lit0: all}
	} else {
		u.tagType = m.lit(all)
	}
	u.ordered = disjoint
	return u, true
}

// findVariant is the index of the variant of an ordered union whose tag
// set holds s, or -1. It reads each tag set through firstLit and hasLit, which do not make a
// set taken from a larger one whole.
func findVariant(u *Union, s string) int {
	vs := u.Variants
	set := func(i int) *Type { f, _ := vs[i].field(u.Tag); return f.Type }
	i := sort.Search(len(vs), func(i int) bool { return firstLit(set(i)) > s }) - 1
	if i >= 0 && hasLit(set(i), s) {
		return i
	}
	return -1
}

// flatOf is the Join of records folded from the left, each Join of the fold
// a computation of its own (F17 12.5). Unlike flatOfUnion, it is a plain
// record Join for records that form no union, so it keeps schema fills
// (F1 4.4 item 3).
func flatOf(m *Meter, vs []*Record) *Record {
	if r, ok := flatPlain(m, vs); ok {
		return r
	}
	r := vs[0]
	for _, v := range vs[1:] {
		r = joinRec(m, r, v)
	}
	return r
}

// flatOfUnion is flat(U) (2.3): the flat of a tagged union's variants. The
// Join of their tags is the union's tag type, which flatPlain then does not
// make again. It keeps the stats of a flat made key by key in u, which is new
// and not yet shared.
func flatOfUnion(m *Meter, u *Union) *Record {
	if r, st, ok := flatPlainStats(m, u.Variants, u.Tag, u.tagType); ok {
		u.stats = st
		return r
	}
	return flatOfFold(m, u.Variants)
}

// flatOfFold is the fold of flatOfUnion when flatPlainStats does not apply.
// Flattening a tagged union drops schema fills (F1 4.4 item 3, F5 8.2 item 4,
// R433), keeping Closable marks so an outer Join still knows whether the
// union was closable (F5 8.2 item 3).
func flatOfFold(m *Meter, vs []*Record) *Record {
	s := fillStripper{m: m}
	r := s.rec(vs[0])
	for _, v := range vs[1:] {
		r = joinRec(m, r, s.rec(v))
	}
	return r
}

// hasDeepFills reports whether t holds a schema fill at any depth.
// seen caches types already shown fill-free in the current scan.
func hasDeepFills(m *Meter, t *Type, seen *map[*Type]bool) bool {
	if t == nil || t.any || (t.list == nil && t.rec == nil) {
		return false
	}
	if *seen != nil && (*seen)[t] {
		return false
	}
	if t.list != nil && hasDeepFills(m, t.list, seen) {
		return true
	}
	for _, r := range ownVariants(t) {
		m.Tick()
		for _, f := range r.Fields {
			m.Tick()
			if f.Fill != nil || hasDeepFills(m, f.Type, seen) {
				return true
			}
		}
		if hasDeepFills(m, r.Rest, seen) {
			return true
		}
	}
	if *seen == nil {
		*seen = map[*Type]bool{}
	}
	(*seen)[t] = true
	return false
}

// fillStripper drops schema fills (Base and Fill) at every depth while
// keeping Closable marks. Types with no fills are returned unchanged.
type fillStripper struct {
	m     *Meter
	memoT map[*Type]*Type
	memoR map[*Record]*Record
}

func (s *fillStripper) rec(r *Record) *Record {
	if r == nil {
		return nil
	}
	if s.memoR != nil {
		if out, ok := s.memoR[r]; ok {
			return out
		}
	}
	changed := false
	for _, f := range r.Fields {
		s.m.Tick()
		if f.Fill != nil || f.Base != nil || s.typ(f.Type) != f.Type {
			changed = true
			break
		}
	}
	if !changed && s.typ(r.Rest) != r.Rest {
		changed = true
	}
	out := r
	if changed {
		fs := make([]Field, len(r.Fields))
		for i, f := range r.Fields {
			s.m.Tick()
			fs[i] = Field{Key: f.Key, Type: s.typ(f.Type), Optional: f.Optional, Doc: f.Doc}
		}
		out = &Record{Fields: fs, Rest: s.typ(r.Rest), Closable: r.Closable, keyx: atomic.LoadInt32(&r.keyx), docx: atomic.LoadInt32(&r.docx)}
	}
	if s.memoR == nil {
		s.memoR = map[*Record]*Record{}
	}
	s.memoR[r] = out
	return out
}

func (s *fillStripper) typ(t *Type) *Type {
	if t == nil || t.any || (t.list == nil && t.rec == nil) {
		return t
	}
	if s.memoT != nil {
		if out, ok := s.memoT[t]; ok {
			return out
		}
	}
	out := t
	list := s.typ(t.list)
	changed := list != t.list
	var rec *Record
	var uni *Union
	switch {
	case t.uni != nil:
		var vs []*Record
		for i, v := range t.uni.Variants {
			nv := s.rec(v)
			if nv != v && vs == nil {
				vs = make([]*Record, len(t.uni.Variants))
				copy(vs, t.uni.Variants[:i])
			}
			if vs != nil {
				vs[i] = nv
			}
		}
		if vs != nil {
			changed = true
			u := s.m.MapOfVariants(vs)
			rec, uni = u.rec, u.uni
		} else {
			rec, uni = t.rec, t.uni
		}
	case t.rec != nil:
		rec = s.rec(t.rec)
		if rec != t.rec {
			changed = true
		}
	}
	if changed {
		c := t.clone()
		c.list, c.rec, c.uni = list, rec, uni
		out = c
	}
	if s.memoT == nil {
		s.memoT = map[*Type]*Type{}
	}
	s.memoT[t] = out
	return out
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
func flatPlain(m *Meter, vs []*Record) (*Record, bool) { return flatPlainTag(m, vs, "", nil) }

// flatPlainTag is flatPlain, given the tag of the variants and its type,
// the Join of the tag sets, when they form a union; else tagType is nil.
// The tag type, not the tag, tells the two apart: a tag may be the empty
// key.
func flatPlainTag(m *Meter, vs []*Record, tag string, tagType *Type) (*Record, bool) {
	r, _, ok := flatPlainStats(m, vs, tag, tagType)
	return r, ok
}

// flatPlainStats is flatPlainTag, and the stats of each key of the flat.
func flatPlainStats(m *Meter, vs []*Record, tag string, tagType *Type) (*Record, []keyStat, bool) {
	if len(vs) < 2 {
		return nil, nil, false
	}
	var seenFills map[*Type]bool
	for _, v := range vs {
		m.Tick()
		if !v.Rest.IsNever() || v.Closable {
			return nil, nil, false
		}
		for _, f := range v.Fields {
			m.Tick()
			if f.Fill != nil || hasDeepRefs(m, f.Type) || hasDeepFills(m, f.Type, &seenFills) {
				return nil, nil, false
			}
		}
	}
	type acc struct {
		key  string
		t    *Type
		lits []string // when set, the strings of the Join so far, unsorted
		n    int      // the variants that have the key
		nopt int      // of them, those in which it is optional
		// first is the type of the key in the first variant that has it;
		// same, that each has that type, with no description.
		first *Type
		same  bool
		// cls are the classes of the key's types so far, while they can
		// stand for them; noCls once they cannot.
		cls   []tclass
		noCls bool
	}
	// The keys in the order first met, each with its place in accs: one
	// slice of them, not one value for each key.
	nf := 0
	for i, v := range vs {
		if i&1023 == 0 {
			m.Tick()
		}
		nf += len(v.Fields)
	}
	keys := make(map[string]int, len(vs[0].Fields)+len(vs[len(vs)-1].Fields))
	var accs []acc
	lit := litSet
	// class counts t in the classes of a.
	class := func(a *acc, t *Type) {
		if a.noCls {
			return
		}
		if i := classOf(m, a.cls, t); i >= 0 {
			a.cls[i].n++
		} else if newClass(m, a.cls, t) {
			a.cls = append(a.cls, tclass{t: t, n: 1})
		} else {
			a.cls, a.noCls = nil, true
		}
	}
	for _, v := range vs {
		for _, f := range v.Fields {
			m.Tick()
			i, ok := keys[f.Key]
			if !ok {
				a := acc{key: f.Key, t: f.Type, n: 1, first: f.Type}
				if f.Optional {
					a.nopt = 1
				}
				if tagType != nil && f.Key == tag {
					a.t = tagType
					a.noCls = true
				} else {
					a.same = !hasDocs(m, f.Type)
					class(&a, f.Type)
				}
				if accs == nil {
					accs = make([]acc, 0, min(nf, 2*len(vs[0].Fields)+8))
				}
				keys[f.Key] = len(accs)
				accs = append(accs, a)
				continue
			}
			a := &accs[i]
			a.n++
			if f.Optional {
				a.nopt++
			}
			a.same = a.same && f.Type == a.first
			if tagType != nil && f.Key == tag {
				// Each variant requires the tag with a set of its own.
				continue
			}
			class(a, f.Type)
			switch {
			case a.lits != nil && lit(f.Type):
				a.lits = append(a.lits, f.Type.litsM(m)...)
			case a.lits != nil:
				a.t = m.Join(&Type{str: strLits, lit0: sortedSet(m, a.lits)}, f.Type)
				a.lits = nil
			case a.t != f.Type && lit(a.t) && lit(f.Type):
				// Two types, so the Join is a new set, not either one.
				a.lits = append(append([]string(nil), a.t.litsM(m)...), f.Type.litsM(m)...)
			default:
				a.t = m.Join(a.t, f.Type)
			}
		}
	}
	slices.SortFunc(accs, func(a, b acc) int { m.Tick(); return strings.Compare(a.key, b.key) })
	fs := make([]Field, len(accs))
	st := make([]keyStat, len(accs))
	for i := range accs {
		a := &accs[i]
		t := a.t
		if a.lits != nil {
			t = &Type{str: strLits, lit0: sortedSet(m, a.lits)}
		}
		fs[i] = Field{Key: a.key, Type: t, Optional: a.nopt > 0 || a.n < len(vs)}
		st[i] = keyStat{n: int32(a.n), opt: int32(a.nopt), same: a.same}
		if !a.same && !a.noCls {
			st[i].cls = a.cls
		}
	}
	return &Record{Fields: fs, Rest: vs[len(vs)-1].Rest}, st, true
}

// pick is MapOfVariants of the variants of x's union at the indices keep,
// in increasing order, made from x's map alternative. The variants keep
// their order. Their tag is the union's, unless a lesser key is a tag of
// theirs. The tag type is made from their tag sets, which come in order
// when the union's do. The flat is the union's flat with the keys the
// variants dropped took away (subFlat), when its stats allow; else it is
// made from the variants. TestPickMatchesMapOfVariants compares the two.
func (m *Meter) pick(x *Type, keep []int) *Type {
	u := x.uni
	vs := u.Variants
	switch len(keep) {
	case 0:
		return Never
	case 1:
		return vs[keep[0]].altType()
	case len(vs):
		return &Type{rec: x.rec, uni: u}
	}
	// Variants kept in one run share the union's slices: a narrowing that
	// takes them one at a time from either end, as a run of tests of the
	// tag does, then makes a union of a few records for each, not one of
	// all the variants left.
	lo, hi := keep[0], keep[len(keep)-1]+1
	run := hi-lo == len(keep)
	var left, gone []*Record
	if run {
		m.Tick()
		left = vs[lo:hi:hi]
		gone = make([]*Record, 0, len(vs)-len(keep))
		gone = append(append(gone, vs[:lo]...), vs[hi:]...)
	} else {
		left = make([]*Record, len(keep))
		gone = make([]*Record, 0, len(vs)-len(keep))
		j := 0
		for i, v := range vs {
			m.Tick()
			if j < len(keep) && keep[j] == i {
				left[j] = v
				j++
			} else {
				gone = append(gone, v)
			}
		}
	}
	for _, f := range left[0].Fields {
		m.Tick()
		if f.Key >= u.Tag {
			break
		}
		if !f.Optional && f.Fill == nil && litOnly(f.Type) && tagOf(m, left, f.Key) {
			return m.MapOfVariants(left)
		}
	}
	nu := &Union{Variants: left, Tag: u.Tag, ordered: u.ordered}
	switch {
	case u.ordered && run && u.tagType.less == nil:
		// The sets of a run of variants are a run of the tag type's strings.
		ls := u.tagType.litsM(m)
		start, end := 0, len(ls)
		if lo > 0 {
			start = sort.SearchStrings(ls, tagSet(m, vs[lo], u.Tag)[0])
		}
		if hi < len(vs) {
			end = sort.SearchStrings(ls, tagSet(m, vs[hi], u.Tag)[0])
		}
		nu.tagType = &Type{str: strLits, lit0: ls[start:end:end]}
	case u.ordered:
		nu.tagType = orderedTags(m, u, gone)
	default:
		n := 0
		for _, v := range left {
			m.Tick()
			n += len(tagSet(m, v, u.Tag))
		}
		all := make([]string, 0, n)
		for _, v := range left {
			m.Tick()
			all = append(all, tagSet(m, v, u.Tag)...)
		}
		nu.tagType = m.lit(all)
	}
	var out *Type
	if rec, st, ok := subFlat(m, x.rec, u.stats, nu, gone); ok {
		nu.stats = st
		out = &Type{rec: rec, uni: nu}
	} else {
		out = &Type{rec: flatOfUnion(m, nu), uni: nu}
	}
	// Some of x's variants, and a flat made from them, have no reference
	// and no description when x has none.
	keepWalks(out, x, x)
	return out
}

// orderedTags is the tag type of an ordered union's variants but those
// gone, which come in the union's order. The tag type of an ordered union
// holds the sets of its variants in their order, one after another, so it
// is the tag type with the sets of the variants gone taken out: a set that
// keeps the tag type and the strings taken out while they are fewer than
// those left (withoutLits), not the set of each variant left, read from its
// record.
func orderedTags(m *Meter, u *Union, gone []*Record) *Type {
	var drop []string // sorted: the sets are disjoint and in order
	for _, g := range gone {
		m.Tick()
		drop = append(drop, tagSet(m, g, u.Tag)...)
	}
	return withoutLits(m, u.tagType, drop)
}

// subFlat is the flat of the union nu, whose variants are those of a
// union with flat flat and stats st but the variants gone. A key that no
// variant left has is dropped; a key is optional when a variant left lacks
// it or has it optional; the tag has nu's tag type. A key's type stays
// when no variant gone has it, or when every variant that has it has one
// type (keyStat.same); otherwise its Join may be smaller now, and false
// is returned.
func subFlat(m *Meter, flat *Record, st []keyStat, nu *Union, gone []*Record) (*Record, []keyStat, bool) {
	if st == nil || len(st) != len(flat.Fields) {
		return nil, nil, false
	}
	dec := make([]keyStat, len(st))
	var decCls [][]int32 // of each key with classes, the variants gone of each class
	for _, g := range gone {
		for _, f := range g.Fields {
			m.Tick()
			i := sort.Search(len(flat.Fields), func(i int) bool { return flat.Fields[i].Key >= f.Key })
			if i == len(flat.Fields) || flat.Fields[i].Key != f.Key {
				return nil, nil, false
			}
			if f.Key != nu.Tag && !st[i].same {
				k := -1
				if st[i].cls != nil {
					k = classOf(m, st[i].cls, f.Type)
				}
				if k < 0 {
					return nil, nil, false
				}
				if decCls == nil {
					decCls = make([][]int32, len(st))
				}
				if decCls[i] == nil {
					decCls[i] = make([]int32, len(st[i].cls))
				}
				decCls[i][k]++
			}
			dec[i].n++
			if f.Optional {
				dec[i].opt++
			}
		}
	}
	n := int32(len(nu.Variants))
	fs := make([]Field, 0, len(flat.Fields))
	ns := make([]keyStat, 0, len(flat.Fields))
	for i, f := range flat.Fields {
		m.Tick()
		c := st[i].n - dec[i].n
		if c == 0 {
			continue
		}
		o := st[i].opt - dec[i].opt
		t := f.Type
		s := keyStat{n: c, opt: o, same: st[i].same, cls: st[i].cls}
		switch {
		case f.Key == nu.Tag:
			t = nu.tagType
		case decCls != nil && decCls[i] != nil:
			// The classes left; with one gone, the key's type is made
			// from those left.
			cls := make([]tclass, 0, len(s.cls))
			for k, cl := range s.cls {
				if r := cl.n - decCls[i][k]; r > 0 {
					cls = append(cls, tclass{t: cl.t, n: r})
				}
			}
			if len(cls) < len(s.cls) {
				t = joinClasses(m, cls)
			}
			s.cls = cls
		}
		fs = append(fs, Field{Key: f.Key, Type: t, Optional: c < n || o > 0})
		ns = append(ns, s)
	}
	return &Record{Fields: fs, Rest: flat.Rest}, ns, true
}

// sortedSet sorts strings and drops repeats, in place.
func sortedSet(m *Meter, ss []string) []string {
	sortStrings(m, ss)
	out := ss[:0]
	for i, s := range ss {
		if i&1023 == 0 {
			m.Tick()
		}
		if len(out) == 0 || s != out[len(out)-1] {
			out = append(out, s)
		}
	}
	return out
}

// MapOfVariants is "the type of V" (4.5 item 2) for records that form a
// union or are one record: a record, a union, or never. Records that form no
// union give the record Join of them.
func MapOfVariants(vs []*Record) *Type { return (*Meter)(nil).MapOfVariants(vs) }

// MapOfVariants is MapOfVariants, metered.
func (m *Meter) MapOfVariants(vs []*Record) *Type {
	switch len(vs) {
	case 0:
		return Never
	case 1:
		return RecType(vs[0])
	}
	if u, ok := newUnion(m, vs); ok {
		return &Type{rec: flatOfUnion(m, u), uni: u}
	}
	return RecType(flatOf(m, vs))
}

// FormUnion is the map alternative of records that form a tagged union, or
// false when they form none (3.1, 8.1).
func FormUnion(vs []*Record) (*Type, bool) {
	if len(vs) == 1 {
		return RecType(vs[0]), true
	}
	if _, ok := newUnion(nil, vs); !ok {
		return nil, false
	}
	return MapOfVariants(vs), true
}

// WithMap replaces the map alternative of t by that of m.
func WithMap(t, m *Type) *Type {
	c := t.clone()
	c.rec, c.uni = m.rec, m.uni
	keepWalks(c, t, m)
	return c
}

// keepWalks gives c, made of the parts of a and b, what the walks of
// hasDeepRefs and hasDocs found in them when they found nothing in
// either: then they find nothing in c, and are not made again (#767).
func keepWalks(c, a, b *Type) {
	if atomic.LoadInt32(&a.deep) == 1 && atomic.LoadInt32(&b.deep) == 1 {
		atomic.StoreInt32(&c.deep, 1)
	}
	if atomic.LoadInt32(&a.docs) == 1 && atomic.LoadInt32(&b.docs) == 1 {
		atomic.StoreInt32(&c.docs, 1)
	}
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
func sameRec(m *Meter, a, b *Record) bool { return (&rctx{m: m}).sameRec(a, b) }

func (c *rctx) sameRec(a, b *Record) bool {
	for i := 0; i < len(a.Fields) && i < len(b.Fields); i++ {
		c.m.Tick()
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
func sameUnion(m *Meter, a, b *Union) bool { return (&rctx{m: m}).sameUnion(a, b) }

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
			c.m.Tick()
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
func Unite(a, b *Type) *Type { return (*Meter)(nil).Unite(a, b) }

// Unite is Unite, metered.
func (m *Meter) Unite(a, b *Type) *Type {
	if len(a.refs) == 0 && len(b.refs) == 0 {
		return uniteMap(m, m.Join(a, b), a, b)
	}
	switch {
	case a.any || b.any:
		return Any
	case a.IsNever():
		return b
	case b.IsNever():
		return a
	}
	j, at8 := (&rctx{m: m}).joinRefsAt(a, b)
	if !at8 {
		return j
	}
	ap, _ := splitRefs(m, a, b)
	bp, _ := splitRefs(m, b, a)
	return uniteMap(m, j, ap, bp)
}

// uniteMap gives j, the Join of a and b, F5's map alternative of Unite: the
// variants of a's map alternative and of b's, in that order, each dropped
// that is the same by structure as one taken before, when two or more are
// left and form a tagged union (4.5). Each test of two variants and each
// Join of the flat is a computation of its own (F17 12.5 item 9).
func uniteMap(m *Meter, j, a, b *Type) *Type {
	if a.any || b.any || a.rec == nil || b.rec == nil {
		return j
	}
	if !plainOnly {
		if r, ok := uniteInsert(m, j, a, b); ok {
			return r
		}
	}
	var vs []*Record
	todo := append(append([]*Record(nil), variants(a)...), variants(b)...)
	if !hasDeepRefs(m, a) {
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
			m.Tick()
			if sameRec(m, v, w) {
				dup = true
				break
			}
		}
		if !dup {
			vs = append(vs, v)
		}
	}
	if len(vs) >= 2 {
		if u, ok := newUnion(m, vs); ok {
			c := j.clone()
			c.rec, c.uni = flatOfUnion(m, u), u
			return c
		}
	}
	return j
}

// uniteInsert is uniteMap when a's map alternative is an ordered union
// whose flat was made key by key, and b's is one record v, with no
// reference in either, that requires a's tag with a set of strings that
// falls between the sets of two variants of a. Then v is the same as no
// variant of a, as their tags differ; the tag of a's variants and v is a's
// (a lesser key that is no tag of a's variants is none of theirs and v's);
// and v goes in at its place in the order. The flat, made key by key from
// the variants, is the Join of a's flat and v, which is j's record: a Join
// of records with no reference and no description is the same in any
// order. (A Join of two types the same by structure keeps the description
// of one of them, by their order, so with a description at any depth the
// flat is made again in the order of the tags.) Otherwise false.
// TestUniteInsertMatchesUniteMap compares it with the steps of uniteMap.
func uniteInsert(m *Meter, j, a, b *Type) (*Type, bool) {
	u := a.uni
	if u == nil || !u.ordered || u.stats == nil || b.uni != nil || j.rec == nil || j.uni != nil ||
		hasDeepRefs(m, a) || hasDeepRefs(m, b) || hasDocs(m, a) || hasDocs(m, b) {
		return nil, false
	}
	v := b.rec
	if !v.Rest.IsNever() || v.Closable {
		return nil, false
	}
	for _, f := range v.Fields {
		m.Tick()
		if f.Fill != nil {
			return nil, false
		}
	}
	g, ok := v.field(u.Tag)
	if !ok || g.Optional || !litOnly(g.Type) || litLen(g.Type) == 0 {
		return nil, false
	}
	set := g.Type.litsM(m)
	vs := u.Variants
	p := sort.Search(len(vs), func(i int) bool { return tagSet(m, vs[i], u.Tag)[0] > set[0] })
	if p > 0 {
		if prev := tagSet(m, vs[p-1], u.Tag); prev[len(prev)-1] >= set[0] {
			return nil, false
		}
	}
	if p < len(vs) && tagSet(m, vs[p], u.Tag)[0] <= set[len(set)-1] {
		return nil, false
	}
	// The stats of j's record, whose keys are those of a's flat and of v.
	flat := a.rec
	st := make([]keyStat, 0, len(j.rec.Fields))
	i, k := 0, 0
	for i < len(flat.Fields) || k < len(v.Fields) {
		m.Tick()
		switch {
		case k >= len(v.Fields) || (i < len(flat.Fields) && flat.Fields[i].Key < v.Fields[k].Key):
			st = append(st, u.stats[i])
			i++
		case i >= len(flat.Fields) || v.Fields[k].Key < flat.Fields[i].Key:
			f := v.Fields[k]
			s := keyStat{n: 1, same: f.Key != u.Tag && !hasDocs(m, f.Type)}
			if f.Optional {
				s.opt = 1
			}
			st = append(st, s)
			k++
		default:
			f, s := v.Fields[k], u.stats[i]
			s.n++
			if f.Optional {
				s.opt++
			}
			wasSame := s.same
			s.same = s.same && f.Type == flat.Fields[i].Type
			switch {
			case f.Key == u.Tag || s.same:
				s.cls = nil
			case wasSame:
				// The variants of a gave the key one type, the flat's.
				s.cls = nil
				if one := []tclass{{t: flat.Fields[i].Type, n: s.n - 1}}; !hasMarks(m, one[0].t) {
					s.cls = withClass(m, one, f.Type)
				}
			case s.cls != nil:
				s.cls = withClass(m, s.cls, f.Type)
			}
			st = append(st, s)
			i, k = i+1, k+1
		}
	}
	if len(st) != len(j.rec.Fields) {
		return nil, false
	}
	nvs := make([]*Record, 0, len(vs)+1)
	nvs = append(append(append(nvs, vs[:p]...), v), vs[p:]...)
	ls := u.tagType.litsM(m)
	q := sort.SearchStrings(ls, set[0])
	lits := make([]string, 0, len(ls)+len(set))
	lits = append(append(append(lits, ls[:q]...), set...), ls[q:]...)
	nu := &Union{Variants: nvs, Tag: u.Tag, tagType: &Type{str: strLits, lit0: lits}, ordered: true, stats: st}
	c := j.clone()
	c.rec, c.uni = j.rec, nu
	return c, true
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
func HitAll(t *Type, f string, s []string) (hit, all *Type) { return (*Meter)(nil).HitAll(t, f, s) }

// HitAll is HitAll, metered.
func (m *Meter) HitAll(t *Type, f string, s []string) (hit, all *Type) {
	if u := t.uni; u != nil && len(t.refs) == 0 && u.Tag == f && u.ordered && !plainOnly {
		// f is the tag: the type of f in a variant is its tag set, which
		// is not disjoint from S when it holds a string of S, and surely
		// fits S when each of its strings is in S. The variants of the
		// strings of S are found by their tags, not tested one by one.
		ss := m.lit(s).lits()
		var hi, ai []int
		for _, str := range ss {
			m.Tick()
			if i := findVariant(u, str); i >= 0 && (len(hi) == 0 || hi[len(hi)-1] != i) {
				hi = append(hi, i)
			}
		}
		sort.Ints(hi)
		for _, i := range hi {
			in := true
			for _, l := range tagSet(m, u.Variants[i], f) {
				m.Tick()
				if !contains(ss, l) {
					in = false
					break
				}
			}
			if in {
				ai = append(ai, i)
			}
		}
		if Guard(func() { hit, all = m.pick(t, hi), m.pick(t, ai) }) {
			return Never, Never
		}
		return hit, all
	}
	lit := m.lit(s)
	var hs, as []*Record
	limit := Guard(func() {
		for _, v := range variants(t) {
			m.Tick()
			if !m.Disjoint(keyType(v, f), lit) {
				hs = append(hs, v)
			}
		}
		for _, v := range variants(t) {
			m.Tick()
			if g, ok := v.field(f); ok && !g.Optional && m.SurelyFits(g.Type, lit) {
				as = append(as, v)
			}
		}
		hit, all = m.MapOfVariants(hs), m.MapOfVariants(as)
	})
	if limit {
		return Never, Never
	}
	return hit, all
}

// TagType is the tag type of a union: every string of every tag set.
func TagType(u *Union) *Type { return u.tagType }

// VariantOf is the variant whose tag set holds s, or nil.
func VariantOf(u *Union, s string) *Record { return (*Meter)(nil).VariantOf(u, s) }

// VariantOf is VariantOf, metered.
func (m *Meter) VariantOf(u *Union, s string) *Record {
	for _, v := range u.Variants {
		m.Tick()
		if contains(tagSet(m, v, u.Tag), s) {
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
	keepWalks(c, t, t)
	return c
}

// Tested reports the mark of MarkTested.
func (t *Type) Tested() bool { return t.tested }
