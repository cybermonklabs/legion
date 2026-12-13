/**
 * What the Dispatch replay stand-in's memory (replay-memory.ts) reads of a document's blocks from the
 * capture, and how it lists them: the blocks the capture's `?blocks=true` read of a document lists
 * (`capturedListed`), the comments and the asks the capture holds anchored to each block
 * (`capturedAnchoredComments`, `capturedAnchoredAsks`), read and counted one way (`anchorOf`,
 * `countAnchor`, `anchoredTo`), and the blocks of a text as Dispatch's blocks reads list them
 * (`blocksOf`). Each reads only what it is given.
 */
import { capturedEventObjects } from "./captured-lookups";
import { type ListedBlock, ListedTable, type ParsedText } from "./dispatch-blocks";
import { isJson, type Json, text, tokenOf } from "./replay-values";

/** The blocks the capture's `?blocks=true` read of a document lists (`withBlocks`), each by its id,
 *  its type and its range, and a table by the rows and cells it lists under it (`ListedTable`),
 *  where that read is of `markdown`, the live text the stand-in holds; none where it is of another
 *  text. */
export function capturedListed(markdown: string, withBlocks: unknown): ListedBlock[] {
  if (
    !isJson(withBlocks) ||
    text(withBlocks.markdown) !== markdown ||
    !Array.isArray(withBlocks.blocks)
  )
    return [];
  return withBlocks.blocks.filter(isJson).flatMap(({ id, type, from, to, table }) => {
    if (
      typeof id !== "string" ||
      typeof type !== "string" ||
      typeof from !== "number" ||
      typeof to !== "number"
    )
      return [];
    const rows = ListedTable.safeParse(table);
    return [{ id, type, from, to, ...(rows.success ? { table: rows.data } : {}) }];
  });
}

/** The block `row`, a comment or an ask, is anchored to: its anchor's document, as the anchor names
 *  it, and its block id; undefined where its anchor names no block. */
export function anchorOf(row: Json): { document: unknown; block: string } | undefined {
  const anchor = isJson(row.anchor) ? row.anchor : undefined;
  const block = text(anchor?.block_id);
  return anchor !== undefined && block !== undefined && block !== ""
    ? { document: anchor.artifact_id, block }
    : undefined;
}

/** Counts one more row anchored to `block` of `document` in `counts`, by document, then block. */
export function countAnchor(
  counts: Map<string, Map<string, number>>,
  document: string,
  block: string
): void {
  const blocks = counts.get(document) ?? new Map<string, number>();
  blocks.set(block, (blocks.get(block) ?? 0) + 1);
  counts.set(document, blocks);
}

/** How many rows of `counts`, a document's counts by block id, are anchored to `block` or, for a
 *  table, to a block it holds (api/artifacts.go describeBlocks). */
export function anchoredTo(
  block: { readonly id: string; readonly descendants?: readonly string[] },
  counts: ReadonlyMap<string, number> | undefined
): number {
  return (block.descendants ?? []).reduce(
    (sum, descendant) => sum + (counts?.get(descendant) ?? 0),
    counts?.get(block.id) ?? 0
  );
}

/** How many of the comments the capture holds anchor to each block, by artifact id and then block
 *  id, as Dispatch's blocks read counts them (api/artifacts.go blockReferences): each comment of a
 *  captured issue-comments read, comment thread or row-shaped event, of any issue, thread or state,
 *  whose anchor names a document and a block, counted once however many captured reads hold it.
 *  Explicit comment reads override their historical event rows. */
export function capturedAnchoredComments(
  paths: Iterable<string>,
  captured: (path: string) => unknown
): Map<string, Map<string, number>> {
  const blockOf = new Map<string, { document: unknown; block: string }>();
  const remember = (comment: unknown) => {
    if (!isJson(comment)) return;
    const anchor = anchorOf(comment);
    if (anchor !== undefined) blockOf.set(String(comment.id), anchor);
    else blockOf.delete(String(comment.id));
  };
  const all = [...paths];
  capturedEventObjects(all, captured, "comment").forEach(remember);
  for (const path of all) {
    const list = /^\/api\/v1\/issues\/[^/?]+\/comments$/.test(path);
    if (!list && !/^\/api\/v1\/comments\/[^/?]+$/.test(path)) continue;
    const body = captured(path);
    const comments = list
      ? Array.isArray(body)
        ? body
        : []
      : isJson(body)
        ? [body.comment, ...(Array.isArray(body.replies) ? body.replies : [])]
        : [];
    comments.forEach(remember);
  }
  const anchored = new Map<string, Map<string, number>>();
  for (const { document, block } of blockOf.values())
    countAnchor(anchored, String(document), block);
  return anchored;
}

/** Captured ask rows (captured-lookups.ts capturedAsks) anchored to each block, by artifact id and
 *  then block id, each row once, in every state. An inline text ask is not an anchor: only the
 *  asks table's anchor contributes to blockReferences. */
export function capturedAnchoredAsks(rows: readonly Json[]): Map<string, Map<string, number>> {
  const counts = new Map<string, Map<string, number>>();
  for (const ask of rows) {
    const anchor = anchorOf(ask);
    const document = text(anchor?.document);
    if (anchor !== undefined && document !== undefined) countAnchor(counts, document, anchor.block);
  }
  return counts;
}

/** The blocks of `text` as Dispatch's block reads list them (ArtifactBlock): each block at any
 *  depth, with its id, its type, its UTF-8 range in the text, a typed block's attributes and a
 *  table's rows, as the case's parser gives them (dispatch-blocks.go heldText, Dispatch's own
 *  docs.documentBlocks); the comments of `comments`, the count by block id of those anchored to
 *  each block, anchored to it or, for a table, to a block it holds (api/artifacts.go
 *  describeBlocks); the asks anchored to each block, from captured ask rows in any state; and a
 *  token the stand-in makes up from its markdown. The embedding state comes from Dispatch's
 *  search index, which the stand-in does not hold. */
export function blocksOf(
  text: Pick<ParsedText, "blocks">,
  comments: ReadonlyMap<string, number>,
  asks: ReadonlyMap<string, number>
) {
  return text.blocks.map((block) => ({
    from: block.from,
    id: block.id,
    references: { asks: anchoredTo(block, asks), comments: anchoredTo(block, comments) },
    to: block.to,
    token: tokenOf(block.markdown),
    type: block.type,
    ...(block.attributes === undefined ? {} : { attributes: block.attributes }),
    ...(block.table === undefined ? {} : { table: block.table }),
  }));
}
