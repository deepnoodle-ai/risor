package check

import (
	"sort"

	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
)

// This file is the table "A map literal against a record" of 05-types.md
// 15.1, and the row of package F5 6 that uses it.

// giver is one entry of a map literal, by what it gives (15.1).
type giver struct {
	en     *syntax.Entry // a written entry, or nil
	spread *syntax.Spread
	// m is the operand's type with null removed: a record, any, or nil
	// for a spread that gives nothing (never, or reported as kind).
	m *types.Type
}

func (c *checker) givers(e *syntax.Map) []giver {
	gs := make([]giver, len(e.Entries))
	for i, en := range e.Entries {
		switch en := en.(type) {
		case *syntax.Entry:
			gs[i].en = en
		case *syntax.Spread:
			gs[i].spread = en
			m := c.mt.Nonnull(c.tyOf(en))
			if m.IsAny() || (!m.IsNever() && m.Kinds() == 1 && m.Record() != nil) {
				gs[i].m = m
			}
		}
	}
	return gs
}

func (c *checker) tyOf(n syntax.Node) *types.Type {
	if t, ok := c.ty[n]; ok {
		return t
	}
	return types.Never
}

// gives is what an entry gives for key k; other asks for the other key.
func (g *giver) gives(c *checker, k string, other bool) (surely, may bool, t *types.Type) {
	if g.en != nil {
		if !other && g.en.Key == k {
			return true, true, c.tyOf(g.en.Value)
		}
		return false, false, nil
	}
	switch {
	case g.m == nil:
		return false, false, nil
	case g.m.IsAny():
		return false, true, types.Any
	}
	r := g.m.Record()
	if !other {
		if f, ok := r.Field(k); ok {
			return !f.Optional, true, f.Type
		}
	}
	if !r.Rest.IsNever() {
		return false, true, r.Rest
	}
	return false, false, nil
}

// contributors are the entries that contribute key k (15.1).
func (c *checker) contributors(gs []giver, k string, other bool) []int {
	last := -1
	for i := range gs {
		c.mt.Tick()
		if s, _, _ := gs[i].gives(c, k, other); s {
			last = i
		}
	}
	var out []int
	for i := range gs {
		c.mt.Tick()
		if i < last {
			continue
		}
		if _, m, _ := gs[i].gives(c, k, other); m {
			out = append(out, i)
		}
	}
	return out
}

// PlainFit turns the index of fitMapRecord off, for the test that compares
// it with the plain rule: a scan of every entry for each key.
var PlainFit bool

// giverIndex finds the contributors of each key of a map literal (15.1)
// without a scan of every entry for each key. A written entry gives its
// key alone, and a spread of a record gives its fields: those are listed
// by key, each once. A spread of a record with a rest, or of any, may give
// every key; those are listed apart. Built once for a fit.
type giverIndex struct {
	keyed map[string][]keyGiver // in the order of the entries
	open  []int                 // spreads of a record with a rest, in order
	anys  []int                 // spreads of any, in order
	// anyAt is the place in anys of each spread of any. live holds the
	// spreads of any not yet done, by place in anys, as the next place
	// still live from each place (nextIn), so a scan skips the done ones.
	anyAt map[int]int
	live  []int
}

type keyGiver struct {
	i      int
	surely bool
}

func (c *checker) indexGivers(gs []giver) *giverIndex {
	ix := &giverIndex{keyed: map[string][]keyGiver{}, anyAt: map[int]int{}}
	for i := range gs {
		c.mt.Tick()
		g := &gs[i]
		switch {
		case g.en != nil:
			ix.keyed[g.en.Key] = append(ix.keyed[g.en.Key], keyGiver{i, true})
		case g.m == nil:
		case g.m.IsAny():
			ix.anyAt[i] = len(ix.anys)
			ix.anys = append(ix.anys, i)
		default:
			r := g.m.Record()
			for _, f := range r.Fields {
				c.mt.Tick()
				ix.keyed[f.Key] = append(ix.keyed[f.Key], keyGiver{i, !f.Optional})
			}
			if !r.Rest.IsNever() {
				ix.open = append(ix.open, i)
			}
		}
	}
	ix.live = make([]int, len(ix.anys)+1)
	for p := range ix.live {
		ix.live[p] = p
	}
	return ix
}

