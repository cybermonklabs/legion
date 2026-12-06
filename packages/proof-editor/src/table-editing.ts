/**
 * prosemirror-tables' `tableEditing`, as `@milkdown/preset-gfm`'s `tableEditingPlugin` registers
 * it (`allowTableNodeSelection: true`, so a whole table can stay node-selected), whose repair
 * waits for this reader's first edit of a table rather than running on a load or on another
 * writer's change.
 *
 * `tableEditing` runs `fixTables` after every transaction that changes a table, and a table with a
 * header row alone reads, in the headless engine and in Go's parse
 * (`packages/envoy/internal/dispatch/pmdoc/parse.go`, `parseTable`), as that row and one empty
 * body row, which `fixTables` fills with a cell for each column. So, unwrapped, the live editor
 * would read such a table otherwise than every other reader of the same document, and its
 * binding would write that repair to the Yjs document as a version no one made.
 *
 * The repair runs after a local edit, a paste, a local undo and a redo, and skips a load and
 * another writer's change, so a table another writer sent waits for this reader's first edit of
 * it, as a table does after an open, and that edit changes the table in any case. A load is not
 * an edit: `setMarkdown` and `setDocumentJSON` (./lib.ts) mark the transaction that loads their
 * document with `DOCUMENT_LOAD_META`, and so does the live document's first sync on each batch
 * that builds it (./progressive-build.ts, `place`). Nor is another writer's change an edit of this
 * reader's: y-prosemirror marks each change it applies from the Yjs document with
 * `ySyncPluginKey`'s `isChangeOrigin` (`sync-plugin.js`, `_typeChanged`), and the progressive
 * build marks another person's change it applies before the binding exists the same way
 * (./progressive-build.ts, `change`). A change a person makes in a live editor already carries
 * that editor's repair, so only a writer with no live editor, such as an agent writing through
 * the API, sends a header-only table, and every editor open on the document would otherwise
 * write the same repair, each as a version nobody made. y-prosemirror marks a local undo or redo
 * `isChangeOrigin` too, with `isUndoRedoOperation` beside it, so the skip reads both: a table a
 * local undo or redo brings back, such as one the reader deleted, is repaired as after any local
 * change.
 *
 * ProseMirror calls `appendTransaction` again with only the transactions appended since its last
 * call, each naming the transaction it was appended to as `appendedTransaction`
 * (`prosemirror-state`'s `applyTransaction`). The block-id plugin is registered after this one
 * and appends a transaction, unmarked, that stamps the blocks `setMarkdown` and
 * `setDocumentJSON` load (./editor/schema/block-ids.ts), so the guard reads the marks off that
 * root as well, as `./record-mark-history.ts` reads it: a guard reading only its own
 * transactions would let the repair run on that second call.
 */

import { $prose } from "@milkdown/kit/utils";
import { Plugin, type Transaction } from "@milkdown/prose/state";
import { tableEditing } from "@milkdown/prose/tables";
import { ySyncPluginKey } from "y-prosemirror";

/** The meta `setMarkdown` and `setDocumentJSON` (./lib.ts) set on the transaction that loads
 *  their document, and the live build (./progressive-build.ts) on each batch of the live
 *  document's first sync. It is not the `"document-load"` meta that ./editor/schema/block-ids.ts
 *  reads (`tr.getMeta("document-load")`), on which the block-id plugin stamps nothing, so the
 *  blocks `setMarkdown` and `setDocumentJSON` load still get their ids. */
export const DOCUMENT_LOAD_META = "proof-editor:document-load";

/** Whether `transaction`, or the transaction it was appended to, is a document load or another
 *  writer's change, after either of which the repair waits for this reader's first edit. */
function waitsForAnEdit(transaction: Transaction): boolean {
  const root: Transaction = transaction.getMeta("appendedTransaction") ?? transaction;
  if (root.getMeta(DOCUMENT_LOAD_META) === true) return true;
  const sync = root.getMeta(ySyncPluginKey) as
    | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
    | undefined;
  return sync?.isChangeOrigin === true && sync.isUndoRedoOperation !== true;
}

/** `tableEditing({ allowTableNodeSelection: true })` with its key, state and props, whose
 *  `appendTransaction` does nothing after a load or another writer's change. */
export const proofTableEditingPlugin = $prose(() => {
  const tables = tableEditing({ allowTableNodeSelection: true });
  const repair = tables.spec.appendTransaction;
  return new Plugin({
    ...tables.spec,
    appendTransaction(transactions, oldState, newState) {
      if (repair === undefined || transactions.some(waitsForAnEdit)) return null;
      return repair.call(this, transactions, oldState, newState);
    },
  });
});
