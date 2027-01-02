export const PASS_REST_MS = 10_000;

export function startTradeBoundMs(passDeadlineMs: number): number {
  return Math.max(passDeadlineMs - PASS_REST_MS, passDeadlineMs / 2);
}

