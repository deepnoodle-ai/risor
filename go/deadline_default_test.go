package risor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
)

// deadlineAtOnce replaces the timer of the check deadline for the rest of
// the test: each check records the deadline it was given, and the deadline
// passes at once, so a test sees the default of one second without waiting
// for it. It gives the deadlines recorded so far.
func deadlineAtOnce(t *testing.T) func() []time.Duration {
	var given []time.Duration
	old := types.AfterFunc
	types.AfterFunc = func(d time.Duration, f func()) *time.Timer {
		given = append(given, d)
		f()
		return time.AfterFunc(time.Hour, func() {})
	}
	t.Cleanup(func() { types.AfterFunc = old })
	return func() []time.Duration {
		out := given
		given = nil
		return out
	}
}

// pastDeadline reports whether err is the one diagnostic of a check that
// passed its deadline (05-types.md 20.8 item 4).
func pastDeadline(err error) bool {
	var e *Error
	return errors.As(err, &e) && len(e.Diagnostics) == 1 && e.Diagnostics[0].Code == "check-limit" &&
		e.Diagnostics[0].Message == "the check passed its deadline"
}

// The check deadline is one second by default (05-types.md 20.8 item 1),
// and every call that checks a program uses it (item 6): check, compile, a
// template, the load of F10, completion and hover, which give their empty
// result past it. A host sets another duration, zero or off; a child keeps
// its parent's unless it gives its own.
func TestCheckDeadlineDefault(t *testing.T) {
	given := deadlineAtOnce(t)
	x, err := Parse("1 + 1")
	assert.NoError(t, err)

	env, err := NewEnv(Var("a", "int"))
	assert.NoError(t, err)
	assert.Equal(t, env.checkDeadline, time.Second)
	assert.True(t, env.checkTimed)
	_, err = env.Check(x)
	assert.True(t, pastDeadline(err), err)
	assert.Equal(t, given(), []time.Duration{time.Second})
	_, err = env.Compile(x)
	assert.True(t, pastDeadline(err), err)
	assert.Equal(t, given(), []time.Duration{time.Second})
	tmpl, err := ParseTemplate("${{ a + 1 }}")
	assert.NoError(t, err)
	_, err = env.Check(tmpl.Program(ModeString))
	assert.True(t, pastDeadline(err), err)
	assert.Equal(t, given(), []time.Duration{time.Second})
	_, _, err = LoadValue(context.Background(), env, "{n: 1}", nil)
	var le *LoadError
	assert.True(t, errors.As(err, &le), err)
	assert.Equal(t, le.Step, StepCheck)
	assert.Equal(t, given(), []time.Duration{time.Second})
	// LoadValue with no environment builds the default one.
	_, _, err = LoadValue(context.Background(), nil, "{n: 1}", nil)
	assert.True(t, errors.As(err, &le), err)
	assert.Equal(t, given(), []time.Duration{time.Second})
	src := "const b = {c: 1}; b.c"
	assert.True(t, env.Hover(src, Pos{Line: 1, Column: 19}) == nil)
	assert.Equal(t, len(env.Complete(src, Pos{Line: 1, Column: 21}).Items), 0)
	assert.Equal(t, len(given()), 2)

	// A child that gives no deadline keeps its parent's: the default, or
	// what the parent set, or off.
	kept, err := env.With(Limits{Steps: 10})
	assert.NoError(t, err)
	_, err = kept.Check(x)
	assert.True(t, pastDeadline(err), err)
	assert.Equal(t, given(), []time.Duration{time.Second})
	five, err := NewEnv(Limits{CheckDeadline: 5 * time.Second})
	assert.NoError(t, err)
	fiveKept, err := five.With(Var("a", "int"))
	assert.NoError(t, err)
	for _, e := range []*Env{five, fiveKept} {
		_, err = e.Check(x)
		assert.True(t, pastDeadline(err), err)
		assert.Equal(t, given(), []time.Duration{5 * time.Second})
	}
	off, err := env.With(Limits{CheckDeadline: NoLimit})
	assert.NoError(t, err)
	offKept, err := off.With(Limits{Steps: 10})
	assert.NoError(t, err)
	for _, e := range []*Env{off, offKept} {
		r, err := e.Check(x)
		assert.NoError(t, err)
		assert.Equal(t, r.Type.String(), "int")
		assert.True(t, e.Hover(src, Pos{Line: 1, Column: 19}) != nil)
		assert.True(t, len(e.Complete(src, Pos{Line: 1, Column: 21}).Items) > 0)
		assert.Equal(t, len(given()), 0) // no timer
	}
	// A child turns its parent's off back on with a duration of its own.
	back, err := off.With(Limits{CheckDeadline: 2 * time.Second})
	assert.NoError(t, err)
	_, err = back.Check(x)
	assert.True(t, pastDeadline(err), err)
	assert.Equal(t, given(), []time.Duration{2 * time.Second})
	// Zero fails every check at its first test, with no timer.
	zero, err := off.With(Limits{CheckDeadline: ZeroLimit})
	assert.NoError(t, err)
	_, err = zero.Check(x)
	assert.True(t, pastDeadline(err), err)
	assert.Equal(t, len(given()), 0)
	assert.Equal(t, DefaultCheckDeadline, time.Second)
}
