package risor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

// Adversarial regression tests for limits, the host boundary, nested runs with
// Remaining(), host data conformance, and editor tools (issue #704).

func risorErrCode(t *testing.T, err error) string {
	t.Helper()
	assert.Error(t, err)
	var re *risor.Error
	assert.True(t, errors.As(err, &re))
	assert.True(t, len(re.Diagnostics) > 0)
	return re.Diagnostics[0].Code
}

type uncomparableOpaqueBox struct {
	Data any
}

func (uncomparableOpaqueBox) OpaqueType() string { return "Box" }

func TestAdversarialLimitsAndOOMBeforeCharge(t *testing.T) {
	ctx := context.Background()
	env, err := risor.NewEnv(
		risor.Groups("time", "json", "base64", "math"),
		risor.Var("s", "string"),
		risor.Var("xs", "any[]"),
	)
	assert.NoError(t, err)

	// Exponential / huge arguments fail at step or range limits.
	for _, tc := range []struct {
		src  string
		code string
	}{
		{`"a".repeat(1000000000000000)`, "steps-exceeded"},
		{`range(1000000000000000)`, "steps-exceeded"},
		{`2 ** 10000`, "number-range"},
	} {
		ast, err := risor.Parse(tc.src)
		assert.NoError(t, err)
		p, err := env.Compile(ast)
		assert.NoError(t, err)
		_, err = p.Run(ctx, risor.Map{"s": "", "xs": []any{}})
		assert.Equal(t, risorErrCode(t, err), tc.code)
	}

	// OOM-before-charge: list methods, json.parse, and padStart with tiny allocation limit.
	tiny, err := env.With(risor.Limits{Steps: 10_000_000, Allocation: 5})
	assert.NoError(t, err)
	bigList := make([]any, 100_000)
	for i := range bigList {
		bigList[i] = float64(i)
	}
	for _, expr := range []string{
		`xs.map(x => x)`,
		`xs.sortBy(x => x)`,
	} {
		ast, err := risor.Parse(expr)
		assert.NoError(t, err)
		p, err := tiny.Compile(ast)
		assert.NoError(t, err)
		_, err = p.Run(ctx, risor.Map{"s": "", "xs": bigList})
		assert.Equal(t, risorErrCode(t, err), "allocation-exceeded")
	}

	// padStart with huge fill string bounds work to min(len(fill), m) and rejects allocation-exceeded.
	astPad, err := risor.Parse(`"x".padStart(100000, s)`)
	assert.NoError(t, err)
	pPad, err := tiny.Compile(astPad)
	assert.NoError(t, err)
	_, err = pPad.Run(ctx, risor.Map{"s": strings.Repeat("a", 100_000), "xs": []any{}})
	assert.Equal(t, risorErrCode(t, err), "allocation-exceeded")

	// padStart with small missing count and huge fill string succeeds fast without reading all of fill.
	astPadSmall, err := risor.Parse(`"x".padStart(4, s)`)
	assert.NoError(t, err)
	pPadSmall, err := env.Compile(astPadSmall)
	assert.NoError(t, err)
	v, err := pPadSmall.Run(ctx, risor.Map{"s": "abc" + strings.Repeat("z", 500_000), "xs": []any{}})
	assert.NoError(t, err)
	assert.Equal(t, v, "abcx")

	// time.duration stays linear on many terms with one long fraction.
	astDur, err := risor.Parse(`time.duration(s)`)
	assert.NoError(t, err)
	pDur, err := env.Compile(astDur)
	assert.NoError(t, err)
	dur := "0." + strings.Repeat("0", 10_000) + "1s" + strings.Repeat("1s", 10_000)
	t0 := time.Now()
	dv, err := pDur.Run(ctx, risor.Map{"s": dur, "xs": []any{}})
	assert.NoError(t, err)
	assert.Equal(t, dv, 10_000.0)
	assert.True(t, time.Since(t0) < 2*time.Second)
}

