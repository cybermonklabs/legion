import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import { BLOCK_ID_ATTR, blockIdOf, mintBlockId } from "./editor/schema/block-ids";
import { scrollAnchorIntoView } from "./fold-anchor";
import type { LostWords } from "./lost-words-store";
import { dispatchAsOwnUndoStep } from "./shared-undo";
import { neighboursNow } from "./word-places";

export function putBackWords(
  view: EditorView,
  { block, place, text }: Pick<LostWords, "block" | "place" | "text">
): readonly string[] | undefined {
  const { doc, schema, tr } = view.state;
  const paragraph = schema.nodes.paragraph;
  if (view.isDestroyed || !view.editable || paragraph === undefined) {
    return undefined;
  }
  const standing = new Map<string, { from: number; to: number }>();
  doc.forEach((node, from) => {
    const id = blockIdOf(node);
    if (id !== null) standing.set(id, { from, to: from + node.nodeSize });
  });
  const now = neighboursNow(ySyncPluginKey.getState(view.state).doc, block);
  const firstStanding = (...ids: (string | undefined)[]) =>
    standing.get(ids.find((id) => id !== undefined && standing.has(id)) ?? "");
  let at =
    firstStanding(place.own, now.after, place.after)?.to ??
    firstStanding(now.before, place.before)?.from ??
    doc.content.size;
  const isOneOf = (node: typeof doc | null, blocks: readonly string[] = []): node is typeof doc =>
    node !== null && blocks.includes(blockIdOf(node) ?? "");
  for (let { nodeAfter } = doc.resolve(at); isOneOf(nodeAfter, place.behind); ) {
    at += nodeAfter.nodeSize;
    ({ nodeAfter } = doc.resolve(at));
  }
  for (let { nodeBefore } = doc.resolve(at); isOneOf(nodeBefore, place.ahead); ) {
    at -= nodeBefore.nodeSize;
    ({ nodeBefore } = doc.resolve(at));
  }
  const blocks: string[] = [];
  const paragraphs = text.split("\n").map((line) => {
    const id = mintBlockId();
    blocks.push(id);
    return paragraph.create({ [BLOCK_ID_ATTR]: id }, line === "" ? null : schema.text(line));
  });
  tr.insert(at, paragraphs);
  const end = paragraphs.reduce((to, { nodeSize }) => to + nodeSize, at);
  dispatchAsOwnUndoStep(view, tr.setSelection(TextSelection.create(tr.doc, end - 1)));
  view.focus();
  const last = view.nodeDOM(end - (paragraphs.at(-1)?.nodeSize ?? 0));
  if (last?.nodeType === 1) scrollAnchorIntoView(last as Element);
  return blocks;
}
