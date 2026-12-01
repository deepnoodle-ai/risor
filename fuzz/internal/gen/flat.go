package gen

import "github.com/deepnoodle-ai/risor/fuzz/internal/ast"

// The lengths of a flat chain, in links of 01-language.md 13.3. Most chains
// are within the limit of MaxChain links, so they parse and every part of an
// implementation walks them; about one in six of those has MaxChain links, the
// most allowed. One flat chain in twenty has MaxChain+1 links, just over the
// limit, so the implementations are compared on the refusal. One in twenty
// has 1,000 to 20,000 links: the parser and the count of 13.3 must read it
// with no cost to the stack (13.3 item 8) before they refuse it.
const (
	flatLongMin = 1_000
	flatLongMax = 20_000
)

// flatLen draws the length of the first chain of a flat chain.
func (g *Gen) flatLen() int {
	switch x := g.r.IntN(20); {
	case x == 0:
		return MaxChain + 1
	case x == 1:
		return flatLongMin + g.r.IntN(flatLongMax-flatLongMin+1)
	case x < 5:
		return MaxChain
	}
	return g.withinLen()
}

// withinLen draws a length within the limit, from half of it to all of it.
func (g *Gen) withinLen() int { return MaxChain/2 + g.r.IntN(MaxChain/2+1) }

// levelSixRun gives the links that x adds to a chain of operators of level
// 6 whose last link has x as its left operand: an As, or a Binary of level
// 6, continues it (f04-conversion.md 2.8 item 4). Parentheses have no node.
func levelSixRun(x ast.Expr) int {
	n := 0
	for {
		switch e := x.(type) {
		case *ast.Paren:
			x = e.X
			continue
		case *ast.Block:
			if len(e.Consts) == 0 {
				x = e.Result
				continue
			}
		case *ast.As:
			n++
			x = e.X
			continue
		case *ast.Binary:
			if ast.BinaryLevel(e.Op) == ast.LevelRel {
				n++
				x = e.X
				continue
			}
		}
		return n
	}
}

// flatChain wraps x in a long chain that opens no level of nesting, so its
// length must cost an implementation no stack (01-language.md 13.1 and 13.2
// item 6). The value of the chain is x in two lists, or x itself for a chain
// of as alone.
//
// The links are of three kinds. The receiver of a method call is no level
// (13.1). A star's level ends with its projection, which the call of map
// ends (f07-queries.md 2.5). An as opens a level for its type only
// (f04-conversion.md 2.8). The chain mixes the first two, and ends in a run
// of as. The calls of map are one chain of steps, in which a call on a star
// counts two links: the call, and the Each (f07-queries.md 2.5 item 5). The
// run of as after them is a chain of its own, of level 6, always within the
// limit; a run of as alone is the first chain, and counts the level-6 run of
// x too.
func (g *Gen) flatChain(x ast.Expr) ast.Expr {
	r := g.r
	f4, f7 := !g.opts.NoF4, !g.opts.NoF7
	links := g.flatLen()
	if f4 && r.IntN(3) == 0 {
		// as alone, on the value itself.
		for i, n := 0, max(1, links-levelSixRun(x)); i < n; i++ {
			x = &ast.As{Form: "as", X: x, Type: "any"}
		}
		return x
	}
	one := func(e ast.Expr) ast.Expr { return &ast.List{Items: []ast.Item{{X: e}}} }
	x = one(one(x))
	v := g.fresh("v")
	same := func() ast.Expr { return &ast.Lambda{Bare: v, Body: &ast.Ident{Name: v}} }
	stars := 0
	if f7 {
		stars = r.IntN(3) // of every 2 calls: none, one or both are on a star
	}
	for i, count := 0, 0; count < links; i++ {
		recv := x
		count++
		if i%2 < stars && count < links {
			recv = &ast.Star{X: x}
			count++
		}
		x = &ast.MethodCall{X: recv, Name: "map", Args: []ast.Expr{same()}}
	}
	if f4 && r.IntN(2) == 0 {
		for i, n := 0, g.withinLen(); i < n; i++ {
			x = &ast.As{Form: "as", X: x, Type: "any"}
		}
	}
	return x
}
