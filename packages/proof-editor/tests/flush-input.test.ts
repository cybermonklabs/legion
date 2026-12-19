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
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import type * as Y from "yjs";

import { saveInputBeforeTeardown } from "../src/flush-input";
import { domObserverOf } from "../src/progressive-build";
import { withMarksEditor } from "./marks-editor";
import { before, composeOnThePage, typeOnThePage } from "./page-input";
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

// A read of the page that throws - an observer that meets a DOM change it cannot read, say - is no
// reason to skip the wait: the save still asks `saved` and settles only once it has, so a reload or
// a teardown waits for the store's answer of what the editor did read, and the error follows.
test("a DOM observer read that throws still has the save wait for saved, and then rethrows", async () => {
  const thrown = new Error("the observer could not read the page");
  const view = {
    composing: false,
    domObserver: {
      forceFlush() {
        throw thrown;
      },
    },
    isDestroyed: false,
  } as unknown as EditorView;
  const held = Promise.withResolvers<void>();
  let asked = 0;
  let settled = false;
  const outcome = saveInputBeforeTeardown(view, () => {
    asked += 1;
    return held.promise;
  }).then(
    () => "resolved",
    (error: unknown) => error
  );
  void outcome.then(() => {
    settled = true;
  });

  expect(asked, "the save asks saved though the read threw").toBe(1);
  for (let turn = 0; turn < 30; turn += 1) await Promise.resolve();
  expect(settled, "the save waits for saved").toBe(false);
  held.resolve();
  expect(await outcome).toBe(thrown);
});
