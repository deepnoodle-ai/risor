package types

import (
	"context"
	"sync/atomic"
	"time"
)

// Meter tests the check deadline and the cancellation signal of one check
// (05-types.md 20.8). The checker ticks it at each node it checks, and the
// operations on types tick it at each turn of a loop over the parts of a
// type, so a single long Join, Fits, flat, narrowing or printing reaches a
// test too. A tick reads one flag, which a timer sets at the deadline and
// the signal sets when it is cancelled, so each tick is a whole test and no
// clock is read. A nil *Meter tests nothing: the operations of the free
// functions (Join, Fits, ...) pass nil, and a check with neither a deadline
// nor a signal has none, so its cost is one comparison for each tick.
//
// Past its deadline, or cancelled, a tick panics with *Stopped; the checker
// recovers it and ends the check. A Meter is used by one goroutine; the
// timer and the signal set its flag from others.
type Meter struct {
	stop   atomic.Int32
	timer  *time.Timer
	unhook func() bool
}

// The values of Meter.stop.
const (
	running int32 = iota
	stopDeadline
	stopCancelled
)

// Stopped is the panic value of a tick past the deadline, or after the
// signal: Tmpl is the template of check-limit, deadline or cancelled.
type Stopped struct{ Tmpl string }

// NewMeter makes the meter of a check that starts now: with a deadline of d
// from now when timed, where a d of zero or less has passed at the first
// tick, and the cancellation signal ctx, which may be nil. It gives nil when
// the check has no deadline and ctx can never be cancelled. A signal
// already cancelled is seen at the first tick, before a passed deadline.
// Call Close when the check ends.
func NewMeter(ctx context.Context, d time.Duration, timed bool) *Meter {
	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
	}
	if !timed && done == nil {
		return nil
	}
	m := &Meter{}
	if done != nil && ctx.Err() != nil {
		m.stop.Store(stopCancelled)
		return m
	}
	if timed && d <= 0 {
		m.stop.Store(stopDeadline)
		return m
	}
	if timed {
		m.timer = AfterFunc(d, func() { m.stop.CompareAndSwap(running, stopDeadline) })
	}
	if done != nil {
		m.unhook = context.AfterFunc(ctx, func() { m.stop.CompareAndSwap(running, stopCancelled) })
	}
	return m
}

// AfterFunc starts the timer of a check deadline: time.AfterFunc, which a
// test replaces to see the deadline a check is given without waiting for it.
var AfterFunc = time.AfterFunc

// Close stops the meter's timer and lets go of its signal.
func (m *Meter) Close() {
	if m == nil {
		return
	}
	if m.timer != nil {
		m.timer.Stop()
	}
	if m.unhook != nil {
		m.unhook()
	}
}

// Stopped returns the check-limit template ("cancelled" or "deadline") when
// the meter has already stopped, or "".
func (m *Meter) Stopped() string {
	if m == nil {
		return ""
	}
	switch m.stop.Load() {
	case stopCancelled:
		return "cancelled"
	case stopDeadline:
		return "deadline"
	default:
		return ""
	}
}

// Tick is one test of the deadline and the signal: past either it panics
// with *Stopped.
func (m *Meter) Tick() {
	if m != nil && m.stop.Load() != running {
		m.halt()
	}
}

func (m *Meter) halt() {
	tmpl := "deadline"
	if m.stop.Load() == stopCancelled {
		tmpl = "cancelled"
	}
	panic(&Stopped{Tmpl: tmpl})
}
