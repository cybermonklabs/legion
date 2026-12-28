import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";

export const HANDOFF_ROUTE_RECHECK_MS = 10 * 60_000;

const RECORD_RETRY_MS = 1_000;
const RECORD_RETRY_MAX_MS = 30_000;

export interface HandoffAttempt {
  readonly messageId: string;
  readonly attempt: number;
}

export type HandoffRecordStep = "recorded" | "unrecorded" | "refused" | "settled" | "held";

export interface SendHandoffRecord {
  step(): Promise<HandoffRecordStep>;
  pause(): Promise<void>;
}

export interface HandoffRecords {
  acceptedPending(): void;
  record(
    attempt: HandoffAttempt,
    actor: string,
    owned: () => boolean,
    owed?: boolean
  ): SendHandoffRecord;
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

type Asked =
  | { readonly recorded: true; readonly settled: boolean }
  | { readonly recorded: false; readonly refusal: unknown };

// Dispatch shows a gone session's accepted Send "Not delivered" only where no handed-over record
// names it, so a host records the handoff before its native write, as the Claude bridge does.
// A Dispatch with no route for the record (404 NO_ROUTE, as after a rollback) holds a Send at
// most HANDOFF_ROUTE_RECHECK_MS, counted on one clock for the whole plugin from its first such
// answer since Dispatch last took a record or answered an accept with its handoff pending: a wait
// with no bound would keep that Send and every later one from the host with no word to the person.
export function handoffRecords(options: HandoffRecordsOptions): HandoffRecords {
  const now = options.now ?? Date.now;
  const retryAfter = options.retryAfter ?? retryWithTimer;
  const { host, warn } = options;
  let routeRefusedSince: number | undefined;

  const ask = async (attempt: HandoffAttempt, actor: string): Promise<Asked> => {
    const started = Date.now();
    let settled: boolean;
    try {
      const dispatch = await options.dispatch(actor);
      if (dispatch === undefined) throw new Error("Dispatch is not configured to record a handoff");
      const answer = await dispatch.recordMessageDeliveryHandoff(
        attempt.messageId,
        attempt.attempt,
        { actor: { kind: "session", id: actor } }
      );
      settled =
        answer.answered === true ||
        answer.write_receipt === "written" ||
        answer.write_receipt === "taken";
    } catch (refusal) {
      return { recorded: false, refusal };
    }
    routeRefusedSince = undefined;
    options.log?.(
      `recorded the handoff of attempt ${attempt.attempt} of message ${attempt.messageId} in Dispatch in ${Date.now() - started} ms`
    );
    return { recorded: true, settled };
  };

  // A wait that the router's 404 NO_ROUTE answers started ends no later than the route's ten
  // minutes, so the Send goes on time; once they have passed, and for every other wait, the delay
  // backs off from RECORD_RETRY_MS to RECORD_RETRY_MAX_MS and is never zero.
  const schedule = (): (() => Promise<void>) => {
    let wait = RECORD_RETRY_MS;
    return () => {
      const waited = Promise.withResolvers<void>();
      const left =
        routeRefusedSince === undefined ? 0 : routeRefusedSince + HANDOFF_ROUTE_RECHECK_MS - now();
      retryAfter(waited.resolve, left > 0 ? Math.min(wait, left) : wait);
      wait = Math.min(wait * 2, RECORD_RETRY_MAX_MS);
      return waited.promise;
    };
  };

  return {
    acceptedPending() {
      routeRefusedSince = undefined;
    },
    record(attempt, actor, owned, owed = true) {
      const send = `the Send of attempt ${attempt.attempt} of message ${attempt.messageId}`;
      const pause = schedule();
      let held = false;
      const late = async (): Promise<void> => {
        for (;;) {
          await pause();
          if (!owned()) return;
          const asked = await ask(attempt, actor);
          if (asked.recorded) {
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
        const asked = await ask(attempt, actor);
        if (asked.recorded) {
          if (asked.settled) {
            warn(
              `Dispatch already settled ${send} or holds its write, so it does not go to ${host}`
            );
            return "settled";
          }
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
          if (!owed) return "unrecorded";
          const at = now();
          routeRefusedSince ??= at;
          if (at - routeRefusedSince >= HANDOFF_ROUTE_RECHECK_MS) {
            warn(
              `Dispatch has no route for a Send's handoff record: its router has answered handoff records 404 NO_ROUTE for ${HANDOFF_ROUTE_RECHECK_MS / 60_000} minutes with none taken, longer than a rolling deploy lasts, as where Dispatch is rolled back, so ${send} goes to ${host} with no record yet, and its record is asked again until Dispatch takes it: ${messageFor(refusal)}`
            );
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
  };
}
