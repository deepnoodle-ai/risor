package risor_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/bridge"
)

// Package F11 under awkward host data (issue #755, item 4). The typed layer
// is reached only from Go, so the fuzzer that compares the three
// implementations through the outcome command cannot reach it.
// FuzzTypedLayer builds typed host data with long strings, multi-byte and
// invalid text, NaN, the infinities, -0, integers past MaxWhole, nil
// pointers, nil, empty and large slices and maps; runs a small program over
// it with the layer on and with it off; and requires the same outcome both
// ways: the same value or failure, the same steps and the same units. Each
// compile and each run must end within fzBound, and the limits below bound
// every run.
//
// The fuzz input is a stream of choices. Its first five bytes pick the
// program, a string literal, a count, a step limit and an allocation limit;
// the rest pick the data. A stream that has ended picks the plain value, so
// a short input gives plain data. go test runs the seed corpus as ordinary
// cases; go test -fuzz FuzzTypedLayer explores further. A failure prints
// the program, the awkward values of the data and the input.

type fzLeaf struct {
	S   string   `json:"s"`
	Opt string   `json:"opt,omitempty"`
	F   float64  `json:"f"`
	F32 float32  `json:"f32"`
	I   int64    `json:"i"`
	U   uint64   `json:"u"`
	B   bool     `json:"b"`
	FP  *float64 `json:"fp"`
	SP  *string  `json:"sp"`
	Ws  []string `json:"ws"`
	Tag tText    `json:"tag"`
	// Kinds the layer reads without boxing, and named types it reads by
	// the general read.
	N   int     `json:"n"`
	I8  int8    `json:"i8"`
	U32 uint32  `json:"u32"`
	K   fzKind  `json:"k"`
	G   fzScore `json:"g"`
}

type (
	fzKind  string
	fzScore float64
)

// FzEmbed is embedded by pointer, so its field is absent when the pointer
// is nil. It is exported: the fields of an unexported embedded pointer are
// not presented (F1 6.2 item 5).
type FzEmbed struct {
	Z float64 `json:"z"`
}

type fzMid struct {
	*FzEmbed
	Name  string             `json:"name"`
	Leaf  fzLeaf             `json:"leaf"`
	Ptr   *fzLeaf            `json:"ptr"`
	Items []fzLeaf           `json:"items"`
	Ptrs  []*fzLeaf          `json:"ptrs"`
	Tags  map[string]string  `json:"tags"`
	ByKey map[string]*fzLeaf `json:"byKey"`
}

type fzRoot struct {
	Title string    `json:"title"`
	Mid   fzMid     `json:"mid"`
	MidP  *fzMid    `json:"midp"`
	Mids  []fzMid   `json:"mids"`
	MidPs []*fzMid  `json:"midps"`
	Nums  []float64 `json:"nums"`
	Strs  []string  `json:"strs"`
	Arr   [3]fzLeaf `json:"arr"`
}

// fzBound is the most time one compile or one run may take: 2s, or 10s
// with the race detector. It is generous for a loaded machine: the slowest
// run within the limits below takes about 200ms without the race detector.
var fzBound = func() time.Duration {
	if raceBuild {
		return 10 * time.Second
	}
	return 2 * time.Second
}()

// fzLimits bound every run: steps, units and a deadline, so no run is
// unbounded even when a charge is missing. A unit is 64 code points of
// text, so the units also bound the size of a result: under 2,000,000 a
// run may repeat the 280,000-byte string 1,000 times.
var fzLimits = risor.Limits{Steps: 2_000_000, Allocation: 1_000_000, Deadline: fzBound}

