import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import {
  canReadTheCaret,
  pageSelectionProseMirrorWouldTake,
  readThePage,
} from "./progressive-build";

const INPUT_METHOD_KEY_CODE = 229;

export const caretBeforeEnterPlugin = $prose(
  () =>
    new Plugin({
      view: (view) => {
        const editable = view.dom;
        const readBeforeEnter = (event: KeyboardEvent): void => {
          if (event.key !== "Enter" || event.isComposing) return;
          if (event.keyCode === INPUT_METHOD_KEY_CODE || !canReadTheCaret(view)) return;
          if (pageSelectionProseMirrorWouldTake(view) !== undefined) readThePage(view);
        };
        editable.addEventListener("keydown", readBeforeEnter, { capture: true });
        return {
          destroy: () =>
            editable.removeEventListener("keydown", readBeforeEnter, { capture: true }),
        };
      },
    })
);
