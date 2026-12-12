import { shorterInterval } from "@legion/pi-shared/shorter-interval";
import type { StallLimitsLog } from "@legion/pi-shared/stall-limits";

/** 5 seconds: the period every deployment's session reads its activity on and reports it
 *  (extensions/legion.ts, the activity interval armed at session_start). */
export const SESSION_ACTIVITY_PERIOD_MS = 5_000;

/** The one variable that shortens that period. No deployment sets it, and the daemon copies it to
 *  no session it launches: it copies each `LEGION_STALL_*` (`stallLimitVariables`,
 *  `packages/daemon/internal/daemon/specs.go`), and that list does not hold this name. */
const PERIOD_VARIABLE = "LEGION_SESSION_ACTIVITY_PERIOD_MS";

/**
 * The period this session's activity readings run on, read once at load from the session's own
 * environment: {@link SESSION_ACTIVITY_PERIOD_MS}, unless the variable names a whole number from 1
 * to that period written in digits alone (`shorterInterval`, `@legion/pi-shared/shorter-interval`).
 * A test that watches a pane on the real Oh My Pi names a short one, so it waits a few short
 * readings rather than several of 5 s. Any other value, 0 and one above the period among them,
 * leaves one `warn` naming the variable and the 5 s period: no value makes a deployment read less
 * often, and an interval of 0 would read the snapshot without a pause.
 */
export function sessionActivityPeriodMs(
  env: Readonly<Record<string, string | undefined>>,
  log: StallLimitsLog
): number {
  return shorterInterval(env, PERIOD_VARIABLE, SESSION_ACTIVITY_PERIOD_MS, (text) =>
    log.warn(`legion: ${text}`)
  );
}