func TestAdversarialSourceSizeNestingCheckerDepthAndDeadline(t *testing.T) {
	ctx := context.Background()
	env, err := risor.NewEnv(risor.Var("a", "int"))
	assert.NoError(t, err)

	big := "1" + strings.Repeat(" ", 1_048_576)
	_, err = risor.Parse(big)
	assert.Equal(t, risorErrCode(t, err), "source-too-large")
	_, err = risor.ParseTemplate(big)
	assert.Equal(t, risorErrCode(t, err), "source-too-large")
	_, err = risor.Format(big)
	assert.Equal(t, risorErrCode(t, err), "source-too-large")
	_, err = risor.FormatTemplate(big)
	assert.Equal(t, risorErrCode(t, err), "source-too-large")
	assert.Equal(t, len(env.Complete(big, risor.Pos{Line: 1, Column: 2}).Items), 0)
	assert.True(t, env.Hover(big, risor.Pos{Line: 1, Column: 2}) == nil)

	_, err = risor.Parse(strings.Repeat("(", 500))
	assert.Equal(t, risorErrCode(t, err), "nesting-exceeded")

	// 25-level DAG record type hits check-limit.
	var dag strings.Builder
	dag.WriteString("const a0 = {x: 1, y: 1};\n")
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&dag, "const a%d = {x: a%d, y: a%d};\n", i, i-1, i-1)
	}
	dag.WriteString("a25")
	astDag, err := risor.Parse(dag.String())
	assert.NoError(t, err)
	_, err = env.Compile(astDag)
	assert.Equal(t, risorErrCode(t, err), "check-limit")

	// Depth limit across recursion and walk.
	recEnv, err := risor.NewEnv(risor.Limits{Depth: 20})
	assert.NoError(t, err)
	for _, src := range []string{
		`const f = (n: int): int => n <= 0 ? 0 : f(n - 1); f(100)`,
		`walk(0, (n, d) => d < 50 ? [n + 1] : null)`,
	} {
		ast, err := risor.Parse(src)
		assert.NoError(t, err)
		p, err := recEnv.Compile(ast)
		assert.NoError(t, err)
		_, err = p.Run(ctx, nil)
		assert.Equal(t, risorErrCode(t, err), "depth-exceeded")
	}

	// Deadline and context cancellation stop tight step loops promptly.
	dlEnv, err := risor.NewEnv(risor.Limits{Steps: risor.NoLimit, Allocation: risor.NoLimit, Deadline: 25 * time.Millisecond})
	assert.NoError(t, err)
	astLoop, err := risor.Parse(`const xs = range(10000); xs.map(x => xs.map(y => x + y))`)
	assert.NoError(t, err)
	pLoop, err := dlEnv.Compile(astLoop)
	assert.NoError(t, err)
	t0 := time.Now()
	_, err = pLoop.Run(ctx, nil)
	assert.Equal(t, risorErrCode(t, err), "deadline-exceeded")
	assert.True(t, time.Since(t0) < 2*time.Second)

	noDL, err := risor.NewEnv(risor.Limits{Steps: risor.NoLimit, Allocation: risor.NoLimit})
	assert.NoError(t, err)
	pCancel, err := noDL.Compile(astLoop)
	assert.NoError(t, err)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = pCancel.Run(cctx, nil)
	assert.Equal(t, risorErrCode(t, err), "cancelled")
}

