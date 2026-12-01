// Package eval compiles a checked syntax tree to Go closures and runs it, by
// spec/core/02-evaluation.md. There is no bytecode and no virtual machine.
//
// Each call of a lambda has its own frame of names (frames.go), so a run is
// a stack of frames and a set of counters. A failure is raised as a Go
// panic of *failure and recovered by a try or by Run.
package eval

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"sync/atomic"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/messages"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// NoLimit turns a step or allocation limit off.
const NoLimit = -1

// Limits are the limits of a run (03-host.md 3.6).
type Limits struct {
	Steps   int64 // NoLimit for none
	Alloc   int64 // NoLimit for none
	Depth   int
	Timeout time.Duration // 0 for none
}

// DefaultLimits are the limits of 03-host.md 3.6.1.
var DefaultLimits = Limits{Steps: 1_000_000, Alloc: 1_000_000, Depth: 200}

// Usage is what a run charged: steps and allocation units (03-host.md 3.6.3).
type Usage struct {
	// Steps is the total number of evaluation steps charged.
	Steps int64
	// Allocated is the total number of allocation units charged.
	Allocated int64
}

// Vars supplies the values of variables to a run.
type Vars interface {
	Var(name string) (any, bool)
}

// HostFunc is the implementation of a host function or of a method of an
// opaque type. For a method, args[0] is the receiver.
type HostFunc func(c *Call, args []any) (any, error)

// Call is the call handle a host function receives (03-host.md 3.5.2). It
// is valid until the function returns (item 6). A later use,
// from any goroutine, charges nothing and changes no run: Charge and
// Allocate return ErrCallEnded, Remaining gives 0 and 0, and Context gives
// a cancelled context.
//
// Each call has its own handle. Its state is changed atomically: a use moves
// it from active to busy and back, and the end of the call moves it from
// active to ended, so a use either completes before the run goes on or sees
// the end. The run state behind the handle is touched only while busy.
type Call struct {
	r     *run
	state atomic.Int32
}

const (
	callActive int32 = iota
	callBusy
	callEnded
)

// ErrCallEnded is returned by Charge and Allocate of a call handle used
// after its function returned.
var ErrCallEnded = errors.New("the call handle is used after its function returned")

var endedCtx = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

// enter makes the handle busy, or reports that the call has ended.
func (c *Call) enter() bool {
	for {
		if c.state.CompareAndSwap(callActive, callBusy) {
			return true
		}
		if c.state.Load() == callEnded {
			return false
		}
		runtime.Gosched() // another goroutine of the host is using it
	}
}

func (c *Call) leave() { c.state.Store(callActive) }

// end marks the call ended; it waits for a use in progress.
func (c *Call) end() {
	for !c.state.CompareAndSwap(callActive, callEnded) {
		runtime.Gosched()
	}
}

// Context returns the run's context, which carries its cancellation.
func (c *Call) Context() context.Context {
	if !c.enter() {
		return endedCtx
	}
	ctx := c.r.ctx
	c.leave()
	return ctx
}

// LimitError is returned by Charge and Allocate when the budget cannot cover
// the charge. The run then ends with the limit failure.
type LimitError struct{ Code string }

func (e *LimitError) Error() string { return e.Code }

// Charge charges steps to the run.
func (c *Call) Charge(steps int64) error {
	if !c.enter() {
		return ErrCallEnded
	}
	defer c.leave()
	// After a charge that failed, the run is over: nothing more is charged,
	// and the first failure stays the one the run ends with.
	if p := c.r.pending; p != nil {
		return &LimitError{Code: p.code}
	}
	if steps <= 0 {
		return nil
	}
	if f := c.r.tryStep(steps); f != nil {
		c.r.pending = f
		return &LimitError{Code: f.code}
	}
	return nil
}

// Allocate charges allocation units to the run.
func (c *Call) Allocate(units int64) error {
	if !c.enter() {
		return ErrCallEnded
	}
	defer c.leave()
	// After a charge that failed, the run is over: nothing more is charged,
	// and the first failure stays the one the run ends with.
	if p := c.r.pending; p != nil {
		return &LimitError{Code: p.code}
	}
	if units <= 0 {
		return nil
	}
	if f := c.r.tryUnit(units); f != nil {
		c.r.pending = f
		return &LimitError{Code: f.code}
	}
	return nil
}

