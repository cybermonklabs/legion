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
  const asks = new Map<string, { session: string; tokenId: string; eventId: number }[]>();
  for (const row of records) {
    if (
      row.type !== "confirmed" ||
      (row.kind !== "questions" && row.kind !== "approvals") ||
      effectiveMode(config, records, row.kind, row.project) === "off"
    )
      continue;
    const id = /\/ask\/([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$/i.exec(row.item ?? "")?.[1];
    if (!id) continue;
    if (
      typeof row.judge_session !== "string" ||
      !row.judge_session ||
      typeof row.token_id !== "string" ||
      !row.token_id ||
      typeof row.source_event_id !== "number" ||
      !Number.isSafeInteger(row.source_event_id) ||
      row.source_event_id <= 0
    )
      return;
    const senders = asks.get(id) ?? [];
    senders.push({
      session: row.judge_session,
      tokenId: row.token_id,
      eventId: row.source_event_id,
    });
    asks.set(id, senders);
  }
  const readOwner = (path: string) => read(config, path);
  const counts = { agreements: 0, disagreements: 0 };
  for (const [id, proxySenders] of asks) {
    const entries = await readDispatchAskFeedback(
      readOwner,
      { owner: config.owner.email, proxySenders },
      [id]
    );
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
  }
  return counts;
}
