import type { EditorView } from "@milkdown/kit/prose/view";

import { BLOCK_ID_ATTR, blockIdOf, mintBlockId } from "./editor/schema/block-ids";
import type { LostWords, PutBack } from "./lost-words-store";
import { dispatchAsOwnUndoStep } from "./shared-undo";

export function putBackWords(
  view: EditorView,
  { place, text }: Pick<LostWords, "place" | "text">
): PutBack | undefined {
  const { doc, schema, tr } = view.state;
  const paragraph = schema.nodes.paragraph;
  if (view.isDestroyed || !view.editable || view.composing || paragraph === undefined) {
    return undefined;
  }
  const standing = new Map<string, { from: number; to: number }>();
  doc.forEach((node, from) => {
    const id = blockIdOf(node);
    if (id !== null) standing.set(id, { from, to: from + node.nodeSize });
  });
  const after = [place.own, place.after].find((id) => id !== undefined && standing.has(id));
  const at =
    standing.get(after ?? "")?.to ?? standing.get(place.before ?? "")?.from ?? doc.content.size;
  let block = "";
  const paragraphs = text.split("\n").map((line) => {
    block = mintBlockId();
    return paragraph.create({ [BLOCK_ID_ATTR]: block }, line === "" ? null : schema.text(line));
  });
  dispatchAsOwnUndoStep(view, tr.insert(at, paragraphs));
  return { after, block };
}
