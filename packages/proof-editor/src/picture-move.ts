import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  NodeSelection,
  Plugin,
  PluginKey,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { dropPoint } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { inBrokenAsk } from "./ask-content-plugin";

/** A picture's move by one press: the transaction, and where the moved `image` node stands in its
 *  document. */
export interface PictureMove {
  readonly newImagePos: number;
  readonly tr: Transaction;
}

/** A leaf block: a textblock, or a block with no content to enter (a rule). A press passes one
 *  such block's content. */
function isLeafBlock(node: ProseMirrorNode): boolean {
  return node.isTextblock || (node.isBlock && node.isAtom);
}

/** A table, one of its rows or one of its cells: each node of the GFM preset's table spreads
 *  `prosemirror-tables`' `tableNodes`, which names its part as `tableRole`. */
function isTablePart(node: ProseMirrorNode): boolean {
  return node.type.spec.tableRole !== undefined;
}

/** Every gap between blocks from `from` on, in document order: a position whose parent is no
 *  textblock, at any depth. A leaf block and a table are passed whole, since no gap inside either is
 *  a boundary. `from` is such a gap. */
function* gapsFrom(doc: ProseMirrorNode, from: number): Generator<number> {
  for (let pos = from; pos <= doc.content.size; ) {
    yield pos;
    const after = doc.resolve(pos).nodeAfter;
    pos += after !== null && (isLeafBlock(after) || isTablePart(after)) ? after.nodeSize : 1;
  }
}

/** Every gap between blocks from `from` back, in reverse document order, as `gapsFrom` reads them
 *  forward. */
function* gapsBack(doc: ProseMirrorNode, from: number): Generator<number> {
  for (let pos = from; pos >= 0; ) {
    yield pos;
    const before = doc.resolve(pos).nodeBefore;
    pos -= before !== null && (isLeafBlock(before) || isTablePart(before)) ? before.nodeSize : 1;
  }
}

/** The first leaf block at or after the gap `from`, inside a table or not, as its start and end. */
function leafAfter(doc: ProseMirrorNode, from: number): { end: number; start: number } | undefined {
  for (let pos = from; pos < doc.content.size; pos += 1) {
    const after = doc.resolve(pos).nodeAfter;
    if (after !== null && isLeafBlock(after)) return { end: pos + after.nodeSize, start: pos };
  }
  return undefined;
}

/** The last leaf block at or before the gap `from`, inside a table or not, as its start and end. */
function leafBefore(
  doc: ProseMirrorNode,
  from: number
): { end: number; start: number } | undefined {
  for (let pos = from; pos > 0; pos -= 1) {
    const before = doc.resolve(pos).nodeBefore;
    if (before !== null && isLeafBlock(before)) return { end: pos, start: pos - before.nodeSize };
  }
  return undefined;
}

/** Whether a drop of `slice` at `b` lands there as a block of its own: `b` is between blocks, in
 *  no table, in no ask a concurrent edit broke (`inBrokenAsk`, `./ask-content-plugin.ts`: a drop
 *  inside one can split it in two asks of one block id), and the drop point ProseMirror finds
 *  for it is `b` itself. A press passes a broken ask whole, as it passes a table. A drop point
 *  that throws (a node whose children a concurrent edit left off its content rule) makes `b` no
 *  boundary, and the search goes on. */
function isBoundary(doc: ProseMirrorNode, b: number, slice: Slice): boolean {
  const $b = doc.resolve(b);
  if ($b.parent.isTextblock || inBrokenAsk($b)) return false;
  for (let depth = $b.depth; depth >= 0; depth -= 1) {
    if (isTablePart($b.node(depth))) return false;
  }
  try {
    return dropPoint(doc, b, slice) === b;
  } catch {
    return false;
  }
}

/** The first of `gaps` that `within` holds and that is a boundary for `slice`; the walk ends at the
 *  first gap `within` refuses. */
function firstBoundary(
  doc: ProseMirrorNode,
  slice: Slice,
  gaps: Iterable<number>,
  within: (b: number) => boolean = () => true
): number | undefined {
  for (const b of gaps) {
    if (!within(b)) return undefined;
    if (isBoundary(doc, b, slice)) return b;
  }
  return undefined;
}

