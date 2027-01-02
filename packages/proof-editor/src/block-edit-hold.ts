import type { Fragment, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import type { DocumentJSON } from "./document-json";
import { BLOCK_ID_ATTR, blockIdOf } from "./editor/schema/block-ids";
import { PENDING_PICTURE_SETTLE_META } from "./picture-settle-meta";

export function holdEditsToBlock(
  view: EditorView,
  heldBlock: () => string | undefined,
  onOwnEdit?: (block: DocumentJSON) => void
): () => void {
  let letGo = false;
  const edited = new WeakSet<ProseMirrorNode>();
  let reported: ProseMirrorNode | undefined;
  const plugin: Plugin<number | undefined> = new Plugin<number | undefined>({
    filterTransaction: (transaction, editorState) =>
      letGo ||
      transaction.getMeta(ySyncPluginKey) !== undefined ||
      transaction.getMeta(PENDING_PICTURE_SETTLE_META) !== undefined ||
      (!transaction.docChanged && !transaction.selectionSet) ||
      keepsToBlock(transaction, editorState, heldBlock(), plugin.getState(editorState)),
    state: {
      apply: (transaction, start, _, { doc }) => {
        if (letGo) return undefined;
        const root: Transaction = transaction.getMeta("appendedTransaction") ?? transaction;
        if (
          root.docChanged &&
          root.getMeta(ySyncPluginKey) === undefined &&
          (root.getMeta("addToHistory") !== false || edited.has(root.before))
        ) {
          edited.add(doc);
        }
        if (!transaction.docChanged) return start;
        return blockStart(
          doc,
          heldBlock(),
          start === undefined ? undefined : transaction.mapping.map(start, 1)
        );
      },
      init: (_, { doc }) => blockStart(doc, heldBlock(), undefined),
    },
    view: () => ({
      update: (editor, before) => {
        const { doc } = editor.state;
        if (letGo || doc === before.doc || doc === reported || !edited.has(doc)) return;
        const start = plugin.getState(editor.state);
        const block = start === undefined ? null : doc.nodeAt(start);
        if (block === null) return;
        reported = doc;
        onOwnEdit?.(block.toJSON());
      },
    }),
  });
  view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins, plugin] }));
  return () => {
    letGo = true;
  };
}

function blockStart(
  doc: ProseMirrorNode,
  blockId: string | undefined,
  guess: number | undefined
): number | undefined {
  if (blockId === undefined) return undefined;
  const guessed = guess === undefined ? null : doc.nodeAt(guess);
  if (guessed !== null && blockIdOf(guessed) === blockId) return guess;
  let found: number | undefined;
  doc.descendants((node, position) => {
    if (found !== undefined) return false;
    if (blockIdOf(node) !== blockId) return !node.isTextblock;
    found = position;
    return false;
  });
  return found;
}

function keepsToBlock(
  transaction: Transaction,
  state: EditorState,
  blockId: string | undefined,
  guess: number | undefined
): boolean {
  const from = blockStart(state.doc, blockId, guess);
  const block = from === undefined ? null : state.doc.nodeAt(from);
  if (from === undefined || block === null) return false;
  const to = from + block.nodeSize;
  const start = transaction.mapping.map(from, 1);
  const end = transaction.mapping.map(to, -1);
  const kept = transaction.doc.nodeAt(start);
  const { selection } = transaction;
  const unchanged = !transaction.docChanged && transaction.doc === state.doc;
  return (
    kept !== null &&
    start + kept.nodeSize === end &&
    kept.hasMarkup(block.type, attributesAsRead(block, kept), block.marks) &&
    (unchanged ||
      (headingBreaks(kept) <= headingBreaks(block) &&
        innerBlocksKept(transaction, block, from) &&
        sameReading(state.doc.content.cut(0, from), transaction.doc.content.cut(0, start)) &&
        sameReading(state.doc.content.cut(to), transaction.doc.content.cut(end)))) &&
    selection.from > start &&
    selection.to < end
  );
}

function innerBlocksKept(transaction: Transaction, block: ProseMirrorNode, from: number): boolean {
  let kept = true;
  block.descendants((inner, offset) => {
    if (!kept || !inner.isBlock) return false;
    const place = transaction.mapping.mapResult(from + 1 + offset + 1, 1);
    if (!place.deletedAcross) {
      const now = transaction.doc.resolve(place.pos).parent;
      kept =
        LIST_TYPES[inner.type.name] === true
          ? LIST_TYPES[now.type.name] === true
          : now.hasMarkup(inner.type, ownAttributes(inner, now), inner.marks);
    }
    return kept && !inner.isTextblock;
  });
  return kept;
}

const LIST_TYPES: Readonly<Record<string, true>> = { bullet_list: true, ordered_list: true };

function ownAttributes(node: ProseMirrorNode, other: ProseMirrorNode): ProseMirrorNode["attrs"] {
  const attributes = attributesAsRead(node, other);
  return BLOCK_ID_ATTR in attributes
    ? { ...attributes, [BLOCK_ID_ATTR]: other.attrs[BLOCK_ID_ATTR] }
    : attributes;
}

function attributesAsRead(node: ProseMirrorNode, other: ProseMirrorNode): ProseMirrorNode["attrs"] {
  return node.type.name === "heading" ? { ...node.attrs, id: other.attrs.id } : node.attrs;
}

function sameReading(before: Fragment, after: Fragment): boolean {
  if (before.eq(after)) return true;
  if (before.childCount !== after.childCount) return false;
  for (let index = 0; index < before.childCount; index += 1) {
    const was = before.child(index);
    const is = after.child(index);
    if (
      !is.hasMarkup(was.type, attributesAsRead(was, is), was.marks) ||
      (was.isText ? was.text !== is.text : !sameReading(was.content, is.content))
    ) {
      return false;
    }
  }
  return true;
}

function headingBreaks(node: ProseMirrorNode): number {
  let breaks = 0;
  const count = (each: ProseMirrorNode): boolean => {
    if (each.type.name !== "heading") return !each.isTextblock;
    breaks += each.textContent.split("\n").length - 1;
    return false;
  };
  if (count(node)) node.descendants(count);
  return breaks;
}
