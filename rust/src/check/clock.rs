//! The check deadline and cancellation (`05-types.md` 20.8).
//!
//! A check arms a clock on its thread for as long as it runs: a deadline,
//! measured from its start, and the host's signals. The checker calls
//! [`node`] at each node it checks, and the checker and the operations on
//! types call [`tick`] in each loop over the parts of a type. With a clock
//! armed, each node checked reads the signals and the clock (20.8 item 3):
//! the cost is about 3% of a check of the shared benchmark programs (`ran`,
//! `examples/bench.rs` with a check deadline of 10 s, 2026-12-01). A tick
//! counts down a budget of [`EVERY`] and reads them when it runs out, so
//! they are read at least once in each [`EVERY`] turns of the loops between
//! two nodes (20.8 item 3 asks for one in each 1,024). The check reads them
//! once more when it ends, after its result is made, so a check that
//! passed its deadline, or was cancelled, before it ended fails.
//!
//! Once either has passed, every tick says so, and the work in progress
//! ends early with whatever it holds: the check then gives the one
//! diagnostic of 20.8 item 4, and nothing it computed is read.
//!
//! Nothing made once a check has stopped outlives it. The places a check
//! writes that do outlive it keep nothing made after [`stopped`] says so:
//! the definitions of a table (`Table::set`), the hash and the scalar mark
//! a record keeps (its size, depth and plain mark take no tick, so they
//! are exact), and the union Unite made last (`keep_united`).
//!
//! With no clock armed the budget counts down from `u32::MAX`, so a tick or
//! a node costs a subtraction and nothing else, and no work stops.

use std::cell::{Cell, RefCell};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::{Duration, Instant};

/// The budget between two readings of the signals and the clock: a tick in
/// a loop over the parts of a type spends 1.
const EVERY: u32 = 256;

/// What a node checked spends of the budget: all of it, so that with a
/// clock armed each node reads the signals and the clock.
const NODE: u32 = EVERY;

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
    /// The signals of this check and of the checks around it: any of them
    /// cancels it.
    cancel: Vec<Arc<AtomicBool>>,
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

/// A test at a node checked (20.8 item 3): `true` when the armed check has
/// stopped. With a clock armed it reads the signals and the clock; with
/// none it is a subtraction.
#[inline]
pub fn node() -> bool {
    LEFT.with(|l| {
        let n = l.get();
        if n > NODE {
            l.set(n - NODE);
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
        if s.cancel.iter().any(|c| c.load(Ordering::Relaxed)) {
            return Some(Stop::Cancelled);
        }
        if s.deadline.is_some_and(|d| now() >= d) {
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

#[cfg(test)]
thread_local! {
    /// For tests: how much later than the machine's clock the deadline is
    /// read, once a check has started ([`late`]).
    static LATE: Cell<Duration> = const { Cell::new(Duration::ZERO) };
}

/// The time the deadline is compared with: the machine's, or in a test as
/// much later as [`late`] says. A check's start is the machine's time, so
/// the lateness is time the check seems to have taken.
fn now() -> Instant {
    #[cfg(test)]
    {
        Instant::now() + LATE.with(|l| l.get())
    }
    #[cfg(not(test))]
    {
        Instant::now()
    }
}

/// For tests: while it lives, each check on this thread reads its deadline
/// as if `by` had passed since it started, so a test of the deadline does
/// not depend on the speed of the machine.
#[cfg(test)]
pub fn late(by: Duration) -> Late {
    Late(LATE.with(|l| l.replace(by)))
}

/// The lateness of [`late`], until it drops.
#[cfg(test)]
pub struct Late(Duration);

#[cfg(test)]
impl Drop for Late {
    fn drop(&mut self) {
        LATE.with(|l| l.set(self.0));
    }
}

/// The clock of one check, armed while it lives. Clocks nest: an inner one
/// keeps the earlier deadline and every signal, and the outer one comes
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
                cancel: {
                    let mut all = outer.cancel;
                    all.extend(cancel.cloned());
                    all
                },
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
    /// Read the signals and the clock once more as the check ends, after
    /// its result is made, and say why it stopped, if it has: a check that
    /// passed its deadline at any point before it ended fails.
    pub fn finish(&self) -> Option<Stop> {
        read();
        stop()
    }
}

/// For tests: arm a clock whose signal is already set, with `n` ticks left
/// before its first reading, so the check stops at tick `n + 1`: a stop that
/// arrives in the middle of a loop over the parts of a type.
#[cfg(test)]
pub fn stop_after(n: u32) -> Clock {
    let c = start(None, Some(&Arc::new(AtomicBool::new(true))));
    LEFT.with(|l| l.set(n));
    c
}

impl Drop for Clock {
    fn drop(&mut self) {
        let prev = self.prev.take();
        ARMED.with(|a| *a.borrow_mut() = prev);
        STOPPED.with(|s| s.set(self.prev_stopped));
        LEFT.with(|l| l.set(self.prev_left));
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn flag(set: bool) -> Arc<AtomicBool> {
        Arc::new(AtomicBool::new(set))
    }

    /// An inner check keeps the signal of the check around it: either one
    /// cancels it (review of #766).
    #[test]
    fn a_nested_clock_keeps_every_signal() {
        let outer = flag(false);
        let _o = start(None, Some(&outer));
        assert!(!read());
        let inner = flag(false);
        let _i = start(None, Some(&inner));
        assert!(!read());
        outer.store(true, Ordering::Relaxed);
        assert!(read());
        assert_eq!(stop(), Some(Stop::Cancelled));
    }

    /// Move the armed deadline to now, so that it has passed at the next
    /// reading: a controlled clock, with no wait on the scheduler.
    fn pass_deadline() {
        let now = Instant::now();
        ARMED.with(|a| {
            if let Some(s) = a.borrow_mut().as_mut() {
                s.deadline = Some(now);
            }
        });
    }

    /// A deadline that passes is seen at the next node, though a tick in a
    /// loop does not read the clock at once (review of #766).
    #[test]
    fn a_passed_deadline_is_seen_at_the_next_node() {
        let _c = start(Some(Duration::from_secs(3600)), None);
        assert!(!node());
        assert!(!tick());
        pass_deadline();
        assert!(!tick());
        assert!(node());
        assert_eq!(stop(), Some(Stop::Deadline));
    }

    /// A deadline that passes after the last test is seen when the check
    /// ends (review of #766).
    #[test]
    fn a_passed_deadline_is_seen_at_the_end() {
        let c = start(Some(Duration::from_secs(3600)), None);
        assert!(!node());
        pass_deadline();
        assert_eq!(c.finish(), Some(Stop::Deadline));
    }

    /// With no clock armed nothing stops.
    #[test]
    fn no_clock_never_stops() {
        assert!(!(0..10_000).any(|_| node() || tick()));
    }
}
