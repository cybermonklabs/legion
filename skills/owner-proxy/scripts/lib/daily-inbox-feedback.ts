import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { ownerDispatchRepairSender } from "./daily-answer-feedback.ts";
import { type FeedbackCounts, inDailyWindow } from "./daily-report.ts";
import { isDispatchEventId } from "./dispatch-answer-receipt.ts";
import {
  type DispatchAgreement,
  type DispatchDisagreement,
  readDispatchAskFeedback,
} from "./dispatch-feedback.ts";
import { feedbackActor, readAct } from "./dispatch-feedback-act.ts";
import { type JsonObject, object, readOffsetRows } from "./dispatch-feedback-read.ts";
import type { ProxyEntry } from "./entry.ts";
import { field } from "./json.ts";

export interface DailyFeedbackCounts extends FeedbackCounts {
  feedbackEventIds?: number[];
  feedbackRetryFrom?: Record<string, string>;
}

export async function dailyFeedbackCounts(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  from: Date,
  to: Date,
  read: DispatchRead = readAsDispatchOwner,
  savedFeedbackEventIds: readonly number[] = [],
  retryFrom: Readonly<Record<string, string>> = {}
): Promise<DailyFeedbackCounts> {
  const byId = new Map(records.map((row) => [row.id, row]));
  let unattributed = 0;
  const asks = new Map<string, { session: string; tokenId: string; eventId: number }[]>();
  const counted = new Set(savedFeedbackEventIds);
  for (const row of records) {
    if (
      row.type === "daily_report" &&
      (row.state === "posting" || row.state === "sent" || row.state === "local") &&
      Array.isArray(row.feedback_event_ids)
    ) {
      for (const id of row.feedback_event_ids) {
        if (isDispatchEventId(id)) counted.add(id);
      }
    }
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
  const histories = new Map<string, JsonObject[]>();
  const counts = { agreements: 0, disagreements: 0 };
  const feedbackEventIds: number[] = [];
  const lateFeedback: NonNullable<FeedbackCounts["lateFeedback"]>[number][] = [];
  const feedbackRetryFrom = { ...retryFrom };
  const unreadableAskIds: string[] = [];
  const fromTime = from.getTime();
  for (const [id, proxySenders] of asks) {
    const retryStart = retryFrom[id];
    const earlierRetry =
      retryStart !== undefined && Date.parse(retryStart) <= fromTime ? retryStart : undefined;
    const windowStart = earlierRetry === undefined ? from : new Date(earlierRetry);
    let entries: (DispatchAgreement | DispatchDisagreement)[];
    try {
      const verifiedSenders: typeof proxySenders = [];
      const originals: JsonObject[] = [];
      for (const sender of proxySenders) {
        const { session, tokenId, eventId } = sender;
        const key = JSON.stringify([session, tokenId]);
        let history = histories.get(key);
        if (!history) {
          history = await readOffsetRows(
            readOwner,
            "/api/v2/me/answers",
            { session, token_id: tokenId },
            "items"
          );
          histories.set(key, history);
        }
        const original = history.find((row) => {
          if (row.kind !== "answer" || row.ask_id !== id || row.event_id !== eventId) return false;
          const answer = object(row.answer, "proxy answer");
          return (
            feedbackActor(
              answer.user,
              readAct(answer.act),
              { owner: config.owner.email, proxySenders: [sender] },
              { eventId }
            ) === "proxy"
          );
        });
        if (!original) continue;
        originals.push(original);
        verifiedSenders.push(sender);
      }
      if (originals.length === 0) continue;
      entries = await readDispatchAskFeedback(
        readOwner,
        { owner: config.owner.email, proxySenders: verifiedSenders },
        [id],
        originals
      );
    } catch {
      unreadableAskIds.push(id);
      feedbackRetryFrom[id] = earlierRetry ?? from.toISOString();
      continue;
    }
    delete feedbackRetryFrom[id];
    for (const row of entries) {
      const event = row.kind === "agreement" ? row.originalAnswerEventId : row.changedAnswerEventId;
      if (
        row.actor !== "owner" ||
        row.original.actor !== "proxy" ||
        !inDailyWindow(row.at, windowStart, to) ||
        counted.has(event)
      ) {
        continue;
      }
      counted.add(event);
      feedbackEventIds.push(event);
      if (row.kind === "agreement") counts.agreements++;
      else counts.disagreements++;
      if (Date.parse(row.at) < fromTime) lateFeedback.push({ kind: row.kind, at: row.at });
    }
  }
  return {
    ...counts,
    ...(feedbackEventIds.length > 0 && { feedbackEventIds }),
    ...(Object.keys(feedbackRetryFrom).length > 0 && { feedbackRetryFrom }),
    ...(lateFeedback.length > 0 && { lateFeedback }),
    ...(unreadableAskIds.length > 0 && {
      unreadableAskIds,
      readableAskCount: asks.size - unreadableAskIds.length,
    }),
    ...(unattributed > 0 && { unattributed }),
  };
}
