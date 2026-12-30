import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { ownerDispatchRepairSender } from "./daily-answer-feedback.ts";
import { type FeedbackCounts, inDailyWindow } from "./daily-report.ts";
import { isDispatchEventId } from "./dispatch-answer-receipt.ts";
import { readDispatchAskFeedback } from "./dispatch-feedback.ts";
import type { ProxyEntry } from "./entry.ts";
import { field } from "./json.ts";

export async function dailyFeedbackCounts(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  from: Date,
  to: Date,
  read: DispatchRead = readAsDispatchOwner
): Promise<FeedbackCounts> {
  const byId = new Map(records.map((row) => [row.id, row]));
  let unattributed = 0;
  const asks = new Map<string, { session: string; tokenId: string; eventId: number }[]>();
  for (const row of records) {
    const repaired = row.type === "review_repair_attempt" && row.stage === "repaired";
    if (
      (row.type !== "confirmed" && !repaired) ||
      (row.kind !== "questions" && row.kind !== "approvals") ||
      effectiveMode(config, records, row.kind, row.project) === "off"
    )
      continue;
    const id = /\/ask\/([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$/i.exec(row.item ?? "")?.[1];
    const eventId = repaired ? field(row.receipt, "source_event_id") : row.source_event_id;
    const sender = repaired
      ? ownerDispatchRepairSender(
          row,
          typeof row.attempt_id === "string" ? byId.get(row.attempt_id) : undefined
        )
      : { session: row.judge_session, tokenId: row.token_id };
    if (
      !id ||
      typeof sender?.session !== "string" ||
      !sender.session ||
      typeof sender.tokenId !== "string" ||
      !sender.tokenId ||
      !isDispatchEventId(eventId)
    ) {
      if (!repaired) unattributed++;
      continue;
    }
    const senders = asks.get(id) ?? [];
    senders.push({ session: sender.session, tokenId: sender.tokenId, eventId });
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
  return { ...counts, ...(unattributed > 0 && { unattributed }) };
}
