/**
 * Which local transactions are the editor's repair of the document rather than a person's edit,
 * as the store of unsent edits (./pending-sync.ts) and the structural carry's log of deliberate
 * deletes (./structural-carry-plugin.ts) read them.
 */

import { ySyncPluginKey } from "y-prosemirror";
import type * as Y from "yjs";

/**
 * Whether a local transaction is the editor's repair of the document, not an edit. y-prosemirror
 * (1.3.7, `sync-plugin.js`) deletes an element or text it cannot build with the editor's schema
 * (`createNodeFromYElement`, `createTextNodesFromYText`): an element a newer build wrote, or a
 * list item two writers left without its leading paragraph. It makes that deletion in a
 * transaction of its own whose origin is its sync plugin key, or in the transaction of that origin
 * the progressive build draws in (./progressive-build.ts). An edit typed in the editor has the
 * same origin, but its transaction always carries the `addToHistory` meta, which the sync
 * plugin's view update and the build's write path set.
 */
export function isEditorRepair(transaction: Y.Transaction): boolean {
  return transaction.origin === ySyncPluginKey && !transaction.meta.has("addToHistory");
}
