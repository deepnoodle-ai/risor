// Package check is the Core type checker of spec/core/05-types.md, sections
// 4 to 21. It takes a parsed program, the result of the static rules
// (internal/static, section 22) and the types of an environment, and gives
// the program's type, its sites and the diagnostics of the type rules.
package check

import (
	"sort"
	"strconv"

	"github.com/deepnoodle-ai/risor/go/v3/internal/library"
	"github.com/deepnoodle-ai/risor/go/v3/internal/messages"
	"github.com/deepnoodle-ai/risor/go/v3/internal/static"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
	"github.com/deepnoodle-ai/risor/go/v3/internal/typetext"
)

// ExpectKind is the kind of an expected result (03-host.md 3.2.3).
type ExpectKind uint8

// The kinds of expected result.
const (
	ExpectNone ExpectKind = iota
	ExpectType
	ExpectCondition
)

// Expect is the expected result of a check. Entries maps entry point names
// to their expected result types (package F16 slice D2, 12.3).
type Expect struct {
	Kind    ExpectKind
	Type    *types.Type
	Entries map[string]*types.Type
}

// Env is what the type rules read from an environment.
type Env struct {
	// VarTypes are the declared types of the variables, by the index of
	// static.Names.Vars.
	VarTypes []*types.Type
	// Hosts are the host functions' signatures, by full name.
	Hosts map[string]*types.Sig
	// Methods are the opaque types' methods, by type name then method name.
	Methods map[string]map[string]*types.Sig
	// Reject is the set of rejected check classes.
	Reject map[string]bool
	// Removed is the set of removed library entries, by the names of
	// 03-host.md 3.3.1 (len, string.repeat).
	Removed map[string]bool
	// Library are the library functions the environment has, by full
	// name, for the lookup of package F19 (f19-author-feedback.md 3.4).
	Library map[string]*library.Entry
	// Facts are the host facts someNotNull of package F14, each the
	// indexes of its members in VarTypes.
	Facts [][]int
	// Caps are a host's lower limits of variants and map merges
	// (03-host.md 3.6.1, 05-types.md 20.9), or nil for the defaults.
	Caps *Caps
}

// Caps are the limits of variants and map merges a check applies: each from
// 1 to types.MaxVariants, and from 0 to MaxMerges.
type Caps struct {
	Variants int
	Merges   int
}

// variants is the limit of variants of the Unite of facts (F5 2.6 item 5).
func (e *Env) variants() int {
	if e == nil || e.Caps == nil {
		return types.MaxVariants
	}
	return e.Caps.Variants
}

// merges is the limit of map merges of one map literal (20.9).
func (e *Env) merges() int {
	if e == nil || e.Caps == nil {
		return MaxMerges
	}
	return e.Caps.Merges
}

// Diag is one diagnostic of the type rules.
type Diag struct {
	Code  string
	Span  syntax.Span
	Class string
	// Tmpl and Params are the message's template and parameters (package
	// F8 3.5). The text of the span is added where the message is built.
	Tmpl   string
	Params []messages.Param
}

// pending is the template and parameters of the next diagnostic.
type pending struct {
	tmpl   string
	params []messages.Param
}

// m names the template and parameters of the next diagnostic.
func (c *checker) m(tmpl string, ps ...messages.Param) *checker {
	c.pend = pending{tmpl, ps}
	return c
}

// named names the call of the next value or host site.
func (c *checker) named(n syntax.Node) *checker {
	c.siteNode = n
	return c
}

// mustFitM is mustFit with the message of its failure, built only when it
// fails: the template names the parameters, w is the operator of in-left
// or the call of body.
func (c *checker) mustFitM(sp syntax.Span, t, want *types.Type, code, tmpl, w string) bool {
	ok, used := c.mt.Fits(t, want)
	if !ok {
		switch tmpl {
		case "in-left":
			c.m(tmpl, word("op", w), ty("type", t))
		case "body":
			c.m(tmpl, word("name", w), ty("found", t), ty("expected", want))
		default:
			c.m(tmpl, ty("type", t))
		}
		c.diag(code, sp)
		return false
	}
	if used {
		c.dyn(sp)
	}
	return true
}

