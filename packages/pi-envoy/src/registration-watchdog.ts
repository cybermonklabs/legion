import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts";

const MIN_INTERVAL_MS = 25;
const MAX_INTERVAL_MS = 2_147_483_647;

function resolvedInterval(raw: string | undefined): number | undefined {
  const parsed = Number(raw);
  return Number.isFinite(parsed) && parsed > 0
    ? Math.min(Math.max(parsed, MIN_INTERVAL_MS), MAX_INTERVAL_MS)
    : undefined;
}

export function registrationWatchdogWindowMs(raw: string | undefined): number {
  return resolvedInterval(raw) ?? SESSION_LIVE_WINDOW_MS;
}

export function heartbeatStopAfterMs(raw: string | undefined): number | undefined {
  return resolvedInterval(raw);
}