func TestAdversarialOpaqueAndHostBoundary(t *testing.T) {
	ctx := context.Background()

	// Regression: SameOpaque on a comparable struct type holding an uncomparable
	// slice inside an interface field must return false, never panic / internal-error.
	oEnv, err := risor.NewEnv(
		risor.OpaqueType{Name: "Box"},
		risor.Var("a", "Box"),
		risor.Var("b", "Box"),
	)
	assert.NoError(t, err)
	astEq, err := risor.Parse(`a == b`)
	assert.NoError(t, err)
	pEq, err := oEnv.Compile(astEq)
	assert.NoError(t, err)
	got, err := pEq.Run(ctx, risor.Map{
		"a": uncomparableOpaqueBox{Data: []int{1, 2}},
		"b": uncomparableOpaqueBox{Data: []int{1, 2}},
	})
	assert.NoError(t, err)
	assert.Equal(t, got, false)

	// Regression: cyclic Go pointer (var cyc any; cyc = &cyc) must not stack-overflow
	// in value.KindOf / value.Read, and a 65-level pointer chain ending at int(1)
	// must stay consistently opaque across type(x), x == x, and x == 1.
	var cyc any
	cyc = &cyc
	cEnv, err := risor.NewEnv(risor.Var("x", "any"))
	assert.NoError(t, err)
	astX, err := risor.Parse(`type(x)`)
	assert.NoError(t, err)
	pX, err := cEnv.Compile(astX)
	assert.NoError(t, err)
	kindStr, err := pX.Run(ctx, risor.Map{"x": cyc})
	assert.NoError(t, err)
	assert.Equal(t, kindStr, "opaque")

	var p65 any = int(1)
	for range 65 {
		p := new(any)
		*p = p65
		p65 = p
	}
	kindStr, err = pX.Run(ctx, risor.Map{"x": p65})
	assert.NoError(t, err)
	assert.Equal(t, kindStr, "opaque")

	astSelfEq, err := risor.Parse(`[x == x, x == 1]`)
	assert.NoError(t, err)
	pSelfEq, err := cEnv.Compile(astSelfEq)
	assert.NoError(t, err)
	eqRes, err := pSelfEq.Run(ctx, risor.Map{"x": p65})
	assert.NoError(t, err)
	assert.Equal(t, eqRes, []any{true, false})
	cycEqRes, err := pSelfEq.Run(ctx, risor.Map{"x": cyc})
	assert.NoError(t, err)
	assert.Equal(t, cycEqRes, []any{true, false})

	// Host boundary unwraps deepPointer back to the original pointer across
	// Program.Run/Measure, containers, entry-point Call/CallRecord, host
	// function arguments (native and Func-bound), and fail() diagnostic data.
	astRetX, err := risor.Parse(`x`)
	assert.NoError(t, err)
	pRetX, err := cEnv.Compile(astRetX)
	assert.NoError(t, err)
	retP65, err := pRetX.Run(ctx, risor.Map{"x": p65})
	assert.NoError(t, err)
	assert.True(t, retP65 == p65)
	retCyc, err := pRetX.Run(ctx, risor.Map{"x": cyc})
	assert.NoError(t, err)
	assert.True(t, retCyc == cyc)

	astWrap, err := risor.Parse(`{ list: [x], single: x }`)
	assert.NoError(t, err)
	pWrap, err := cEnv.Compile(astWrap)
	assert.NoError(t, err)
	wrapped, err := pWrap.Run(ctx, risor.Map{"x": p65})
	assert.NoError(t, err)
	wm := wrapped.(map[string]any)
	assert.True(t, wm["single"] == p65)
	assert.True(t, wm["list"].([]any)[0] == p65)

	astEntry, err := risor.Parse(`export const id = (v: any) => v;`)
	assert.NoError(t, err)
	pEntry, err := cEnv.Compile(astEntry)
	assert.NoError(t, err)
	callRes, err := pEntry.Call(ctx, "id", []any{p65}, nil)
	assert.NoError(t, err)
	assert.True(t, callRes == p65)
	callRecRes, err := pEntry.CallRecord(ctx, "id", map[string]any{"v": p65}, nil)
	assert.NoError(t, err)
	assert.True(t, callRecRes == p65)

	var seenNative, seenNativeElem, seenBound any
	hEnv, err := risor.NewEnv(
		risor.Var("x", "any"),
		risor.Function{
			Name: "echo",
			Type: "(a: any, b: any[]) => any",
			Impl: func(_ *risor.Call, args []any) (any, error) {
				seenNative = args[0]
				seenNativeElem = args[1].([]any)[0]
				return args[0], nil
			},
		},
		risor.Func("boundEcho", func(a any) any {
			seenBound = a
			return a
		}),
	)
	assert.NoError(t, err)
	astEcho, err := risor.Parse(`const y = echo(x, [x]); const z = boundEcho(x); [y == x, z == x, type(y), y]`)
	assert.NoError(t, err)
	pEcho, err := hEnv.Compile(astEcho)
	assert.NoError(t, err)
	echoOut, err := pEcho.Run(ctx, risor.Map{"x": p65})
	assert.NoError(t, err)
	echoList := echoOut.([]any)
	assert.Equal(t, echoList[0], true)
	assert.Equal(t, echoList[1], true)
	assert.Equal(t, echoList[2], "opaque")
	assert.True(t, echoList[3] == p65)
	assert.True(t, seenNative == p65)
	assert.True(t, seenNativeElem == p65)
	assert.True(t, seenBound == p65)

	astFailData, err := risor.Parse(`fail("deep", x)`)
	assert.NoError(t, err)
	pFailData, err := cEnv.Compile(astFailData)
	assert.NoError(t, err)
	_, err = pFailData.Run(ctx, risor.Map{"x": p65})
	var failErr *risor.Error
	assert.True(t, errors.As(err, &failErr))
	assert.True(t, failErr.Diagnostics[0].Data == p65)

	// Host function panic is uncatchable and nested RisorError cause depth caps at 8 in JSON.
	pEnv, err := risor.NewEnv(risor.Function{
		Name: "crash",
		Type: "() => int !",
		Impl: func(*risor.Call, []any) (any, error) { panic("boom") },
	})
	assert.NoError(t, err)
	astTry, err := risor.Parse(`try { crash() } catch { 0 }`)
	assert.NoError(t, err)
	pTry, err := pEnv.Compile(astTry)
	assert.NoError(t, err)
	_, err = pTry.Run(ctx, nil)
	assert.Equal(t, risorErrCode(t, err), "function-panic")

	// 12 nested host calls: JSON rendering caps cause chain at depth 8.
	inner, err := risor.NewEnv(risor.Function{
		Name: "leaf",
		Type: "() => int !",
		Impl: func(*risor.Call, []any) (any, error) { return nil, errors.New("leaf-err") },
	})
	assert.NoError(t, err)
	for i := 0; i < 12; i++ {
		nextEnv := inner
		callSrc := "leaf()"
		if i > 0 {
			callSrc = fmt.Sprintf("c%d()", i-1)
		}
		callAST, err := risor.Parse(callSrc)
		assert.NoError(t, err)
		inner, err = risor.NewEnv(risor.Function{
			Name: fmt.Sprintf("c%d", i),
			Type: "() => int !",
			Impl: func(c *risor.Call, _ []any) (any, error) {
				child, err := nextEnv.With(risor.Budget(c.Remaining()))
				if err != nil {
					return nil, err
				}
				p, err := child.Compile(callAST)
				if err != nil {
					return nil, err
				}
				return p.Run(c.Context(), nil)
			},
		})
		assert.NoError(t, err)
	}
	astTop, err := risor.Parse("c11()")
	assert.NoError(t, err)
	pTop, err := inner.Compile(astTop)
	assert.NoError(t, err)
	_, err = pTop.Run(ctx, nil)
	var re *risor.Error
	assert.True(t, errors.As(err, &re))
	var d map[string]any
	assert.NoError(t, json.Unmarshal([]byte(risor.RenderJSON(re.Diagnostics)), &d))
	depth := 0
	for {
		c, ok := d["cause"].(map[string]any)
		if !ok {
			break
		}
		depth++
		d = c
	}
	assert.Equal(t, depth, 8)
}