// The programs. $L is a string literal from fzLits, $K a count from fzKs.
// Each one checks with every literal and count (TestTypedLayerFuzzTemplates).
var fzTemplates = []string{
	// Field reads, through pointers that may be nil.
	`n.title`,
	`n.mid.name`,
	`n.mid.leaf.s`,
	`n.mid.leaf.f`,
	`n.mid.leaf.f32`,
	`n.mid.leaf.i`,
	`n.mid.leaf.u`,
	`n.mid.leaf.b`,
	`n.mid.leaf.fp ?? -1`,
	`n.mid.leaf.sp ?? "none"`,
	`n.mid.leaf.opt ?? "none"`,
	`n.mid.leaf.tag`,
	`n.mid.leaf.n`,
	`n.mid.leaf.i8 + n.mid.leaf.u32`,
	`n.mid.leaf.k`,
	`n.mid.leaf.g`,
	`n.mid.leaf.k == $L`,
	`n.mid.z ?? -1`,
	`n.mid.ptr?.s ?? "none"`,
	`n.mid.ptr?.f ?? 0`,
	`n.midp?.leaf.s ?? "none"`,
	`n.midp?.ptr?.f ?? 0`,
	`n.midp?.ptr?.sp ?? "none"`,
	`n.midp?.z ?? -1`,
	`[n.mid.leaf.f, n.mid.ptr?.f, n.midp?.leaf.f, n.midp?.ptr?.fp]`,
	`{s: n.mid.leaf.s, f: n.mid.leaf.f, i: n.mid.leaf.i, u: n.mid.leaf.u}`,
	`const m = n.midp ?? n.mid; m.leaf.s + m.name`,
	`if (n.mid.leaf.b) { n.title } else { n.mid.name }`,
	`match n.mid.leaf.s { "q" => 1, "" => 2, _ => 3 }`,
	// Numbers.
	`n.mid.leaf.f + n.mid.leaf.i`,
	`-n.mid.leaf.f`,
	`string(n.mid.leaf.f)`,
	`n.mid.leaf.i / 3`,
	`n.mid.leaf.f * 2 == n.mid.leaf.f + n.mid.leaf.f`,
	`n.mid.leaf.f < n.mid.leaf.f32`,
	// Strings.
	`len(n.title)`,
	`len(n.mid.leaf.s) + len(n.mid.name)`,
	`n.title.startsWith($L)`,
	`n.mid.leaf.s.endsWith($L)`,
	`n.title.split($L)`,
	`len(n.mid.leaf.s.split($L))`,
	`n.mid.name.repeat($K)`,
	`n.title.replaceAll($L, "xy")`,
	`n.mid.leaf.s.replaceAll("a", $L)`,
	`n.strs.join($L)`,
	`n.mid.leaf.ws.join($L)`,
	`n.mid.items.map(x => x.s).join(",")`,
	"`${n.title}|${n.mid.leaf.s}|${n.mid.leaf.f}`",
	"`${n.mid.leaf.i} ${n.mid.leaf.u} ${n.mid.leaf.f32} ${n.mid.ptr?.s}`",
	`n.title == $L`,
	`n.mid.leaf.s != $L`,
	`n.mid.ptr?.s == $L`,
	`n.title == n.mid.name`,
	`n.mid.leaf.s == (n.mid.ptr?.s ?? "")`,
	`n.title < n.mid.name`,
	`n.title.toUpperCase()`,
	`n.mid.leaf.s.indexOf($L)`,
	`n.title.slice(1, $K)`,
	`n.mid.leaf.s.padStart($K * 10, "日")`,
	`n.title.trim()`,
	`$L in n.strs`,
	// Lists, with lambdas that read the element.
	`n.mid.items.map(x => x.s)`,
	`n.mid.items.filter(x => x.s == $L).map(x => x.f)`,
	`n.mid.items.filter(x => x?.opt == $L).map(x => x.s)`,
	`n.mid.ptrs.map(p => p?.s ?? "nil")`,
	`n.mid.ptrs.filter(p => p?.s == $L)`,
	`n.mid.ptrs.count(p => p?.s != $L)`,
	`n.mid.items[*].f`,
	`n.mid.items[*].s`,
	`n.mid.items[*].g`,
	`n.mid.items[*].n`,
	`n.mid.items.map(x => [x.n, x.i8, x.u32, x.k, x.g])`,
	`n.mid.items.map(({s, f}) => [s, f])`,
	`n.mid.items.find(x => x.s == $L)`,
	`n.mid.ptrs.find(p => p?.f == 0)`,
	`n.mid.items.filter(x => x.b)`,
	`n.mid.items.minBy(x => x.f)`,
	`n.mid.items.maxBy(x => x.s)`,
	`n.mid.items.uniqueBy(x => x.s)`,
	`n.mid.items.indexBy(x => x.s)`,
	`n.mid.items.countBy(x => x.k)`,
	`n.mids.sortBy(m => m.leaf.f, "desc")`,
	`n.mid.ptrs.sortBy(p => p?.s ?? "", "desc")`,
	`n.mid.byKey.mapValues(p => p?.s ?? "nil")`,
	`n.mid.ptrs[*]?.s`,
	`n.mids[*].name`,
	`n.midps[*]?.name`,
	`n.mids.map(m => m.leaf.s)`,
	`n.mids.map(m => m.ptr?.f ?? 0)`,
	`n.midps.map(m => m?.leaf.s ?? "nil")`,
	`n.midps.filter(m => m?.name == $L)`,
	`n.mids.count(m => m.name == $L)`,
	`n.mids.some(m => m.leaf.s == $L)`,
	`n.mids.every(m => m.leaf.b)`,
	`n.mids.find(m => m.leaf.f > 0)`,
	`n.mids.findIndex(m => m.name.startsWith($L))`,
	`n.mid.items.reduce((a, x) => a + len(x.s), 0)`,
	`n.mid.items.reduce((a, x) => a + x.s, "")`,
	`n.mid.items.sortBy(x => x.f)`,
	`n.mid.items.sortBy(x => x.s)`,
	`n.mid.items.groupBy(x => x.s)`,
	`n.mids.flatMap(m => m.items.map(x => x.f))`,
	`n.mids.map(m => m.items.count(x => x.s == m.name))`,
	`n.mids.map(m => m.ptrs.filter(p => p?.s == m.leaf.s).map(p => p?.f ?? 0))`,
	`n.mid.items.map(x => x)`,
	`n.mid.ptrs.map(p => p)`,
	`n.mids.map(m => [m.name, m])`,
	`n.nums.sort()`,
	`n.strs.sort()`,
	`n.nums.sum()`,
	`n.nums.min() ?? 0`,
	`n.strs.max() ?? ""`,
	`n.strs.unique()`,
	`len(n.mids) + len(n.midps) + len(n.nums) + len(n.strs) + len(n.mid.items)`,
	`n.mid.items?.[$K]?.s ?? "none"`,
	`n.mid.items.slice(0, $K)`,
	`n.mids.reverse().map(m => m.name)`,
	`n.mid.items.indexOf(n.mid.leaf)`,
	`n.arr.map(x => x.s)`,
	`n.arr[*].f`,
	`n.mids.map(m => m.leaf.ws.join("")).join("")`,
	// Maps.
	`n.mid.tags.keys()`,
	`n.mid.tags.values().join(",")`,
	`n.mid.byKey.values().map(p => p?.s ?? "nil")`,
	`n.mid.byKey.entries().map(e => e.key)`,
	`n.mid.tags?.[$L] ?? "none"`,
	`n.mid.byKey?.[$L]?.f ?? 0`,
	// Equality of whole values.
	`n.mid.leaf == n.mid.ptr`,
	`n.mids == n.midps`,
	`n.mid == n.midp`,
	// Whole sub-trees as the result.
	`n.mid`,
	`n.midp`,
	`n.mids`,
	`n.mid.items`,
	`n.mid.byKey`,
	`n.mid.leaf`,
	`n`,
	`{a: n.mid.leaf, b: n.mid.ptr, c: n.midps}`,
	// json.
	`json.stringify(n.mid.leaf)`,
	`json.stringify(n.mid)`,
	`json.stringify(n)`,
	`len(json.stringify(n.mids))`,
	`json.parse(json.stringify(n.mid.items))`,
	// Checked conversion.
	`n.mid as {name: string, ...}`,
	`(n.mid as {leaf: {s: string, ...}, ...}).leaf.s`,
	`try { n.mid.leaf.f as int } catch (err) { err.path }`,
	`n.mid.ptr is {s: string, ...} ? "leaf" : "nil"`,
	`n.mids as {name: string, ...}[]`,
	`try { n.nums as int[] } catch (err) { err.path }`,
	`try { n.mid.items as {f: int, ...}[] } catch (err) { err.path }`,
	`json.parse(json.stringify(n.mid.leaf)) is {s: string, ...}`,
}

