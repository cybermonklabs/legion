export interface TimerHousekeeping {
  readonly housekeeping?: <T>(handle: T, reason: string) => T;
}

export function markHousekeeping<T extends Timer | void>(
  context: TimerHousekeeping | undefined,
  handle: T,
  reason: string
): T {
  if (handle === undefined || typeof context?.housekeeping !== "function") return handle;
  return context.housekeeping(handle, reason);
}
