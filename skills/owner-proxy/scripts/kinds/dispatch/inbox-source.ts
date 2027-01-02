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
  const items: SourceItem[] = [];
  try {
    const claims = kind === "question" ? await scope.claimedGraphAsks?.() : undefined;
    let sourceObservedAt: string | undefined;
    await listWaitingAsks(
      async (path, asOf) => {
        sourceObservedAt = undefined;
        const body = await readOwner(scope.config, path, asOf, (at) => {
          sourceObservedAt = at;
        });
        return { body, headers: new Headers() };
      },
      { waitingOn: "me", kind, project: scope.projects },
      {
        decode(row): SourceItem | undefined {
          if (claims?.has(row.id)) return;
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
        async onPage(page, hasMore) {
          checkWakeDeadline();
          const verified = page.items.filter((item): item is SourceItem => item !== undefined);
          if (sourceObservedAt !== undefined) {
            for (const item of verified) item.source_observed_at = sourceObservedAt;
          }
          if (hasMore && verified.length > 0) await scope.checkpointPage?.(verified);
          items.push(...verified);
        },
      }
    );
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    errors.add(error instanceof Error ? error.message : String(error));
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
}