// callName is the name of a call as a message gives it: a namespaced
// function by its full name, a method by its name.
func (c *checker) callName(n syntax.Node) string {
	switch n := n.(type) {
	case *syntax.Call:
		if n.Namespace != "" {
			return n.Namespace + "." + n.Name
		}
		return n.Name
	case *syntax.MethodCall:
		if id, ok := n.X.(*syntax.Ident); ok && c.res.Calls[n] != nil {
			return id.Name + "." + n.Name
		}
		return n.Name
	}
	return ""
}

func useTmpl(uses int) string {
	if uses > MaxUses {
		return "bodies"
	}
	return "nesting"
}

func limitTmpl(t *types.Type) string {
	if types.Size(t) > types.MaxSize {
		return "size"
	}
	return "depth"
}

func boundTmpl(b string) string {
	if b == "ordered" {
		return "ordered"
	}
	return "number"
}

func opWord(op string) string {
	if op == "not-in" {
		return "not in"
	}
	return op
}

func params(ps ...messages.Param) []messages.Param { return ps }

// ty is a parameter of kind type. The message cuts it at 64 code points, so
// only the start of a large type is printed (types.CutText).
func ty(name string, t *types.Type) messages.Param { return messages.Word(name, types.CutText(t)) }
func word(name, w string) messages.Param           { return messages.Word(name, w) }
func keyP(k string) messages.Param                 { return messages.Val("key", k) }
func num(name string, n int) messages.Param        { return messages.Word(name, strconv.Itoa(n)) }

// Site is one site (18.3).
type Site struct {
	Class string
	Span  syntax.Span
}

// Result is the outcome of a check (6.1).
type Result struct {
	Type  *types.Type
	Sites []Site
	Diags []Diag
	// Dynamic holds the span of every node at a dynamic site: a node with a
	// dynamic site, or one whose operand, receiver, index or argument has
	// one (18.3). The class of a run failure in a checked run uses it.
	Dynamic map[syntax.Span]bool
	// Host holds the span of every call with a host site, dropped or not:
	// a function-error there has the class host, elsewhere environment
	// (18.5).
	Host map[syntax.Span]bool
	// Value holds the span of every node with a value site, dropped or not:
	// a not-conforming there has the class value (F4 6.6).
	Value map[syntax.Span]bool
	// EntryTypes holds the checked result type of each valid exported entry
	// point, by name (package F16 slice D2, 12.6).
	EntryTypes map[string]*types.Type
	// Stopped is the template of check-limit, deadline or cancelled, when
	// the check passed its deadline or was cancelled (20.8); else "". Diags
	// is then that diagnostic alone, and the types are those found so far.
	Stopped string
}

// MaxUses is the most lambda body checks of 20.3; MaxText is the most code
// points of lambda text those checks and the second checks of the seed rule
// may check (20.3, the lambda text); MaxNesting is the expanded nesting of
// 20.2.
const (
	MaxUses    = 1000
	MaxText    = 4194304
	MaxNesting = 100
)

// path is a path of 10.3: a binding and field keys. root is a slot of a
// value binding, or -1 - i for environment variable i.
type path struct {
	root int
	keys []string
}

func (p path) equal(q path) bool {
	if p.root != q.root || len(p.keys) != len(q.keys) {
		return false
	}
	for i := range p.keys {
		if p.keys[i] != q.keys[i] {
			return false
		}
	}
	return true
}

// factKind is the kind of a fact: not null (10.4), or the two of package F4
// 6.4.
type factKind uint8

const (
	factNonnull factKind = iota
	factConforms
	factNotConforms
	// factNull is null(p) of package F14 4.1, about a member path.
	factNull
)

// fact is one fact about a path.
type fact struct {
	p    path
	kind factKind
	t    *types.Type // for the two facts of F4; see typ
	// unite is set, and t nil, for a conforms fact of T(d || e) whose type
	// is the Unite of two types with no reference (F4 6.4 item 4): made
	// when a rule first reads it, so a long chain of || that no read
	// narrows by unites nothing.
	unite *lazyUnite
	// field is set for a fact of a test of a field (F5 5.2, 5.3).
	field bool
}

// typ is the type of a fact of F4.
func (f fact) typ() *types.Type {
	if f.unite != nil {
		return f.unite.force()
	}
	return f.t
}

