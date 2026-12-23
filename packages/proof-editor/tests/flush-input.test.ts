import { expect, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import type * as Y from "yjs";

import { saveInputBeforeTeardown } from "../src/flush-input";
import { domObserverOf } from "../src/progressive-build";
import { withMarksEditor } from "./marks-editor";
import { before, composeOnThePage, typeOnThePage } from "./page-input";
import { placeCaret, withDomGlobals } from "./paste";

function missingObserverMembers(view: EditorView): string[] {
  const observer = domObserverOf(view) as unknown as Record<string, unknown> | undefined;
  return ["flush", "forceFlush"].filter((name) => typeof observer?.[name] !== "function");
}

test("the editor's DOM observer has the members saveInputBeforeTeardown calls", async () => {
  await withMarksEditor("Alpha Bravo", ({ view }) => {
    expect(missingObserverMembers(view)).toEqual([]);
  });
});

test("a DOM observer without flush is one the row above refuses", () => {
  const view = { domObserver: { forceFlush() {} } } as unknown as EditorView;
  expect(missingObserverMembers(view)).toEqual(["flush"]);
});

interface AtSaved {
  composing: boolean;
  editor: string;
  shared: string;
}

function saveHeld(
  view: EditorView,
  ydoc: Y.Doc
): { atSaved: AtSaved[]; release: () => void; settled: () => boolean; done: Promise<void> } {
  const atSaved: AtSaved[] = [];
  const held = Promise.withResolvers<void>();
  let settled = false;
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
