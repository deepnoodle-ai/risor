package types

// This file is the helpers of package F4 6.2: surely fits, disjoint and
// without.

// SurelyFits reports whether every value of S conforms to T: Fits(S, T)
// holds and did not use any. any surely fits only any.
func SurelyFits(s, t *Type) bool { return (*Meter)(nil).SurelyFits(s, t) }

// SurelyFits is SurelyFits, metered.
func (m *Meter) SurelyFits(s, t *Type) bool {
	if t.any {
		return true
	}
	if s.any {
		return false
	}
	ok, used := m.Fits(s, t)
	return ok && !used
}

// alts gives the alternatives of a type, each as a type of one
// alternative. A literal set is one alternative.
//
// Without withVariants, the variants of the map alternative are left out.
func alts(m *Meter, t *Type, withVariants bool) []*Type {
	vs := variants(t)
	if !withVariants {
		vs = nil
	}
	out := make([]*Type, 0, 6+len(vs)+len(t.opaque)+len(t.vars))
	if t.null {
		out = append(out, Null)
	}
	if t.boolean {
		out = append(out, Bool)
	}
	switch t.num {
	case numInt:
		out = append(out, Int)
	case numFloat:
		out = append(out, Float)
	}
	switch t.str {
	case strAll:
		out = append(out, String)
	case strLits:
		out = append(out, &Type{str: strLits, lits: t.lits})
	}
	if t.list != nil {
		out = append(out, &Type{list: t.list})
	}
	for _, v := range vs { // F5: each variant is an alternative
		m.Tick()
		out = append(out, v.altType())
	}
	for _, o := range t.opaque {
		m.Tick()
		out = append(out, Opaque(o))
	}
	for _, v := range t.vars {
		out = append(out, Var(v))
	}
	return out
}

// SurelyFitsFact is SurelyFits for a rule of facts (F17 12.5 item 10): a
// test that passes the bound of pairs does not hold, and ends nothing.
func SurelyFitsFact(s, t *Type) (ok bool) { return (*Meter)(nil).SurelyFitsFact(s, t) }

// SurelyFitsFact is SurelyFitsFact, metered.
func (m *Meter) SurelyFitsFact(s, t *Type) (ok bool) {
	if Guard(func() { ok = m.SurelyFits(s, t) }) {
		return false
	}
	return ok
}

// OneFactType reports whether two facts of F4 6.4 item 3 are about one
// type (F17 12.5 item 10, R418): the two are identical as written, or the
// same by structure with no reference at any depth of either. It enters no
// pair.
func OneFactType(a, b *Type) bool { return (*Meter)(nil).OneFactType(a, b) }

// OneFactType is OneFactType, metered.
func (m *Meter) OneFactType(a, b *Type) bool {
	if identical(a, b) {
		return true
	}
	if hasDeepRefs(a) || hasDeepRefs(b) {
		return false
	}
	return m.Equal(a, b)
}

// WithoutType is without(X, T): the type left of X when a value of type X
// is known not to conform to T. It applies a does-not-conform fact, so a
// test in it that passes the bound of pairs does not hold, and the
// alternative or the variant stays (F17 12.5 item 10).
func WithoutType(x, t *Type) *Type { return (*Meter)(nil).WithoutType(x, t) }

