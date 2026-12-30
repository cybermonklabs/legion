import type { EventIndexRow, SourceItem } from "../kinds/registry.ts";
import { observeDispatchDecision } from "./wake-hooks.ts";
import { lastOf, type WakeScope, type WakeState } from "./wake-state.ts";

export const DISPATCH_KINDS = ["approvals", "questions"] as const;
const EVENT_MAX_AGE_MS = 15 * 60_000;
const EVENT_REPLAY_BUDGET_MS = 90_000;
const EVENT_REPLAY_TIMEOUT = "Dispatch event replay reached its time limit";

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

async function readBeforeDeadline<T>(deadline: number, read: () => T | Promise<T>): Promise<T> {
  const remaining = Math.ceil(deadline - performance.now());
  if (remaining <= 0) throw new Error(EVENT_REPLAY_TIMEOUT);
  const timeout = Promise.withResolvers<never>();
  const timer = setTimeout(() => timeout.reject(new Error(EVENT_REPLAY_TIMEOUT)), remaining);
  try {
    return await Promise.race([read(), timeout.promise]);
  } finally {
    clearTimeout(timer);
  }
}

async function* eventPages(
  state: WakeState,
  dispatch: NonNullable<WakeState["runtime"]["dispatch"]>,
  initial: number,
  deadline: number,
  verified: boolean,
  markGap: () => void
) {
  let after = initial;
  while (performance.now() < deadline) {
    const page = await readBeforeDeadline(deadline, () => dispatch.events(after));
    let previous = after;
    for (const { id } of page) {
      if (id > previous + 1) {
        markGap();
        break;
      }
      previous = Math.max(previous, id);
    }
    for (const row of page) {
      if (performance.now() >= deadline) return;
      yield row;
    }
    if (dispatch.pageSize === undefined || page.length < dispatch.pageSize) return;
    const tail = checkedId(page.at(-1)?.id);
    if (tail <= after) throw new Error("Dispatch's event page did not advance its cursor");
    await state.append({ kind: "proxy", type: "cursor", cursor: tail, verified });
    after = tail;
  }
}

export async function replayEvents(
  state: WakeState,
  readGap: () => void,
  firstSeen: (kind: string, item: SourceItem, at: string) => string
): Promise<number | null> {
  const recorded = lastOf(state.records, "cursor");
  let cursor = typeof recorded?.cursor === "number" ? checkedId(recorded.cursor) : null;
  const { runtime } = state;
  const dispatch = runtime.dispatch;
  if (!dispatch) return cursor;
  const scopes = new Map<string, WakeScope>();
  for (const scope of state.runtime.sources) {
    if (scope.fromEvent && DISPATCH_KINDS.some((kind) => kind === scope.kind))
      scopes.set(scope.kind, scope);
  }
  if (scopes.size === 0) return cursor;
  const start = state.records.find(
    ({ kind, type, event_cursor }) =>
      kind === "proxy" && type === "start" && typeof event_cursor === "number"
  );
  const firstDispatchStart = state.records.find(
    ({ kind, type, dispatch_events_off }) =>
      kind === "proxy" && type === "start" && dispatch_events_off !== true
  );
  const verified =
    typeof recorded?.verified === "boolean"
      ? recorded.verified
      : start !== undefined && start === firstDispatchStart;
  const deadline = performance.now() + EVENT_REPLAY_BUDGET_MS;
  let observing: EventIndexRow | undefined;
  try {
    if (cursor === null) {
      if (!start) throw new Error("Dispatch event replay has no recorded start boundary");
      const boundary = checkedId(start.event_cursor);
      await state.append({ kind: "proxy", type: "cursor", cursor: boundary, verified });
      cursor = boundary;
    }
    const events = eventPages(state, dispatch, cursor, deadline, verified, readGap);
    for await (const row of events) {
      const id = checkedId(row.id);
      if (id <= cursor) continue;
      observing = row;
      const kind = routedKind(row);
      const scope = kind && scopes.get(kind);
      if (
        scope &&
        !state.handledEvents.has(id) &&
        (!row.project || scope.mode(row.project) !== "off")
      ) {
        const event = await readBeforeDeadline(deadline, () => scope.fromEvent?.(row));
        const observedAt = (runtime.clock?.() ?? runtime.now).toISOString();
        const mode = event && scope.mode(event.item.project);
        if (event && mode && mode !== "off") {
          if (event.id !== id) throw new Error(`Dispatch returned event ${event.id} for ${id}`);
          const eventAge = Date.parse(observedAt) - Date.parse(event.at);
          if (eventAge >= EVENT_MAX_AGE_MS) {
            await state.report({
              type: "event_unhandled",
              at: observedAt,
              key: `event_unhandled:${id}`,
              kind: scope.kind,
              item: event.item.item,
              message: `Dispatch event ${id} for ${event.item.item} arrived at ${event.at} and was still unhandled at ${observedAt}.`,
            });
          }
          const fields = {
            kind: scope.kind,
            item: event.item.item,
            project: event.item.project,
            revision: event.item.revision,
            mode,
            state: event.state,
            event_id: id,
            event_at: event.at,
            ...(event.closureRead && { closure_read: event.closureRead }),
          };
          if (event.state === "waiting") {
            const firstAt = firstSeen(scope.kind, event.item, observedAt);
            await state.discover(scope, event.item, "event", id, firstAt);
          }
          const observedOwnerAnswer =
            event.state === "closed" && (await observeDispatchDecision(state, event, scope));
          if (
            !observedOwnerAnswer &&
            event.ownerAnswer !== undefined &&
            !state.records.some((entry) => entry.type === "owner_answer" && entry.event_id === id)
          ) {
            await state.append({
              ...fields,
              type: "owner_answer",
              owner_answer: event.ownerAnswer,
              previous_answer: event.previousAnswer,
            });
          }
          await state.append({ ...fields, type: "handled" });
        }
      }
      cursor = id;
      observing = undefined;
    }
  } catch (error) {
    const detail = error instanceof Error ? error.message : String(error);
    const failedAt = runtime.clock?.() ?? runtime.now;
    const first =
      observing &&
      state.records.find(
        (entry) => entry.type === "event_wait" && entry.event_id === observing?.id
      );
    if (observing && !first) {
      await state.append({ kind: "proxy", type: "event_wait", event_id: observing.id });
    } else if (first && failedAt.getTime() - Date.parse(first.at) >= EVENT_MAX_AGE_MS) {
      await state.report({
        type: "event_unhandled",
        at: failedAt.toISOString(),
        key: `event_unhandled:${first.event_id}`,
        message: `Dispatch event ${first.event_id} remains unhandled after its first read at ${first.at}: ${detail}`,
      });
    }
    state.sourceFailures.add({
      at: failedAt.toISOString(),
      cause: detail,
      read: `The Dispatch event log after ${cursor ?? "startup"}`,
    });
  }
  if (cursor !== null && lastOf(state.records, "cursor")?.cursor !== cursor) {
    await state.append({ kind: "proxy", type: "cursor", cursor, verified });
  }
  return cursor;
}
