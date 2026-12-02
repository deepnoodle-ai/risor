package risor_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/check"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
)

// doubling is the const lines of a record of leaf shared twice at each of n
// levels, after a0 = {l: leaf, r: leaf}: a_k has 2^(k+1) leaves.
func doubling(leaf string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "const a0 = {l: %s, r: %s};\n", leaf, leaf)
	for k := 1; k <= n; k++ {
		fmt.Fprintf(&b, "const a%d = {l: a%d, r: a%d};\n", k, k-1, k-1)
	}
	return b.String()
}

// checkFails checks src and gives its failure, or nil when it checks.
func checkFails(t *testing.T, env *risor.Env, src string) *risor.Error {
	t.Helper()
	x, err := risor.Parse(src)
	assert.NoError(t, err)
	_, err = env.Check(x)
	if err == nil {
		return nil
	}
	var e *risor.Error
	assert.True(t, errors.As(err, &e), err)
	return e
}

// The size of a type counts the text of an opaque type's name and of a
// reference's name (05-types.md 20.7, R422). A name of weight 6,400 adds
// 100, so the doubling chain over it passes the limit at its tenth level,
// where a name of 63 code points adds nothing.
func TestCheckSizeCountsNames(t *testing.T) {
	long := "N" + strings.Repeat("x", 6399)
	short := "N" + strings.Repeat("x", 62)
	for _, tc := range []struct {
		name  string
		decls []risor.Decl
		pre   string
	}{
		{"opaque name", []risor.Decl{risor.OpaqueType{Name: long}, risor.Var("x", long)}, "const t = x;\n"},
		{"reference name", []risor.Decl{risor.Var("x", "any")}, "type " + long + " = {kids: " + long + "[]};\nconst t = x as " + long + ";\n"},
	} {
		env, err := risor.NewEnv(tc.decls...)
		assert.NoError(t, err, tc.name)
		// a8 has size 2^8 * 203 + 255 = 52,223; a9 104,447.
		assert.True(t, checkFails(t, env, tc.pre+doubling("t", 8)+"1") == nil, tc.name)
		e := checkFails(t, env, tc.pre+doubling("t", 9)+"1")
		assert.True(t, e != nil, tc.name)
		lines := strings.Count(tc.pre, "\n")
		assert.Equal(t, len(e.Diagnostics), 1, tc.name)
		d := e.Diagnostics[0]
		assert.Equal(t, d.Code, "check-limit", tc.name)
		assert.Equal(t, d.Message, "the type here has more than 100000 parts", tc.name)
		assert.Equal(t, d.Span.Start.Line, lines+10, tc.name)
		// The same chain over a name that adds nothing is far from the limit.
		decls := tc.decls
		pre := strings.ReplaceAll(tc.pre, long, short)
		if tc.name == "opaque name" {
			decls = []risor.Decl{risor.OpaqueType{Name: short}, risor.Var("x", short)}
		}
		env, err = risor.NewEnv(decls...)
		assert.NoError(t, err, tc.name)
		assert.True(t, checkFails(t, env, pre+doubling("t", 9)+"1") == nil, tc.name)
	}
}

// A declaration's type and a schema's are tested with the same size: a
// literal of weight 6,399,936 has size 100,000, and 64 more code units pass
// the limit.
func TestDeclSizeCountsText(t *testing.T) {
	at := strings.Repeat("x", 6_399_936)
	over := at + strings.Repeat("x", 64)
	declErr := func(d risor.Decl) string {
		_, err := risor.NewEnv(d)
		if err == nil {
			return ""
		}
		var e *risor.Error
		assert.True(t, errors.As(err, &e), err)
		return e.Diagnostics[0].Code
	}
	assert.Equal(t, declErr(risor.Var("x", `"`+at+`"`)), "")
	assert.Equal(t, declErr(risor.Var("x", `"`+over+`"`)), "bad-type")
	assert.Equal(t, declErr(risor.Function{Name: "f", Type: `(s: "` + over + `") => int`, Impl: func(*risor.Call, []any) (any, error) { return 1.0, nil }}), "bad-signature")
	assert.Equal(t, declErr(risor.VarSchema("x", map[string]any{"const": at})), "")
	assert.Equal(t, declErr(risor.VarSchema("x", map[string]any{"const": over})), "bad-type")
	_, err := risor.TypeFromSchema(map[string]any{"type": "object", "properties": map[string]any{over: map[string]any{"type": "integer"}}, "required": []any{over}})
	assert.Error(t, err)
}

