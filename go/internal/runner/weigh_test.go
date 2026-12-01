package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/casefile"
)

// The weighing with a memo (lineWriter.memo) finds what writing finds: the
// same weight when the value fits, and that it does not fit in the same
// room and at the same depth. Random values share their lists and maps at
// many places and depths, beside strings to escape, numbers and opaque
// values; each is weighed in rooms around its weight, and at a nesting
// near the depth limit.
func TestWeighWithMemoMatchesWriting(t *testing.T) {
	rng := rand.New(rand.NewSource(764))
	leaves := []any{1.0, -2.5, 1e300, true, nil, "", "a\nb", "\xff\"é", strings.Repeat("x", 70),
		casefile.OpaqueValue{Type: "T", ID: 7}, []any{}, map[string]any{}}
	depths := []int{0, maxFormDepth - 30}
	for d := maxFormDepth - 12; d <= maxFormDepth; d++ {
		depths = append(depths, d)
	}
	// A shared list weighed first inside another shared list, whose height
	// it makes, and that list again one level deeper.
	d := any(1.0)
	for i := 0; i < 5; i++ {
		d = []any{d}
	}
	m := []any{d}
	fixed := []any{[]any{d, m, []any{m}}, []any{m, []any{d, []any{m}}}}
	for trial := 0; trial < len(fixed)+400; trial++ {
		pool := append([]any(nil), leaves...)
		if trial < len(fixed) {
			pool = append(pool, fixed[trial])
		}
		for k := 0; trial >= len(fixed) && k < 3+rng.Intn(25); k++ {
			pick := func() any { return pool[rng.Intn(len(pool))] }
			var v any
			switch rng.Intn(3) {
			case 0:
				v = []any{pick(), pick()}
			case 1:
				l := make([]any, rng.Intn(5)+1)
				for i := range l {
					l[i] = pick()
				}
				v = l
			default:
				m := map[string]any{}
				for i := rng.Intn(4) + 1; i > 0; i-- {
					m[fmt.Sprintf("k%c", 'a'+rng.Intn(5))] = pick()
				}
				v = m
			}
			pool = append(pool, v)
		}
		v := pool[len(pool)-1]
		// The plain weight, with no room.
		var full strings.Builder
		assert.True(t, (&lineWriter{b: &full, room: -1}).value(v))
		weight := (&lineWriter{room: 1 << 62})
		assert.True(t, weight.value(v))
		rooms := []int64{0, weight.w / 3, weight.w - 1, weight.w, weight.w + 1, 1 << 62}
		if weight.w <= 200 {
			// Every room, so that one ends at each part the memo adds.
			rooms = rooms[:0]
			for r := int64(0); r <= weight.w+1; r++ {
				rooms = append(rooms, r)
			}
		}
		for _, room := range rooms {
			for _, depth := range depths {
				want := &lineWriter{room: room, depth: depth}
				got := &lineWriter{room: room, depth: depth, memo: map[shared]weighed{}}
				ok0, ok := want.value(v), got.value(v)
				if ok != ok0 || (ok && got.w != want.w) {
					t.Fatalf("trial %d room %d depth %d: memo %v %d, writing %v %d\n%s", trial, room, depth, ok, got.w, ok0, want.w, full.String())
				}
			}
		}
	}
}

// A value of 30 levels that each hold the level below twice has a text of
// gigabytes, and is too large to write: the outcome says so at once, and
// does not write the text up to the limit. A value of 18 levels fits, and
// is written whole; the record form does not pass the check (check-limit). The fuzzer found
// the first: 1.2 s and 283 MB.
func TestOutcomeOfSharedValue(t *testing.T) {
	src := func(n int, form string) string {
		var b strings.Builder
		b.WriteString("const a0 = 1;\n")
		for k := 1; k <= n; k++ {
			fmt.Fprintf(&b, form+"\n", k, k-1, k-1)
		}
		parts := make([]string, n+1)
		for k := range parts {
			parts[k] = fmt.Sprintf("a%d", n-k)
		}
		return b.String() + "[" + strings.Join(parts, ", ") + "]"
	}
	// want is the outcome: "large", a check-limit at the check, or a value
	// written whole.
	for _, tc := range []struct {
		src  string
		want string
	}{
		{src(30, "const a%d = [a%d, a%d];"), "large"},
		{strings.Replace(src(30, "const a%d = [a%d, a%d];"), "[a30, a29", "[a30, a30, a29", 1), "large"},
		{src(30, "const a%d = {l: a%d, r: a%d};"), "check-limit"},
		{src(18, "const a%d = [a%d, a%d];"), "value"},
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		t0 := time.Now()
		line := Outcome(&casefile.Case{Name: "shared", Source: tc.src})
		d := time.Since(t0)
		runtime.ReadMemStats(&after)
		alloc := after.TotalAlloc - before.TotalAlloc
		t.Logf("%v, %d MB allocated", d, alloc>>20)
		var out map[string]any
		assert.NoError(t, json.Unmarshal([]byte(line), &out))
		head := line[:min(len(line), 200)]
		switch tc.want {
		case "large":
			assert.Equal(t, out["phase"], nil, head)
			assert.Equal(t, out["large"], true, head)
			_, has := out["value"]
			assert.False(t, has, head)
			assert.True(t, alloc < 16<<20, alloc)
			assert.True(t, d < 2*time.Second, d)
		case "check-limit":
			assert.Equal(t, out["phase"], "check", head)
			ds, _ := out["diagnostics"].([]any)
			assert.Equal(t, len(ds), 1, head)
			assert.Equal(t, ds[0].(map[string]any)["code"], "check-limit", head)
		case "value":
			assert.Equal(t, out["phase"], nil, head)
			_, large := out["large"]
			assert.False(t, large, head)
			v, _ := out["value"].([]any)
			assert.Equal(t, len(v), 19, head) // a18 to a0
		}
	}
}

