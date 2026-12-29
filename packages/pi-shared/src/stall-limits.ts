export interface StallLimits {
  readonly reminderMs: number;
  readonly resumeMs: number;
  readonly architectAfter: number;
}

export interface StallLimitsLog {
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

export const DEFAULT_STALL_LIMITS: StallLimits = {
  reminderMs: 300_000,
  resumeMs: 120_000,
  architectAfter: 3,
};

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
  log: StallLimitsLog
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
  };
}