// CopyCharge charges units to the run of a call for the binding's copy of an
// argument into a host type (03-host.md 3.5.2 item 10), before the copy is
// made. With check it also makes the check of 02-evaluation.md 8.3 on the
// deadline and the cancellation signal, as the run makes it in its own long
// work. A failure is the run's: as for Allocate, the run then ends with it,
// and the function is not to be called. It is a function of the package,
// not a method of Call, so that it is no part of the host's call handle.
func CopyCharge(c *Call, units int64, check bool) error {
	if !c.enter() {
		return ErrCallEnded
	}
	defer c.leave()
	if p := c.r.pending; p != nil {
		return &LimitError{Code: p.code}
	}
	if units > 0 {
		if f := c.r.tryUnit(units); f != nil {
			c.r.pending = f
			return &LimitError{Code: f.code}
		}
	}
	if check {
		if f := c.r.checkDeadline(); f != nil {
			c.r.pending = f
			return &LimitError{Code: f.code}
		}
	}
	return nil
}

// Remaining returns the steps and the allocation units left in the run's
// budget (03-host.md 3.5.2 item 3): each limit less what the run has
// charged so far, which counts the one step of this call and what the
// function has charged. A limit that is off gives NoLimit. A charge that
// failed charged nothing, so it does not change what Remaining gives. A use
// after the function returned gives 0 and 0.
func (c *Call) Remaining() (steps, units int64) {
	if !c.enter() {
		return 0, 0
	}
	defer c.leave()
	steps, units = NoLimit, NoLimit
	if c.r.maxSteps >= 0 {
		steps = c.r.maxSteps - c.r.steps
	}
	if c.r.maxUnits >= 0 {
		units = c.r.maxUnits - c.r.units
	}
	return steps, units
}

// failure is a run failure on its way to a try or to the host.
type failure struct {
	code     string
	template string
	params   []messages.Param
	span     syntax.Span
	hasSpan  bool
	msg      string // the message of failed and function-error
	ownMsg   bool
	data     any
	hasData  bool
	host     bool // number-range from a host number: class environment
	cause    error
	path     []any // the path of not-conforming (F4 5.1)
	hasPath  bool
}

func (f *failure) message() string {
	if f.ownMsg {
		return f.msg
	}
	return messages.Build(f.code, f.template, f.params...)
}

// class is the class of a run diagnostic in a program compiled without a
// check (03-host.md 3.7.6).
func (f *failure) class() string {
	switch f.code {
	case "null-operand", "wrong-kind", "missing-field", "no-match":
		return "dynamic"
	case "number-range":
		if f.host {
			return "environment"
		}
		return "range"
	case "missing-variable":
		return "environment"
	case "function-error", "function-panic":
		return "host"
	case "index-range":
		return "index"
	case "divide-by-zero":
		return "divide"
	case "invalid-argument", "failed", "not-conforming":
		return "value"
	case "internal-error":
		return ""
	}
	if diag.LimitCodes[f.code] {
		return "limit"
	}
	return ""
}

// run is the state of one run.
type run struct {
	prog *Program
	ctx  context.Context
	vars Vars
	// vals holds the values of every frame, as a stack; frames holds where
	// each frame starts and its link up. fp is the current frame, and base
	// its first value (frames.go).
	vals    []any
	frames  []frameRec
	fp      int
	base    int
	varVals []any
	varSeen []bool

	steps, units       int64
	maxSteps, maxUnits int64
	// stepEdge is the most steps the run can reach without a test: the
	// lesser of the step limit and the last step before the next deadline
	// check. unitEdge is the unit limit. Both make the common charge one
	// compare (02-evaluation.md 8.2, 8.3 are unchanged).
	stepEdge, unitEdge int64
	depth, walk        int
	maxDepth           int
	deadline           time.Time
	pending            *failure
	strs               map[strKey]*strEntry
	hasDeepPtr         bool

	// args is a stack of argument values for calls whose callee does not
	// keep them; lcs is a stack of library calls. Both are reused between
	// runs and restored by a try.
	args  []any
	lcs   []*libCall
	lcTop int
	fe    fenv
}

func (r *run) raise(f *failure) { panic(f) }

func fail(code, template string, sp syntax.Span, params ...messages.Param) *failure {
	return &failure{code: code, template: template, span: sp, hasSpan: true, params: params}
}