// The pass that weighs a value makes no JSON form of its strings: it
// weighs a long string to escape without making its escaped text, and
// finds the weight that writing it finds.
func TestWeighingMakesNoText(t *testing.T) {
	s := strings.Repeat("a\"b\\cé\n", 2000)
	var full strings.Builder
	assert.True(t, (&lineWriter{b: &full, room: 1 << 30}).value(s))
	lw := &lineWriter{room: 1 << 30}
	assert.True(t, lw.value(s))
	assert.Equal(t, lw.w, int64(len([]rune(full.String()))))
	var v any = s
	allocs := testing.AllocsPerRun(20, func() {
		*lw = lineWriter{room: 1 << 30}
		lw.value(v)
	})
	// One allocation is reading the value raw; making the JSON form, as the
	// writing pass does, took three more.
	assert.True(t, allocs <= 1, allocs)
}

// F9 5.2 item 4 (R437): LoadProgram bounds a .test.risor program's value by
// the JSONText default text limit (1,000,000 units = 64,000,063 UTF-16 code
// units) before toData expands shared structure. A large shared DAG makes the
// program case file invalid immediately without OOMing.
func TestLoadProgramSharedDAG(t *testing.T) {
	// 30-level shared list DAG: 2^31 leaves, multi-GB expanded JSON.
	var b strings.Builder
	b.WriteString("const a0 = [1, 2];\n")
	for k := 1; k <= 30; k++ {
		fmt.Fprintf(&b, "const a%d = [a%d, a%d];\n", k, k-1, k-1)
	}
	b.WriteString(`{cases: [{name: "a", source: "1", expect: {value: a30}}]}`)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	t0 := time.Now()
	_, err := LoadProgram([]byte(b.String()), "dag.test.risor", casefile.Options{})
	d := time.Since(t0)
	runtime.ReadMemStats(&after)
	alloc := after.TotalAlloc - before.TotalAlloc

	var inv *casefile.InvalidError
	assert.True(t, errors.As(err, &inv), err)
	assert.True(t, alloc < 16<<20, alloc)
	assert.True(t, d < 2*time.Second, d)

	// Exact defaultRoom boundary (64,000,063 vs 64,000,064 UTF-16 code units).
	// Wrapper: [{"expect":{"value":[]},"name":"a","source":"1"}] = 49 chars.
	// 1000 copies of a 63,997-char string: 1000*(63997+2) + 999 commas = 63,999,999.
	// Plus one trailing string of length 12: 1 comma + 14 quoted = 15.
	// Total: 49 + 63,999,999 + 15 = 64,000,063 (valid). Length 13 -> 64,000,064 (invalid).
	makeBoundary := func(tailLen int) string {
		return fmt.Sprintf(`
const s = "a".repeat(63997);
const g = [s, s, s, s, s, s, s, s, s, s];
const h = g.flatMap(_ => g);
const k = h.flatMap(_ => g);
[{name: "a", source: "1", expect: {value: [...k, %q]}}]
`, strings.Repeat("b", tailLen))
	}
	f, err := LoadProgram([]byte(makeBoundary(12)), "exact.test.risor", casefile.Options{})
	assert.NoError(t, err)
	assert.Equal(t, len(f.Cases), 1)

	_, err = LoadProgram([]byte(makeBoundary(13)), "over.test.risor", casefile.Options{})
	assert.True(t, errors.As(err, &inv), err)
}
