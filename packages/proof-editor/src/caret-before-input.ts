import { Plugin } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import { canReadTheCaret, readThePage } from "./progressive-build";

const INPUTS = ["beforeinput", "compositionstart"] as const;

export const caretBeforeInputPlugin = $prose(
  () =>
    new Plugin({
      view: (view) => {
        const editable = view.dom;
        const readBeforeInput = (): void => {
          if (canReadTheCaret(view)) readThePage(view);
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
