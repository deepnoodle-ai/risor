package syntax

import (
	"fmt"
	"math/rand"
	"runtime/debug"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

// TestChainLinks tests the limit of 256 links of a chain of the tree
// (01-language.md 13.3): parentheses and braces have no node, so they
// neither add a link nor end a chain; the node that is link 257 is
// nesting-exceeded, template chain.
func TestChainLinks(t *testing.T) {
	const l = MaxLinks
	rep := strings.Repeat
	for _, src := range []string{
		rep("1 + ", l) + "1",
		rep("1 * ", l) + "1",
		rep("c || ", l) + "c",
		rep("c && ", l) + "c",
		rep("z ?? ", l) + "z",
		"x" + rep(" as int", l),
		"x" + rep(" as int", l-1) + " < 1",
		"x" + rep(".a", l),
		"x" + rep(".f()", l-1) + "?.[0]",
		"x[*]" + rep(".a", l-1),
		"x[*]" + rep(".a", 10) + "[*]" + rep(".a", l),
		rep("c ? 1 : ", l) + "2",
		"if (c) { 1 }" + rep(" else if (c) { 1 }", l-1) + " else { 2 }",
		"(" + rep("1 + ", 127) + "1) + " + rep("1 + ", 128) + "1",
		// Each chain alone: a Mul in each term of an Add, a right operand,
		// an argument, an index, a first result, a branch with a const
		// line, a Rel under an Equal, and the x of an OptChain.
		rep("1 * 1 + ", l) + "1 * 1",
		"1 + (" + rep("1 + ", l) + "1)",
		"x" + rep(".a", l-1) + ".f(y" + rep(".a", l) + ")",
		"x" + rep(".a", l-1) + "[y" + rep(".a", l) + "]",
		"c ? " + rep("c ? 1 : ", l) + "2 : " + rep("c ? 1 : ", l-1) + "3",
		"if (c) { 1 }" + rep(" else if (c) { 1 }", l-1) + " else { const k = 1; if (c) { k }" + rep(" else if (c) { 1 }", l-1) + " else { 2 } }",
		"x" + rep(" is int", l) + " == true",
		"(z?.a" + rep(".a", l-1) + ")" + rep(".a", l),
		// Chains of 256 joined by a link of another kind: a deep tree.
		joined(rep(" + 1", 4*l), l, "1", func(g string) string { return "[" + g + "][0]" }),
		joined(rep(" + 1", 4*l), l, "1", func(g string) string { return "(" + g + ") * 1" }),
	} {
		parse(t, src)
	}
	cols := utf8.RuneCountInString
	end := func(s string) int { return cols(s) + 1 }
	steps257 := "x" + rep(".a", l-1) + "[*].a"
	for _, c := range []struct {
		src        string
		start, end int // the columns of the node that is link 257
	}{
		{"1" + rep(" + 1", l+1), 1, end("1" + rep(" + 1", l+1))},
		{"1" + rep(" - 1", l+2), 1, end("1" + rep(" - 1", l+1))},
		{"(1" + rep(" + 1", 128) + ")" + rep(" + 1", 129), 1, end("(1" + rep(" + 1", 128) + ")" + rep(" + 1", 129))},
		{"x" + rep(" as int", l) + " < 1", 1, end("x" + rep(" as int", l) + " < 1")},
		{"(x" + rep(" as int", l) + ") is int", 1, end("(x" + rep(" as int", l) + ") is int")},
		{"x" + rep(".a", l+2), 1, end("x" + rep(".a", l+1))},
		{"x[*]" + rep(".a", l+3), 1, end("x[*]" + rep(".a", l))},
		{steps257 + ".b", 1, end(steps257)},
		{"x[*][*]" + rep(".a", l+1), 1, end("x[*][*]" + rep(".a", l+1))},
		{"(x" + rep(".a", 200) + ")" + rep(".a", 57), 1, end("(x" + rep(".a", 200) + ")" + rep(".a", 57))},
		{rep("c ? 1 : ", l+1) + "2", 1 + 8*l, end(rep("c ? 1 : ", l+1) + "2")},
		{rep("c ? 1 : ", 100) + "(" + rep("c ? 1 : ", l-99) + "2)", 1 + 8*l + 1, end(rep("c ? 1 : ", l+1)+"2") + 1},
		// Of two chains too long, the one whose link 257 starts first; of
		// two that start together, the one that ends first.
		{"[x" + rep(".a", l+1) + ", " + rep("1 + ", l+1) + "1]", 2, end("[x" + rep(".a", l+1))},
		{"x" + rep(".a", l+1) + rep(" + 1", l+1), 1, end("x" + rep(".a", l+1))},
		{"x" + rep(".a", l) + rep(" + 1", l+1) + " + x" + rep(".a", l+1), 1, end("x" + rep(".a", l) + rep(" + 1", l+1))},
	} {
		f := NewFile(c.src)
		_, err := Parse(f)
		assert.NotNil(t, err, c.src)
		assert.Equal(t, err.Code, "nesting-exceeded", c.src)
		assert.Equal(t, err.Template, "chain", c.src)
		assert.Equal(t, f.Span(err.Start, err.End).Array(), [4]int{1, c.start, 1, c.end}, c.src)
		assert.Equal(t, err.Diagnostic(f).Message, "this chain has more than the limit of 256 links")
	}
	// The count is made when the text has parsed: another diagnostic,
	// later in the text, comes first.
	code, span := failure("1" + rep(" + 1", l+1) + " + )")
	assert.Equal(t, code, "unexpected-token")
	assert.Equal(t, span[1], cols("1"+rep(" + 1", l+1))+4)
	// In a template, once every part has parsed.
	part := "${{ 1" + rep(" + 1", l+1) + " }}"
	_, err := ParseTemplate(NewTemplateFile("a " + part + " b ${{ x.a }}"))
	assert.Equal(t, err.Code, "nesting-exceeded")
	assert.Equal(t, err.Start, 6)
	_, err = ParseTemplate(NewTemplateFile("a " + part + " b ${{ x. }}"))
	assert.Equal(t, err.Code, "unexpected-token")
}

// joined writes first and links as chains of at most per links: each group
// after the first takes as its first operand wrap of the text before it.
func joined(links string, per int, first string, wrap func(string) string) string {
	parts := strings.SplitAfter(links, "1")
	s := first
	for i, p := range parts {
		if p == "" {
			continue
		}
		if i > 0 && i%per == 0 {
			s = wrap(s)
		}
		s += p
	}
	return s
}

// The parser and the count read a chain of any length within the size of
// a source text with no cost to the stack (13.3 item 8): each is refused at
// link 257, with a stack of 1 MiB.
func TestLongChainsRefused(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(1 << 20))
	n := 200000
	rep := strings.Repeat
	for _, src := range []string{
		rep("1 + ", n) + "1",
		rep("c && ", n) + "c",
		rep("z ?? ", n) + "z",
		"x" + rep(" as int", n),
		"x" + rep(".f()", n),
		"x" + rep("?.a", n),
		"x[*]" + rep(".a", n),
		rep("c ? 1 : ", n) + "2",
		"if (c) { 1 }" + rep(" else if (c) { 1 }", n/4) + " else { 2 }",
	} {
		_, err := Parse(NewFile(src))
		assert.NotNil(t, err, src[:20])
		assert.Equal(t, err.Code, "nesting-exceeded", src[:20])
		assert.Equal(t, err.Template, "chain", src[:20])
	}
}

