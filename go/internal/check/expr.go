package check

import (
	"slices"
	"strconv"

	"github.com/deepnoodle-ai/risor/go/v3/internal/static"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// synth checks a node and gives its type (1.1).
func (c *checker) synth(n syntax.Node, fs facts) *types.Type {
	defer c.catchPairs(n)
	c.mt.Tick() // the test of the check deadline at each node (20.8)
	if len(c.fieldMemo) > 0 {
		delete(c.fieldMemo, n) // made for a check of n before this one
	}
	t := c.synth0(n, fs)
	c.setTy(n, t)
	return t
}

// stopCheck ends a check with one check-limit diagnostic: of template
// pairs, for a computation past the pair bound of F17 12.5, at the
// innermost node whose check was in progress; of template text, for the
// lambda text of 20.3, at the use or lambda argument that passed it.
type stopCheck struct {
	sp   syntax.Span
	tmpl string
}

// catchPairs turns a computation past the pair bound into the end of the
// check, at node n.
func (c *checker) catchPairs(n syntax.Node) {
	if r := recover(); r != nil {
		if _, ok := r.(*types.PairLimit); ok {
			panic(stopCheck{n.Span(), "pairs"})
		}
		panic(r)
	}
}

// addText adds the length of lambda l, the code points in the span of its
// Lambda node, to the lambda text that 20.3 counts: at a check that counts
// one use, or at the seed rule's second check of a body. The event that
// takes the sum past MaxText ends the check, with check-limit on at.
func (c *checker) addText(at syntax.Node, l *syntax.Lambda) {
	sp := l.Span()
	c.text += sp.End - sp.Start
	if c.text > MaxText {
		panic(stopCheck{at.Span(), "text"})
	}
}

func (c *checker) synth0(n syntax.Node, fs facts) *types.Type {
	switch n := n.(type) {
	case *syntax.Number:
		if value.IsWhole(n.Value) {
			return types.Int
		}
		return types.Float
	case *syntax.String:
		// One type for each literal text: a type is never changed, and a
		// chain of a million ["x"] then holds one type, not a million.
		if t, ok := c.litTypes[n.Value]; ok {
			return t
		}
		t := types.Lit(n.Value)
		if c.litTypes == nil {
			c.litTypes = map[string]*types.Type{}
		}
		c.litTypes[n.Value] = t
		return t
	case *syntax.Bool:
		return types.Bool
	case *syntax.Null:
		return types.Null
	case *syntax.Ident:
		return c.ident(n, fs)
	case *syntax.Template:
		for _, p := range n.Parts {
			if p.Expr == nil {
				continue
			}
			c.rendered(p.Expr, c.synth(p.Expr, fs))
		}
		return types.String
	case *syntax.List:
		return c.list(n, fs)
	case *syntax.Map:
		return c.mapLit(n, fs)
	case *syntax.Unary:
		return c.unary(n, fs)
	case *syntax.Binary:
		return c.binary(n, fs)
	case *syntax.Cond:
		return c.cond(n, fs)
	case *syntax.Block:
		for _, k := range n.Consts {
			c.constLine(k, fs)
		}
		return c.synth(n.Result, fs)
	case *syntax.Member, *syntax.Index, *syntax.MethodCall, *syntax.OptChain, *syntax.Each:
		if mc, ok := n.(*syntax.MethodCall); ok && c.res.NSCalls[mc] {
			return c.call(mc, mc.Args, fs)
		}
		return c.chain(n, fs)
	case *syntax.Call:
		return c.call(n, n.Args, fs)
	case *syntax.Match:
		return c.match(n, fs)
	case *syntax.Try:
		return c.try(n, fs)
	case *syntax.As:
		return c.as(n, fs)
	}
	return types.Never
}

// pathOf gives the path of an expression (10.3), by a loop over its steps.
func (c *checker) pathOf(n syntax.Node) (path, bool) {
	var keys []string
	for {
		c.mt.Tick()
		switch t := n.(type) {
		case *syntax.OptChain:
			n = t.X
			continue
		case *syntax.Member:
			keys = append(keys, t.Name)
			n = t.X
			continue
		case *syntax.Index:
			s, isStr := t.Index.(*syntax.String)
			if !isStr {
				return path{}, false
			}
			keys = append(keys, s.Value)
			n = t.X
			continue
		case *syntax.Ident:
			b := c.res.Idents[t]
			if b == nil {
				return path{}, false
			}
			for i, j := 0, len(keys)-1; i < j; i, j = i+1, j-1 {
				keys[i], keys[j] = keys[j], keys[i]
			}
			switch b.Kind {
			case static.Value:
				if b.Slot < 0 {
					return path{}, false
				}
				return path{root: b.Slot, keys: keys}, true
			case static.EnvVar:
				return path{root: -1 - b.Var, keys: keys}, true
			}
		}
		return path{}, false
	}
}

// factsOf gives the true and false facts of a tested expression (10.5).
func (c *checker) factsOf(n syntax.Node) (t, f facts) {
	switch n := n.(type) {
	case *syntax.Unary:
		if n.Op == "!" {
			t, f = c.factsOf(n.X)
			return f, t
		}
	case *syntax.Binary:
		switch n.Op {
		case "&&":
			td, fd := c.factsOf(n.X)
			te, fe := c.factsOf(n.Y)
			return union(td, te), intersect(c.mt, fd, fe)
		case "||":
			td, fd := c.factsOf(n.X)
			te, fe := c.factsOf(n.Y)
			return orFacts(c.mt, td, te, c.env.variants()), union(fd, fe)
		case "in", "not-in":
			// F5 5.2: q in [L1, ..., Ln] gives the facts of q == L1 || ...
			l, ok := n.Y.(*syntax.List)
			if !ok || len(l.Items) == 0 {
				return nil, nil
			}
			var ss []string
			for _, it := range l.Items {
				s, ok := it.(*syntax.String)
				if !ok {
					return nil, nil
				}
				ss = append(ss, s.Value)
			}
			t, f = c.fieldFacts(n.X, ss)
			if n.Op == "not-in" {
				return f, t
			}
			return t, f
		case "==", "!=":
			if s, ok := n.Y.(*syntax.String); ok {
				if t, f, ok := c.fieldFactsOk(n.X, []string{s.Value}); ok {
					if n.Op == "!=" {
						return f, t
					}
					return t, f
				}
			}
			if s, ok := n.X.(*syntax.String); ok {
				if t, f, ok := c.fieldFactsOk(n.Y, []string{s.Value}); ok {
					if n.Op == "!=" {
						return f, t
					}
					return t, f
				}
			}
			var other syntax.Node
			if _, ok := n.X.(*syntax.Null); ok {
				other = n.Y
			} else if _, ok := n.Y.(*syntax.Null); ok {
				other = n.X
			}
			if other == nil {
				return nil, nil
			}
			p, ok := c.pathOf(other)
			if !ok {
				return nil, nil
			}
			if n.Op == "!=" {
				return mkFacts(nn(p)), c.nullFacts(p) // F14 4.2
			}
			return c.nullFacts(p), mkFacts(nn(p))
		}
	case *syntax.As:
		// F4 6.4: the facts of p is T.
		t := c.res.AsTypes[n]
		if n.Form != "is" || t == nil {
			return nil, nil
		}
		p, ok := c.pathOf(n.X)
		if !ok {
			return nil, nil
		}
		tf := []fact{{p: p, kind: factConforms, t: t}}
		ff := []fact{{p: p, kind: factNotConforms, t: t}}
		if !t.HasNull() && !t.IsAny() {
			tf = append(tf, nn(p))
		}
		if t.IsExactlyNull() {
			tf = append(tf, c.nullFacts(p).slice()...) // F14 4.2
		}
		if t.HasNull() {
			ff = append(ff, nn(p))
		}
		return mkFacts(tf...), mkFacts(ff...)
	}
	if p, ok := c.pathOf(n); ok {
		return mkFacts(nn(p)), nil
	}
	return nil, nil
}

func (c *checker) ident(n *syntax.Ident, fs facts) *types.Type {
	b := c.res.Idents[n]
	if b == nil {
		return types.Never
	}
	var t *types.Type
	switch b.Kind {
	case static.Value:
		if b.Slot < 0 {
			return types.Never
		}
		t = c.slots[b.Slot]
	case static.EnvVar:
		t = c.env.VarTypes[b.Var]
	default:
		return types.Never
	}
	if fs != nil {
		if p, ok := c.pathOf(n); ok {
			t = fs.apply(c.mt, &c.memos, t, fs.covers(p), p)
		}
	}
	// F14 5.1: the effect, applied last.
	if b.Kind == static.EnvVar && len(c.env.Facts) > 0 && c.someNotNull(b.Var, fs) {
		t = c.mt.Nonnull(t)
	}
	return t
}

// depthLimit tests a type that becomes the type of node n against the
// depth limit and the size limit (20.7): over either, it is
// check-limit on n and the node has type never. Both tests are constant
// work: the depth and the size are kept with the type.
func (c *checker) depthLimit(n syntax.Node, t *types.Type) *types.Type {
	return c.limitAt(n.Span(), t)
}

func (c *checker) limitAt(sp syntax.Span, t *types.Type) *types.Type {
	if c.mt.Size(t) > types.MaxSize || c.mt.Depth(t) > types.MaxDepth {
		c.m(limitTmpl(t)).diag("check-limit", sp)
		return types.Never
	}
	return t
}

// over reports whether a type is past the size limit. A Join that would
// go on from such a type stops, and the test of its node reports it.
func (c *checker) over(t *types.Type) bool { return c.mt.Size(t) > types.MaxSize }

func (c *checker) list(n *syntax.List, fs facts) *types.Type {
	// The item types are joined once, at the end, so the work is not quadratic.
	var elems []*types.Type
	for _, it := range n.Items {
		if s, ok := it.(*syntax.Spread); ok {
			t := c.synth(s.Value, fs)
			c.setTy(s, t)
			sp := s.Value.Span()
			t = c.nullable(sp, t)
			switch {
			case t.IsAny():
				if !c.dyn(sp) {
					elems = append(elems, types.Any)
				}
			case t.IsNever():
			case t.Kinds() == 1 && t.Elem() != nil:
				elems = append(elems, t.Elem())
			default:
				c.m("spread-list", ty("type", t)).diag("kind", sp)
			}
			continue
		}
		elems = append(elems, c.synth(it, fs))
	}
	return c.depthLimit(n, types.List(c.mt.JoinAll(elems)))
}

// PlainMapLit turns the merges with any of mapBuild off, for the test that
// compares them with the plain rule.
var PlainMapLit bool

// mapBuild builds the record type of a map literal (7.5): Merge for each
// spread and computed key, SetField for each entry with a literal key. The
// fields of a run of entries are set at once, before the next merge and at
// the end, so the record is not copied for each field. A merge with any
// (4.3) makes each field so far any, optional or not as it was, with no
// description, and the rest any: it is noted, not made, so a literal that
// spreads any between its entries is not copied for each spread. gen
// counts the merges with any since base; a field set records the count
// when it was set, and is any at the end when a merge came after it.
type mapBuild struct {
	c     *checker
	base  *types.Record
	gen   int
	set   map[string]setField
	order []types.Field // PlainMapLit: the fields set since base, in order
}

type setField struct {
	f   types.Field
	gen int
}

func (b *mapBuild) setFields(fs ...types.Field) {
	if PlainMapLit {
		b.order = append(b.order, fs...)
		return
	}
	for _, f := range fs {
		b.c.mt.Tick()
		b.set[f.Key] = setField{types.Field{Key: f.Key, Type: f.Type, Doc: f.Doc}, b.gen}
	}
}

// record is the record built so far.
func (b *mapBuild) record() *types.Record {
	m := b.c.mt
	if PlainMapLit {
		if len(b.order) > 0 {
			b.base = m.SetFields(b.base, b.order)
			b.order = b.order[:0]
		}
		return b.base
	}
	if b.gen == 0 && len(b.set) == 0 {
		return b.base
	}
	fs := make([]types.Field, 0, len(b.base.Fields)+len(b.set))
	for _, f := range b.base.Fields {
		m.Tick()
		if _, ok := b.set[f.Key]; ok {
			continue
		}
		if b.gen > 0 {
			f = types.Field{Key: f.Key, Type: types.Any, Optional: f.Optional}
		}
		fs = append(fs, f)
	}
	for _, sf := range b.set {
		m.Tick()
		f := sf.f
		if sf.gen < b.gen {
			f = types.Field{Key: f.Key, Type: types.Any}
		}
		fs = append(fs, f)
	}
	m.SortFields(fs)
	rest := b.base.Rest
	if b.gen > 0 {
		rest = types.Any
	}
	b.base, b.gen, b.set = &types.Record{Fields: fs, Rest: rest}, 0, map[string]setField{}
	return b.base
}

func (b *mapBuild) merge(t *types.Type) {
	if t.IsAny() && !PlainMapLit {
		b.gen++
		return
	}
	b.base = b.c.mt.Merge(b.record(), t)
}

// MaxMerges is the most entries of one map literal that are a spread or a
// computed key (7.5, 20.9): the default and the most. A host may set a
// lower limit (03-host.md 3.6.1).
const MaxMerges = 32

// overMerges reports whether a map literal has more than limit entries that
// are a spread or a computed key, counted as written (20.9 item 2).
func overMerges(n *syntax.Map, limit int) bool {
	k := 0
	for _, e := range n.Entries {
		switch e := e.(type) {
		case *syntax.Spread:
			k++
		case *syntax.Entry:
			if e.KeyForm == syntax.KeyComputed {
				k++
			}
		}
	}
	return k > limit
}

func (c *checker) mapLit(n *syntax.Map, fs facts) *types.Type {
	// 20.9: the count is tested before any entry is checked; over it, the
	// literal is never and nothing in it is checked.
	if lim := c.env.merges(); overMerges(n, lim) {
		c.m("merges", word("limit", strconv.Itoa(lim))).diag("check-limit", n.Span())
		return types.Never
	}
	b := &mapBuild{c: c, base: &types.Record{Rest: types.Never}, set: map[string]setField{}}
	for _, e := range n.Entries {
		switch e := e.(type) {
		case *syntax.Entry:
			if e.KeyForm == syntax.KeyComputed {
				kt := c.synth(e.KeyExpr, fs)
				ksp := e.KeyExpr.Span()
				kt = c.nullable(ksp, kt)
				c.mustFitM(ksp, kt, types.String, "kind", "key", "")
				v := c.synth(e.Value, fs)
				c.setTy(e, v)
				b.merge(types.MapOf(v))
				continue
			}
			v := c.synth(e.Value, fs)
			c.setTy(e, v)
			b.setFields(types.Field{Key: e.Key, Type: v})
		case *syntax.Spread:
			t := c.synth(e.Value, fs)
			c.setTy(e, t)
			sp := e.Value.Span()
			t = c.nullable(sp, t)
			switch {
			case t.IsAny():
				if !c.dyn(sp) {
					b.merge(types.Any)
				}
			case t.IsNever():
			case t.Kinds() == 1 && t.Record() != nil:
				if c.mt.SetsFields(t) {
					b.setFields(t.Record().Fields...)
					break
				}
				b.merge(t)
			default:
				c.m("spread-map", ty("type", t)).diag("kind", sp)
			}
		}
	}
	return c.depthLimit(n, types.RecType(b.record()))
}

func (c *checker) unary(n *syntax.Unary, fs facts) *types.Type {
	t := c.synth(n.X, fs)
	sp := n.X.Span()
	if n.Op == "!" {
		c.tested(n.X, t)
		return types.Bool
	}
	t = c.nullable(sp, t)
	if t.IsAny() {
		if c.dyn(sp) {
			return types.Never
		}
		return types.Any
	}
	if ok, _ := c.mt.Fits(t, types.Float); !ok {
		c.m("operand", word("op", n.Op), ty("type", t)).diag("kind", sp)
		return types.Never
	}
	return t
}

func (c *checker) fits(t, want *types.Type) bool { ok, _ := c.mt.Fits(t, want); return ok }

func isNonZeroNumber(n syntax.Node) bool {
	num, ok := n.(*syntax.Number)
	return ok && num.Value != 0
}

// binary checks a Binary. A left-associative chain of operators is checked
// by a loop over its left spine (20.6).
func (c *checker) binary(n *syntax.Binary, fs facts) *types.Type {
	if n.Op == "**" {
		return c.binop(n, c.synth(n.X, fs), fs)
	}
	var spine []*syntax.Binary
	var x syntax.Node = n
	for {
		c.mt.Tick() // the nodes of the spine; each is tested again as it is checked
		b, ok := x.(*syntax.Binary)
		if !ok || b.Op == "**" {
			break
		}
		spine = append(spine, b)
		x = b.X
	}
	t := c.synth(x, fs)
	sp := spineFacts{c: c, fs: fs}
	var left syntax.Node = x
	// A run of two or more || (or ??) in a row is joined at once, as a
	// list's items are (canRun, runPart). Each node of the run has the type
	// Join(Truthy(a), b) or Join(Nonnull(a), b), which is then the Join of
	// the operands so far, within the limit while their sizes add up to at
	// most it, so no node of the run needs the size test. That is a
	// property of the operands, not of the Join of the whole run. No rule
	// reads the type of a node inside the run (setInner). An operand that
	// cannot join the run ends it, and its node is joined and tested alone.
	var run []*types.Type
	sum := 0
	for i := len(spine) - 1; i >= 0; i-- {
		b := spine[i]
		c.mt.Tick()
		rf := sp.right(b, left)
		switch {
		case run != nil:
			y := c.synth(b.Y, rf)
			if c.runPart(y, b.Op) && sum+c.mt.Size(y) <= types.MaxSize {
				run, sum = append(run, y), sum+c.mt.Size(y)
				break
			}
			t, run = c.mt.JoinAll(run), nil // the type of the node before
			t = c.orJoin(b, t, y)
		case i > 0 && spine[i-1].Op == b.Op && c.canRun(b.Op, t):
			y := c.synth(b.Y, rf)
			if c.runPart(y, b.Op) && c.mt.Size(t)+c.mt.Size(y) <= types.MaxSize {
				run, sum = []*types.Type{t, y}, c.mt.Size(t)+c.mt.Size(y)
				break
			}
			t = c.orJoin(b, t, y)
		default:
			t = c.binop(b, t, rf)
		}
		if i > 0 {
			if run != nil && spine[i-1].Op != b.Op {
				t, run = c.mt.JoinAll(run), nil
			}
			c.setInner(b, t, spine[i-1].Op)
			sp.step(b, spine[i-1].Op)
		}
		left = b
	}
	if run != nil {
		t = c.mt.JoinAll(run)
	}
	return t // synth records the type of n
}

// PlainRuns turns the runs of binary off, for the test that compares them
// with the plain rule.
var PlainRuns bool

// canRun reports whether a run of op can start at a node whose left operand
// has type t. op is || or ??, and t is a runPart. For ||, with
// constant-condition rejected, each node's left operand is tested (4.4):
// the run starts only where that test reports nothing for t, as Falsy(t)
// is not never (nor then t, nor Truthy(t), which is t), or t is any. Then
// it reports nothing for any node of the run: the left operand of each is
// a Join that holds t, and a Join keeps every kind of its parts, and has a
// required field only where both parts do, so its Falsy is not never
// either, and its Truthy is itself.
func (c *checker) canRun(op string, t *types.Type) bool {
	if PlainRuns || (op != "||" && op != "??") || !c.runPart(t, op) {
		return false
	}
	if op == "||" && c.env.Reject["constant-condition"] && !t.IsAny() {
		return !c.mt.Falsy(t).IsNever()
	}
	return true
}

// runPart reports whether t can be an operand of a run of op, || or ??,
// joined at once: a Join with it is no larger than its parts together
// (plainJoin); Truthy, for ||, or Nonnull, for ??, keeps all of it, so
// that the type of a node of the run is the Join of the operands; and it
// has no mark of a narrowing, which Truthy drops.
func (c *checker) runPart(t *types.Type, op string) bool {
	if !c.plainJoin(t) || t.Tested() {
		return false
	}
	if op == "||" {
		return types.TruthyKeeps(t)
	}
	return !t.HasNull()
}

// orJoin is binop for || and ?? where the test of the left operand reports
// nothing (canRun): the type of a || b or a ?? b, b of type y and a of
// type a, tested at n.
func (c *checker) orJoin(n *syntax.Binary, a, y *types.Type) *types.Type {
	if n.Op == "||" {
		return c.depthLimit(n, c.mt.Join(c.mt.Truthy(a), y))
	}
	return c.depthLimit(n, c.mt.Join(c.mt.Nonnull(a), y))
}

// spineFacts carries up a left spine the facts of the left operand of each
// operator, and the facts in force for its right operand. The facts of
// a && b and a || b are made from those of a and b (10.5), and those of a
// are carried from the step before, not gathered again from the whole
// spine; so are the facts in force, which add those of the right operand
// to the ones before. N of F14 4.4 is carried the same way along ??.
type spineFacts struct {
	c  *checker
	fs facts // the facts in force for the spine
	// tf and ff are T and F of the operand tfOf; inT and inF are fs with
	// them, when hasInT and hasInF are set.
	tfOf           syntax.Node
	tf, ff         facts
	inT, inF       facts
	hasInT, hasInF bool
	// null is N of the operand nullAt; inNull is fs with it, when
	// hasInNull is set.
	nullAt    syntax.Node
	null      facts
	inNull    facts
	hasInNull bool
}

// right gives the facts in force for the right operand of b, whose left
// operand is left: under T(left) for &&, F(left) for ||, N(left) for ??
// (10.5, F14 4.4), and fs for any other operator.
func (s *spineFacts) right(b *syntax.Binary, left syntax.Node) facts {
	switch b.Op {
	case "&&", "||":
		if s.tfOf != left {
			s.tfOf = left
			s.tf, s.ff = s.c.factsOf(left)
			s.hasInT, s.hasInF = false, false
		}
		if b.Op == "&&" {
			if !s.hasInT {
				s.inT, s.hasInT = s.fs.with(s.tf), true
			}
			return s.inT
		}
		if !s.hasInF {
			s.inF, s.hasInF = s.fs.with(s.ff), true
		}
		return s.inF
	case "??":
		if s.nullAt != left {
			s.nullAt = left
			s.null = s.c.nullOf(left)
			s.hasInNull = false
		}
		if !s.hasInNull {
			s.inNull, s.hasInNull = s.fs.with(s.null), true
		}
		return s.inNull
	}
	return s.fs
}

// PlainSpineFacts turns the sharing of step off, for the test that
// compares it with the plain rule: inT and tf, or inF and ff, each extended.
var PlainSpineFacts bool

// step makes b, whose check is done, the left operand of the next operator
// up the spine, of operator next: its facts are made from its left
// operand's when next needs them.
func (s *spineFacts) step(b *syntax.Binary, next string) {
	if (next == "&&" || next == "||") && s.tfOf == b.X {
		switch b.Op {
		// With no facts in force before the spine, inT is tf and inF is
		// ff, one list: it is extended once, not twice.
		case "&&":
			te, fe := s.c.factsOf(b.Y)
			shared := s.hasInT && s.inT == s.tf && !PlainSpineFacts
			if s.hasInT && !shared {
				s.inT = s.inT.with(te)
			}
			s.tf, s.ff, s.hasInF = union(s.tf, te), intersect(s.c.mt, s.ff, fe), false
			if shared {
				s.inT = s.tf
			}
			s.tfOf = b
		case "||":
			te, fe := s.c.factsOf(b.Y)
			shared := s.hasInF && s.inF == s.ff && !PlainSpineFacts
			if s.hasInF && !shared {
				s.inF = s.inF.with(fe)
			}
			s.tf, s.ff, s.hasInT = orFacts(s.c.mt, s.tf, te, s.c.env.variants()), union(s.ff, fe), false
			if shared {
				s.inF = s.ff
			}
			s.tfOf = b
		}
	}
	if next == "??" && s.nullAt == b.X && b.Op == "??" && len(s.c.env.Facts) > 0 {
		e := s.c.nullOf(b.Y)
		if s.hasInNull {
			s.inNull = s.inNull.with(e)
		}
		s.null = union(s.null, e)
		s.nullAt = b
	}
}

// setInner records the type of a node inside a left spine, the left
// operand of an operator op. No rule reads it back. The assist stage reads
// the type of an operand of == and != (completion of the strings of a
// comparison, F12), and of no other operator in a spine, so it keeps only
// those: a chain whose types grow, as a ?? chain of literals does, does not
// keep each of them.
func (c *checker) setInner(n syntax.Node, t *types.Type, op string) {
	if c.firstTy != nil && (op == "==" || op == "!=") {
		c.setTy(n, t)
	}
}

// binop checks the operator n whose left operand has type a. fs are the
// facts in force for its right operand: with T(a) for &&, F(a) for || and
// N(a) for ?? (10.5, F14 4.4).
func (c *checker) binop(n *syntax.Binary, a *types.Type, fs facts) *types.Type {
	switch n.Op {
	case "&&":
		c.tested(n.X, a)
		b := c.synth(n.Y, fs)
		return c.depthLimit(n, c.mt.Join(c.mt.Falsy(a), b))
	case "||":
		c.tested(n.X, a)
		b := c.synth(n.Y, fs)
		return c.depthLimit(n, c.mt.Join(c.mt.Truthy(a), b))
	case "??":
		b := c.synth(n.Y, fs) // F14 4.4: b under N(a)
		return c.depthLimit(n, c.mt.Join(c.mt.Nonnull(a), b))
	case "==", "!=":
		b := c.synth(n.Y, fs)
		if c.neverEqual(a, b) {
			c.m("equality", ty("left", a), ty("right", b)).diag("never-equal", n.Span())
		}
		return types.Bool
	case "in", "not-in":
		return c.in(n, a, c.synth(n.Y, fs))
	}
	b := c.synth(n.Y, fs)
	xs, ys := n.X.Span(), n.Y.Span()
	a = c.nullable(xs, a)
	b = c.nullable(ys, b)
	order := n.Op == "<" || n.Op == "<=" || n.Op == ">" || n.Op == ">="
	anyOp := false
	rejected := false
	if a.IsAny() {
		anyOp = true
		rejected = c.dyn(xs) || rejected
	}
	if b.IsAny() {
		anyOp = true
		rejected = c.dyn(ys) || rejected
	}
	bad := false
	switch n.Op {
	case "+", "<", "<=", ">", ">=":
		fa, sa := c.fits(a, types.Float), c.fits(a, types.String)
		fb, sb := c.fits(b, types.Float), c.fits(b, types.String)
		if !a.IsAny() && !fa && !sa {
			c.m("operand", word("op", n.Op), ty("type", a)).diag("kind", xs)
			bad = true
		}
		if !b.IsAny() && !fb && !sb {
			c.m("operand", word("op", n.Op), ty("type", b)).diag("kind", ys)
			bad = true
		}
		if !bad && !anyOp && ((fa && !sa && sb && !fb) || (sa && !fa && fb && !sb)) {
			c.m("operands", word("op", n.Op), ty("left", a), ty("right", b)).diag("kind", n.Span())
			bad = true
		}
	case "**":
		if !a.IsAny() && !c.fits(a, types.Float) {
			c.m("operand", word("op", n.Op), ty("type", a)).diag("kind", xs)
			bad = true
		}
		if !b.IsAny() && !c.fits(b, types.Int) {
			c.m("exponent", ty("type", b)).diag("kind", ys)
			bad = true
		}
	default: // - * / %
		if !a.IsAny() && !c.fits(a, types.Float) {
			c.m("operand", word("op", n.Op), ty("type", a)).diag("kind", xs)
			bad = true
		}
		if !b.IsAny() && !c.fits(b, types.Float) {
			c.m("operand", word("op", n.Op), ty("type", b)).diag("kind", ys)
			bad = true
		}
	}
	switch n.Op {
	case "/":
		if num, ok := n.Y.(*syntax.Number); ok && num.Value == 0 {
			c.diag("zero-divisor", ys)
		}
		if !isNonZeroNumber(n.Y) {
			c.site("divide", n.Span())
		}
	case "%":
		if !isNonZeroNumber(n.Y) {
			c.site("divide", n.Span())
		}
	case "**":
		_, bNum := n.Y.(*syntax.Number)
		if !bNum && !isNonZeroNumber(n.X) {
			c.site("divide", n.Span())
		}
	}
	if order {
		return types.Bool
	}
	if bad || rejected {
		return types.Never
	}
	if anyOp {
		return types.Any
	}
	switch n.Op {
	case "+":
		switch {
		case c.fits(a, types.Int) && c.fits(b, types.Int):
			return types.Int
		case c.fits(a, types.Float) && c.fits(b, types.Float):
			return types.Float
		}
		return types.String
	case "/":
		return types.Float
	case "**":
		_, bNum := n.Y.(*syntax.Number)
		if c.fits(a, types.Int) && bNum {
			return types.Int
		}
		return types.Float
	}
	if c.fits(a, types.Int) && c.fits(b, types.Int) {
		return types.Int
	}
	return types.Float
}

// in checks in and not in (8.4).
func (c *checker) in(n *syntax.Binary, a, b *types.Type) *types.Type {
	xs, ys := n.X.Span(), n.Y.Span()
	b = c.nullable(ys, b)
	switch {
	case b.IsAny():
		c.dyn(ys)
	case b.IsNever():
	case b.Kinds() == 1 && b.Elem() != nil:
		e := b.Elem()
		if c.neverEqual(a, e) {
			c.m("in", ty("left", a), ty("right", b)).diag("never-equal", n.Span())
		}
	case b.Kinds() == 1 && (b.HasString() || b.Record() != nil):
		a = c.nullable(xs, a)
		c.mustFitM(xs, a, types.String, "kind", "in-left", opWord(n.Op))
	default:
		c.m("in-right", word("op", opWord(n.Op)), ty("type", b)).diag("kind", ys)
	}
	return types.Bool
}

// cond checks ?: and an if chain (11.1), the else chain by a loop.
func (c *checker) cond(n *syntax.Cond, fs facts) *types.Type {
	// An else-if chain is checked by a loop. Each Cond's type is the Join
	// of the branches from it on, tested from the innermost out (20.7).
	var chain []*syntax.Cond
	var thens []*types.Type
	acc := fs
	var last *types.Type
	for {
		c.mt.Tick()
		tt := c.synth(n.Test, acc)
		c.tested(n.Test, tt)
		tf, ff := c.factsOf(n.Test)
		chain = append(chain, n)
		thens = append(thens, c.synth(n.Then, acc.with(tf)))
		acc = acc.with(ff)
		next, ok := n.Else.(*syntax.Cond)
		if !ok {
			last = c.synth(n.Else, acc)
			break
		}
		n = next
	}
	// Each Cond is an expression of its own: its type is the Join of its
	// then with the type of the Cond after it, tested at it (20.7), from
	// the innermost out. With a reference the order of the Joins counts
	// (F17 12.5 item 4), and a computation past the pair bound is on the
	// Cond whose Join it is.
	//
	// A Join of types with no rest and no reference at any depth is no
	// larger than its parts together (types.HasDeepRest). So with t the
	// type of a Cond, when the sizes of t and of the thens of the Conds
	// before it add up to at most the limit, the type of each of those
	// Conds is within it and needs no test, and they are joined at once,
	// as a list's items are. That is a property of the parts, not of the
	// Join of the whole chain, which can be small when an inner Cond is not
	// (any absorbs the rest). Otherwise the next Cond out is joined and
	// tested alone.
	//
	// The type of a Cond inside the chain is not recorded. No rule reads
	// it back, and the assist stage reads the type of a receiver, a callee,
	// a match subject and an operand of == and !=, which an else never is
	// (setInner keeps a spine's the same way). So a chain of n branches
	// whose types grow, as records with distinct keys do, keeps one type,
	// not n.
	t := last
	for i := len(chain) - 1; i >= 0; {
		c.mt.Tick()
		j := i + 1
		if c.plainJoin(t) {
			sum := c.mt.Size(t)
			for j > 0 && c.plainJoin(thens[j-1]) {
				c.mt.Tick()
				if sum += c.mt.Size(thens[j-1]); sum > types.MaxSize {
					break
				}
				j--
			}
		}
		if j <= i {
			// chain[j] to chain[i] are within the limit; the type of
			// chain[j] is the Join of their thens and t.
			parts := make([]*types.Type, 0, i-j+2)
			parts = append(append(parts, thens[j:i+1]...), t)
			t = c.depthLimit(chain[j], c.mt.JoinAll(parts))
			i = j - 1
			continue
		}
		// Both parts were tested where they became types, so this Join
		// works on types within the limit.
		t = c.depthLimit(chain[i], c.joinAt(chain[i], thens[i], t))
		i--
	}
	return t // synth records the type of chain[0]
}

// plainJoin reports whether a Join with t is no larger than its parts
// together (types.HasDeepRest) and no deeper than the deeper part, with t
// within the depth limit.
func (c *checker) plainJoin(t *types.Type) bool {
	return !c.mt.HasDeepRefs(t) && !c.mt.HasDeepRest(t) && c.mt.Depth(t) <= types.MaxDepth
}

// joinAt is the Join of a and b made by the check of node n: past the pair
// bound the check ends on n (F17 12.5 item 7).
func (c *checker) joinAt(n syntax.Node, a, b *types.Type) *types.Type {
	defer c.catchPairs(n)
	return c.mt.Join(a, b)
}

func litType(n syntax.Node) *types.Type {
	switch l := n.(type) {
	case *syntax.Number:
		if value.IsWhole(l.Value) {
			return types.Int
		}
		return types.Float
	case *syntax.String:
		return types.Lit(l.Value)
	case *syntax.Bool:
		return types.Bool
	}
	return types.Null
}

// match checks a match (11.2).
func (c *checker) match(n *syntax.Match, fs facts) *types.Type {
	s := c.synth(n.Subject, fs)
	p, isPath := c.pathOf(n.Subject)
	covered := map[string]bool{}
	hasDefault := false
	var arms []*types.Type // joined once, at the end
	af := fs
	// seen counts the literals of the plain arms so far: a guarded arm's
	// own literals are dropped from it after the arm (F17 4.2). A map keeps
	// the test of a duplicate constant work.
	seen := map[syntax.LitKey]int{}
	// F5 5.3: a match on a field of a union narrows by each arm's strings.
	fp, fkey, mi, fok := c.fieldTest(n.Subject)
	for _, a := range n.Arms {
		listsNull := false
		kept, keptNull := 0, false // the literals 11.2 does not ignore
		var strs []string
		allStrings := !a.Default && len(a.Literals) > 0
		var own []syntax.LitKey // this arm's literals, counted in seen
		for _, l := range a.Literals {
			dup := false
			if k, ok := syntax.LitKeyOf(l); ok {
				dup = seen[k] > 0
				seen[k]++
				own = append(own, k)
			}
			_, isNull := l.(*syntax.Null)
			if isNull {
				listsNull = true
			}
			if dup {
				continue
			}
			kept++
			keptNull = keptNull || isNull
			if _, isStr := l.(*syntax.String); !isStr {
				allStrings = false
			}
			if !isNull && c.neverEqual(litType(l), s) {
				c.m("match", ty("type", s)).diag("never-equal", l.Span())
				continue
			}
			if str, isStr := l.(*syntax.String); isStr {
				strs = append(strs, str.Value)
			}
			if a.Guard != nil {
				continue // a guarded arm covers nothing (F17 4.2)
			}
			switch l := l.(type) {
			case *syntax.Null:
				covered["null"] = true
			case *syntax.Bool:
				if l.Value {
					covered["true"] = true
				} else {
					covered["false"] = true
				}
			case *syntax.String:
				covered["s:"+l.Value] = true
			}
		}
		guarded := a.Guard != nil
		if a.Default && !guarded {
			hasDefault = true
		}
		armFs := af
		if isPath && kept == 1 && keptNull && !a.Default {
			armFs = armFs.with(c.nullFacts(p)) // F14 4.3: the arm of null alone
		}
		hitT, allT := types.Never, types.Never
		if fok && len(strs) > 0 {
			hitT, allT = c.mt.HitAll(mi, fkey, strs)
		}
		if allStrings && !hitT.IsNever() {
			armFs = af.with(mkFacts(fact{p: fp, kind: factConforms, t: hitT, field: true}, nn(fp)))
		}
		if guarded {
			// F17 4.2, 4.3: the guard is tested under the arm's facts, its
			// true facts hold in the result, and the arm covers nothing and
			// gives later arms nothing.
			gt := c.synth(a.Guard, armFs)
			c.tested(a.Guard, gt)
			tf, _ := c.factsOf(a.Guard)
			arms = append(arms, c.synth(a.Result, armFs.with(tf)))
			for _, k := range own {
				// A count that falls to zero is dropped, so arms that add
				// nothing to seen leave nothing in it.
				if seen[k]--; seen[k] == 0 {
					delete(seen, k)
				}
			}
			continue
		}
		arms = append(arms, c.synth(a.Result, armFs))
		if !allT.IsNever() {
			af = af.with(mkFacts(fact{p: fp, kind: factNotConforms, t: allT, field: true}))
			mi = types.MarkTested(c.mt.WithoutType(mi, allT))
		}
		if listsNull && isPath {
			af = af.with(mkFacts(nn(p)))
		}
	}
	if !hasDefault && !c.exhaustive(s, covered) {
		c.m("", ty("type", s)).diag("non-exhaustive", n.Span())
	}
	return c.depthLimit(n, c.mt.JoinAll(arms))
}

func (c *checker) exhaustive(s *types.Type, covered map[string]bool) bool {
	if !types.Finite(s) {
		return false
	}
	if s.HasNull() && !covered["null"] {
		return false
	}
	if s.HasBool() && !(covered["true"] && covered["false"]) {
		return false
	}
	for _, l := range c.mt.Lits(s) {
		c.mt.Tick()
		if !covered["s:"+l] {
			return false
		}
	}
	return true
}

// try checks a try (14).
func (c *checker) try(n *syntax.Try, fs facts) *types.Type {
	c.drop++
	b := c.synth(n.Body, fs)
	c.drop--
	if n.Name != "" {
		c.setSlot(n, errorType)
	}
	h := c.synth(n.Handler, fs)
	return c.depthLimit(n, c.mt.Join(b, h))
}

// constLine checks a const line (12.1).
func (c *checker) constLine(k *syntax.Const, fs facts) {
	// A fit or a pattern after the value is checked is on the value
	// (F17 12.5).
	defer c.catchPairs(k.Value)
	if lam, ok := k.Value.(*syntax.Lambda); ok && k.Type == nil {
		if np, ok := k.Pattern.(*syntax.NamePat); ok && !np.Discard {
			info := &lamInfo{facts: fs, base: c.base, lamDepth: c.lamDepth, maxRel: maxRel(lam)}
			c.lambdas[lam] = info
			base := lam.Depth() - c.lamDepth + c.base
			isExportEntry := k.Exported && validExportParams(lam)
			switch {
			case checkedOnce(lam) || isExportEntry:
				// Checked once, where it is written, with its parameters at
				// their annotations; its sites are kept (F16 3.4, 12.3). The
				// check counts against the limits of 20.2 and 20.3.
				info.once = true
				info.result = types.Never
				if lam.Result != nil {
					// The result type is the annotation, also for a call
					// of its own name in its body (F17 11.3).
					if t, ok := c.res.AnnTypes[lam.Result]; ok {
						info.result = t
					}
				}
				c.uses++
				if c.uses > MaxUses || base+info.maxRel > MaxNesting {
					c.m(useTmpl(c.uses), word("name", np.Name)).diag("check-limit", lam.Span())
					return
				}
				c.addText(lam, lam)
				c.withLambda(lam, info, base, func() {
					c.bindArgs(lam, nil, nil, fs)
					info.result = c.resultOf(lam, c.synth(lam.Body, fs), formAnnot)
				})
				if isExportEntry {
					c.entryTypes[np.Name] = info.result
					if want, ok := c.entryExp[np.Name]; ok {
						func() {
							defer c.catchPairs(lam.Body)
							if lam.Result == nil {
								c.fitForm(lam.Body, info.result, want, formResult)
							} else {
								ok, used := c.mt.Fits(info.result, want)
								if !ok {
									c.m("result", ty("expected", want), ty("found", info.result)).diag("result-mismatch", lam.Body.Span())
								} else if used {
									c.dyn(lam.Body.Span())
								}
							}
						}()
					}
				}
			case !c.used[lam]:
				// No use: checked once, parameters any, sites dropped (13.9).
				// An annotated parameter has its annotation, and a fit that
				// used any holds (F16 3.4).
				c.drop++
				c.withLambda(lam, info, base, func() {
					for _, p := range lam.Params {
						if p.Annotated() {
							c.bindAnnotated(p, info.facts, formResult)
						} else {
							c.bindParam(p, types.Any, true, info.facts)
						}
					}
					c.resultOf(lam, c.synth(lam.Body, info.facts), formResult)
				})
				c.drop--
			}
			return
		}
	}
	v := c.synth(k.Value, fs)
	if k.Type != nil { // an annotated const line (F16 3.3)
		if t, ok := c.res.AnnTypes[k.Type]; ok {
			c.fitForm(k.Value, v, t, formAnnot)
			v = t
		} else {
			v = types.Never
		}
	}
	c.bindPattern(k.Pattern, v, k.Value.Span(), fs)
}

// validExportParams reports whether every parameter of lam has a program
// type annotation and none has a function type (F16 12.3).
func validExportParams(l *syntax.Lambda) bool {
	for _, p := range l.Params {
		if p.Type == nil || p.Fn != nil {
			return false
		}
	}
	return true
}

// maxRel is d(L) of 20.2: the greatest number of levels open at once
// inside the text of the lambda, parameter list included, less n(L). A node
// whose own brackets may hold nothing (a list, a map, a pattern, an argument
// or parameter list) opens one level beyond its first token.
func maxRel(l *syntax.Lambda) int {
	m := 0
	syntax.Walk(l, func(n syntax.Node) bool {
		d := n.Depth()
		switch n := n.(type) {
		case *syntax.List, *syntax.Map, *syntax.MapPat, *syntax.ListPat, *syntax.Call, *syntax.MethodCall, *syntax.Block:
			d++
		case *syntax.Lambda:
			if len(n.Params) != 1 || n.Params[0].Span().Start != n.Span().Start {
				d++ // a parenthesized parameter list
			}
		}
		m = max(m, d-l.Depth())
		return true
	})
	return m
}

// withLambda checks inside a lambda body, with the expanded nesting of 20.2:
// base is the expanded nesting at the lambda's first token.
func (c *checker) withLambda(l *syntax.Lambda, info *lamInfo, base int, fn func()) {
	sb, sd := c.base, c.lamDepth
	c.base, c.lamDepth = base, l.Depth()
	fn()
	c.base, c.lamDepth = sb, sd
}

// expanded is the expanded nesting of a node (20.2).
func (c *checker) expanded(n syntax.Node) int { return n.Depth() - c.lamDepth + c.base }

// bindParam binds a lambda parameter to the type its argument gives, with
// its default (12.4). given is false for an omitted argument.
func (c *checker) bindParam(p *syntax.Param, a *types.Type, given bool, fs facts) {
	t := a
	if p.Default != nil {
		d := c.synth(p.Default, fs)
		if given {
			t = c.limitAt(p.Pattern.Span(), c.mt.Join(c.mt.Nonnull(a), d))
		} else {
			t = d
		}
	}
	c.bindPattern(p.Pattern, t, p.Pattern.Span(), fs)
}

// read is the read of a field of a record by 9.2. It returns the type and
// whether the read is of an unlisted key of an open record.
//
// shown is the type a message prints for the receiver: the receiver's own
// type when it is a recursive name, so that the message names it (F17
// 12.6); else nil, and the message prints the record.
func (c *checker) readField(r *types.Record, shown *types.Type, key string, keySpan, recvSpan syntax.Span, optional, present bool) *types.Type {
	if shown == nil {
		shown = types.RecType(r)
	}
	// A field of a map pattern takes the template pattern (F19 2).
	absent := "field"
	if c.inPattern {
		absent = "pattern"
	}
	if f, ok := r.Field(key); ok {
		if !f.Optional || present {
			return f.Type
		}
		if optional {
			return types.WithNull(f.Type)
		}
		c.m(absent, ty("type", shown), keyP(key)).diag("maybe-absent", keySpan)
		return f.Type
	}
	if present && !r.Rest.IsNever() {
		return r.Rest // a fact says the key is present (9.2, 10.4)
	}
	switch {
	case r.Rest.IsAny():
		if optional {
			return types.Any
		}
		if c.dyn(recvSpan) {
			return types.Never
		}
		return types.Any
	case r.Rest.IsNever():
		c.m("", ty("type", shown), keyP(key)).diag("no-field", keySpan)
		return types.Never
	}
	if present {
		return r.Rest
	}
	if optional {
		return types.WithNull(r.Rest)
	}
	c.m(absent, ty("type", shown), keyP(key)).diag("maybe-absent", keySpan)
	return r.Rest
}

// bindPattern binds a pattern against a type (12.2). bound is the span of
// the value bound (12.3).
func (c *checker) bindPattern(p syntax.Pattern, v *types.Type, bound syntax.Span, fs facts) {
	switch p := p.(type) {
	case *syntax.NamePat:
		c.setSlot(p, v)
	case *syntax.MapPat:
		c.mapPat(p, v, bound, fs)
	case *syntax.ListPat:
		c.listPat(p, v, bound, fs)
	}
}

func (c *checker) mapPat(p *syntax.MapPat, v *types.Type, bound syntax.Span, fs facts) {
	v = c.nullable(bound, v)
	all := func(t *types.Type) {
		for _, f := range p.Fields {
			if f.Default != nil {
				c.synth(f.Default, fs)
			}
			c.setSlot(f, t)
		}
		if p.Rest != nil {
			c.setSlot(p.Rest, t)
		}
	}
	switch {
	case v.IsAny():
		if c.dyn(bound) {
			all(types.Never)
		} else {
			all(types.Any)
		}
		return
	case v.IsNever():
		all(types.Never)
		return
	case v.Kinds() != 1 || v.Record() == nil:
		c.m("pattern-map", ty("type", v)).diag("kind", bound)
		all(types.Never)
		return
	}
	r := v.Record()
	named := map[string]bool{}
	for _, f := range p.Fields {
		named[f.Key] = true
		var t *types.Type
		// A site of an unlisted key of an open record is on the field's key
		// (12.2).
		if f.Default != nil {
			rt := c.readField(r, types.Shown(v), f.Key, f.KeySpan, f.KeySpan, true, false)
			d := c.synth(f.Default, fs)
			t = c.limitAt(bound, c.mt.Join(c.mt.Nonnull(rt), d))
		} else {
			c.inPattern = true
			t = c.readField(r, types.Shown(v), f.Key, f.KeySpan, f.KeySpan, false, false)
			c.inPattern = false
		}
		c.setSlot(f, t)
	}
	if p.Rest != nil {
		c.setSlot(p.Rest, types.RecType(c.mt.Without(r, named)))
	}
}

func (c *checker) listPat(p *syntax.ListPat, v *types.Type, bound syntax.Span, fs facts) {
	v = c.nullable(bound, v)
	all := func(t *types.Type) {
		for _, e := range p.Elems {
			if e.Default != nil {
				c.synth(e.Default, fs)
			}
			c.setSlot(e.Name, t)
		}
		if p.Rest != nil {
			c.setSlot(p.Rest, t)
		}
	}
	switch {
	case v.IsAny():
		rejected := c.dyn(bound)
		// The index site on each element without a default (12.2).
		for _, e := range p.Elems {
			if e.Default == nil {
				c.site("index", e.Name.Span())
			}
		}
		if rejected {
			all(types.Never)
		} else {
			all(types.Any)
		}
		return
	case v.IsNever():
		all(types.Never)
		return
	case v.Kinds() != 1 || v.Elem() == nil:
		c.m("pattern-list", ty("type", v)).diag("kind", bound)
		all(types.Never)
		return
	}
	elem := v.Elem()
	for _, e := range p.Elems {
		if e.Default != nil {
			d := c.synth(e.Default, fs)
			c.setSlot(e.Name, c.limitAt(bound, c.mt.Join(c.mt.Nonnull(elem), d)))
			continue
		}
		c.site("index", e.Name.Span())
		c.setSlot(e.Name, elem)
	}
	if p.Rest != nil {
		c.setSlot(p.Rest, v)
	}
}

// neverEqual is the condition of never-equal (8.2, 8.4, 8.5, 11.2).
func (c *checker) neverEqual(a, b *types.Type) bool {
	return !a.IsNever() && !b.IsNever() && !c.mt.Overlap(a, b) && !a.IsExactlyNull() && !b.IsExactlyNull()
}

// rendered checks a rendered expression (7.3).
func (c *checker) rendered(n syntax.Node, t *types.Type) {
	switch {
	case c.mt.HasOpaque(t):
		c.m("rendered", ty("type", t)).diag("kind", n.Span())
	case c.mt.HasAny(t):
		c.dyn(n.Span())
	}
}

// as checks x as T and x is T (package F4 6.3).
func (c *checker) as(n *syntax.As, fs facts) *types.Type {
	s := c.synth(n.X, fs)
	t := c.res.AsTypes[n]
	is := n.Form == "is"
	result := t
	if is {
		result = types.Bool
	}
	if t == nil { // a diagnostic of 6.1
		if is {
			return types.Bool
		}
		return types.Never
	}
	constant := func(code string) {
		if c.env.Reject["constant-condition"] {
			c.diags = append(c.diags, Diag{Code: code, Span: n.Span(), Class: "constant-condition", Tmpl: "test", Params: params(ty("type", s))})
		}
	}
	switch {
	case s.IsNever():
	case c.mt.SurelyFits(s, t):
		if is {
			constant("always-truthy")
		}
	case c.mt.Disjoint(s, t):
		if is {
			constant("always-falsy")
		} else {
			c.m("", ty("found", s), ty("expected", t)).diag("never-conforms", n.Span())
		}
	default:
		if !is && c.site("value", n.Span()) {
			return types.Never
		}
	}
	return result
}

// fieldTest finds the parts of a test of a field (F5 5.2 item 1, item 3):
// p, the path q is without its last step; f, the key that step names; and
// the type of p where the test stands, when it is a union or a record that a
// test of a field narrowed.
func (c *checker) fieldTest(q syntax.Node) (p path, f string, m *types.Type, ok bool) {
	if oc, isOC := q.(*syntax.OptChain); isOC {
		q = oc.X
	}
	var x syntax.Node
	switch t := q.(type) {
	case *syntax.Member:
		f, x = t.Name, t.X
	case *syntax.Index:
		s, isS := t.Index.(*syntax.String)
		if !isS {
			return p, "", nil, false
		}
		f, x = s.Value, t.X
	default:
		return p, "", nil, false
	}
	p, ok = c.pathOf(x)
	if !ok {
		return p, "", nil, false
	}
	m = c.tyOf(x)
	if m.Record() == nil || (m.Union() == nil && !m.Tested()) {
		return p, "", nil, false
	}
	return p, f, m, true
}

// fieldFactsOk gives the facts of q == L for each string of ss, combined by
// ||: {p: H} and {p} when it held, {p: not A} for each string when it failed
// (F5 5.2).
//
// The facts of q are made once for each check of q (fieldMemo): those of
// a test inside a test, as of each operand of a run of ||, are asked for
// again by the test around it. Once they are made, the type of the
// receiver of q is no longer kept (c.ty), as no rule reads it again: a run
// of tests of a tag does not keep a union for each of them (#767).
func (c *checker) fieldFactsOk(q syntax.Node, ss []string) (t, f facts, ok bool) {
	if PlainKept {
		return c.fieldFacts0(q, ss)
	}
	if e, hit := c.fieldMemo[q]; hit && slices.Equal(e.ss, ss) {
		return e.t, e.f, e.ok
	}
	t, f, ok = c.fieldFacts0(q, ss)
	if c.fieldMemo == nil {
		c.fieldMemo = map[syntax.Node]fieldMemo{}
	}
	c.fieldMemo[q] = fieldMemo{ss: ss, t: t, f: f, ok: ok}
	if x := receiver(q); x != nil {
		if _, kept := c.ty[x]; kept {
			c.ty[x] = nil
		}
	}
	return t, f, ok
}

// fieldMemo is what fieldFactsOk gave for a node, and for which strings.
type fieldMemo struct {
	ss   []string
	t, f facts
	ok   bool
}

// receiver is the node whose type fieldTest reads for q, or nil.
func receiver(q syntax.Node) syntax.Node {
	if oc, isOC := q.(*syntax.OptChain); isOC {
		q = oc.X
	}
	switch t := q.(type) {
	case *syntax.Member:
		return t.X
	case *syntax.Index:
		if _, isS := t.Index.(*syntax.String); isS {
			return t.X
		}
	}
	return nil
}

func (c *checker) fieldFacts0(q syntax.Node, ss []string) (t, f facts, ok bool) {
	p, key, m, ok := c.fieldTest(q)
	if !ok {
		return nil, nil, false
	}
	h, a := c.mt.HitAll(m, key, ss)
	if !h.IsNever() { // item 6: no fact with no variant
		t = mkFacts(fact{p: p, kind: factConforms, t: h, field: true}, nn(p))
	}
	if !a.IsNever() {
		f = mkFacts(fact{p: p, kind: factNotConforms, t: a, field: true})
	}
	return t, f, true
}

func (c *checker) fieldFacts(q syntax.Node, ss []string) (t, f facts) {
	t, f, _ = c.fieldFactsOk(q, ss)
	return t, f
}
