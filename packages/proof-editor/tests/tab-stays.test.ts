import { expect, jest, test } from "bun:test";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, yCursorPluginKey } from "y-prosemirror";
import { Awareness } from "y-protocols/awareness";
import * as Y from "yjs";

import { createHeadlessProof } from "../src/lib-headless.js";
import { keyEvent, withMarksEditor } from "./marks-editor";
import { withDomGlobals } from "./paste";

function send(view: EditorView, event: KeyboardEvent): KeyboardEvent {
  withDomGlobals(["KeyboardEvent"], () => view.dom.dispatchEvent(event));
  return event;
}

function withControl(key: string): KeyboardEvent {
  return new window.KeyboardEvent("keydown", {
    bubbles: true,
    cancelable: true,
    ctrlKey: true,
    key,
  });
}

function caretAfter(view: EditorView, words: string): void {
  let at = -1;
  view.state.doc.descendants((node, pos) => {
    const found = node.isText ? (node.text?.indexOf(words) ?? -1) : -1;
    if (found !== -1) at = pos + found + words.length;
  });
  if (at === -1) throw new Error(`the document holds no ${JSON.stringify(words)}`);
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
  view.dom.focus();
}

const LINE = "To leave the text, press Control+M, then Tab.";

function line(): string | undefined {
  return document.querySelector('[aria-live="polite"].proof-tab-stays')?.textContent;
}

function wordsAtTheCaret(view: EditorView): string {
  return view.state.selection.$head.parent.textContent;
}

const TABLE = "| A | B |\n| - | - |\n| one | two |\n";

for (const [place, markdown, words, keys] of [
  ["a paragraph", "Some words.\n", "words", ["Tab", "Shift-Tab"]],
  ["a heading", "# Some words\n", "words", ["Tab", "Shift-Tab"]],
  ["a quote", "> Some words.\n", "words", ["Tab", "Shift-Tab"]],
  ["code", "```\nsome code\n```\n", "code", ["Tab", "Shift-Tab"]],
  ["the last cell of a table", TABLE, "two", ["Tab"]],
  ["the first cell of a table", TABLE, "A", ["Shift-Tab"]],
  ["the first item of a list", "- First\n- Second\n", "First", ["Tab"]],
  ["an item of the outermost list", "- First\n- Second\n", "Second", ["Shift-Tab"]],
] as const) {
  for (const key of keys) {
    test(`${key} in ${place} changes nothing, does not leave the text and names the way out`, async () => {
      await withMarksEditor(markdown, ({ view }) => {
        caretAfter(view, words);
        expect(line(), "a screen reader knows the region before it speaks").toBe("");
        const before = view.state;
        const event = send(view, keyEvent(key));
        expect(event.defaultPrevented, "the browser may not move the focus").toBe(true);
        expect(view.state.doc.eq(before.doc)).toBe(true);
        expect(view.state.selection.eq(before.selection)).toBe(true);
        expect(line()).toBe(LINE);
      });
    });
  }
}

test("Tab and Shift+Tab go from cell to cell, and an item moves, without a line", async () => {
  await withMarksEditor(TABLE, ({ view }) => {
    caretAfter(view, "one");
    expect(send(view, keyEvent("Tab")).defaultPrevented).toBe(true);
    expect(wordsAtTheCaret(view)).toBe("two");
    expect(send(view, keyEvent("Shift-Tab")).defaultPrevented).toBe(true);
    expect(wordsAtTheCaret(view)).toBe("one");
    expect(line()).toBe("");
  });
  await withMarksEditor("- First\n- Second\n", ({ view }) => {
    caretAfter(view, "Second");
    const before = view.state.doc;
    expect(send(view, keyEvent("Tab")).defaultPrevented).toBe(true);
    expect(view.state.doc.eq(before)).toBe(false);
    expect(line()).toBe("");
  });
});

