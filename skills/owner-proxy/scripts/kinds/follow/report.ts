import type { ProxyEntry } from "../../lib/entry.ts";
import type { FollowCause, FollowDue, FollowStep } from "./types.ts";

export function followReport(entries: readonly ProxyEntry[], from: string, to: string) {
  const start = Date.parse(from);
  const end = Date.parse(to);
  const inWindow = (time: string) => start <= Date.parse(time) && Date.parse(time) < end;
  const stalled = new Map<
    string,
    { item: string; kind: string; step: FollowStep; stalls: number; cause: FollowCause }
  >();
  const elapsed = [];
  for (const entry of entries) {
    if (entry.type !== "followed" || !entry.item || !entry.follow) continue;
    const { decision, since, step } = entry.follow as FollowDue;
    if (entry.stalls === 2 && entry.cause && inWindow(entry.at)) {
      stalled.set(entry.item, {
        item: entry.item,
        kind: entry.kind,
        step,
        stalls: entry.stalls,
        cause: entry.cause as FollowCause,
      });
    }
    if (
      typeof entry.completed_at === "string" &&
      typeof entry.duration_ms === "number" &&
      typeof entry.evidence === "string" &&
      inWindow(entry.completed_at)
    ) {
      const interval = since === decision.at ? decision.interval : undefined;
      elapsed.push({
        item: entry.item,
        kind: entry.kind,
        step,
        started_at: since,
        completed_at: entry.completed_at,
        duration_ms: entry.duration_ms,
        ...(interval && {
          duration_bounds_ms: {
            lower: Math.max(0, Date.parse(entry.completed_at) - Date.parse(interval.upper)),
            upper: entry.duration_ms,
          },
        }),
        evidence: entry.evidence,
      });
    }
  }
  return { stalled: [...stalled.values()], elapsed };
}