// noCheckDeadline turns the check deadline off, for a test that checks a
// large program on purpose: its check takes no second on a fast machine,
// but may under the race detector on a slow one (05-types.md 20.8).
var noCheckDeadline = risor.Limits{CheckDeadline: risor.NoLimit}

// stopped asserts that err is the one diagnostic of a check that passed its
// deadline (tmpl "deadline") or was cancelled (05-types.md 20.8 item 4).
func stopped(t *testing.T, err error, tmpl string) {
	t.Helper()
	var e *risor.Error
	assert.True(t, errors.As(err, &e), err)
	assert.Equal(t, len(e.Diagnostics), 1)
	d := e.Diagnostics[0]
	assert.Equal(t, d.Phase, risor.PhaseCheck)
	assert.Equal(t, d.Code, "check-limit")
	assert.True(t, d.Span == nil, d.Span)
	want := map[string]string{"deadline": "the check passed its deadline", "cancelled": "the host cancelled the check"}[tmpl]
	assert.Equal(t, d.Message, want)
}

// slowCheck are programs whose check takes seconds with no deadline, at
// sizes that stay slow: the type each step makes holds every key so far,
// so their work grows with the square of the source.
// Each operand may be null, so the chain is joined one step at a time, not
// as a run.
func slowCheck() []struct {
	name string
	env  string
	src  string
} {
	return []struct {
		name string
		env  string
		src  string
	}{
		// A chain has at most 256 links (01-language.md 13.3): chains of
		// 256 joined by a list read at 0, 20,000 links in all.
		{"or of records", "{x: {q: int} | null, c: bool}", opChain("x", linksOf(20000, func(i int) string { return fmt.Sprintf(" || (c ? {a%d: 1} : null)", i) }))},
		{"?? of records", "{x: {q: int} | null, c: bool}", opChain("x", linksOf(20000, func(i int) string { return fmt.Sprintf(" ?? (c ? {a%d: 1} : null)", i) }))},
	}
}

// A deadline of 50 ms ends each slow check soon after, and before its heap
// grows far (20.8 item 3). Under the race detector the work between two
// tests is slower, so the bound is wider and the heap is not bounded.
func TestCheckDeadlineEndsSlowChecks(t *testing.T) {
	for _, tc := range slowCheck() {
		env, err := risor.NewEnv(risor.VarRecord(tc.env), risor.Limits{CheckDeadline: 50 * time.Millisecond})
		assert.NoError(t, err, tc.name)
		x, err := risor.Parse(tc.src)
		assert.NoError(t, err, tc.name)
		var cerr error
		d, peak := checkCost(func() { _, cerr = env.Check(x) })
		t.Logf("%s: %v, %d MB", tc.name, d, peak>>20)
		stopped(t, cerr, "deadline")
		_, cerr = env.Compile(x)
		stopped(t, cerr, "deadline")
		if raceBuild {
			assert.True(t, d < 5*time.Second, tc.name)
			continue
		}
		assert.True(t, d < time.Second, tc.name)
		assert.True(t, peak < 500<<20, tc.name)
	}
}

// A check deadline of zero fails every check at its first test, and a
// compile the same way; a load fails at its check step. A run does not
// read it: a program compiled with no check runs.
func TestCheckDeadlineZero(t *testing.T) {
	env, err := risor.NewEnv(risor.Var("x", "int"), risor.Limits{CheckDeadline: risor.ZeroLimit})
	assert.NoError(t, err)
	x, err := risor.Parse("x + 1")
	assert.NoError(t, err)
	_, err = env.Check(x)
	stopped(t, err, "deadline")
	_, err = env.Compile(x)
	stopped(t, err, "deadline")
	// Only the check ends: its other diagnostics are dropped.
	bad, err := risor.Parse("y + z")
	assert.NoError(t, err)
	_, err = env.Check(bad)
	stopped(t, err, "deadline")
	_, _, err = risor.LoadValue(context.Background(), env, "{a: 1}", nil)
	var le *risor.LoadError
	assert.True(t, errors.As(err, &le), err)
	assert.Equal(t, le.Step, risor.StepCheck)
	assert.Equal(t, le.Diagnostics[0].Message, "the check passed its deadline")
	p, err := env.Compile(x, risor.NoCheck)
	assert.NoError(t, err)
	v, err := p.Run(context.Background(), risor.Map{"x": 1})
	assert.NoError(t, err)
	assert.Equal(t, v, any(2.0))
}

