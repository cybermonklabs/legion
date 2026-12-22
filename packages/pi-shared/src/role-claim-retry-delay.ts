import { shorterInterval } from "./shorter-interval";
import type { StallLimitsLog } from "./stall-limits";

/**
 * The first wait before a role claim the listener asked for again is made again
 * (`claimRoleAgainOnBusy`, `src/legion-claim-core.ts`), which each later wait doubles up to that
 * module's cap.
 *
 * Every deployment runs on the default. A test that waits out a 503 sets a shorter first wait on
 * the session it starts, so the doubling, its cap and the count of tries stay the product's own
 * and only the clock they run on is shorter.
 */

/** 1 second: the first wait of every deployment. */
export const ROLE_CLAIM_RETRY_FIRST_DELAY_MS = 1_000;

/** The one variable that moves the first wait, in the `LEGION_*` family a Legion session's
 * environment carries. No deployment sets it, and the daemon does not copy it to the sessions it
 * launches: it copies each `LEGION_STALL_*` (`packages/daemon/internal/daemon/specs.go`,
 * `stallLimitVariables`), and that list does not hold this name. */
const FIRST_DELAY_VARIABLE = "LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS";

/**
 * The first wait this session's role claims run on after a 503, read from the session's own
 * environment. The variable is not required: an environment that names none, or names it empty,
 * runs on {@link ROLE_CLAIM_RETRY_FIRST_DELAY_MS}. Any value that is not a whole number from 1 to
 * that default written in digits alone leaves one `warn` naming the variable and that same
 * default (`shorterInterval`, `src/shorter-interval.ts`): no value makes a deployment's first
 * wait longer, and 0 is refused, since a first wait of 0 doubles to 0, so a claim with no bound on
 * its tries would ask again with no wait at all.
 */
export function roleClaimRetryFirstDelayMs(
  env: Record<string, string | undefined>,
  log: StallLimitsLog
): number {
  return shorterInterval(env, FIRST_DELAY_VARIABLE, ROLE_CLAIM_RETRY_FIRST_DELAY_MS, (text) =>
    log.warn(`legion: ${text}`)
  );
}
