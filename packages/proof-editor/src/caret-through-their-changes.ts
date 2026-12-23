import { EditorState, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { getRelativeSelection, type ProsemirrorBinding, ySyncPluginKey } from "y-prosemirror";
import type * as Y from "yjs";
import { canReadTheCaret, pageSelectionProseMirrorWouldTake } from "./progressive-build";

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
 * What the binding restores. A key the browser moves the caret with - an arrow, End, Home - moves
 * the page's selection before ProseMirror reads the move (`readThePage` in
 * `./progressive-build.ts` says when), and until it does `view.state.selection` is the caret from
 * before the key. y-prosemirror 1.3.7's binding (`ProsemirrorBinding`,
 * `src/plugins/sync-plugin.js`) takes the editor's selection, as Yjs relative positions, as each
 * Yjs transaction starts: its `beforeAllTransactions` listener reads it from `view.state`. Where
 * the transaction changed the shared fragment, its `_typeChanged` replaces the editor's document
 * and puts that selection back (`restoreRelativeSelection`), and ProseMirror's redraw writes it
 * over the page's.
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
 * write held would reach no other reader. So this only replaces the selection the binding
 * already restores.
 *
 * Why each guard of `holdThePagesSelection`. Only where `canReadTheCaret` says the page's caret
 * may be read, for the reasons it gives. Only where the binding exists and draws no snapshot:
 * before the sync plugin is installed there is no binding, and while a snapshot is drawn
 * `_typeChanged` draws it again and restores no selection. And only where
 * `pageSelectionProseMirrorWouldTake` answers a selection, one ProseMirror has not read and would
 * take if it read the page now, for the reasons it gives: elsewhere the selection the binding
 * took is the one ProseMirror keeps.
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
 * A throw here would leave the Yjs document's transaction open for good: `transact` emits
 * `beforeTransaction` before the `try` that closes it. `pageSelectionProseMirrorWouldTake` calls
 * the `createSelectionBetween` props, which run other plugins' code. prosemirror-gapcursor's
 * throws on a node whose content its type's rule refuses (`contentMatchAt`), which the editor
 * keeps (`relaxTableContentCheck` in `./table-repair.ts`, `relaxContentChecks` in
 * `./content-shapes.ts`). On a throw this warns and leaves the binding's selection as it is.
 */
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