func (r *run) limitFailure(code string, limit int64) *failure {
	f := &failure{code: code}
	if code != "deadline-exceeded" && code != "cancelled" {
		f.params = []messages.Param{messages.Word("limit", strconv.FormatInt(limit, 10))}
	}
	return f
}

// tryStep and tryUnit compare n with the room left, so a large n cannot wrap
// the sum past the limit. With no limit, the count stops at math.MaxInt64.
func (r *run) tryStep(n int64) *failure {
	if r.maxSteps >= 0 && n > r.maxSteps-r.steps {
		return r.limitFailure("steps-exceeded", r.maxSteps)
	}
	old := r.steps
	r.steps = satAdd(r.steps, n)
	r.setStepEdge()
	if old>>10 != r.steps>>10 || r.steps == math.MaxInt64 {
		if f := r.checkDeadline(); f != nil {
			return f
		}
	}
	return nil
}

// setStepEdge sets stepEdge after a change of steps.
func (r *run) setStepEdge() {
	e := r.steps | 1023
	if r.maxSteps >= 0 && r.maxSteps < e {
		e = r.maxSteps
	}
	r.stepEdge = e
}

func (r *run) tryUnit(n int64) *failure {
	if r.maxUnits >= 0 && n > r.maxUnits-r.units {
		return r.limitFailure("allocation-exceeded", r.maxUnits)
	}
	r.units = satAdd(r.units, n)
	return nil
}

// satAdd is a + b for a count of 0 or more, held at math.MaxInt64.
func satAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// step charges n steps (02-evaluation.md 8.2). A charge that meets neither
// the limit nor a deadline check is one compare; a negative n takes the slow
// path, as before.
func (r *run) step(n int64) {
	if uint64(n) <= uint64(r.stepEdge-r.steps) {
		r.steps += n
		return
	}
	r.stepSlow(n)
}

//go:noinline
func (r *run) stepSlow(n int64) {
	if n == 0 {
		return
	}
	if f := r.tryStep(n); f != nil {
		r.raise(f)
	}
}

// unit charges n allocation units.
func (r *run) unit(n int64) {
	if uint64(n) <= uint64(r.unitEdge-r.units) {
		r.units += n
		return
	}
	r.unitSlow(n)
}

//go:noinline
func (r *run) unitSlow(n int64) {
	if n == 0 {
		return
	}
	if f := r.tryUnit(n); f != nil {
		r.raise(f)
	}
}

// checkDeadline is the check of 02-evaluation.md 8.3, made at least once in
// every 1,024 steps.
func (r *run) checkDeadline() *failure {
	if err := r.ctx.Err(); err != nil {
		if err == context.DeadlineExceeded {
			return r.limitFailure("deadline-exceeded", 0)
		}
		return r.limitFailure("cancelled", 0)
	}
	if !r.deadline.IsZero() && time.Now().After(r.deadline) {
		return r.limitFailure("deadline-exceeded", 0)
	}
	return nil
}

// enterCall tests the depth limit for a call that adds measure, and adds it
// (02-evaluation.md 8.4).
func (r *run) enterCall(measure int) {
	if r.depth+r.walk+measure > r.maxDepth {
		r.depthFail()
	}
	r.depth += measure
}

//go:noinline
func (r *run) depthFail() {
	r.raise(r.limitFailure("depth-exceeded", int64(r.maxDepth)))
}

// enterWalk enters one level of a walk.
func (r *run) enterWalk() {
	if r.depth+r.walk+1 > r.maxDepth {
		r.raise(r.limitFailure("depth-exceeded", int64(r.maxDepth)))
	}
	r.walk++
}

// read reads a host value at the node that yields it (02-evaluation.md 3.3).
func (r *run) read(v any, sp syntax.Span) any {
	switch x := v.(type) {
	case float64:
		// A NaN or an infinity from the host cannot enter (03-host.md
		// 3.4.4). x-x is 0 for every finite number and NaN for those.
		if x-x == 0 {
			return v
		}
	case map[string]any, nil:
		return v
	}
	return r.readMore(v, sp)
}

