import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { blockIdOf } from "../editor/schema/block-ids.js";
import { withChildren } from "./copies.js";
import type { Run } from "./run.js";

export const LISTS: ReadonlySet<string> = new Set(["bullet_list", "ordered_list"]);
const WRAPS_BLOCKS: ReadonlySet<string> = new Set([...LISTS, "list_item", "blockquote"]);

export function idsIn(node: ProseMirrorNode): readonly string[] {
  const own = blockIdOf(node);
  const inside = node.isTextblock ? [] : node.children.flatMap(idsIn);
  return own === null ? inside : [own, ...inside];
}

function emptyParagraph({ schema }: Run): ProseMirrorNode {
  return schema.nodes.paragraph.create();
}

function holderOf(run: Run, pos: number): number | undefined {
  const $pos = run.doc.resolve(pos);
  return $pos.depth === 0 ? undefined : $pos.before();
}

export function removalRoot(run: Run, pos: number): number {
  const holder = holderOf(run, pos);
  if (holder === undefined || run.childCount(holder) > 1) return pos;
  const { name } = (run.doc.nodeAt(holder) as ProseMirrorNode).type;
  return WRAPS_BLOCKS.has(name) ? removalRoot(run, holder) : pos;
}

export function withInstead(
  run: Run,
  pos: number,
  instead: readonly ProseMirrorNode[]
): ProseMirrorNode {
  const index = run.doc.resolve(pos).index();
  return withChildren(run.doc, holderOf(run, pos), (children) => [
    ...children.slice(0, index),
    ...instead,
    ...children.slice(index + 1),
  ]);
}

export function removed(run: Run, pos: number): ProseMirrorNode {
  const holder = holderOf(run, pos);
  const empties = run.childCount(holder) === 1;
  const keepsText =
    holder === undefined ||
    (run.doc.nodeAt(holder) as ProseMirrorNode).type.name === "footnote_definition";
  return withInstead(run, pos, empties && keepsText ? [emptyParagraph(run)] : []);
}
