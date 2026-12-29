import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { type FeedbackCounts, inDailyWindow } from "./daily-report.ts";
import { readDispatchAskFeedback } from "./dispatch-feedback.ts";
import type { ProxyEntry } from "./entry.ts";

export async function dailyFeedbackCounts(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  from: Date,
  to: Date,
  read: DispatchRead = readAsDispatchOwner
): Promise<FeedbackCounts | undefined> {
  const sessions = new Set<string>();
  const asks = new Set<string>();
  for (const row of records) {
    if (
      row.type !== "confirmed" ||
      (row.kind !== "questions" && row.kind !== "approvals") ||
      typeof row.judge_session !== "string" ||
      effectiveMode(config, records, row.kind, row.project) === "off"
    )
      continue;
    const id = /\/ask\/([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$/i.exec(row.item ?? "")?.[1];
    if (!id) continue;
    asks.add(id);
    sessions.add(row.judge_session);
  }
  if (!asks.size) return;
  const entries = await readDispatchAskFeedback(
    (path) => read(config, path),
    { proxy: { sessionIds: [...sessions] } },
    [...asks]
  );
  const counts = { agreements: 0, disagreements: 0 };
  for (const row of entries) {
    if (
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
