/**
 * The blocks a progressive build has not drawn yet, published by the build that is running
 * (`./progressive-build`) and read by the plugins whose rule turns on the rest of the document.
 *
 * While the batches run, those blocks stand in the Yjs document and not in the editor, and the
 * reader can already edit the drawn ones, so what a plugin reads of the editor's document is not
 * the whole document the server holds. The block-id plugin reads them for an id a copy brings
 * (`./editor/schema/block-ids-plugin.ts`): an id one of those blocks holds is held outside the
 * edit, so the copy takes a fresh id and the undrawn block keeps its own.
 *
 * A module of its own rather than part of the build: the block-id plugin reads this, and the
 * build reads that plugin's attribute name, so the two cannot hold it between them without
 * importing each other (`noImportCycles`).
 */
import type { EditorView } from "@milkdown/kit/prose/view";

/** A node of the ProseMirror JSON `yXmlFragmentToProsemirrorJSON` answers for a fragment: each
 *  element's attributes, `blockId` among them, and each text's marks with their attributes, so a
 *  reader of the undrawn blocks finds in them what the editor's own blocks carry. */
export interface UndrawnNode {
  attrs?: Record<string, unknown>;
  content?: UndrawnNode[];
  marks?: { attrs?: Record<string, unknown>; type: string }[];
  text?: string;
  type: string;
}

const readers = new WeakMap<EditorView, () => UndrawnNode>();

/** Publishes `read` as the blocks `view`'s running build has not drawn yet; the build drops it
 *  with the rest of its live path, when the binding adopts what the batches made. */
export function publishUndrawnBlocks(view: EditorView, read: (() => UndrawnNode) | null): void {
  if (read === null) readers.delete(view);
  else readers.set(view, read);
}

/**
 * The blocks `view`'s build has not drawn yet, as ProseMirror JSON, or nothing where no build of
 * this view is running: before one starts, and from the adoption on, when every block of the
 * document is in the editor.
 *
 * The answer is read at the call and never remembered here, since a batch and another person's
 * change both move what is left to draw.
 */
export function undrawnOf(view: EditorView): (() => UndrawnNode) | undefined {
  return readers.get(view);
}