// The string literals a program may use. The long ones are the text of
// host strings below, so a comparison runs the length of both.
var fzLits = []fzNamed[string]{
	{"q", "q"}, {"empty", ""}, {"ab", "ab"}, {"comma", ","}, {"abc", "abc"}, {"日", "日"},
	{"mb", "café ☃ 日本語 🎉"}, {"escapes", "a\nb\t\"c\""}, {"ascii65", fzASCII65},
	{"ascii5k", fzASCII5k}, {"mb10k", fzMB10k}, {"asciiBig", fzASCIIBig},
}

// The counts a program may use.
var fzKs = []int{2, 0, 1, 3, 1000, 1_000_000, -1}

var (
	fzASCIIBig = strings.Repeat("abc,d ", 50_000) // 300,000 bytes
	fzMBBig    = strings.Repeat("日本語🎉,", 20_000)  // 280,000 bytes of multi-byte text
	fzASCII5k  = strings.Repeat("ab", 2_500)
	fzMB10k    = strings.Repeat("日本🎉", 1_000)
	fzASCII65  = strings.Repeat("ab", 33)[:65] // just past the 64 bytes read without a cache
)

type fzNamed[T any] struct {
	name string
	v    T
}

// The pools of awkward values. The first of each is the plain value. A
// copy has the same text in other memory, so neither a comparison nor the
// run's cache of long strings can take the pointer for the text.
var (
	fzStrings = []fzNamed[string]{
		{"q", "q"}, {"empty", ""}, {"ab", "ab"}, {"mb", "café ☃ 日本語 🎉"}, {"invalid", "caf\xe9"},
		{"escapes", "a\nb\t\"c\""}, {"ascii65", fzASCII65}, {"ascii5k", fzASCII5k},
		{"ascii5kCopy", strings.Clone(fzASCII5k)}, {"mb10k", fzMB10k}, {"asciiBig", fzASCIIBig},
		{"asciiBigCopy", strings.Clone(fzASCIIBig)}, {"mbBig", fzMBBig},
		{"invalidBig", fzASCIIBig[:len(fzASCIIBig)-1] + "\xff"},
		{"mbBigCut", fzMBBig[:1000] + "\xe6\x97" + fzMBBig[1000:]},
	}
	fzFloats = []fzNamed[float64]{
		{"1.5", 1.5}, {"0", 0}, {"-0", math.Copysign(0, -1)}, {"NaN", math.NaN()},
		{"+Inf", math.Inf(1)}, {"-Inf", math.Inf(-1)}, {"1e300", 1e300}, {"5e-324", 5e-324},
		{"maxFloat", math.MaxFloat64}, {"-2.5", -2.5}, {"2^53+2", 1<<53 + 2}, {"3", 3},
	}
	fzInts = []fzNamed[int64]{
		{"7", 7}, {"0", 0}, {"-1", -1}, {"maxWhole", 1<<53 - 1}, {"-maxWhole", -(1<<53 - 1)},
		{"maxWhole+1", 1 << 53}, {"maxInt64", math.MaxInt64}, {"minInt64", math.MinInt64},
	}
	fzUints = []fzNamed[uint64]{
		{"7", 7}, {"0", 0}, {"maxWhole", 1<<53 - 1}, {"maxWhole+1", 1 << 53}, {"maxUint64", math.MaxUint64},
	}
	fzInt8s   = []fzNamed[int8]{{"-3", -3}, {"0", 0}, {"127", 127}, {"-128", -128}}
	fzUint32s = []fzNamed[uint32]{{"7", 7}, {"0", 0}, {"maxUint32", math.MaxUint32}}
)

