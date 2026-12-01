package gen

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"unicode/utf8"
)

// This file is the generator of scaled shapes, which the cost mode uses
// (issue #755). A shape is one to three parts. Each part is a family with
// one or more size parameters and its own random choices: an operator spine,
// a large literal, a tagged union narrowed by match, a record type built by
// doubling, a long chain of reads, a recursive type, a long string referenced
// many times, a shared value as the result. A later part may use the value
// of an earlier one as its operand, so the families compose. The sizes are
// drawn so that most cases are cheap and some are large, and the source
// always fits the source limit. A part keeps inside the fixed limits of
// chains, unions and map literals (MaxChain, MaxVariants, MaxMerges), but
// for a small share of parts that go just over one.
//
// The case keeps its shape, and the source is built from it. So a finding is
// shrunk by its sizes, which is faster than shrinking the text: a smaller
// size gives the same program with fewer terms.

// MaxSource is the source limit of 03-host.md 3.6.1, in code points.
const MaxSource = 1_048_576

// The fixed limits of the language on the forms a scaled case grows. A part
// keeps inside them and grows by what the language does not limit: const
// lines, lists, map entries, arms, separate chains and separate unions. One
// part in overShare puts one of its forms just over one limit, so the
// implementations are still compared on the refusal.
const (
	// MaxChain is the most links of a chain (01-language.md 13.3): a run of
	// operators of one level, of steps, or of conditionals through else.
	MaxChain = 256
	// MaxVariants is the most variants of a tagged union (f05-unions.md 2.6).
	MaxVariants = 256
	// MaxMerges is the most entries of one map literal that are a spread or
	// a computed key (05-types.md 7.5 and 20.9).
	MaxMerges = 32
	overShare = 20
)

// Shape is the recipe of a scaled case.
type Shape struct {
	Parts []Part
	// Record joins the results of several parts in a record; else a list.
	Record bool
	// Desc is each part's description, as the last Build wrote it.
	Desc []string
	// Off is what the case must not use, from the switches of Options.
	Off Off
}

// Off names what a scaled case must not use: the forms of the packages that
// the switches of Options leave out, and the library entries left out
// (Options.Exclude, which the probe adds to). A family or a choice of one
// that needs any of them is not drawn.
type Off struct {
	F4  bool // as, is, named types, tagged unions (packages F4 and F5)
	F6  bool // the opt-in groups, json among them
	F16 bool // type lines and annotations
	E1  bool // typed recursive lambdas
	E2  bool // recursive type lines
	// Exclude names library entries not to call. It is shared, not copied.
	Exclude map[string]bool
}

// offOf gives what the switches of o leave out. NoF16 leaves out E1 and E2
// too, as Options says.
func offOf(o Options) Off {
	return Off{F4: o.NoF4, F6: o.NoF6, F16: o.NoF16, E1: o.NoE1 || o.NoF16, E2: o.NoE2 || o.NoF16, Exclude: o.Exclude}
}

// has says whether every library entry named may be called.
func (o Off) has(names ...string) bool {
	for _, n := range names {
		if o.Exclude[n] {
			return false
		}
	}
	return true
}

// Part is one family with its sizes and its own random choices.
type Part struct {
	Family string
	Sizes  []int
	Seed   uint64
	// Use is the index of an earlier part whose value this part may take as
	// its operand, or -1.
	Use int
}

// Clone copies a shape.
func (s *Shape) Clone() *Shape {
	d := &Shape{Record: s.Record, Desc: append([]string(nil), s.Desc...), Off: s.Off}
	for _, p := range s.Parts {
		p.Sizes = append([]int(nil), p.Sizes...)
		d.Parts = append(d.Parts, p)
	}
	return d
}

// Without gives the shape with part k left out.
func (s *Shape) Without(k int) *Shape {
	d := s.Clone()
	d.Parts = append(d.Parts[:k:k], d.Parts[k+1:]...)
	for i := range d.Parts {
		switch u := d.Parts[i].Use; {
		case u == k:
			d.Parts[i].Use = -1
		case u > k:
			d.Parts[i].Use = u - 1
		}
	}
	d.Desc = nil
	return d
}

// Key names the shape without its sizes: the family and the choices of each
// part. Findings are grouped by it.
func (s *Shape) Key() string {
	parts := append([]string(nil), s.Desc...)
	sort.Strings(parts)
	return strings.Join(parts, " + ")
}

// String names the shape with its sizes.
func (s *Shape) String() string {
	var parts []string
	for i, p := range s.Parts {
		f := familyByName[p.Family]
		var sz []string
		for j, n := range p.Sizes {
			sz = append(sz, fmt.Sprintf("%s=%d", f.sizes[j].name, n))
		}
		d := p.Family
		if i < len(s.Desc) {
			d = s.Desc[i]
		}
		parts = append(parts, fmt.Sprintf("%s [%s]", d, strings.Join(sz, " ")))
	}
	return strings.Join(parts, " + ")
}

// SizeRange gives the least and the greatest value of size j of part k.
func (s *Shape) SizeRange(k, j int) (int, int) {
	sd := familyByName[s.Parts[k].Family].sizes[j]
	return sd.lo, sd.hi
}

type sizeDef struct {
	name   string
	lo, hi int
}

type family struct {
	name  string
	sizes []sizeDef
	build func(b *sb, p *Part) piece
	// needs says why the family cannot be drawn under off, or "".
	needs func(off Off) string
}

// piece is what one part gives the program.
type piece struct {
	types  []string // type lines
	consts []string // const lines
	expr   string   // the part's expression
	kind   string   // a rough kind of the expression's value
	desc   string   // the family and its choices, without sizes
	export *ref     // a value later parts may use
}

type ref struct{ name, kind string }

// sb builds one shape. Its random source r is reset for each part from the
// part's seed, so a part makes the same choices at every size.
type sb struct {
	r      *rand.Rand
	seed   uint64
	pfx    string // the prefix of the names of this part: "p0"
	k      int    // the index of this part
	use    *ref   // the value of an earlier part, when this part takes one
	vars   []Var
	have   map[string]bool
	named  []NamedType
	groups map[string]bool
	off    Off
	// asked is set when this part has asked over; wentOver when over said
	// yes, which marks the part's description.
	asked, wentOver bool
}

// over says whether this part puts a form just over its limit: one part in
// overShare, fixed by the part's seed, so it holds at every size. Only the
// first form that asks is told yes, so a part breaks one limit at most. A
// form that asks must then go over.
func (b *sb) over() bool {
	if b.asked {
		return false
	}
	b.asked = true
	b.wentOver = b.hash(-2)%overShare == 0
	return b.wentOver
}