// lazyUnite is the Unite of the types of two facts, made once, when first
// read. Both types have no reference at any depth, so the Unite enters no
// pair (F17 12.5) and cannot pass its bound: the fact is there whether or
// not its type is made, and the type is the same whenever it is made.
type lazyUnite struct {
	a, b  fact
	t     *types.Type
	m     *types.Meter // the meter of the check that made it
	bound int          // a bound on its variants, at most MaxVariants
}

// bound is a bound on the variants of the map alternative of a fact's type,
// read without making a lazy Unite (F5 5.4 item 4).
func (f fact) bound() int {
	if f.unite != nil {
		return f.unite.bound
	}
	return types.UniteBound(f.t, types.Never)
}

func (u *lazyUnite) force() *types.Type {
	if u.t == nil {
		u.t = u.m.Unite(u.a.typ(), u.b.typ())
		u.a, u.b = fact{}, fact{}
	}
	return u.t
}

// plainType reports whether a fact's type has no reference at any depth: a
// Unite of the type, made later, is the same as one made now.
func (f fact) plainType() bool {
	return f.unite != nil || !types.HasDeepRefs(f.t)
}

func nn(p path) fact { return fact{p: p} }

// same reports whether two facts are one fact, for the ∩ of 10.5: about one
// type by F17 12.5 item 10, which makes no computation of pairs, and agreeing
// on whether they came from a test of a field (F4 6.4 item 3, R435).
func (a fact) same(m *types.Meter, b fact) bool {
	return a.kind == b.kind && a.p.equal(b.p) && (a.kind == factNonnull || a.kind == factNull || (a.field == b.field && m.OneFactType(a.typ(), b.typ())))
}

// lamInfo is where a const-bound lambda was written. once marks a lambda
// checked once, where it is written, and result is then its result type
// (F16 3.4).
type lamInfo struct {
	facts    facts
	base     int
	lamDepth int
	maxRel   int
	once     bool
	result   *types.Type
}

type checker struct {
	// mt tests the check deadline and the cancellation signal (20.8): at
	// each node, and in each operation on types. Nil when the check has
	// neither.
	mt *types.Meter
	// stopped is the template of check-limit when mt ended the check.
	stopped string
	// memos bounds the memos of apply the check keeps.
	memos memoRing
	// litTypes is the type of each string literal text met, made once.
	litTypes map[string]*types.Type
	// factSizes are the numbers of distinct members of the host facts, for
	// someNotNull; made when first read.
	factSizes []int
	// inPattern is set while a field of a map pattern with no default is
	// read (F19 2).
	inPattern bool
	curCall   syntax.Node
	pend      pending
	siteNode  syntax.Node
	env       *Env
	res       *static.Result
	diags     []Diag
	sites     []Site
	slots     []*types.Type
	// ty holds the type of each node a rule reads back once its check is
	// done (keepTypes); findUses enters those nodes, and setTy records the
	// type only of a node entered. The type of any other node is dropped
	// once its parent has it, so a check does not keep the type of each
	// node it met: each narrowed type of a name read in many tests would
	// stay to the end of the check (#767).
	ty         map[syntax.Node]*types.Type
	fieldMemo  map[syntax.Node]fieldMemo // fieldFactsOk
	lambdas    map[*syntax.Lambda]*lamInfo
	used       map[*syntax.Lambda]bool
	uses       int
	text       int // code points of lambda text checked (20.3)
	base       int // expanded nesting at depth lamDepth (20.2)
	lamDepth   int
	drop       int // > 0 while sites are dropped (14.1, 13.9)
	dynSites   map[syntax.Span]bool
	hostSites  map[syntax.Span]bool
	valueSites map[syntax.Span]bool
	// firstTy and firstSlots are the types of the first check that reached
	// each node and bound each slot, for the assist stage (F12 3.12: a
	// lambda checked more than once takes the first check). They are nil,
	// and cost nothing, in an ordinary check.
	firstTy    map[syntax.Node]*types.Type
	firstSlots []*types.Type
	// entryExp and entryTypes are the per-entry expected results and checked
	// result types of package F16 slice D2 (12.3, 12.6).
	entryExp   map[string]*types.Type
	entryTypes map[string]*types.Type
}

