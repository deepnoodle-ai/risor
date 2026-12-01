package gen

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/risor/fuzz/internal/ast"
)

// The fixed limits of the language: a chain has at most 256 links
// (01-language.md 13.3), a union at most 256 variants (f05-unions.md 2.6),
// and a map literal at most 32 spreads and computed keys (05-types.md 20.9).
// These tests check that the generators keep inside them, but for a small
// share of cases just over one.

// bare gives the node under any parentheses, and the result of a block with
// no const line, which the printer writes in parentheses: neither has a node.
func bare(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.Paren:
			e = x.X
		case *ast.Block:
			if len(x.Consts) > 0 {
				return e
			}
			e = x.Result
		default:
			return e
		}
	}
}

// linkLevel gives the level of the chain of operators e is a link of, or 0:
// a Binary of levels 2 to 8, or an As, which is of level 6
// (f04-conversion.md 2.8 item 4).
func linkLevel(e ast.Expr) int {
	switch e := e.(type) {
	case *ast.Binary:
		if l := ast.BinaryLevel(e.Op); l >= ast.LevelCoal && l <= ast.LevelMul {
			return l
		}
	case *ast.As:
		return ast.LevelRel
	}
	return 0
}

// stepOf gives the x of a step (a Member, an Index, a MethodCall, or a star,
// which is an Each with an x), and whether e is one.
func stepOf(e ast.Expr) (ast.Expr, bool) {
	switch e := e.(type) {
	case *ast.Member:
		return e.X, true
	case *ast.Index:
		return e.X, true
	case *ast.MethodCall:
		return e.X, true
	case *ast.Star:
		return e.X, true
	}
	return nil, false
}

// isCond says whether e is a conditional: a ? : or an if.
func isCond(e ast.Expr) bool {
	switch e.(type) {
	case *ast.Cond, *ast.If:
		return true
	}
	return false
}

// chainCount counts the chains of a tree as 01-language.md 13.3 does. An
// optional step counts as a step: where the printer would put such a chain
// in parentheses, an OptChain ends the chain, so the count is never too low.
type chainCount map[ast.Expr]int

// run gives the links of the chain from e: down through x for operators and
// steps, and through else for conditionals.
func (cc chainCount) run(e ast.Expr) int {
	e = bare(e)
	if n, ok := cc[e]; ok {
		return n
	}
	n := 0
	switch {
	case linkLevel(e) > 0:
		var x ast.Expr
		switch e := e.(type) {
		case *ast.Binary:
			x = e.X
		case *ast.As:
			x = e.X
		}
		n = 1
		if linkLevel(bare(x)) == linkLevel(e) {
			n += cc.run(x)
		}
	case isCond(e):
		var els ast.Expr
		switch e := e.(type) {
		case *ast.Cond:
			n, els = 1, e.Else
		case *ast.If:
			// A branch with a const line is never part of the chain.
			n = len(e.Tests)
			if len(e.Else.Consts) == 0 {
				els = e.Else.Result
			}
		}
		if els != nil && isCond(bare(els)) {
			n += cc.run(els)
		}
	default:
		if x, ok := stepOf(e); ok {
			n = 1
			if _, ok := stepOf(bare(x)); ok {
				n += cc.run(x)
			}
		}
	}
	cc[e] = n
	return n
}

// longestChain gives the links of the longest chain of a program.
func longestChain(p *ast.Program) int {
	cc := chainCount{}
	most := 0
	slots, _ := ast.Sites(p)
	for _, s := range slots {
		most = max(most, cc.run(*s))
	}
	return most
}

// mostMerges gives the most spreads and computed keys of one map literal of
// a program.
func mostMerges(p *ast.Program) int {
	most := 0
	slots, _ := ast.Sites(p)
	for _, s := range slots {
		if m, ok := (*s).(*ast.Map); ok {
			n := 0
			for _, e := range m.Entries {
				if e.Kind == ast.EntrySpread || e.Kind == ast.EntryComputed {
					n++
				}
			}
			most = max(most, n)
		}
	}
	return most
}

