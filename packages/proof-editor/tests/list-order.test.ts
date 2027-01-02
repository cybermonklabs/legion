import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yDocToProsemirrorJSON } from "y-prosemirror";
import * as Y from "yjs";
import type { ProofEditorHandle } from "../src/lib";
import { moveOutlineRange } from "../src/outliner-structure";
import { handleDrop, withTransfer } from "../src/transfers";
import { selectRange, selectTopLevel, startOfWords, withEditor } from "./block-id-paste-fixture";
import { press, pressKey, typeText } from "./marks-editor";
import {
  copySelection,
  endOfText,
  pasteEvent,
  placeCaret,
  replayDrag,
  withHTMLElementGlobal,
} from "./paste";
import { SHARED_UNDO, withTwoEditors } from "./two-editors";

function words(handle: ProofEditorHandle): string {
  return handle.getMarkdown().replace(/<\/?span[^>]*>/g, "");
}

function typeAfter(view: EditorView, text: string, letters: string): void {
  view.dom.focus();
  placeCaret(view, endOfText(view.state.doc, text));
  typeText(view, letters);
}

function blockIds(doc: Node): unknown[] {
  const ids: unknown[] = [];
  doc.descendants((node) => {
    if (node.isBlock) ids.push([node.type.name, node.attrs.blockId]);
  });
  return ids;
}

const LIST = "- one\n  1. two\n  2. three\n- four\n\nlast\n";

function outdentTwo(view: EditorView): void {
  typeAfter(view, "last", "!");
  placeCaret(view, endOfText(view.state.doc, "two"));
  expect(pressKey(view, "Shift-Tab").defaultPrevented).toBe(true);
}

const WAYS: Record<string, { lead: (view: EditorView) => void; markdown: string }> = {
  "moved up by its keys": {
    lead: (view) => expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(true),
    markdown: "* two\n  1. three\n* one\n* fourB\n\nlast!A\n",
  },
  "left first by the deletion of the item above it": {
    lead: (view) => {
      const first = view.state.doc.child(0).child(0);
      view.dispatch(view.state.tr.delete(1, 1 + first.nodeSize));
    },
    markdown: "* two\n  1. three\n* fourB\n\nlast!A\n",
  },
};

for (const [way, { lead, markdown }] of Object.entries(WAYS)) {
  test(`a numbered item ${way} leads a bullet list, and each page types on`, async () => {
    await withTwoEditors(
      LIST,
      ({ alice, aliceHandle, bob, bobHandle, sync }) => {
        outdentTwo(alice);
        lead(alice);
        sync();
        typeAfter(bob, "four", "B");
        sync();
        typeAfter(alice, "!", "A");
        sync();
        for (const handle of [aliceHandle, bobHandle]) expect(words(handle)).toBe(markdown);
      },
      SHARED_UNDO
    );
  });
}

function clickAfter(view: EditorView, text: string): void {
  view.dom.focus();
  const caret = TextSelection.create(view.state.doc, endOfText(view.state.doc, text));
  view.dispatch(view.state.tr.setSelection(caret).setMeta("pointer", true));
}

const EDITS: Record<string, { edit: (view: EditorView) => void; markdown: string }> = {
  "presses Enter in a paragraph": {
    edit(view) {
      clickAfter(view, "first");
      expect(pressKey(view, "Enter").defaultPrevented).toBe(true);
    },
    markdown: "first\n\n\n\nsecond\n\nthird word\n\n1. one\n2. two\n",
  },
  "deletes a paragraph": {
    edit: (view) => view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize)),
    markdown: "second\n\nthird word\n\n1. one\n2. two\n",
  },
};

for (const [what, { edit, markdown }] of Object.entries(EDITS)) {
  test(`a word typed above a numbered list stays in its paragraph when another page ${what} above it at that moment`, async () => {
    await withTwoEditors(
      "first\n\nsecond\n\nthird\n\n1. one\n2. two\n",
      ({ alice, aliceHandle, bob, bobHandle, sync }) => {
        edit(alice);
        clickAfter(bob, "third");
        typeText(bob, " word");
        sync();
        for (const handle of [aliceHandle, bobHandle]) expect(words(handle)).toBe(markdown);
      },
      SHARED_UNDO
    );
  });
}

const STORED: Record<string, { at: number; markdown: string; typed: string }> = {
  "at the start of a document": {
    at: 0,
    markdown: "- two\n- four\n\nlast\n",
    typed: "* twoB\n* four\n\nlastA\n",
  },
  "under a heading": {
    at: 1,
    markdown: "## Title\n\n- two\n\nlast\n",
    typed: "## Title\n\n* twoB\n\nlastA\n",
  },
};

for (const [place, { at, markdown, typed }] of Object.entries(STORED)) {
  test(`a stored bullet list ${place} whose first item is numbered takes a letter from each of two pages at once, and no other block changes`, async () => {
    await withTwoEditors(
      markdown,
      ({ alice, aliceHandle, bob, bobHandle, server, sync }) => {
        const ids = blockIds(alice.state.doc);
        typeAfter(alice, "last", "A");
        typeAfter(bob, "two", "B");
        sync();
        for (const handle of [aliceHandle, bobHandle]) expect(words(handle)).toBe(typed);
        const shared = alice.state.schema.nodeFromJSON(yDocToProsemirrorJSON(server));
        for (const doc of [alice.state.doc, bob.state.doc]) {
          expect(blockIds(doc)).toEqual(ids);
          expect(doc.toJSON()).toEqual(shared.toJSON());
        }
      },
      {
        ...SHARED_UNDO,
        store(server) {
          const list = server.getXmlFragment("prosemirror").get(at);
          const item = list instanceof Y.XmlElement ? list.get(0) : undefined;
          if (!(item instanceof Y.XmlElement)) throw new Error("the document holds no list there");
          item.setAttribute("label", "2.");
          item.setAttribute("listType", "ordered");
        },
      }
    );
  });
}

