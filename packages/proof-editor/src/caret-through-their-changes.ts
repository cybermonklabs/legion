import { EditorState, Plugin, type Selection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import {
  getRelativeSelection,
  type ProsemirrorBinding,
  relativePositionToAbsolutePosition,
  ySyncPluginKey,
  yUndoPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";
import { canReadTheCaret, pageSelectionProseMirrorWouldTake } from "./progressive-build";

interface SyncState {
  binding: ProsemirrorBinding;
  snapshot: unknown;
  prevSnapshot: unknown;
}

export function caretThroughTheirChangesPlugin(ydoc: Y.Doc) {
  return $prose(
    () =>
      new Plugin({
        view: (view) => {
          const beforeTransaction = (transaction: Y.Transaction): void => {
            try {
              if (!transaction.local) holdTheSelection(view);
              else if (transaction.origin === ySyncPluginKey) holdThePlaceOfAnUndo(view);
              else if (transaction.origin instanceof Y.UndoManager) beginAnUndoOrRedo(view);
            } catch (error) {
              console.warn("caretThroughTheirChangesPlugin: could not hold a place", error);
            }
          };
          ydoc.on("beforeTransaction", beforeTransaction);
          return { destroy: () => ydoc.off("beforeTransaction", beforeTransaction) };
        },
      })
  );
}

export function placeOfAnEnd(
  place: Y.RelativePosition,
  pos: number,
  other: number,
  doc: Y.Doc
): Y.RelativePosition {
  if (pos < other) return place;
  const at = Y.createAbsolutePositionFromRelativePosition(place, doc);
  return at === null ? place : Y.createRelativePositionFromTypeIndex(at.type, at.index, -1);
}

interface SavedSelection {
  anchor: Y.RelativePosition;
  head: Y.RelativePosition;
  type: string;
  unheld?: SavedSelection;
}

function heldSelection(
  saved: SavedSelection,
  anchor: number,
  head: number,
  doc: Y.Doc
): SavedSelection {
  return {
    ...saved,
    anchor: placeOfAnEnd(saved.anchor, anchor, head, doc),
    head: placeOfAnEnd(saved.head, head, anchor, doc),
  };
}

function placesOf(
  { doc, mapping, type }: ProsemirrorBinding,
  { anchor, head }: SavedSelection
): { anchor: number; head: number } | null {
  const [from, to] = [anchor, head].map((place) =>
    relativePositionToAbsolutePosition(doc, type, place, mapping)
  );
  return from == null || to == null ? null : { anchor: from, head: to };
}

function holdThePlaceOfAnUndo({ state }: EditorView): void {
  const binding: ProsemirrorBinding | undefined = ySyncPluginKey.getState(state)?.binding;
  const saved: SavedSelection | null | undefined = yUndoPluginKey.getState(state)?.prevSel;
  if (binding === undefined || saved?.type !== "text" || saved.unheld !== undefined) return;
  if (Y.compareRelativePositions(saved.anchor, saved.head)) return;
  const places = placesOf(binding, saved);
  if (places === null) return;
  const unheld = { ...saved };
  Object.assign(saved, heldSelection(saved, places.anchor, places.head, binding.doc), { unheld });
}

function beginAnUndoOrRedo({ state }: EditorView): void {
  const binding: ProsemirrorBinding | undefined = ySyncPluginKey.getState(state)?.binding;
  const left: SavedSelection | null | undefined = binding?.beforeTransactionSelection;
  if (binding === undefined || left?.unheld === undefined) return;
  const held = placesOf(binding, left);
  const unheld = placesOf(binding, left.unheld);
  const nobodyWroteThere = held?.anchor === unheld?.anchor && held?.head === unheld?.head;
  binding.beforeTransactionSelection = nobodyWroteThere
    ? left.unheld
    : getRelativeSelection(binding, state);
}

function holdTheSelection(view: EditorView): void {
  const sync: SyncState | undefined = ySyncPluginKey.getState(view.state);
  if (sync === undefined || sync.snapshot != null || sync.prevSnapshot != null) return;
  const { binding } = sync;
  const unread = canReadTheCaret(view) ? unreadSelection(view) : undefined;
  const shown =
    unread === undefined
      ? view.state
      : EditorState.create({ doc: view.state.doc, selection: unread });
  const { anchor, empty, head } = shown.selection;
  if (unread !== undefined || !empty) {
    binding.beforeTransactionSelection = getRelativeSelection(binding, shown);
  }
  const held = binding.beforeTransactionSelection;
  if (held?.type !== "text") return;
  binding.beforeTransactionSelection = heldSelection(held, anchor, head, binding.doc);
}

function unreadSelection(view: EditorView): Selection | undefined {
  let unread: { anchor: number; head: number } | undefined;
  try {
    unread = pageSelectionProseMirrorWouldTake(view);
  } catch (error) {
    console.warn("caretThroughTheirChangesPlugin: could not read the page's selection", error);
    return undefined;
  }
  if (unread === undefined) return undefined;
  const { doc } = view.state;
  return TextSelection.between(doc.resolve(unread.anchor), doc.resolve(unread.head));
}
