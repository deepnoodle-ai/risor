package syntax

import "github.com/deepnoodle-ai/risor/go/v3/internal/diag"

// MaxLinks is the most links of one chain of the tree (01-language.md
// 13.3), the parse's number. A host may set a lower limit, which the check
// applies (05-types.md 20.9).
const MaxLinks = 256

// The chains of 13.3, as the node a child continues: a child that is the
// x of a Binary of level 2 to 8, or of an As, continues a chain of that
// level (chainLevel); the x of a step continues a chain of steps; the else
// of a Cond, a run of conditionals; a read of a projection is counted by
// the chain of its Each (F7 2.5 item 5).
const (
	contNone  = 0
	contSteps = 100 + iota
	contConds
	contRead
)

// chainLevel is the level of 3.3 of a Binary or an As that is a link of a
// chain of operators, or 0.
func chainLevel(n Node) int {
	switch n := n.(type) {
	case *As:
		return 6 // F4 2.x item 4: a link of the chain of level 6
	case *Binary:
		switch n.Op {
		case "??":
			return 2
		case "||":
			return 3
		case "&&":
			return 4
		case "==", "!=":
			return 5
		case "<", "<=", ">", ">=", "in", "not-in":
			return 6
		case "+", "-":
			return 7
		case "*", "/", "%":
			return 8
		}
	}
	return 0
}

// stepX is the x of a step of a chain of steps, or nil when n is no step:
// a Member, an Index, a MethodCall, or an Each that has an x.
func stepX(n Node) Node {
	switch n := n.(type) {
	case *Member:
		return n.X
	case *Index:
		return n.X
	case *MethodCall:
		return n.X
	case *Each:
		return n.X
	}
	return nil
}

// chainError is the diagnostic of 13.3 for a tree with a chain of more than
// MaxLinks links, or nil: nesting-exceeded, template chain, at the node that
// is link 257; of several, the one whose span starts first, then the one
// that ends first (13.3 item 2).
func chainError(roots ...Node) *Error {
	best := ChainOver(MaxLinks, roots...)
	if best == nil {
		return nil
	}
	sp := best.Span()
	return &Error{Code: diag.CodeNestingExceeded, Start: sp.Start, End: sp.End,
		Message: "this chain has more than the limit of 256 links", Template: "chain"}
}

// ChainOver is the node that is link limit+1 of a chain of the tree, or nil
// when no chain has more than limit links (01-language.md 13.3); of
// several, the one whose span starts first, then the one that ends first
// (13.3 item 2). limit is from 1 to MaxLinks: the parse passes MaxLinks,
// and the check a lower limit of the host (05-types.md 20.9). The tree is
// walked with a stack of its own, and each chain from its outermost node,
// once, so the count costs no Go stack and work that grows as the tree
// (13.3 item 8). The child that continues a chain is pushed first, so the
// stack holds the other children of the nodes open, not those of a whole
// chain.
func ChainOver(limit int, roots ...Node) Node {
	type entry struct {
		n    Node
		cont int
	}
	var best Node
	found := func(n Node) {
		if best == nil {
			best = n
			return
		}
		a, b := n.Span(), best.Span()
		if a.Start < b.Start || (a.Start == b.Start && a.End < b.End) {
			best = n
		}
	}
	var stack []entry
	for i := len(roots) - 1; i >= 0; i-- {
		if roots[i] != nil {
			stack = append(stack, entry{roots[i], contNone})
		}
	}
	var kids []Node
	for len(stack) > 0 {
		e := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n := e.n
		switch {
		case chainLevel(n) > 0 && e.cont != chainLevel(n):
			// The outermost link of a chain of operators; the links are
			// counted from the innermost, so link 257 is the node that has
			// 256 links below it.
			l := chainLevel(n)
			links := 0
			for x := n; x != nil && chainLevel(x) == l; x = operandX(x) {
				links++
			}
			if links > limit {
				x := n
				for k := links; k > limit+1; k-- {
					x = operandX(x)
				}
				found(x)
			}
		case stepX(n) != nil && e.cont != contSteps && e.cont != contRead:
			// The outermost step of a chain of steps; the links are
			// counted from the innermost, an Each and then its reads.
			links := 0
			for x := n; x != nil && stepX(x) != nil; x = stepX(x) {
				links += stepLinks(x)
			}
			if links > limit {
				// The links of a step and those below it: the first step,
				// from the outermost, whose own link is 257 or less holds
				// link 257, itself or in its reads.
				for x := n; ; x = stepX(x) {
					own := links - stepLinks(x) + 1
					if own <= limit+1 {
						if own == limit+1 {
							found(x)
						} else {
							found(x.(*Each).Reads[limit-own])
						}
						break
					}
					links -= stepLinks(x)
				}
			}
		case e.cont != contConds:
			if c, ok := n.(*Cond); ok {
				// The outermost of a run of conditionals, from which
				// its links are counted.
				k := 1
				for c != nil && k <= limit {
					c, _ = c.Else.(*Cond)
					k++
				}
				if c != nil {
					found(c)
				}
			}
		}
		// A later star: its reads are a chain of their own.
		if ea, ok := n.(*Each); ok && ea.X == nil && len(ea.Reads) > limit {
			found(ea.Reads[limit])
		}
		kids = AppendChildren(kids[:0], n)
		next, cont := continued(n)
		if next != nil {
			stack = append(stack, entry{next, cont})
		}
		for i := len(kids) - 1; i >= 0; i-- {
			if k := kids[i]; k != next {
				c := contNone
				if _, ok := n.(*Each); ok {
					c = contRead // a read, or none: the x is next
				}
				stack = append(stack, entry{k, c})
			}
		}
	}
	return best
}

// continued is the child of n that continues a chain n is a link of, and
// the chain it continues, or nil: the x of a Binary or an As, of a step,
// the else of a Cond.
func continued(n Node) (Node, int) {
	switch p := n.(type) {
	case *Binary:
		if l := chainLevel(n); l > 0 {
			return p.X, l
		}
	case *As:
		return p.X, chainLevel(n)
	case *Member, *Index, *MethodCall, *Each:
		if x := stepX(n); x != nil {
			return x, contSteps
		}
	case *Cond:
		return p.Else, contConds
	}
	return nil, contNone
}

// stepLinks is the links a step counts: one, and one for each read of an
// Each (F7 2.5 item 5).
func stepLinks(n Node) int {
	if ea, ok := n.(*Each); ok {
		return 1 + len(ea.Reads)
	}
	return 1
}

// operandX is the x of a Binary or an As, or nil.
func operandX(n Node) Node {
	switch n := n.(type) {
	case *Binary:
		return n.X
	case *As:
		return n.X
	}
	return nil
}
