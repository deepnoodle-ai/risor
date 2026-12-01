//! The check deadline and cancellation (`05-types.md` 20.8).
//!
//! A check arms a clock on its thread for as long as it runs: a deadline,
//! measured from its start, and the host's signal. The checker and the
//! operations on types call [`tick`] at each node and in each loop over the
//! parts of a type. A tick is a count; at every [`EVERY`] ticks it reads the
//! signal and the clock. Once either has passed, every tick says so, and the
//! work in progress ends early with whatever it holds: the check then gives
//! the one diagnostic of 20.8 item 4, and nothing it computed is read.
//!
//! With no clock armed a tick counts down from `u32::MAX`, so it costs a
//! decrement and nothing else, and no work stops.

use std::cell::{Cell, RefCell};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

/// Ticks between two readings of the signal and the clock.
const EVERY: u32 = 256;

/// Why a check stopped.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Stop {
    /// It passed its check deadline: template `deadline`.
    Deadline,
    /// The host cancelled it: template `cancelled`.
    Cancelled,
}

impl Stop {
    /// The template of `check-limit` (`suite/messages-check.json`).
    pub fn template(self) -> &'static str {
        match self {
            Stop::Deadline => "deadline",
            Stop::Cancelled => "cancelled",
        }
    }
}

#[derive(Clone, Default)]
struct State {
    deadline: Option<Instant>,
    cancel: Option<Arc<AtomicBool>>,
}

thread_local! {
    /// Ticks left before the next reading.
    static LEFT: Cell<u32> = const { Cell::new(u32::MAX) };
    /// Why the armed check stopped, once it has.
    static STOPPED: Cell<Option<Stop>> = const { Cell::new(None) };
    /// The armed clock; `None` when no check with a deadline or a signal
    /// runs on this thread.
    static ARMED: RefCell<Option<State>> = const { RefCell::new(None) };
}

/// One tick of work. `true` when the armed check has stopped: the caller
/// ends what it is doing with any well-formed value.
#[inline]
pub fn tick() -> bool {
    LEFT.with(|l| {
        let n = l.get();
        if n != 0 {
            l.set(n - 1);
            false
        } else {
            read()
        }
    })
}

/// Whether the armed check has stopped, with no tick.
#[inline]
pub fn stopped() -> bool {
    STOPPED.with(|s| s.get()).is_some()
}

/// Why the armed check stopped, if it has.
pub fn stop() -> Option<Stop> {
    STOPPED.with(|s| s.get())
}

/// Read the signal and the clock now, as a test does after [`EVERY`] ticks.
#[cold]
#[inline(never)]
pub fn read() -> bool {
    if stopped() {
        LEFT.with(|l| l.set(0));
        return true;
    }
    let why = ARMED.with(|a| {
        let a = a.borrow();
        let s = a.as_ref()?;
        if s.cancel.as_ref().is_some_and(|c| c.load(Ordering::Relaxed)) {
            return Some(Stop::Cancelled);
        }
        if s.deadline.is_some_and(|d| Instant::now() >= d) {
            return Some(Stop::Deadline);
        }
        None
    });
    match why {
        Some(w) => {
            STOPPED.with(|s| s.set(Some(w)));
            LEFT.with(|l| l.set(0));
            true
        }
        None => {
            let armed = ARMED.with(|a| a.borrow().is_some());
            LEFT.with(|l| l.set(if armed { EVERY } else { u32::MAX }));
            false
        }
    }
}

/// The clock of one check, armed while it lives. Clocks nest: an inner one
/// keeps the earlier deadline and either signal, and the outer one comes
/// back when it drops.
pub struct Clock {
    prev: Option<State>,
    prev_left: u32,
    prev_stopped: Option<Stop>,
}

/// Arm a clock for a check that starts now. With no deadline and no signal,
/// and none armed around it, nothing is armed.
pub fn start(deadline: Option<Duration>, cancel: Option<&Arc<AtomicBool>>) -> Clock {
    let now = Instant::now();
    // A deadline past the clock's range is no deadline.
    let at = deadline.and_then(|d| now.checked_add(d));
    let prev = ARMED.with(|a| a.borrow().clone());
    let prev_left = LEFT.with(|l| l.get());
    let prev_stopped = STOPPED.with(|s| s.get());
    let state = match &prev {
        None if at.is_none() && cancel.is_none() => None,
        outer => {
            let outer = outer.clone().unwrap_or_default();
            Some(State {
                deadline: match (at, outer.deadline) {
                    (Some(a), Some(b)) => Some(a.min(b)),
                    (a, b) => a.or(b),
                },
                cancel: cancel.cloned().or(outer.cancel),
            })
        }
    };
    let armed = state.is_some();
    ARMED.with(|a| *a.borrow_mut() = state);
    STOPPED.with(|s| s.set(prev_stopped));
    LEFT.with(|l| l.set(if armed { 0 } else { u32::MAX }));
    Clock {
        prev,
        prev_left,
        prev_stopped,
    }
}

impl Clock {
    /// Why this check stopped, if it has.
    pub fn stop(&self) -> Option<Stop> {
        stop()
    }
}

impl Drop for Clock {
    fn drop(&mut self) {
        let prev = self.prev.take();
        ARMED.with(|a| *a.borrow_mut() = prev);
        STOPPED.with(|s| s.set(self.prev_stopped));
        LEFT.with(|l| l.set(self.prev_left));
    }
}