// parseUncounted parses a text as Parse does, without the count of 13.3.
func parseUncounted(src string) *Program {
	f := NewFile(src)
	toks, lerr := Lex(f)
	if lerr != nil {
		return nil
	}
	p := &parser{toks: toks, tok: toks[0], src: f.src}
	var prog *Program
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(bailout); !ok {
					panic(r)
				}
				prog = nil
			}
		}()
		p.reach()
		prog = p.program()
	}()
	return prog
}

// plainLevels is the level of 3.3 of each operator of levels 2 to 8.
var plainLevels = map[string]int{"??": 2, "||": 3, "&&": 4, "==": 5, "!=": 5,
	"<": 6, "<=": 6, ">": 6, ">=": 6, "in": 6, "not-in": 6, "+": 7, "-": 7, "*": 8, "/": 8, "%": 8}

// plainLinks257 is the span of each node that is link 257 of a chain, by
// the table of 13.3 read node by node: the links below a link of operators
// or of steps are counted for each node apart, and a conditional is one
// more than the conditional whose else it is.
func plainLinks257(root Node) []Span {
	condLink := map[*Cond]int{}
	var all []Node
	Walk(root, func(n Node) bool {
		all = append(all, n)
		if c, ok := n.(*Cond); ok {
			k := max(condLink[c], 1)
			condLink[c] = k
			if e, ok := c.Else.(*Cond); ok {
				condLink[e] = k + 1
			}
		}
		return true
	})
	level := func(n Node) int {
		switch n := n.(type) {
		case *As:
			return 6
		case *Binary:
			return plainLevels[n.Op]
		}
		return 0
	}
	left := func(n Node) Node {
		switch n := n.(type) {
		case *As:
			return n.X
		case *Binary:
			return n.X
		}
		return nil
	}
	// step is the x of a step, and the links the step counts.
	step := func(n Node) (Node, int, bool) {
		switch n := n.(type) {
		case *Member:
			return n.X, 1, n.X != nil
		case *Index:
			return n.X, 1, n.X != nil
		case *MethodCall:
			return n.X, 1, true
		case *Each:
			return n.X, 1 + len(n.Reads), n.X != nil
		}
		return nil, 0, false
	}
	var hits []Span
	for _, n := range all {
		if lv := level(n); lv > 0 {
			k := 1
			for x := left(n); x != nil && level(x) == lv; x = left(x) {
				k++
			}
			if k == 257 {
				hits = append(hits, n.Span())
			}
		}
		if x, _, ok := step(n); ok {
			below := 0
			for y := x; ; {
				yx, c, ok := step(y)
				if !ok {
					break
				}
				below += c
				y = yx
			}
			if below+1 == 257 {
				hits = append(hits, n.Span())
			}
			if e, ok := n.(*Each); ok {
				for i, r := range e.Reads {
					if below+1+i+1 == 257 {
						hits = append(hits, r.Span())
					}
				}
			}
		}
		if e, ok := n.(*Each); ok && e.X == nil && len(e.Reads) >= 257 {
			hits = append(hits, e.Reads[256].Span())
		}
		if c, ok := n.(*Cond); ok && condLink[c] == 257 {
			hits = append(hits, c.Span())
		}
	}
	return hits
}

