import type { SourceResult, SourceScope } from "../registry.ts";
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
    const rows = fallback
      ? await fallback.request(
          read,
          scope.config,
          "/api/v1/inbox?assignee=me",
          shadowFilters(scope, kind)
        )
      : await read(scope.config, `/api/v1/inbox?${query}`);
    if (object(rows)?.status === "none_waiting")
      return { ok: true, count: 0, items: [], emptyConfirmed: true };
    if (!Array.isArray(rows)) throw new Error("Dispatch Inbox did not return a list");
    const claims = kind === "question" ? await scope.claimedGraphAsks?.() : undefined;
    const items = rows.flatMap((value) => {
      const row = object(value);
      if (fallback && row?.kind !== kind) return [];
      const item = askItem(row, kind);
      if (!inProjectScope(scope, item.project)) {
        if (fallback) return [];
        throw new Error("Dispatch Inbox returned an item outside the project scope");
      }
      if (fallback && row) {
        const waiting = waitingOnOwner(row, scope.config);
        if (waiting === null)
          throw new Error("Dispatch v1 Inbox did not show the ask's owner and turn");
        if (!waiting || row.state !== "open") return [];
      }
      return claims?.has(text(row?.id) ?? "") ? [] : [item];
    });
    if (rows.length > 0 && items.length === 0)
      return { ok: true, count: 0, items, emptyConfirmed: true };
    return { ok: true, count: items.length, items };
  } catch (error) {
    return { ok: false, error: error instanceof Error ? error.message : String(error) };
  }
}
