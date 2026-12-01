package check

import (
	"encoding/binary"
	"hash/maphash"
	"math/bits"

	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
)

// facts are the facts in force (10.4), in the order of their tests: a list,
// newest first, that shares its older part with the facts it was made from,
// so adding facts copies none. Its head holds an index of the facts by
// path, which shares its parts the same way, so the rules that ask about
// one path (covers, apply, isNull and the ∩ of 10.5) look at the facts about
// that path only. nil is no facts.
type facts = *factList

type factList struct {
	f    fact
	prev *factList
	n    int    // the facts in the list
	idx  *hnode // the index of the list; set on a list given out, its head
	// nulls counts the paths with a null fact (F14 4.1), on the head too.
	nulls int
}

// pathFacts are the facts about one path, as the index holds them. A value
// is never changed: the index puts a new one in its place.
type pathFacts struct {
	nonnull bool // a not-null fact about the path
	under   bool // a not-null fact about the path or a path that starts with it
	null    bool // a null fact about the path (F14 4.1)
	// conforms counts the conforms facts about the path; lastConforms is
	// the last of them.
	conforms     int
	lastConforms *appFact
	// applied are the conforms and does-not-conform facts about the path,
	// newest first: the facts that apply narrows by.
	applied *appFact
}

// appFact is one fact that apply narrows by, in a list of the facts about
// one path, newest first, shared by every list of facts that holds it.
// memo keeps what apply gave: the type after the facts from the oldest to
// this one, by the type before them and whether not-null was applied first.
// A path read again under facts that add one test takes one step, not one
// for each fact.
type appFact struct {
	f    fact
	prev *appFact
	memo map[applyKey]*types.Type
}

type applyKey struct {
	t  *types.Type
	nn bool
}

// mkFacts is a list of the given facts, in order.
func mkFacts(fs ...fact) facts { return push(nil, fs) }

// len is the number of facts.
func (f facts) len() int {
	if f == nil {
		return 0
	}
	return f.n
}

// slice gives the facts, oldest first.
func (f facts) slice() []fact {
	out := make([]fact, f.len())
	for x, i := f, f.len()-1; x != nil; x, i = x.prev, i-1 {
		out[i] = x.f
	}
	return out
}

// with is f followed by more.
func (f facts) with(more facts) facts {
	if more == nil {
		return f
	}
	if f == nil {
		return more
	}
	return push(f, more.slice())
}

// push adds facts after f, in order, and indexes them.
func push(f facts, fs []fact) facts {
	if len(fs) == 0 {
		return f
	}
	var idx *hnode
	n, nulls := 0, 0
	if f != nil {
		idx, n, nulls = f.idx, f.n, f.nulls
	}
	cur := f
	for _, x := range fs {
		n++
		cur = &factList{f: x, prev: cur, n: n}
		var isNew bool
		idx, isNew = indexFact(idx, x)
		if isNew && x.kind == factNull {
			nulls++
		}
	}
	cur.idx, cur.nulls = idx, nulls
	return cur
}

// nullCount is the number of paths with a null fact.
func (f facts) nullCount() int {
	if f == nil {
		return 0
	}
	return f.nulls
}

// indexFact gives the index with one fact added, and whether the fact was
// new to the path's entry: for a null fact, the path's first.
func indexFact(idx *hnode, x fact) (*hnode, bool) {
	k := pathKey(x.p)
	var e pathFacts
	if old := idx.get(k); old != nil {
		e = *old
	}
	switch x.kind {
	case factNonnull:
		if e.nonnull && e.under {
			return idx, false
		}
		e.nonnull, e.under = true, true
		idx = idx.put(k, &e)
		// Each path the fact's path starts with is covered. A path covered
		// before has its own start covered already.
		for j := len(x.p.keys) - 1; j >= 0; j-- {
			pk := pathKey(path{root: x.p.root, keys: x.p.keys[:j]})
			var pe pathFacts
			if old := idx.get(pk); old != nil {
				if old.under {
					break
				}
				pe = *old
			}
			pe.under = true
			idx = idx.put(pk, &pe)
		}
		return idx, true
	case factNull:
		if e.null {
			return idx, false
		}
		e.null = true
	case factConforms:
		e.applied = &appFact{f: x, prev: e.applied}
		e.conforms++
		e.lastConforms = e.applied
	default: // factNotConforms
		e.applied = &appFact{f: x, prev: e.applied}
	}
	return idx.put(k, &e), true
}