func TestChainCount(t *testing.T) {
	id := func(s string) ast.Expr { return &ast.Ident{Name: s} }
	sum := id("a")
	for range 9 {
		sum = &ast.Binary{Op: "+", X: sum, Y: id("b")}
	}
	steps := id("x")
	for range 5 {
		steps = &ast.MethodCall{X: &ast.Star{X: steps}, Name: "map"}
	}
	var cond ast.Expr = id("e")
	for range 4 {
		cond = &ast.Cond{Test: id("c"), Then: id("t"), Else: &ast.Paren{X: cond}}
	}
	ifs := &ast.If{Tests: []ast.Expr{id("a"), id("b")}, Then: []*ast.Branch{{Result: id("x")}, {Result: id("y")}}, Else: &ast.Branch{Result: cond}}
	for _, tc := range []struct {
		e    ast.Expr
		want int
	}{
		{sum, 9},
		{&ast.Binary{Op: "*", X: sum, Y: id("c")}, 9}, // another level: a chain of one
		{&ast.As{Form: "as", X: &ast.Binary{Op: "<", X: id("a"), Y: id("b")}, Type: "any"}, 2},
		{&ast.Binary{Op: "+", X: id("a"), Y: sum}, 9}, // a right operand is a chain of its own
		{steps, 10},
		{cond, 4},
		{ifs, 6},
		{&ast.If{Tests: ifs.Tests, Then: ifs.Then, Else: &ast.Branch{Consts: []*ast.Const{{Pat: &ast.NamePat{Name: "q"}, Value: id("q")}}, Result: cond}}, 4},
	} {
		if got := longestChain(&ast.Program{Result: tc.e}); got != tc.want {
			t.Errorf("%s: %d links, want %d", ast.PrintExpr(tc.e), got, tc.want)
		}
	}
}

// Most flat chains are within the limit, one in twenty is just over it, and
// one in twenty is long, for the parser's stack.
func TestFlatChain(t *testing.T) {
	lib := loadLib(t)
	classes := map[string]int{}
	total := 0
	for i := range 800 {
		c := Generate(lib, Options{Typed: 1, FlatShare: 100, LimitShare: -1}, 7, 0, i)
		if c.Returns != "" {
			continue
		}
		total++
		switch n := longestChain(c.Prog); {
		case n == MaxChain+1:
			classes["over"]++
		case n >= flatLongMin && n <= flatLongMax:
			classes["long"]++
		case n == MaxChain:
			classes["most"]++
		case n >= MaxChain/2 && n < MaxChain:
			classes["within"]++
		default:
			t.Fatalf("case %d: a flat chain of %d links", i, n)
		}
	}
	for k, lo := range map[string]float64{"over": 0.02, "long": 0.02, "most": 0.1, "within": 0.5} {
		if share := float64(classes[k]) / float64(total); share < lo {
			t.Errorf("%s: %d of %d flat chains", k, classes[k], total)
		}
	}
	if share := float64(classes["over"]+classes["long"]) / float64(total); share > 0.16 {
		t.Errorf("%.0f%% of flat chains are over the limit", 100*share)
	}
	c := Generate(lib, Options{Typed: 1, FlatShare: -1}, 7, 0, 0)
	if n := longestChain(c.Prog); n >= MaxChain/2 {
		t.Fatalf("a flat chain with FlatShare -1: %d links", n)
	}
}

// The other cases of the differential mode keep inside the limits of chains
// and of merges.
func TestDifferentialWithinLimits(t *testing.T) {
	lib := loadLib(t)
	for i := range 3000 {
		c := Generate(lib, Options{FlatShare: -1}, 13, 1, i)
		if c.Prog == nil {
			continue // mangled: text only
		}
		if n := longestChain(c.Prog); n > MaxChain {
			t.Fatalf("%s: a chain of %d links", c.Name, n)
		}
		if n := mostMerges(c.Prog); n > MaxMerges {
			t.Fatalf("%s: a map literal with %d merges", c.Name, n)
		}
	}
}

