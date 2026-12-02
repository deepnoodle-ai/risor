package eval

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"sync"
	"time"

	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/messages"
	"github.com/deepnoodle-ai/risor/go/v3/internal/static"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

type code func(r *run) any

// Method is a method an opaque type declares.
type Method struct {
	Name     string
	Min, Max int // Max is -1 with a rest parameter
	Impl     HostFunc
}

// Config is what a compile needs from the environment.
type Config struct {
	Names    *static.Names
	Hosts    []HostFunc // by static.Func.Index
	VarNames []string   // by variable index
	// Methods maps an opaque type name to its methods by name.
	Methods map[string]map[string]*Method
	Limits  Limits
	// Removed is the set of removed library entries (03-host.md 3.3.1): a
	// removed method is absent from the run, as a name no entry has.
	Removed map[string]bool
	// GoTypes are the Go types behind the variables declared from Go
	// types, by name, for the typed layer (package F11). Nil turns it off.
	GoTypes map[string]reflect.Type
	// Entry compiles the program as an entry of a REPL session (package F12
	// 5 item 6). Its first len(Held) top-level const lines are the lines
	// the session holds: they bind the values Held gives, by the slots of
	// their patterns, and are not run, so they charge nothing. RunEntry
	// then gives the values of every top-level const line.
	Entry bool
	Held  [][]any
}

// Program is a compiled program. It does not change, and several runs may
// use it at once.
type Program struct {
	cfg        *Config
	file       *syntax.File
	whole      syntax.Span // the program's span: a limit diagnostic's (run.go)
	root       code
	hasResult  bool
	entries    map[string]*entryPoint
	top        int     // the number of values of the program's frame (frames.go)
	nvars      int     // the variables the program reads, numbered densely
	constSlots [][]int // for Entry: the indexes in the program's frame of each top-level const line
	pool       sync.Pool
	// TypedPlans counts the reads the typed layer planned (package F11).
	TypedPlans int
}

type lambdaCode struct {
	params  []paramCode
	body    code
	nparams int
	// size is the number of values of the lambda's frame (frames.go).
	size int
	// simple holds the index in the frame of each parameter (-1 for none)
	// when every parameter is a name without a default; then a bind is one
	// store.
	simple []int
	// ref is set when the typed layer may give the lambda's element
	// parameter by reference: every use of it is a planned field read
	// (typed.go, package F11).
	ref *refInfo
}

type paramCode func(r *run, v any, present bool)

type binder func(r *run, v any)

// invoke calls the lambda with its own frame, linked to frame up, where the
// lambda was written (frames.go).
func (l *lambdaCode) invoke(r *run, up int, args []any) any {
	fp, base := r.enter(up, l.size)
	for i := 0; i < l.nparams; i++ {
		if i < len(args) {
			l.bind(r, i, args[i], true)
		} else {
			l.bind(r, i, nil, false)
		}
	}
	v := l.body(r)
	r.leave(fp, base)
	return v
}

// bind binds parameter i, in the current frame, which is the lambda's.
func (l *lambdaCode) bind(r *run, i int, v any, present bool) {
	if l.simple == nil {
		l.bindSlow(r, i, v, present)
		return
	}
	if s := l.simple[i]; s >= 0 {
		r.vals[r.base+s] = v
	}
}

//go:noinline
func (l *lambdaCode) bindSlow(r *run, i int, v any, present bool) { l.params[i](r, v, present) }

type compiler struct {
	cfg      *Config
	res      *static.Result
	lambdas  map[*syntax.Lambda]*lambdaCode
	lamDepth int
	// ly places each name in a frame; level is the level of the frame of
	// the code being compiled, 0 for the program's (frames.go).
	ly    *layout
	level int
	vars  map[int]int // variable index to the program's dense index
	// goSlots are the Go types of the lambda parameters the typed layer
	// knows, while their lambda's body is compiled (typed.go).
	goSlots map[int]reflect.Type
	// slotUses counts the planned reads compiled on a typed parameter.
	slotUses map[int]int
	plans    int
}

