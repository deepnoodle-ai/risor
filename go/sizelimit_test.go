package risor_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

// The limits of size of issue #749: the text limit of JSONText (03-host.md
// 3.2.4), the copy limit of Decode (F10 6.1 item 12) and the charge of the
// copy of an argument (03-host.md 3.5.2 item 10). The suite pins the text
// limit with small texts (suite/groups/groups-json-limit.json); these test
// what it cannot reach.

// sharedValue is a list shared at each of n levels: 2^(n+1) leaves.
func sharedValue(n int) any {
	v := any([]any{1.0, 2.0})
	for i := 0; i < n; i++ {
		v = []any{v, v}
	}
	return v
}

// sharedSource is a program whose value is sharedValue(n).
func sharedSource(n int) string {
	var b strings.Builder
	b.WriteString("const a0 = [1, 2];\n")
	for i := 1; i <= n; i++ {
		p := "a" + strconv.Itoa(i-1)
		b.WriteString("const a" + strconv.Itoa(i) + " = [" + p + ", " + p + "];\n")
	}
	b.WriteString("a" + strconv.Itoa(n))
	return b.String()
}

func limitDiag(t *testing.T, err error, code string) risor.Diagnostic {
	t.Helper()
	var e *risor.Error
	assert.True(t, errors.As(err, &e), err)
	assert.Equal(t, e.Diagnostics[len(e.Diagnostics)-1].Code, code)
	return e.Diagnostics[len(e.Diagnostics)-1]
}

func TestJSONTextLimitOption(t *testing.T) {
	// The default is 1,000,000 units: a text may weigh 64,000,063.
	s := strings.Repeat("a", 64_000_061)
	text, err := risor.JSONText(s)
	assert.NoError(t, err)
	assert.Equal(t, len(text), 64_000_063)
	_, err = risor.JSONText(s + "a")
	d := limitDiag(t, err, "allocation-exceeded")
	assert.Equal(t, d.Phase, risor.PhaseRun)
	assert.Equal(t, d.Class, "limit")
	assert.True(t, d.Span == nil)
	assert.Equal(t, d.Message, "the run needed more than its limit of 1000000 allocation units")
	// Off, and a custom limit; a number below 0 other than NoLimit is 0.
	_, err = risor.JSONText(s+"a", risor.TextLimit(risor.NoLimit))
	assert.NoError(t, err)
	_, err = risor.JSONText(strings.Repeat("a", 126), risor.TextLimit(1))
	assert.Equal(t, limitDiag(t, err, "allocation-exceeded").Message, "the run needed more than its limit of 1 allocation units")
	_, err = risor.JSONText(strings.Repeat("a", 61), risor.TextLimit(-7))
	assert.NoError(t, err)
	_, err = risor.JSONText(strings.Repeat("a", 62), risor.TextLimit(-7))
	limitDiag(t, err, "allocation-exceeded")
	// The writer stops at the limit: 2^31 leaves fail at once with a small
	// limit. With the default it writes 64,000,063 code units and no more,
	// which takes seconds under the race detector, so only its end is tested.
	big := sharedValue(30)
	start := time.Now()
	_, err = risor.JSONText(big, risor.TextLimit(10))
	limitDiag(t, err, "allocation-exceeded")
	assert.True(t, time.Since(start) < 5*time.Second, time.Since(start))
	_, err = risor.JSONText(big)
	limitDiag(t, err, "allocation-exceeded")
}