// WithoutType is WithoutType, metered.
func (m *Meter) WithoutType(x, t *Type) *Type {
	if x.IsAny() {
		return Any
	}
	// F17 12.4: a reference that shares a kind with T, null included, is
	// unfolded; one that shares none is an alternative T does not take.
	var kept []*Named
	if len(x.refs) > 0 {
		p := x.plain()
		for _, n := range x.refs {
			m.Tick()
			r := Ref(n)
			if SharesKind(r, t) || (n.def.null && t.HasNull()) {
				p = mergeKinds(m, p, n.def)
			} else {
				kept = append(kept, n)
			}
		}
		x = p
	}
	out := Never
	// With x's map alternative an ordered union, and T's map alternative
	// records that each require its tag with a set of strings, a variant
	// can surely fit T only when its tag set holds one of those strings:
	// another fails the fit at the tag. So only the variants of those
	// strings are tested, and the variants left are picked from the union
	// (pick). TestWithoutTypeByTag compares it with the test of each.
	var drop []int
	byTag := false
	if u := x.uni; u != nil && u.ordered && !plainOnly {
		if ls, ok := tagLits(t, u.Tag); ok {
			byTag = true
			for _, i := range variantsOf(m, u, ls) {
				if m.SurelyFitsFact(u.Variants[i].altType(), t) {
					drop = append(drop, i)
				}
			}
		}
	}
	as := alts(m, x, !byTag)
	var left []*Record // the variants left, which may form a smaller union
	if n := len(variants(x)); n > 0 && !byTag {
		left = make([]*Record, 0, n)
	}
	tu := t.u() // the strings T takes through a reference count too
	for _, a := range as {
		if m.SurelyFitsFact(a, t) {
			continue
		}
		if a.rec != nil {
			left = append(left, a.rec)
			continue
		}
		if a.str == strLits && tu.str == strLits {
			var left []string
			gone := 0 // the text of the strings dropped
			for _, l := range a.lits {
				m.Tick()
				if !contains(tu.lits, l) {
					left = append(left, l)
				} else {
					gone += StrSize(l)
				}
			}
			if len(left) == 0 {
				continue
			}
			var litx int32
			if tx := litText(m, x); tx <= MaxSize {
				litx = int32(tx-gone) + 1
			}
			a = &Type{str: strLits, lits: left, litx: litx}
		}
		out = m.Join(out, a)
	}
	if byTag {
		keep := make([]int, 0, len(x.uni.Variants)-len(drop))
		for i, j := 0, 0; i < len(x.uni.Variants); i++ {
			if j < len(drop) && drop[j] == i {
				j++
				continue
			}
			keep = append(keep, i)
		}
		if len(keep) > 0 {
			var mv *Type
			if Guard(func() { mv = m.pick(x, keep) }) {
				mv = x // as below
			}
			out = WithMap(out, mv)
		}
	} else if len(left) > 0 {
		var mv *Type
		if Guard(func() { mv = m.MapOfVariants(left) }) {
			// The flat of the variants left passes the bound: no variant
			// is dropped, which narrows less (12.5 item 10).
			mv = x
		}
		out = WithMap(out, mv)
	}
	return withRefs(out, kept)
}

// tagLits gives the strings of key tag that a record of t can have, when
// t is not any, has no reference at the top, and each record of its map
// alternative requires tag with a literal set: the strings of those sets,
// sorted, or none when t has no map alternative. Otherwise false.
func tagLits(t *Type, tag string) ([]string, bool) {
	if t.any || len(t.refs) > 0 {
		return nil, false
	}
	if t.rec == nil {
		return nil, true
	}
	if t.uni != nil && t.uni.Tag == tag {
		return t.uni.tagType.lits, true
	}
	var ls []string
	for _, r := range ownVariants(t) {
		f, ok := r.field(tag)
		if !ok || f.Optional || !litOnly(f.Type) {
			return nil, false
		}
		ls = append(ls, f.Type.lits...)
	}
	if len(ownVariants(t)) > 1 {
		ls = Lit(ls...).lits
	}
	return ls, true
}

// variantsOf gives the indices, increasing, of the variants of the
// ordered union u whose tag sets hold a string of the sorted ls.
func variantsOf(m *Meter, u *Union, ls []string) []int {
	var out []int
	if len(ls) <= len(u.Variants) {
		for _, s := range ls {
			m.Tick()
			if i := findVariant(u, s); i >= 0 && (len(out) == 0 || out[len(out)-1] != i) {
				out = append(out, i)
			}
		}
		return out
	}
	for i, v := range u.Variants {
		for _, s := range tagSet(v, u.Tag) {
			m.Tick()
			if contains(ls, s) {
				out = append(out, i)
				break
			}
		}
	}
	return out
}