// chainGen writes programs whose chains are near 256 links, of every kind,
// with parentheses and braces that do not end them and nodes that do.
type chainGen struct {
	r     *rand.Rand
	depth int
}

func (g *chainGen) n() int {
	if g.r.Intn(4) == 0 {
		return g.r.Intn(20)
	}
	return 245 + g.r.Intn(20)
}

func (g *chainGen) atom() string {
	return []string{"1", "c", "x", "z", "y.a", "f(x)"}[g.r.Intn(6)]
}

// operand is a primary, or a chain of its own in parentheses.
func (g *chainGen) operand() string {
	if g.depth < 2 && g.r.Intn(150) == 0 {
		g.depth++
		defer func() { g.depth-- }()
		return "(" + g.expr() + ")"
	}
	if g.r.Intn(150) == 0 {
		return g.steps()
	}
	return g.atom()
}

func (g *chainGen) ops() string {
	set := [][]string{{" + ", " - "}, {" * ", " / "}, {" || "}, {" && "}, {" ?? "}}[g.r.Intn(5)]
	s := g.operand()
	if g.r.Intn(4) == 0 {
		s = g.steps()
	}
	wraps := 0
	for i, n := 0, g.n(); i < n; i++ {
		switch {
		case wraps < 6 && g.r.Intn(40) == 0:
			s, wraps = "("+s+")", wraps+1
		case wraps < 6 && g.r.Intn(150) == 0:
			s, wraps = "["+s+"][0]", wraps+1
		}
		s += set[g.r.Intn(len(set))] + g.operand()
	}
	return s
}

func (g *chainGen) rel() string {
	s := "x"
	wraps := 0
	for i, n := 0, g.n(); i < n; i++ {
		if wraps < 6 && g.r.Intn(40) == 0 {
			s, wraps = "("+s+")", wraps+1
		}
		s += []string{" as int", " is int"}[g.r.Intn(2)]
	}
	if g.r.Intn(2) == 0 {
		s += " < 1"
	}
	return s
}