func TestAdversarialRemainingAndHostConformance(t *testing.T) {
	ctx := context.Background()

	// Nested runs with Remaining() cannot amplify step budget even across try/catch.
	childEnv, err := risor.NewEnv()
	assert.NoError(t, err)
	childAST, err := risor.Parse(`range(20).map(x => x + 1)`)
	assert.NoError(t, err)
	parent, err := risor.NewEnv(
		risor.Limits{Steps: 100, Allocation: 100},
		risor.Function{
			Name: "sub",
			Type: "() => int !",
			Impl: func(c *risor.Call, _ []any) (any, error) {
				child, err := childEnv.With(risor.Budget(c.Remaining()))
				if err != nil {
					return nil, err
				}
				p, err := child.Compile(childAST)
				if err != nil {
					return nil, err
				}
				_, u, runErr := p.Measure(c.Context(), nil)
				if err := c.Charge(u.Steps); err != nil {
					return nil, err
				}
				if err := c.Allocate(u.Allocated); err != nil {
					return nil, err
				}
				var re *risor.Error
				if errors.As(runErr, &re) && len(re.Diagnostics) > 0 {
					switch re.Diagnostics[0].Code {
					case "steps-exceeded":
						return nil, c.Charge(math.MaxInt64)
					case "allocation-exceeded":
						return nil, c.Allocate(math.MaxInt64)
					}
				}
				return int64(1), runErr
			},
		},
	)
	assert.NoError(t, err)
	astRun, err := risor.Parse(`try { range(10).map(_ => sub()) } catch { [] }`)
	assert.NoError(t, err)
	pRun, err := parent.Compile(astRun)
	assert.NoError(t, err)
	_, err = pRun.Run(ctx, nil)
	assert.Equal(t, risorErrCode(t, err), "steps-exceeded")

	// Regression: ConformAll on a tagged union with a bad host number (NaN / MaxInt64)
	// in the tag field must report "found number", matching Conform.
	ut := risor.TaggedUnionType(
		risor.ExactRecordType(risor.FieldType{Key: "kind", Type: risor.LiteralType("a")}),
		risor.ExactRecordType(risor.FieldType{Key: "kind", Type: risor.LiteralType("b")}),
	)
	for _, bad := range []any{math.NaN(), math.Inf(1), int64(math.MaxInt64)} {
		v := map[string]any{"kind": bad}
		cErr := risor.Conform(v, ut)
		assert.Error(t, cErr)
		var ce *risor.Error
		assert.True(t, errors.As(cErr, &ce))
		all := risor.ConformAll(v, ut, 10)
		assert.Equal(t, len(all), 1)
		assert.Equal(t, all[0].Code, "not-conforming")
		assert.Equal(t, all[0].Message, ce.Diagnostics[0].Message)
		assert.Contains(t, all[0].Message, "found number")
	}

	// Cyclic map hits depth-exceeded in JSONText and in recursive type conformance.
	cycMap := map[string]any{}
	cycMap["self"] = cycMap
	_, err = risor.JSONText(cycMap)
	assert.Equal(t, risorErrCode(t, err), "depth-exceeded")

	recEnv, err := risor.NewEnv(risor.NamedType("Node", "{ self: Node }"), risor.Var("x", "any"))
	assert.NoError(t, err)
	astAs, err := risor.Parse(`x as Node`)
	assert.NoError(t, err)
	pAs, err := recEnv.Compile(astAs)
	assert.NoError(t, err)
	_, err = pAs.Run(ctx, risor.Map{"x": cycMap})
	assert.Equal(t, risorErrCode(t, err), "depth-exceeded")

	// Invalid UTF-8 host string replaces each maximal subpart with U+FFFD (03 3.4.5).
	strEnv, err := risor.NewEnv(risor.Var("s", "string"))
	assert.NoError(t, err)
	astS, err := risor.Parse(`s`)
	assert.NoError(t, err)
	pS, err := strEnv.Compile(astS)
	assert.NoError(t, err)
	sv, err := pS.Run(ctx, risor.Map{"s": string([]byte{'a', 0xe2, 0x82, 'A'})})
	assert.NoError(t, err)
	assert.Equal(t, sv, "a\uFFFDA")
}

