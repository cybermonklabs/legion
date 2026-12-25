import type { LegionRole } from "@legion/contracts";

export interface StallLimits {
  readonly callGraceMs: number;
  readonly callBoundMs: number;
  readonly stepMs: number;
}

export interface StallLimitsLog {
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

export const DEFAULT_STALL_LIMITS: StallLimits = {
  callGraceMs: 300_000,
  callBoundMs: 3_600_000,
  stepMs: 120_000,
};

const LONG_CALL_BOUND_MS = 14_400_000;

const LONG_CALL_BOUND_ROLES: readonly string[] = [
  "implementer",
  "reviewer",
] satisfies readonly LegionRole[];

export function defaultCallBoundMs(role: string | undefined): number {
  return role !== undefined && LONG_CALL_BOUND_ROLES.includes(role)
    ? LONG_CALL_BOUND_MS
    : DEFAULT_STALL_LIMITS.callBoundMs;
}

function integerSetting(
  env: Record<string, string | undefined>,
  log: StallLimitsLog,
  name: string,
  fallback: number,
  least: number
): number {
  const raw = env[name];
  if (raw === undefined) return fallback;
  const value = raw.trim() === "" ? Number.NaN : Number(raw);
  if (!Number.isInteger(value) || value < least) {
    log.warn(`legion: ${name} is not an integer of ${least} or more; using ${fallback}`, {
      value: raw,
    });
    return fallback;
  }
  return value;
}

export function stallLimits(
  env: Record<string, string | undefined>,
  log: StallLimitsLog,
  role: string | undefined
): StallLimits {
  return {
    callGraceMs: integerSetting(
      env,
      log,
      "LEGION_STALL_CALL_GRACE_MS",
      DEFAULT_STALL_LIMITS.callGraceMs,
      0
    ),
    callBoundMs: integerSetting(
      env,
      log,
      "LEGION_STALL_CALL_BOUND_MS",
      defaultCallBoundMs(role),
      0
    ),
    stepMs: integerSetting(env, log, "LEGION_STALL_STEP_MS", DEFAULT_STALL_LIMITS.stepMs, 0),
  };
}

export const STALL_SWEEP_MAX_MS = 5_000;

export const STALL_SWEEP_MIN_MS = 1_000;

export function stallSweepMs(limits: Pick<StallLimits, "stepMs">): number {
  return Math.min(STALL_SWEEP_MAX_MS, Math.max(STALL_SWEEP_MIN_MS, Math.floor(limits.stepMs / 4)));
}
