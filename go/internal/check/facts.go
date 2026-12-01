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
// that path only. The index is a tree of paths, one key at each level, so a
// chain of reads walks down it one key at a time (a cursor), and a path that
// no fact's path starts with ends the walk. nil is no facts.
type facts = *factList

// factList is the head of a list of facts. Only the head holds the index:
// the nodes of the list hold none, so a list made one fact at a time, as
// the facts of a long chain of && are, does not keep the index of each
// list on the way once nothing else holds that list.
type factList struct {
	last *factNode // the newest fact
	n    int       // the facts in the list
	idx  *hnode    // the index of the list, by root
	// nulls counts the paths with a null fact (F14 4.1).
	nulls int
}

// factNode is one fact of a list, and the older ones.
type factNode struct {
	f    fact
	prev *factNode
}

// pnode is the node of a path in the index: the facts about the path, and
// the nodes of the paths one key longer, by key. A node is never changed:
// the index puts a new one in its place.
type pnode struct {
	pf   pathFacts
	kids *hnode
}

// pathFacts are the facts about one path, as the index holds them.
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
	f     fact
	prev  *appFact
	depth int // the facts in the list from this one back, this one included
	memo  map[applyKey]*types.Type
	// next are the facts added after this one so far, the first maxNext
	// of them, so that one fact added again after it is the same appFact,
	// and its memos serve both: the reads of two lists of facts that are
	// one list (two arms that test the same after the same tests) share
	// what apply gives, as they share the types it gives.
	next []*appFact
}

// maxNext is the most facts an appFact keeps as next.
const maxNext = 4

// PlainApplied turns the reuse of pushApplied off, for the test that
// compares it with the plain rule: a new appFact for each fact added.
var PlainApplied bool

