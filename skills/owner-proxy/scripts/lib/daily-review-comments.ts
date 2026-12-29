import { asObject, field } from "./json.ts";

export interface ReviewComment {
  id: string;
  block: string;
  by: string;
  token?: string;
  at: string;
  link: string;
  body: string;
}

export async function readReviewComments(
  document: string,
  get: (path: string) => Promise<unknown>
): Promise<ReviewComment[]> {
  const match = /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)\/artifact\/([a-z0-9-]+)$/.exec(document);
  if (!match) throw new Error(`Invalid review document ${document}`);
  const [, key, slug] = match;
  const meta = await get(
    `/api/v1/${key?.includes("-") ? "issues" : "projects"}/${key}/artifacts/${slug}`
  );
  const id = field(meta, "id");
  if (typeof id !== "string") throw new Error(`No artifact ID for ${document}`);
  const rows = await get(`/api/v1/artifacts/${encodeURIComponent(id)}/comments`);
  if (!Array.isArray(rows)) throw new Error(`No comments list for ${document}`);
  const comments: ReviewComment[] = [];
  for (const row of rows) {
    const comment = asObject(row);
    const actor = asObject(comment?.author);
    const anchor = asObject(comment?.anchor);
    const block = anchor?.block_id ?? asObject(comment?.reply_block)?.block_id ?? comment?.block_id;
    if (
      !comment ||
      typeof comment.id !== "string" ||
      typeof block !== "string" ||
      typeof comment.body !== "string" ||
      comment.deleted_at ||
      typeof comment.created_at !== "string" ||
      actor?.kind !== "user" ||
      typeof actor.id !== "string"
    )
      continue;
    comments.push({
      id: comment.id,
      block,
      by: actor.id,
      ...(actor.act != null && { token: "delegated" }),
      at: comment.created_at,
      link: `${document}/comment/${comment.id}`,
      body: comment.body,
    });
  }
  return comments;
}
