import { EditorState, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { getRelativeSelection, type ProsemirrorBinding, ySyncPluginKey } from "y-prosemirror";
import type * as Y from "yjs";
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
            if (!transaction.local) holdThePagesSelection(view);
          };
          ydoc.on("beforeTransaction", beforeTransaction);
          return { destroy: () => ydoc.off("beforeTransaction", beforeTransaction) };
        },
      })
  );
}

function holdThePagesSelection(view: EditorView): void {
  if (!canReadTheCaret(view)) return;
  const sync: SyncState | undefined = ySyncPluginKey.getState(view.state);
  if (sync === undefined || sync.snapshot != null || sync.prevSnapshot != null) return;
  let unread: { anchor: number; head: number } | undefined;
  try {
    unread = pageSelectionProseMirrorWouldTake(view);
  } catch (error) {
    console.warn("caretThroughTheirChangesPlugin: could not read the page's selection", error);
    return;
  }
  if (unread === undefined) return;
  const { doc } = view.state;
  const pageSelection = TextSelection.between(doc.resolve(unread.anchor), doc.resolve(unread.head));
  sync.binding.beforeTransactionSelection = getRelativeSelection(
    sync.binding,
    EditorState.create({ doc, selection: pageSelection })
  );
}