// opChain and condChain write a chain as it is within the limit, and as
// const lines of at most MaxChain links past it; with over, the first line
// has MaxChain+1.
func TestChainHelpers(t *testing.T) {
	b := &sb{seed: 1, pfx: "p0"}
	seg := func(i int) string { return fmt.Sprintf(" && t%d", i) }
	link := func(i int) string { return fmt.Sprintf("c%d ? v%d : ", i, i) }
	ref := func(s string) string { return s }
	for _, tc := range []struct {
		n    int
		over bool
	}{{0, false}, {5, false}, {MaxChain, false}, {MaxChain + 1, false}, {1000, false}, {3, true}, {1000, true}} {
		var pc piece
		e := b.opChain(&pc, "s", "h", tc.n, seg, tc.over)
		m := tc.n
		if tc.over {
			m = max(m, MaxChain+1)
		}
		checkLines(t, "opChain", pc.consts, e, " && ", m, tc.over)
		if !tc.over && tc.n <= MaxChain && (len(pc.consts) > 0 || e != "h"+joinN(tc.n, "", seg)) {
			t.Errorf("opChain of %d links: %q and %d lines", tc.n, e, len(pc.consts))
		}
		pc = piece{}
		e = b.condChain(&pc, "s", tc.n, link, "z", ref, tc.over)
		checkLines(t, "condChain", pc.consts, e, " ? ", m, tc.over)
		// Each line but the last ends at the line written before it, which
		// is the one after it in the chain.
		for k := 1; k < len(pc.consts); k++ {
			prev := strings.Fields(pc.consts[k-1])[1]
			if !strings.HasSuffix(pc.consts[k], " : "+prev) {
				t.Errorf("condChain line %d does not end at %s: %.60s...", k, prev, pc.consts[k])
			}
		}
	}
}

// checkLines checks the lines a chain helper wrote: in all, m links of
// marker, each line at most MaxChain of them, but the first MaxChain+1 with
// over.
func checkLines(t *testing.T, name string, lines []string, e, marker string, m int, over bool) {
	t.Helper()
	sum := strings.Count(e, marker)
	for k, l := range lines {
		n := strings.Count(l, marker)
		sum += n
		limit := MaxChain
		if over && n == MaxChain+1 {
			over, limit = false, MaxChain+1
		}
		if n > limit {
			t.Errorf("%s: line %d has %d links", name, k, n)
		}
	}
	if over {
		t.Errorf("%s: no line just over the limit", name)
	}
	if sum != m {
		t.Errorf("%s: %d links in all, want %d", name, sum, m)
	}
}

var (
	stepRun    = regexp.MustCompile(`(?:\?\.x|\.x|\["x"\])+`)
	stepOne    = regexp.MustCompile(`\?\.x|\.x|\["x"\]`)
	typeLine   = regexp.MustCompile(`(?m)^type \w+ = (.*);$`)
	variantTag = `{k: "`
)

// lineMarkers names, for a part's description, the text that marks one link
// of its chains, or one merge of its map literal, and the limit; one chain
// or one literal stands on each line of a case of that one part. A part of
// union, or of a rectype union tested by ||, that is over has a union over
// the limit, and its lines stay within it: overHere is false.
func lineMarkers(desc string) (markers []string, limit int, overHere bool) {
	prefixes := []struct {
		prefix  string
		markers []string
	}{
		{"spine mix", []string{" && ", " || "}},
		{"spine && ", []string{" && "}},
		{"spine || ", []string{" || "}},
		{"spine ?? ", []string{" ?? "}},
		{"spine ?: ", []string{" ? "}},
		{"spine is ", []string{" is "}},
		{"literal ifchain", []string{"if ("}},
		{"literal spread", []string{"..."}},
		{"literal computed", []string{"[w]: "}},
		{"longstr concat", []string{" + "}},
		{"rectype twin is", []string{" || "}},
		{"rectype twin match", []string{" || "}},
		{"rectype cycle is", []string{" || "}},
		{"rectype cycle match", []string{" || "}},
		{"rectype twin join", []string{" ? "}},
		{"rectype cycle join", []string{" ? "}},
		{"rectype fields isor", []string{" || "}},
		{"rectype clash isor", []string{" || "}},
		{"rectype any isor", []string{" || "}},
		{"union is ", []string{"if ("}},
		{"union ifchain ", []string{"if ("}},
		{"union or ", []string{" || "}},
		{"union and ", []string{" && "}},
	}
	for _, p := range prefixes {
		if strings.HasPrefix(desc, p.prefix) {
			overHere := !strings.HasPrefix(desc, "union") && !strings.HasSuffix(p.prefix, " isor")
			if strings.HasPrefix(desc, "literal spread") || strings.HasPrefix(desc, "literal computed") {
				return p.markers, MaxMerges, overHere
			}
			return p.markers, MaxChain, overHere
		}
	}
	return nil, 0, false
}

