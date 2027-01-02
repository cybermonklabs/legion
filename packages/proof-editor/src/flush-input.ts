import type { EditorView } from "@milkdown/kit/prose/view";

import { pasteWhatWaits } from "./composition-paste";
import { domObserverOf } from "./progressive-build";

export async function saveInputBeforeTeardown(
  view: EditorView,
  saved: () => Promise<void>
): Promise<void> {
  try {
    if (!view.isDestroyed) {
      if (view.composing) view.dom.blur();
      domObserverOf(view).forceFlush(true);
      pasteWhatWaits(view);
    }
  } finally {
    await saved();
  }
}
