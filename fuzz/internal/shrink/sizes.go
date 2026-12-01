package shrink

import (
	"math"

	"github.com/deepnoodle-ai/risor/fuzz/internal/gen"
)

// Keep says whether a candidate still shows the finding.
type Keep func(c *gen.Case) bool

// Sizes reduces a scaled case by its shape while keep holds: it leaves out
// each part it can, and then lowers each size. A size is searched on a log
// scale, to within a fifth, so a size of 30,000 takes about six tests. It
// makes at most probes tests. A case with no shape is given back as it is.
//
// With a margin above 0, each size the search lowered is then raised by that
// share of itself, up to where it started, untested: a measured cost is noisy
// near its limit, and the least size that was over once may not be over the
// next time.
//
// This is faster than shrinking the text: each candidate is the same
// program with fewer terms, and most of the cost of a test is the run of a
// large case, which halves at each step.
func Sizes(c *gen.Case, keep Keep, probes int, margin float64) *gen.Case {
	if c.Shape == nil {
		return c
	}
	cur := c
	n := 0
	try := func(cand *gen.Case) bool {
		n++
		cand.Shape.Build(cand)
		if keep(cand) {
			cur = cand
			return true
		}
		return false
	}
	for k := len(cur.Shape.Parts) - 1; k >= 0 && len(cur.Shape.Parts) > 1 && n < probes; k-- {
		cand := cur.Clone()
		cand.Shape = cur.Shape.Without(k)
		try(cand)
	}
	for k := range cur.Shape.Parts {
		for j := range cur.Shape.Parts[k].Sizes {
			lo, _ := cur.Shape.SizeRange(k, j)
			good := cur.Shape.Parts[k].Sizes[j]
			with := func(v int) *gen.Case {
				cand := cur.Clone()
				cand.Shape.Parts[k].Sizes[j] = v
				return cand
			}
			if good <= lo || n >= probes {
				continue
			}
			start := good
			if !try(with(lo)) {
				bad := lo
				for n < probes && good > bad+1 && float64(good) > 1.2*float64(max(bad, 1)) {
					mid := int(math.Sqrt(float64(max(bad, 1)) * float64(good)))
					mid = min(max(mid, bad+1), good-1)
					if try(with(mid)) {
						good = mid
					} else {
						bad = mid
					}
				}
			} else {
				good = lo
			}
			if margin > 0 && good < start {
				up := min(start, good+int(math.Ceil(margin*float64(good))))
				if up != good {
					cand := with(up)
					cand.Shape.Build(cand)
					cur = cand
				}
			}
		}
	}
	return cur
}