// opChain writes a chain of operators: head, and then seg(0) to seg(m-1),
// each of them one link (" && x"). When the m links fit in MaxChain, it gives
// the chain as it is. Else it writes const lines named stem0, stem1, ... of
// at most MaxChain links each, each line after the first starting at the
// name of the line before, and gives the name of the last. With over, the
// first line has MaxChain+1 links, and m is at least that many.
func (b *sb) opChain(pc *piece, stem, head string, m int, seg func(int) string, over bool) string {
	if over {
		m = max(m, MaxChain+1)
	} else if m <= MaxChain {
		return head + joinN(m, "", seg)
	}
	cur := head
	for k, i := 0, 0; i < m; k++ {
		end := min(i+MaxChain, m)
		if over && k == 0 {
			end = MaxChain + 1
		}
		var s strings.Builder
		s.WriteString(cur)
		for j := i; j < end; j++ {
			s.WriteString(seg(j))
		}
		name := b.name(fmt.Sprintf("%s%d", stem, k))
		pc.consts = append(pc.consts, "const "+name+" = "+s.String())
		cur, i = name, end
	}
	return cur
}

// condChain writes a chain of conditionals: link(0) to link(n-1), each of
// them one link ("c ? x : ", or "if (c) { x } else "), and then last. When
// the n links fit in MaxChain, it gives the chain as it is. Else it writes
// const lines named stem0, stem1, ... of at most MaxChain links each. The
// links are counted from the outermost, so the lines are written from the
// last: each line but the last ends at els of the name of the line after it,
// which ends the chain, and it gives the name of the first. With over, the
// first line has MaxChain+1 links, and n is at least that many.
func (b *sb) condChain(pc *piece, stem string, n int, link func(int) string, last string, els func(string) string, over bool) string {
	if over {
		n = max(n, MaxChain+1)
	} else if n <= MaxChain {
		return joinN(n, "", link) + last
	}
	var ends []int
	for i := 0; i < n; {
		end := min(i+MaxChain, n)
		if over && i == 0 {
			end = MaxChain + 1
		}
		ends = append(ends, end)
		i = end
	}
	name := func(k int) string { return b.name(fmt.Sprintf("%s%d", stem, k)) }
	for k := len(ends) - 1; k >= 0; k-- {
		var s strings.Builder
		start := 0
		if k > 0 {
			start = ends[k-1]
		}
		for j := start; j < ends[k]; j++ {
			s.WriteString(link(j))
		}
		if k == len(ends)-1 {
			s.WriteString(last)
		} else {
			s.WriteString(els(name(k + 1)))
		}
		pc.consts = append(pc.consts, "const "+name(k)+" = "+s.String())
	}
	return name(0)
}

// splitEven splits n into the fewest parts of at most most each, as even as
// can be.
func splitEven(n, most int) []int {
	k := max(1, (n+most-1)/most)
	out := make([]int, k)
	for i := range out {
		out[i] = n / k
		if i < n%k {
			out[i]++
		}
	}
	return out
}

// pickOK picks one of xs that ok allows. With nothing left out it draws as
// pick does, so a seed makes the same choice it made before the switches.
func (b *sb) pickOK(xs []string, ok func(string) bool) string {
	var in []string
	for _, x := range xs {
		if ok(x) {
			in = append(in, x)
		}
	}
	return pick(b.r, in)
}

var families []family
var familyByName map[string]*family

func init() {
	families = []family{
		{"spine", []sizeDef{{"n", 4, 32000}}, buildSpine, nil},
		{"literal", []sizeDef{{"n", 4, 60000}}, buildLiteral, nil},
		{"union", []sizeDef{{"n", 2, 4000}}, buildUnion, func(o Off) string {
			if o.F4 {
				return "tagged unions and as (-nof4)"
			}
			return ""
		}},
		{"doubling", []sizeDef{{"depth", 2, 30}, {"uses", 1, 2000}, {"leaf", 1, 65536}}, buildDoubling, nil},
		{"chain", []sizeDef{{"n", 16, 200000}}, buildChain, nil},
		{"rectype", []sizeDef{{"n", 2, 400}, {"depth", 1, 120}}, buildRecType, func(o Off) string {
			switch {
			case o.F16:
				return "type lines (-nof16)"
			case o.E2:
				return "recursive type lines (-noe2)"
			case o.F4:
				return "as, is and tagged unions (-nof4)"
			}
			return ""
		}},
		{"longstr", []sizeDef{{"len", 16, 262144}, {"refs", 2, 20000}}, buildLongStr, func(o Off) string {
			if !o.has("repeat") {
				return "the method repeat, left out"
			}
			return ""
		}},
		{"shared", []sizeDef{{"depth", 4, 40}, {"leaf", 1, 4096}}, buildShared, nil},
	}
	familyByName = map[string]*family{}
	for i := range families {
		familyByName[families[i].name] = &families[i]
	}
}

// Families checks names of families and gives them back. A name that is not
// a family is an error that lists the families.
func Families(names []string) ([]string, error) {
	for _, n := range names {
		if familyByName[n] == nil {
			return nil, fmt.Errorf("unknown family %q; the families are %s", n, strings.Join(FamilyNames(), ", "))
		}
	}
	return names, nil
}

// ScaledPool gives the families the generator of scaled shapes draws from
// under o: those of o.Families (all when it is empty) that need nothing the
// switches of o leave out. A family named in o.Families that needs what is
// left out is an error, and so is a pool with no family.
func ScaledPool(o Options) ([]string, error) {
	if _, err := Families(o.Families); err != nil {
		return nil, err
	}
	off := offOf(o)
	names := o.Families
	if len(names) == 0 {
		names = FamilyNames()
	}
	var pool, out []string
	for _, n := range names {
		f := familyByName[n]
		why := ""
		if f.needs != nil {
			why = f.needs(off)
		}
		switch {
		case why == "":
			pool = append(pool, n)
		case len(o.Families) > 0:
			out = append(out, fmt.Sprintf("%s needs %s", n, why))
		}
	}
	if len(out) > 0 {
		return nil, fmt.Errorf("the family %s", strings.Join(out, "; the family "))
	}
	if len(pool) == 0 {
		return nil, fmt.Errorf("no family of scaled shapes can be drawn with the switches given")
	}
	return pool, nil
}

// FamilyNames gives the names of the families of scaled shapes.
func FamilyNames() []string {
	var out []string
	for _, f := range families {
		out = append(out, f.name)
	}
	return out
}

// skew draws a size from lo to hi: log-uniform, bent toward lo, so most
// sizes are small and a few are near hi. With hi/lo = 1000, a size passes a
// tenth of hi about one time in six.
func skew(r *rand.Rand, lo, hi int) int {
	if hi <= lo {
		return lo
	}
	u := math.Pow(r.Float64(), 1.5)
	n := int(math.Round(float64(lo) * math.Pow(float64(hi)/float64(lo), u)))
	return min(max(n, lo), hi)
}

