import { isDeepStrictEqual } from "node:util";
import { KINDS, type ProxyConfig } from "./config.ts";
import { dailyCommentSource, matchesRecordedComment } from "./daily-review-comments.ts";
import {
  type RepairContext,
  type ReviewRepairDelivery,
  sameLogin,
  text,
  time,
} from "./daily-review-repair-contract.ts";
import type { ProxyEntry } from "./entry.ts";

export function correctionContext(
  config: ProxyConfig,
  original: ProxyEntry,
  correction: ProxyEntry,
  delivery: ReviewRepairDelivery
) {
  const kind = KINDS.find((value) => value === original.kind);
  if (
    !kind ||
    original.type !== "confirmed" ||
    original.mode !== "decide" ||
    !text(original.item) ||
    !text(delivery.session) ||
    correction.type !== "owner_answer" ||
    correction.trigger !== "correction" ||
    correction.source !== "daily_review" ||
    correction.feedback !== "disagree" ||
    correction.corrects !== original.id ||
    !sameLogin(correction.actor, `person:${config.owner.email}`) ||
    correction.kind !== kind ||
    correction.item !== original.item ||
    correction.project !== original.project ||
    !isDeepStrictEqual(correction.revision, original.revision) ||
    !time(correction.answered_at) ||
    !text(correction.link) ||
    Date.parse(correction.answered_at) < Date.parse(original.at)
  )
    return;
  const ctx: RepairContext = {
    config,
    original: { ...original, item: original.item },
    correction: { ...correction, link: correction.link, answered_at: correction.answered_at },
    delivery,
  };
  return { ctx, kind };
}

export async function authenticated(ctx: RepairContext, records: ProxyEntry[]) {
  const { correction, original, config, delivery } = ctx;
  const commentID = correction.answer_event_id;
  if (!text(commentID)) return false;
  const publication = records.find((row) =>
    correction.report_id !== undefined
      ? row.type === "daily_report" && row.id === correction.report_id
      : row.type === "daily_review" &&
        (row.state === "sent" || row.state === "document_sent") &&
        text(row.document) &&
        correction.link === `${row.document}/comment/${commentID}` &&
        Array.isArray(row.entry_ids) &&
        row.entry_ids.includes(original.id)
  );
  const source = publication && dailyCommentSource(publication);
  if (!source?.entryIds.includes(original.id)) return false;
  const owner = config.owner.email.toLowerCase();
  return (await delivery.readComments(source.link)).some((comment) =>
    matchesRecordedComment(source, comment, correction, original, owner)
  );
}
