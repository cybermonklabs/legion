import { CLAIM_CONTACT_PERIOD_MS, CLAIM_CONTACT_TIMEOUT_MS } from "@legion/contracts/daemon-wait";
import type { LegionDaemonClient } from "./daemon-client";

export interface ClaimContactIdentity {
  readonly claimToken: string;
  readonly sessionId: string;
  readonly secret: string;
}

export interface ClaimContactClock {
  readonly setTimeout: (callback: () => void, delayMs: number) => unknown;
  readonly clearTimeout: (timer: unknown) => void;
}

export interface ClaimContactOptions {
  readonly client: Pick<LegionDaemonClient, "owed">;
  readonly identity: ClaimContactIdentity;
  readonly signal?: AbortSignal;
  readonly clock?: ClaimContactClock;
}

export interface ClaimContactSchedule {
  readonly stop: () => void;
}

const defaultClock: ClaimContactClock = {
  setTimeout: (callback, delayMs) => {
    const timer = setTimeout(callback, delayMs);
    (timer as { unref?: () => void } | undefined)?.unref?.();
    return timer;
  },
  clearTimeout: (timer) => clearTimeout(timer as NodeJS.Timeout),
};

/**
 * Schedules authenticated `claims/owed` reads carrying `lease: true` on a timer of their own so
 * long tool calls, held turns and compaction do not pause lease renewal. Callers install this only
 * after a supervised boot or ready has returned successfully; owed responses are ignored so these
 * reads never trigger phase reminders or alter activity state.
 */
export function startClaimContact(options: ClaimContactOptions): ClaimContactSchedule {
  if (options.signal?.aborted === true) {
    return { stop: () => undefined };
  }
  const clock = options.clock ?? defaultClock;
  const request = {
    claimToken: options.identity.claimToken,
    sessionId: options.identity.sessionId,
    secret: options.identity.secret,
    lease: true,
  } as const;

  let stopped = false;
  let periodTimer: unknown | undefined;
  let timeoutTimer: unknown | undefined;
  let active: AbortController | undefined;

  const stop = (): void => {
    if (stopped) return;
    stopped = true;
    if (periodTimer !== undefined) {
      clock.clearTimeout(periodTimer);
      periodTimer = undefined;
    }
    if (timeoutTimer !== undefined) {
      clock.clearTimeout(timeoutTimer);
      timeoutTimer = undefined;
    }
    if (active !== undefined) {
      active.abort();
      active = undefined;
    }
    options.signal?.removeEventListener("abort", stop);
  };

  const send = (): void => {
    if (stopped || active !== undefined) return;
    const controller = new AbortController();
    active = controller;
    const timer = clock.setTimeout(() => {
      if (active === controller) controller.abort();
    }, CLAIM_CONTACT_TIMEOUT_MS);
    timeoutTimer = timer;
    let pending: Promise<unknown>;
    try {
      pending = options.client.owed(request, { signal: controller.signal });
    } catch {
      if (timeoutTimer === timer) {
        clock.clearTimeout(timer);
        timeoutTimer = undefined;
      }
      if (active === controller) active = undefined;
      return;
    }
    void pending
      .then(
        () => undefined,
        () => undefined
      )
      .finally(() => {
        if (timeoutTimer === timer) {
          clock.clearTimeout(timer);
          timeoutTimer = undefined;
        }
        if (active === controller) active = undefined;
      });
  };

  const onTick = (): void => {
    if (stopped) return;
    periodTimer = undefined;
    armPeriod();
    send();
  };

  const armPeriod = (): void => {
    periodTimer = clock.setTimeout(onTick, CLAIM_CONTACT_PERIOD_MS);
  };

  options.signal?.addEventListener("abort", stop, { once: true });
  armPeriod();
  return { stop };
}
