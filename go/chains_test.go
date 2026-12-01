package risor_test

import (
	"fmt"
	"strings"
)

// maxLinks is the most links of one chain of the tree (01-language.md
// 13.3).
const maxLinks = 256

// joinChain writes first followed by links as chains of at most 256 links
// on one left spine: each group after the first takes as its first operand,
// or its receiver, the text before it read from a list, [g][0], whose type
// is that of g. Parentheses have no node and would not end a chain; the
// Index does. It is not a link of a chain of operators, and it is the first
// link of a chain of steps, so per is 256 for operators and 255 for steps.
// Each group opens one level, so about 25,000 links fit under the limit of
// 100 levels.
func joinChain(first string, links []string, per int) string {
	groups := 1
	if len(links) > maxLinks {
		groups += (len(links) - maxLinks + per - 1) / per
	}
	var b strings.Builder
	b.WriteString(strings.Repeat("[", groups-1))
	b.WriteString(first)
	n, size := 0, maxLinks
	for _, l := range links {
		if n == size {
			b.WriteString("][0]")
			n, size = 0, per
		}
		b.WriteString(l)
		n++
	}
	return b.String()
}

// opChain is joinChain for the operators of one level.
func opChain(first string, links []string) string { return joinChain(first, links, maxLinks) }

// stepChain is joinChain for steps.
func stepChain(first string, links []string) string { return joinChain(first, links, maxLinks-1) }

// links is n copies of one link.
func links(l string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = l
	}
	return out
}

// linksOf is the links f gives for 0 to n-1.
func linksOf(n int, f func(i int) string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = f(i)
	}
	return out
}

// condChain writes a run of ? : of the links given, then last, as runs of
// 256 conditionals: each run after the first is the else of the one before,
// read from a list, so that the else is an Index and ends the run.
func condChain(ls []string, last string) string {
	var b strings.Builder
	groups := 0
	for i, l := range ls {
		if i > 0 && i%maxLinks == 0 {
			b.WriteString("[")
			groups++
		}
		b.WriteString(l)
	}
	b.WriteString(last)
	b.WriteString(strings.Repeat("][0]", groups))
	return b.String()
}

// ifChain writes an if of the tests given, each "(test) { branch }", and
// the last branch, as runs of 256 conditionals: each run after the first is
// the last branch of the one before, after a const line, which ends a run.
func ifChain(tests []string, last string) string {
	var b strings.Builder
	groups := 0
	for i, t := range tests {
		switch {
		case i == 0:
			b.WriteString("if ")
		case i%maxLinks == 0:
			groups++
			fmt.Fprintf(&b, " else { const g%d = 1; if ", groups)
		default:
			b.WriteString(" else if ")
		}
		b.WriteString(t)
	}
	b.WriteString(" else " + last)
	b.WriteString(strings.Repeat(" }", groups))
	return b.String()
}
