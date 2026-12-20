import * as Y from "yjs";

/** Applies `update` to `doc`, a page's live document, outside every hook. */
export function applyToLiveDocument(doc: Y.Doc, update: Uint8Array): void {
  Y.applyUpdate(doc, update);
}
