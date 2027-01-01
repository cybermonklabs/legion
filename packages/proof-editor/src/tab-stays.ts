import { createPopup } from "@legion/design/dom";
import { Plugin } from "@milkdown/kit/prose/state";
import { goToNextCell } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";

import { canHandleTab } from "./list-tab";
import { WAY_OUT_OF_A_TEXT } from "./list-tab-exit";

const SHOWN_MS = 8_000;
const EDGE_PX = 8;

class WayOutLine {
  private readonly line = document.createElement("div");
  private timer: ReturnType<typeof setTimeout> | undefined;

  constructor(private readonly view: EditorView) {
    this.line.className = "proof-tab-stays";
    this.line.setAttribute("aria-live", "polite");
    document.body.append(this.line);
  }

  show(): void {
    if (this.timer !== undefined) return;
    this.timer = setTimeout(this.hide, SHOWN_MS);
    const note = createPopup(document, { room: "line", tag: "div" });
    note.textContent = `To leave the text, press ${WAY_OUT_OF_A_TEXT}.`;
    this.line.replaceChildren(note);
    const { bottom, left, top } = this.view.coordsAtPos(this.view.state.selection.head);
    const { clientHeight, clientWidth } = document.documentElement;
    const { offsetHeight, offsetWidth } = this.line;
    const under = bottom + EDGE_PX;
    const lowest = clientHeight - offsetHeight - EDGE_PX;
    const beside = under <= lowest ? under : top - EDGE_PX - offsetHeight;
    this.line.style.top = `${Math.max(EDGE_PX, Math.min(beside, lowest))}px`;
    this.line.style.left = `${Math.max(EDGE_PX, Math.min(left, clientWidth - offsetWidth - EDGE_PX))}px`;
  }

  hide = (): void => {
    clearTimeout(this.timer);
    this.timer = undefined;
    this.line.replaceChildren();
  };

  remove(): void {
    this.hide();
    this.line.remove();
  }
}

/** Keeps each Tab that moves no list item and no cell in a text that takes keys, and names the way
 *  out. The line's region stands empty from the start, because a screen reader reads out only what
 *  changes in a region that it already knows. An open editor that gets another plugin makes the view
 *  of each plugin anew, so the line goes only with the editor. */
export const tabStaysPlugin = $prose(() => {
  let line: WayOutLine | undefined;
  return new Plugin({
    props: {
      handleDOMEvents: {
        blur: () => line?.hide(),
      },
      handleKeyDown(view, event) {
        if (!canHandleTab(view, event)) return false;
        const { selection } = view.state;
        goToNextCell(event.shiftKey ? -1 : 1)(view.state, view.dispatch);
        if (view.state.selection.eq(selection)) line?.show();
        return true;
      },
    },
    view: (view) => {
      line ??= new WayOutLine(view);
      return {
        destroy: () => {
          queueMicrotask(() => {
            if (view.isDestroyed) line?.remove();
          });
        },
      };
    },
  });
});