func TestDecodeCopyLimit(t *testing.T) {
	list := func(n int) any {
		xs := make([]any, n)
		for i := range xs {
			xs[i] = float64(i)
		}
		return xs
	}
	// A list of n elements counts 1 + n: under a limit of 10, nine elements
	// decode and ten do not.
	var xs []int
	assert.NoError(t, risor.Decode(list(9), &xs, risor.CopyLimit(10)))
	assert.Equal(t, len(xs), 9)
	err := risor.Decode(list(10), &xs, risor.CopyLimit(10))
	d := limitDiag(t, err, "allocation-exceeded")
	assert.Equal(t, d.Phase, risor.PhaseRun)
	assert.Equal(t, d.Class, "limit")
	assert.True(t, d.Path == nil && d.Span == nil)
	assert.Equal(t, d.Message, "the run needed more than its limit of 10 allocation units")
	// A string counts its size, though Go shares its bytes.
	var s string
	assert.NoError(t, risor.Decode(strings.Repeat("a", 127), &s, risor.CopyLimit(1)))
	limitDiag(t, risor.Decode(strings.Repeat("a", 128), &s, risor.CopyLimit(1)), "allocation-exceeded")
	// A map counts 1 + n and the size of each key; a struct filled from a
	// map counts as the map.
	key := strings.Repeat("k", 128)
	var m map[string]int
	assert.NoError(t, risor.Decode(map[string]any{key: 1.0}, &m, risor.CopyLimit(4)))
	limitDiag(t, risor.Decode(map[string]any{key: 1.0}, &m, risor.CopyLimit(3)), "allocation-exceeded")
	var st struct {
		A []int `json:"a"`
	}
	assert.NoError(t, risor.Decode(map[string]any{"a": list(3)}, &st, risor.CopyLimit(6)))
	limitDiag(t, risor.Decode(map[string]any{"a": list(3)}, &st, risor.CopyLimit(5)), "allocation-exceeded")
	// A value counts at each place it stands: 18 levels of a shared list
	// count 3 for each of 2^19 - 1 lists, past the default.
	var out any
	limitDiag(t, risor.Decode(sharedValue(18), &out), "allocation-exceeded")
	assert.NoError(t, risor.Decode(sharedValue(18), &out, risor.CopyLimit(risor.NoLimit)))
	// It stops at the limit: 2^31 leaves fail at once.
	start := time.Now()
	limitDiag(t, risor.Decode(sharedValue(30), &out), "allocation-exceeded")
	assert.True(t, time.Since(start) < 5*time.Second, time.Since(start))
	// A failure found before the limit stays, and the limit ends the list.
	var pair []int
	err = risor.Decode([]any{"x", list(20)}, &pair, risor.CopyLimit(5))
	var e *risor.Error
	assert.True(t, errors.As(err, &e))
	assert.Equal(t, e.Diagnostics[0].Code, "not-conforming")
}

// A load decodes with the default copy limit whatever the limits of its
// environment (F10 6.1 item 12): 50 references to one string of weight
// 6,400,000 count 51 + 5,000,000 and are refused at step 5.
func TestLoadCopyLimit(t *testing.T) {
	env, err := risor.NewEnv(risor.Limits{Steps: risor.NoLimit, Allocation: risor.NoLimit})
	assert.NoError(t, err)
	var out []string
	err = risor.Load(context.Background(), env, `const s = "a".repeat(6400000); range(50).map(_ => s)`, nil, &out)
	var le *risor.LoadError
	assert.True(t, errors.As(err, &le), err)
	assert.Equal(t, le.Step, risor.StepDecode)
	assert.Equal(t, le.Diagnostics[0].Code, "allocation-exceeded")
	assert.Equal(t, le.Diagnostics[0].Message, "the run needed more than its limit of 1000000 allocation units")
	assert.True(t, le.Diagnostics[0].Path == nil)
	// Ten references count 11 + 1,000,000: still one unit too many. Nine fit.
	err = risor.Load(context.Background(), env, `const s = "a".repeat(6400000); range(10).map(_ => s)`, nil, &out)
	assert.True(t, errors.As(err, &le))
	assert.NoError(t, risor.Load(context.Background(), env, `const s = "a".repeat(6400000); range(9).map(_ => s)`, nil, &out))
	assert.Equal(t, len(out), 9)
}

func usageOf(t *testing.T, env *risor.Env, ctx context.Context, src string, vars risor.Map) (any, risor.Usage, error) {
	t.Helper()
	x, err := risor.Parse(src)
	assert.NoError(t, err)
	p, err := env.Compile(x)
	assert.NoError(t, err, src)
	return p.Measure(ctx, vars)
}

