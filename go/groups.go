package risor

import (
	"fmt"
	"sort"

	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/eval"
	"github.com/deepnoodle-ai/risor/go/v3/internal/library"
	"github.com/deepnoodle-ai/risor/go/v3/internal/static"
)

// This file is package F6, opt-in groups (spec/packages/f06-groups.md).

// Groups turns opt-in groups on (F6 2.1): json, time, math and base64. A
// group that is on is a namespace of library functions and constants. A
// child has its parent's groups and those it declares; it cannot turn one
// off. Any other name is the declare error bad-name.
func Groups(names ...string) Decl {
	return declFunc(func(e *Env) {
		for _, g := range names {
			if !library.Groups[g] {
				e.errf(diag.CodeBadName, fmt.Sprintf("%q is not an opt-in group", g))
				continue
			}
			if e.groups == nil {
				e.groups = map[string]bool{}
			}
			e.groups[g] = true
		}
	})
}

// groupNames adds the groups that are on to what the static rules read
// (F6 2.5): each a namespace, its entries library functions by full name,
// and its constants. A removed entry or constant is absent.
func (e *Env) groupNames(names *static.Names) {
	if len(e.groups) == 0 {
		return
	}
	for g := range e.groups {
		names.Namespaces[g] = true
	}
	for n, en := range library.GroupFunctions {
		if e.groups[library.Namespace(n)] && !e.removed[n] {
			names.Library[n] = en
		}
	}
	for n, c := range library.Constants {
		if e.groups[library.Namespace(n)] && !e.removed[n] {
			if names.Constants == nil {
				names.Constants = map[string]float64{}
			}
			names.Constants[n] = *c.Value
		}
	}
}

// groupList is the groups that are on, in code point order.
func (e *Env) groupList() []string {
	out := make([]string, 0, len(e.groups))
	for g := range e.groups {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

// JSONText is the JSON text of a value a run returned (03-host.md 3.2.4):
// the JSON form of 01-language.md 12, keys in code point order. For the
// same value it gives the text json.stringify gives. It is not a run and
// charges nothing to one.
//
// It has a text limit in units, 1,000,000 unless TextLimit gives another:
// a value that a run built for a few units can share its parts, and have a
// text of any length. The size of the text is its weight divided by 64,
// rounded down (02-evaluation.md 4), so under a limit of n a text may weigh
// 64*n + 63. The writer stops as soon as the text passes the limit: its
// work and memory are bounded by the limit, not by the value. A host that
// writes a result for another party gives the allocation limit it gave the
// run: JSONText(v, risor.TextLimit(units)).
//
// It fails with an *Error of phase run, with no span: wrong-kind on an
// opaque value, number-range on a host number that cannot enter the
// language, depth-exceeded past the default depth limit, and
// allocation-exceeded, of class limit with the text limit in its message,
// when the text passes the text limit.
func JSONText(v any, opts ...TextOption) (string, error) {
	text, d := eval.JSONText(v, textLimitOf(opts))
	if d != nil {
		return "", &Error{Diagnostics: []Diagnostic{*d}}
	}
	return text, nil
}

// TextOption is an option of JSONText. TextLimit is the one option.
type TextOption interface{ textOption() }

type textLimit int64

func (textLimit) textOption() {}

// TextLimit sets the text limit of JSONText (03-host.md 3.2.4 item 1): n
// units, or NoLimit for none. 0 is a limit of 0, a text of weight 63 at
// most; any other number below 0 is read as 0. Without it the limit is the
// default allocation limit, 1,000,000 units, whatever the limits of the
// environment that ran the value.
func TextLimit(n int64) TextOption { return textLimit(n) }

// textLimitOf is the text limit the last TextLimit of opts gives, or the
// default.
func textLimitOf(opts []TextOption) int64 {
	n := eval.DefaultLimits.Alloc
	for _, o := range opts {
		if l, ok := o.(textLimit); ok {
			n = int64(l)
		}
	}
	if n < 0 && n != NoLimit {
		n = 0
	}
	return n
}
