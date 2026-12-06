/**
 * prosemirror-tables' `tableEditing`, as `@milkdown/preset-gfm`'s `tableEditingPlugin` registers
 * it (`allowTableNodeSelection: true`, so a whole table can stay node-selected), whose repair
 * waits for a table's first edit rather than running on a load.
 *
 * `tableEditing` runs `fixTables` after every transaction that changes a table, and a table with a
 * header row alone reads, in the headless engine and in Go's parse
 * (`packages/envoy/internal/dispatch/pmdoc/parse.go`, `parseTable`), as that row and one empty
 * body row, which `fixTables` fills with a cell for each column. So after a load the live editor
 * read such a table otherwise than every other reader of the same document. A load is not an
 * edit: `setMarkdown` and `setDocumentJSON` (./lib.ts) mark the transaction that loads their
 * document with `DOCUMENT_LOAD_META`, and so does the live document's first sync on each batch
 * that builds it (./progressive-build.ts, `place`), and the repair skips the transactions of
 * that load. It runs after every edit, paste and remote change, so the first edit of the table
 * repairs it, which changes that table in any case.
 *
 * ProseMirror calls `appendTransaction` again with only the transactions appended since its last
 * call, each naming the transaction it was appended to as `appendedTransaction`
 * (`prosemirror-state`'s `applyTransaction`). The block-id plugin is registered after this one
 * and appends a transaction, unmarked, that stamps the blocks `setMarkdown` and
 * `setDocumentJSON` load (./editor/schema/block-ids.ts), so the guard reads the mark off that
 * root as well, as `./record-mark-history.ts` reads it: a guard reading only its own
 * transactions would let the repair run on that second call.
 */

import { $prose } from "@milkdown/kit/utils";
import { Plugin, type Transaction } from "@milkdown/prose/state";
import { tableEditing } from "@milkdown/prose/tables";

/** The meta `setMarkdown` and `setDocumentJSON` (./lib.ts) set on the transaction that loads
 *  their document, and the live build (./progressive-build.ts) on each batch of the live
 *  document's first sync. It is not the `"document-load"` meta that ./editor/schema/block-ids.ts
 *  reads (`tr.getMeta("document-load")`), on which the block-id plugin stamps nothing, so the
 *  blocks `setMarkdown` and `setDocumentJSON` load still get their ids. */
export const DOCUMENT_LOAD_META = "proof-editor:document-load";

/** Whether `transaction`, or the transaction it was appended to, is a document load. */
function ofALoad(transaction: Transaction): boolean {
  const root: Transaction = transaction.getMeta("appendedTransaction") ?? transaction;
  return root.getMeta(DOCUMENT_LOAD_META) === true;
}

/** `tableEditing({ allowTableNodeSelection: true })` with its key, state and props, whose
 *  `appendTransaction` does nothing after a load. */
export const proofTableEditingPlugin = $prose(() => {
  const tables = tableEditing({ allowTableNodeSelection: true });
  const repair = tables.spec.appendTransaction;
  return new Plugin({
    ...tables.spec,
    appendTransaction(transactions, oldState, newState) {
      if (repair === undefined || transactions.some(ofALoad)) return null;
      return repair.call(this, transactions, oldState, newState);
    },
  });
});