func hasString(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Disjoint reports whether no value conforms to both a and b, as far as
// the rule of F4 6.2 can show. It is sound and not complete. With
// references it is one computation of F17 12.5: a pair met again while in
// progress is not shown disjoint, and a pair shown disjoint is disjoint at
// once when met again.
func Disjoint(a, b *Type) bool { return (*Meter)(nil).Disjoint(a, b) }

// Disjoint is Disjoint, metered.
func (m *Meter) Disjoint(a, b *Type) bool {
	c := newRctx(m)
	r := c.disjoint(a, b)
	c.done()
	return r
}

func (c *rctx) disjoint(a, b *Type) bool {
	c.m.Tick()
	if a.IsNever() || b.IsNever() {
		return true
	}
	if len(a.refs) == 0 && len(b.refs) == 0 {
		if !memoOK(a, b) {
			return c.disjointPlain(a, b)
		}
		if c.memoFirst() {
			return c.disjointPlain(a, b)
		}
		k := boolKey{pairT{a, b}, true}
		if r, ok := c.boolMemo[k]; ok {
			return r
		}
		r := c.disjointPlain(a, b)
		if c.boolMemo == nil {
			c.boolMemo = map[boolKey]bool{}
		}
		c.boolMemo[k] = r
		return r
	}
	// F17 12.5 item 5: the same reference on both sides, or two types
	// identical as written, are equal at once, so not disjoint, and no
	// pair is entered.
	if a == b || identical(a, b) {
		return false
	}
	if c.find(c.disjt, a, b) {
		return false
	}
	// F17 12.5 item 5: for disjoint, a pair has failed when it is shown
	// disjoint, the outcome opposite to that of a pair in progress.
	if c.find(c.disjFail, a, b) {
		return true
	}
	c.enter()
	c.disjt = append(c.disjt, pairT{a, b})
	ok := c.disjointPlain(a.u(), b.u())
	c.disjt = c.disjt[:len(c.disjt)-1]
	if ok {
		c.disjFail = append(c.disjFail, pairT{a, b})
	}
	return ok
}

// disjointPlain is the rule of F4 6.2 on two types with no reference at the
// top. It takes the alternatives in the order of printing (F17 12.5 item
// 6): bool, number, string, list, map, the opaque names, null. Only the map
// enters pairs, so a kind shared before it ends the test before any pair
// is entered, and one shared after it only once the map is done.
func (c *rctx) disjointPlain(a, b *Type) bool {
	if a.IsNever() || b.IsNever() {
		return true
	}
	if a.any || b.any {
		return false
	}
	if (a.boolean && b.boolean) || (a.num != numNone && b.num != numNone) {
		return false
	}
	if a.str != strNone && b.str != strNone {
		if a.str == strAll || b.str == strAll {
			return false
		}
		for _, l := range a.lits {
			c.m.Tick()
			if contains(b.lits, l) {
				return false
			}
		}
	}
	if a.list != nil && b.list != nil {
		return false
	}
	if a.rec != nil && b.rec != nil {
		// F5 4.5: unless every variant of a is disjoint from every one of b.
		for _, va := range variants(a) {
			for _, vb := range variants(b) {
				c.m.Tick()
				if !c.disjointRec(va, vb) {
					return false
				}
			}
		}
	}
	for _, o := range a.opaque {
		c.m.Tick()
		if contains(b.opaque, o) {
			return false
		}
	}
	return !(a.null && b.null)
}

// disjointRec: two records share a value unless some key required in
// either has disjoint types in the two. The keys of both records are taken
// once each, in code point order (F17 12.5 item 6), and the test stops at
// the first key whose types are disjoint.
func (c *rctx) disjointRec(a, b *Record) bool {
	typeOf := func(r *Record, k string) (*Type, bool) {
		if f, ok := r.field(k); ok {
			return f.Type, !f.Optional
		}
		return r.Rest, false
	}
	i, j := 0, 0
	for i < len(a.Fields) || j < len(b.Fields) {
		c.m.Tick()
		var k string
		switch {
		case j >= len(b.Fields) || (i < len(a.Fields) && a.Fields[i].Key < b.Fields[j].Key):
			k = a.Fields[i].Key
			i++
		case i >= len(a.Fields) || b.Fields[j].Key < a.Fields[i].Key:
			k = b.Fields[j].Key
			j++
		default:
			k = a.Fields[i].Key
			i++
			j++
		}
		ta, ra := typeOf(a, k)
		tb, rb := typeOf(b, k)
		if (ra || rb) && c.disjoint(ta, tb) {
			return true
		}
	}
	return false
}
