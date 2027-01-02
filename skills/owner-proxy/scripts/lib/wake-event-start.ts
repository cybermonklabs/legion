import type { EventIndexRow } from "../kinds/registry.ts";
import { checkWakeDeadline, remainingWakeMs, WakeDeadlineExceeded } from "./wake-deadline.ts";
import { lastOf, type WakeScope, type WakeState } from "./wake-state.ts";

export const DISPATCH_KINDS = ["approvals", "questions"] as const;
export const EVENT_REPLAY_TIMEOUT = new Error("Dispatch event replay reached its time limit");

export async function readEventBeforeDeadline<T>(
  deadline: number,
  read: () => T | Promise<T>
): Promise<T> {
  checkWakeDeadline();
  const replayRemaining = deadline - performance.now();
  if (replayRemaining <= 0) throw EVENT_REPLAY_TIMEOUT;
  const wakeRemaining = remainingWakeMs();
  const timeout = Promise.withResolvers<never>();
  const timer = setTimeout(
    () =>
      timeout.reject(
        wakeRemaining <= replayRemaining ? new WakeDeadlineExceeded() : EVENT_REPLAY_TIMEOUT
      ),
    Math.ceil(Math.min(replayRemaining, wakeRemaining))
  );
  try {
    const value = await Promise.race([read(), timeout.promise]);
    checkWakeDeadline();
    if (performance.now() >= deadline) throw EVENT_REPLAY_TIMEOUT;
    return value;
  } finally {
    clearTimeout(timer);
  }
}

export function dispatchEventScope(scope: WakeScope): boolean {
  return !!scope.fromEvent && DISPATCH_KINDS.some((kind) => kind === scope.kind);
}

export function replayBoundary(records: WakeState["records"]) {
  const recorded = lastOf(records, "cursor");
  const start = records.find(
    ({ kind, type, event_cursor }) =>
      kind === "proxy" && type === "start" && typeof event_cursor === "number"
  );
  const firstDispatchStart = records.find(
    ({ kind, type, dispatch_events_off }) =>
      kind === "proxy" && type === "start" && dispatch_events_off !== true
  );
  const verified =
    typeof recorded?.verified === "boolean"
      ? recorded.verified
      : start !== undefined && start === firstDispatchStart;
  const scanAfter = recorded?.scan_after;
  const pending = recorded?.pending_events;
  const cursor = recorded?.cursor;
  const retryAfter = recorded?.retry_after;
  const progress =
    typeof cursor === "number" &&
    typeof scanAfter === "number" &&
    Number.isSafeInteger(scanAfter) &&
    scanAfter > cursor &&
    Array.isArray(pending) &&
    pending.length > 0 &&
    pending.every(
      (id): id is number =>
        typeof id === "number" && Number.isSafeInteger(id) && id > cursor && id <= scanAfter
    )
      ? {
          after: scanAfter,
          pending,
          retryAfter:
            typeof retryAfter === "number" && Number.isSafeInteger(retryAfter) ? retryAfter : 0,
        }
      : undefined;
  return { recorded, start, verified, progress };
}

export async function initializeDispatchCursor(state: WakeState): Promise<void> {
  if (!state.runtime.dispatch || !state.runtime.sources.some(dispatchEventScope)) return;
  const { recorded, start, verified } = replayBoundary(state.records);
  const boundary = start?.event_cursor;
  if (typeof recorded?.cursor === "number") return;
  if (typeof boundary !== "number" || !Number.isSafeInteger(boundary) || boundary < 0) return;
  checkWakeDeadline();
  await state.append({ kind: "proxy", type: "cursor", cursor: boundary, verified });
}

export interface PrefetchedEventPage {
  after: number;
  page: Promise<readonly EventIndexRow[]>;
}

export function prefetchEvents(state: WakeState): PrefetchedEventPage | undefined {
  const { dispatch, sources } = state.runtime;
  if (!dispatch?.prefetch || !sources.some(dispatchEventScope)) return undefined;
  const { recorded, start, verified, progress } = replayBoundary(state.records);
  const after =
    progress?.after ??
    (typeof recorded?.cursor === "number"
      ? recorded.cursor
      : verified
        ? start?.event_cursor
        : undefined);
  if (typeof after !== "number" || !Number.isSafeInteger(after) || after < 0) return undefined;
  const page = Promise.resolve().then(() => {
    checkWakeDeadline();
    return dispatch.events(after);
  });
  void page.catch(() => {});
  return { after, page };
}