// setTy records the type of node n in the check under way, and, when the
// assist stage asked, the first type it was given.
func (c *checker) setTy(n syntax.Node, t *types.Type) {
	if _, keep := c.ty[n]; keep || PlainKept {
		c.ty[n] = t
	}
	if c.firstTy != nil {
		if _, ok := c.firstTy[n]; !ok {
			c.firstTy[n] = t
		}
	}
}

// Check runs the type rules on a program whose names res resolved. m tests
// the check deadline and the cancellation signal (20.8); it may be nil.
func Check(prog *syntax.Program, res *static.Result, env *Env, exp Expect, m *types.Meter) *Result {
	var c checker
	t := c.run(prog, res, env, exp, false, m)
	if AfterRun != nil {
		AfterRun(m)
	}
	return c.result(prog, t)
}

// AfterRun, when set, is called when the rules of a check have been
// applied and before its result is assembled, with the check's meter: a
// test stops the check there.
var AfterRun func(*types.Meter)

// run is the one path of a check, for Check and CheckTypes: it applies
// the rules, leaves what it recorded in c, and gives the program's type.
// The caller owns c, so that an ordinary check keeps it off the heap.
//
// With first, it also records the types of the first check of each node
// and slot (firstTy, firstSlots).
func (c *checker) run(prog *syntax.Program, res *static.Result, env *Env, exp Expect, first bool, m *types.Meter) (out *types.Type) {
	*c = checker{
		mt:  m,
		env: env, res: res,
		slots:      make([]*types.Type, res.NSlots),
		ty:         map[syntax.Node]*types.Type{},
		lambdas:    map[*syntax.Lambda]*lamInfo{},
		used:       map[*syntax.Lambda]bool{},
		dynSites:   map[syntax.Span]bool{},
		hostSites:  map[syntax.Span]bool{},
		valueSites: map[syntax.Span]bool{},
		entryExp:   exp.Entries,
		entryTypes: map[string]*types.Type{},
	}
	for i := range c.slots {
		c.slots[i] = types.Never
	}
	if first {
		c.firstTy = map[syntax.Node]*types.Type{}
		c.firstSlots = make([]*types.Type, res.NSlots)
	}
	// F17 12.5: a computation past the pair bound ends the check. Its one
	// diagnostic is check-limit, on the innermost node in progress. The
	// lambda text of 20.3 ends it the same way, on the use or the lambda
	// argument whose check passed the limit. A check past its deadline, or
	// cancelled, ends with check-limit and no span (20.8).
	defer func() {
		if r := recover(); r != nil {
			c.diags = nil
			switch ps := r.(type) {
			case stopCheck:
				c.m(ps.tmpl).diag("check-limit", ps.sp)
			case *types.Stopped:
				c.stopped = ps.Tmpl
				// No span: Result.Stopped marks it (20.8 item 4).
				c.diags = []Diag{{Code: "check-limit", Tmpl: ps.Tmpl}}
			default:
				panic(r)
			}
			out = types.Never
		}
	}()
	// The first test is before any work: a deadline of zero, or a signal
	// cancelled before the check, ends it here (20.8 item 5).
	c.mt.Tick()
	c.findUses(prog)
	var fs facts
	for _, k := range prog.Consts {
		c.constLine(k, fs)
	}
	if prog.Result == nil {
		return types.Never
	}
	t := c.synth(prog.Result, fs)
	func() {
		defer c.catchPairs(prog.Result)
		switch exp.Kind {
		case ExpectType:
			c.fitForm(prog.Result, t, exp.Type, formResult)
		case ExpectCondition:
			c.tested(prog.Result, t)
		}
	}()
	return t
}

// result assembles the result of the check. A stop while it is assembled
// ends the check as a stop before does (20.8 item 4): the loops over the
// diagnostics, the sites and the nodes test the meter, and so does the end,
// so a result is given only when no stop came before it was whole.
func (c *checker) result(prog *syntax.Program, t *types.Type) *Result {
	if c.stopped == "" {
		var r *Result
		func() {
			defer func() {
				if x := recover(); x != nil {
					ps, ok := x.(*types.Stopped)
					if !ok {
						panic(x)
					}
					c.stopped = ps.Tmpl
					c.diags = []Diag{{Code: "check-limit", Tmpl: ps.Tmpl}}
					t = types.Never
				}
			}()
			r = c.assemble(prog, t)
			c.mt.Tick()
		}()
		if c.stopped == "" {
			return r
		}
	}
	// The check ended: its one diagnostic is check-limit (20.8 item 4).
	return &Result{Type: t, Diags: c.diags, Stopped: c.stopped, Dynamic: map[syntax.Span]bool{},
		Host: c.hostSites, Value: c.valueSites, EntryTypes: c.entryTypes}
}