// The copy of an argument into its Go type charges the run before it is
// made (03-host.md 3.5.2 item 10, R420).
func TestFuncCopyCharges(t *testing.T) {
	calls := 0
	count := func(xs []float64) int { calls++; return len(xs) }
	native := risor.Function{Name: "g", Type: "(xs: float[]) => int", Impl: func(*risor.Call, []any) (any, error) { return 1.0, nil }}
	env := newEnv(t, risor.Func("f", count), native,
		risor.Func("join", func(sep string, parts ...string) string { return strings.Join(parts, sep) }),
		risor.Func("pick", func(s string, n int, b bool) int { return n }),
		risor.Func("lists", func(xss ...[]int) int { return len(xss) }))
	ctx := context.Background()
	for src, want := range map[string]risor.Usage{
		// The literal costs 4, and its copy 1 + 3; a function that takes
		// the run's values as they are copies nothing.
		`f([1, 2, 3])`: {Steps: 1, Allocated: 8},
		`g([1, 2, 3])`: {Steps: 1, Allocated: 4},
		`f([])`:        {Steps: 1, Allocated: 2},
		// Scalars and strings copy nothing, through reflection too, and the
		// rest arguments gathered by the binding count nothing for the list.
		`pick("a", 1, true)`:  {Steps: 1, Allocated: 0},
		`join(",", "a", "b")`: {Steps: 1, Allocated: 0},
		`lists([1], [2, 3])`:  {Steps: 1, Allocated: 5 + 5},
	} {
		_, u, err := usageOf(t, env, ctx, src, nil)
		assert.NoError(t, err, src)
		assert.Equal(t, u, want, src)
	}

	// Past the allocation limit the call fails with the run's limit code,
	// which catch does not catch, and the Go function is not called.
	small := newEnv(t, risor.Func("f", count), risor.Limits{Allocation: 7})
	calls = 0
	_, _, err := usageOf(t, small, ctx, `try { f([1, 2, 3]) } catch { -1 }`, nil)
	assert.Equal(t, limitDiag(t, err, "allocation-exceeded").Class, "limit")
	assert.Equal(t, calls, 0)
	_, _, err = usageOf(t, small, ctx, `f([1, 2])`, nil)
	assert.NoError(t, err)
	assert.Equal(t, calls, 1)

	// A tree shared at each of 24 levels, for 1 step and a few units, is
	// refused at the allocation limit in bounded time.
	tenv, src, nodes := treeEnv(t, risor.Limits{})
	start := time.Now()
	_, _, err = usageOf(t, tenv, ctx, src, nil)
	limitDiag(t, err, "allocation-exceeded")
	assert.Equal(t, *nodes, 0)
	assert.True(t, time.Since(start) < 5*time.Second, time.Since(start))
}

type tree struct {
	Kids []tree `json:"kids"`
}

// treeEnv declares size(t: Tree), a Go function of a recursive struct, and
// gives the source of a call of it on a tree shared at each of 24 levels:
// 2^25 - 1 nodes to copy, for 1 step. nodes is the count size found.
func treeEnv(t *testing.T, limits risor.Limits) (*risor.Env, string, *int) {
	t.Helper()
	ty, err := risor.TypeOf[tree]()
	assert.NoError(t, err)
	nodes := new(int)
	var walk func(tree) int
	walk = func(x tree) int {
		n := 1
		for _, k := range x.Kids {
			n += walk(k)
		}
		return n
	}
	env := newEnv(t, risor.NamedTypeOf("Tree", ty), limits,
		risor.Func("size", func(x tree) int { *nodes = walk(x); return *nodes }, risor.Signature("(t: Tree) => int")))
	src := "const a0 = {kids: []};\n"
	for i := 1; i <= 24; i++ {
		p := "a" + strconv.Itoa(i-1)
		src += "const a" + strconv.Itoa(i) + " = {kids: [" + p + ", " + p + "]};\n"
	}
	return env, src + "size(a24)", nodes
}

