import type { LegionRole } from "@legion/contracts";

export interface StallLimits {
  readonly reminderMs: number;
  readonly resumeMs: number;
  readonly architectAfter: number;
  readonly callGraceMs: number;
  readonly callBoundMs: number;
  readonly stepMs: number;
}

export interface StallLimitsLog {
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

export const DEFAULT_STALL_LIMITS: StallLimits = {
  reminderMs: 300_000,
  resumeMs: 120_000,
  architectAfter: 3,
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

export function integerSetting(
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
    reminderMs: integerSetting(
      env,
      log,
      "LEGION_STALL_REMINDER_MS",
      DEFAULT_STALL_LIMITS.reminderMs,
      0
    ),
    resumeMs: integerSetting(env, log, "LEGION_STALL_RESUME_MS", DEFAULT_STALL_LIMITS.resumeMs, 0),
    architectAfter: integerSetting(
      env,
      log,
      "LEGION_STALL_ARCHITECT_AFTER",
      DEFAULT_STALL_LIMITS.architectAfter,
      2
    ),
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