// GenerateScaled makes a scaled case. The seed, the round and the index fix
// every choice. It draws from the families of ScaledPool(o), which the
// caller has checked, and uses nothing the switches of o leave out.
func GenerateScaled(r *rand.Rand, name string, o Options) *Case {
	names, err := ScaledPool(o)
	if err != nil {
		panic("gen: " + err.Error())
	}
	var pool []family
	for _, n := range names {
		pool = append(pool, *familyByName[n])
	}
	s := &Shape{Record: r.IntN(2) == 0, Off: offOf(o)}
	noCheckShare := o.NoCheckShare
	k := 1
	switch x := r.IntN(10); {
	case x >= 9:
		k = 3
	case x >= 6:
		k = 2
	}
	for i := range k {
		f := pool[r.IntN(len(pool))]
		p := Part{Family: f.name, Seed: r.Uint64(), Use: -1}
		for _, sd := range f.sizes {
			p.Sizes = append(p.Sizes, skew(r, sd.lo, sd.hi))
		}
		if i > 0 && r.IntN(3) == 0 {
			p.Use = r.IntN(i)
		}
		s.Parts = append(s.Parts, p)
	}
	c := &Case{Name: name, Mode: Scaled, Shape: s}
	if r.IntN(4) == 0 {
		// The case field jsonLimit is package F6's (11.2 item 6).
		if n := pick(r, []int{0, 1, 7, 64, 1000, 65536, 1_000_000, 5_000_000}); !s.Off.F6 {
			c.JSONLimit = &n
		}
	}
	c.NoCheck = r.IntN(100) < noCheckShare
	if r.IntN(10) == 0 {
		n := skew(r, 1, 1_000_000)
		if r.IntN(2) == 0 {
			c.Limits = &Limits{Steps: &n}
		} else {
			c.Limits = &Limits{Allocation: &n}
		}
	}
	Fit(c)
	return c
}

// Fit builds the case from its shape, and halves its largest size until the
// source fits the source limit and the host values stay under a mebibyte.
func Fit(c *Case) {
	for range 64 {
		c.Shape.Build(c)
		if utf8.RuneCountInString(c.Source) <= MaxSource && varsSize(c) <= 1<<20 {
			return
		}
		bk, bj, best := -1, -1, 1.0
		for k, p := range c.Shape.Parts {
			for j, n := range p.Sizes {
				lo, _ := c.Shape.SizeRange(k, j)
				if ratio := float64(n) / float64(max(lo, 1)); ratio > best {
					bk, bj, best = k, j, ratio
				}
			}
		}
		if bk < 0 {
			return
		}
		lo, _ := c.Shape.SizeRange(bk, bj)
		c.Shape.Parts[bk].Sizes[bj] = max(lo, c.Shape.Parts[bk].Sizes[bj]/2)
	}
}

func varsSize(c *Case) int {
	n := 0
	for _, v := range c.Vars {
		n += len(jsonValue(v.Value))
	}
	return n
}

// Build writes the source, the variables, the named types and the groups of
// the case from the shape.
func (s *Shape) Build(c *Case) {
	b := &sb{have: map[string]bool{}, groups: map[string]bool{}, off: s.Off}
	var types, consts, exprs []string
	refs := make([]*ref, len(s.Parts))
	s.Desc = make([]string, len(s.Parts))
	for k := range s.Parts {
		p := &s.Parts[k]
		// A part's choices hang on its seed alone, so leaving out an
		// earlier part does not change them.
		b.r = rand.New(rand.NewPCG(p.Seed, 0x5ca1ed))
		b.seed, b.k, b.pfx = p.Seed, k, fmt.Sprintf("p%d", k)
		b.use = nil
		b.asked, b.wentOver = false, false
		if p.Use >= 0 && p.Use < k {
			b.use = refs[p.Use]
		}
		pc := familyByName[p.Family].build(b, p)
		if b.wentOver {
			pc.desc += " over"
		}
		types = append(types, pc.types...)
		consts = append(consts, pc.consts...)
		exprs = append(exprs, pc.expr)
		refs[k] = pc.export
		s.Desc[k] = pc.desc
	}
	var src strings.Builder
	for _, t := range types {
		src.WriteString(t)
		src.WriteString(";\n")
	}
	for _, l := range consts {
		src.WriteString(l)
		src.WriteString(";\n")
	}
	switch {
	case len(exprs) == 1:
		src.WriteString(exprs[0])
	case s.Record:
		src.WriteString("{")
		for i, e := range exprs {
			if i > 0 {
				src.WriteString(", ")
			}
			fmt.Fprintf(&src, "r%d: %s", i, e)
		}
		src.WriteString("}")
	default:
		src.WriteString("[" + strings.Join(exprs, ", ") + "]")
	}
	c.Source = src.String()
	c.Prog = nil
	c.Vars = b.vars
	c.Types = b.named
	c.Groups = nil
	for g := range b.groups {
		c.Groups = append(c.Groups, g)
	}
	sort.Strings(c.Groups)
}

// name gives a name of this part.
func (b *sb) name(s string) string { return b.pfx + "_" + s }

// addVar declares a variable once, with its type and value, and gives its
// name.
func (b *sb) addVar(name, typ string, val any) string {
	if !b.have[name] {
		b.have[name] = true
		b.vars = append(b.vars, Var{Name: name, Type: typ, Value: val})
	}
	return name
}