// The copy tests the run's deadline and cancellation signal as it goes.
func TestFuncCopyDeadline(t *testing.T) {
	xs := make([]any, 300_000)
	for i := range xs {
		xs[i] = float64(i)
	}
	calls := 0
	count := func(xs []float64) int { calls++; return len(xs) }
	env := newEnv(t, risor.Var("xs", "float[]"), risor.Func("f", count),
		risor.Limits{Steps: risor.NoLimit, Allocation: risor.NoLimit, Deadline: 50 * time.Millisecond})
	start := time.Now()
	_, _, err := usageOf(t, env, context.Background(), `len(range(200).map(i => f(xs)))`, risor.Map{"xs": xs})
	limitDiag(t, err, "deadline-exceeded")
	assert.True(t, time.Since(start) < 2*time.Second, time.Since(start))
	assert.True(t, calls < 200, calls)

	// A host function cancels the run: it ends cancelled, and f is not
	// called.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := risor.Function{Name: "stop", Type: "() => int", Impl: func(*risor.Call, []any) (any, error) { cancel(); return 1.0, nil }}
	cenv := newEnv(t, risor.Var("xs", "float[]"), risor.Func("f", count), stop)
	calls = 0
	_, _, err = usageOf(t, cenv, ctx, `[stop(), f(xs)]`, risor.Map{"xs": xs[:5000]})
	limitDiag(t, err, "cancelled")
	assert.Equal(t, calls, 0)

	// The call is one step, so within one copy only the copy's own tests
	// can see the deadline or the cancellation. With the allocation limit
	// off, the tree's copy stops at either.
	tenv, src, nodes := treeEnv(t, risor.Limits{Allocation: risor.NoLimit, Deadline: 30 * time.Millisecond})
	start = time.Now()
	_, _, err = usageOf(t, tenv, context.Background(), src, nil)
	limitDiag(t, err, "deadline-exceeded")
	assert.Equal(t, *nodes, 0)
	assert.True(t, time.Since(start) < 2*time.Second, time.Since(start))
	tenv, src, nodes = treeEnv(t, risor.Limits{Allocation: risor.NoLimit})
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	time.AfterFunc(30*time.Millisecond, cancel2)
	start = time.Now()
	_, _, err = usageOf(t, tenv, ctx2, src, nil)
	limitDiag(t, err, "cancelled")
	assert.Equal(t, *nodes, 0)
	assert.True(t, time.Since(start) < 2*time.Second, time.Since(start))
}

// The JSON text made for a parameter with UnmarshalJSON may not pass what
// the run may still allocate. Past it, the run fails with its own
// allocation-exceeded, which no catch catches, and the function is not
// called. A string of 2,560 control characters counts 40 units in the copy,
// and its text, each written as \u0001, has size 240.
func TestFuncJSONTextArgument(t *testing.T) {
	calls := 0
	f := func(xs []rawJSON) int { calls++; return len(xs) }
	s := strings.Repeat("\x01", 2560)
	ctx := context.Background()
	small := newEnv(t, risor.Var("s", "string"), risor.Func("f", f, risor.Signature("(xs: string[]) => int")), risor.Limits{Allocation: 200})
	_, _, err := usageOf(t, small, ctx, `try { f([s]) } catch { -1 }`, risor.Map{"s": s})
	d := limitDiag(t, err, "allocation-exceeded")
	assert.Equal(t, d.Class, "limit")
	assert.Equal(t, d.Message, "the run needed more than its limit of 200 allocation units")
	assert.Equal(t, calls, 0)
	large := newEnv(t, risor.Var("s", "string"), risor.Func("f", f, risor.Signature("(xs: string[]) => int")), risor.Limits{Allocation: 1000})
	v, _, err := usageOf(t, large, ctx, `f([s])`, risor.Map{"s": s})
	assert.NoError(t, err)
	assert.Equal(t, v, 1.0)
	assert.Equal(t, calls, 1)
}

// A string whose length alone passes the copy limit is refused before it
// is read. "€" weighs a third of its bytes, so the refusal by length and by
// weight meet: 703 of them have size 10, 704 size 11. An ASCII string of
// 704 bytes, also size 11, is refused by its weight.
func TestDecodeLongString(t *testing.T) {
	var s string
	assert.NoError(t, risor.Decode(strings.Repeat("€", 703), &s, risor.CopyLimit(10)))
	d := limitDiag(t, risor.Decode(strings.Repeat("€", 704), &s, risor.CopyLimit(10)), "allocation-exceeded")
	assert.Equal(t, d.Message, "the run needed more than its limit of 10 allocation units")
	limitDiag(t, risor.Decode(strings.Repeat("a", 704), &s, risor.CopyLimit(10)), "allocation-exceeded")
	var xs []any
	limitDiag(t, risor.Decode([]any{strings.Repeat("€", 704)}, &xs, risor.CopyLimit(12)), "allocation-exceeded")
	assert.NoError(t, risor.Decode([]any{strings.Repeat("€", 703)}, &xs, risor.CopyLimit(12)))
	// Into an int, a string is not copied: it is the wrong kind, whatever
	// its length.
	var n int
	err := risor.Decode(strings.Repeat("€", 7040), &n, risor.CopyLimit(10))
	assert.Equal(t, limitDiag(t, err, "not-conforming").Code, "not-conforming")
}

