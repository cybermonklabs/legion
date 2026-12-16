/**
 * Before a host tears an editor down, `saveInputBeforeTeardown` has the editor take what the page
 * holds that it has not read yet: an open composition, which it ends by taking the focus off the
 * editable, as Chromium commits a composition when its editable loses the focus, and each DOM
 * change ProseMirror's DOM observer has not read. The editor's document then holds the input, its
 * Yjs document the edit, and the host's `saved` decides when that edit is a saved row.
 *
 * The DOM observer is a field `EditorView` keeps without declaring it (`domObserverOf`), so the
 * first rows hold what this reads of it to what prosemirror-view 1.42.3 has.
 */
import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import type * as Y from "yjs";

import { saveInputBeforeTeardown } from "../src/flush-input";
import { domObserverOf } from "../src/progressive-build";
import { withMarksEditor } from "./marks-editor";
import { placeCaret, withDomGlobals } from "./paste";

/** The members of the DOM observer that `saveInputBeforeTeardown` calls and `view`'s observer
 *  lacks. */
function missingObserverMembers(view: EditorView): string[] {
  const observer = domObserverOf(view) as unknown as Record<string, unknown> | undefined;
  return ["flush", "forceFlush"].filter((name) => typeof observer?.[name] !== "function");
}

test("the editor's DOM observer has the members saveInputBeforeTeardown calls", async () => {
  await withMarksEditor("Alpha Bravo", ({ view }) => {
    expect(missingObserverMembers(view)).toEqual([]);
  });
});

// The control of the row above: a view whose observer has no `flush`, as a prosemirror-view that
// renamed it would have, is one the row above refuses.
test("a DOM observer without flush is one the row above refuses", () => {
  const view = { domObserver: { forceFlush() {} } } as unknown as EditorView;
  expect(missingObserverMembers(view)).toEqual(["flush"]);
});

/** The position before the first occurrence of `quote` in the document's text. */
function before(doc: Node, quote: string): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    const at = node.isText ? (node.text ?? "").indexOf(quote) : -1;
    if (at >= 0) found = pos + at;
    return true;
  });
  if (found === undefined) throw new Error(`the document holds no ${JSON.stringify(quote)}`);
  return found;
}

/**
 * Puts `text` into the page at the caret, as the browser does for a key or an input method's
 * update, and the page's caret after it. ProseMirror's `MutationObserver` delivers the change a
 * microtask later, and the browser reports the caret's move a task later, so neither has reached
 * the editor when this returns: happy-dom reports the move at once, so that report is dropped.
 */
function typeOnThePage(view: EditorView, text: string): void {
  const at = view.domAtPos(view.state.selection.head);
  const node = at.node.nodeType === at.node.TEXT_NODE ? at.node : at.node.childNodes[at.offset];
  if (node === undefined || node.nodeType !== node.TEXT_NODE) {
    throw new Error("the caret stands in no text node");
  }
  const offset = node === at.node ? at.offset : 0;
  (node as Text).insertData(offset, text);
  const page = view.dom.ownerDocument;
  const drop = (event: Event) => event.stopImmediatePropagation();
  page.addEventListener("selectionchange", drop, true);
  try {
    page.getSelection()?.collapse(node, offset + text.length);
  } finally {
    page.removeEventListener("selectionchange", drop, true);
  }
}

/** Sends a composition event of `type` to the editable, as the browser does. happy-dom's
 *  `CompositionEvent` takes no `data`, so the event carries `data` as a property of its own. */
function composeOnThePage(
  view: EditorView,
  type: "compositionend" | "compositionstart",
  data = ""
): void {
  const event = Object.assign(new window.CompositionEvent(type, { bubbles: true }), { data });
  view.dom.dispatchEvent(event);
}

/** What the editor and its Yjs document held when the host's `saved` was asked. */
interface AtSaved {
  composing: boolean;
  editor: string;
  shared: string;
}

/** Runs `saveInputBeforeTeardown` over `view`, with a `saved` that records what the editor and
 *  `ydoc` hold when it is asked and settles when `release` is called. */
function saveHeld(
  view: EditorView,
  ydoc: Y.Doc
): { atSaved: AtSaved[]; release: () => void; settled: () => boolean; done: Promise<void> } {
  const atSaved: AtSaved[] = [];
  const held = Promise.withResolvers<void>();
  let settled = false;
  // The first read of a view's DOM change calls `getComputedStyle` bare (`checkCSS`).
  const done = withDomGlobals(["getComputedStyle"], () =>
    saveInputBeforeTeardown(view, () => {
      atSaved.push({
        composing: view.composing,
        editor: view.state.doc.textContent,
        shared: yXmlFragmentToProseMirrorRootNode(
          ydoc.getXmlFragment("prosemirror"),
          view.state.schema
        ).textContent,
      });
      return held.promise;
    })
  ).then(() => {
    settled = true;
  });
  return { atSaved, done, release: () => held.resolve(), settled: () => settled };
}

// A character typed in the same task as the close is in the page and not yet in the editor: the
// save reads it, so the editor and its Yjs document hold it when `saved` is asked, and the save
// settles only once `saved` does.
test("input the DOM observer has not read is in the editor and its Yjs document when saved is asked", async () => {
  await withMarksEditor("Alpha Bravo", async ({ view, ydoc }) => {
    view.focus();
    placeCaret(view, before(view.state.doc, "Bravo"));
    typeOnThePage(view, "typed ");
    const save = saveHeld(view, ydoc);
    expect(save.atSaved).toEqual([
      { composing: false, editor: "Alpha typed Bravo", shared: "Alpha typed Bravo" },
    ]);
    await Promise.resolve();
    expect(save.settled(), "the save waits for saved").toBe(false);
    save.release();
    await save.done;
    expect(save.settled()).toBe(true);
  });
});

// An input method's open composition holds its text on the page until it ends. Chromium ends it
// when the editable loses the focus, which this row's page does in Chromium's place: the save
// takes the focus off the editable, the composition ends, and the composed text is in the editor
// and its Yjs document when `saved` is asked.
test("an open composition ends, and its text is in the editor and its Yjs document when saved is asked", async () => {
  await withMarksEditor("Alpha Bravo", async ({ view, ydoc }) => {
    view.focus();
    placeCaret(view, before(view.state.doc, "Bravo"));
    composeOnThePage(view, "compositionstart");
    typeOnThePage(view, "Zed ");
    expect(view.composing, "ProseMirror composes before the save").toBe(true);
    view.dom.addEventListener("blur", () => composeOnThePage(view, "compositionend", "Zed "));
    const save = saveHeld(view, ydoc);
    expect(save.atSaved).toEqual([
      { composing: false, editor: "Alpha Zed Bravo", shared: "Alpha Zed Bravo" },
    ]);
    save.release();
    await save.done;
  });
});