// The check deadline is set like the run's limits: a child keeps its
// parent's unless it gives its own; NoLimit turns it off; a negative value
// is bad-limit. It is measured from the start of each check, not from the
// making of the environment.
func TestCheckDeadlineSetting(t *testing.T) {
	_, err := risor.NewEnv(risor.Limits{CheckDeadline: -time.Second})
	assert.Equal(t, risorErrCode(t, err), "bad-limit")
	zero, err := risor.NewEnv(risor.Limits{CheckDeadline: risor.ZeroLimit})
	assert.NoError(t, err)
	x, err := risor.Parse("1 + 1")
	assert.NoError(t, err)
	kept, err := zero.With(risor.Limits{Steps: 10})
	assert.NoError(t, err)
	_, err = kept.Check(x)
	stopped(t, err, "deadline")
	off, err := zero.With(risor.Limits{CheckDeadline: risor.NoLimit})
	assert.NoError(t, err)
	_, err = off.Check(x)
	assert.NoError(t, err)
	timed, err := risor.NewEnv(risor.Limits{CheckDeadline: 100 * time.Millisecond})
	assert.NoError(t, err)
	time.Sleep(150 * time.Millisecond)
	_, err = timed.Check(x)
	assert.NoError(t, err)
	// Under the default deadline a quick check is as before: a type, and
	// no error.
	plain, err := risor.NewEnv()
	assert.NoError(t, err)
	r, err := plain.Check(x)
	assert.NoError(t, err)
	assert.Equal(t, r.Type.String(), "int")
}

// CheckContext and CompileContext take a cancellation signal: one
// cancelled before the check ends it at its first test, and one cancelled
// during a slow check ends it soon after (20.8 items 2 to 4). Load takes
// the signal of its context.
func TestCheckCancel(t *testing.T) {
	env, err := risor.NewEnv(risor.VarRecord("{x: {q: int} | null}"))
	assert.NoError(t, err)
	quick, err := risor.Parse("1 + 1")
	assert.NoError(t, err)
	done, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = env.CheckContext(done, quick)
	stopped(t, err, "cancelled")
	_, err = env.CompileContext(done, quick)
	stopped(t, err, "cancelled")
	_, _, err = risor.LoadValue(done, env, "{a: 1}", nil)
	var le *risor.LoadError
	assert.True(t, errors.As(err, &le), err)
	assert.Equal(t, le.Step, risor.StepCheck)
	assert.Equal(t, le.Diagnostics[0].Code, "check-limit")
	assert.Equal(t, le.Diagnostics[0].Message, "the host cancelled the check")
	// A load's signal is the signal of its check too (F10 5.1, 5.2).
	err = risor.Load(done, env, "{n: 1}", nil, &small{})
	le = nil
	assert.True(t, errors.As(err, &le), err)
	assert.Equal(t, le.Step, risor.StepCheck)
	assert.Equal(t, len(le.Diagnostics), 1)
	assert.Equal(t, le.Diagnostics[0].Code, "check-limit")
	assert.Equal(t, le.Diagnostics[0].Message, "the host cancelled the check")
	// A signal not cancelled changes nothing.
	live, stop := context.WithCancel(context.Background())
	defer stop()
	_, err = env.CheckContext(live, quick)
	assert.NoError(t, err)
	// Cancelled during the check, of a program that takes seconds, with
	// the declarations it is written for.
	slow := slowCheck()[0]
	slowEnv, err := risor.NewEnv(risor.VarRecord(slow.env), noCheckDeadline)
	assert.NoError(t, err)
	x, err := risor.Parse(slow.src)
	assert.NoError(t, err)
	for _, compile := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		timer := time.AfterFunc(30*time.Millisecond, cancel)
		t0 := time.Now()
		if compile {
			_, err = slowEnv.CompileContext(ctx, x)
		} else {
			_, err = slowEnv.CheckContext(ctx, x)
		}
		d := time.Since(t0)
		timer.Stop()
		cancel()
		stopped(t, err, "cancelled")
		bound := time.Second
		if raceBuild {
			bound = 5 * time.Second
		}
		assert.True(t, d < bound, d)
	}
	// A deadline and a signal: the one that comes first ends the check.
	timed, err := env.With(risor.Limits{CheckDeadline: risor.ZeroLimit})
	assert.NoError(t, err)
	_, err = timed.CheckContext(done, quick)
	stopped(t, err, "cancelled")
	_, err = timed.CheckContext(live, quick)
	stopped(t, err, "deadline")
}

