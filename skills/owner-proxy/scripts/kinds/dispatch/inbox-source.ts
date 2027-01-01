import { checkWakeDeadline, WakeDeadlineExceeded } from "../../lib/wake-deadline.ts";
import type { SourceItem, SourceResult, SourceScope } from "../registry.ts";
import { shadowFilters, waitingOnOwner } from "./shadow-compat.ts";
import { askItem, inProjectScope, object, scopedAskQuery, text, type WireKind } from "./shape.ts";
import type { DispatchRead } from "./transport.ts";

export async function readDispatchInbox(
  read: DispatchRead,
  scope: SourceScope,
  kind: WireKind,
  keysOnly: boolean
): Promise<SourceResult> {
  if (scope.projects?.length === 0) return { ok: true, count: 0, items: [] };
  const query = scopedAskQuery(scope, kind, true);
  if (keysOnly) query.set("view", "keys");
  query.set("confirm_empty", "true");
  try {
    const fallback = scope.dispatchFallback;
    const route = `/api/v1/inbox?${query}`;
    let sourceObservedAt: string | undefined;
    const readWithTime: DispatchRead = (config, path, cut) =>
      read(config, path, cut, (at) => {
        sourceObservedAt = at;
      });
    checkWakeDeadline();
    const rows = fallback
      ? await fallback.request(
          readWithTime,
          scope.config,
          route,
          shadowFilters(scope, kind),
          undefined,
          scope
        )
      : await readWithTime(scope.config, route);
    checkWakeDeadline();
    if (object(rows)?.status === "none_waiting")
      return { ok: true, count: 0, items: [], emptyConfirmed: true };
    if (!Array.isArray(rows)) throw new Error("Dispatch Inbox did not return a list");
    const claims = kind === "question" ? await scope.claimedGraphAsks?.() : undefined;
    checkWakeDeadline();
    const items: SourceItem[] = [];
    const errors = new Set<string>();
    for (const value of rows) {
      try {
        const row = object(value);
        if (fallback && (row?.kind === "approval" || row?.kind === "question") && row.kind !== kind)
          continue;
        const item = askItem(row, kind);
        if (sourceObservedAt !== undefined) item.source_observed_at = sourceObservedAt;
        if (!inProjectScope(scope, item.project)) {
          throw new Error("Dispatch Inbox returned an item outside the project scope");
        }
        const projected =
          keysOnly && Number.isSafeInteger(row?.revision) && !Object.hasOwn(row ?? {}, "state");
        if (fallback && row && !projected) {
          const waiting = waitingOnOwner(row, scope.config);
          if (waiting === null)
            throw new Error("Dispatch v1 Inbox did not show the ask's owner and turn");
          if (!waiting || row.state !== "open") continue;
        }
        if (!claims?.has(text(row?.id) ?? "")) items.push(item);
      } catch (error) {
        errors.add(error instanceof Error ? error.message : String(error));
      }
    }
    if (errors.size > 0) {
      const details = [...errors].join(", ");
      return items.length === 0
        ? { ok: false, error: details }
        : { ok: true, count: items.length, items, partialError: details };
    }
    if (rows.length > 0 && items.length === 0)
      return { ok: true, count: 0, items, emptyConfirmed: true };
    return { ok: true, count: items.length, items };
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    return { ok: false, error: error instanceof Error ? error.message : String(error) };
  }
}
