import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import {
  canReadTheCaret,
  pageSelectionProseMirrorWouldTake,
  readThePage,
} from "./progressive-build";

const INPUTS = ["keydown", "beforeinput", "compositionstart"] as const;

export const caretBeforeInputPlugin = $prose(
  () =>
    new Plugin({
      view: (view) => {
        const editable = view.dom;
        const readBeforeInput = (event: Event): void => {
          if ("key" in event && event.key !== "Enter") return;
          if (!canReadTheCaret(view)) return;
          if (pageSelectionProseMirrorWouldTake(view) !== undefined) readThePage(view);
        };
        for (const type of INPUTS) {
          editable.addEventListener(type, readBeforeInput, { capture: true });
        }
        return {
          destroy: () => {
            for (const type of INPUTS) {
              editable.removeEventListener(type, readBeforeInput, { capture: true });
            }
          },
        };
      },
    })
);
