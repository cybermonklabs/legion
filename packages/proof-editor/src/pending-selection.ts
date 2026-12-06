import { EditorState, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { getRelativeSelection, type ProsemirrorBinding, ySyncPluginKey } from "y-prosemirror";
import type * as Y from "yjs";
import { aDOMChangeWaits } from "./progressive-build";

/** The members of y-prosemirror's sync plugin state that `holdThePagesSelection` reads: the
 *  binding, and the snapshots it draws in place of the document, if any. y-prosemirror types
 *  `ySyncPluginKey` as `PluginKey<any>`, so its state is read through this annotation. */
interface SyncState {
  binding: ProsemirrorBinding;
  snapshot: unknown;
  prevSnapshot: unknown;
}

/**
 * Keeps the reader's caret where the browser shows it when another person's change reaches the
 * editor after the reader moved the caret and before ProseMirror read the move.
 *
 * What went wrong. A key the browser moves the caret with - an arrow, End, Home - moves the
 * page's selection at once, and ProseMirror reads the move only when the browser reports it,
 * with a `selectionchange` a task later (`prosemirror-view`'s `DOMObserver.onSelectionChange`):
 * until then `view.state.selection` is the caret from before the key. y-prosemirror 1.3.7's
 * binding (`ProsemirrorBinding`, `src/plugins/sync-plugin.js`) takes the editor's selection, as
 * Yjs relative positions, as each Yjs transaction starts: its `beforeAllTransactions` listener
 * reads it from `view.state`. Where the transaction changed the shared fragment, its
 * `_typeChanged` replaces the editor's document and puts that selection back
 * (`restoreRelativeSelection`), and ProseMirror's redraw writes it over the page's
 * (`selectionToDOM`, from `EditorView.updateState`). So another person's change arriving between
 * the key and its `selectionchange` put the reader's caret back where it was, and the next
 * character they typed went in there.
 *
 * What this does. For each Yjs transaction that is not the document's own (`local` false: an
 * update the provider applies), it reads the page's selection and, where that is not the one
 * ProseMirror holds, puts it in the binding's `beforeTransactionSelection` in place of the one
 * the binding took. `_typeChanged` then restores the page's selection, carried through the change
 * by its relative positions as any selection the binding restores, the redraw writes the caret
 * the page already shows, and the `selectionchange` that follows finds nothing left to read. The
 * order in which this listener and the binding's were added does not matter: Yjs's `transact`
 * emits `beforeAllTransactions` and then `beforeTransaction` (`src/utils/Transaction.js`), so
 * the binding has taken its selection by the time this replaces it, and the observers that call
 * `_typeChanged` run after both, once the transaction's changes are made.
 *
 * Why it dispatches nothing. Having ProseMirror read the move (`readThePage`, as
 * `./collab-cursor-plugin.ts` does for an awareness change) dispatches it in a transaction. A
 * transaction dispatched here, inside another person's Yjs transaction, has the sync plugin's
 * view write the editor's document to Yjs (`_prosemirrorChanged`) inside that same transaction,
 * whose origin is the provider's, and a provider never sends a change of its own origin: what the
 * write held would reach no other reader (https://github.com/ueberdosis/tiptap/issues/8798). So
 * this only replaces the selection the binding already restores.
 *
 * Why each guard of `holdThePagesSelection`. Only while the editor has the focus: an unfocused
 * editor holds no caret of the reader's on the page, and ProseMirror then writes no selection to
 * the page (`editorOwnsSelection`). Only while no composition is in progress, and no DOM change
 * waits in ProseMirror's DOM observer (`aDOMChangeWaits`): the page then holds text the document
 * does not, so a position on the page may name another place in the document. Only where the
 * binding exists and draws no snapshot: before the sync plugin is installed there is no binding,
 * and while a snapshot is drawn `_typeChanged` draws it again and restores no selection. Only
 * where both ends of the page's selection are in the editor: a selection elsewhere on the page
 * names no position of the document. And only where the page's selection is not the one
 * ProseMirror holds: the binding's own is right then, and is kept, with the kind of selection it
 * took (a node selection, say), which a text selection between the same positions is not.
 */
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

/**
 * Puts the page's selection in y-prosemirror's binding as the selection it restores after the
 * Yjs transaction under way, where the page's selection is one ProseMirror has not read yet
 * (`caretThroughTheirChangesPlugin` says when, and why).
 *
 * Each end is read with the bias ProseMirror's own reading of the page uses (`selectionFromDOM`),
 * so a selection ProseMirror has read compares equal to the one it holds. An end that maps to no
 * position (-1) ends the read, as it does there: `resolve` would throw, and a throw here would
 * leave the Yjs document's transaction open for good, since `transact` emits `beforeTransaction`
 * before the `try` that closes it.
 */
function holdThePagesSelection(view: EditorView): void {
  if (view.isDestroyed || !view.hasFocus() || view.composing || aDOMChangeWaits(view)) return;
  const sync: SyncState | undefined = ySyncPluginKey.getState(view.state);
  if (sync === undefined || sync.snapshot != null || sync.prevSnapshot != null) return;
  const page = view.dom.ownerDocument.getSelection();
  if (page === null) return;
  const { anchorNode, anchorOffset, focusNode, focusOffset } = page;
  if (anchorNode === null || !view.dom.contains(anchorNode)) return;
  if (focusNode === null || !view.dom.contains(focusNode)) return;
  const anchor = view.posAtDOM(anchorNode, anchorOffset, 1);
  const head = view.posAtDOM(focusNode, focusOffset, 1);
  if (anchor < 0 || head < 0) return;
  const { doc, selection } = view.state;
  if (anchor === selection.anchor && head === selection.head) return;
  const pageSelection = TextSelection.between(doc.resolve(anchor), doc.resolve(head));
  sync.binding.beforeTransactionSelection = getRelativeSelection(
    sync.binding,
    EditorState.create({ doc, selection: pageSelection })
  );
}
