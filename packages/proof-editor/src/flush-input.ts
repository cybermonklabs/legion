import type { EditorView } from "@milkdown/kit/prose/view";

import { domObserverOf } from "./progressive-build";

/**
 * Has `view` take the input its page holds that it has not read yet, so that a host about to
 * destroy the editor loses none of it, and answers once `saved` says that input is a saved row.
 *
 * An open composition keeps its text on the page, and ProseMirror's own reads of it, until the
 * input method ends it. Chromium commits a composition when its editable loses the focus, so the
 * editable is blurred while ProseMirror composes. Then the DOM observer reads now what its
 * `MutationObserver` holds, what its queue holds - a change met as it stopped observing, which a
 * blur makes it do (`DOMObserver.stop`) - and what a pending 20 ms read would read
 * (`forceFlush`), and dispatches it: ProseMirror leaves each of those for a later task, which a
 * teardown in this one would never reach. The editor's binding writes what it dispatches to the
 * Yjs document in the same task, where the host's store of unsent edits records it. A read that
 * throws still has the save wait for `saved`, and its error follows once `saved` settles: a host
 * that waits for the store, as a reload does, waits for what the editor did read.
 */
export async function saveInputBeforeTeardown(
  view: EditorView,
  saved: () => Promise<void>
): Promise<void> {
  try {
    if (!view.isDestroyed) {
      if (view.composing) view.dom.blur();
      domObserverOf(view).forceFlush(true);
    }
  } finally {
    await saved();
  }
}
