import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { cellLineWidthsPlugin } from "../src/cell-line-widths-plugin";
import { typeText, withMarksEditor } from "./marks-editor";
import { documentTable, placeInCell, TABLE_ACTIONS, TABLE_DOCUMENT } from "./table-actions";

/**
 * The editor's cell boxes (`src/cell-line-widths-plugin.ts`) after an edit, against what a full
 * rebuild draws: one box for each table cell, at the end of that cell's content, and none
 * elsewhere. The plugin maps its boxes through each transaction and draws anew only the cells the
 * transaction's steps reached, so a box such a step should have added or dropped and did not
 * would leave its column with no narrowest width, or with two, and nothing on the page would say
 * so. Each row runs one kind of edit on the whole editor stack and reads the plugin's own state
 * and the boxes drawn in each cell.
 */

/** The class of a cell's box (`src/cell-line-widths.ts`). */
const BOX = "proof-cell-line";

/** Where a full rebuild puts the boxes of `doc`: the end of each cell's content. */
function cellEnds(doc: ProseMirrorNode): number[] {
  const ends: number[] = [];
  doc.descendants((node, position) => {
    const role = node.type.spec.tableRole;
    if (role !== "cell" && role !== "header_cell") return !node.inlineContent;
    ends.push(position + node.nodeSize - 1);
    return false;
  });
  return ends;
}

/** The positions of the plugin's boxes, read from its state. */
function boxes(view: EditorView): number[] {
  const drawn = cellLineWidthsPlugin.plugin().getState(view.state);
  if (!(drawn instanceof DecorationSet)) throw new Error("the cell boxes plugin holds no boxes");
  return drawn
    .find()
    .map((box) => box.from)
    .sort((one, other) => one - other);
}

/** One box for each cell, at its content's end, in the plugin's state and in each drawn cell. */
function expectOneBoxPerCell(view: EditorView, edit: string): void {
  expect(boxes(view), `${edit}: the boxes, one at each cell's content end`).toEqual(
    cellEnds(view.state.doc)
  );
  const cells = Array.from(view.dom.querySelectorAll("td, th"));
  expect(view.dom.querySelectorAll(`.${BOX}`), `${edit}: boxes drawn`).toHaveLength(cells.length);
  for (const cell of cells) {
    const own = Array.from(cell.children).filter((child) => child.classList.contains(BOX));
    expect(own, `${edit}: the boxes drawn in a cell`).toHaveLength(1);
    expect(cell.lastElementChild, `${edit}: a cell's box is its last child`).toBe(own[0] ?? null);
  }
}

test("a cell keeps its one box while the reader types in it", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ view }) => {
    expectOneBoxPerCell(view, "the document as loaded");
    placeInCell(view, 2, 1);
    typeText(view, "more words");
    expect(documentTable(view.state.doc).child(2).child(1).textContent).toBe("more wordsB2");
    expectOneBoxPerCell(view, "typing in a cell");
  });
});

test("a cell keeps its one box when its words are deleted", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ view }) => {
    placeInCell(view, 3, 0);
    const { $head } = view.state.selection;
    view.dispatch(view.state.tr.delete($head.start(), $head.end()));
    expect(documentTable(view.state.doc).child(3).child(0).textContent).toBe("");
    expectOneBoxPerCell(view, "deleting a cell's words");
  });
});

for (const action of TABLE_ACTIONS) {
  test(`each cell has one box after the table command ${action.name}`, async () => {
    await withMarksEditor(action.markdown, ({ view }) => {
      action.prepare?.(view);
      action.place(view);
      const before = cellEnds(view.state.doc).length;
      expect(action.run(view), `${action.name} ran`).toBe(true);
      expect(cellEnds(view.state.doc).length, `${action.name} changed the cells`).not.toBe(before);
      expectOneBoxPerCell(view, action.name);
    });
  });
}

test("each cell of a table inserted whole has one box", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ view }) => {
    const { doc } = view.state;
    view.dispatch(view.state.tr.insert(doc.content.size, documentTable(doc)));
    expect(cellEnds(view.state.doc)).toHaveLength(2 * cellEnds(doc).length);
    expectOneBoxPerCell(view, "inserting a whole table");
  });
});

test("no box is left when a whole table is deleted", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ view }) => {
    const { doc } = view.state;
    const at = doc.child(0).nodeSize;
    view.dispatch(view.state.tr.delete(at, at + documentTable(doc).nodeSize));
    expect(cellEnds(view.state.doc)).toEqual([]);
    expectOneBoxPerCell(view, "deleting a whole table");
  });
});

test("each cell has one box after the whole document is replaced", async () => {
  await withMarksEditor(TABLE_DOCUMENT, ({ handle, view }) => {
    handle.setMarkdown(
      "Intro\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 3 |\n\nBetween\n\n| D |\n| --- |\n| 4 |\n| 5 |\n"
    );
    expect(view.state.doc.child(0).textContent).toBe("Intro");
    expect(cellEnds(view.state.doc)).toHaveLength(9);
    expectOneBoxPerCell(view, "replacing the whole document");
  });
});
