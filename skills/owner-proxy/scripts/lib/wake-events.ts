import type { DispatchEventIndexRow } from "../kinds/dispatch/source.ts";
import type { EventIndexRow, SourceEvent } from "../kinds/registry.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";
import {
  dispatchEventScope,
  EVENT_REPLAY_TIMEOUT,
  initializeDispatchCursor,
  type PrefetchedEventPage,
  readEventBeforeDeadline,
  replayBoundary,
} from "./wake-event-start.ts";
import { observeDispatchDecision } from "./wake-hooks.ts";
import { lastOf, type WakeScope, type WakeState } from "./wake-state.ts";

export { DISPATCH_KINDS } from "./wake-event-start.ts";

const EVENT_MAX_AGE_MS = 15 * 60_000;
const EVENT_REPLAY_BUDGET_MS = 90_000;

function routedKind(row: EventIndexRow): string | undefined {
  switch (row.kind) {
    case "approval":
      return "approvals";
    case "question":
      return "questions";
    default:
      return undefined;
  }
}

function checkedId(id: unknown): number {
  if (typeof id !== "number" || !Number.isSafeInteger(id) || id < 0) {
    throw new Error("Dispatch returned an invalid event cursor");
  }
  return id;
}

async function* eventPages(
  dispatch: NonNullable<WakeState["runtime"]["dispatch"]>,
  initial: number,
  deadline: number,
  markGap: () => void,
  prefetched?: PrefetchedEventPage
) {
  let after = initial;
  while (performance.now() < deadline) {
    const page: readonly DispatchEventIndexRow[] = await readEventBeforeDeadline(deadline, () =>
      prefetched?.after === after ? prefetched.page : dispatch.events(after)
    );
    let tail = after;
    let gap = false;
    for (const row of page) {
      const id = checkedId(row.id);
      if (id <= tail) throw new Error("Dispatch event IDs are invalid or out of order");
      gap ||= id > tail + 1;
      tail = id;
    }
    if (gap) markGap();
    yield page;
    if (dispatch.pageSize === undefined || page.length < dispatch.pageSize) return;
    if (tail <= after) throw new Error("Dispatch's event page did not advance its cursor");
    after = tail;
  }
}

async function recordEventFailure(state: WakeState, id: number, cause: string): Promise<void> {
  const { runtime } = state;
  const now = runtime.clock?.() ?? runtime.now;
  const at = now.toISOString();
  state.sourceFailures.add({ at, cause, read: `Dispatch event ${id}` });
  const first = state.records.find(
    ({ type, event_id }) => type === "event_wait" && event_id === id
  );
  if (!first) {
    checkWakeDeadline();
    await state.append({ kind: "proxy", type: "event_wait", event_id: id });
  } else if (now.getTime() - Date.parse(first.at) >= EVENT_MAX_AGE_MS) {
    checkWakeDeadline();
    await state.report({
      type: "event_unhandled",
      at,
      key: `event_unhandled:${id}`,
      message: `Dispatch event ${id} remains unhandled after its first read at ${first.at}: ${cause}`,
    });
  }
}

