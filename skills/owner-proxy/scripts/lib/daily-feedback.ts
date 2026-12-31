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
import type { ReviewedCorrection } from "./daily-review-correction.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import type { Ledger } from "./ledger.ts";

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
  const append = async (fields: Record<string, unknown>) => {
    const entry = await ledger.append(newEntry({ at, session, actor, ...fields }));
    records.push(entry);
  };
  const label = async (
    target: ProxyEntry,
    source: "daily_review" | "dispatch",
    id: string,
    answerAt: string,
    link: string,
    body: string,
    decision: ReviewedCorrection,
    previousAnswer?: Record<string, unknown>,
    corrects = target.id
  ) => {
    await append({
      type: "owner_answer",
      kind: target.kind,
      project: target.project,
      item: target.item,
      revision: target.revision,
      mode: target.mode,
      actor: `person:${owner}`,
      trigger: "correction",
      source,
      answer_event_id: id,
      answered_at: answerAt,
      corrects,
      answer: body,
      previous_answer: previousAnswer,
      link,
      feedback: decision.overturn ? "disagree" : "lesson",
      cost: decision.cost,
      ...(decision.replacement && { owner_answer: { replacement: decision.replacement } }),
    });
    processed.add(id);
  };

  const repairs = [...new Set(dispatchRepairAnswers(records).values())];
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
    await label(
      act,
      "dispatch",
      id,
      answerAt,
      entry.item,
      String(answer.text ?? selectionLabels(answer.selected)?.join(", ") ?? ""),
      { overturn: true, cost: 0 },
      previous,
      repair?.checkpoint.id
    );
  }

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
      await append({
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
      });
      handledComments.add(comment.id);
    }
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
    for (const id of unreviewed)
      await append({
        type: "review_unreviewed",
        kind: "proxy",
        review_id: reviewId,
        entry_id: id,
      });
  }
  if (sourceError !== undefined) throw sourceError;
}
