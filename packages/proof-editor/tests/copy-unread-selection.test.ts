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

/** The members of prosemirror-view's `DOMObserver` these rows set: its queue of DOM changes
 *  taken off its `MutationObserver` and not read yet, and the timer of a read it put off. */
interface ObserverInternals {
  queue: object[];
  flushingSoon: number;
  flushSoon(): void;
}

/** Copies from a read-only editor whose browser selection moved from `alpha` to `beta` with no
 *  `selectionchange` delivered, after `wait` put the DOM observer in the state a row names. A
 *  read-only view reads no DOM change, so a queued record's content does not matter. */
async function copyAfterUnreadMove(wait: (observer: ObserverInternals) => void): Promise<string> {
  let copied = "";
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
        // prosemirror-view declares no `domObserver` field on `EditorView` (`domObserverOf` says).
        const internals = view as unknown as { domObserver: ObserverInternals };
        wait(internals.domObserver);
        expect(view.state.doc.textBetween(view.state.selection.from, view.state.selection.to)).toBe(
          "alpha"
        );
        copied = copySelection(view).text;
      } finally {
        window.removeEventListener("selectionchange", hold, { capture: true });
      }
    },
    { observerAccess: "read" }
  );
  return copied;
}

test("a read-only editor copies the browser selection while a DOM change waits unread", async () => {
  // A DOM change waits in the queue, and ProseMirror put its read off to its 20 ms timer
  // (`flushSoon`): `flush` returns while that timer is set.
  const copied = await copyAfterUnreadMove((observer) => {
    observer.queue.push({ type: "attributes" });
    observer.flushSoon();
  });
  expect(copied).toBe("beta");
});

test("a read-only editor copies the browser selection while a DOM change it stopped observing waits", async () => {
  // What `DOMObserver.stop` leaves when its `MutationObserver` held a change it had not delivered:
  // the change in the queue, read by a plain `setTimeout` and not by `flushSoon`'s timer, so
  // `flushingSoon` stays -1 and only a read that does not wait on the queue takes the selection.
  const copied = await copyAfterUnreadMove((observer) => {
    observer.queue.push({ type: "attributes" });
    expect(observer.flushingSoon).toBe(-1);
  });
  expect(copied).toBe("beta");
});
