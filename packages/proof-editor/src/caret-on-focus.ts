import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import {
  canReadTheCaret,
  pageSelectionProseMirrorWouldTake,
  readThePage,
} from "./progressive-build";

export const caretOnFocusPlugin = $prose(
  () =>
    new Plugin({
      view: (view) => {
        const editable = view.dom;
        const readTheFocusCaret = (): void => {
          if (!canReadTheCaret(view)) return;
          try {
            if (pageSelectionProseMirrorWouldTake(view) === undefined) return;
          } catch (error) {
            console.warn("caretOnFocusPlugin: could not read the page's selection", error);
            return;
          }
          readThePage(view);
        };
        const readAfterTheFocus = (): void => queueMicrotask(readTheFocusCaret);
        editable.addEventListener("focus", readAfterTheFocus);
        return { destroy: () => editable.removeEventListener("focus", readAfterTheFocus) };
      },
    })
);