func (c *checker) assemble(prog *syntax.Program, t *types.Type) *Result {
	r := &Result{Type: t, Dynamic: c.covered(prog), Host: c.hostSites, Value: c.valueSites, EntryTypes: c.entryTypes}
	type dk struct {
		code, class string
		sp          syntax.Span
	}
	seen := map[dk]bool{}
	for i, d := range c.diags {
		if i&1023 == 0 {
			c.mt.Tick()
		}
		if k := (dk{d.Code, d.Class, d.Span}); !seen[k] {
			seen[k] = true
			r.Diags = append(r.Diags, d)
		}
	}
	sort.Slice(r.Diags, func(i, j int) bool {
		c.mt.Tick()
		a, b := r.Diags[i], r.Diags[j]
		if a.Span != b.Span {
			if a.Span.Start != b.Span.Start {
				return a.Span.Start < b.Span.Start
			}
			return a.Span.End < b.Span.End
		}
		return a.Code < b.Code
	})
	// The sites in order, each once: two equal sites are adjacent once
	// sorted, so no set of them is kept.
	if len(c.sites) > 0 {
		r.Sites = append(make([]Site, 0, len(c.sites)), c.sites...)
		sort.Slice(r.Sites, func(i, j int) bool {
			c.mt.Tick()
			a, b := r.Sites[i], r.Sites[j]
			if a.Span != b.Span {
				if a.Span.Start != b.Span.Start {
					return a.Span.Start < b.Span.Start
				}
				return a.Span.End < b.Span.End
			}
			return a.Class < b.Class
		})
		n := 1
		for i, s := range r.Sites[1:] {
			if i&1023 == 0 {
				c.mt.Tick()
			}
			if s != r.Sites[n-1] {
				r.Sites[n] = s
				n++
			}
		}
		r.Sites = r.Sites[:n]
	}
	return r
}

func (c *checker) diag(code string, sp syntax.Span) {
	c.diags = append(c.diags, Diag{Code: code, Span: sp, Tmpl: c.pend.tmpl, Params: c.pend.params})
	c.pend = pending{}
}

// site records a site (18.3), or its diagnostic when the class is rejected
// (17). It reports whether the class is rejected.
func (c *checker) site(class string, sp syntax.Span) bool {
	named := c.siteNode
	c.siteNode = nil
	switch class {
	case "dynamic":
		c.dynSites[sp] = true
	case "host":
		c.hostSites[sp] = true
	case "value":
		c.valueSites[sp] = true
	}
	if c.drop > 0 {
		return false
	}
	if c.env.Reject[class] {
		code, tmpl := "may-fail", class
		var ps []messages.Param
		if class == "dynamic" {
			code, tmpl = "unchecked", ""
		}
		if class == "value" || class == "host" {
			name := c.callName(named)
			ps = []messages.Param{word("name", name)}
			if name == "" {
				tmpl = "test"
			}
		}
		c.diags = append(c.diags, Diag{Code: code, Span: sp, Class: class, Tmpl: tmpl, Params: ps})
		return true
	}
	c.sites = append(c.sites, Site{Class: class, Span: sp})
	return false
}

// dyn records a dynamic site. It reports whether the class is rejected, in
// which case the node takes the type never (17).
func (c *checker) dyn(sp syntax.Span) bool { return c.site("dynamic", sp) }

// tested checks a tested position (10.2).
func (c *checker) tested(n syntax.Node, t *types.Type) {
	if !c.env.Reject["constant-condition"] || t.IsAny() || t.IsNever() {
		return
	}
	switch {
	case c.mt.Falsy(t).IsNever():
		c.diags = append(c.diags, Diag{Code: "always-truthy", Span: n.Span(), Class: "constant-condition", Params: []messages.Param{ty("type", t)}})
	case c.mt.Truthy(t).IsNever():
		c.diags = append(c.diags, Diag{Code: "always-falsy", Span: n.Span(), Class: "constant-condition", Params: []messages.Param{ty("type", t)}})
	}
}

