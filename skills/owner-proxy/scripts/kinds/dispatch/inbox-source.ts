import { listWaitingAsks } from "../../lib/dispatch-inbox.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "../../lib/wake-deadline.ts";
import type { SourceItem, SourceResult, SourceScope } from "../registry.ts";
import { askItem, type WireKind } from "./shape.ts";
import type { DispatchRead } from "./transport.ts";

export async function readDispatchInbox(
  readOwner: DispatchRead,
  scope: SourceScope,
  kind: WireKind
): Promise<SourceResult> {
  if (scope.projects?.length === 0) return { ok: true, count: 0, items: [] };
  const errors = new Set<string>();
  try {
    const claims = kind === "question" ? await scope.claimedGraphAsks?.() : undefined;
    const observations = new Map<string, string>();
    const population = await listWaitingAsks(
      async (path, asOf) => {
        const body = await readOwner(scope.config, path, asOf, (at) => observations.set(path, at));
        return { body, headers: new Headers() };
      },
      { waitingOn: "me", project: scope.projects },
      {
        decode(row): SourceItem | undefined {
          if (row.kind !== kind || claims?.has(row.id)) return;
          const item = askItem(row, kind, true);
          if (scope.projects && !scope.projects.includes(item.project)) {
            throw new Error("Dispatch Inbox returned an item outside the requested projects");
          }
          if (scope.excludeProjects?.includes(item.project) || scope.mode?.(item.project) === "off")
            return;
          return { ...item, last_reply_at: row.last_reply?.created_at ?? null };
        },
        onInvalidRow(error) {
          errors.add(error instanceof Error ? error.message : String(error));
        },
      }
    );
    const items: SourceItem[] = [];
    for (const page of population.pages) {
      checkWakeDeadline();
      const sourceObservedAt = observations.get(page.path);
      for (const item of page.items) {
        if (!item) continue;
        if (sourceObservedAt !== undefined) item.source_observed_at = sourceObservedAt;
        items.push(item);
      }
    }
    if (errors.size > 0) {
      const details = [...errors].join(", ");
      return items.length === 0
        ? { ok: false, error: details }
        : { ok: true, count: items.length, items, partialError: details };
    }
    return {
      ok: true,
      count: items.length,
      items,
      ...(items.length === 0 && { emptyConfirmed: true }),
    };
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    return { ok: false, error: error instanceof Error ? error.message : String(error) };
  }
}
