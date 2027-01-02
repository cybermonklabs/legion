import { expect, test } from "bun:test";
import { AllSelection, NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";

import type { CursorPlace, CursorReturn } from "../src/cursor-place";
import { cursorPlace, returnCursor } from "../src/cursor-place";
import type { ProofEditorHandle } from "../src/lib";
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
  select: (view: EditorView, handle: ProofEditorHandle) => void
): Promise<{ copy: Y.Doc; place: CursorPlace }> {
  const copy = new Y.Doc();
  let place: CursorPlace | undefined;
  await withMarksEditor(markdown, ({ handle, view, ydoc }) => {
    select(view, handle);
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
      expect(handle.returnCursor(place, { reveal: true })).toBe("back");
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
    const { dispatch } = view;
    const selected: { focused: boolean; scrolls: boolean }[] = [];
    view.dispatch = (tr) => {
      if (tr.selectionSet)
        selected.push({ focused: view.hasFocus(), scrolls: tr.scrolledIntoView });
      dispatch(tr);
    };
    for (const reveal of [false, true]) {
      view.dom.blur();
      expect(handle.returnCursor(place, { reveal })).toBe("back");
    }
    expect(selected, "an editor without the focus scrolls to no selection").toEqual([
      { focused: true, scrolls: false },
      { focused: true, scrolls: true },
    ]);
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
    expect(handle.returnCursor(place, { reveal: true })).toBe("back");
    const { selection } = view.state;
    expect(selection instanceof NodeSelection && selection.node.type.name).toBe("hr");
  });
});

test("a cursor whose paragraph somebody deleted does not come back, and the editor takes no focus", async () => {
  const { copy, place } = await placeIn(THREE, (view) => selectWords(view, "Middle"));
  copy.getXmlFragment(FRAGMENT).delete(1, 1);
  await withMarksEditor(copy, ({ handle, view }) => {
    const before = view.state.selection.toJSON();
    expect(handle.returnCursor(place, { reveal: true })).toBe("gone");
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
    expect(handle.returnCursor(place, { reveal: true })).toBe("gone");
    expect(view.hasFocus()).toBe(false);
  });
});

test("a read-only editor takes no cursor back", async () => {
  const { copy, place } = await placeIn(THREE, (view) => selectWords(view, "Middle"));
  await withMarksEditor(
    copy,
    ({ handle }) => {
      expect(handle.returnCursor(place, { reveal: true })).toBe("later");
      handle.setAccess("edit");
      expect(handle.returnCursor(place, { reveal: true })).toBe("back");
    },
    { access: "read" }
  );
});

function elementAt(copy: Y.Doc, index: number): Y.XmlElement {
  const element = copy.getXmlFragment(FRAGMENT).get(index);
  if (!(element instanceof Y.XmlElement)) throw new Error(`the copy has no block ${index}`);
  return element;
}

function swapBlocksAsAnUploadDoes(copy: Y.Doc, first: number, second: number): void {
  const blocks = [elementAt(copy, first), elementAt(copy, second)].map((element) => {
    const text = element.get(0);
    if (!(text instanceof Y.XmlText)) throw new Error("the block holds no text");
    return { element, id: element.getAttribute("blockId") ?? "", text, words: text.toString() };
  });
  const [one, other] = blocks;
  if (one === undefined || other === undefined) throw new Error("there are two blocks");
  copy.transact(() => {
    for (const [into, from] of [
      [one, other],
      [other, one],
    ] as const) {
      into.element.setAttribute("blockId", from.id);
      into.text.delete(0, into.text.length);
      into.text.insert(0, from.words);
    }
  });
}

async function comesBackNowhere(copy: Y.Doc, place: CursorPlace): Promise<void> {
  await withMarksEditor(copy, ({ handle, view }) => {
    const before = view.state.selection.toJSON();
    expect(handle.returnCursor(place, { reveal: true })).toBe("gone");
    expect(view.state.selection.toJSON()).toEqual(before);
    expect(view.hasFocus()).toBe(false);
  });
}

test("a cursor does not come back in another block that an upload wrote into its element", async () => {
  const { copy, place } = await placeIn(THREE, (view) => selectWords(view, "Middle line."));
  swapBlocksAsAnUploadDoes(copy, 1, 2);
  await comesBackNowhere(copy, place);
});

test("a selected block that somebody deleted does not come back as the next one", async () => {
  const { copy, place } = await placeIn("First line.\n\n---\n\n---\n\nLast line.\n", (view) => {
    const { doc } = view.state;
    view.dispatch(view.state.tr.setSelection(NodeSelection.create(doc, doc.child(0).nodeSize)));
  });
  copy.getXmlFragment(FRAGMENT).delete(1, 1);
  await comesBackNowhere(copy, place);
});