func (g *chainGen) steps() string {
	s := "x"
	// Mostly the reads of projections, with no parenthesis, which would
	// end a projection.
	// Or the reads of one later star, a chain of their own.
	proj := g.r.Intn(3) == 0
	later := proj && g.r.Intn(3) == 0
	switch {
	case later:
		s = "x[*][*]"
	case proj:
		s = "x[*]"
	}
	wraps := 0
	for i, n := 0, g.n(); i < n; i++ {
		if !proj && wraps < 6 && g.r.Intn(40) == 0 {
			s, wraps = "("+s+")", wraps+1
		}
		if proj {
			switch k := g.r.Intn(80); {
			case k == 0 && !later:
				s += "[*]"
			case k == 1 && !later:
				s += "?.[*]"
			case k == 2:
				s += ".f()"
			default:
				s += []string{".a", "[0]", "?.a", "?.[0]"}[k%4]
			}
			continue
		}
		k := g.r.Intn(20)
		switch {
		case k < 2:
			s += []string{"[*]", "?.[*]"}[k]
		default:
			s += []string{".a", "[0]", ".f()", "?.a", "?.[0]", "?.f()", ".a", ".a"}[k%8]
		}
	}
	return s
}

func (g *chainGen) cond() string {
	var b strings.Builder
	closers := ""
	opens := 0
	for i, n := 0, g.n(); i < n; i++ {
		b.WriteString("c ? ")
		if g.depth < 2 && g.r.Intn(40) == 0 {
			g.depth++
			b.WriteString(g.cond()) // a first result is a run of its own
			g.depth--
		} else {
			b.WriteString(g.operand())
		}
		b.WriteString(" : ")
		switch {
		case opens < 6 && g.r.Intn(40) == 0:
			b.WriteString("(")
			closers, opens = ")"+closers, opens+1
		case opens < 6 && g.r.Intn(150) == 0:
			b.WriteString("[")
			closers, opens = "][0]"+closers, opens+1
		}
	}
	b.WriteString(g.atom() + closers)
	return b.String()
}

func (g *chainGen) ifRun() string {
	var b strings.Builder
	b.WriteString("if (c) { 1 }")
	closers := ""
	opens := 0
	for i, n := 0, g.n(); i < n; i++ {
		switch {
		case opens < 6 && g.r.Intn(40) == 0:
			b.WriteString(" else { if (c) { 1 }")
			closers, opens = " }"+closers, opens+1
		case opens < 6 && g.r.Intn(150) == 0:
			b.WriteString(" else { const k = 1; if (c) { k }")
			closers, opens = " }"+closers, opens+1
		default:
			b.WriteString(" else if (c) { 1 }")
		}
	}
	b.WriteString(" else { 2 }" + closers)
	return b.String()
}

func (g *chainGen) expr() string {
	switch g.r.Intn(4) {
	case 0:
		return g.ops()
	case 1:
		return g.rel()
	case 2:
		return g.steps()
	}
	return g.cond()
}

func (g *chainGen) program() string {
	var b strings.Builder
	for i, n := 0, g.r.Intn(2); i < n; i++ {
		fmt.Fprintf(&b, "const v%d = %s;\n", i, g.ifRun())
	}
	items := make([]string, 1+g.r.Intn(2))
	for i := range items {
		items[i] = g.expr()
	}
	b.WriteString("[" + strings.Join(items, ", ") + "]")
	return b.String()
}

// The count of 13.3, which walks each chain once from its outermost node,
// finds the node the table of 13.3 read node by node finds, over random
// programs.
func TestChainCountMatchesPlainRule(t *testing.T) {
	g := &chainGen{r: rand.New(rand.NewSource(1333))}
	parsed, over := 0, 0
	for trial := 0; trial < 120; trial++ {
		src := g.program()
		prog := parseUncounted(src)
		if prog == nil {
			continue
		}
		parsed++
		hits := plainLinks257(prog)
		var want *Span
		for i := range hits {
			h := hits[i]
			if want == nil || h.Start < want.Start || (h.Start == want.Start && h.End < want.End) {
				want = &h
			}
		}
		got := chainError(prog)
		if want == nil {
			assert.True(t, got == nil, "trial %d: no chain is too long, but %v", trial, got)
			continue
		}
		over++
		assert.True(t, got != nil, "trial %d: want %v", trial, *want)
		assert.Equal(t, Span{got.Start, got.End}, *want, "trial %d", trial)
		if trial%8 == 0 { // and Parse gives it
			_, perr := Parse(NewFile(src))
			assert.True(t, perr != nil && perr.Template == "chain", "trial %d", trial)
		}
	}
	t.Logf("%d programs parsed, %d with a chain too long", parsed, over)
	assert.True(t, parsed > 110 && over > 30 && parsed-over > 20)
}
