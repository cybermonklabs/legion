import type { ProxyConfig } from "./config.ts";
import {
  answerChanged,
  dispatchRepairAnswers,
  matchesConfirmedAnswer,
  matchesRepairAnswer,
  sameFeedbackItem,
  selectionLabels,
} from "./daily-answer-feedback.ts";
import type { ModeHoldAnswer } from "./daily-mode-holds.ts";
import { actTime } from "./daily-report.ts";
import {
  dailyCommentSource,
  type ReviewComment,
  reviewCommentTarget,
} from "./daily-review-comments.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import type { Ledger } from "./ledger.ts";
import { matchesLifecycleItem as sameItem } from "./ledger-order.ts";

export interface FeedbackInput {
  config: ProxyConfig;
  ledger: Ledger;
  now: Date;
  session: string;
  delivery: {
    readComments(document: string): Promise<ReviewComment[]>;
    readAsk(id: string): Promise<ModeHoldAnswer | undefined>;
  };
}

export async function recordDailyFeedback({
  config,
  ledger,
  now,
  session,
  delivery,
}: FeedbackInput) {
  const records = await ledger.readDays();
  const owner = config.owner.email.toLowerCase();
  const at = now.toISOString();
  const actor = `agent:${session}`;
  const processed = new Set(
    records.filter((entry) => entry.trigger === "correction").map((entry) => entry.answer_event_id)
  );
  const entryFor = (fields: Record<string, unknown>) => newEntry({ at, session, actor, ...fields });
  const appendBatch = async (entries: readonly ProxyEntry[]) => {
    const groups = new Map<string, ProxyEntry[]>();
    for (const entry of entries) {
      const first =
        entry.item && entry.arrived == null
          ? records.find((record) => sameItem(record, entry))
          : undefined;
      const day = (entry.arrived ?? first?.arrived ?? first?.at ?? entry.at).slice(0, 10);
      const group = groups.get(day);
      if (group) group.push(entry);
      else groups.set(day, [entry]);
    }
    for (const group of groups.values()) {
      const saved =
        group.length === 1 ? [await ledger.append(group[0])] : await ledger.appendBatch(group);
      for (const entry of saved) records.push(entry);
    }
  };

  const repairs = [...new Set(dispatchRepairAnswers(records).values())];
  const corrections: ProxyEntry[] = [];
  for (const entry of [...records]) {
    if (
      entry.type !== "owner_answer" ||
      entry.trigger ||
      !entry.item ||
      entry.event_id === undefined
    )
      continue;
    const answer = asObject(entry.owner_answer);
    const previous = asObject(entry.previous_answer);
    const id = String(entry.event_id);
    if (
      !answer ||
      !previous ||
      processed.has(id) ||
      typeof answer.user !== "string" ||
      answer.user.toLowerCase() !== owner ||
      answer.act != null ||
      typeof answer.at !== "string"
    )
      continue;
    const answerAt = answer.at;
    const answeredAt = Date.parse(answerAt);
    if (
      !Number.isFinite(answeredAt) ||
      answeredAt > now.getTime() ||
      !answerChanged(answer, previous)
    )
      continue;
    const repair = repairs.find(
      (candidate) =>
        sameFeedbackItem(candidate.original, entry) &&
        matchesRepairAnswer(candidate, previous, entry.event_id, answerAt, owner)
    );
    const act =
      repair?.original ??
      records.findLast(
        (record) =>
          record.type === "confirmed" &&
          sameFeedbackItem(record, entry) &&
          Date.parse(actTime(record)) < answeredAt &&
          matchesConfirmedAnswer(record, previous)
      );
    if (!act) continue;
    corrections.push(
      entryFor({
        type: "owner_answer",
        kind: act.kind,
        project: act.project,
        item: act.item,
        revision: act.revision,
        mode: act.mode,
        actor: `person:${owner}`,
        trigger: "correction",
        source: "dispatch",
        answer_event_id: id,
        answered_at: answerAt,
        corrects: repair?.checkpoint.id ?? act.id,
        answer: String(answer.text ?? selectionLabels(answer.selected)?.join(", ") ?? ""),
        previous_answer: previous,
        link: entry.item,
        feedback: "disagree",
        cost: 0,
      })
    );
    processed.add(id);
  }
  await appendBatch(corrections);

  const handledComments = new Set(
    records
      .filter((row) => row.type === "review_comment" || row.type === "owner_answer")
      .map((row) => row.answer_event_id)
  );
  const completedDocumentReceipts = new Set(
    records
      .filter((row) => row.type === "daily_review" && row.state === "sent")
      .map((row) => row.document_receipt_id)
  );
  let sourceError: unknown;
  for (const row of [...records]) {
    if (row.state === "document_sent" && completedDocumentReceipts.has(row.id)) continue;
    const source = dailyCommentSource(row);
    if (!source) continue;
    const askId = typeof row.ask_id === "string" ? row.ask_id : undefined;
    const expires =
      typeof row.expires_at === "string" && Date.parse(row.expires_at) <= now.getTime();
    const reviewId = typeof row.document_receipt_id === "string" ? row.document_receipt_id : row.id;
    let comments: ReviewComment[];
    try {
      comments = await delivery.readComments(source.link);
    } catch (error) {
      sourceError ??= error;
      continue;
    }
    const reviewed = new Set<string>();
    const reviewComments: ProxyEntry[] = [];
    for (const comment of comments) {
      const targetId = reviewCommentTarget(source, comment, owner);
      if (!targetId || Date.parse(comment.at) > now.getTime()) continue;
      const target = records.find((entry) => entry.id === targetId);
      if (
        !target ||
        (source.kind === "report" &&
          (target.type !== "confirmed" || Date.parse(comment.at) < Date.parse(target.at)))
      )
        continue;
      reviewed.add(target.id);
      if (handledComments.has(comment.id)) continue;
      reviewComments.push(
        entryFor({
          type: "review_comment",
          kind: target.kind,
          item: target.item,
          project: target.project,
          revision: target.revision,
          mode: target.mode,
          state: "final",
          entry_id: target.id,
          ...(source.kind === "review" ? { review_id: reviewId } : { report_id: row.id }),
          answer_event_id: comment.id,
          answered_at: comment.at,
          link: comment.link,
          block: comment.block,
          answer: comment.body,
        })
      );
      handledComments.add(comment.id);
    }
    await appendBatch(reviewComments);
    if (source.kind !== "review" || (!askId && !expires)) continue;
    const unreviewed = source.entryIds.filter(
      (id) =>
        typeof id === "string" &&
        !reviewed.has(id) &&
        !records.some((entry) => entry.review_id === reviewId && entry.entry_id === id)
    );
    if (!unreviewed.length) continue;
    const answer = askId && !expires ? await delivery.readAsk(askId) : undefined;
    if (!expires && (!answer || answer.token !== undefined || answer.by.toLowerCase() !== owner))
      continue;
    await appendBatch(
      unreviewed.map((id) =>
        entryFor({ type: "review_unreviewed", kind: "proxy", review_id: reviewId, entry_id: id })
      )
    );
  }
  if (sourceError !== undefined) throw sourceError;
}
