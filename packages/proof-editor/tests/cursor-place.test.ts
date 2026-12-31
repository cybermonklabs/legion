import { expect, spyOn, test } from "bun:test";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";

import type { CursorPlace } from "../src/cursor-place";
import { cursorPlace } from "../src/cursor-place";
import { withMarksEditor } from "./marks-editor";

const FRAGMENT = "prosemirror";

function endOf(view: EditorView, words: string): number {
  let end = -1;
  view.state.doc.descendants((node, pos) => {
    const at = node.isText ? (node.text?.indexOf(words) ?? -1) : -1;
    if (at !== -1) end = pos + at + words.length;
  });
  if (end === -1) throw new Error(`the document holds no ${JSON.stringify(words)}`);
  return end;
}

function selectWords(view: EditorView, words: string): void {
  const end = endOf(view, words);
  view.dispatch(
    view.state.tr.setSelection(TextSelection.create(view.state.doc, end - words.length, end))
  );
}

async function placeIn(
  markdown: string,
  select: (view: EditorView) => void
): Promise<{ copy: Y.Doc; place: CursorPlace }> {
  const copy = new Y.Doc();
  let place: CursorPlace | undefined;
  await withMarksEditor(markdown, ({ view, ydoc }) => {
    select(view);
    place = JSON.parse(JSON.stringify(cursorPlace(view)));
    Y.applyUpdate(copy, Y.encodeStateAsUpdate(ydoc));
  });
  if (place === undefined) throw new Error("the editor gave no place");
  return { copy, place };
}

function paragraph(text: string): Y.XmlElement {
  const element = new Y.XmlElement("paragraph");
  element.insert(0, [new Y.XmlText(text)]);
  return element;
}

const THREE = "First line.\n\nMiddle line.\n\nLast line.\n";

for (const [name, words, collapsed] of [
  ["a caret at the end of a line", "Middle line.", true],
  ["a caret in a line", "Middle", true],
  ["a selection", "dle li", false],
] as const) {
  test(`${name} comes back in an editor over another copy of the document, moved by what others wrote`, async () => {
    const { copy, place } = await placeIn(THREE, (view) => {
      selectWords(view, words);
      if (collapsed) {
        const { doc, selection } = view.state;
        view.dispatch(view.state.tr.setSelection(TextSelection.create(doc, selection.to)));
      }
    });
    copy.getXmlFragment(FRAGMENT).insert(0, [paragraph("Written by somebody else.")]);
    await withMarksEditor(copy, ({ handle, view }) => {
      expect(handle.returnCursor(place, { reveal: true })).toBe(true);
      const end = endOf(view, words);
      expect(view.state.selection.toJSON()).toEqual({
        anchor: collapsed ? end : end - words.length,
        head: end,
        type: "text",
      });
      expect(view.hasFocus()).toBe(true);
    });
  });
}

test("the page scrolls to a returned cursor only where its host asks for that", async () => {
  const { copy, place } = await placeIn(THREE, (view) => selectWords(view, "Middle"));
  await withMarksEditor(copy, ({ handle, view }) => {
    const dispatch = spyOn(view, "dispatch");
    expect(handle.returnCursor(place, { reveal: false })).toBe(true);
    expect(handle.returnCursor(place, { reveal: true })).toBe(true);
    const selected = dispatch.mock.calls.filter(([tr]) => tr.selectionSet);
    expect(selected.map(([tr]) => tr.scrolledIntoView)).toEqual([false, true]);
    dispatch.mockRestore();
  });
});

test("a selected block comes back", async () => {
  const { copy, place } = await placeIn("First line.\n\n---\n\nLast line.\n", (view) => {
    view.dispatch(
      view.state.tr.setSelection(
        NodeSelection.create(view.state.doc, view.state.doc.child(0).nodeSize)
      )
    );
  });
  await withMarksEditor(copy, ({ handle, view }) => {
    expect(handle.returnCursor(place, { reveal: true })).toBe(true);
    const { selection } = view.state;
    expect(selection instanceof NodeSelection && selection.node.type.name).toBe("hr");
  });
});

test("a cursor whose paragraph somebody deleted does not come back, and the editor takes no focus", async () => {
  const { copy, place } = await placeIn(THREE, (view) => selectWords(view, "Middle"));
  copy.getXmlFragment(FRAGMENT).delete(1, 1);
  await withMarksEditor(copy, ({ handle, view }) => {
    const before = view.state.selection.toJSON();
    expect(handle.returnCursor(place, { reveal: true })).toBe(false);
    expect(view.state.selection.toJSON()).toEqual(before);
    expect(view.hasFocus()).toBe(false);
  });
});

test("a cursor in words that the document never got does not come back", async () => {
  const { copy, place } = await placeIn(THREE, (view) => {
    view.dispatch(view.state.tr.insert(0, view.state.schema.nodes.paragraph.create()));
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1)));
  });
  const without = new Y.Doc();
  without.getXmlFragment(FRAGMENT).insert(0, [paragraph("Another document.")]);
  copy.destroy();
  await withMarksEditor(without, ({ handle, view }) => {
    expect(handle.returnCursor(place, { reveal: true })).toBe(false);
    expect(view.hasFocus()).toBe(false);
  });
});

test("a read-only editor takes no cursor back", async () => {
  const { copy, place } = await placeIn(THREE, (view) => selectWords(view, "Middle"));
  await withMarksEditor(
    copy,
    ({ handle }) => {
      expect(handle.returnCursor(place, { reveal: true })).toBe(false);
      handle.setAccess("edit");
      expect(handle.returnCursor(place, { reveal: true })).toBe(true);
    },
    { access: "read" }
  );
});