function selectItem(view: EditorView, text: string): void {
  const item = view.state.doc.resolve(endOfText(view.state.doc, text)).before(-1);
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, item)));
}

test("one numbered item, copied before any edit and pasted after a paragraph, is a numbered list, and one Undo takes it back", async () => {
  await withEditor("## Title\n\n4. one\n5. two\n\nafter\n", ({ handle, press, view }) => {
    selectItem(view, "two");
    const copy = copySelection(view);
    placeCaret(view, endOfText(view.state.doc, "after"));
    const before = words(handle);
    withHTMLElementGlobal(() => pasteEvent(view, copy));
    expect(words(handle)).toBe(`${before}\n1. two\n`);
    expect(before).toBe("## Title\n\n4. one\n5. two\n\nafter\n");
    press("Mod-z");
    expect(words(handle)).toBe(before);
  });
});

test("one numbered item, dragged out between two blocks, is a numbered list", async () => {
  await withEditor("1. one\n2. two\n\nafter\n\nend\n", ({ handle, view }) => {
    selectItem(view, "two");
    const after = endOfText(view.state.doc, "after") - "after".length - 1;
    withHTMLElementGlobal(() => replayDrag(view, true, () => ({ after })));
    expect(words(handle)).toBe("1. one\n\nafter\n\n1. two\n\nend\n");
  });
});

function storeAsNumbered(view: EditorView, text: string): void {
  const item = view.state.doc.resolve(endOfText(view.state.doc, text)).before(-1);
  view.dispatch(view.state.tr.setNodeAttribute(item, "listType", "ordered"));
}

const COPIES: Record<string, (view: EditorView) => void> = {
  "the item of a bullet list": (view) => selectItem(view, "two"),
  "a whole bullet list of one item": (view) => selectTopLevel(view, 0),
};

for (const [what, select] of Object.entries(COPIES)) {
  test(`${what} that is stored as numbered, copied and pasted after a paragraph, stays a bullet list`, async () => {
    await withEditor("- two\n\nend\n", ({ handle, view }) => {
      storeAsNumbered(view, "two");
      select(view);
      const copy = copySelection(view);
      placeCaret(view, endOfText(view.state.doc, "end"));
      withHTMLElementGlobal(() => pasteEvent(view, copy));
      expect(words(handle)).toBe("* two\n\nend\n\n* two\n");
    });
  });
}

test("a block dragged over a bullet list whose item is stored as numbered leaves it a bullet list", async () => {
  await withEditor("top\n\n- two\n\nend\n", ({ handle, view }) => {
    storeAsNumbered(view, "two");
    selectTopLevel(view, 0);
    const after = endOfText(view.state.doc, "end") - "end".length - 1;
    withHTMLElementGlobal(() => replayDrag(view, true, () => ({ after })));
    expect(words(handle)).toBe("* two\n\nend\n\ntop\n");
  });
});

test("a bullet list of one item that is stored as numbered, dragged by its handle, stays a bullet list", async () => {
  await withEditor("- two\n\nend\n", ({ handle, view }) => {
    storeAsNumbered(view, "two");
    const { doc, tr } = view.state;
    expect(moveOutlineRange(tr, 0, doc.child(0).nodeSize, doc.content.size)).toBe(true);
    view.dispatch(withTransfer(tr, handleDrop(view)));
    expect(words(handle)).toBe("end\n\n* two\n");
  });
});

test("two numbered items pasted into the empty first item of a bullet list are bullets", async () => {
  await withEditor("1. one\n2. two\n\nafter\n\n- x\n- four\n", ({ handle, view }) => {
    const from = endOfText(view.state.doc, "one") - "one".length;
    selectRange(view, from, endOfText(view.state.doc, "two"));
    const copy = copySelection(view);
    const empty = endOfText(view.state.doc, "x") - 1;
    view.dispatch(view.state.tr.delete(empty, empty + 1));
    placeCaret(view, empty);
    withHTMLElementGlobal(() => pasteEvent(view, copy));
    typeAfter(view, "four", "!");
    expect(words(handle)).toBe("1. one\n2. two\n\nafter\n\n* one\n* two\n* four!\n");
  });
});

const JOINS: Record<string, { join: (view: EditorView) => void; markdown: string }> = {
  pasted: {
    join(view) {
      selectItem(view, "two");
      const copy = copySelection(view);
      placeCaret(view, endOfText(view.state.doc, "x"));
      pasteEvent(view, copy);
    },
    markdown: "1. one\n2. two\n\nafter\n\n* x\n* two\n* y\n",
  },
  dropped: {
    join(view) {
      selectItem(view, "two");
      replayDrag(view, true, () => ({ after: startOfWords(view.state.doc, "x") - 2 }));
    },
    markdown: "1. one\n\nafter\n\n* x\n* two\n* y\n",
  },
};

for (const [how, { join, markdown }] of Object.entries(JOINS)) {
  test(`one numbered item ${how} at an item of a bullet list is a bullet`, async () => {
    await withEditor("1. one\n2. two\n\nafter\n\n- x\n- y\n", ({ handle, view }) => {
      withHTMLElementGlobal(() => join(view));
      expect(words(handle)).toBe(markdown);
    });
  });
}
