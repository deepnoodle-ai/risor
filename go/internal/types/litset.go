package types

import (
	"sort"
	"sync/atomic"
)

// A literal set made by taking a few strings out of a large one keeps the
// large set and the strings taken out (litLess), so that a chain of k tests
// that each take a string out of a set of n strings holds n + k strings,
// not n × k (#767). The set is the same set of strings either way: what
// reads the strings reads them through litLen, hasLit and eachLit, or asks
// for them whole (lits), which makes them once.

// litLess is the set base without the strings of drop.
type litLess struct {
	base []string // sorted and unique, shared with the set it was taken from
	drop []string // sorted and unique, each in base, fewer than are left
	// whole caches base without drop, made when first asked for.
	whole atomic.Pointer[[]string]
}

// lessMin is the fewest strings a set must have for a set taken from it to
// keep it (litLess): a smaller one is copied, which costs as little.
const lessMin = 64

// lits are the strings of t's literal set, sorted and unique.
func (t *Type) lits() []string { return t.litsM(nil) }

// litsM is lits, metered: a set less a few strings is made whole once, a
// test of the meter in each 1,024 strings.
func (t *Type) litsM(m *Meter) []string {
	l := t.less
	if l == nil {
		return t.lit0
	}
	if p := l.whole.Load(); p != nil {
		return *p
	}
	out := make([]string, 0, len(l.base)-len(l.drop))
	j := 0
	for i, s := range l.base {
		if i&1023 == 0 {
			m.Tick()
		}
		if j < len(l.drop) && l.drop[j] == s {
			j++
			continue
		}
		out = append(out, s)
	}
	l.whole.CompareAndSwap(nil, &out)
	return *l.whole.Load()
}

// sameLits gives c the literal set of t, shared.
func (c *Type) sameLits(t *Type) {
	c.lit0, c.less = t.lit0, t.less
}

// setLits gives c the literal set l.
func (c *Type) setLits(l []string) {
	c.lit0, c.less = l, nil
}

// litLen is the number of strings of t's literal set.
func litLen(t *Type) int {
	if l := t.less; l != nil {
		return len(l.base) - len(l.drop)
	}
	return len(t.lit0)
}

// hasLit reports whether s is a string of t's literal set.
func hasLit(t *Type, s string) bool {
	if l := t.less; l != nil {
		return contains(l.base, s) && !contains(l.drop, s)
	}
	return contains(t.lit0, s)
}

// firstLit is the least string of t's literal set, which has one. In a set
// less a few, the strings taken out that come first are the first of base,
// one for one, up to the first string left: a search, not a walk.
func firstLit(t *Type) string {
	if l := t.less; l != nil {
		i := sort.Search(len(l.drop), func(i int) bool { return l.drop[i] != l.base[i] })
		return l.base[i] // drop has fewer strings than base
	}
	return t.lit0[0]
}

// eachLit calls f with each string of t's literal set, in order, until f
// returns false, and reports whether it went through them all. The caller
// tests the meter for each call; a string skipped in a set less a few is
// one of fewer than those given.
func eachLit(t *Type, f func(string) bool) bool {
	l := t.less
	if l == nil {
		for _, s := range t.lit0 {
			if !f(s) {
				return false
			}
		}
		return true
	}
	if p := l.whole.Load(); p != nil {
		for _, s := range *p {
			if !f(s) {
				return false
			}
		}
		return true
	}
	j := 0
	for _, s := range l.base {
		if j < len(l.drop) && l.drop[j] == s {
			j++
			continue
		}
		if !f(s) {
			return false
		}
	}
	return true
}

// eqLits reports whether two literal sets are the same set.
func eqLits(m *Meter, a, b *Type) bool {
	if a.less == nil && b.less == nil {
		return eqStrings(m, a.lit0, b.lit0)
	}
	if litLen(a) != litLen(b) {
		return false
	}
	if a.less != nil && b.less != nil && len(a.less.base) == len(b.less.base) &&
		len(a.less.base) > 0 && &a.less.base[0] == &b.less.base[0] {
		return eqStrings(m, a.less.drop, b.less.drop) // one base, shared
	}
	return eachLit(a, func(s string) bool { m.Tick(); return hasLit(b, s) })
}

// withoutLits is the literal set a without the strings of drop, both
// sorted: a itself when it has none of them, nil when it has only them. A
// set of at least lessMin strings is kept, with the strings taken out,
// while fewer are taken out than are left; otherwise the strings left are
// copied, in pieces of 1,024, each after a test of the meter. The text the
// strings add to the size is a's less that of the strings taken out, unless
// a's is past the limit (20.7).
func withoutLits(m *Meter, a *Type, drop []string) *Type {
	var gone []string // the strings of drop in a, rising
	for i, l := range drop {
		if i&1023 == 0 {
			m.Tick()
		}
		if hasLit(a, l) {
			gone = append(gone, l)
		}
	}
	if len(gone) == 0 {
		return a
	}
	n := litLen(a)
	if len(gone) == n {
		return nil
	}
	base, taken := a.lit0, gone
	if l := a.less; l != nil {
		base = l.base
		taken = mergeDisjoint(m, l.drop, gone)
	}
	var r *Type
	if len(base) >= lessMin && 2*len(taken) < len(base) {
		r = &Type{str: strLits, less: &litLess{base: base, drop: taken}}
	} else {
		left := make([]string, 0, n-len(gone))
		k := 0
		piece := 0
		eachLit(a, func(s string) bool {
			if piece++; piece&1023 == 0 {
				m.Tick()
			}
			if k < len(gone) && gone[k] == s {
				k++
				return true
			}
			left = append(left, s)
			return true
		})
		r = &Type{str: strLits, lit0: left}
	}
	if kept := litText(m, a); kept <= MaxSize {
		for _, s := range gone {
			kept -= StrSize(s)
		}
		r.litx = int32(kept) + 1
	}
	return r
}

// mergeDisjoint merges two sorted sets with no string in common.
func mergeDisjoint(m *Meter, a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if (i+j)&1023 == 0 {
			m.Tick()
		}
		if a[i] < b[j] {
			out = append(out, a[i])
			i++
		} else {
			out = append(out, b[j])
			j++
		}
	}
	return append(append(out, a[i:]...), b[j:]...)
}
