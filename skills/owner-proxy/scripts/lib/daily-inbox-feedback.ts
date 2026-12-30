import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { type FeedbackCounts, inDailyWindow } from "./daily-report.ts";
import { readDispatchAskFeedback } from "./dispatch-feedback.ts";
import type { ProxyEntry } from "./entry.ts";
import { field } from "./json.ts";

export async function dailyFeedbackCounts(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  from: Date,
  to: Date,
  read: DispatchRead = readAsDispatchOwner
): Promise<FeedbackCounts | undefined> {
  const ownerRepairAttempts = new Map<string, ProxyEntry>();
  for (const row of records) {
    if (
      row.type === "review_repair_attempt" &&
      row.stage === "repair" &&
      typeof row.repair_of === "string" &&
      typeof row.correction_id === "string" &&
      field(row.write_request, "source") === "dispatch" &&
      field(row.write_request, "authority") === "owner"
    )
      ownerRepairAttempts.set(row.id, row);
  }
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
    if (!id) continue;
    if (repaired) {
      const attempt =
        typeof row.attempt_id === "string" ? ownerRepairAttempts.get(row.attempt_id) : undefined;
      if (
        !attempt ||
        attempt.repair_of !== row.repair_of ||
        attempt.correction_id !== row.correction_id ||
        attempt.item !== row.item ||
        attempt.kind !== row.kind ||
        attempt.project !== row.project ||
        attempt.session !== row.judge_session
      )
        continue;
    }
    const eventId = repaired ? field(row.receipt, "source_event_id") : row.source_event_id;
    if (
      typeof row.judge_session !== "string" ||
      !row.judge_session ||
      typeof row.token_id !== "string" ||
      !row.token_id ||
      typeof eventId !== "number" ||
      !Number.isSafeInteger(eventId) ||
      eventId <= 0
    ) {
      if (repaired) continue;
      return;
    }
    const senders = asks.get(id) ?? [];
    senders.push({
      session: row.judge_session,
      tokenId: row.token_id,
      eventId,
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