// fzLarge is the large data, built once and shared: no run changes it.
type fzLarge struct {
	leaves, leavesTail []fzLeaf
	ptrs               []*fzLeaf
	mids               []fzMid
	midps              []*fzMid
	nums, numsTail     []float64
	strs               []string
	tags               map[string]string
	byKey              map[string]*fzLeaf
}

var fzLargeData = sync.OnceValue(func() *fzLarge {
	l := &fzLarge{}
	words := []string{"q", "ab", "café", "", "日本"}
	leaf := func(i int) fzLeaf {
		x := fzLeaf{S: words[i%len(words)], F: float64(i) / 2, F32: float32(i), I: int64(i), U: uint64(i), B: i%2 == 0,
			N: -i, I8: int8(i), U32: uint32(i), K: fzKind(words[(i+1)%len(words)]), G: fzScore(i % 7)}
		if i%5 == 0 {
			x.Opt = "o"
		}
		return x
	}
	l.leaves = make([]fzLeaf, 20_000)
	for i := range l.leaves {
		l.leaves[i] = leaf(i)
	}
	l.leavesTail = append([]fzLeaf(nil), l.leaves...)
	l.leavesTail[len(l.leavesTail)-1] = fzLeaf{S: fzMBBig, F: math.NaN(), I: math.MaxInt64, U: math.MaxUint64}
	l.ptrs = make([]*fzLeaf, 20_000)
	for i := range l.ptrs {
		if i%3 != 1 {
			x := leaf(i)
			l.ptrs[i] = &x
		}
	}
	l.mids = make([]fzMid, 2_000)
	for i := range l.mids {
		l.mids[i] = fzMid{Name: words[i%len(words)], Leaf: leaf(i), Items: l.leaves[i : i+3], Ptrs: l.ptrs[i : i+3]}
		if i%2 == 0 {
			l.mids[i].Ptr = &l.leaves[i]
		}
	}
	l.midps = make([]*fzMid, 2_000)
	for i := range l.midps {
		if i%4 != 3 {
			l.midps[i] = &l.mids[i]
		}
	}
	l.nums = make([]float64, 100_000)
	for i := range l.nums {
		l.nums[i] = float64((i*7919)%100_000) - 50_000.5
	}
	l.numsTail = append(append([]float64(nil), l.nums...), math.NaN())
	l.strs = make([]string, 50_000)
	for i := range l.strs {
		l.strs[i] = words[i%len(words)] + strconv.Itoa(i%1000)
	}
	l.strs[len(l.strs)-1] = fzMBBig
	l.tags = make(map[string]string, 5_000)
	l.byKey = make(map[string]*fzLeaf, 5_000)
	for i := 0; i < 5_000; i++ {
		k := words[i%len(words)] + strconv.Itoa(i)
		l.tags[k] = words[i%len(words)]
		l.byKey[k] = l.ptrs[i]
	}
	l.tags["q"], l.byKey["q"] = fzMBBig, &l.leavesTail[len(l.leavesTail)-1]
	return l
})

