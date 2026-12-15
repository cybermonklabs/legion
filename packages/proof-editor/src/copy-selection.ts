import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import { readThePage } from "./progressive-build";

/** Read a moved selection before ProseMirror serializes it for a read-only copy. The browser
 * reports selection changes asynchronously, and read-only views do not run the keydown flush.
 * Capture runs before ProseMirror's copy handler without changing the event or its serialization. */
export const copySelectionPlugin = $prose(
  () =>
    new Plugin({
      view: (view) => {
        const readBeforeCopy = (): void => {
          if (!view.editable && !view.isDestroyed) readThePage(view);
        };
        view.dom.addEventListener("copy", readBeforeCopy, { capture: true });
        return {
          destroy: () => view.dom.removeEventListener("copy", readBeforeCopy, { capture: true }),
        };
      },
    })
);