// Compile compiles a program whose static rules found nothing.
func Compile(prog *syntax.Program, file *syntax.File, res *static.Result, cfg *Config) (p *Program, err error) {
	c := &compiler{cfg: cfg, res: res, lambdas: map[*syntax.Lambda]*lambdaCode{}, vars: map[int]int{},
		goSlots: map[int]reflect.Type{}, slotUses: map[int]int{}, ly: newLayout(prog, res)}
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("compile: %v", x)
		}
	}()
	var root code
	var constSlots [][]int
	var hasResult bool
	var entries map[string]*entryPoint
	if cfg.Entry {
		root, constSlots, hasResult = c.entry(prog.Consts, prog.Result)
	} else {
		root, hasResult, entries = c.compileTop(prog)
	}
	return &Program{cfg: cfg, file: file, whole: prog.Span(), root: root, hasResult: hasResult, entries: entries, top: c.ly.top, nvars: len(c.vars), constSlots: constSlots, TypedPlans: c.plans}, nil
}

// Run runs the program. It returns the value or one run diagnostic, and the
// usage in both cases.
func (p *Program) Run(ctx context.Context, vars Vars) (result any, usage Usage, d *diag.Diagnostic) {
	if !p.hasResult {
		return nil, Usage{}, &diag.Diagnostic{Phase: diag.PhaseDeclare, Code: diag.CodeNoResult,
			Message: "the program has no result expression"}
	}
	result, usage, _, d = p.RunEntry(ctx, vars)
	return result, usage, d
}