type textCap struct{ n int }

func (t textCap) MarshalText() ([]byte, error)  { return []byte("ok"), nil }
func (t *textCap) UnmarshalText(b []byte) error { t.n = len(b); return nil }

// Top-level arguments decoded via encoding.TextUnmarshaler or json.Unmarshaler
// copy the string into bytes/JSON text, so they charge allocation units even
// at depth == d.top (including variadic rest elements) and stop at the run's
// allocation limit before allocating.
func TestFuncTopLevelUnmarshalerCharges(t *testing.T) {
	ctx := context.Background()
	s := strings.Repeat("a", 6400) // weight 6400 -> 100 units

	// TextUnmarshaler at top level (value, pointer, and variadic).
	textCalls := 0
	textFn := func(v textCap) int { textCalls++; return v.n }
	textPtrFn := func(v *textCap) int { textCalls++; return v.n }
	textVarFn := func(vs ...textCap) int { textCalls++; return len(vs) }
	env := newEnv(t,
		risor.Var("s", "string"),
		risor.Func("ft", textFn),
		risor.Func("ftp", textPtrFn),
		risor.Func("ftv", textVarFn),
		risor.Limits{Allocation: 250},
	)
	v, u, err := usageOf(t, env, ctx, `ft(s)`, risor.Map{"s": s})
	assert.NoError(t, err)
	assert.Equal(t, v, 6400.0)
	assert.Equal(t, u.Allocated, int64(100))
	assert.Equal(t, textCalls, 1)

	_, u, err = usageOf(t, env, ctx, `ftp(s)`, risor.Map{"s": s})
	assert.NoError(t, err)
	assert.Equal(t, u.Allocated, int64(100))

	_, u, err = usageOf(t, env, ctx, `ftv(s, s)`, risor.Map{"s": s})
	assert.NoError(t, err)
	assert.Equal(t, u.Allocated, int64(200))

	// Over budget: refused with allocation-exceeded (class limit) before calling Go fn.
	textCalls = 0
	_, _, err = usageOf(t, env, ctx, `try { [ft(s), ft(s), ft(s)] } catch { -1 }`, risor.Map{"s": s})
	assert.Equal(t, limitDiag(t, err, "allocation-exceeded").Class, "limit")
	assert.Equal(t, textCalls, 2)

	smallText := newEnv(t, risor.Var("s", "string"), risor.Func("ft", textFn), risor.Limits{Allocation: 50})
	textCalls = 0
	_, _, err = usageOf(t, smallText, ctx, `try { ft(s) } catch { -1 }`, risor.Map{"s": s})
	assert.Equal(t, limitDiag(t, err, "allocation-exceeded").Class, "limit")
	assert.Equal(t, textCalls, 0)

	// json.Unmarshaler at top level (rawJSON).
	jsonCalls := 0
	jsonFn := func(r rawJSON) int { jsonCalls++; return len(r.text) }
	jenv := newEnv(t,
		risor.Var("s", "string"),
		risor.Func("fj", jsonFn, risor.Signature("(x: string) => int")),
		risor.Limits{Allocation: 250},
	)
	_, u, err = usageOf(t, jenv, ctx, `fj(s)`, risor.Map{"s": s})
	assert.NoError(t, err)
	assert.Equal(t, u.Allocated, int64(100))
	assert.Equal(t, jsonCalls, 1)

	// Repeated top-level calls accumulate allocation and hit limit.
	jsonCalls = 0
	_, _, err = usageOf(t, jenv, ctx, `try { [fj(s), fj(s), fj(s)] } catch { -1 }`, risor.Map{"s": s})
	assert.Equal(t, limitDiag(t, err, "allocation-exceeded").Class, "limit")
	assert.Equal(t, jsonCalls, 2)

	smallJSON := newEnv(t,
		risor.Var("s", "string"),
		risor.Func("fj", jsonFn, risor.Signature("(x: string) => int")),
		risor.Limits{Allocation: 50},
	)
	jsonCalls = 0
	_, _, err = usageOf(t, smallJSON, ctx, `try { fj(s) } catch { -1 }`, risor.Map{"s": s})
	assert.Equal(t, limitDiag(t, err, "allocation-exceeded").Class, "limit")
	assert.Equal(t, jsonCalls, 0)
}