func (r *run) readMore(v any, sp syntax.Span) any {
	switch x := v.(type) {
	case bool, []any:
		return v
	case string:
		if len(x) <= 64 {
			var or byte
			for i := 0; i < len(x); i++ {
				or |= x[i]
			}
			if or < 0x80 || utf8.ValidString(x) {
				return v
			}
			return value.ReplaceInvalid(x)
		}
		if y := r.readString(x); len(y) != len(x) || y != x {
			return y
		}
		return v
	case int64:
		if x <= value.MaxWhole && x >= -value.MaxWhole {
			return value.Num(float64(x))
		}
	case int:
		// int64 first: where an int has 32 bits, MaxWhole does not fit one.
		if int64(x) <= value.MaxWhole && int64(x) >= -value.MaxWhole {
			return value.Num(float64(x))
		}
	}
	x, e := value.Read(v)
	if e == value.ReadRange {
		f := fail("number-range", "host", sp)
		f.host = true
		r.raise(f)
	}
	if value.IsDeepPointer(x) {
		r.hasDeepPtr = true
	}
	return x
}

// readString gives the valid form of host text (03-host.md 3.4.5). A long string
// is checked once in a run, so a read costs constant work whatever its size.
func (r *run) readString(s string) string {
	if len(s) <= 64 {
		if utf8.ValidString(s) {
			return s
		}
		return value.ReplaceInvalid(s)
	}
	key := strKey{unsafe.StringData(s), len(s)}
	if e, ok := r.strs[key]; ok {
		return e.x
	}
	x, _ := value.Read(s)
	if r.strs == nil {
		r.strs = map[strKey]*strEntry{}
	}
	r.strs[key] = &strEntry{s: s, x: x.(string), w: -1, esc: -1}
	return x.(string)
}

type strKey struct {
	p *byte
	n int
}

// strEntry is what a run keeps of a long string it has read: the string,
// held so that its bytes stay where the key says while the run lasts; its
// valid form; and, once found, its weight and the bytes its JSON form adds
// (weight.go). -1 is not found yet.
type strEntry struct {
	s, x   string
	w, esc int64
}

// protect runs c and returns its value, or the failure it raised.
func (r *run) protect(c code) (v any, f *failure) {
	defer func() {
		if x := recover(); x != nil {
			if ff, ok := x.(*failure); ok {
				f = ff
				return
			}
			panic(x)
		}
	}()
	return c(r), nil
}

// Diagnostic turns a failure into a run diagnostic.
// whole is the span of the whole program, for a failure that has none.
func (f *failure) diagnostic(file *syntax.File, whole syntax.Span) diag.Diagnostic {
	d := diag.Diagnostic{Phase: diag.PhaseRun, Code: f.code, Class: f.class(), Message: f.message()}
	if f.hasSpan {
		sp := file.Span(f.span.Start, f.span.End)
		d.Span = &sp
	} else if diag.LimitCodes[f.code] && file != nil {
		// A limit diagnostic has a span whose value is not specified
		// (03-host.md 3.7.1). A charge has no node at hand, so the span is
		// the whole program's: the run passed its limit as a whole. The
		// text walks have no program and no span (3.2.4).
		sp := file.Span(whole.Start, whole.End)
		d.Span = &sp
	}
	if f.code == "failed" {
		d.Data, d.HasData = f.data, true
	}
	if f.code == "function-error" {
		d.Cause = f.cause
		if f.hasData { // the inner diagnostic's data (package F19 5.1)
			d.Data, d.HasData = f.data, true
		}
	}
	if f.hasPath {
		d.Path = f.path
	}
	return d
}

func internalError(x any) *failure {
	return &failure{code: "internal-error", msg: fmt.Sprintf("the run stopped on a fault inside the implementation: %v", x)}
}

// trace reads the calls in progress from the stack of calls, from the
// outermost in (package F8 4.1). A try that caught a failure has already
// cut the stack and the depth back. A library call is in progress when its
// call of a lambda is: when the depth inside it, at the next call or at the
// failure, is past its depth at its start and the measure of its lambda's
// call (02-evaluation.md 8.4). Neither is changed by a failure.
func (r *run) trace(file *syntax.File) []diag.TraceEntry {
	out := []diag.TraceEntry{}
	fs := r.lcs[:r.lcTop]
	for k, c := range fs {
		inner := r.depth
		if k+1 < len(fs) {
			inner = fs[k+1].depth0
		}
		switch {
		case c.lam:
			out = append(out, diag.TraceEntry{Span: file.Span(c.span.Start, c.span.End), Name: c.name, Index: -1})
		case inner >= c.depth0+c.measure:
			out = append(out, diag.TraceEntry{Span: file.Span(c.span.Start, c.span.End), Name: c.e.Name, Index: c.idx})
		}
	}
	return out
}