// fzPick reads choices from the fuzz input and notes the awkward ones.
type fzPick struct {
	b    []byte
	i    int
	desc []string
}

// n gives a choice from 0 to k-1; 0 once the input has ended.
func (p *fzPick) n(k int) int {
	if p.i >= len(p.b) {
		return 0
	}
	v := int(p.b[p.i])
	p.i++
	return v % k
}

func (p *fzPick) note(path, what string) { p.desc = append(p.desc, path+"="+what) }

// fzChoose picks from a pool: the plain value about half the time.
func fzChoose[T any](p *fzPick, path string, pool []fzNamed[T]) T {
	k := p.n(2 * len(pool))
	if k >= len(pool) {
		k = 0
	}
	if k != 0 {
		p.note(path, pool[k].name)
	}
	return pool[k].v
}

func (p *fzPick) leaf(path string) fzLeaf {
	l := fzLeaf{
		S:   fzChoose(p, path+".s", fzStrings),
		F:   fzChoose(p, path+".f", fzFloats),
		F32: float32(fzChoose(p, path+".f32", fzFloats)),
		I:   fzChoose(p, path+".i", fzInts),
		U:   fzChoose(p, path+".u", fzUints),
		B:   p.n(2) == 1,
		Tag: tText{fzChoose(p, path+".tag", fzStrings)},
		N:   int(fzChoose(p, path+".n", fzInts)),
		I8:  fzChoose(p, path+".i8", fzInt8s),
		U32: fzChoose(p, path+".u32", fzUint32s),
		K:   fzKind(fzChoose(p, path+".k", fzStrings)),
		G:   fzScore(fzChoose(p, path+".g", fzFloats)),
	}
	if p.n(2) == 1 {
		l.Opt = fzChoose(p, path+".opt", fzStrings)
		p.note(path+".opt", "set")
	}
	if p.n(2) == 1 {
		f := fzChoose(p, path+".fp", fzFloats)
		l.FP = &f
		p.note(path+".fp", "set")
	}
	if p.n(2) == 1 {
		s := fzChoose(p, path+".sp", fzStrings)
		l.SP = &s
		p.note(path+".sp", "set")
	}
	l.Ws = p.strs(path + ".ws")
	return l
}

func (p *fzPick) leafPtr(path string) *fzLeaf {
	if p.n(3) == 0 {
		return nil
	}
	l := p.leaf(path)
	return &l
}

// sliceLen picks the shape of a slice: plain (k is 1), nil, empty, large,
// or a small one of 1 to 3.
func (p *fzPick) sliceLen(path string) (k int, large bool) {
	switch p.n(8) {
	case 1:
		p.note(path, "nil")
		return -1, false
	case 2:
		p.note(path, "empty")
		return 0, false
	case 3:
		p.note(path, "large")
		return 0, true
	case 4, 5, 6, 7:
		k := 1 + p.n(3)
		p.note(path, fmt.Sprintf("len%d", k))
		return k, false
	}
	return 1, false
}