// Completion and hover never fail: past the check deadline they give their
// empty result (20.8 item 6), and that is not a fault.
func TestAssistPastCheckDeadline(t *testing.T) {
	src := "const a = {b: 1}; a.b"
	base, err := risor.NewEnv()
	assert.NoError(t, err)
	h := base.Hover(src, risor.Pos{Line: 1, Column: 19})
	assert.True(t, h != nil)
	c := base.Complete(src, risor.Pos{Line: 1, Column: 21})
	assert.True(t, len(c.Items) > 0)
	zero, err := base.With(risor.Limits{CheckDeadline: risor.ZeroLimit})
	assert.NoError(t, err)
	faults := risor.AssistPanics()
	assert.True(t, zero.Hover(src, risor.Pos{Line: 1, Column: 19}) == nil)
	assert.Equal(t, len(zero.Complete(src, risor.Pos{Line: 1, Column: 21}).Items), 0)
	assert.Equal(t, risor.AssistPanics(), faults)
	// A slow program under a deadline of 50 ms: hover ends soon after.
	slow := slowCheck()[0]
	env, err := risor.NewEnv(risor.VarRecord(slow.env), risor.Limits{CheckDeadline: 50 * time.Millisecond})
	assert.NoError(t, err)
	t0 := time.Now()
	assert.True(t, env.Hover(slow.src, risor.Pos{Line: 1, Column: 1}) == nil)
	d := time.Since(t0)
	bound := time.Second
	if raceBuild {
		bound = 5 * time.Second
	}
	assert.True(t, d < bound, d)
	assert.Equal(t, risor.AssistPanics(), faults)
}

// A stop that comes after the rules of a check have been applied, while
// its result is assembled, ends the check too (20.8 item 4): the check
// gives check-limit, and hover its empty result, not the result of the
// work done. The hook waits there for the deadline.
func TestStopWhileResultAssembled(t *testing.T) {
	env, err := risor.NewEnv(risor.Var("x", "any"), risor.Limits{CheckDeadline: 100 * time.Millisecond})
	assert.NoError(t, err)
	src := "[x.a, x.b, x.c ?? 1]"
	x, err := risor.Parse(src)
	assert.NoError(t, err)
	defer func() { check.AfterRun = nil }()
	// The timer sets the meter's flag from another goroutine: wait until a
	// test of the meter sees it.
	seen := func(m *types.Meter) (yes bool) {
		defer func() { yes = recover() != nil }()
		m.Tick()
		return false
	}
	check.AfterRun = func(m *types.Meter) {
		for t0 := time.Now(); !seen(m) && time.Since(t0) < 5*time.Second; {
			time.Sleep(time.Millisecond)
		}
	}
	_, err = env.Check(x)
	stopped(t, err, "deadline")
	assert.True(t, env.Hover(src, risor.Pos{Line: 1, Column: 2}) == nil)
	// With no stop, the same check passes, and hover has a result.
	check.AfterRun = nil
	_, err = env.Check(x)
	assert.NoError(t, err)
	assert.True(t, env.Hover(src, risor.Pos{Line: 1, Column: 2}) != nil)
}

// Cancellation and check deadline are tested before host cap limits such as
// ChainOver, so a pre-cancelled context on a program over the chain limit
// reports cancelled rather than chain.
func TestCheckCancelBeforeChainLimit(t *testing.T) {
	env, err := risor.NewEnv(risor.Limits{Chain: 2})
	assert.NoError(t, err)
	x, err := risor.Parse("1 + 2 + 3 + 4")
	assert.NoError(t, err)

	done, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = env.CheckContext(done, x)
	stopped(t, err, "cancelled")
	_, err = env.CompileContext(done, x)
	stopped(t, err, "cancelled")

	zero, err := env.With(risor.Limits{CheckDeadline: risor.ZeroLimit})
	assert.NoError(t, err)
	_, err = zero.Check(x)
	stopped(t, err, "deadline")
}
