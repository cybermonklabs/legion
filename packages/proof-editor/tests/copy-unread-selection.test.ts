import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import { copySelection } from "./paste";
import { withTwoEditors } from "./two-editors";

test("a read-only editor copies the browser selection before selectionchange arrives", async () => {
  await withTwoEditors(
    "alpha\n\nbeta\n",
    ({ observer }) => {
      if (observer === undefined) throw new Error("the read-only editor was not opened");
      const view = observer.view;
      const paragraphs = view.dom.querySelectorAll("p");
      const first = paragraphs[0];
      const second = paragraphs[1];
      if (first === undefined || second === undefined) throw new Error("missing paragraphs");
      const from = view.posAtDOM(first, 0);
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, from, from + 5))
      );
      expect(view.state.doc.textBetween(view.state.selection.from, view.state.selection.to)).toBe(
        "alpha"
      );
      const selection = window.getSelection();
      if (selection === null) throw new Error("missing browser selection");
      const hold = (event: Event) => event.stopImmediatePropagation();
      window.addEventListener("selectionchange", hold, { capture: true });
      try {
        const range = document.createRange();
        range.selectNodeContents(second);
        selection.removeAllRanges();
        selection.addRange(range);
        expect(selection.toString()).toBe("beta");
        expect(view.state.doc.textBetween(view.state.selection.from, view.state.selection.to)).toBe(
          "alpha"
        );
        const before = {
          anchor: selection.anchorNode,
          anchorOffset: selection.anchorOffset,
          focus: selection.focusNode,
          focusOffset: selection.focusOffset,
        };
        const copied = copySelection(view);
        expect(copied.text).toBe("beta");
        expect(copied.html).toContain("data-pm-slice");
        expect(copied.html).toContain("beta");
        expect({
          anchor: selection.anchorNode,
          anchorOffset: selection.anchorOffset,
          focus: selection.focusNode,
          focusOffset: selection.focusOffset,
        }).toEqual(before);
      } finally {
        window.removeEventListener("selectionchange", hold, { capture: true });
      }
    },
    { observerAccess: "read" }
  );
});

test("a read-only editor copies the browser selection while a DOM change waits unread", async () => {
  await withTwoEditors(
    "alpha\n\nbeta\n",
    ({ observer }) => {
      if (observer === undefined) throw new Error("the read-only editor was not opened");
      const view = observer.view;
      const paragraphs = view.dom.querySelectorAll("p");
      const first = paragraphs[0];
      const second = paragraphs[1];
      if (first === undefined || second === undefined) throw new Error("missing paragraphs");
      const from = view.posAtDOM(first, 0);
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, from, from + 5))
      );
      const selection = window.getSelection();
      if (selection === null) throw new Error("missing browser selection");
      const hold = (event: Event) => event.stopImmediatePropagation();
      window.addEventListener("selectionchange", hold, { capture: true });
      try {
        const range = document.createRange();
        range.selectNodeContents(second);
        selection.removeAllRanges();
        selection.addRange(range);
        // A DOM change ProseMirror stopped observing before its MutationObserver delivered it
        // (`DOMObserver.stop`): queued, with a 20 ms timer to read it. A read-only view reads no
        // DOM change, so the record's content does not matter.
        const observing = view as unknown as {
          domObserver: { queue: object[]; flushSoon(): void };
        };
        observing.domObserver.queue.push({ type: "attributes" });
        observing.domObserver.flushSoon();
        expect(copySelection(view).text).toBe("beta");
      } finally {
        window.removeEventListener("selectionchange", hold, { capture: true });
      }
    },
    { observerAccess: "read" }
  );
});