func (p *fzPick) strs(path string) []string {
	k, large := p.sliceLen(path)
	switch {
	case large:
		return fzLargeData().strs
	case k < 0:
		return nil
	}
	out := make([]string, k)
	for i := range out {
		out[i] = fzChoose(p, fmt.Sprintf("%s[%d]", path, i), fzStrings)
	}
	return out
}

func (p *fzPick) nums(path string) []float64 {
	k, large := p.sliceLen(path)
	switch {
	case large && p.n(2) == 1:
		p.note(path, "largeNaNLast")
		return fzLargeData().numsTail
	case large:
		return fzLargeData().nums
	case k < 0:
		return nil
	}
	out := make([]float64, k)
	for i := range out {
		out[i] = fzChoose(p, fmt.Sprintf("%s[%d]", path, i), fzFloats)
	}
	return out
}

func (p *fzPick) leaves(path string) []fzLeaf {
	k, large := p.sliceLen(path)
	switch {
	case large && p.n(2) == 1:
		p.note(path, "largeAwkwardLast")
		return fzLargeData().leavesTail
	case large:
		return fzLargeData().leaves
	case k < 0:
		return nil
	}
	out := make([]fzLeaf, k)
	for i := range out {
		out[i] = p.leaf(fmt.Sprintf("%s[%d]", path, i))
	}
	return out
}

func (p *fzPick) leafPtrs(path string) []*fzLeaf {
	k, large := p.sliceLen(path)
	switch {
	case large:
		return fzLargeData().ptrs
	case k < 0:
		return nil
	}
	out := make([]*fzLeaf, k)
	for i := range out {
		e := fmt.Sprintf("%s[%d]", path, i)
		if out[i] = p.leafPtr(e); out[i] == nil {
			p.note(e, "nil")
		}
	}
	return out
}

// key picks a map key from the string pool, and names it by the pool's
// name, since a key may be long.
func (p *fzPick) key(path string) (string, string) {
	k := fzStrings[p.n(len(fzStrings))]
	return k.v, fmt.Sprintf("%s[%s]", path, k.name)
}

func (p *fzPick) tags(path string) map[string]string {
	k, large := p.sliceLen(path)
	switch {
	case large:
		return fzLargeData().tags
	case k < 0:
		return nil
	}
	out := map[string]string{}
	for i := 0; i < k; i++ {
		key, e := p.key(path)
		p.note(e, "set")
		out[key] = fzChoose(p, e, fzStrings)
	}
	return out
}

func (p *fzPick) byKey(path string) map[string]*fzLeaf {
	k, large := p.sliceLen(path)
	switch {
	case large:
		return fzLargeData().byKey
	case k < 0:
		return nil
	}
	out := map[string]*fzLeaf{}
	for i := 0; i < k; i++ {
		key, e := p.key(path)
		if out[key] = p.leafPtr(e); out[key] == nil {
			p.note(e, "nil")
		}
	}
	return out
}

func (p *fzPick) mid(path string) fzMid {
	m := fzMid{
		Name:  fzChoose(p, path+".name", fzStrings),
		Leaf:  p.leaf(path + ".leaf"),
		Ptr:   p.leafPtr(path + ".ptr"),
		Items: p.leaves(path + ".items"),
		Ptrs:  p.leafPtrs(path + ".ptrs"),
		Tags:  p.tags(path + ".tags"),
		ByKey: p.byKey(path + ".byKey"),
	}
	if m.Ptr == nil {
		p.note(path+".ptr", "nil")
	}
	if p.n(2) == 1 {
		m.FzEmbed = &FzEmbed{Z: fzChoose(p, path+".z", fzFloats)}
		p.note(path+".embed", "set")
	}
	return m
}

func (p *fzPick) root() any {
	r := &fzRoot{Title: fzChoose(p, "title", fzStrings), Mid: p.mid("mid")}
	if p.n(3) != 0 {
		m := p.mid("midp")
		r.MidP = &m
	} else {
		p.note("midp", "nil")
	}
	switch k, large := p.sliceLen("mids"); {
	case large:
		r.Mids = fzLargeData().mids
	case k >= 0:
		r.Mids = make([]fzMid, k)
		for i := range r.Mids {
			r.Mids[i] = p.mid(fmt.Sprintf("mids[%d]", i))
		}
	}
	switch k, large := p.sliceLen("midps"); {
	case large:
		r.MidPs = fzLargeData().midps
	case k >= 0:
		r.MidPs = make([]*fzMid, k)
		for i := range r.MidPs {
			if p.n(3) == 0 {
				p.note(fmt.Sprintf("midps[%d]", i), "nil")
				continue
			}
			m := p.mid(fmt.Sprintf("midps[%d]", i))
			r.MidPs[i] = &m
		}
	}
	r.Nums = p.nums("nums")
	r.Strs = p.strs("strs")
	for i := range r.Arr {
		r.Arr[i] = p.leaf(fmt.Sprintf("arr[%d]", i))
	}
	// The host passes a pointer, a struct value, or a nil pointer.
	switch p.n(8) {
	case 6:
		p.note("n", "value")
		return *r
	case 7:
		p.note("n", "nilPointer")
		return (*fzRoot)(nil)
	}
	return r
}