test("Tab over a selected block of a text that takes keys stays, as typing would replace the block", async () => {
  await withMarksEditor("First.\n\n---\n\nLast.\n", ({ view }) => {
    view.dispatch(
      view.state.tr.setSelection(
        NodeSelection.create(view.state.doc, view.state.doc.child(0).nodeSize)
      )
    );
    view.dom.focus();
    expect(send(view, keyEvent("Tab")).defaultPrevented).toBe(true);
    expect(view.state.selection instanceof NodeSelection).toBe(true);
    expect(line()).toBe(LINE);
    send(view, withControl("m"));
    expect(send(view, keyEvent("Tab")).defaultPrevented).toBe(false);
  });
});

for (const [place, markdown, words] of [
  ["a paragraph", "Some words.\n", "words"],
  ["a heading", "# Some words\n", "words"],
  ["a quote", "> Some words.\n", "words"],
  ["code", "```\nsome code\n```\n", "code"],
  ["the last cell of a table", TABLE, "two"],
  ["a list", "- First\n- Second\n", "Second"],
] as const) {
  for (const key of ["Tab", "Shift-Tab"] as const) {
    test(`Control+M and then ${key} leads out of ${place}`, async () => {
      await withMarksEditor(markdown, ({ view }) => {
        caretAfter(view, words);
        const before = view.state.doc;
        send(view, withControl("m"));
        expect(send(view, keyEvent(key)).defaultPrevented, "the browser moves the focus").toBe(
          false
        );
        expect(view.state.doc.eq(before)).toBe(true);
        expect(line()).toBe("");
      });
    });
  }
}

test("Tab leads out of a text that somebody only reads, and with a modifier it is the browser's", async () => {
  await withMarksEditor(
    "Some words.\n",
    ({ handle, view }) => {
      caretAfter(view, "words");
      expect(send(view, keyEvent("Tab")).defaultPrevented).toBe(false);
      expect(line()).toBe("");
      handle.setAccess("edit");
      expect(send(view, withControl("Tab")).defaultPrevented).toBe(false);
    },
    { access: "read" }
  );
});

test("the line goes away by itself, comes again with the next such Tab, and goes with the cursor and the editor", async () => {
  let region: Element | null = null;
  await withMarksEditor("Some words.\n", ({ view }) => {
    region = document.querySelector(".proof-tab-stays");
    expect(region?.isConnected).toBe(true);
    caretAfter(view, "words");
    jest.useFakeTimers();
    try {
      send(view, keyEvent("Tab"));
      jest.advanceTimersByTime(5_000);
      send(view, keyEvent("Tab"));
      expect(line(), "long enough to read").toBe(LINE);
      jest.advanceTimersByTime(4_000);
      expect(line(), "a second press does not lengthen it").toBe("");
      send(view, keyEvent("Tab"));
      expect(line()).toBe(LINE);
      view.dom.blur();
      expect(line()).toBe("");
      view.dom.focus();
      send(view, keyEvent("Tab"));
      expect(line()).toBe(LINE);
    } finally {
      jest.useRealTimers();
    }
  });
  expect((region as Element | null)?.isConnected).toBe(false);
});

test("the way out and its line outlast the plugin of the others' cursors, which an open editor adds a frame after its text", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  const awareness = new Awareness(ydoc);
  const frames: FrameRequestCallback[] = [];
  const nextFrame = globalThis.requestAnimationFrame;
  globalThis.requestAnimationFrame = (run) => frames.push(run);
  try {
    await withMarksEditor(
      ydoc,
      ({ view }) => {
        prosemirrorToYXmlFragment(
          parseMarkdown("Some words.\n"),
          ydoc.getXmlFragment("prosemirror")
        );
        caretAfter(view, "words");
        send(view, keyEvent("Tab"));
        const region = document.querySelector(".proof-tab-stays");
        send(view, withControl("m"));
        expect(yCursorPluginKey.get(view.state)).toBeUndefined();
        for (const run of frames.splice(0)) run(0);
        expect(yCursorPluginKey.get(view.state)).toBeDefined();
        expect(line()).toBe(LINE);
        expect(document.querySelector(".proof-tab-stays") === region).toBe(true);
        expect(send(view, keyEvent("Tab")).defaultPrevented, "the browser moves the focus").toBe(
          false
        );
      },
      { awareness }
    );
  } finally {
    globalThis.requestAnimationFrame = nextFrame;
    awareness.destroy();
  }
});
