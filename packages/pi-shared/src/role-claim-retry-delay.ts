import { shorterInterval } from "./shorter-interval";
import type { StallLimitsLog } from "./stall-watchdog-limits";

export const ROLE_CLAIM_RETRY_FIRST_DELAY_MS = 1_000;

const FIRST_DELAY_VARIABLE = "LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS";

export function roleClaimRetryFirstDelayMs(
  env: Record<string, string | undefined>,
  log: StallLimitsLog
): number {
  return shorterInterval(env, FIRST_DELAY_VARIABLE, ROLE_CLAIM_RETRY_FIRST_DELAY_MS, (text) =>
    log.warn(`legion: ${text}`)
  );
}