func (f facts) entry(p path) *pathFacts {
	if f == nil {
		return nil
	}
	return f.idx.get(pathKey(p))
}

// covers reports whether some fact's path starts with p: then p is not
// null, and every field on the way to it is present.
func (f facts) covers(p path) bool {
	e := f.entry(p)
	return e != nil && e.under
}

// isNull reports whether null(p) is in force.
func (f facts) isNull(p path) bool {
	e := f.entry(p)
	return e != nil && e.null
}

// apply gives the type of an expression that is the path p, under the
// facts of F4 6.4, in the order of their tests: t, made not null first when
// nn is set. A test that passes the bound of pairs ends nothing (F17 12.5
// item 10): a type does not surely fit, and in without an alternative or a
// variant stays.
func (f facts) apply(t *types.Type, nn bool, p path) *types.Type {
	var last *appFact
	if e := f.entry(p); e != nil {
		last = e.applied
	}
	if last == nil {
		if nn {
			return types.Nonnull(t)
		}
		return t
	}
	key := applyKey{t, nn}
	// The facts back to the newest whose memo knows t, then forward.
	var todo []*appFact
	cur := t
	found := false
	for x := last; x != nil; x = x.prev {
		if r, ok := x.memo[key]; ok {
			cur, found = r, true
			break
		}
		todo = append(todo, x)
	}
	if !found && nn {
		cur = types.Nonnull(t)
	}
	for i := len(todo) - 1; i >= 0; i-- {
		x := todo[i]
		q := x.f
		if q.kind == factConforms {
			if qt := q.typ(); !types.SurelyFitsFact(cur, qt) {
				cur = qt
			}
		} else {
			cur = types.WithoutType(cur, q.typ())
		}
		if q.field {
			cur = types.MarkTested(cur)
		}
		if x.memo == nil {
			x.memo = map[applyKey]*types.Type{}
		}
		x.memo[key] = cur
	}
	return cur
}

// hasSame reports whether f has a fact that is one fact with p (same).
func (f facts) hasSame(p fact) bool {
	e := f.entry(p.p)
	if e == nil {
		return false
	}
	switch p.kind {
	case factNonnull:
		return e.nonnull
	case factNull:
		return e.null
	}
	for x := e.applied; x != nil; x = x.prev {
		if p.same(x.f) {
			return true
		}
	}
	return false
}

func union(a, b facts) facts { return a.with(b) }

func intersect(a, b facts) facts {
	if a == nil || b == nil {
		return nil
	}
	var out []fact
	for _, p := range a.slice() {
		if b.hasSame(p) {
			out = append(out, p)
		}
	}
	return push(nil, out)
}

// orFacts is T(d || e): the facts both sides have, and, for a path about
// which each side has exactly one conforms fact, one fact of their Unite,
// where the left one stood (F4 6.4 item 4, F5 5.4). A Unite that passes the
// bound of pairs gives no conforms fact about the path, and ends nothing
// (F17 12.5 item 10).
func orFacts(a, b facts) facts {
	one := func(fs facts, p path) (fact, bool) {
		e := fs.entry(p)
		if e == nil || e.conforms != 1 {
			return fact{}, false
		}
		return e.lastConforms.f, true
	}
	if a == nil {
		return nil
	}
	var out []fact
	for _, p := range a.slice() {
		if p.kind == factConforms {
			if _, ok := one(a, p.p); ok {
				if q, ok := one(b, p.p); ok {
					if p.plainType() && q.plainType() {
						out = append(out, fact{p: p.p, kind: factConforms, unite: &lazyUnite{a: p, b: q}, field: p.field || q.field})
						continue
					}
					var u *types.Type
					if !types.Guard(func() { u = types.Unite(p.typ(), q.typ()) }) {
						out = append(out, fact{p: p.p, kind: factConforms, t: u, field: p.field || q.field}) // F5 5.4
					}
					continue
				}
			}
		}
		if b.hasSame(p) {
			out = append(out, p)
		}
	}
	return push(nil, out)
}

