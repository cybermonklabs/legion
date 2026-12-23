import { integerSetting, type StallLimitsLog } from "./stall-limits";

export const DEFAULT_CLAIM_FIRST_TURN_BOUND_MS = 30_000;

const BOUND_VARIABLE = "LEGION_CLAIM_FIRST_TURN_BOUND_MS";

export function claimFirstTurnBoundMs(
  env: Record<string, string | undefined>,
  log: StallLimitsLog
): number {
  return integerSetting(env, log, BOUND_VARIABLE, DEFAULT_CLAIM_FIRST_TURN_BOUND_MS, 0);
}