async function recordEvent(state: WakeState, event: SourceEvent, scope: WakeScope): Promise<void> {
  const mode = scope.mode(event.item.project);
  if (mode === "off") return;
  const { runtime } = state;
  const observedAt = (runtime.clock?.() ?? runtime.now).toISOString();
  const id = event.id;
  const item = event.item.item;
  const historical = state.records.some(
    (entry) =>
      entry.kind === scope.kind &&
      entry.item === item &&
      entry.type === "handled" &&
      typeof entry.event_id === "number" &&
      entry.event_id > id
  );
  if (Date.parse(observedAt) - Date.parse(event.at) >= EVENT_MAX_AGE_MS) {
    checkWakeDeadline();
    await state.report({
      type: "event_unhandled",
      at: observedAt,
      key: `event_unhandled:${id}`,
      kind: scope.kind,
      item,
      message: `Dispatch event ${id} for ${item} arrived at ${event.at} and was still unhandled at ${observedAt}.`,
    });
  }
  const fields = {
    kind: scope.kind,
    item,
    project: event.item.project,
    revision: event.item.revision,
    mode,
    state: event.state,
    event_id: id,
    event_at: event.at,
    ...(event.closureRead && { closure_read: event.closureRead }),
    ...(historical && { historical_event: true }),
  };
  checkWakeDeadline();
  if (event.state === "waiting" && !historical) {
    await state.discover(scope, event.item, "event", id, observedAt);
  }
  checkWakeDeadline();
  const observedOwnerAnswer =
    event.state === "closed" && (await observeDispatchDecision(state, event, scope));
  if (
    !observedOwnerAnswer &&
    event.ownerAnswer !== undefined &&
    !state.records.some((entry) => entry.type === "owner_answer" && entry.event_id === id)
  ) {
    checkWakeDeadline();
    await state.append({
      ...fields,
      type: "owner_answer",
      owner_answer: event.ownerAnswer,
      previous_answer: event.previousAnswer,
    });
  }
  checkWakeDeadline();
  await state.append({ ...fields, type: "handled" });
}

export async function replayEvents(
  state: WakeState,
  readGap: () => void,
  prefetched?: PrefetchedEventPage
): Promise<number | null> {
  const { recorded, start, verified } = replayBoundary(state.records);
  let cursor = typeof recorded?.cursor === "number" ? checkedId(recorded.cursor) : null;
  const { runtime } = state;
  const dispatch = runtime.dispatch;
  if (!dispatch) return cursor;
  const scopes = new Map<string, WakeScope>();
  for (const scope of state.runtime.sources) {
    if (dispatchEventScope(scope)) scopes.set(scope.kind, scope);
  }
  if (scopes.size === 0) return cursor;
  const deadline = performance.now() + EVENT_REPLAY_BUDGET_MS;
  let observing: number | undefined;
  let pending = false;
  const saveCursor = async () => {
    if (cursor === null || lastOf(state.records, "cursor")?.cursor === cursor) return;
    checkWakeDeadline();
    await state.append({ kind: "proxy", type: "cursor", cursor, verified });
  };
  try {
    if (cursor === null) {
      if (!start) throw new Error("Dispatch event replay has no recorded start boundary");
      cursor = checkedId(start.event_cursor);
      await initializeDispatchCursor(state);
    }
    replay: for await (const page of eventPages(dispatch, cursor, deadline, readGap, prefetched)) {
      for (const row of page) {
        checkWakeDeadline();
        if (performance.now() >= deadline) break replay;
        const { id } = row;
        const kind = routedKind(row);
        const scope = kind ? scopes.get(kind) : undefined;
        observing = id;
        let event: SourceEvent | null | undefined;
        try {
          if (!state.handledEvents.has(id)) {
            if (row.decodeError) throw new Error(row.decodeError);
            if (scope && (!row.project || scope.mode(row.project) !== "off")) {
              event = await readEventBeforeDeadline(deadline, () => scope.fromEvent?.(row));
              if (event && event.id !== id)
                throw new Error(`Dispatch returned event ${event.id} for ${id}`);
            }
          }
        } catch (error) {
          if (error instanceof WakeDeadlineExceeded) throw error;
          pending = true;
          observing = undefined;
          await recordEventFailure(
            state,
            id,
            error instanceof Error ? error.message : String(error)
          );
          if (error === EVENT_REPLAY_TIMEOUT) break replay;
          continue;
        }
        if (event && scope) await recordEvent(state, event, scope);
        if (!pending) cursor = id;
        observing = undefined;
      }
      if (page.length === dispatch.pageSize) await saveCursor();
    }
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    const cause = error instanceof Error ? error.message : String(error);
    if (observing !== undefined) {
      await recordEventFailure(state, observing, cause);
    } else {
      state.sourceFailures.add({
        at: (runtime.clock?.() ?? runtime.now).toISOString(),
        cause,
        read: `The Dispatch event log after ${cursor ?? "startup"}`,
      });
    }
  }
  await saveCursor();
  return cursor;
}
