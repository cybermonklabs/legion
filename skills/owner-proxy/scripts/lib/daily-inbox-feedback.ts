import { readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { type FeedbackCounts, inDailyWindow } from "./daily-report.ts";
import { readDispatchFeedback } from "./dispatch-feedback.ts";
import type { ProxyEntry } from "./entry.ts";

export async function dailyFeedbackCounts(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  from: Date,
  to: Date
): Promise<FeedbackCounts | undefined> {
  const scopes = [undefined, ...Object.keys(config.projects)];
  if (
    scopes.some(
      (project) =>
        effectiveMode(config, records, "questions", project) === "off" ||
        effectiveMode(config, records, "approvals", project) === "off"
    )
  )
    return;
  const sessions = new Set<string>();
  for (const row of records) {
    if (
      row.type === "confirmed" &&
      (row.kind === "questions" || row.kind === "approvals") &&
      typeof row.judge_session === "string"
    )
      sessions.add(row.judge_session);
  }
  if (!sessions.size) return;
  const entries = await readDispatchFeedback((path) => readAsDispatchOwner(config, path), {
    proxy: { sessionIds: [...sessions] },
  });
  const counts = { agreements: 0, disagreements: 0 };
  for (const row of entries) {
    if (
      (row.kind === "agreement" || row.kind === "disagreement") &&
      row.actor === "owner" &&
      row.original.actor === "proxy" &&
      inDailyWindow(row.at, from, to)
    ) {
      if (row.kind === "agreement") counts.agreements++;
      else counts.disagreements++;
    }
  }
  return counts;
}