// nextIn is the first place from p still in the set next, n if none, with
// the path halved on the way.
func nextIn(next []int, p int) int {
	for next[p] != p {
		next[p] = next[next[p]]
		p = next[p]
	}
	return p
}

// surely reports whether an entry surely gives key k.
func (ix *giverIndex) surely(k string) bool {
	for _, g := range ix.keyed[k] {
		if g.surely {
			return true
		}
	}
	return false
}

// indexed is contributors(gs, k, other) in order, less the spreads of any
// whose visit changes nothing. A visit of a spread of any fails when any
// does not fit the type T the key expects, or fits it only through any for
// a strict kind, and the spread is then done; otherwise it changes nothing
// that is read (a spread of any found dynamic is reported where the
// literal is checked, not by the fit). So with anys unset, no spread of any
// is listed, and with it set, those not done. A spread of a record with a
// rest and the key as a field is listed once, by the field.
func (c *checker) indexed(ix *giverIndex, gs []giver, k string, other, anys bool) []int {
	var kg []keyGiver
	if !other {
		kg = ix.keyed[k]
	}
	last := -1
	for _, g := range kg {
		c.mt.Tick()
		if g.surely {
			last = g.i
		}
	}
	var keyed, open, wild []int
	for _, g := range kg {
		if g.i >= last {
			keyed = append(keyed, g.i)
		}
	}
	for _, i := range ix.open {
		c.mt.Tick()
		if i < last {
			continue
		}
		if !other {
			if _, ok := gs[i].m.Record().Field(k); ok {
				continue // listed by the field
			}
		}
		open = append(open, i)
	}
	if anys {
		p := sort.SearchInts(ix.anys, last)
		for p = nextIn(ix.live, p); p < len(ix.anys); p = nextIn(ix.live, p+1) {
			c.mt.Tick()
			wild = append(wild, ix.anys[p])
		}
	}
	// The three lists in the order of the entries.
	out := make([]int, 0, len(keyed)+len(open)+len(wild))
	for len(keyed)+len(open)+len(wild) > 0 {
		c.mt.Tick()
		best, from := -1, 0
		for j, l := range [][]int{keyed, open, wild} {
			if len(l) > 0 && (best < 0 || l[0] < best) {
				best, from = l[0], j
			}
		}
		out = append(out, best)
		switch from {
		case 0:
			keyed = keyed[1:]
		case 1:
			open = open[1:]
		default:
			wild = wild[1:]
		}
	}
	return out
}

// done records that a spread is done: a spread of any is no longer live.
func (ix *giverIndex) done(i int) {
	if p, ok := ix.anyAt[i]; ok {
		ix.live[p] = p + 1
	}
}

func noComputed(m *syntax.Map) bool {
	for _, en := range m.Entries {
		if e, ok := en.(*syntax.Entry); ok && e.KeyForm == syntax.KeyComputed {
			return false
		}
	}
	return true
}

// failer reports a failure at sp: the type at does not fit w; with at nil,
// required field key has no entry; with key set and at not nil, the record
// expected does not allow key.
type failer func(sp syntax.Span, at, w, expected *types.Type, key string)

