import type { ProxyEntry } from "./entry.ts";
import { asObject, field } from "./json.ts";

export type ReviewComment = {
  id: string;
  by: string;
  token?: string;
  at: string;
  link: string;
  body: string;
} & ({ block: string; entryId?: never } | { entryId: string; block?: never });

type DailyCommentSource = {
  link: string;
  entryIds: readonly unknown[];
} & ({ kind: "review"; sections: Record<string, unknown> } | { kind: "report" });

const reportRef =
  /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)\/comment\/([a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12})$/;
const correctionReply = /^Correct act ([0-7][0-9A-HJKMNP-TV-Z]{25}):/;

export function dailyCommentSource(row: ProxyEntry): DailyCommentSource | undefined {
  if (row.state !== "sent") return;
  if (
    row.type === "daily_review" &&
    typeof row.document === "string" &&
    Array.isArray(row.entry_ids)
  ) {
    const sections = asObject(row.sections);
    if (sections) {
      return {
        kind: "review",
        link: row.document,
        entryIds: row.entry_ids,
        sections,
      };
    }
  }
  if (
    row.type === "daily_report" &&
    typeof row.link === "string" &&
    reportRef.test(row.link) &&
    Array.isArray(row.correction_entry_ids) &&
    row.correction_entry_ids.length
  ) {
    return { kind: "report", link: row.link, entryIds: row.correction_entry_ids };
  }
}

export function reviewCommentTarget(
  source: DailyCommentSource,
  comment: ReviewComment,
  owner: string
) {
  if (
    comment.by.toLowerCase() !== owner ||
    comment.token !== undefined ||
    !Number.isFinite(Date.parse(comment.at))
  )
    return;
  const id =
    source.kind === "report" ? comment.entryId : comment.block && source.sections[comment.block];
  if (typeof id === "string" && source.entryIds.includes(id)) return id;
}

export function matchesRecordedComment(
  source: DailyCommentSource,
  comment: ReviewComment,
  record: ProxyEntry,
  target: ProxyEntry,
  owner: string
) {
  return (
    reviewCommentTarget(source, comment, owner) === target.id &&
    (source.kind === "review" || target.type === "confirmed") &&
    comment.id === record.answer_event_id &&
    (record.type !== "review_comment" || comment.block === record.block) &&
    comment.at === record.answered_at &&
    comment.link === record.link &&
    comment.body === record.answer
  );
}

function personComment(row: unknown) {
  const comment = asObject(row);
  const actor = asObject(comment?.author);
  if (
    !comment ||
    typeof comment.id !== "string" ||
    typeof comment.body !== "string" ||
    comment.deleted_at ||
    typeof comment.created_at !== "string" ||
    actor?.kind !== "user" ||
    typeof actor.id !== "string"
  )
    return;
  return {
    id: comment.id,
    by: actor.id,
    ...(actor.act != null && { token: "delegated" }),
    at: comment.created_at,
    body: comment.body,
  };
}

export async function readReviewComments(
  document: string,
  get: (path: string) => Promise<unknown>
): Promise<ReviewComment[]> {
  const report = reportRef.exec(document);
  if (report) {
    const [, issue, id] = report;
    const thread = asObject(await get(`/api/v1/comments/${id}`));
    const root = asObject(thread?.comment);
    if (
      !root ||
      root.id !== id ||
      root.issue_key !== issue ||
      root.reply_to != null ||
      !Array.isArray(thread?.replies)
    )
      throw new Error(`No matching report thread for ${document}`);
    if (root.deleted_at) return [];
    const publishedAt = typeof root.created_at === "string" ? Date.parse(root.created_at) : NaN;
    if (!Number.isFinite(publishedAt)) throw new Error(`No publication time for ${document}`);
    const replies: ReviewComment[] = [];
    for (const row of thread.replies) {
      const comment = personComment(row);
      if (
        !comment ||
        field(row, "reply_to") !== id ||
        field(row, "issue_key") !== issue ||
        !(publishedAt <= Date.parse(comment.at))
      )
        continue;
      const prefix = correctionReply.exec(comment.body);
      const entryId = prefix?.[1];
      const body = prefix && comment.body.slice(prefix[0].length).trim();
      if (entryId && body) {
        replies.push({
          ...comment,
          entryId,
          body,
          link: `dispatch://${issue}/comment/${comment.id}`,
        });
      }
    }
    return replies;
  }
  const match = /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)\/artifact\/([a-z0-9-]+)$/.exec(document);
  if (!match) throw new Error(`Invalid review document ${document}`);
  const [, key, slug] = match;
  const meta = await get(
    `/api/v1/${key?.includes("-") ? "issues" : "projects"}/${key}/artifacts/${slug}`
  );
  const id = field(meta, "id");
  if (typeof id !== "string") throw new Error(`No artifact ID for ${document}`);
  const createdAt = field(meta, "created_at");
  const publishedAt = typeof createdAt === "string" ? Date.parse(createdAt) : undefined;
  if (publishedAt !== undefined && !Number.isFinite(publishedAt))
    throw new Error(`Invalid publication time for ${document}`);
  const rows = await get(`/api/v1/artifacts/${encodeURIComponent(id)}/comments`);
  if (!Array.isArray(rows)) throw new Error(`No comments list for ${document}`);
  const comments: ReviewComment[] = [];
  for (const row of rows) {
    const comment = personComment(row);
    const block =
      field(field(row, "anchor"), "block_id") ??
      field(field(row, "reply_block"), "block_id") ??
      field(row, "block_id");
    if (
      comment &&
      typeof block === "string" &&
      (publishedAt === undefined || publishedAt <= Date.parse(comment.at))
    ) {
      comments.push({ ...comment, block, link: `${document}/comment/${comment.id}` });
    }
  }
  return comments;
}
