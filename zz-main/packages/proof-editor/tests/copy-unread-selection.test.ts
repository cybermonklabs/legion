import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import { copySelection } from "./paste";
import { withTwoEditors } from "./two-editors";

interface ObserverInternals {
  queue: object[];
  flushingSoon: number;
  flushSoon(): void;
}

interface PageSelection {
  anchor: Node | null;
  anchorOffset: number;
  focus: Node | null;
  focusOffset: number;
}

interface CopyAfterMove {
  text: string;
  html: string;
  before: PageSelection;
  after: PageSelection;
}

function pageSelection(selection: Selection): PageSelection {
  return {
    anchor: selection.anchorNode,
    anchorOffset: selection.anchorOffset,
    focus: selection.focusNode,
    focusOffset: selection.focusOffset,
  };
}

async function copyAfterUnreadMove(
  wait: (observer: ObserverInternals) => void
): Promise<CopyAfterMove> {
  let copied: CopyAfterMove | undefined;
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
        expect(selection.toString()).toBe("beta");
        const internals = view as unknown as { domObserver: ObserverInternals };
        wait(internals.domObserver);
        expect(view.state.doc.textBetween(view.state.selection.from, view.state.selection.to)).toBe(
          "alpha"
        );
        const before = pageSelection(selection);
        const { text, html } = copySelection(view);
        copied = { text, html, before, after: pageSelection(selection) };
      } finally {
        window.removeEventListener("selectionchange", hold, { capture: true });
      }
    },
    { observerAccess: "read" }
  );
  if (copied === undefined) throw new Error("the copy did not run");
  return copied;
}

test("a read-only editor copies the browser selection before selectionchange arrives", async () => {
  const copied = await copyAfterUnreadMove(() => {});
  expect(copied.text).toBe("beta");
  expect(copied.html).toContain("data-pm-slice");
  expect(copied.html).toContain("beta");
  expect(copied.after).toEqual(copied.before);
});

test("a read-only editor copies the browser selection while a DOM change waits unread", async () => {
  const copied = await copyAfterUnreadMove((observer) => {
    observer.queue.push({ type: "attributes" });
    observer.flushSoon();
  });
  expect(copied.text).toBe("beta");
});

test("a read-only editor copies the browser selection while a DOM change it stopped observing waits", async () => {
  const copied = await copyAfterUnreadMove((observer) => {
    observer.queue.push({ type: "attributes" });
    expect(observer.flushingSoon).toBe(-1);
  });
  expect(copied.text).toBe("beta");
});
