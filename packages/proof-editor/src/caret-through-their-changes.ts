import { EditorState, Plugin, type Selection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { getRelativeSelection, type ProsemirrorBinding, ySyncPluginKey } from "y-prosemirror";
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
            if (!transaction.local) holdTheSelection(view);
          };
          ydoc.on("beforeTransaction", beforeTransaction);
          return { destroy: () => ydoc.off("beforeTransaction", beforeTransaction) };
        },
      })
  );
}

/**
 * Yjs keeps a place by what stands behind it, so a caret would move along with what somebody else
 * writes there, and the words of two who type at one place would be torn. This gives the place by
 * what stands before it: a letter, a picture, or the start of the line.
 */
export function behindWhatPrecedes(place: Y.RelativePosition, doc: Y.Doc): Y.RelativePosition {
  const at = Y.createAbsolutePositionFromRelativePosition(place, doc);
  return at === null ? place : Y.createRelativePositionFromTypeIndex(at.type, at.index, -1);
}

function holdTheSelection(view: EditorView): void {
  const sync: SyncState | undefined = ySyncPluginKey.getState(view.state);
  if (sync === undefined || sync.snapshot != null || sync.prevSnapshot != null) return;
  const { binding } = sync;
  const unread = canReadTheCaret(view) ? unreadSelection(view) : undefined;
  if (unread !== undefined) {
    binding.beforeTransactionSelection = getRelativeSelection(
      binding,
      EditorState.create({ doc: view.state.doc, selection: unread })
    );
  }
  const held = binding.beforeTransactionSelection;
  if (held?.type !== "text") return;
  const { anchor, head } = unread ?? view.state.selection;
  binding.beforeTransactionSelection = {
    ...held,
    anchor: anchor < head ? held.anchor : behindWhatPrecedes(held.anchor, binding.doc),
    head: head < anchor ? held.head : behindWhatPrecedes(held.head, binding.doc),
  };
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
