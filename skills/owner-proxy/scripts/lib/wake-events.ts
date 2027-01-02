import type { DispatchEventIndexRow } from "../kinds/dispatch/source.ts";
import { REQUEST_TIMEOUT_MS } from "../kinds/dispatch/transport.ts";
import type { EventIndexRow, SourceEvent } from "../kinds/registry.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";
import { recordEvent, recordEventFailure } from "./wake-event-records.ts";
import {
  dispatchEventScope,
  initializeDispatchCursor,
  type PrefetchedEventPage,
  readEventBeforeDeadline,
  replayBoundary,
} from "./wake-event-start.ts";
import { lastOf, type WakeScope, type WakeState } from "./wake-state.ts";

export { DISPATCH_KINDS } from "./wake-event-start.ts";

const EVENT_REPLAY_BUDGET_MS = 90_000;
const EVENT_DETAIL_BATCH_SIZE = 4;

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

type EventDetail =
  | { scope: WakeScope; event: SourceEvent | null | undefined }
  | { error: unknown }
  | null;

async function readDetail(
  state: WakeState,
  scopes: ReadonlyMap<string, WakeScope>,
  row: DispatchEventIndexRow,
  deadline: number
): Promise<EventDetail> {
  try {
    if (state.handledEvents.has(row.id)) return null;
    const kind = routedKind(row);
    const scope = kind ? scopes.get(kind) : undefined;
    const project = row.project;
    if (
      (kind && !scope) ||
      (project &&
        (scope
          ? scope.mode(project) === "off"
          : [...scopes.values()].every((candidate) => candidate.mode(project) === "off")))
    )
      return null;
    if (row.decodeError) throw new Error(row.decodeError);
    if (!scope) return null;
    const event = await readEventBeforeDeadline(deadline, () => scope.fromEvent?.(row));
    if (event && event.id !== row.id) {
      throw new Error(`Dispatch returned event ${event.id} for ${row.id}`);
    }
    return { scope, event };
  } catch (error) {
    return { error };
  }
}

export async function replayEvents(
  state: WakeState,
  readGap: () => void,
  prefetched?: PrefetchedEventPage
): Promise<number | null> {
  const { recorded, start, verified, progress } = replayBoundary(state.records);
  let cursor = typeof recorded?.cursor === "number" ? checkedId(recorded.cursor) : null;
  const { runtime } = state;
  const dispatch = runtime.dispatch;
  if (!dispatch) return cursor;
  const scopes = new Map(
    runtime.sources.filter(dispatchEventScope).map((scope) => [scope.kind, scope] as const)
  );
  if (scopes.size === 0) return cursor;
  const deadline = performance.now() + EVENT_REPLAY_BUDGET_MS;
  let after = progress?.after ?? cursor ?? 0;
  const pending = new Set(progress?.pending);
  let retryAfter = progress?.retryAfter ?? 0;
  const ids = [...pending].sort((a, b) => a - b);
  const retryId = ids.find((id) => id > retryAfter) ?? ids[0];
  const sharedPage = retryId !== undefined && dispatch.pageSize === undefined;
  let retry: Promise<EventDetail> | undefined;

  const apply = async (id: number, detail: EventDetail) => {
    try {
      checkWakeDeadline();
      if (detail && "error" in detail) throw detail.error;
      if (detail?.event) await recordEvent(state, detail.event, detail.scope);
      pending.delete(id);
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      pending.add(id);
      await recordEventFailure(state, id, error instanceof Error ? error.message : String(error));
    }
    if (id === retryId) retryAfter = id;
    after = Math.max(after, id);
    if (pending.size === 0) cursor = after;
  };
  const saveCursor = async () => {
    if (cursor === null) return;
    const saved = lastOf(state.records, "cursor");
    const scanAfter = pending.size ? after : undefined;
    const pendingEvents = pending.size ? [...pending] : undefined;
    const lastRetry = pending.size && retryAfter > 0 ? retryAfter : undefined;
    if (
      saved?.cursor === cursor &&
      saved.scan_after === scanAfter &&
      saved.retry_after === lastRetry &&
      JSON.stringify(saved.pending_events) === JSON.stringify(pendingEvents)
    ) {
      return;
    }
    checkWakeDeadline();
    await state.append({
      kind: "proxy",
      type: "cursor",
      cursor,
      verified,
      ...(scanAfter !== undefined && { scan_after: scanAfter, pending_events: pendingEvents }),
      ...(lastRetry !== undefined && { retry_after: lastRetry }),
    });
  };
  try {
    if (cursor === null) {
      if (!start) throw new Error("Dispatch event replay has no recorded start boundary");
      after = cursor = checkedId(start.event_cursor);
      await initializeDispatchCursor(state);
    }
    if (retryId !== undefined && !sharedPage) {
      retry = readEventBeforeDeadline(deadline, () => dispatch.events(retryId - 1)).then(
        ([row]): EventDetail | Promise<EventDetail> =>
          row?.id === retryId
            ? readDetail(state, scopes, row, performance.now() + EVENT_REPLAY_BUDGET_MS)
            : { error: new Error(`Dispatch did not return pending event ${retryId}`) },
        (error: unknown): EventDetail => ({ error })
      );
    }
    const initial = sharedPage ? retryId - 1 : after;
    let startedBatch = false;
    replay: for await (const page of eventPages(dispatch, initial, deadline, readGap, prefetched)) {
      const rows = page.filter(({ id }) => id > after || (sharedPage && id === retryId));
      if (sharedPage && !rows.some(({ id }) => id === retryId)) {
        await apply(retryId, {
          error: new Error(`Dispatch did not return pending event ${retryId}`),
        });
      }
      for (let index = 0; index < rows.length; index += EVENT_DETAIL_BATCH_SIZE) {
        checkWakeDeadline();
        const remaining = deadline - performance.now();
        if (remaining <= 0 || (startedBatch && remaining < REQUEST_TIMEOUT_MS)) break replay;
        startedBatch = true;
        const batch = rows.slice(index, index + EVENT_DETAIL_BATCH_SIZE);
        const details = await Promise.all(
          batch.map(
            async (row) => [row.id, await readDetail(state, scopes, row, deadline)] as const
          )
        );
        for (const [id, detail] of details) await apply(id, detail);
      }
      if (page.length === dispatch.pageSize) await saveCursor();
    }
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    state.sourceFailures.add({
      at: (runtime.clock?.() ?? runtime.now).toISOString(),
      cause: error instanceof Error ? error.message : String(error),
      read: `The Dispatch event log after ${after}`,
    });
  }
  if (retryId !== undefined && retry) {
    await saveCursor();
    await apply(retryId, await retry);
  }
  await saveCursor();
  return cursor;
}