/** The boundary a press moves the picture at `pos` to, in the original document. Each press
 *  passes one leaf block's content: a picture beside other content in its textblock (`own`) leaves
 *  it for the boundary just past it; a picture alone in it passes the next leaf block in the press's
 *  direction, or with none there, goes to the farthest boundary that way other than `own`'s own
 *  edges. */
function targetOf(
  doc: ProseMirrorNode,
  pos: number,
  direction: -1 | 1,
  slice: Slice
): number | undefined {
  const $pos = doc.resolve(pos);
  const ownStart = $pos.before();
  const ownEnd = $pos.after();
  const alone = $pos.parent.childCount === 1;
  if (direction === 1) {
    if (!alone) return firstBoundary(doc, slice, gapsFrom(doc, ownEnd));
    const next = leafAfter(doc, ownEnd);
    return next === undefined
      ? firstBoundary(doc, slice, gapsBack(doc, doc.content.size), (b) => b > ownEnd)
      : firstBoundary(doc, slice, gapsFrom(doc, next.end));
  }
  if (!alone) return firstBoundary(doc, slice, gapsBack(doc, ownStart));
  const previous = leafBefore(doc, ownStart);
  return previous === undefined
    ? firstBoundary(doc, slice, gapsFrom(doc, 0), (b) => b < ownStart)
    : firstBoundary(doc, slice, gapsBack(doc, previous.start));
}

/**
 * The move of the picture (`image` node) at `pos` one step up (`-1`) or down (`1`), as the press of
 * its Move up or Move down control makes it: the transaction ProseMirror's own drop builds for a
 * drag of that picture dropped at the boundary the press targets (`handleDrop`, prosemirror-view's
 * `input.ts`, as `./ask-content-plugin.ts` replays it). The dragged selection is
 * the picture's node selection, which ProseMirror makes on the press a drag starts with, and the
 * slice is the same `image` node, so its `src`, `alt`, `title` and marks are unchanged. The
 * deletion leaves the picture's textblock in place, empty when it held only the picture, as a drag
 * does; the drop wraps the picture in a new paragraph, and in a list item where a list needs one.
 * A press never drops a picture into a table or into an ask a concurrent edit broke: it passes
 * either whole, and a picture in a cell leaves for the first boundary outside the table.
 * `newImagePos` is where the moved node stands in the transaction's document. Undefined is no
 * move, which holds the control: the picture has no boundary that way, or the transaction throws
 * (the picture in an ask a concurrent edit broke), where the native drop declines too.
 */
export function pictureMove(
  state: EditorState,
  pos: number,
  direction: -1 | 1
): PictureMove | undefined {
  const { doc } = state;
  const node = doc.nodeAt(pos);
  if (node === null || node.type.name !== "image") return undefined;
  const slice = new Slice(Fragment.from(node), 0, 0);
  const b = targetOf(doc, pos, direction, slice);
  if (b === undefined) return undefined;
  try {
    const tr = state.tr.setSelection(NodeSelection.create(doc, pos));
    tr.deleteSelection();
    const at = tr.mapping.map(dropPoint(doc, b, slice) ?? b);
    tr.replaceRange(at, at, slice);
    let newImagePos: number | undefined;
    tr.doc.nodesBetween(at, Math.min(tr.doc.content.size, at + 4), (child, childPos) => {
      if (newImagePos !== undefined) return false;
      if (child.type === node.type) newImagePos = childPos;
      return newImagePos === undefined;
    });
    return newImagePos === undefined ? undefined : { newImagePos, tr };
  } catch {
    return undefined;
  }
}

/** Keeps the host's live picture controls in sync after each transaction and `setProps`, which
 *  changes `editable` when the editor's access changes. The host owns the picture node views and
 *  passes the function that updates their controls. */
export function pictureControlsPlugin(sync: (view: EditorView) => void): Plugin {
  return new Plugin({
    key: new PluginKey("dispatch-picture-controls"),
    view: (view) => {
      sync(view);
      return { update: sync };
    },
  });
}