// pushApplied adds fact x to the list of facts that apply narrows by. A
// fact already added after l is the same fact when it is one by each part,
// its type the same type: then apply gives the same for both.
func pushApplied(l *appFact, x fact) *appFact {
	d := 1
	if l != nil {
		d = l.depth + 1
		if !PlainApplied && x.unite == nil {
			for _, n := range l.next {
				if n.f.kind == x.kind && n.f.t == x.t && n.f.field == x.field && n.f.unite == nil && n.f.p.equal(x.p) {
					return n
				}
			}
		}
	}
	a := &appFact{f: x, prev: l, depth: d}
	if l != nil && len(l.next) < maxNext && x.unite == nil && !PlainApplied {
		l.next = append(l.next, a)
	}
	return a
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
	if f == nil {
		return out
	}
	for x, i := f.last, f.n-1; x != nil; x, i = x.prev, i-1 {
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
	var cur *factNode
	n, nulls := 0, 0
	if f != nil {
		cur, idx, n, nulls = f.last, f.idx, f.n, f.nulls
	}
	for _, x := range fs {
		n++
		cur = &factNode{f: x, prev: cur}
		var isNew bool
		idx, isNew = indexFact(idx, x)
		if isNew && x.kind == factNull {
			nulls++
		}
	}
	return &factList{last: cur, n: n, idx: idx, nulls: nulls}
}

// nullCount is the number of paths with a null fact.
func (f facts) nullCount() int {
	if f == nil {
		return 0
	}
	return f.nulls
}

// indexFact gives the index with one fact added, and whether the fact was
// new to the path's entry: for a null fact, the path's first. The nodes on
// the way to the fact's path are copied, from the leaf up; a not-null fact
// marks each of them under.
func indexFact(idx *hnode, x fact) (*hnode, bool) {
	rk := rootKey(x.p.root)
	// The nodes on the way, nil past the paths indexed.
	way := make([]*pnode, len(x.p.keys)+1)
	way[0] = idx.get(rk)
	for i, k := range x.p.keys {
		if way[i] == nil {
			break
		}
		way[i+1] = way[i].kids.get(k)
	}
	var leaf pnode
	if old := way[len(x.p.keys)]; old != nil {
		leaf = *old
	}
	e := &leaf.pf
	switch x.kind {
	case factNonnull:
		if e.nonnull && e.under {
			return idx, false
		}
		e.nonnull, e.under = true, true
	case factNull:
		if e.null {
			return idx, false
		}
		e.null = true
	case factConforms:
		e.applied = pushApplied(e.applied, x)
		e.conforms++
		e.lastConforms = e.applied
	default: // factNotConforms
		e.applied = pushApplied(e.applied, x)
	}
	n := &leaf
	for i := len(x.p.keys) - 1; i >= 0; i-- {
		var up pnode
		if old := way[i]; old != nil {
			up = *old
		}
		if x.kind == factNonnull {
			// Each path the fact's path starts with is covered.
			up.pf.under = true
		}
		up.kids = up.kids.put(x.p.keys[i], n)
		n = &up
	}
	return idx.put(rk, n), true
}

// rootKey is the key of a path's root in the index.
func rootKey(root int) string {
	return string(binary.AppendVarint(nil, int64(root)))
}

// cursor is the place of a path in the index, found by walking down from
// its root; nil when no fact's path starts with the path, and then none
// starts with a longer one.
type cursor struct{ n *pnode }

// at is the cursor of the path p.
func (f facts) at(p path) cursor {
	if f == nil {
		return cursor{}
	}
	n := f.idx.get(rootKey(p.root))
	for _, k := range p.keys {
		if n == nil {
			break
		}
		n = n.kids.get(k)
	}
	return cursor{n}
}

// step is the cursor of the path one key longer.
func (c cursor) step(k string) cursor {
	if c.n == nil {
		return c
	}
	return cursor{c.n.kids.get(k)}
}

// covers reports whether some fact's path starts with the cursor's path.
func (c cursor) covers() bool { return c.n != nil && c.n.pf.under }

func (f facts) entry(p path) *pathFacts {
	if c := f.at(p); c.n != nil {
		return &c.n.pf
	}
	return nil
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
func (f facts) apply(m *types.Meter, r *memoRing, t *types.Type, nn bool, p path) *types.Type {
	return f.at(p).apply(m, r, t, nn)
}

// memoCap is the most memos of apply a check keeps in each of its two
// queues. Each memo holds a type, and the types of a chain of tests that
// each leave one variant fewer of a union are each as large as the union:
// a check that keeps them all holds them all at once. A memo is only a
// store of what apply gives, so the result of apply does not depend on
// which are kept.
//
// The memos kept are of three sorts, so that one replay of a long list of
// facts does not drop what a read of another path needs (two paths read in
// turn, each under facts of its own, would each replay every fact):
//
//   - the result of each apply, the newest memoCap of them, which a read
//     of the same path again, or under one more test, takes in one step;
//   - the memos on the way, the newest memoCap of them;
//   - the memo at each memoEvery-th fact of a list, up to memoPins of them,
//     never dropped, so that a read whose result was dropped replays fewer
//     than memoEvery facts, not the whole list.
const (
	memoCap   = 256
	memoEvery = 64
	memoPins  = 4096
)

// memoRing holds the memos of apply a check keeps. Each memo held is in one
// queue once, as apply puts a memo only where there is none.
type memoRing struct {
	reads, steps memoQueue
	pins         int
}

// memoQueue holds memos oldest first from next; one put past memoCap drops
// the oldest.
type memoQueue struct {
	at   []memoAt
	next int
}

type memoAt struct {
	x   *appFact
	key applyKey
}

// put adds the memo of x for key: read reports that it is the result of an
// apply.
func (r *memoRing) put(x *appFact, key applyKey, t *types.Type, read bool) {
	if x.memo == nil {
		x.memo = map[applyKey]*types.Type{}
	}
	x.memo[key] = t
	if x.depth%memoEvery == 0 && r.pins < memoPins {
		r.pins++
		return
	}
	q := &r.steps
	if read {
		q = &r.reads
	}
	if len(q.at) < memoCap {
		q.at = append(q.at, memoAt{x, key})
		return
	}
	old := q.at[q.next]
	delete(old.x.memo, old.key)
	q.at[q.next] = memoAt{x, key}
	q.next = (q.next + 1) % memoCap
}

// apply is facts.apply for the cursor's path.
func (c cursor) apply(m *types.Meter, r *memoRing, t *types.Type, nn bool) *types.Type {
	var last *appFact
	if c.n != nil {
		last = c.n.pf.applied
	}
	if last == nil {
		if nn {
			return m.Nonnull(t)
		}
		return t
	}
	key := applyKey{t, nn}
	// The facts back to the newest whose memo knows t, then forward.
	var todo []*appFact
	cur := t
	found := false
	for x := last; x != nil; x = x.prev {
		m.Tick()
		if r, ok := x.memo[key]; ok {
			cur, found = r, true
			break
		}
		todo = append(todo, x)
	}
	if !found && nn {
		cur = m.Nonnull(t)
	}
	for i := len(todo) - 1; i >= 0; i-- {
		m.Tick()
		x := todo[i]
		q := x.f
		if q.kind == factConforms {
			if qt := q.typ(); !m.SurelyFitsFact(cur, qt) {
				cur = qt
			}
		} else {
			cur = m.WithoutType(cur, q.typ())
		}
		if q.field {
			cur = types.MarkTested(cur)
		}
		r.put(x, key, cur, i == 0)
	}
	return cur
}

// hasSame reports whether f has a fact that is one fact with p (same).
func (f facts) hasSame(m *types.Meter, p fact) bool {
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
		m.Tick()
		if p.same(m, x.f) {
			return true
		}
	}
	return false
}

func union(a, b facts) facts { return a.with(b) }

func intersect(m *types.Meter, a, b facts) facts {
	if a == nil || b == nil {
		return nil
	}
	var out []fact
	for _, p := range a.slice() {
		m.Tick()
		if b.hasSame(m, p) {
			out = append(out, p)
		}
	}
	return push(nil, out)
}

// orFacts is T(d || e): the facts both sides have, and, for a path about
// which each side has exactly one conforms fact, one fact of their Unite,
// where the left one stood (F4 6.4 item 4, F5 5.4). A Unite that passes the
// bound of pairs gives no conforms fact about the path, and ends nothing
// (F17 12.5 item 10); so does one whose union would have more than
// variants, the environment's limit (F5 2.6 item 5, 5.4 item 4). The Unite
// of two plain types is made when first read, unless the variants of the
// two sides could pass the limit: then it is made now, to know whether
// there is a fact.
func orFacts(m *types.Meter, a, b facts, variants int) facts {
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
		m.Tick()
		if p.kind == factConforms {
			if _, ok := one(a, p.p); ok {
				if q, ok := one(b, p.p); ok {
					if p.field != q.field {
						// F4 6.4 item 4, F5 5.4 item 1 (R435): when one came
						// from a field test and the other did not, there is no
						// conforms fact about p.
						continue
					}
					if p.plainType() && q.plainType() {
						if n := p.bound() + q.bound(); n <= variants {
							out = append(out, fact{p: p.p, kind: factConforms, unite: &lazyUnite{a: p, b: q, m: m, bound: n}, field: p.field})
							continue
						}
					}
					var u *types.Type
					if !types.Guard(func() { u = m.Unite(p.typ(), q.typ()) }) && !types.UnionOverLimit(u, variants) {
						out = append(out, fact{p: p.p, kind: factConforms, t: u, field: p.field}) // F5 5.4
					}
					continue
				}
			}
		}
		if b.hasSame(m, p) {
			out = append(out, p)
		}
	}
	return push(nil, out)
}

// The keys of one level of the index are in a hash trie that shares its
// parts: a put copies the nodes on the way to its key and no other, so each
// list of facts keeps its own index at a cost of a few nodes for each key of
// a fact's path.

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
	val  *pnode
	next *hleaf // another key of the same hash
}

func (n *hnode) get(key string) *pnode {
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
func (n *hnode) put(key string, val *pnode) *hnode {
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