// RunEntry runs the program as Run does. For a program compiled as an
// entry (Config.Entry) that succeeds, it also gives the values of each
// top-level const line, by the slots of its pattern; when the entry has no
// result expression, it still runs its new const lines and gives a nil value.
func (p *Program) RunEntry(ctx context.Context, vars Vars) (result any, usage Usage, held [][]any, d *diag.Diagnostic) {
	if !p.hasResult && !p.cfg.Entry {
		return nil, Usage{}, nil, &diag.Diagnostic{Phase: diag.PhaseDeclare, Code: diag.CodeNoResult,
			Message: "the program has no result expression"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r := p.getRun()
	r.ctx, r.vars = ctx, vars
	if p.cfg.Entry && len(p.cfg.Held) > 0 {
		r.hasDeepPtr = true
	}
	if t := p.cfg.Limits.Timeout; t > 0 {
		r.deadline = time.Now().Add(t)
	}
	v, f := r.protectAll(p.root)
	usage = Usage{Steps: r.steps, Allocated: r.units}
	var trace []diag.TraceEntry
	if f != nil {
		if f.hasData && r.hasDeepPtr {
			f.data = value.UnwrapDeep(f.data)
		}
		trace = r.trace(p.file)
	} else {
		if p.cfg.Entry {
			held = make([][]any, len(p.constSlots))
			for i, slots := range p.constSlots {
				held[i] = make([]any, len(slots))
				for j, s := range slots {
					held[i][j] = r.vals[s]
				}
			}
		}
		if r.hasDeepPtr {
			v = value.UnwrapDeep(v)
		}
	}
	p.putRun(r)
	if f != nil {
		dd := f.diagnostic(p.file, p.whole)
		dd.Trace = trace
		return nil, usage, nil, &dd
	}
	return v, usage, held, nil
}

// getRun gives a run state from the program's pool, or a new one. A run
// state is used by one run at a time; the pool makes a program that runs
// many times allocate no state per run.
func (p *Program) getRun() *run {
	if x, ok := p.pool.Get().(*run); ok {
		return x
	}
	lim := p.cfg.Limits
	r := &run{
		prog:     p,
		vals:     make([]any, p.top, max(p.top, 64)),
		frames:   []frameRec{{base: 0, up: -1}},
		varVals:  make([]any, p.nvars),
		varSeen:  make([]bool, p.nvars),
		maxSteps: lim.Steps, maxUnits: lim.Alloc, maxDepth: lim.Depth,
		unitEdge: lim.Alloc,
	}
	if lim.Alloc < 0 {
		r.unitEdge = math.MaxInt64
	}
	r.setStepEdge()
	return r
}

// putRun clears a run state of the run's values and returns it to the pool.
// The clearing is bounded by the program's size and the depth limit, not by
// host data.
func (p *Program) putRun(r *run) {
	r.ctx, r.vars, r.pending = nil, nil, nil
	// A failure leaves the frames of the calls it ended on the stack.
	clear(r.vals)
	r.vals = r.vals[:p.top]
	r.frames = r.frames[:1]
	r.fp, r.base = 0, 0
	clear(r.varVals)
	clear(r.varSeen)
	clear(r.args[:cap(r.args)])
	r.args = r.args[:0]
	for _, c := range r.lcs {
		*c = libCall{}
	}
	r.lcTop = 0
	r.fe = fenv{} // it holds the last call's elements or keys
	r.strs = nil
	r.hasDeepPtr = false
	r.steps, r.units, r.depth, r.walk = 0, 0, 0, 0
	r.deadline = time.Time{}
	r.setStepEdge()
	p.pool.Put(r)
}

// protectAll is protect that also turns a Go panic into internal-error.
func (r *run) protectAll(c code) (v any, f *failure) {
	defer func() {
		if x := recover(); x != nil {
			if ff, ok := x.(*failure); ok {
				f = ff
				return
			}
			f = internalError(x)
		}
	}()
	if f := r.checkDeadline(); f != nil {
		return nil, f
	}
	return c(r), nil
}

func (c *compiler) measure(n syntax.Node) int { return 1 + n.Depth() - c.lamDepth }

func (c *compiler) block(consts []*syntax.Const, result syntax.Node) code {
	cs := make([]code, len(consts))
	for i, k := range consts {
		cs[i] = c.constLine(k)
	}
	res := c.expr(result)
	if len(cs) == 0 {
		return res
	}
	return func(r *run) any {
		for _, k := range cs {
			k(r)
		}
		return res(r)
	}
}

// entry compiles the top level of a REPL entry (Config.Entry). A held
// lambda line is compiled, since calls name it, but not run. When result is
// nil, the new const lines still run and the entry returns nil.
func (c *compiler) entry(consts []*syntax.Const, result syntax.Node) (code, [][]int, bool) {
	held := c.cfg.Held
	if len(held) > len(consts) {
		panic("more held values than const lines")
	}
	slots := make([][]int, len(consts))
	for i, k := range consts {
		slots[i] = c.patternSlots(k.Pattern)
		for j, s := range slots[i] {
			slots[i][j] = c.local(s) // the program's frame
		}
		if i < len(held) {
			if lam, ok := k.Value.(*syntax.Lambda); ok {
				c.lambdas[lam] = c.lambda(lam)
			}
		}
	}
	var body code
	if result != nil {
		body = c.block(consts[len(held):], result)
	} else {
		cs := make([]code, len(consts)-len(held))
		for i, k := range consts[len(held):] {
			cs[i] = c.constLine(k)
		}
		body = func(r *run) any {
			for _, k := range cs {
				k(r)
			}
			return nil
		}
	}
	return func(r *run) any {
		for i, vals := range held {
			for j, s := range slots[i] {
				r.vals[s] = vals[j]
			}
		}
		return body(r)
	}, slots, result != nil
}

// patternSlots are the slots a const pattern binds, in the order of the
// pattern. A slot depends on the pattern alone, so a held line's slots
// line up in every entry. _ has no slot and is left out.
func (c *compiler) patternSlots(p syntax.Pattern) []int {
	var out []int
	add := func(key any) {
		if s := c.slot(key); s >= 0 {
			out = append(out, s)
		}
	}
	switch p := p.(type) {
	case *syntax.NamePat:
		add(p)
	case *syntax.MapPat:
		for _, f := range p.Fields {
			add(f)
		}
		if p.Rest != nil {
			add(p.Rest)
		}
	case *syntax.ListPat:
		for _, e := range p.Elems {
			if e.Name != nil {
				add(e.Name)
			}
		}
		if p.Rest != nil {
			add(p.Rest)
		}
	}
	return out
}

func (c *compiler) constLine(k *syntax.Const) code {
	if lam, ok := k.Value.(*syntax.Lambda); ok {
		c.lambdas[lam] = c.lambda(lam)
		return func(r *run) any { r.step(1); return nil } // a lambda evaluated
	}
	val := c.expr(k.Value)
	bind := c.pattern(k.Pattern)
	return func(r *run) any { bind(r, val(r)); return nil }
}

// lambda compiles a lambda. It is known to the compiler before its body is
// compiled, so a call of its own name in the body finds it (F17 6).
func (c *compiler) lambda(l *syntax.Lambda) *lambdaCode {
	saved, savedLevel := c.lamDepth, c.level
	c.lamDepth, c.level = l.Depth(), c.ly.lamLevel[l]
	defer func() { c.lamDepth, c.level = saved, savedLevel }()
	lc := &lambdaCode{nparams: len(l.Params), size: c.ly.size[l]}
	c.lambdas[l] = lc
	simple := make([]int, 0, len(l.Params))
	for _, p := range l.Params {
		if np, ok := p.Pattern.(*syntax.NamePat); ok && p.Default == nil && simple != nil {
			simple = append(simple, c.local(c.slot(np)))
		} else {
			simple = nil
		}
		var def code
		if p.Default != nil {
			def = c.expr(p.Default)
		}
		bind := c.pattern(p.Pattern)
		lc.params = append(lc.params, func(r *run, v any, present bool) {
			if (!present || v == nil) && def != nil {
				v = def(r)
			}
			bind(r, v)
		})
	}
	lc.simple = simple
	lc.body = c.expr(l.Body)
	return lc
}

func (c *compiler) slot(key any) int {
	if s, ok := c.res.Slots[key]; ok {
		return s
	}
	return -1
}

// local is the index of a slot in the current frame, where every name is
// bound, or -1 for no slot.
func (c *compiler) local(s int) int {
	if s < 0 {
		return -1
	}
	if c.ly.level[s] != c.level {
		panic("a name bound outside its frame")
	}
	return c.ly.idx[s]
}

// place is the place of a slot read by the code being compiled.
func (c *compiler) place(s int) place { return c.ly.place(s, c.level) }

func (c *compiler) pattern(p syntax.Pattern) binder {
	switch p := p.(type) {
	case *syntax.NamePat:
		s := c.local(c.slot(p))
		if s < 0 {
			return func(*run, any) {}
		}
		return func(r *run, v any) { r.vals[r.base+s] = v }
	case *syntax.MapPat:
		return c.mapPat(p)
	case *syntax.ListPat:
		return c.listPat(p)
	}
	panic("pattern")
}

type fieldCode struct {
	key  string
	size int64
	slot int
	def  code
	span syntax.Span
}

func (c *compiler) mapPat(p *syntax.MapPat) binder {
	var fields []fieldCode
	named := map[string]bool{}
	for _, f := range p.Fields {
		fc := fieldCode{key: f.Key, size: value.Size(f.Key), slot: c.local(c.slot(f)), span: f.Span}
		if f.Default != nil {
			fc.def = c.expr(f.Default)
		}
		fields = append(fields, fc)
		named[f.Key] = true
	}
	rest := -1
	if p.Rest != nil {
		rest = c.local(c.slot(p.Rest))
	}
	hasRest := p.Rest != nil
	sp := p.Span()
	return func(r *run, v any) {
		switch value.KindOf(v) {
		case value.Map:
		case value.Null:
			r.raise(fail("null-operand", "pattern", sp))
		default:
			r.raise(fail("wrong-kind", "pattern-map", sp, messages.Val("kind", v)))
		}
		for _, f := range fields {
			r.step(1 + f.size)
			x, ok := value.Get(v, f.key)
			if ok {
				x = r.read(x, f.span)
			}
			if (!ok || x == nil) && f.def != nil {
				x = f.def(r)
			} else if !ok {
				r.raise(fail("missing-field", "pattern", f.span, messages.Val("key", f.key)))
			}
			if f.slot >= 0 {
				r.vals[r.base+f.slot] = x
			}
		}
		if hasRest {
			var keys []string
			var w int64
			value.ForEachKey(v, func(k string) {
				if !named[value.Valid(k)] {
					keys = append(keys, k)
					w += value.Weight(k)
				}
			})
			r.step(int64(len(keys)) + w/64)
			r.unit(1 + 2*int64(len(keys)))
			m := make(map[string]any, len(keys))
			for _, k := range keys {
				m[value.Valid(k)], _ = value.Get(v, k)
			}
			if rest >= 0 {
				r.vals[r.base+rest] = m
			}
		}
	}
}

type elemCode struct {
	slot int
	def  code
	span syntax.Span
}

func (c *compiler) listPat(p *syntax.ListPat) binder {
	var elems []elemCode
	for _, e := range p.Elems {
		ec := elemCode{slot: c.local(c.slot(e.Name)), span: e.Span}
		if e.Default != nil {
			ec.def = c.expr(e.Default)
		}
		elems = append(elems, ec)
	}
	rest := -1
	if p.Rest != nil {
		rest = c.local(c.slot(p.Rest))
	}
	hasRest := p.Rest != nil
	sp := p.Span()
	return func(r *run, v any) {
		switch value.KindOf(v) {
		case value.List:
		case value.Null:
			r.raise(fail("null-operand", "pattern", sp))
		default:
			r.raise(fail("wrong-kind", "pattern-list", sp, messages.Val("kind", v)))
		}
		n := value.Len(v)
		for i, e := range elems {
			r.step(1)
			var x any
			present := i < n
			if present {
				x = r.read(value.At(v, i), e.span)
			}
			if (!present || x == nil) && e.def != nil {
				x = e.def(r)
			} else if !present {
				r.raise(fail("index-range", "pattern", e.span,
					messages.Word("length", fmt.Sprint(n)), messages.Word("index", fmt.Sprint(i))))
			}
			if e.slot >= 0 {
				r.vals[r.base+e.slot] = x
			}
		}
		if hasRest {
			k := 0
			if n > len(elems) {
				k = n - len(elems)
			}
			r.step(int64(k))
			r.unit(1 + int64(k))
			out := make([]any, k)
			for i := range out {
				out[i] = value.At(v, len(elems)+i)
			}
			if rest >= 0 {
				r.vals[r.base+rest] = out
			}
		}
	}
}

func constant(v any) code { return func(*run) any { return v } }

func (c *compiler) expr(n syntax.Node) code {
	switch n := n.(type) {
	case *syntax.Number:
		return constant(n.Value)
	case *syntax.String:
		return constant(n.Value)
	case *syntax.Bool:
		return constant(n.Value)
	case *syntax.Null:
		return constant(nil)
	case *syntax.Ident:
		return c.ident(n)
	case *syntax.Block:
		return c.block(n.Consts, n.Result)
	case *syntax.Template:
		return c.template(n)
	case *syntax.List:
		return c.list(n)
	case *syntax.Map:
		return c.mapLit(n)
	case *syntax.Unary:
		return c.unary(n)
	case *syntax.Binary:
		if n.Op == "**" {
			return c.power(n)
		}
		return c.binary(n)
	case *syntax.Cond:
		return c.cond(n)
	case *syntax.Member, *syntax.Index, *syntax.MethodCall, *syntax.OptChain, *syntax.Each:
		if mc, ok := n.(*syntax.MethodCall); ok && c.res.NSCalls[mc] {
			return c.call(mc, mc.Args)
		}
		return c.chain(n)
	case *syntax.Call:
		return c.call(n, n.Args)
	case *syntax.Match:
		return c.match(n)
	case *syntax.Try:
		return c.try(n)
	case *syntax.As:
		return c.as(n)
	}
	panic(fmt.Sprintf("cannot compile %T", n))
}

func (c *compiler) ident(n *syntax.Ident) code {
	b := c.res.Idents[n]
	if b == nil {
		panic("unresolved name " + n.Name)
	}
	switch b.Kind {
	case static.Value:
		p := c.place(b.Slot)
		if p.hops == 0 {
			i := p.idx
			return func(r *run) any { return r.vals[r.base+i] }
		}
		return func(r *run) any { return r.get(p) }
	case static.EnvVar:
		i, ok := c.vars[b.Var]
		if !ok {
			i = len(c.vars)
			c.vars[b.Var] = i
		}
		name, sp := b.Name, n.Span()
		return func(r *run) any {
			if !r.varSeen[i] {
				v, ok := r.vars.Var(name)
				if !ok {
					r.raise(fail("missing-variable", "", sp, messages.Word("name", name)))
				}
				r.varVals[i], r.varSeen[i] = v, true
			}
			return r.read(r.varVals[i], sp)
		}
	}
	panic("a const-bound lambda used as a value")
}

func (c *compiler) cond(n *syntax.Cond) code {
	var tests, thens []code
	var els code
	for {
		tests = append(tests, c.expr(n.Test))
		thens = append(thens, c.expr(n.Then))
		next, ok := n.Else.(*syntax.Cond)
		if !ok {
			els = c.expr(n.Else)
			break
		}
		n = next
	}
	return func(r *run) any {
		for i, t := range tests {
			if value.Truthy(t(r)) {
				return thens[i](r)
			}
		}
		return els(r)
	}
}

func (c *compiler) match(n *syntax.Match) code {
	subj := c.expr(n.Subject)
	type arm struct {
		lits   []any
		def    bool
		guard  code // nil when the arm has none (F17 3)
		result code
	}
	var arms []arm
	for _, a := range n.Arms {
		am := arm{def: a.Default}
		if a.Guard != nil {
			am.guard = c.expr(a.Guard)
		}
		am.result = c.expr(a.Result)
		for _, l := range a.Literals {
			switch l := l.(type) {
			case *syntax.Number:
				am.lits = append(am.lits, l.Value)
			case *syntax.String:
				am.lits = append(am.lits, l.Value)
			case *syntax.Bool:
				am.lits = append(am.lits, l.Value)
			default:
				am.lits = append(am.lits, nil)
			}
		}
		arms = append(arms, am)
	}
	sp := n.Span()
	return func(r *run) any {
		v := subj(r)
		for _, a := range arms {
			r.step(1)
			hit := a.def
			for _, l := range a.lits {
				if hit {
					break
				}
				if ls, ok := l.(string); ok {
					if vs, ok := v.(string); ok {
						r.step(value.Size(value.CommonPrefix(ls, vs)))
						hit = ls == vs
					}
					continue
				}
				hit = scalarEqual(l, v)
			}
			// A guard runs only after its arm matched, and a falsy one
			// passes to the next arm (F17 3).
			if hit && (a.guard == nil || value.Truthy(a.guard(r))) {
				return a.result(r)
			}
		}
		r.raise(fail("no-match", "", sp, messages.Val("found", v)))
		return nil
	}
}

func scalarEqual(a, b any) bool {
	switch a := a.(type) {
	case nil:
		return b == nil
	case bool:
		x, ok := b.(bool)
		return ok && x == a
	case float64:
		x, ok := b.(float64)
		return ok && x == a
	case string:
		x, ok := b.(string)
		return ok && x == a
	}
	return false
}

func (c *compiler) try(n *syntax.Try) code {
	body := c.expr(n.Body)
	handler := c.expr(n.Handler)
	slot := -1
	named := n.Name != ""
	if named {
		slot = c.local(c.slot(n))
	}
	return func(r *run) any {
		depth, walk, nargs, lcTop := r.depth, r.walk, len(r.args), r.lcTop
		mark := r.frameMark()
		v, f := r.protect(body)
		if f == nil {
			return v
		}
		if !messages.Caught(f.code) {
			r.raise(f)
		}
		r.depth, r.walk, r.lcTop = depth, walk, lcTop
		r.restoreFrames(mark)
		r.popArgs(nargs)
		if named {
			var msg string
			var steps, units int64
			msg = f.message()
			if !f.ownMsg {
				sz := value.Size(msg)
				steps, units = 1+sz, 1+sz
			}
			if f.hasPath {
				units += 1 + int64(len(f.path)) // F4 5.5
			}
			r.step(steps)
			r.unit(9 + units)
			ev := map[string]any{"code": f.code, "message": msg, "path": nil, "data": nil}
			if f.hasPath {
				ev["path"] = append([]any{}, f.path...)
			}
			if f.code == "failed" || f.hasData { // F19 5.1: a function-error's data
				ev["data"] = f.data
			}
			if slot >= 0 {
				r.vals[r.base+slot] = ev
			}
		}
		return handler(r)
	}
}

func (c *compiler) template(n *syntax.Template) code {
	type part struct {
		text string
		x    code
	}
	var parts []part
	for _, p := range n.Parts {
		if p.Expr != nil {
			parts = append(parts, part{x: c.expr(p.Expr)})
		} else if p.Text != "" {
			parts = append(parts, part{text: p.Text})
		}
	}
	sp := n.Span()
	return func(r *run) any {
		b := renderer{r: r, span: sp, keepTo: renderKeep}
		var buf [8]any
		vals := buf[:0] // the parts' values, for a second rendering
		for _, p := range parts {
			if p.x == nil {
				b.write(p.text)
				continue
			}
			v := p.x(r)
			vals = append(vals, v)
			b.top(v)
		}
		sz := b.weight() / 64
		r.step(1 + sz)
		r.unit(1 + sz)
		return b.text(func(b *renderer) {
			i := 0
			for _, p := range parts {
				if p.x == nil {
					b.write(p.text)
				} else {
					b.top(vals[i])
					i++
				}
			}
		})
	}
}

func (c *compiler) list(n *syntax.List) code {
	type item struct {
		x      code
		spread bool
		span   syntax.Span
	}
	items := make([]item, len(n.Items))
	spreads := false
	for i, it := range n.Items {
		if s, ok := it.(*syntax.Spread); ok {
			items[i] = item{x: c.expr(s.Value), spread: true, span: s.Span()}
			spreads = true
		} else {
			items[i] = item{x: c.expr(it)}
		}
	}
	// Without a spread, the list has one element for each item.
	if !spreads {
		return func(r *run) any {
			out := make([]any, len(items))
			for i, it := range items {
				out[i] = it.x(r)
			}
			r.unit(1 + int64(len(out)))
			return out
		}
	}
	// With a spread, the list's length is found before the list is built
	// (02-evaluation.md 6.2 item 3).
	return func(r *run) any {
		var buf [8]any
		vals := buf[:0] // the items' values; a spread's is its list
		k := 0
		for _, it := range items {
			v := it.x(r)
			vals = append(vals, v)
			if !it.spread {
				k++
				continue
			}
			switch value.KindOf(v) {
			case value.List:
			case value.Null:
				r.raise(fail("null-operand", "spread", it.span))
			default:
				r.raise(fail("wrong-kind", "spread-list", it.span, messages.Val("kind", v)))
			}
			n := value.Len(v)
			r.step(int64(n))
			k += n
		}
		r.unit(1 + int64(k))
		out := make([]any, 0, k)
		for i, v := range vals {
			if !items[i].spread {
				out = append(out, v)
				continue
			}
			for j, n := 0, value.Len(v); j < n; j++ {
				out = append(out, value.At(v, j))
			}
		}
		return out
	}
}

// mapEntry is an entry of a map literal.
type mapEntry struct {
	key    string
	size   int64
	keyX   code
	x      code
	spread bool
	span   syntax.Span
}

// eval evaluates the entry, with its tests and the charge for the size of
// its keys (02-evaluation.md 5.2). It gives a key and its value, or for a
// spread the map; n is the number of keys written.
func (e *mapEntry) eval(r *run) (key string, v any, n int) {
	switch {
	case e.spread:
		v = e.x(r)
		switch value.KindOf(v) {
		case value.Map:
		case value.Null:
			r.raise(fail("null-operand", "spread", e.span))
		default:
			r.raise(fail("wrong-kind", "spread-map", e.span, messages.Val("kind", v)))
		}
		var w int64
		value.ForEachKey(v, func(k string) { w += value.Weight(k); n++ })
		r.step(int64(n) + w/64)
		return "", v, n
	case e.keyX != nil:
		k := e.keyX(r)
		ks, ok := k.(string)
		if !ok {
			if k == nil {
				r.raise(fail("null-operand", "key", e.span))
			}
			r.raise(fail("wrong-kind", "key", e.span, messages.Val("found", k)))
		}
		v = e.x(r)
		r.step(value.Size(ks))
		return ks, v, 1
	default:
		v = e.x(r)
		r.step(e.size)
		return e.key, v, 1
	}
}

func (c *compiler) mapLit(n *syntax.Map) code {
	entries := make([]mapEntry, len(n.Entries))
	spreads := false
	for i, e := range n.Entries {
		switch e := e.(type) {
		case *syntax.Spread:
			entries[i] = mapEntry{x: c.expr(e.Value), spread: true, span: e.Span()}
			spreads = true
		case *syntax.Entry:
			en := mapEntry{x: c.expr(e.Value), span: e.Span()}
			if e.KeyForm == syntax.KeyComputed {
				en.keyX = c.expr(e.KeyExpr)
			} else {
				en.key, en.size = e.Key, value.Size(e.Key)
			}
			entries[i] = en
		}
	}
	// Without a spread, the map has at most one entry for each written, so
	// it is built as they are evaluated.
	if !spreads {
		return func(r *run) any {
			out := make(map[string]any, len(entries))
			for i := range entries {
				k, v, _ := entries[i].eval(r)
				out[k] = v
			}
			r.unit(1 + 2*int64(len(out)))
			return out
		}
	}
	// written is an entry evaluated: a key and its value, or a spread's map.
	type written struct {
		key    string
		v      any
		spread bool
	}
	return func(r *run) any {
		var buf [8]written
		ws := buf[:0]
		k := 0 // the keys written, at least the map's entries
		for i := range entries {
			key, v, n := entries[i].eval(r)
			ws = append(ws, written{key, v, entries[i].spread})
			k += n
		}
		// The map's units come before the map (02-evaluation.md 6.2 item 3).
		// When k keys could pass the limit, the number of entries is found
		// first, without building: the keys written, each counted once. The
		// pass is linear in k, which the spreads have charged as steps.
		size, charged := k, false
		if r.maxUnits >= 0 && 1+2*int64(k) > r.maxUnits-r.units {
			seen := make(map[string]struct{}, len(ws))
			for _, e := range ws {
				if e.spread {
					value.ForEachKey(e.v, func(key string) { seen[value.Valid(key)] = struct{}{} })
				} else {
					seen[e.key] = struct{}{}
				}
			}
			size, charged = len(seen), true
			r.unit(1 + 2*int64(size))
		}
		out := make(map[string]any, size)
		for _, e := range ws {
			if e.spread {
				value.ForEachKey(e.v, func(key string) { out[value.Valid(key)], _ = value.Get(e.v, key) })
			} else {
				out[e.key] = e.v
			}
		}
		if !charged {
			r.unit(1 + 2*int64(len(out)))
		}
		return out
	}
}