// mustFit is "e must fit T" of 1.3. It reports whether e fits.
func (c *checker) mustFit(sp syntax.Span, t, want *types.Type, code string) bool {
	pend := c.pend
	c.pend = pending{}
	ok, used := c.mt.Fits(t, want)
	if !ok {
		c.pend = pend
		c.diag(code, sp)
		return false
	}
	if used {
		c.dyn(sp)
	}
	return true
}

// nullable applies "an operand may be null" (1.3).
func (c *checker) nullable(sp syntax.Span, t *types.Type) *types.Type {
	if t.HasNull() && !t.IsAny() {
		c.m("", ty("type", t)).diag("maybe-null", sp)
		return c.mt.Nonnull(t)
	}
	return t
}

func (c *checker) setSlot(key any, t *types.Type) {
	if s, ok := c.res.Slots[key]; ok && s >= 0 {
		c.slots[s] = t
		if c.firstSlots != nil && c.firstSlots[s] == nil {
			c.firstSlots[s] = t
		}

	}
}

// findUses marks each const-bound lambda that a call or an argument names
// (13.9).
func (c *checker) findUses(prog *syntax.Program) {
	// A reference of a lambda to its own name is no use (13.9).
	i := 0
	for n, callee := range c.res.Calls {
		if i++; i&1023 == 0 {
			c.mt.Tick()
		}
		if callee.Kind == static.Lambda && !c.res.SelfRefs[n] {
			c.used[callee.Lambda] = true
		}
	}
	// Only a name given as an argument is a use; a read of the name as a
	// value is not-a-value and no use (13.9).
	mark := func(args []syntax.Node) {
		for _, a := range args {
			if id, ok := a.(*syntax.Ident); ok && !c.res.SelfRefs[id] {
				if b := c.res.Idents[id]; b != nil && b.Kind == static.ConstLambda {
					c.used[b.Lambda] = true
				}
			}
		}
	}
	syntax.Walk(prog, func(n syntax.Node) bool {
		c.mt.Tick()
		switch n := n.(type) {
		case *syntax.Call:
			mark(n.Args)
		case *syntax.MethodCall:
			mark(n.Args)
		}
		c.keepTypes(n)
		return true
	})
}

// keepTypes enters in c.ty the children of n whose types a rule reads back
// once their checks are done (c.ty): the parts of a form that fitForm and
// the fits of a map literal read (15.1), and the receiver of a read of a
// field, which fieldTest reads (F5 5.2).
func (c *checker) keepTypes(n syntax.Node) {
	keep := func(n syntax.Node) {
		if n != nil {
			c.ty[n] = nil
		}
	}
	switch n := n.(type) {
	case *syntax.List:
		for _, it := range n.Items {
			keep(it)
		}
	case *syntax.Map:
		for _, en := range n.Entries {
			switch en := en.(type) {
			case *syntax.Entry:
				keep(en.Value)
			case *syntax.Spread:
				keep(en)
			}
		}
	case *syntax.Cond:
		keep(n.Then)
		keep(n.Else)
	case *syntax.Match:
		for _, a := range n.Arms {
			keep(a.Result)
		}
	case *syntax.Block:
		keep(n.Result)
	case *syntax.Member:
		keep(n.X)
	case *syntax.Index:
		keep(n.X)
	}
}

// tyOf is the type recorded for n, or never when none is. n must be a node
// keepTypes entered.
func (c *checker) tyOf(n syntax.Node) *types.Type {
	t, kept := c.ty[n]
	if VerifyKept && !kept {
		panic("check: the type of a node not kept is read")
	}
	if t == nil {
		return types.Never
	}
	return t
}

// VerifyKept makes a read of the type of a node that keepTypes did not
// enter a panic. The tests of the module set it.
var VerifyKept bool

// PlainKept turns off what keeps the checker from holding the type of
// each node (keepTypes, fieldMemo), for the test that compares it with
// the plain rule: the type of every node is kept, and the facts of a test
// of a field are made again at each ask.
var PlainKept bool

