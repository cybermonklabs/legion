import { shorterInterval } from "@legion/pi-shared/shorter-interval";
import type { StallLimitsLog } from "@legion/pi-shared/stall-watchdog-limits";

export const SESSION_ACTIVITY_PERIOD_MS = 5_000;

const PERIOD_VARIABLE = "LEGION_SESSION_ACTIVITY_PERIOD_MS";

export function sessionActivityPeriodMs(
  env: Readonly<Record<string, string | undefined>>,
  log: StallLimitsLog
): number {
  return shorterInterval(env, PERIOD_VARIABLE, SESSION_ACTIVITY_PERIOD_MS, (text) =>
    log.warn(`legion: ${text}`)
  );
}
