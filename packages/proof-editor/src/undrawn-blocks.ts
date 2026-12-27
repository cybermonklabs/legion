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
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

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

interface Undrawn {
  readonly read: () => UndrawnNode;
  ids: ReadonlySet<string> | null;
}

const published = new WeakMap<EditorView, Undrawn>();

const NO_IDS: ReadonlySet<string> = new Set();

/** Publishes `read` as the blocks `view`'s running build has not drawn yet; the build drops it
 *  with the rest of its live path, when the binding adopts what the batches made. */
export function publishUndrawnBlocks(view: EditorView, read: (() => UndrawnNode) | null): void {
  if (read === null) published.delete(view);
  else published.set(view, { read, ids: null });
}

/** Tells the readers of `view`'s undrawn blocks that those blocks changed: a batch drew some of
 *  them, or another person's change reached them, which makes no transaction of the editor's
 *  own where it touches no drawn block. The build calls it at each such change. */
export function undrawnBlocksChanged(view: EditorView): void {
  const undrawn = published.get(view);
  if (undrawn !== undefined) undrawn.ids = null;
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
  return published.get(view)?.read;
}

/** The block ids the blocks `view`'s build has not drawn yet hold, none where no build of this
 *  view is running; read once and kept until the build reports a change of those blocks
 *  (`undrawnBlocksChanged`). */
export function undrawnBlockIds(view: EditorView): ReadonlySet<string> {
  const undrawn = published.get(view);
  if (undrawn === undefined) return NO_IDS;
  if (undrawn.ids === null) {
    const ids = new Set<string>();
    const walk = (node: UndrawnNode): void => {
      const id = node.attrs?.[BLOCK_ID_ATTR];
      if (typeof id === "string" && id !== "") ids.add(id);
      for (const child of node.content ?? []) walk(child);
    };
    walk(undrawn.read());
    undrawn.ids = ids;
  }
  return undrawn.ids;
}
