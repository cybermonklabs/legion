import {
  AllSelection,
  type EditorState,
  NodeSelection,
  type Selection,
  TextSelection,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  getRelativeSelection,
  type ProsemirrorBinding,
  relativePositionToAbsolutePosition,
  ySyncPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";

export interface CursorPlace {
  readonly anchor: unknown;
  readonly head: unknown;
  readonly type: string;
}

function bindingOf(state: EditorState): ProsemirrorBinding | undefined {
  return ySyncPluginKey.getState(state)?.binding ?? undefined;
}

export function cursorPlace(view: EditorView): CursorPlace | undefined {
  const binding = view.isDestroyed ? undefined : bindingOf(view.state);
  if (binding === undefined) return undefined;
  const { anchor, head, type } = getRelativeSelection(binding, view.state);
  return {
    anchor: Y.relativePositionToJSON(anchor),
    head: Y.relativePositionToJSON(head),
    type,
  };
}

function positionNow(binding: ProsemirrorBinding, kept: unknown): number | undefined {
  const { doc, mapping, type } = binding;
  const relative = Y.createRelativePositionFromJSON(kept);
  const found = Y.createAbsolutePositionFromRelativePosition(relative, doc);
  if (found === null || found.type._item?.deleted === true) return undefined;
  return relativePositionToAbsolutePosition(doc, type, relative, mapping) ?? undefined;
}

function selectionNow(state: EditorState, place: CursorPlace): Selection | undefined {
  if (place.type === "all") return new AllSelection(state.doc);
  const binding = bindingOf(state);
  if (binding === undefined) return undefined;
  const anchor = positionNow(binding, place.anchor);
  const head = positionNow(binding, place.head);
  if (anchor === undefined || head === undefined) return undefined;
  const $anchor = state.doc.resolve(anchor);
  const { nodeAfter } = $anchor;
  if (place.type === "node" && nodeAfter !== null && NodeSelection.isSelectable(nodeAfter)) {
    return new NodeSelection($anchor);
  }
  return TextSelection.between($anchor, state.doc.resolve(head));
}

export function returnCursor(
  view: EditorView,
  place: CursorPlace,
  { reveal }: { readonly reveal: boolean }
): boolean {
  if (view.isDestroyed || !view.editable) return false;
  const selection = selectionNow(view.state, place);
  if (selection === undefined) return false;
  const { tr } = view.state;
  tr.setSelection(selection);
  view.dispatch(reveal ? tr.scrollIntoView() : tr);
  view.focus();
  return true;
}