func TestAdversarialEditorToolsOnHostileText(t *testing.T) {
	env, err := risor.NewEnv(risor.Var("a", "int"), risor.Var("s", "string"))
	assert.NoError(t, err)

	hostile := []string{
		strings.Repeat("(", 5_000),
		strings.Repeat("{", 5_000),
		strings.Repeat("[", 5_000),
		strings.Repeat("const a = ; ", 5_000),
		strings.Repeat("a + ", 10_000),
		strings.Repeat("if (1) { ", 500),
		"\"\"\"\n" + strings.Repeat("a", 20_000),
		strings.Repeat("/*\n", 5_000),
		"const a = 1;\x00\x00\x00a.",
		string([]byte{'c', 'o', 'n', 's', 't', ' ', 'a', ' ', '=', ' ', 0xff, 0xfe, 0xfd, ' ', 'a', '.'}),
	}
	for _, text := range hostile {
		t0 := time.Now()
		_ = env.Complete(text, risor.Pos{Line: 1, Column: len(text) + 1})
		_ = env.Hover(text, risor.Pos{Line: 1, Column: 2})
		_, _ = risor.Format(text)
		assert.True(t, time.Since(t0) < 2*time.Second)
	}
}

// Second adversarial review, finding 10. A run keeps the weight of a long
// string, and a weight's pass stops once the charge it is for must fail. So
// work that weighs one string at each of many uses passes over it once.
// Before, each program passed over the whole string at each use: from 0.9 s
// to 6 s each on an M-series Mac. After, a few milliseconds.
func TestAdversarialStringWeights(t *testing.T) {
	ctx := context.Background()
	env, err := risor.NewEnv(risor.Var("h", "any"))
	assert.NoError(t, err)
	h := strings.Repeat("é", 2_000_000)
	const pre = "const s = \"a\".repeat(2000000);\nconst xs = range(2000).map(_ => s);\n"
	for src, want := range map[string]string{
		`xs.join("")`:                               "steps-exceeded",
		`xs.sort()[0] == s`:                         "steps-exceeded",
		`len(xs.indexBy(x => x))`:                   "steps-exceeded",
		`len(string(xs))`:                           "steps-exceeded",
		`len(range(1000).map(_ => s.repeat(0)))`:    "",
		`len(range(1000).filter(_ => h is string))`: "",
	} {
		x, err := risor.Parse(pre + src)
		assert.NoError(t, err)
		p, err := env.Compile(x)
		assert.NoError(t, err, src)
		t0 := time.Now()
		_, err = p.Run(ctx, risor.Map{"h": h})
		d := time.Since(t0)
		if want == "" {
			assert.NoError(t, err, src)
		} else {
			assert.Equal(t, risorErrCode(t, err), want, src)
		}
		t.Logf("%s: %v", src, d)
		assert.True(t, d < 250*time.Millisecond, src)
	}
}

type adversarialDoc struct {
	S string `json:"s"`
}

// Second adversarial review, finding 11: the typed layer compares a host
// string with the run's kept read of it, and does not validate it again at
// each ==. Before, 2000 comparisons on 4 MB took about 2 s; after, a few
// milliseconds.
func TestAdversarialTypedStringEquality(t *testing.T) {
	ty, err := risor.TypeOf[adversarialDoc]()
	assert.NoError(t, err)
	env, err := risor.NewEnv(risor.VarType("d", ty))
	assert.NoError(t, err)
	x, err := risor.Parse(`[len(range(2000).filter(_ => d.s == "a")), len(range(2000).filter(_ => d.s != "a"))]`)
	assert.NoError(t, err)
	p, err := env.Compile(x)
	assert.NoError(t, err)
	t0 := time.Now()
	v, err := p.Run(context.Background(), risor.Map{"d": adversarialDoc{S: strings.Repeat("b", 4_000_000)}})
	d := time.Since(t0)
	assert.NoError(t, err)
	assert.Equal(t, v, any([]any{0.0, 2000.0}))
	t.Logf("typed ==: %v", d)
	assert.True(t, d < 250*time.Millisecond)
}

