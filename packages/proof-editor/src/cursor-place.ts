import type { Node as ProseMirrorNode, ResolvedPos } from "@milkdown/kit/prose/model";
import {
  AllSelection,
  type EditorState,
  NodeSelection,
  type Selection,
  TextSelection,
} from "@milkdown/kit/prose/state";
import { CellSelection, inSameTable } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  absolutePositionToRelativePosition,
  relativePositionToAbsolutePosition,
  ySyncPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";
import { blockIdOf } from "./editor/schema/block-ids";
import { bindingOfTheBuild, type TextBinding } from "./progressive-build";

/** A selection as it can be found again in another copy of the document: the Yjs relative position
 *  of each end, and the id of the block there, since an upload writes other blocks into the
 *  elements that are there. */
export interface CursorPlace {
  readonly anchor: unknown;
  readonly anchorBlock: string | null;
  readonly head: unknown;
  readonly headBlock: string | null;
  readonly type: string;
}

/** What became of a cursor that was to come back: "later" where the text does not take it yet, since
 *  its block is still to be drawn or the text is only read, and "gone" where its place is. */
export type CursorReturn = "back" | "gone" | "later";

interface PlaceInYjs {
  readonly around: Y.AbstractType<unknown>;
  readonly relative: Y.RelativePosition;
}

const CELL_ROLES: ReadonlySet<unknown> = new Set(["cell", "header_cell"]);

function bindingOf(view: EditorView): TextBinding | undefined {
  return ySyncPluginKey.getState(view.state)?.binding ?? bindingOfTheBuild(view);
}

function blockAt($pos: ResolvedPos, type: string): string | null {
  const node = type === "text" ? null : ($pos.nodeAfter ?? $pos.nodeBefore);
  const own = node === null ? null : blockIdOf(node);
  if (own !== null) return own;
  for (let depth = $pos.depth; depth > 0; depth -= 1) {
    const around = blockIdOf($pos.node(depth));
    if (around !== null) return around;
  }
  return null;
}

function namingTheNode(before: Y.RelativePosition, doc: Y.Doc): Y.RelativePosition {
  let at: unknown = Y.createAbsolutePositionFromRelativePosition(before, doc)?.type;
  while (at instanceof Y.XmlText) at = at.nextSibling;
  if (before.item !== null || !(at instanceof Y.XmlElement)) return before;
  const around = at.parent as Y.XmlFragment;
  return Y.createRelativePositionFromTypeIndex(around, around.toArray().indexOf(at));
}

function endsOf(
  doc: ProseMirrorNode,
  selection: Selection
): { anchor: number; head: number; type: string } | undefined {
  const { anchor, head = anchor, type } = selection.toJSON();
  switch (type) {
    case "all":
      return { anchor: 0, head: doc.content.size, type };
    case "cell":
    case "node":
    case "text":
      return { anchor, head, type };
    default:
      return undefined;
  }
}

export function cursorPlace(view: EditorView): CursorPlace | undefined {
  const binding = view.isDestroyed ? undefined : bindingOf(view);
  if (binding === undefined) return undefined;
  const { doc, selection } = view.state;
  const ends = endsOf(doc, selection);
  if (ends === undefined) return undefined;
  const { anchor, head, type } = ends;
  const relative = (pos: number): unknown => {
    const at = absolutePositionToRelativePosition(pos, binding.type, binding.mapping);
    return Y.relativePositionToJSON(type === "node" ? namingTheNode(at, binding.doc) : at);
  };
  return {
    anchor: relative(anchor),
    anchorBlock: blockAt(doc.resolve(anchor), type),
    head: relative(head),
    headBlock: blockAt(doc.resolve(head), type),
    type,
  };
}

function placeNow(doc: Y.Doc, kept: unknown, type: string): PlaceInYjs | undefined {
  const relative = Y.createRelativePositionFromJSON(kept);
  const around = Y.createAbsolutePositionFromRelativePosition(relative, doc)?.type;
  if (around === undefined || around._item?.deleted === true) return undefined;
  if (type === "node" && relative.item !== null && Y.getItem(doc.store, relative.item).deleted) {
    return undefined;
  }
  return { around, relative };
}

function isDrawn({ mapping, type }: TextBinding, { around }: PlaceInYjs): boolean {
  let block = around;
  while (block._item !== null && block._item.parent !== type) {
    block = block._item.parent as Y.AbstractType<unknown>;
  }
  return mapping.has(block);
}

function endNow(
  state: EditorState,
  { doc, mapping, type: fragment }: TextBinding,
  { relative }: PlaceInYjs,
  block: string | null,
  type: string
): ResolvedPos | undefined {
  const pos = relativePositionToAbsolutePosition(doc, fragment, relative, mapping);
  if (pos === null) return undefined;
  const $pos = state.doc.resolve(pos);
  return blockAt($pos, type) === block ? $pos : undefined;
}

function isCell({ nodeAfter }: ResolvedPos): boolean {
  return CELL_ROLES.has(nodeAfter?.type.spec.tableRole);
}

function selectionBetween(
  state: EditorState,
  type: string,
  $anchor: ResolvedPos,
  $head: ResolvedPos
): Selection | undefined {
  switch (type) {
    case "all":
      return $anchor.pos === 0 && $head.pos === state.doc.content.size
        ? new AllSelection(state.doc)
        : undefined;
    case "cell":
      return isCell($anchor) && isCell($head) && inSameTable($anchor, $head)
        ? new CellSelection($anchor, $head)
        : undefined;
    case "node":
      return $anchor.nodeAfter !== null && NodeSelection.isSelectable($anchor.nodeAfter)
        ? new NodeSelection($anchor)
        : undefined;
    default:
      return $anchor.parent.inlineContent && $head.parent.inlineContent
        ? new TextSelection($anchor, $head)
        : undefined;
  }
}

function selectionNow(view: EditorView, place: CursorPlace): Selection | "gone" | "later" {
  const binding = bindingOf(view);
  if (binding === undefined) return "later";
  const { state } = view;
  const { type } = place;
  const anchor = placeNow(binding.doc, place.anchor, type);
  const head = placeNow(binding.doc, place.head, type);
  if (anchor === undefined || head === undefined) return "gone";
  if (
    bindingOfTheBuild(view) !== undefined &&
    !(type === "text" && isDrawn(binding, anchor) && isDrawn(binding, head))
  ) {
    return "later";
  }
  const $anchor = endNow(state, binding, anchor, place.anchorBlock, type);
  const $head = endNow(state, binding, head, place.headBlock, type);
  if ($anchor === undefined || $head === undefined) return "gone";
  return selectionBetween(state, type, $anchor, $head) ?? "gone";
}

export function returnCursor(
  view: EditorView,
  place: CursorPlace,
  { reveal }: { readonly reveal: boolean }
): CursorReturn {
  if (view.isDestroyed || !view.editable) return "later";
  const selection = selectionNow(view, place);
  if (selection === "gone" || selection === "later") return selection;
  const { tr } = view.state;
  tr.setSelection(selection);
  view.dispatch(reveal ? tr.scrollIntoView() : tr);
  view.focus();
  return "back";
}
