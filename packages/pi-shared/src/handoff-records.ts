import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";

export const HANDOFF_ROUTE_RECHECK_MS = 10 * 60_000;

const RECORD_RETRY_MS = 1_000;
const RECORD_RETRY_MAX_MS = 30_000;

export interface HandoffAttempt {
  readonly messageId: string;
  readonly attempt: number;
}

export type HandoffRecordStep = "recorded" | "unrecorded" | "refused" | "held";

export interface SendHandoffRecord {
  step(): Promise<HandoffRecordStep>;
  pause(): Promise<void>;
}

export interface HandoffRecords {
  served(): boolean;
  acceptedPending(): void;
  record(
    attempt: HandoffAttempt,
    actor: string,
    send: { readonly owed: () => boolean; readonly owned: () => boolean }
  ): SendHandoffRecord;
  clear(attempt: HandoffAttempt, actor: string): Promise<void>;
}

export interface HandoffRecordsOptions {
  readonly host: string;
  readonly dispatch: (actor: string) => Promise<DispatchClient | undefined>;
  readonly warn: (text: string) => void;
  readonly log?: (text: string) => void;
  readonly now?: () => number;
  readonly retryAfter?: (retry: () => void, ms: number) => void;
}

export function handoffRouteAbsent(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    error.status === 404 &&
    error.code === "NO_ROUTE"
  );
}

export function handoffRefusedForGood(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    ((error.status === 404 && error.code === "MESSAGE_NOT_FOUND") ||
      (error.status === 403 && error.code === "ACCEPT_FORBIDDEN"))
  );
}

function retryWithTimer(retry: () => void, ms: number): void {
  setTimeout(retry, ms).unref();
}

// Dispatch shows a gone session's accepted Send "Not delivered" only where no handed-over record
// names it, so a host records the handoff before its native write, as the Claude bridge does.
// The route's absence, as on a Dispatch rolled back past it, holds an owed Send for at most
// HANDOFF_ROUTE_RECHECK_MS on one clock for the whole plugin, since a wait with no bound would
// keep that Send and every later one from the host with no word to the person.
export function handoffRecords(options: HandoffRecordsOptions): HandoffRecords {
  const now = options.now ?? Date.now;
  const retryAfter = options.retryAfter ?? retryWithTimer;
  const { host, warn } = options;
  let routeAbsentAt: number | undefined;
  let routeRefusedSince: number | undefined;
  const served = (): boolean =>
    routeAbsentAt === undefined || now() - routeAbsentAt >= HANDOFF_ROUTE_RECHECK_MS;

  const client = async (actor: string): Promise<DispatchClient> => {
    const dispatch = await options.dispatch(actor);
    if (dispatch === undefined) throw new Error("Dispatch is not configured to record a handoff");
    return dispatch;
  };

  const ask = async (
    attempt: HandoffAttempt,
    actor: string
  ): Promise<{ readonly refusal: unknown } | undefined> => {
    const dispatch = await client(actor);
    const started = Date.now();
    try {
      await dispatch.recordMessageDeliveryHandoff(attempt.messageId, attempt.attempt, {
        actor: { kind: "session", id: actor },
      });
    } catch (refusal) {
      return { refusal };
    }
    routeAbsentAt = undefined;
    routeRefusedSince = undefined;
    options.log?.(
      `recorded the handoff of attempt ${attempt.attempt} of message ${attempt.messageId} in Dispatch in ${Date.now() - started} ms`
    );
    return undefined;
  };

  const schedule = (): (() => Promise<void>) => {
    let wait = RECORD_RETRY_MS;
    return () => {
      const waited = Promise.withResolvers<void>();
      retryAfter(waited.resolve, wait);
      wait = Math.min(wait * 2, RECORD_RETRY_MAX_MS);
      return waited.promise;
    };
  };

  return {
    served,
    acceptedPending() {
      routeRefusedSince = undefined;
    },
    record(attempt, actor, { owed, owned }) {
      const send = `the Send of attempt ${attempt.attempt} of message ${attempt.messageId}`;
      const pause = schedule();
      let held = false;
      const late = async (): Promise<void> => {
        for (;;) {
          await pause();
          if (!owned()) return;
          const asked = await ask(attempt, actor);
          if (asked === undefined) {
            warn(
              `Dispatch took the handoff record of ${send} late, after it went to ${host} with none`
            );
            return;
          }
          if (handoffRefusedForGood(asked.refusal)) {
            warn(
              `Dispatch refused the handoff record of ${send} for good, after it went to ${host} with none: ${messageFor(asked.refusal)}`
            );
            return;
          }
          if (handoffRouteAbsent(asked.refusal)) routeRefusedSince ??= now();
        }
      };
      const step = async (): Promise<HandoffRecordStep> => {
        if (!owed() && !served()) return "unrecorded";
        const asked = await ask(attempt, actor);
        if (asked === undefined) {
          if (held) {
            warn(
              `Dispatch took the handoff record of ${send}, which waited for it: it goes to ${host} in its order`
            );
          }
          return "recorded";
        }
        const { refusal } = asked;
        if (handoffRefusedForGood(refusal)) {
          warn(
            `Dispatch refused the handoff record of ${send} for good, so that Send is given up and never goes to ${host}, and the Sends behind it go on: ${messageFor(refusal)}`
          );
          return "refused";
        }
        if (handoffRouteAbsent(refusal)) {
          const at = now();
          routeRefusedSince ??= at;
          if (!owed()) {
            if (routeAbsentAt === undefined) {
              warn(
                `Dispatch has no route for a Send's handoff record (its build is older than this plugin's), so each person's Send whose record is not owed goes to ${host} with none, and the route is asked again after ${HANDOFF_ROUTE_RECHECK_MS / 60_000} minutes: ${messageFor(refusal)}`
              );
            }
            routeAbsentAt = at;
            return "unrecorded";
          }
          if (at - routeRefusedSince >= HANDOFF_ROUTE_RECHECK_MS) {
            warn(
              `Dispatch has no route for a Send's handoff record: its router has answered handoff records 404 NO_ROUTE for ${HANDOFF_ROUTE_RECHECK_MS / 60_000} minutes with none taken, longer than a rolling deploy lasts, as where Dispatch is rolled back, so ${send} goes to ${host} with no record yet, as does each later Send whose record the router answers so, and its record is asked again until Dispatch takes it: ${messageFor(refusal)}`
            );
            routeAbsentAt = at;
            void late().catch((error: unknown) => {
              warn(`could not ask again for the handoff record of ${send}: ${messageFor(error)}`);
            });
            return "unrecorded";
          }
        }
        if (!held) {
          held = true;
          warn(
            `${send} waits for its handoff record, with every Send behind it, until Dispatch takes it: ${messageFor(refusal)}`
          );
        }
        return "held";
      };
      return { step, pause };
    },
    async clear(attempt, actor) {
      try {
        await (await client(actor)).clearMessageDeliveryHandoff(
          attempt.messageId,
          attempt.attempt,
          {
            actor: { kind: "session", id: actor },
          }
        );
      } catch (error) {
        if (handoffRouteAbsent(error)) return;
        warn(
          `could not clear the handoff record of attempt ${attempt.attempt} of message ${attempt.messageId}, which ${host} never had; once its session is gone the Send shows that the session has not confirmed it: ${messageFor(error)}`
        );
      }
    },
  };
}
