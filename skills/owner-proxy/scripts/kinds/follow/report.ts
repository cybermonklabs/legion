import type { ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { followDurationKey } from "./steps.ts";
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
  const measured = new Set<string>();
  const ordered = [...entries].sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  for (const entry of ordered) {
    if (entry.type !== "followed" || !entry.item || !entry.follow) continue;
    const { decision, since, step } = entry.follow as FollowDue;
    if (step === "merge") continue;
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
      typeof entry.evidence === "string"
    ) {
      const key = JSON.stringify([entry.kind, entry.item, decision.receipt, step]);
      if (measured.has(key)) continue;
      measured.add(key);
      if (!inWindow(entry.at)) continue;
      const interval = since === decision.at ? decision.interval : undefined;
      elapsed.push({
        item: entry.item,
        kind: entry.kind,
        step,
        started_at: since,
        completed_at: entry.completed_at,
        duration_ms: entry.duration_ms,
        ...(entry.completion_observed === true
          ? { duration_bounds_ms: { lower: 0, upper: entry.duration_ms } }
          : interval && {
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

export function followDueProposal(
  entries: readonly ProxyEntry[],
  from: string,
  to: string,
  configured: ProxyConfig["due"]
) {
  const { elapsed, stalled } = followReport(
    entries.filter((entry) => entry.mode === "shadow"),
    from,
    to
  );
  const minute = 60_000;
  return Object.entries(configured).map(([key, configured_ms]) => {
    const steps = elapsed.filter((entry) => followDurationKey(entry.step) === key);
    const second_stalls = stalled.filter((entry) => followDurationKey(entry.step) === key).length;
    const longest_upper_ms = steps.length
      ? Math.max(...steps.map((entry) => entry.duration_bounds_ms?.upper ?? entry.duration_ms))
      : null;
    const proposed_ms =
      longest_upper_ms === null
        ? null
        : Math.max(
            Math.max(1, Math.ceil(longest_upper_ms / minute)) * minute,
            second_stalls ? configured_ms : 0
          );
    return {
      key,
      configured_ms,
      completed_steps: steps.length,
      second_stalls,
      longest_upper_ms,
      proposed_ms,
    };
  });
}
