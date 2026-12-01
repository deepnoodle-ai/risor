/** The deadline of a run when the caller gives none, in milliseconds. */
export const DEFAULT_TIMEOUT_MS = 2_000;

/**
 * The deadline of each check when the service is given none, in milliseconds.
 * A check of text the service did not write can be slow by the text's
 * shape alone: past this deadline it gives the problem `check-limit`.
 */
export const DEFAULT_CHECK_TIMEOUT_MS = 2_000;

/** The check deadline of a service's options: the default when absent; a bad value throws. */
export function checkTimeoutOf(ms: number | null | undefined): number | null {
  if (ms === undefined) return DEFAULT_CHECK_TIMEOUT_MS;
  if (ms === null) return null;
  if (typeof ms !== "number" || !Number.isFinite(ms) || ms < 0) {
    throw new RangeError("@deepnoodle/risor-service: checkTimeoutMs must be a number of milliseconds of 0 or more, or null for none");
  }
  return ms;
}
