import { isDeepStrictEqual } from "node:util";
import type { ProxyConfig } from "./config.ts";
import { answerChanged, matchesConfirmedAnswer, selectionLabels } from "./daily-answer-feedback.ts";
import type { ModeHoldAnswer } from "./daily-mode-holds.ts";
import { actTime } from "./daily-report.ts";
import type { ReviewedCorrection } from "./daily-review-correction.ts";
import type { ReviewComment } from "./daily-review-dispatch.ts";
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
    previousAnswer?: Record<string, unknown>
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
      corrects: target.id,
      answer: body,
      previous_answer: previousAnswer,
      link,
      feedback: decision.overturn ? "disagree" : "lesson",
      cost: decision.cost,
      ...(decision.replacement && { owner_answer: { replacement: decision.replacement } }),
    });
    processed.add(id);
  };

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
    const answeredAt = Date.parse(answer.at);
    if (!Number.isFinite(answeredAt) || answeredAt > now.getTime()) continue;
    const act = records.findLast(
      (record) =>
        record.type === "confirmed" &&
        record.kind === entry.kind &&
        record.item === entry.item &&
        isDeepStrictEqual(record.revision, entry.revision) &&
        Date.parse(actTime(record)) < answeredAt &&
        matchesConfirmedAnswer(record, previous)
    );
    if (!act || !answerChanged(answer, previous)) continue;
    await label(
      act,
      "dispatch",
      id,
      answer.at,
      entry.item,
      String(answer.text ?? selectionLabels(answer.selected)?.join(", ") ?? ""),
      { overturn: true, cost: 0 },
      previous
    );
  }

  for (const review of records.filter(
    (entry) => entry.type === "daily_review" && entry.state === "sent"
  )) {
    if (
      typeof review.document !== "string" ||
      typeof review.ask_id !== "string" ||
      !Array.isArray(review.entry_ids)
    )
      continue;
    const anchors = asObject(review.sections);
    if (!anchors) continue;
    const entryIds = review.entry_ids;
    const expires =
      typeof review.expires_at === "string" && Date.parse(review.expires_at) <= now.getTime();
    const settled = records.filter(
      (row) =>
        row.review_id === review.id &&
        (row.type === "review_comment" || row.type === "review_unreviewed")
    );
    if (expires && entryIds.every((id) => settled.some((row) => row.entry_id === id))) continue;
    const reviewed = new Set<unknown>();
    for (const comment of await delivery.readComments(review.document)) {
      if (
        comment.by.toLowerCase() !== owner ||
        comment.token !== undefined ||
        !(
          Date.parse(review.at) <= Date.parse(comment.at) && Date.parse(comment.at) <= now.getTime()
        )
      )
        continue;
      const target = records.find(
        (entry) => entry.id === anchors[comment.block] && entryIds.includes(entry.id)
      );
      if (!target) continue;
      reviewed.add(target.id);
      if (
        records.some(
          (row) =>
            row.answer_event_id === comment.id &&
            (row.type === "review_comment" || row.type === "owner_answer")
        )
      )
        continue;
      await append({
        type: "review_comment",
        kind: target.kind,
        item: target.item,
        project: target.project,
        revision: target.revision,
        mode: target.mode,
        state: "final",
        entry_id: target.id,
        review_id: review.id,
        answer_event_id: comment.id,
        answered_at: comment.at,
        link: comment.link,
        block: comment.block,
        answer: comment.body,
      });
    }
    const unreviewed = review.entry_ids.filter(
      (id) =>
        !reviewed.has(id) &&
        !records.some((row) => row.review_id === review.id && row.entry_id === id)
    );
    if (!unreviewed.length) continue;
    const answer = expires ? undefined : await delivery.readAsk(review.ask_id);
    if (!expires && (!answer || answer.token !== undefined || answer.by.toLowerCase() !== owner))
      continue;
    for (const id of unreviewed)
      await append({
        type: "review_unreviewed",
        kind: "proxy",
        review_id: review.id,
        entry_id: id,
      });
  }
}