// fitMapRecord fits a map literal with no computed key to a record by the
// table of 15.1.
func (c *checker) fitMapRecord(e *syntax.Map, gs []giver, r *types.Record, want *types.Type, k formKind, fail failer) {
	keys := map[string]bool{}
	for _, f := range r.Fields {
		c.mt.Tick()
		keys[f.Key] = true
	}
	for _, g := range gs {
		switch {
		case g.en != nil:
			keys[g.en.Key] = true
		case g.m != nil && !g.m.IsAny():
			for _, f := range g.m.Record().Fields {
				c.mt.Tick()
				keys[f.Key] = true
			}
		}
	}
	order := make([]string, 0, len(keys))
	for key := range keys {
		order = append(order, key)
	}
	c.mt.SortStrings(order)
	spreadDone := make([]bool, len(gs))
	spreadDyn := make([]bool, len(gs))
	var ix *giverIndex
	if !PlainFit {
		ix = c.indexGivers(gs)
	}
	check := func(key string, other bool) {
		rt, listed := r.Rest, false
		if !other {
			if f, ok := r.Field(key); ok {
				rt, listed = f.Type, true
			}
		}
		var cs []int
		if ix == nil {
			cs = c.contributors(gs, key, other)
		} else {
			anys := false
			if len(ix.anys) > 0 {
				ok, used := c.mt.Fits(types.Any, rt)
				anys = !ok || (used && k.strict())
			}
			cs = c.indexed(ix, gs, key, other, anys)
		}
		for _, i := range cs {
			c.mt.Tick()
			g := &gs[i]
			if g.en != nil {
				if !listed && r.Rest.IsNever() {
					fail(g.en.KeySpan, c.tyOf(g.en.Value), types.Never, want, key)
				} else {
					c.fitForm(g.en.Value, c.tyOf(g.en.Value), rt, k)
				}
				continue
			}
			if spreadDone[i] {
				continue
			}
			_, _, gt := g.gives(c, key, other)
			ok, used := c.mt.Fits(gt, rt)
			sp := g.spread.Value.Span()
			switch {
			case !ok || (used && k.strict()):
				spreadDone[i] = true
				if !listed && r.Rest.IsNever() && !other {
					fail(sp, gt, types.Never, want, key)
				} else {
					fail(sp, gt, rt, nil, "")
				}
			case used && !spreadDyn[i]:
				spreadDyn[i] = true
			}
			if ix != nil && spreadDone[i] {
				ix.done(i)
			}
		}
	}
	for _, key := range order {
		check(key, false)
	}
	check("", true)
	for i, dyn := range spreadDyn {
		if dyn && !spreadDone[i] && gs[i].m != nil && !gs[i].m.IsAny() {
			c.dyn(gs[i].spread.Value.Span())
		}
	}
	for _, f := range r.Fields {
		c.mt.Tick() // before the filter: a record of optional fields skips each
		if f.Optional {
			continue
		}
		surely := false
		if ix != nil {
			surely = ix.surely(f.Key)
		}
		for i := 0; ix == nil && i < len(gs); i++ {
			c.mt.Tick()
			if s, _, _ := gs[i].gives(c, f.Key, false); s {
				surely = true
				break
			}
		}
		if !surely {
			fail(e.Span(), nil, want, nil, f.Key)
			return
		}
	}
}

// fitMapUnion is the row of package F5 6: the contributors of the tag
// choose the variant, and the map is fitted to it.
func (c *checker) fitMapUnion(e *syntax.Map, gs []giver, u *types.Union, k formKind, fail failer) {
	surely := false
	for i := range gs {
		if s, _, _ := gs[i].gives(c, u.Tag, false); s {
			surely = true
		}
	}
	if !surely {
		fail(e.Span(), nil, nil, nil, u.Tag)
		return
	}
	cs := c.contributors(gs, u.Tag, false)
	var ts []*types.Type
	for _, i := range cs {
		_, _, t := gs[i].gives(c, u.Tag, false)
		ts = append(ts, t)
	}
	j := c.mt.JoinAll(ts)
	var v *types.Record
	if ls := j.Lits(); ls != nil && j.Kinds() == 1 && !j.HasNull() {
		v = c.mt.VariantOf(u, ls[0])
		for _, l := range ls[1:] {
			if c.mt.VariantOf(u, l) != v {
				v = nil
			}
		}
	}
	if v == nil {
		for _, i := range cs {
			g := &gs[i]
			_, _, t := g.gives(c, u.Tag, false)
			if g.en != nil {
				fail(g.en.Value.Span(), t, types.TagType(u), nil, "")
			} else {
				fail(g.spread.Value.Span(), t, types.TagType(u), nil, "")
			}
		}
		return
	}
	vt := types.RecType(v)
	c.fitMapRecord(e, gs, v, vt, k, fail)
}