// fzQuote writes s as a one-line string literal.
func fzQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range s {
		switch c {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func fzSource(tpl string, lit, k int) string {
	src := strings.ReplaceAll(tpl, "$L", fzQuote(fzLits[lit].v))
	return strings.ReplaceAll(src, "$K", strconv.Itoa(fzKs[k]))
}

// The step and allocation limits a case may run under, besides fzLimits
// (the first of each): a run that stops at a limit must stop at the same
// point with the layer on and off.
var (
	fzStepLimits = []int64{0, 1, 2, 3, 5, 8, 13, 40, 200, 1_000, 20_000}
	fzUnitLimits = []int64{0, risor.ZeroLimit, 1, 2, 10, 100, 5_000}
)

var (
	fzEnvMu    sync.Mutex
	fzEnvCache = map[risor.Limits][2]*risor.Env{}
)

// fzEnvs gives the two environments for the limits l: the layer on, and
// off. A zero field of l keeps that field of fzLimits.
func fzEnvs(l risor.Limits) ([2]*risor.Env, error) {
	fzEnvMu.Lock()
	defer fzEnvMu.Unlock()
	if out, ok := fzEnvCache[l]; ok {
		return out, nil
	}
	ty, err := risor.TypeOf[fzRoot]()
	if err != nil {
		return [2]*risor.Env{}, err
	}
	var out [2]*risor.Env
	for i, on := range []bool{true, false} {
		out[i], err = risor.NewEnv(risor.VarType("n", ty), risor.TypedLayer(on), risor.Groups("json"), fzLimits, l)
		if err != nil {
			return out, err
		}
	}
	fzEnvCache[l] = out
	return out, nil
}

// fzCompile compiles src in env, and fails the test at a compile error:
// every template checks.
func fzCompile(t *testing.T, env *risor.Env, src string) (*risor.Program, time.Duration) {
	t.Helper()
	start := time.Now()
	x, err := risor.Parse(src)
	if err != nil {
		t.Fatalf("parse %s: %v", fzShort(src, 200), err)
	}
	p, err := env.Compile(x)
	if err != nil {
		t.Fatalf("compile %s: %v", fzShort(src, 200), err)
	}
	return p, time.Since(start)
}

// fzRun runs one program with the layer on and off.
func fzRun(t *testing.T, src string, data any, l risor.Limits) (out [2]outcome, took [2]time.Duration, compiled [2]time.Duration) {
	t.Helper()
	envs, err := fzEnvs(l)
	if err != nil {
		t.Fatal(err)
	}
	for i, env := range envs {
		p, d := fzCompile(t, env, src)
		compiled[i] = d
		if n := bridge.TypedPlans(p); i == 1 && n != 0 {
			t.Fatalf("the layer is off but planned %d reads: %s", n, fzShort(src, 200))
		}
		start := time.Now()
		v, u, err := p.Measure(context.Background(), risor.Map{"n": data})
		took[i] = time.Since(start)
		o := outcome{steps: u.Steps, units: u.Allocated}
		if err != nil {
			var e *risor.Error
			if !errors.As(err, &e) || len(e.Diagnostics) == 0 {
				t.Fatalf("not a *risor.Error: %v", err)
			}
			d := e.Diagnostics[0]
			o.err = fmt.Sprintf("%s %s %s %v %s", d.Phase, d.Code, d.Class, d.Span, d.Message)
			// As runBoth: at steps-exceeded the layer charges a run of reads
			// at once, so the count past the limit is not compared.
			if d.Code == "steps-exceeded" {
				o.steps = 0
			}
		} else {
			o.v = fmt.Sprintf("%T %#v", v, v)
		}
		out[i] = o
	}
	return out, took, compiled
}

func fzShort(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return fmt.Sprintf("%s... (%d bytes)", s[:n], len(s))
}

// fzDiff describes where two outcomes differ.
func fzDiff(a, b outcome) string {
	var w strings.Builder
	if a.err != b.err {
		fmt.Fprintf(&w, "\n  failure on:  %s\n  failure off: %s", fzShort(a.err, 300), fzShort(b.err, 300))
	}
	if a.v != b.v {
		i := 0
		for i < len(a.v) && i < len(b.v) && a.v[i] == b.v[i] {
			i++
		}
		from := max(0, i-80)
		fmt.Fprintf(&w, "\n  value on:  %s\n  value off: %s\n  first difference at byte %d:\n    on:  ...%s\n    off: ...%s",
			fzShort(a.v, 300), fzShort(b.v, 300), i, fzShort(a.v[from:], 200), fzShort(b.v[from:], 200))
	}
	if a.steps != b.steps || a.units != b.units {
		fmt.Fprintf(&w, "\n  steps on %d off %d, units on %d off %d", a.steps, b.steps, a.units, b.units)
	}
	return w.String()
}

// fzCase runs one fuzz input.
func fzCase(t *testing.T, in []byte) {
	p := &fzPick{b: in}
	ti, li, ki := p.n(len(fzTemplates)), p.n(len(fzLits)), p.n(len(fzKs))
	tpl := fzTemplates[ti]
	src := fzSource(tpl, li, ki)
	var l risor.Limits
	if k := p.n(2 * len(fzStepLimits)); k < len(fzStepLimits) {
		l.Steps = fzStepLimits[k]
	}
	if k := p.n(2 * len(fzUnitLimits)); k < len(fzUnitLimits) {
		l.Allocation = fzUnitLimits[k]
	}
	data := p.root()
	out, took, compiled := fzRun(t, src, data, l)
	what := func() string {
		desc := strings.Join(p.desc, " ")
		if desc == "" {
			desc = "plain"
		}
		return fmt.Sprintf("program: %s\n  template %d: %s\n  $L=%s $K=%d\n  limits: steps %d, units %d (0 is fzLimits)\n  data: %s\n  input: %q",
			fzShort(src, 300), ti, tpl, fzLits[li].name, fzKs[ki], l.Steps, l.Allocation, desc, in)
	}
	if out[0] != out[1] {
		t.Errorf("the typed layer changed the outcome\n  %s%s", what(), fzDiff(out[0], out[1]))
	}
	for i, side := range []string{"on", "off"} {
		if took[i] > fzBound || compiled[i] > fzBound || strings.Contains(out[i].err, "deadline-exceeded") {
			t.Errorf("slow with the layer %s: compile %v, run %v, %d steps, %d units, failure %q\n  %s",
				side, compiled[i], took[i], out[i].steps, out[i].units, out[i].err, what())
		}
	}
}

// fzSeeds is the seed corpus: for each template, one input that gives plain
// data and random inputs from a fixed seed, so go test is deterministic.
func fzSeeds() [][]byte {
	per := 4
	if raceBuild {
		per = 1
	}
	rng := rand.New(rand.NewPCG(755, 4))
	var out [][]byte
	for i := range fzTemplates {
		out = append(out, []byte{byte(i)})
		for range per {
			b := make([]byte, 32+rng.IntN(320))
			for j := range b {
				b[j] = byte(rng.Uint32())
			}
			b[0] = byte(i)
			out = append(out, b)
		}
	}
	return out
}

func FuzzTypedLayer(f *testing.F) {
	if len(fzTemplates) > 256 {
		f.Fatal("a template is picked by one byte")
	}
	for _, b := range fzSeeds() {
		f.Add(b)
	}
	f.Fuzz(fzCase)
}

// Every template checks with every literal and count, and most of them
// give the layer a read to plan.
func TestTypedLayerFuzzTemplates(t *testing.T) {
	envs, err := fzEnvs(risor.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	upTo := func(tpl, mark string, n int) int {
		if strings.Contains(tpl, mark) {
			return n
		}
		return 1
	}
	planned := 0
	for _, tpl := range fzTemplates {
		hit := false
		for li := range upTo(tpl, "$L", len(fzLits)) {
			for ki := range upTo(tpl, "$K", len(fzKs)) {
				p, _ := fzCompile(t, envs[0], fzSource(tpl, li, ki))
				hit = hit || bridge.TypedPlans(p) > 0
			}
		}
		if hit {
			planned++
		}
	}
	if planned*4 < len(fzTemplates)*3 {
		t.Errorf("the layer planned reads in only %d of %d templates", planned, len(fzTemplates))
	}
}