// Issue #752: no limit applies to a check, so the checker's own cost must
// not grow much faster than the source. Each program below took from 6 s to
// over 30 s, or from 500 MB to 1.1 GB, to check on an M-series Mac before;
// each now takes milliseconds to a few hundred, and tens of megabytes. The
// bounds are loose so that a loaded machine does not fail them. checkCost
// gives the time and the peak growth of the heap while f runs.
func checkCost(f func()) (time.Duration, uint64) {
	runtime.GC()
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	base := s[0].Value.Uint64()
	var peak atomic.Uint64
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		for {
			metrics.Read(s)
			if v := s[0].Value.Uint64(); v > base && v-base > peak.Load() {
				peak.Store(v - base)
			}
			select {
			case <-done:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	t0 := time.Now()
	f()
	d := time.Since(t0)
	close(done)
	wg.Wait()
	return d, peak.Load()
}

func TestAdversarialCheckCost(t *testing.T) {
	gen := func(n int, f func(i int) string, sep string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = f(i)
		}
		return strings.Join(parts, sep)
	}
	dag := func(leaf string, n int) string {
		var b strings.Builder
		fmt.Fprintf(&b, "const a0 = {l: %s, r: %s}; ", leaf, leaf)
		for k := 1; k <= n; k++ {
			fmt.Fprintf(&b, "const a%d = {l: a%d, r: a%d}; ", k, k-1, k-1)
		}
		return b.String()
	}
	union := func(n int) string {
		return "type Un = " + gen(n, func(i int) string { return fmt.Sprintf(`{k: "a%d", v: int}`, i) }, " | ") + "; const u = x as Un; "
	}
	members := gen(2000, func(i int) string { return fmt.Sprintf("v%d", i) }, ",")
	factDecls := []risor.Decl{risor.SomeNotNull(strings.Split(members, ",")...)}
	for _, m := range strings.Split(members, ",") {
		factDecls = append(factDecls, risor.Var(m, "int | null"))
	}
	// The expected result of the cases that fit a map literal to a type.
	expect := map[string]string{
		"fit of spreads of a record":       "map<int>",
		"fit of spreads of any":            "map<int>",
		"fit to a record of 64,000 fields": "{" + gen(64000, func(i int) string { return fmt.Sprintf("a%d: int", i) }, ", ") + "}",
		"fit to a map of 64,000 entries":   "map<int>",
	}
	for _, tc := range []struct {
		name  string
		decls []risor.Decl
		src   string
		hover bool // hover at the start, which keeps the types of nodes
	}{
		// The facts of a left spine of && and || were gathered again at
		// each step: 28 s for 2,000 terms.
		{"and chain", []risor.Decl{risor.Var("c", "bool")}, "c" + strings.Repeat("&&c", 2000), false},
		{"or and chain", []risor.Decl{risor.Var("c", "bool")}, "c" + strings.Repeat("&&c||c", 1000), false},
		// Each test of a path searched every fact: 21 s.
		{"not-null and chain", []risor.Decl{risor.Var("m", "any")}, gen(2000, func(i int) string { return fmt.Sprintf("m.a%d!=null", i) }, "&&"), false},
		// Each read of a narrowed path replayed every fact, and each
		// union of the || was made from all variants: over 30 s.
		{"or of is", []risor.Decl{risor.Var("v", "any")}, "if (" + gen(500, func(i int) string { return fmt.Sprintf(`v is {tag: "t%d"}`, i) }, " || ") + ") { v.tag } else { 2 }", false},
		{"match of a tag", []risor.Decl{risor.Var("x", "any")}, union(200) + "match u.k {" + gen(200, func(i int) string { return fmt.Sprintf(`"a%d" => u.v`, i) }, ", ") + "}", false},
		{"else-if of a tag", []risor.Decl{risor.Var("x", "any")}, union(300) + gen(300, func(i int) string { return fmt.Sprintf(`if (u.k == "a%d") { u.v } else `, i) }, "") + "{ 0 }", false},
		// The duplicate arms were found by comparing each pair: 12 s.
		{"match of strings", []risor.Decl{risor.Var("x", "string")}, "match x {" + gen(32000, func(i int) string { return fmt.Sprintf(`"a%d"=>1,`, i) }, "") + "_=>0}", false},
		// The record was copied and sorted for each key: over 30 s.
		{"map literal", nil, "{" + gen(32000, func(i int) string { return fmt.Sprintf("a%d:1", i) }, ",") + "}", false},
		{"map of spreads", nil, "{" + gen(16000, func(i int) string { return fmt.Sprintf("...{a%d: 1}", i) }, ",") + "}", false},
		// Each diagnostic copied the whole text of its span: 21 s.
		{"is any chain", []risor.Decl{risor.Var("x", "any")}, "x" + strings.Repeat(" is any", 32000), false},
		// A ?? over the members of a host fact read the whole fact: 19 s.
		{"?? over a host fact", factDecls, strings.ReplaceAll(members, ",", " ?? "), false},
		// The whole type was printed before the message cut it: 1.1 GB.
		{"diagnostic of a large type", nil, `const a0 = {l: "` + strings.Repeat("x", 65536) + `", r: 1}; ` + dag("a0", 12)[len("const a0 = {l: a0, r: a0}; "):] + "a12 + 1", false},
		// Join kept no memo, so a shared type was expanded: 503 MB.
		{"join of shared types", []risor.Decl{risor.Var("c", "bool")}, dag("1", 13) + strings.ReplaceAll(dag(`"s"`, 13), "const a", "const b") + gen(50, func(i int) string { return fmt.Sprintf("const j%d = c ? a13 : b13; ", i) }, "") + "1", false},
		// Each node of a ?? chain of literals kept its type: 1 GB.
		{"?? chain of literals", []risor.Decl{risor.Var("x", `"q" | null`)}, "x" + gen(8000, func(i int) string { return fmt.Sprintf(` ?? "a%d"`, i) }, ""), false},
		{"hover on a ?? chain of literals", []risor.Decl{risor.Var("x", `"q" | null`)}, "x" + gen(8000, func(i int) string { return fmt.Sprintf(` ?? "a%d"`, i) }, ""), true},
		// A member chain read while a fact is in force walks down the index
		// of the facts one key at a time. A chain has no nesting limit, and
		// a lookup of the whole path at each key was quadratic: over 30 s
		// for 200,000 keys, and for 100,000 on the fact's own path.
		{"member chain beside a fact", []risor.Decl{risor.Var("a", "any"), risor.Var("b", "any")}, "a != null ? b" + strings.Repeat(".x", 200_000) + " : null", false},
		{"member chain on a fact's path", []risor.Decl{risor.Var("b", "any")}, "b" + strings.Repeat(".x", 100_000) + " != null ? b" + strings.Repeat(".x", 100_000) + " : null", false},
		// Each string index made a type of its own, and each site was kept
		// in a set as well as a list: 352 MB for the outcome command at
		// 200,000 steps, of which this tests half.
		{"index chain beside a fact", []risor.Decl{risor.Var("a", "any"), risor.Var("b", "any")}, "a != null ? b" + strings.Repeat(`["x"]`, 100_000) + " : null", false},
		{"|| chain of literals", []risor.Decl{risor.Var("x", `"q" | null`)}, "x" + gen(16000, func(i int) string { return fmt.Sprintf(` || "a%d"`, i) }, ""), false},
		// Each Join of two records looked up each key of both: 25 s for
		// 16,000 terms. The type of each step holds every key so far, so
		// joined one step at a time the work grew with the square of the
		// terms: 4 s. A run of them is joined at once.
		{"?? chain of records", []risor.Decl{risor.VarRecord("{x: {q: int} | null}")}, "x" + gen(16000, func(i int) string { return fmt.Sprintf(" ?? {a%d: 1}", i) }, ""), false},
		{"|| chain of records", []risor.Decl{risor.VarRecord("{x: {q: int} | null}")}, "x" + gen(16000, func(i int) string { return fmt.Sprintf(" || {a%d: 1}", i) }, ""), false},
		{"|| chain of records, rejecting constant conditions", []risor.Decl{risor.VarRecord("{x: {q: int} | null}"), risor.Reject("constant-condition")}, "x" + gen(16000, func(i int) string { return fmt.Sprintf(" || {a%d: 1}", i) }, ""), false},
		// Each narrowing of a union by its tag made a type for each
		// variant, a memo for each test, and a set of the tags: 3 to 5 s
		// for 2,000 variants. Each arm still narrows a union of the
		// variants left, so the work grows with the square of them.
		{"match of a tag, 2000", []risor.Decl{risor.Var("x", "any")}, union(2000) + "match u.k {" + gen(2000, func(i int) string { return fmt.Sprintf(`"a%d" => u.v`, i) }, ", ") + "}", false},
		{"else-if of a tag, 2000", []risor.Decl{risor.Var("x", "any")}, union(2000) + `if (u.k == "a0") { u.v }` + gen(1998, func(i int) string { return fmt.Sprintf(` else if (u.k == "a%d") { u.v }`, i+1) }, "") + " else { u.v }", false},
		{"|| of a tag", []risor.Decl{risor.Var("x", "any")}, union(2000) + "if (" + gen(1999, func(i int) string { return fmt.Sprintf(`u.k == "a%d"`, i) }, " || ") + ") { u.v } else { u.v }", false},
		{"&& of != on a tag", []risor.Decl{risor.Var("x", "any")}, union(2000) + gen(1999, func(i int) string { return fmt.Sprintf(`u.k != "a%d"`, i) }, " && ") + " && u.v == 1", false},
		// The memo of each test kept the union it left, each as large as
		// the union when each variant has a field of its own: 349 MB.
		{"match of a tag with a field for each variant", []risor.Decl{risor.Var("x", "any")},
			"type Un = " + gen(2000, func(i int) string { return fmt.Sprintf(`{k: "a%d", v%d: int}`, i, i) }, " | ") + "; const u = x as Un; " +
				"match u.k {" + gen(2000, func(i int) string { return fmt.Sprintf(`"a%d" => u.v%d`, i, i) }, ", ") + "}", false},
		// A read by a computed key joined the field types one at a time,
		// each Join copying the literal set or the record so far: 10 s for
		// 55,000 literal fields, over 30 s for 45,000 record fields.
		{"computed-key read of literal fields", []risor.Decl{risor.Var("s", "string")},
			"const r = {" + gen(55000, func(i int) string { return fmt.Sprintf(`k%d: "a%d"`, i, i) }, ", ") + "}; r?.[s]", false},
		{"computed-key read of record fields", []risor.Decl{risor.Var("s", "string")},
			"const r = {" + gen(30000, func(i int) string { return fmt.Sprintf("k%d: {a%d: 1}", i, i) }, ", ") + "}; r?.[s]", false},
		// Two paths read in turn, each under facts of its own: a replay
		// of one dropped the memos of the other, so each read replayed
		// every fact: 18 s.
		{"reads in turn under two histories", []risor.Decl{risor.Var("a", "any"), risor.Var("b", "any")},
			"const p = a as " + gen(305, func(i int) string { return fmt.Sprintf(`"x%d"`, i) }, " | ") +
				"; const q = b as " + gen(305, func(i int) string { return fmt.Sprintf(`"y%d"`, i) }, " | ") +
				"; if (" + gen(300, func(i int) string { return fmt.Sprintf(`p is "x%d"`, i) }, " || ") + " || " +
				gen(300, func(i int) string { return fmt.Sprintf(`q is "y%d"`, i) }, " || ") + ") { [] } else { [" +
				gen(8000, func(i int) string { return []string{"p", "q"}[i%2] }, ", ") + "] }", false},
		// A map literal fitted to a record or a map scanned every entry
		// for the contributors of each key, and for each required field:
		// 4 s for 16,000 spreads, 1.2 s for 16,000 entries, for the
		// outcome command. A spread of any made each field so far any
		// again: 1.6 s for 8,000 spreads.
		{"fit of spreads of a record", []risor.Decl{risor.Var("m", "{q: string}")}, "{" + gen(32000, func(i int) string { return fmt.Sprintf(`...m, a%d: "x"`, i) }, ", ") + "}", false},
		{"fit of spreads of any", []risor.Decl{risor.Var("y", "any")}, "{" + gen(32000, func(i int) string { return fmt.Sprintf(`...y, a%d: "x"`, i) }, ", ") + "}", false},
		{"map of spreads of any", []risor.Decl{risor.Var("y", "any")}, "{" + gen(32000, func(i int) string { return fmt.Sprintf("...y, a%d: 1", i) }, ", ") + "}", false},
		{"fit to a record of 64,000 fields", nil, "{" + gen(64000, func(i int) string { return fmt.Sprintf(`a%d: "x"`, i) }, ", ") + "}", false},
		{"fit to a map of 64,000 entries", nil, "{" + gen(64000, func(i int) string { return fmt.Sprintf(`a%d: "x"`, i) }, ", ") + "}", false},
		// Each list of facts on the way kept the index it had, and the
		// facts for the right operands were a second list: 308 MB for
		// the outcome command.
		{"|| of two && chains of is", []risor.Decl{risor.Var("m", "any")},
			"if ((" + gen(16000, func(i int) string { return fmt.Sprintf("m.a%d is int", i) }, " && ") + ") || (" +
				gen(16000, func(i int) string { return fmt.Sprintf("m.a%d is int", i) }, " && ") + ")) { 1 } else { 2 }", false},
		{"tests of a tag on a long history", []risor.Decl{risor.Var("x", "any")}, union(2016) +
			gen(1000, func(i int) string { return fmt.Sprintf(`u.k != "a%d" && `, i) }, "") + "[" +
			gen(1000, func(i int) string {
				return gen(4, func(j int) string { return fmt.Sprintf(`u.k != "a%d" && `, 2000+8*(i%2)+j) }, "") + "u.v"
			}, ", ") + "] != null", false},
	} {
		env, err := risor.NewEnv(tc.decls...)
		assert.NoError(t, err, tc.name)
		code := "none"
		d, peak := checkCost(func() {
			if tc.hover {
				h := env.Hover(tc.src, risor.Pos{Line: 1, Column: 1})
				assert.True(t, h != nil, tc.name)
				return
			}
			x, err := risor.Parse(tc.src)
			assert.NoError(t, err, tc.name)
			code = ""
			var opts []risor.CheckOption
			if want, ok := expect[tc.name]; ok {
				opts = append(opts, risor.Expect(want))
			}
			if _, err := env.Check(x, opts...); err != nil {
				code = risorErrCode(t, err)
			}
		})
		t.Logf("%s: %v, %d MB, %q", tc.name, d, peak>>20, code)
		// The check gives what it gave before it was made fast: each
		// program passes but these, whose diagnostic is the case's point
		// or comes with its shape. A hover has a result (above).
		want := map[string]string{
			"is any chain":                     "always-truthy",
			"diagnostic of a large type":       "check-limit",
			"|| chain of literals":             "always-truthy",
			"fit of spreads of a record":       "result-mismatch",
			"fit of spreads of any":            "result-mismatch",
			"fit to a record of 64,000 fields": "result-mismatch",
			"fit to a map of 64,000 entries":   "result-mismatch",
		}[tc.name]
		if tc.hover {
			want = "none"
		}
		assert.Equal(t, code, want, tc.name)
		// The race detector slows the checker several times over, and its
		// shadow memory and GC timing make the heap sample unsteady: under
		// it the time bound is wider and the heap is not bounded.
		if raceBuild {
			assert.True(t, d < 60*time.Second, tc.name)
			continue
		}
		assert.True(t, d < 5*time.Second, tc.name)
		assert.True(t, peak < 300<<20, tc.name)
	}
}