// errorType is the type of the name of catch (err) (14.2).
var errorType = func() *types.Type {
	var codes []string
	for _, code := range messages.Codes() {
		if e, ok := messages.Lookup(code); ok && e.Phase == "run" && messages.Caught(code) {
			codes = append(codes, code)
		}
	}
	return types.Rec([]types.Field{
		{Key: "code", Type: types.Lit(codes...)},
		{Key: "data", Type: types.Any},
		{Key: "message", Type: types.String},
		{Key: "path", Type: types.WithNull(types.List(types.Join(types.Int, types.String)))},
	}, nil)
}()

var libSigs = map[*library.Entry]*types.Sig{}

// LibSig is the signature of a library entry, with its receiver.
func LibSig(e *library.Entry) *types.Sig {
	if s, ok := libSigs[e]; ok {
		return s
	}
	var recv *typetext.Alt
	if e.Receiver != "" {
		r, err := typetext.ParseRecv(e.Receiver)
		if err != nil {
			panic(err)
		}
		recv = r
	}
	s, err := types.FromSig(recv, e.Sig, nil)
	if err != nil {
		panic("check: library " + e.Name + ": " + err.Error())
	}
	libSigs[e] = s
	return s
}

func init() {
	for _, e := range library.AllEntries {
		LibSig(e)
	}
}

// covered computes Result.Dynamic: each node with a dynamic site, and each
// node whose operand, receiver, index or argument has one (18.3). For a
// const line, the site on its value covers its pattern.
func (c *checker) covered(prog *syntax.Program) map[syntax.Span]bool {
	out := map[syntax.Span]bool{}
	i := 0
	for sp := range c.dynSites {
		if i++; i&1023 == 0 {
			c.mt.Tick()
		}
		out[sp] = true
	}
	syntax.Walk(prog, func(n syntax.Node) bool {
		c.mt.Tick()
		var kids []syntax.Node
		switch n := n.(type) {
		case *syntax.Const:
			if c.dynSites[n.Value.Span()] {
				out[n.Pattern.Span()] = true
				// A field's or an element's failure is a failure of the
				// pattern on the value bound (18.3).
				switch p := n.Pattern.(type) {
				case *syntax.MapPat:
					for _, f := range p.Fields {
						out[f.Span] = true
					}
				case *syntax.ListPat:
					for _, e := range p.Elems {
						out[e.Span] = true
					}
				}
			}
			return true
		case *syntax.Call, *syntax.MethodCall:
			// A callback's result, key or value: at a site on the body of a
			// lambda that is an argument, or that an argument names (18.3).
			var args []syntax.Node
			if call, ok := n.(*syntax.Call); ok {
				args = call.Args
			} else {
				args = n.(*syntax.MethodCall).Args
			}
			for _, a := range args {
				if l, _ := c.lambdaArg(a); l != nil && c.dynSites[l.Body.Span()] {
					out[n.Span()] = true
				}
			}
			kids = syntax.Children(n)
		case *syntax.MapPat:
			// A field's failure is at a site on its key, or on the value
			// bound, which for a parameter is the pattern itself (12.3,
			// 18.3).
			whole := c.dynSites[n.Span()]
			for _, f := range n.Fields {
				if whole || c.dynSites[f.KeySpan] {
					out[f.Span] = true
				}
			}
		case *syntax.Each:
			// The receiver of a step of a projection is the chain up to the
			// step before it, at that step's span, or x for the first star
			// (f07-queries.md 2.4 item 2, 5.3 item 2).
			var recv syntax.Span
			if n.X != nil {
				recv = n.X.Span()
				if c.dynSites[recv] {
					out[n.StarSpan] = true
				}
			}
			recv = n.StarSpan
			for _, rd := range n.Reads {
				if nx, ok := rd.(*syntax.Each); ok {
					if c.dynSites[recv] {
						out[nx.StarSpan] = true
					}
					break
				}
				if c.dynSites[recv] {
					out[rd.Span()] = true
				}
				recv = rd.Span()
			}
			kids = syntax.Children(n)
		case *syntax.Lambda, *syntax.Block, *syntax.Program, *syntax.Try, *syntax.Match, *syntax.Cond:
			return true
		default:
			kids = syntax.Children(n)
		}
		for _, k := range kids {
			if c.dynSites[k.Span()] {
				out[n.Span()] = true
			}
		}
		return true
	})
	return out
}
