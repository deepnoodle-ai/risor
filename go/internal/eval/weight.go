package eval

import (
	"math"
	"unsafe"

	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// The weights of strings in a charge (02-evaluation.md 4; 04-library.md
// 4.4). A weight takes a pass over the string, made before the charge, so
// the pass must cost no more than the charge can pay for:
//
//   - A run keeps the weight of a long string it has read, beside the read
//     (readString). Work that weighs one string many times, a join of many
//     references to it or a sort of a list of them, makes one pass.
//   - Where a charge needs a weight, the pass stops once the weight is past
//     weightCap: every charge of sz(w) then fails, whatever w is exactly.
//     Each formula of the library and each charge of the evaluator adds
//     sz(w) = w/64 to a count that cannot fall, so a weight past the cap
//     meets the same limit at the same charge as the exact weight. The
//     counts of a run that succeeds do not change.
//
// A charge that does not use a weight does not make one.

// weightKeep is the length in bytes from which a run keeps a weight. A
// shorter string is weighed at each use, which costs about as much as a
// lookup.
const weightKeep = 256

// weight is the weight of s, kept for a long string the run has read.
func (r *run) weight(s string) int64 { return r.weightTo(s, math.MaxInt64) }

// weightTo is the weight of s when it is at most limit; else a weight past
// limit, found by a pass that stops there. Only a whole weight is kept.
func (r *run) weightTo(s string, limit int64) int64 {
	e := r.entry(s)
	if e == nil {
		w, _ := value.WeightTo(s, limit)
		return w
	}
	if e.w >= 0 {
		return e.w
	}
	w, whole := value.WeightTo(s, limit)
	if whole {
		e.w = w
	}
	return w
}

// escapeExtra is value.EscapeExtra(s), kept for a long string the run has
// read.
func (r *run) escapeExtra(s string) int64 {
	e := r.entry(s)
	if e == nil {
		return int64(value.EscapeExtra(s))
	}
	if e.esc < 0 {
		e.esc = int64(value.EscapeExtra(s))
	}
	return e.esc
}

// entry is where the run keeps the weights of s: the entry of its read
// (readString), when s is a long string the run has read and is its valid
// form. The entry holds s, so the key stays s's while the run lasts. A
// string the run has not read is weighed at each use: keeping its weight
// would keep its bytes, which the run may have dropped, until the run ends.
func (r *run) entry(s string) *strEntry {
	if len(s) < weightKeep {
		return nil
	}
	e := r.strs[strKey{unsafe.StringData(s), len(s)}]
	if e == nil || unsafe.StringData(e.x) != unsafe.StringData(s) {
		return nil
	}
	return e
}

// noWeightCap turns the cap off, for a test that compares the counts with
// and without it. It is set only by tests, never while a run is going.
var noWeightCap bool

// weightCap is the weight past which every charge of sz(w) fails now and
// later in the run: w/64 is then more than both the steps and the units
// the run has left. It is no cap when either limit is off, since a charge
// against that limit succeeds and its count must be exact.
func (r *run) weightCap() int64 {
	if noWeightCap || r.maxSteps < 0 || r.maxUnits < 0 {
		return math.MaxInt64
	}
	left := max(r.maxSteps-r.steps, r.maxUnits-r.units)
	if left >= math.MaxInt64/64-1 {
		return math.MaxInt64
	}
	return 64 * (left + 1)
}

// sizeOf is sz(s), the size a charge adds for s (value.Size), with a pass
// that stops past the cap.
func (r *run) sizeOf(s string) int64 {
	if len(s) < 64 {
		return 0
	}
	return r.weightTo(s, r.weightCap()) / 64
}

// weigher adds up the weights of strings for one charge, and stops
// weighing once the sum is past the cap it began with: the charge then
// fails (weightCap).
type weigher struct {
	r      *run
	w, cap int64
}

func (r *run) weigher() weigher { return weigher{r: r, cap: r.weightCap()} }

func (g *weigher) add(s string) {
	if g.w > g.cap {
		return
	}
	g.w += g.r.weightTo(s, g.cap-g.w)
}

// strW is the weight of the strings among vals, for a charge.
func (r *run) strW(vals []any) int64 {
	g := r.weigher()
	for _, v := range vals {
		if s, ok := v.(string); ok {
			g.add(s)
			if g.w > g.cap {
				break
			}
		}
	}
	return g.w
}