test("a selected picture that somebody deleted does not come back as the next one in its paragraph", async () => {
  const pictures = "![One](https://example.com/1.png)![Two](https://example.com/2.png)\n";
  const select = (view: EditorView) =>
    view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 1)));
  const kept = await placeIn(pictures, select);
  await withMarksEditor(kept.copy, ({ handle, view }) => {
    expect(handle.returnCursor(kept.place, { reveal: true })).toBe("back");
    expect(view.state.selection.toJSON()).toEqual({ anchor: 1, type: "node" });
  });

  const cut = await placeIn(pictures, select);
  elementAt(cut.copy, 0).delete(0, 1);
  await comesBackNowhere(cut.copy, cut.place);
});

test("a selected picture after a word comes back, and not as the next one once it is deleted", async () => {
  const pictures = "Word![One](https://example.com/1.png)![Two](https://example.com/2.png)\n";
  const select = (view: EditorView) =>
    view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 5)));
  const kept = await placeIn(pictures, select);
  await withMarksEditor(kept.copy, ({ handle, view }) => {
    expect(handle.returnCursor(kept.place, { reveal: true })).toBe("back");
    expect(view.state.selection.toJSON()).toEqual({ anchor: 5, type: "node" });
  });

  const cut = await placeIn(pictures, select);
  elementAt(cut.copy, 0).delete(1, 1);
  await comesBackNowhere(cut.copy, cut.place);
});

test("a selected picture without a title, which the page read from Markdown, comes back", async () => {
  const { copy, place } = await placeIn("old\n", (view, handle) => {
    handle.setMarkdown("see ![One](https://example.com/1.png) end\n");
    expect(view.state.doc.nodeAt(5)?.attrs.title).toBeNull();
    view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 5)));
  });
  await withMarksEditor(copy, ({ handle, view }) => {
    expect(view.state.doc.nodeAt(5)?.attrs.title).toBe("");
    expect(handle.returnCursor(place, { reveal: true })).toBe("back");
    expect(view.state.selection.toJSON()).toEqual({ anchor: 5, type: "node" });
  });
});

test("a selected picture that somebody moved behind the next one does not come back as that one", async () => {
  const pictures = "see ![One](https://example.com/1.png)![Two](https://example.com/2.png) there\n";
  const { copy, place } = await placeIn(pictures, (view) =>
    view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 5)))
  );
  await withMarksEditor(copy, ({ view }) => {
    const one = view.state.doc.nodeAt(5);
    if (one === null) throw new Error("the line holds no picture");
    view.dispatch(view.state.tr.insert(7, one).delete(5, 6));
  });
  await comesBackNowhere(copy, place);
});

const TABLE = "| One | Two |\n| - | - |\n| a | b |\n| c | d |\n";

function selectCells(view: EditorView, from: string, to: string): void {
  const cellOf = (words: string) => {
    const $at = view.state.doc.resolve(endOf(view, words));
    return $at.before($at.depth - 1);
  };
  view.dispatch(
    view.state.tr.setSelection(CellSelection.create(view.state.doc, cellOf(from), cellOf(to)))
  );
}

test("a selection of cells comes back as one, and not once one of its ends is deleted", async () => {
  const kept = await placeIn(TABLE, (view) => selectCells(view, "a", "d"));
  await withMarksEditor(kept.copy, ({ handle, view }) => {
    expect(handle.returnCursor(kept.place, { reveal: true })).toBe("back");
    const { selection } = view.state;
    if (!(selection instanceof CellSelection)) throw new Error("the selection is none of cells");
    const words: string[] = [];
    selection.forEachCell((cell) => words.push(cell.textContent));
    expect(words).toEqual(["a", "b", "c", "d"]);
  });

  const cut = await placeIn(TABLE, (view) => selectCells(view, "a", "d"));
  elementAt(cut.copy, 0).delete(2, 1);
  await comesBackNowhere(cut.copy, cut.place);
});

test("the whole document comes back selected only while it is the same from its first block to its last", async () => {
  const all = (view: EditorView) =>
    view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
  const kept = await placeIn(THREE, all);
  await withMarksEditor(kept.copy, ({ handle, view }) => {
    expect(handle.returnCursor(kept.place, { reveal: true })).toBe("back");
    expect(view.state.selection).toBeInstanceOf(AllSelection);
  });

  const longer = await placeIn(THREE, all);
  longer.copy.getXmlFragment(FRAGMENT).insert(0, [paragraph("Written by somebody else.")]);
  await comesBackNowhere(longer.copy, longer.place);

  const other = await placeIn(THREE, all);
  other.copy.getXmlFragment(FRAGMENT).delete(0, 3);
  other.copy.getXmlFragment(FRAGMENT).insert(0, [paragraph("Another text.")]);
  await comesBackNowhere(other.copy, other.place);
});

