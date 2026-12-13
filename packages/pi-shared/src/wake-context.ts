import type { LegionWakeContext } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import type { z } from "zod";
import {
  createFailureLogGate,
  LegionDaemonApiError,
  type LegionDaemonClient,
  routeNotServed,
} from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";

export type WakeContext = z.output<typeof LegionWakeContext>;

export interface WakeContextConsumerOptions {
  readonly daemon: Pick<LegionDaemonClient, "context">;
  readonly capability: Pick<ClaimCapability, "claimToken" | "sessionID" | "secret">;
  /** Resolves only after an idempotent durable append. A failed append must reject. */
  readonly save: (context: WakeContext) => Promise<void>;
  readonly signal?: AbortSignal | undefined;
  readonly log: (line: string) => void;
}

// The daemon pushes no context to a session, so the consumer polls at the pane's activity cadence.
const READ_INTERVAL_MS = 5_000;
const RETRY_AFTER_MAX_MS = 30_000;

function wait(ms: number, signal: AbortSignal | undefined): Promise<void> {
  const waited = Promise.withResolvers<void>();
  const timer = setTimeout(waited.resolve, ms);
  timer.unref?.();
  const stop = (): void => {
    clearTimeout(timer);
    waited.resolve();
  };
  if (signal?.aborted === true) stop();
  else signal?.addEventListener("abort", stop, { once: true });
  return waited.promise.finally(() => signal?.removeEventListener("abort", stop));
}

export async function startWakeContextConsumer(options: WakeContextConsumerOptions): Promise<void> {
  const { daemon, capability, save, signal, log } = options;
  const credentials = {
    claimToken: capability.claimToken,
    sessionId: capability.sessionID,
    secret: capability.secret,
  };
  const requestOptions = signal === undefined ? undefined : { signal };
  const stopped = (): boolean => signal?.aborted === true;
  const mayLogFailure = createFailureLogGate(Date.now);
  let saved: string[] = [];
  while (!stopped()) {
    let read = false;
    let delay = READ_INTERVAL_MS;
    try {
      const answer = await daemon.context(
        { ...credentials, ...(saved.length === 0 ? {} : { saved }) },
        requestOptions
      );
      if (stopped()) return;
      read = true;
      saved = [];
      for (const context of answer.contexts) {
        if (stopped()) return;
        // Each field is named here so the declared read set sees every field a host receives.
        await save({
          id: context.id,
          content: context.content,
          wakeKind: context.wakeKind,
          ...(context.eventId === undefined ? {} : { eventId: context.eventId }),
        });
        if (stopped()) return;
        saved.push(context.id);
      }
      if (saved.length > 0) continue;
    } catch (error) {
      if (stopped() || routeNotServed(error)) return;
      if (mayLogFailure(capability.claimToken)) {
        log(
          `claims/context could not save or acknowledge wake context; unsaved context stays queued: ${messageFor(error)}`
        );
      }
      // A later append failed, but the durable prefix can already be acknowledged.
      if (read && saved.length > 0) continue;
      if (error instanceof LegionDaemonApiError) {
        delay = Math.min(Math.max(delay, error.retryAfterMs), RETRY_AFTER_MAX_MS);
      }
    }
    await wait(delay, signal);
  }
}
