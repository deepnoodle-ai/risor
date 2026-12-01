// The check deadline and cancellation (05-types.md 20.8, R423).
//
// A check is synchronous, and JavaScript cannot interrupt it from outside, so
// the checker tests the deadline and the signal itself: `tickNode` at each
// node it checks, and `tick` in each loop over the parts of a type at each
// turn. With a deadline or a signal, a node's test reads the clock and the
// signal; a loop's test counts, and they are read once in EVERY tests, so a
// turn costs a decrement. With no deadline and no signal nothing is read: a
// node's test costs one comparison, a loop's a decrement.
//
// A check that passed its deadline, or was cancelled, throws CheckStop at its
// next read. The count is then 0, so every later test reads again and throws
// again: a part of the checker that catches what it does not know and goes on
// stops at its next test. `check` (check.ts) catches it and gives the one
// diagnostic of 20.8 item 4.

/** The diagnostic's template (f08 6.2): the deadline passed, or the host cancelled the check. */
export type StopTemplate = "deadline" | "cancelled";

/** A check passed its deadline or was cancelled (05 20.8 item 4). */
export class CheckStop extends Error {
  readonly template: StopTemplate;
  constructor(template: StopTemplate) {
    super(template === "deadline" ? "the check passed its deadline" : "the host cancelled the check");
    this.template = template;
  }
}

/** The tests between two reads of the clock and the signal. */
const EVERY = 1024;
/** The count with no deadline and no signal: a small integer, so the decrement stays one. */
const IDLE = 0x3fffffff;

let left = IDLE;
let active = false;
/** The time, by performance.now(), at which the check has passed its deadline; Infinity for none. */
let until = Infinity;
let signal: AbortSignal | undefined = undefined;

/** One test of the deadline and the signal in a loop over the parts of a type (05 20.8 item 3). */
export function tick(): void {
  if (--left <= 0) poll();
}

/**
 * The test at a node the checker checks (05 20.8 item 3), and the last test
 * before a check's result is given: with a deadline or a signal, both are
 * read now, so a deadline that has passed is seen at the next node.
 */
export function tickNode(): void {
  if (active) poll();
}

/** A test that stands for n turns of a loop that has no test of its own, as a copy or a sort of n parts. */
export function ticks(n: number): void {
  left -= n;
  if (left <= 0) poll();
}

function poll(): void {
  if (!active) {
    left = IDLE;
    return;
  }
  if (signal !== undefined && signal.aborted) {
    left = 0;
    throw new CheckStop("cancelled");
  }
  if (until !== Infinity && performance.now() >= until) {
    left = 0;
    throw new CheckStop("deadline");
  }
  left = EVERY;
}

/**
 * Run f, a check, with a deadline in milliseconds (null for none) measured
 * from now, and a cancellation signal. The first test reads both, so a
 * deadline of zero, or a signal already aborted, stops the check at its first
 * test (05 20.8 item 5). With neither, f runs as it would with no budget, under
 * the budget of a check in progress if there is one.
 */
export function withCheckBudget<T>(deadlineMs: number | null, sig: AbortSignal | undefined, f: () => T): T {
  if (deadlineMs === null && sig === undefined) return f();
  const saved = { left, active, until, signal };
  active = true;
  until = deadlineMs === null ? Infinity : performance.now() + deadlineMs;
  signal = sig;
  left = 0;
  try {
    return f();
  } finally {
    left = saved.left;
    active = saved.active;
    until = saved.until;
    signal = saved.signal;
  }
}
