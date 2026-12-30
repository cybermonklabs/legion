import type { EventIndexRow } from "../kinds/registry.ts";
import { lastOf, type WakeScope, type WakeState } from "./wake-state.ts";

export const DISPATCH_KINDS = ["approvals", "questions"] as const;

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
  return { recorded, start, verified };
}

export interface PrefetchedEventPage {
  after: number;
  page: Promise<readonly EventIndexRow[]>;
}

export function prefetchEvents(state: WakeState): PrefetchedEventPage | undefined {
  const { dispatch, sources } = state.runtime;
  if (!dispatch?.prefetch || !sources.some(dispatchEventScope)) return undefined;
  const { recorded, start, verified } = replayBoundary(state.records);
  const after =
    typeof recorded?.cursor === "number"
      ? recorded.cursor
      : verified
        ? start?.event_cursor
        : undefined;
  if (typeof after !== "number" || !Number.isSafeInteger(after) || after < 0) return undefined;
  const page = Promise.resolve().then(() => dispatch.events(after));
  void page.catch(() => {});
  return { after, page };
}