// pathKey is the key of a path in the index: its root and its keys, each
// key with its length before it, so two paths have one key only when they
// are equal.
func pathKey(p path) string {
	b := make([]byte, 0, 8+8*len(p.keys))
	b = binary.AppendVarint(b, int64(p.root))
	for _, k := range p.keys {
		b = binary.AppendUvarint(b, uint64(len(k)))
		b = append(b, k...)
	}
	return string(b)
}

// The index is a hash trie that shares its parts: a put copies the nodes
// on the way to its key and no other, so each list of facts keeps its own
// index at a cost of a few nodes for each fact.

var hseed = maphash.MakeSeed()

const hbits = 4 // the bits of a hash each level takes

type hnode struct {
	bits uint16 // which of the 16 places hold a kid
	kids []hkid // the kids of the places in bits, in order
}

// hkid is a node below, or the leaves of one hash.
type hkid struct {
	n *hnode
	l *hleaf
}

type hleaf struct {
	hash uint64
	key  string
	val  *pathFacts
	next *hleaf // another key of the same hash
}

func (n *hnode) get(key string) *pathFacts {
	h := maphash.String(hseed, key)
	for shift := uint(0); n != nil; shift += hbits {
		bit := uint16(1) << ((h >> shift) & (1<<hbits - 1))
		if n.bits&bit == 0 {
			return nil
		}
		k := n.kids[bits.OnesCount16(n.bits&(bit-1))]
		if k.l != nil {
			for l := k.l; l != nil; l = l.next {
				if l.hash == h && l.key == key {
					return l.val
				}
			}
			return nil
		}
		n = k.n
	}
	return nil
}

// put gives the index with key's value set.
func (n *hnode) put(key string, val *pathFacts) *hnode {
	h := maphash.String(hseed, key)
	if n == nil {
		n = &hnode{}
	}
	return n.putAt(0, &hleaf{hash: h, key: key, val: val})
}

func (n *hnode) putAt(shift uint, l *hleaf) *hnode {
	bit := uint16(1) << ((l.hash >> shift) & (1<<hbits - 1))
	i := bits.OnesCount16(n.bits & (bit - 1))
	if n.bits&bit == 0 {
		kids := make([]hkid, len(n.kids)+1)
		copy(kids, n.kids[:i])
		kids[i] = hkid{l: l}
		copy(kids[i+1:], n.kids[i:])
		return &hnode{bits: n.bits | bit, kids: kids}
	}
	var nk hkid
	switch k := n.kids[i]; {
	case k.n != nil:
		nk = hkid{n: k.n.putAt(shift+hbits, l)}
	case k.l.hash == l.hash:
		// The same hash: the key's leaf is replaced, or added.
		var rest *hleaf
		for o := k.l; o != nil; o = o.next {
			if o.key != l.key {
				rest = &hleaf{hash: o.hash, key: o.key, val: o.val, next: rest}
			}
		}
		l.next = rest
		nk = hkid{l: l}
	default:
		// Two hashes: a node below parts them. They differ in some bit, so
		// some level below parts them.
		sub := (&hnode{}).putAt(shift+hbits, k.l)
		nk = hkid{n: sub.putAt(shift+hbits, l)}
	}
	kids := make([]hkid, len(n.kids))
	copy(kids, n.kids)
	kids[i] = nk
	return &hnode{bits: n.bits, kids: kids}
}