const LONG = Array.from({ length: 400 }, (_, index) => `Line ${index} of the plan.`).join("\n\n");

interface Drawing {
  readonly drawn: number;
  readonly of: CursorReturn;
}

async function returnedWhileDrawing(
  copy: Y.Doc,
  place: CursorPlace,
  {
    after,
    afterBuild,
  }: {
    after?: (batchesDone: number, view: EditorView) => void;
    afterBuild?: (view: EditorView) => void;
  } = {}
): Promise<Drawing[]> {
  const batches: Drawing[] = [];
  let view: EditorView | undefined;
  await withMarksEditor(copy, ({ view: whole }) => afterBuild?.(whole), {
    beforeBuild: (made) => {
      view = made;
    },
    betweenBatches: async (batchesDone) => {
      if (view !== undefined) after?.(batchesDone, view);
    },
    onBatch: () => () => {
      if (view === undefined || view.hasFocus()) return;
      const of = returnCursor(view, place, { reveal: true });
      batches.push({ drawn: view.state.doc.childCount, of });
    },
  });
  return batches;
}

test("a cursor comes back in a text that is still being drawn, with the batch that draws its block", async () => {
  const { copy, place } = await placeIn(LONG, (view) => selectWords(view, "Line 8 of"));
  const batches = await returnedWhileDrawing(copy, place, {
    afterBuild: (view) => {
      expect(view.state.doc.childCount).toBe(400);
      const { from, to } = view.state.selection;
      expect(view.state.doc.textBetween(from, to), "the later batches leave it").toBe("Line 8 of");
      expect(view.hasFocus()).toBe(true);
    },
  });
  expect(batches.map(({ of }) => of)).toEqual(["later", "back"]);
  expect(batches[1]?.drawn).toBeLessThan(400);
});

test("a cursor that a half-drawn text loses comes back in the next one", async () => {
  const first = await placeIn(LONG, (view) => selectWords(view, "Line 3 of"));
  const next = new Y.Doc();
  let place: CursorPlace | undefined;
  await returnedWhileDrawing(first.copy, first.place, {
    after: (batchesDone, view) => {
      if (batchesDone !== 1) return;
      view.dispatch(view.state.tr.insertText("Typed", view.state.selection.from));
      selectWords(view, "Typed");
      place = JSON.parse(JSON.stringify(cursorPlace(view)));
      Y.applyUpdate(next, Y.encodeStateAsUpdate(first.copy));
    },
  });
  if (place === undefined) throw new Error("the half-drawn text gave no place");
  const batches = await returnedWhileDrawing(next, place, {
    afterBuild: ({ state }) => {
      expect(state.doc.textBetween(state.selection.from, state.selection.to)).toBe("Typed");
    },
  });
  expect(batches.map(({ of }) => of)).toEqual(["back"]);
});

test("a cursor whose block somebody deletes while the text is drawn is gone, also before the text is drawn up to there", async () => {
  const { copy, place } = await placeIn(LONG, (view) => selectWords(view, "Line 390 of"));
  const batches = await returnedWhileDrawing(copy, place, {
    after: (batchesDone) => {
      if (batchesDone === 1) copy.getXmlFragment(FRAGMENT).delete(390, 1);
    },
    afterBuild: (view) => expect(view.hasFocus()).toBe(false),
  });
  expect(batches[0]?.of).toBe("later");
  expect(batches[1]?.of).toBe("gone");
  expect(batches[1]?.drawn).toBeLessThan(390);
  expect(new Set(batches.slice(1).map(({ of }) => of))).toEqual(new Set(["gone"]));
});

for (const [name, select] of [
  ["everything", (view: EditorView) => new AllSelection(view.state.doc)],
  ["a block", (view: EditorView) => NodeSelection.create(view.state.doc, 0)],
] as const) {
  test(`${name} that was selected comes back only once the text is drawn`, async () => {
    const { copy, place } = await placeIn(`---\n\n${LONG}`, (view) =>
      view.dispatch(view.state.tr.setSelection(select(view)))
    );
    const batches = await returnedWhileDrawing(copy, place, {
      afterBuild: (view) => {
        expect(returnCursor(view, place, { reveal: true })).toBe("back");
        expect(view.state.selection.eq(select(view))).toBe(true);
      },
    });
    expect(new Set(batches.map(({ of }) => of))).toEqual(new Set(["later"]));
  });
}