// hash gives a number fixed by the part's seed and i, for a choice made at
// each index: it does not move when a size changes.
func (b *sb) hash(i int) uint64 {
	z := b.seed + uint64(i+1)*0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// The shared variables. Every part that needs one declares it the same way.
func (b *sb) varC() string { return b.addVar("c", "bool", true) }
func (b *sb) varM() string { return b.addVar("m", "any", map[string]any{"a1": 1.0}) }
func (b *sb) varV() string { return b.addVar("v", "any", map[string]any{"tag": "t1"}) }
func (b *sb) varW() string { return b.addVar("w", "string", "a1") }
func (b *sb) varY() string { return b.addVar("y", "any", "a1") }
func (b *sb) varN() string { return b.addVar("n", "int", 1.0) }

// operand is a way to write the i-th operand of a large form.
type operand struct {
	tag  string
	kind string
	at   func(i int) string
}

var valueOperands = []string{"str", "num", "float", "null", "rec", "recsame", "tagrec", "list", "member", "ref"}
var boolOperands = []string{"bool", "notnull", "eqnull", "isrec", "neq", "islit"}

// spineOperands are the operands of a spine of &&, || or ??. A record with a
// key of its own (rec) and a test of a record type (isrec) are drawn three
// times as often as the others: a join of thousands of record types is where
// a spine's cost lies.
var spineOperands = append(append(append([]string(nil), valueOperands...), boolOperands...), "rec", "rec", "isrec", "isrec")

// operand picks one of the tags given. A test of is needs F4.
func (b *sb) operand(tags []string) operand {
	tag := b.pickOK(tags, func(t string) bool { return !b.off.F4 || t != "isrec" && t != "islit" })
	if tag == "ref" && b.use == nil {
		tag = "rec"
	}
	return b.operandOf(tag)
}

func (b *sb) operandOf(tag string) operand {
	f := func(format string) func(int) string {
		return func(i int) string {
			if strings.Contains(format, "%d") {
				return strings.ReplaceAll(format, "%d", fmt.Sprint(i))
			}
			return format
		}
	}
	switch tag {
	case "str":
		return operand{tag, "string", f(`"a%d"`)}
	case "num":
		return operand{tag, "int", f(`%d`)}
	case "float":
		return operand{tag, "float", f(`%d.5`)}
	case "null":
		return operand{tag, "null", f(`null`)}
	case "rec":
		return operand{tag, "record", f(`{a%d: 1}`)}
	case "recsame":
		return operand{tag, "record", f(`{a: %d}`)}
	case "tagrec":
		return operand{tag, "record", f(`{k: "a%d", v: %d}`)}
	case "list":
		return operand{tag, "list", f(`[%d]`)}
	case "member":
		return operand{tag, "any", f(b.varM() + `.a%d`)}
	case "ref":
		return operand{tag, b.use.kind, f(b.use.name)}
	case "bool":
		return operand{tag, "bool", f(b.varC())}
	case "notnull":
		return operand{tag, "bool", f(b.varM() + `.a%d != null`)}
	case "eqnull":
		return operand{tag, "bool", f(b.varM() + `.a%d == null`)}
	case "isrec":
		return operand{tag, "bool", f(b.varV() + ` is {tag: "t%d"}`)}
	case "neq":
		return operand{tag, "bool", f(b.varW() + ` != "a%d"`)}
	case "islit":
		return operand{tag, "bool", f(b.varY() + ` is "a%d"`)}
	}
	panic("gen: no operand " + tag)
}

// nullableOf gives a nullable type for a head that operands of a kind
// follow, and a value of it.
func (b *sb) nullableHead(kind string) string {
	name := b.name("x")
	switch kind {
	case "string":
		return b.addVar(name, `"q" | null`, nil)
	case "record":
		return b.addVar(name, `{q: int} | null`, nil)
	case "int":
		return b.addVar(name, `int | null`, nil)
	case "bool":
		return b.addVar(name, `bool | null`, nil)
	}
	return b.addVar(name, "any", nil)
}

func joinN(n int, sep string, at func(int) string) string {
	var s strings.Builder
	for i := range n {
		if i > 0 {
			s.WriteString(sep)
		}
		s.WriteString(at(i))
	}
	return s.String()
}

// buildSpine is an operator spine: n terms joined by &&, ||, ??, ? :, a
// mix of && and ||, or a chain of is. ?? mixes with no other operator
// (01-language.md 3.4 rule 3), so its operands that have one are put in
// parentheses. A spine of more than MaxChain links is written as const
// lines of at most MaxChain links each, each starting at the one before
// (or, for ? :, ending at the one after), so the checker still joins the
// types of all n terms.
func buildSpine(b *sb, p *Part) piece {
	n := p.Sizes[0]
	op := b.pickOK([]string{"&&", "||", "??", "?:", "mix", "is"}, func(x string) bool { return x != "is" || !b.off.F4 })
	var pc piece
	switch op {
	case "is":
		t := pick(b.r, []string{"any", "string", "bool", `"a1"`, "int | null", "{tag: string}", "string[]"})
		x := b.varY()
		pc.kind, pc.desc = "bool", "spine is "+t
		pc.expr = "(" + b.opChain(&pc, "s", x, n, func(int) string { return " is " + t }, b.over()) + ")"
		return pc
	case "?:":
		cond := b.operand(boolOperands)
		o := b.operand(valueOperands)
		pc.kind, pc.desc = o.kind, "spine ?: "+cond.tag+"/"+o.tag
		link := func(i int) string { return cond.at(i) + " ? " + o.at(i) + " : " }
		pc.expr = "(" + b.condChain(&pc, "s", n, link, o.at(n), func(s string) string { return s }, b.over()) + ")"
		return pc
	}
	o := b.operand(spineOperands)
	head := o.at(0)
	start := 1
	if op == "||" || op == "??" {
		head, start = b.nullableHead(o.kind), 0
	}
	at := o.at
	if op == "??" && strings.Contains(o.at(0), " ") {
		at = func(i int) string { return "(" + o.at(i) + ")" }
	}
	// In a mix, && binds tighter, so only the || are links of the line's
	// chain: a line just over the limit is all ||.
	over := b.over()
	seg := func(j int) string {
		i := start + j
		x := op
		if op == "mix" && (!over || j > MaxChain) {
			x = []string{"&&", "||"}[b.hash(i)%2]
		} else if op == "mix" {
			x = "||"
		}
		return " " + x + " " + at(i)
	}
	pc.kind, pc.desc = o.kind, "spine "+op+" "+o.tag
	pc.expr = "(" + b.opChain(&pc, "s", head, n-start, seg, over) + ")"
	return pc
}

// buildLiteral is a large literal or a long form of many parts: a list, a
// map, a map of spreads or computed keys, a match of n arms, an if chain, n
// const lines, a template, or a test of in. A map of n entries has at most
// MaxMerges spreads or computed keys, spaced evenly among its entries, so
// the work of each Merge grows with n; an if chain of more than MaxChain
// links is written as const lines.
func buildLiteral(b *sb, p *Part) piece {
	n := p.Sizes[0]
	form := pick(b.r, []string{"list", "map", "spread", "computed", "match", "matchnum", "ifchain", "consts", "template", "in"})
	o := b.operand(valueOperands)
	pc := piece{kind: "any", desc: "literal " + form + " " + o.tag}
	// merge says whether entry i of n is a spread or a computed key: all of
	// them up to MaxMerges, then MaxMerges of them, evenly spaced; with over,
	// MaxMerges+1.
	var merge func(i int) bool
	if form == "spread" || form == "computed" {
		k := min(n, MaxMerges)
		if b.over() {
			k = MaxMerges + 1
			n = max(n, k)
		}
		merge = func(i int) bool { return (i+1)*k/n > i*k/n }
	}
	switch form {
	case "list":
		pc.expr, pc.kind = "["+joinN(n, ", ", o.at)+"]", "list"
	case "map":
		pc.expr, pc.kind = "{"+joinN(n, ", ", func(i int) string { return fmt.Sprintf("a%d: %s", i, o.at(i)) })+"}", "record"
	case "spread":
		sp := b.addVar(b.name("m"), "{q: int}", map[string]any{"q": 1.0})
		if b.use != nil && b.use.kind == "record" {
			sp = b.use.name
		}
		pc.expr, pc.kind = "{"+joinN(n, ", ", func(i int) string {
			if merge(i) {
				return fmt.Sprintf("...%s, a%d: %s", sp, i, o.at(i))
			}
			return fmt.Sprintf("a%d: %s", i, o.at(i))
		})+"}", "record"
	case "computed":
		w := b.varW()
		pc.expr, pc.kind = "{"+joinN(n, ", ", func(i int) string {
			if merge(i) {
				return fmt.Sprintf("[%s]: %s", w, o.at(i))
			}
			return fmt.Sprintf("a%d: %s", i, o.at(i))
		})+"}", "record"
	case "match":
		w := b.varW()
		pc.expr = "match " + w + " {" + joinN(n, ", ", func(i int) string { return fmt.Sprintf(`"a%d" => %s`, i, o.at(i)) }) + ", _ => " + o.at(n) + "}"
	case "matchnum":
		x := b.varN()
		pc.expr = "match " + x + " {" + joinN(n, ", ", func(i int) string { return fmt.Sprintf(`%d => %s`, i, o.at(i)) }) + ", _ => " + o.at(n) + "}"
	case "ifchain":
		cond := b.operand(boolOperands)
		pc.desc = "literal ifchain " + cond.tag + "/" + o.tag
		link := func(i int) string { return fmt.Sprintf("if (%s) { %s } else ", cond.at(i), o.at(i)) }
		pc.expr = b.condChain(&pc, "f", n, link, fmt.Sprintf("{ %s }", o.at(n)), func(s string) string { return "{ " + s + " }" }, b.over())
	case "consts":
		for i := range n {
			pc.consts = append(pc.consts, fmt.Sprintf("const %s = %s", b.name(fmt.Sprintf("c%d", i)), o.at(i)))
		}
		pc.expr = "[" + b.name("c0") + ", " + b.name(fmt.Sprintf("c%d", n-1)) + "]"
		pc.kind = "list"
	case "template":
		if o.kind != "string" && o.kind != "int" && o.kind != "float" {
			o = b.operandOf("str")
			pc.desc = "literal template str"
		}
		pc.expr, pc.kind = "`"+joinN(n, "", func(i int) string { return "${" + o.at(i) + "}" })+"`", "string"
	case "in":
		pc.expr, pc.kind = "("+b.varW()+" in ["+joinN(n, ", ", o.at)+"])", "bool"
	}
	return pc
}

// unionField gives the field of variant i of a union, its type and a value.
func unionField(style string, i int) (name, typ string, val any) {
	switch style {
	case "distinct":
		return fmt.Sprintf("v%d", i), "int", 1.0
	case "mixed":
		switch i % 4 {
		case 0:
			return "v", "int", 1.0
		case 1:
			return "v", "string", "s"
		case 2:
			return "v", "{w: int}", map[string]any{"w": 1.0}
		}
		return "v", "int[]", []any{1.0}
	}
	return "v", "int", 1.0
}

// buildUnion is a tagged union of n variants, narrowed by a match, an if
// chain, a test of ||, a chain of != joined by &&, tests of is, or in. More
// than MaxVariants variants are split, as evenly as can be, into several
// unions, each declared and narrowed alone; the result is then a list of the
// narrowed values.
func buildUnion(b *sb, p *Part) piece {
	sizes := splitEven(p.Sizes[0], MaxVariants)
	style := pick(b.r, []string{"same", "distinct", "mixed"})
	decl := b.pickOK([]string{"line", "line", "types"}, func(d string) bool { return d != "line" || !b.off.F16 })
	narrow := pick(b.r, []string{"match", "matchdefault", "ifchain", "or", "and", "is", "in"})
	if b.over() {
		sizes[0] = MaxVariants + 1
	}
	pc := piece{desc: "union " + narrow + " " + style + " " + decl}
	var exprs []string
	var u0 string
	for j, n := range sizes {
		// The choices of the first union are drawn as they were when a part
		// had one union; those of the others hang on the part's seed.
		var sel int
		asVar := false
		if j == 0 {
			sel = int(b.r.Float64() * float64(n))
			asVar = decl == "types" && b.r.IntN(2) == 0
		} else {
			sel = int(b.hash(1000+j) % uint64(n))
			asVar = decl == "types" && b.hash(2000+j)%2 == 0
		}
		e, u := b.oneUnion(&pc, j, n, sel, style, decl, narrow, asVar)
		exprs = append(exprs, e)
		if j == 0 {
			u0 = u
		}
	}
	pc.expr = exprs[0]
	if len(exprs) > 1 {
		pc.expr = "[" + strings.Join(exprs, ", ") + "]"
	}
	pc.export = &ref{name: u0, kind: "record"}
	return pc
}

// oneUnion declares union j of buildUnion, of n variants, and a value of it
// with the variant sel, and gives the narrowing expression and the value's
// name. A narrowing chain of more than MaxChain links is written as const
// lines, so that a union of MaxVariants+1 variants is refused for its
// variants and not for a chain.
func (b *sb) oneUnion(pc *piece, j, n, sel int, style, decl, narrow string, asVar bool) (string, string) {
	tname := fmt.Sprintf("Un%d", b.k)
	u, xn, stem := b.name("u"), b.name("x"), "o"
	if j > 0 {
		tname = fmt.Sprintf("Un%dv%d", b.k, j)
		u, xn, stem = b.name(fmt.Sprintf("u%d", j)), b.name(fmt.Sprintf("x%d", j)), fmt.Sprintf("o%dv", j)
	}
	variant := func(i int) string {
		f, t, _ := unionField(style, i)
		return fmt.Sprintf(`{k: "a%d", %s: %s}`, i, f, t)
	}
	text := joinN(n, " | ", variant)
	f, _, fv := unionField(style, sel)
	val := map[string]any{"k": fmt.Sprintf("a%d", sel), f: fv}
	if decl == "types" {
		b.named = append(b.named, NamedType{Name: tname, Type: text})
		if asVar {
			b.addVar(u, tname, val)
		} else {
			x := b.addVar(xn, "any", val)
			pc.consts = append(pc.consts, fmt.Sprintf("const %s = %s as %s", u, x, tname))
		}
	} else {
		pc.types = append(pc.types, "type "+tname+" = "+text)
		x := b.addVar(xn, "any", val)
		pc.consts = append(pc.consts, fmt.Sprintf("const %s = %s as %s", u, x, tname))
	}
	read := func(i int) string {
		f, _, _ := unionField(style, i)
		return u + "." + f
	}
	common := u + ".v"
	if style == "distinct" {
		common = u + ".k"
	}
	block := func(s string) string { return "{ " + s + " }" }
	tag := func(op string) func(int) string {
		return func(i int) string { return fmt.Sprintf(`%s.k %s "a%d"`, u, op, i) }
	}
	switch narrow {
	case "match":
		return "match " + u + ".k {" + joinN(n, ", ", func(i int) string { return fmt.Sprintf(`"a%d" => %s`, i, read(i)) }) + "}", u
	case "matchdefault":
		if n == 1 {
			return "match " + u + ".k {_ => " + common + "}", u
		}
		return "match " + u + ".k {" + joinN(n-1, ", ", func(i int) string { return fmt.Sprintf(`"a%d" => %s`, i, read(i)) }) + ", _ => " + common + "}", u
	case "ifchain":
		if n == 1 {
			return read(0), u
		}
		link := func(i int) string { return fmt.Sprintf(`if (%s.k == "a%d") { %s } else `, u, i, read(i)) }
		return b.condChain(pc, stem, n-1, link, block(read(n-1)), block, false), u
	case "or":
		m := max(n-1, 1)
		test := b.opChain(pc, stem, tag("==")(0), m-1, func(i int) string { return " || " + tag("==")(i+1) }, false)
		return "if (" + test + ") { " + common + " } else { " + common + " }", u
	case "and":
		last := read(n-1) + " == 1"
		if style == "mixed" {
			last = fmt.Sprintf(`%s.k == "a%d"`, u, n-1)
		}
		m := max(n-1, 1)
		seg := func(i int) string {
			if i == m-1 {
				return " && " + last
			}
			return " && " + tag("!=")(i+1)
		}
		return "(" + b.opChain(pc, stem, tag("!=")(0), m, seg, false) + ")", u
	case "is":
		link := func(i int) string { return fmt.Sprintf("if (%s is %s) { %s } else ", u, variant(i), read(i)) }
		return b.condChain(pc, stem, n, link, "{ null }", block, false), u
	}
	// in
	return "if (" + u + ".k in [" + joinN(max(n-1, 1), ", ", func(i int) string { return fmt.Sprintf(`"a%d"`, i) }) + "]) { " + common + " } else { " + common + " }", u
}

// leafText gives the text of a leaf of a doubling.
func (b *sb) leafText(kind string, length int) string {
	switch kind {
	case "num":
		return "1"
	case "str":
		return `"s"`
	case "long":
		return `"` + strings.Repeat("x", length) + `"`
	case "null":
		return "null"
	case "list":
		return "[1]"
	case "rec":
		return "{q: 1}"
	case "var":
		return b.varY()
	case "ref":
		if b.use != nil {
			return b.use.name
		}
	}
	return "1"
}

// doublingChain writes const lines that double a value depth times, and
// gives the name of the last.
func (b *sb) doublingChain(pc *piece, prefix, container, leaf string, depth int) string {
	pair := func(x string, i int) string {
		c := container
		if c == "mixed" {
			c = []string{"rec", "list"}[i%2]
		}
		if c == "list" {
			return "[" + x + ", " + x + "]"
		}
		return "{l: " + x + ", r: " + x + "}"
	}
	prev := leaf
	for i := 0; i <= depth; i++ {
		name := b.name(fmt.Sprintf("%s%d", prefix, i))
		pc.consts = append(pc.consts, fmt.Sprintf("const %s = %s", name, pair(prev, i)))
		prev = name
	}
	return prev
}

// buildDoubling builds a record or list type by doubling, so its parts are
// shared, and then joins it, lists it, tests it, spreads it, compares it,
// prints it in a diagnostic, or reads down it.
func buildDoubling(b *sb, p *Part) piece {
	depth, uses, leafLen := p.Sizes[0], p.Sizes[1], p.Sizes[2]
	container := pick(b.r, []string{"rec", "rec", "list", "mixed"})
	leaves := []string{"num", "str", "long", "null", "list", "rec", "var", "ref"}
	la := pick(b.r, leaves)
	lb := pick(b.r, leaves)
	use := b.pickOK([]string{"join", "joinconsts", "list", "is", "spread", "diag", "try", "coalesce", "template", "isternary", "match", "as", "eq", "result", "string", "json", "fail"}, func(u string) bool {
		switch u {
		case "joinconsts", "diag", "eq", "result":
			return true
		case "is", "isternary", "as":
			return !b.off.F4 && b.off.has("len")
		case "string":
			return b.off.has("len", "string")
		case "json":
			return !b.off.F6 && b.off.has("len", "json.stringify")
		case "fail":
			return b.off.has("fail")
		}
		return b.off.has("len")
	})
	pc := piece{desc: fmt.Sprintf("doubling %s %s %s/%s", use, container, la, lb)}
	a := b.doublingChain(&pc, "a", container, b.leafText(la, leafLen), depth)
	bb := func() string { return b.doublingChain(&pc, "b", container, b.leafText(lb, leafLen), depth) }
	c := b.varC()
	shape := "{l: any, r: any}"
	if container == "list" {
		shape = "any[]"
	}
	many := func(x string) string { return "len([" + joinN(uses, ", ", func(int) string { return x }) + "])" }
	pc.kind = "int"
	switch use {
	case "join":
		pc.expr = many(c + " ? " + a + " : " + bb())
	case "joinconsts":
		y := bb()
		for i := range uses {
			pc.consts = append(pc.consts, fmt.Sprintf("const %s = %s ? %s : %s", b.name(fmt.Sprintf("j%d", i)), c, a, y))
		}
		pc.expr, pc.kind = b.name(fmt.Sprintf("j%d", uses-1)), "any"
	case "list":
		pc.expr = many(a)
	case "is":
		pc.expr = many(a + " is " + shape)
	case "spread":
		if container == "list" {
			pc.expr = "len([" + joinN(uses, ", ", func(int) string { return "..." + a }) + "])"
		} else {
			pc.expr = many("{..." + a + ", z: 1}")
		}
	case "diag":
		pc.expr = pick(b.r, []string{a + " + 1", a + ".zz", "[" + a + "] + 1", a + " == 1", c + " && " + c + " && (" + a + " + 1) && " + c, a + "()"})
		pc.kind = "any"
	case "try":
		pc.expr = many("try { " + a + " } catch { " + bb() + " }")
	case "coalesce":
		pc.expr = many("(" + c + " ? " + a + " : null) ?? " + bb())
	case "template":
		down := a
		for range depth {
			if container == "list" {
				down += "[0]"
			} else {
				down += ".l"
			}
		}
		pc.expr = "len(`" + strings.Repeat("${"+down+"}", uses) + "`)"
	case "isternary":
		y := b.varY()
		pc.expr = many("(" + y + " is " + shape + " ? " + y + " : " + a + ")")
	case "match":
		pc.expr = many("match " + c + " { true => " + a + ", false => " + bb() + " }")
	case "as":
		pc.expr = many(a + " as " + shape)
	case "eq":
		// Two chains built alike: == must compare them part by part.
		a2 := b.doublingChain(&pc, "e", container, b.leafText(la, leafLen), depth)
		pc.expr = "[" + joinN(uses, ", ", func(int) string { return a + " == " + a2 }) + "]"
		pc.kind = "list"
	case "result":
		pc.expr, pc.kind = a, "any"
	case "string":
		pc.expr = "len(string(" + a + "))"
	case "json":
		b.groups["json"] = true
		pc.expr = "len(json.stringify(" + a + "))"
	case "fail":
		pc.expr, pc.kind = `fail("shared", `+a+`)`, "any"
	}
	pc.export = &ref{name: a, kind: "record"}
	if container == "list" {
		pc.export.kind = "list"
	}
	return pc
}

// buildChain is a long chain of member reads or indexes, under a fact about
// another value or about the chain itself. More than MaxChain links are
// split, as evenly as can be, into separate chains of at most MaxChain
// links, each read from the same variable, and the result is a list of them.
func buildChain(b *sb, p *Part) piece {
	n := p.Sizes[0]
	form := pick(b.r, []string{"other", "same", "index", "optional", "mixed"})
	bv := b.addVar(b.name("b"), "any", map[string]any{"x": map[string]any{"x": 1.0}})
	y := b.varY()
	seg := func(i int) string {
		switch form {
		case "index":
			return `["x"]`
		case "optional":
			return "?.x"
		case "mixed":
			if b.hash(i)%2 == 0 {
				return `["x"]`
			}
		}
		return ".x"
	}
	// chain gives a chain of m links whose segments are those from off.
	chain := func(off, m int) string {
		return bv + joinN(m, "", func(i int) string { return seg(off + i) })
	}
	pc := piece{kind: "any", desc: "chain " + form}
	total := n
	if form == "same" {
		total = n / 2 // the chain is written twice
	}
	lens := splitEven(total, MaxChain)
	if b.over() {
		lens[0] = MaxChain + 1
	}
	var exprs []string
	off := 0
	for _, m := range lens {
		h := chain(off, m)
		off += m
		switch form {
		case "same":
			exprs = append(exprs, "("+h+" != null ? "+h+" : null)")
		case "optional":
			exprs = append(exprs, h)
		default:
			exprs = append(exprs, "("+y+" != null ? "+h+" : null)")
		}
	}
	pc.expr = exprs[0]
	if len(exprs) > 1 {
		pc.expr = "[" + strings.Join(exprs, ", ") + "]"
	}
	return pc
}

// recValue writes a value of a recursive type: depth links by the field
// field, with variant tag k of each link, and a base at the end.
func recValue(depth int, link func(inner any) any, base any) any {
	v := base
	for range depth {
		v = link(v)
	}
	return v
}

// buildRecType is a recursive type: a union whose variants give one field
// different types, a recursive type with any inside, n recursive types of
// one shape under is and ||, a cycle of n types, or a JSON-like type.
func buildRecType(b *sb, p *Part) piece {
	n, depth := p.Sizes[0], p.Sizes[1]
	form := pick(b.r, []string{"fields", "fields", "clash", "any", "twin", "cycle", "json"})
	use := b.pickOK([]string{"as", "is", "walk", "match", "join", "isor", "list"}, func(u string) bool { return u != "walk" || !b.off.E1 })
	pc := piece{desc: "rectype " + form + " " + use, kind: "any"}
	c := b.varC()
	x := b.name("x")
	switch form {
	case "fields", "clash", "any":
		// Across the variants the field f is the type itself, a list of it,
		// or a type of another kind: that checks. In the form clash it is
		// also a record or a map, which shares a kind with the reference:
		// circular-type (f17-recursion.md 12.2 item 6).
		t := fmt.Sprintf("Rk%d", b.k)
		kinds := []string{t, "int", t + "[]", "string", t + " | null", "bool"}
		if form == "clash" {
			kinds = []string{t, "{g: int}", t + "[]", "any", t + " | null", "int", "map<" + t + ">"}
		}
		variant := func(i int) string {
			if form == "any" {
				return fmt.Sprintf(`{k: "a%d", f: %s, d: any}`, i, []string{t + " | null", t + "[]"}[i%2])
			}
			return fmt.Sprintf(`{k: "a%d", f: %s}`, i, kinds[i%len(kinds)])
		}
		// The union has at most MaxVariants variants; n still sizes the
		// lists and the test of || below.
		v := min(n, MaxVariants)
		if b.over() {
			v = MaxVariants + 1
		}
		pc.types = append(pc.types, "type "+t+" = "+joinN(v, " | ", variant))
		var val any
		if form == "any" {
			val = recValue(depth, func(in any) any { return map[string]any{"k": "a0", "f": in, "d": []any{1.0, "s"}} }, nil)
			val = map[string]any{"k": "a0", "f": val, "d": nil}
		} else {
			base := map[string]any{"k": "a1", "f": 1.0}
			if form == "clash" {
				base["f"] = map[string]any{"g": 1.0}
			}
			val = recValue(depth, func(in any) any { return map[string]any{"k": "a0", "f": in} }, base)
		}
		b.addVar(x, "any", val)
		r := b.name("r")
		pc.consts = append(pc.consts, fmt.Sprintf("const %s = %s as %s", r, x, t))
		switch use {
		case "is":
			pc.expr = x + " is " + t
		case "walk":
			// In the arm of a0 the field f is the type itself, or the type or
			// null for the form with any.
			w := b.name("w")
			down := "1 + " + w + "(q.f)"
			if form == "any" {
				down = "q.f == null ? 1 : 1 + " + w + "(q.f)"
			}
			pc.consts = append(pc.consts, fmt.Sprintf(`const %s = (q: %s): int => match q.k { "a0" => %s, _ => 0 }`, w, t, down))
			pc.expr = w + "(" + r + ")"
		case "match":
			pc.expr = "match " + r + ".k {" + joinN(v, ", ", func(i int) string { return fmt.Sprintf(`"a%d" => %s.f`, i, r) }) + "}"
		case "join":
			pc.expr = "[" + joinN(n, ", ", func(int) string { return c + " ? " + r + " : " + r + ".f" }) + "]"
		case "isor":
			pc.expr = "(" + b.opChain(&pc, "o", x+" is "+t, n-1, func(int) string { return " || " + x + " is " + t }, false) + ")"
		case "list":
			pc.expr = "[" + joinN(n, ", ", func(int) string { return r }) + "]"
		default:
			pc.expr = r
		}
		pc.export = &ref{name: r, kind: "record"}
	case "twin", "cycle":
		name := func(i int) string { return fmt.Sprintf("T%dk%d", b.k, i) }
		for i := range n {
			next := name(i)
			if form == "cycle" {
				next = name((i + 1) % n)
			}
			pc.types = append(pc.types, fmt.Sprintf(`type %s = {k: "a", n: %s | null, v: int}`, name(i), next))
		}
		val := recValue(depth, func(in any) any { return map[string]any{"k": "a", "n": in, "v": 1.0} }, nil)
		b.addVar(x, "any", val)
		// The tests of || and the joins of ? : are chains: past MaxChain
		// links they are const lines. With over, one has MaxChain+1 links,
		// and goes round the n types again.
		switch use {
		case "is", "isor", "match":
			seg := func(i int) string { return " || " + x + " is " + name((i+1)%n) }
			pc.expr = "(" + b.opChain(&pc, "o", x+" is "+name(0), n-1, seg, b.over()) + ")"
		case "join":
			link := func(i int) string { return fmt.Sprintf("%s ? (%s as %s) : ", c, x, name(i%n)) }
			last := fmt.Sprintf("(%s as %s)", x, name(n-1))
			pc.expr = "(" + b.condChain(&pc, "j", n-1, link, last, func(s string) string { return s }, b.over()) + ")"
		case "walk":
			w := b.name("w")
			pc.consts = append(pc.consts, fmt.Sprintf("const %s = (q: %s | null): int => q == null ? 0 : 1 + %s(q.n)", w, name(0), w))
			pc.expr = w + "(" + x + " as " + name(0) + ")"
		default:
			pc.expr = "[" + joinN(n, ", ", func(i int) string { return x + " as " + name(i) }) + "]"
		}
	case "json":
		t := fmt.Sprintf("Jk%d", b.k)
		pc.types = append(pc.types, "type "+t+" = null | bool | float | string | "+t+"[] | map<"+t+">")
		// n values side by side, each nested depth deep: one child a level,
		// so the host data grows with n times depth.
		wide := make([]any, min(n, 200))
		for i := range wide {
			wide[i] = recValue(depth/2, func(in any) any { return []any{map[string]any{"a": in}} }, "s")
		}
		b.addVar(x, "any", wide)
		switch use {
		case "is", "isor":
			pc.expr = x + " is " + t
		default:
			pc.expr = x + " as " + t
		}
	}
	return pc
}

// buildLongStr is one long string referenced many times: in a list, through
// library calls, in templates, as a map key, compared by ==.
func buildLongStr(b *sb, p *Part) piece {
	length, refs := p.Sizes[0], p.Sizes[1]
	unit := pick(b.r, []string{"x", "ab", "é", "😀", "x😀"})
	units := max(1, length/utf8.RuneCountInString(unit))
	src := pick(b.r, []string{"lit", "repeat", "host"})
	use := b.pickOK([]string{"list", "join", "repeat", "split", "replaceAll", "startsWith", "sort", "template", "mapkey", "eq", "unique", "indexOf", "in", "concat", "len", "groupBy", "json", "match"}, func(u string) bool {
		switch u {
		case "join", "repeat", "replaceAll", "startsWith", "sort", "indexOf", "groupBy":
			return b.off.has(u)
		case "split", "unique":
			return b.off.has(u, "len")
		case "concat", "len":
			return b.off.has("len")
		case "json":
			return !b.off.F6 && b.off.has("len", "json.stringify")
		}
		return true
	})
	pc := piece{desc: "longstr " + use + " " + src, kind: "any"}
	s, s2 := b.name("s"), b.name("t")
	long := strings.Repeat(unit, units)
	quoted := string(jsonValue(long))
	switch src {
	case "lit":
		pc.consts = append(pc.consts, "const "+s+" = "+quoted, fmt.Sprintf("const %s = %s.repeat(%d)", s2, string(jsonValue(unit)), units))
	case "repeat":
		pc.consts = append(pc.consts, fmt.Sprintf("const %s = %s.repeat(%d)", s, string(jsonValue(unit)), units), fmt.Sprintf("const %s = %s.repeat(%d)", s2, string(jsonValue(unit)), units))
	default:
		b.addVar(s, "string", long)
		pc.consts = append(pc.consts, fmt.Sprintf("const %s = %s.repeat(%d)", s2, string(jsonValue(unit)), units))
	}
	many := func(x string) string { return "[" + joinN(refs, ", ", func(int) string { return x }) + "]" }
	alt := func(i int) string {
		if i%2 == 0 {
			return s
		}
		return s2
	}
	switch use {
	case "list":
		pc.expr = many(s)
	case "join":
		pc.expr = many(s) + ".join(" + pick(b.r, []string{s, `","`}) + ")"
	case "repeat":
		pc.expr = fmt.Sprintf("%s.repeat(%d)", s, refs)
	case "split":
		pc.expr = "len(" + s + ".split(" + pick(b.r, []string{`""`, string(jsonValue(unit))}) + "))"
	case "replaceAll":
		pc.expr = s + ".replaceAll(" + string(jsonValue(unit)) + ", " + pick(b.r, []string{s, `"yy"`}) + ")"
	case "startsWith":
		pc.expr = many(s + ".startsWith(" + s2 + ")")
	case "sort":
		pc.expr = "[" + joinN(refs, ", ", alt) + "].sort()"
	case "template":
		pc.expr = "`" + strings.Repeat("${"+s+"}", refs) + "`"
	case "mapkey":
		pc.expr = many("{[" + s + "]: 1}[" + s2 + "]")
	case "eq":
		pc.expr = many(s + " == " + s2)
	case "unique":
		pc.expr = "len([" + joinN(refs, ", ", alt) + "].unique())"
	case "indexOf":
		pc.expr = many(s + ".indexOf(" + s2 + ")")
	case "in":
		pc.expr = "(" + s + " in " + many(s2) + ")"
	case "concat":
		// Past MaxChain links the sum is const lines.
		pc.expr = "len(" + b.opChain(&pc, "q", alt(0), refs-1, func(i int) string { return " + " + alt(i+1) }, b.over()) + ")"
	case "len":
		pc.expr = many("len(" + s + ")")
	case "groupBy":
		pc.expr = "[" + joinN(refs, ", ", alt) + "].groupBy(z => z)"
	case "json":
		b.groups["json"] = true
		pc.expr = "len(json.stringify(" + many(s) + "))"
	case "match":
		pc.expr = "match " + s2 + " { " + quoted + " => 1, _ => 0 }"
	}
	pc.export = &ref{name: s, kind: "string"}
	return pc
}

// buildShared builds a value by doubling, at run time, and makes it the
// result, the data of fail, a field of the result, or the subject of the
// JSON text, string or a template, so that what writes the result is
// measured.
func buildShared(b *sb, p *Part) piece {
	depth, leafLen := p.Sizes[0], p.Sizes[1]
	container := pick(b.r, []string{"list", "rec", "mixed"})
	leaf := pick(b.r, []string{"num", "str", "long", "null", "rec", "ref"})
	use := b.pickOK([]string{"result", "result", "fail", "trycatch", "wrap", "json", "string", "template", "lenjson", "listof"}, func(u string) bool {
		switch u {
		case "fail", "trycatch":
			return b.off.has("fail")
		case "json":
			return !b.off.F6 && b.off.has("json.stringify")
		case "lenjson":
			return !b.off.F6 && b.off.has("len", "json.stringify")
		case "string":
			return b.off.has("string")
		}
		return true
	})
	pc := piece{desc: "shared " + use + " " + container + " " + leaf, kind: "any"}
	// The value is doubled by const lines, so the checker sees its whole
	// type, or by a typed callback of reduce at run time, so it sees any.
	var a string
	// The callback is typed by F16's annotations.
	if b.r.IntN(3) == 0 && !b.off.F16 && b.off.has("range", "reduce") {
		a = b.name("a")
		pc.desc = "shared " + use + " reduce " + leaf
		pc.consts = append(pc.consts, fmt.Sprintf("const %s = range(%d).reduce((acc: any, i: int): any => [acc, acc], %s)", a, depth, b.leafText(leaf, leafLen)))
	} else {
		a = b.doublingChain(&pc, "a", container, b.leafText(leaf, leafLen), depth)
	}
	switch use {
	case "result":
		pc.expr = a
	case "fail":
		pc.expr = `fail("shared", ` + a + `)`
	case "trycatch":
		pc.expr = `try { fail("shared", ` + a + `) } catch (e) { e }`
	case "wrap":
		pc.expr = "{data: " + a + ", n: 1}"
	case "json":
		b.groups["json"] = true
		pc.expr = "json.stringify(" + a + ")"
	case "string":
		pc.expr = "string(" + a + ")"
	case "template":
		pc.expr = "`${" + a + "}`"
	case "lenjson":
		b.groups["json"] = true
		pc.expr = "len(json.stringify(" + a + "))"
	case "listof":
		pc.expr = "[" + a + ", " + a + "]"
	}
	pc.export = &ref{name: a, kind: "record"}
	if container == "list" {
		pc.export.kind = "list"
	}
	return pc
}
