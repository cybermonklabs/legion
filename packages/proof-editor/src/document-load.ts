import { prosePluginsCtx } from "@milkdown/core";
import type { Ctx } from "@milkdown/kit/ctx";
import { history, redoDepth, undoDepth } from "@milkdown/kit/prose/history";
import type { Fragment } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { historyProviderConfig } from "@milkdown/plugin-history";
import { readThePage } from "./progressive-build";
import { clearSharedUndo } from "./shared-undo";
import { DOCUMENT_LOAD_META } from "./table-editing";
import { LOAD, typedEmailLinksKey } from "./typed-email-links";

/** Every history plugin holds prosemirror-history's one key, so a new one names the editor's. */
const HISTORY_KEY = history().spec.key;

export interface DocumentLoadOptions {
  /** A text the person chose to put back, such as Use my text: an undo step like their typing. */
  undoable?: boolean;
}

/**
 * Empties `view`'s local undo history. prosemirror-history keeps no way to clear its state, and a
 * `reconfigure` that names a new history plugin keeps the old plugin's state under the shared
 * key, so the plugin leaves the state in one reconfigure and a new one comes back in another, at
 * its place in the editor's plugins and in `prosePluginsCtx`. Each reconfigure remakes every
 * plugin view, so a history with no step to undo or redo stays: its next edit starts a step of its
 * own, as in a new one.
 */
function emptyLocalHistory(ctx: Ctx, view: EditorView): void {
  if (undoDepth(view.state) === 0 && redoDepth(view.state) === 0) return;
  const old = view.state.plugins.find((plugin) => plugin.spec.key === HISTORY_KEY);
  if (old === undefined) return;
  const fresh = history(ctx.get(historyProviderConfig.key));
  const withFresh = view.state.plugins.map((plugin) => (plugin === old ? fresh : plugin));
  // Made over what the reader did that ProseMirror has not read yet (`readThePage`).
  readThePage(view);
  view.updateState(view.state.reconfigure({ plugins: withFresh.filter((p) => p !== fresh) }));
  view.updateState(view.state.reconfigure({ plugins: withFresh }));
  ctx.set(
    prosePluginsCtx,
    ctx.get(prosePluginsCtx).map((plugin) => (plugin === old ? fresh : plugin))
  );
}

/**
 * Puts `content` in place of `view`'s document as a load of the stored text. A load is no edit of
 * the person's: it empties both undo histories and stays out of them, so no Undo takes it back,
 * and no step from before it is mapped through it to bring back the text it replaced. A load the
 * person chose (`undoable`) is an undo step instead, and leaves the histories as they are. Either
 * is marked as a load, which repairs no table: `fixTables` waits for the table's first edit
 * (./table-editing.ts).
 */
export function loadDocument(
  ctx: Ctx,
  view: EditorView,
  content: Fragment,
  options: DocumentLoadOptions = {}
): void {
  if (view.isDestroyed) return;
  if (!options.undoable) {
    emptyLocalHistory(ctx, view);
    clearSharedUndo(view);
  }
  const { state } = view;
  const tr = state.tr
    .replaceWith(0, state.doc.content.size, content)
    .setMeta(DOCUMENT_LOAD_META, true)
    .setMeta(typedEmailLinksKey, LOAD);
  view.dispatch(options.undoable ? tr : tr.setMeta("addToHistory", false));
}