// Scaled cases keep inside the limits, but for about one part in twenty
// that has a limited form, which goes just over one limit.
func TestScaledLimits(t *testing.T) {
	parts, overs, checked := 0, 0, 0
	for i := range 2000 {
		c := Generate(nil, Options{ScaledShare: 100}, 17, 0, i)
		over := map[string]bool{}
		for _, d := range c.Shape.Desc {
			parts++
			if strings.HasSuffix(d, " over") {
				overs++
				over[strings.Fields(d)[0]] = true
			}
		}
		// Variants: a union over the limit has MaxVariants+1, in a part of
		// union or rectype that is over.
		var texts []string
		for _, nt := range c.Types {
			texts = append(texts, nt.Type)
		}
		for _, m := range typeLine.FindAllStringSubmatch(c.Source, -1) {
			texts = append(texts, m[1])
		}
		for _, tx := range texts {
			n := strings.Count(tx, variantTag)
			if n > MaxVariants && (n != MaxVariants+1 || !over["union"] && !over["rectype"]) {
				t.Fatalf("%s: a union of %d variants: %s", c.Name, n, c.Shape)
			}
		}
		// Steps: a chain over the limit has MaxChain+1, in a part of chain
		// that is over.
		for _, run := range stepRun.FindAllString(c.Source, -1) {
			n := len(stepOne.FindAllString(run, -1))
			if n > MaxChain && (n != MaxChain+1 || !over["chain"]) {
				t.Fatalf("%s: a chain of %d steps: %s", c.Name, n, c.Shape)
			}
		}
		// The chains and literals of a case of one part, line by line. A
		// part of several unions writes their narrowing on one line.
		if len(c.Shape.Parts) != 1 {
			continue
		}
		d := c.Shape.Desc[0]
		markers, limit, overHere := lineMarkers(d)
		if markers == nil || strings.HasPrefix(d, "union") && len(texts) > 1 {
			continue
		}
		checked++
		wantOver := overHere && strings.HasSuffix(d, " over")
		seenOver := false
		for _, l := range strings.Split(c.Source, "\n") {
			n := 0
			for _, m := range markers {
				n += strings.Count(l, m)
			}
			switch {
			case n == limit+1 && wantOver && !seenOver:
				seenOver = true
				// In a mix the && bind tighter: only the || are links.
				if strings.HasPrefix(d, "spine mix") && strings.Count(l, " || ") != limit+1 {
					t.Fatalf("%s: a mix just over the limit has %d links of ||", c.Name, strings.Count(l, " || "))
				}
			case n > limit:
				t.Fatalf("%s: a line with %d of %q: %s", c.Name, n, markers, c.Shape)
			}
		}
		if wantOver != seenOver {
			t.Fatalf("%s: over %v, but a line just over the limit %v: %s", c.Name, wantOver, seenOver, c.Shape)
		}
	}
	if checked < 300 {
		t.Errorf("only %d cases checked line by line", checked)
	}
	// About one part in twenty of those with a limited form goes over.
	if share := float64(overs) / float64(parts); share < 0.01 || share > 0.06 {
		t.Errorf("%d of %d parts are over a limit", overs, parts)
	}
}
