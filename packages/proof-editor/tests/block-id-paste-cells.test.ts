import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import {
  blockOf,
  caretAtEndOf,
  cellIds,
  childElement,
  closedSlice,
  drawnHolders,
  everyBlock,
  holdersOf,
  idOf,
  inlineHtml,
  paragraph,
  peerUpdate,
  selectBlock,
  selectRange,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import {
  cellHolding,
  cutSelection,
  endOfText,
  pasteEvent,
  pasteHtml,
  selectCells,
  serializedSelection,
  withHTMLElementGlobal,
} from "./paste";

describe("a paste of a table's cells", () => {
  test("a cut of a whole table, pasted back after the emptied table is deleted, gives its table, rows and cells new ids", async () => {
    await withEditor("Alpha.\n\n| H1 | H2 |\n| --- | --- |\n| B1 | B2 |\n\nEnd.\n", ({ view }) => {
      const before = everyBlock(view.state.doc);
      const idsOf = (type: string) =>
        before.filter((block) => block.type === type).map((block) => block.id);
      const paragraphIds = new Map(
        before.filter((block) => block.type === "paragraph").map((block) => [block.text, block.id])
      );
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "H1"), cellHolding(doc, "B2"));
      const cut = cutSelection(view);
      const table = blockOf(view.state.doc, "").pos;
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, table)));
      view.dispatch(view.state.tr.deleteSelection());
      caretAtEndOf(view, "End.");
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["table", "H1H2B1B2"],
      ]);
      const after = everyBlock(view.state.doc);
      for (const type of ["table", "table_header_row", "table_row", "table_header", "table_cell"]) {
        for (const block of after.filter((found) => found.type === type)) {
          expect(idsOf(type), `the pasted ${type} ${block.text}`).not.toContain(block.id);
        }
      }
      for (const text of ["H1", "H2", "B1", "B2"]) {
        const pasted = after.find((block) => block.type === "paragraph" && block.text === text);
        expect(pasted?.id, `the paragraph ${text}`).toBe(paragraphIds.get(text));
      }
    });
  });

  test("a cut of a row's cells, pasted into another row, keeps the paragraphs' ids", async () => {
    await withEditor(
      "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n| C1 | C2 |\n",
      ({ view }) => {
        const cut1 = cellIds(view, "A1");
        const cut2 = cellIds(view, "A2");
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "A1"), cellHolding(doc, "A2"));
        const cut = cutSelection(view);
        selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
        withHTMLElementGlobal(() => pasteEvent(view, cut));

        expect(blocks(view.state.doc)).toEqual([["table", "H1H2A1A2C1C2"]]);
        const pasted1 = cellIds(view, "A1");
        const pasted2 = cellIds(view, "A2");
        expect(pasted1.paragraph).toBe(cut1.paragraph);
        expect(pasted2.paragraph).toBe(cut2.paragraph);
        expect(pasted1.cell).not.toBe(cut1.cell);
        expect(pasted2.cell).not.toBe(cut2.cell);

        selectCells(view, cellHolding(view.state.doc, "C1"), cellHolding(view.state.doc, "C2"));
        withHTMLElementGlobal(() => pasteEvent(view, cut));
        const rows = view.state.doc.firstChild;
        const third = rows?.child(3);
        expect(third?.textContent).toBe("A1A2");
        expect(third?.child(0).firstChild?.attrs.blockId).not.toBe(cut1.paragraph);
        expect(third?.child(1).firstChild?.attrs.blockId).not.toBe(cut2.paragraph);
      }
    );
  });

  test("a cut of a row's cells with no cut event, one holding an inline HTML node under the other's paragraph id, pasted into another row keeps that id on the paragraph alone", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n", ({ view, ydoc }) => {
      const moved = cellIds(view, "A2").paragraph;
      peerUpdate(ydoc, (fragment) => {
        const html = new Y.XmlElement("html");
        html.setAttribute("value", "X");
        html.setAttribute("blockId", moved);
        const a1 = childElement(childElement(childElement(fragment, 0), 1), 0);
        childElement(a1, 0).insert(0, [html]);
      });
      expect(inlineHtml(view.state.doc)).toEqual([["X", moved]]);
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "A1"), cellHolding(doc, "A2"));
      const cut = serializedSelection(view);
      view.dispatch(view.state.tr.deleteSelection().setMeta("uiEvent", "cut"));
      selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(cellIds(view, "A2").paragraph).toBe(moved);
      expect(drawnHolders(view, moved)).toEqual(["p"]);
      expect(inlineHtml(view.state.doc)).toEqual([["X", null]]);
    });
  });

  for (const [named, cut] of [
    ["with a cut event", cutSelection],
    [
      "with no cut event",
      (view: EditorView) => {
        const clipboard = serializedSelection(view);
        view.dispatch(view.state.tr.deleteSelection().setMeta("uiEvent", "cut"));
        return clipboard;
      },
    ],
  ] as const) {
    test(`a text cut ${named} across two cells of a table whose id the second cell's paragraph also holds, pasted onto two cells of another table once the first is gone, gives that id to no block, since the table kept it through the cut`, async () => {
      await withEditor(
        "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n\n| W1 | W2 |\n| --- | --- |\n| X1 | X2 |\n",
        ({ view, ydoc }) => {
          const k = cellIds(view, "A2").paragraph;
          peerUpdate(ydoc, (fragment) => childElement(fragment, 0).setAttribute("blockId", k));
          expect(holdersOf(view.state.doc, k)).toEqual(["H1H2A1A2", "A2"]);
          const a1 = cellHolding(view.state.doc, "A1");
          selectRange(view, a1 + 2, endOfText(view.state.doc, "A2"));
          const clipboard = cut(view);
          expect(holdersOf(view.state.doc, k)).toEqual(["H1H2"]);
          view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
          expect(holdersOf(view.state.doc, k)).toEqual([]);
          selectCells(view, cellHolding(view.state.doc, "X1"), cellHolding(view.state.doc, "X2"));
          withHTMLElementGlobal(() => pasteEvent(view, clipboard));

          expect(blocks(view.state.doc)).toEqual([["table", "W1W2A1A2"]]);
          expect(holdersOf(view.state.doc, k)).toEqual([]);
        }
      );
    });
  }

  test("a cut of three body rows keeps each paragraph's id", async () => {
    const rows = [1, 2, 3, 4, 5, 6].map((row) => `| r${row}a | r${row}b |`).join("\n");
    await withEditor(`| H1 | H2 |\n| --- | --- |\n${rows}\n`, ({ view }) => {
      const cut = ["r1a", "r1b", "r2a", "r2b", "r3a", "r3b"].map(
        (text) => cellIds(view, text).paragraph
      );
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "r1a"), cellHolding(doc, "r3b"));
      const clipboard = cutSelection(view);
      selectCells(view, cellHolding(view.state.doc, "r4a"), cellHolding(view.state.doc, "r6b"));
      withHTMLElementGlobal(() => pasteEvent(view, clipboard));

      const table = view.state.doc.firstChild;
      expect(table?.textContent).toBe("H1H2r1ar1br2ar2br3ar3b");
      const pasted = [4, 5, 6].flatMap((row) =>
        [0, 1].map((column) => table?.child(row).child(column).firstChild?.attrs.blockId)
      );
      expect(pasted).toEqual(cut);
    });
  });

  test("a cut of a header row and a body row keeps each paragraph's id", async () => {
    await withEditor(
      "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n| C1 | C2 |\n",
      ({ view }) => {
        const cut = ["H1", "H2", "A1", "A2"].map((text) => cellIds(view, text).paragraph);
        expect(new Set(cut).size).toBe(4);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "H1"), cellHolding(doc, "A2"));
        const clipboard = cutSelection(view);
        selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "C2"));
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        const table = view.state.doc.firstChild;
        expect(table?.textContent).toBe("H1H2A1A2");
        const pasted = [2, 3].flatMap((row) =>
          [0, 1].map((column) => table?.child(row).child(column).firstChild?.attrs.blockId)
        );
        expect(pasted).toEqual(cut);
      }
    );
  });

  test("a cut row pasted after another paste takes new ids", async () => {
    await withEditor(
      "Alpha.\n\n| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n\nEnd.\n",
      ({ view }) => {
        const cut = ["A1", "A2"].map((text) => cellIds(view, text).paragraph);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "A1"), cellHolding(doc, "A2"));
        const clipboard = cutSelection(view);
        caretAtEndOf(view, "End.");
        const other = closedSlice(view, [paragraph(view, "Other.", "o")]);
        pasteHtml(view, other.html, other.text);
        expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Other."]);
        selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        const pasted = ["A1", "A2"].map((text) => cellIds(view, text).paragraph);
        expect(pasted[0]).not.toBe(cut[0]);
        expect(pasted[1]).not.toBe(cut[1]);
      }
    );
  });

  test("a cut whole table pasted into another table's cells keeps its cells' and its paragraphs' ids", async () => {
    await withEditor(
      "| P1 | P2 |\n| --- | --- |\n| Q1 | Q2 |\n\n| W1 | W2 |\n| --- | --- |\n| X1 | X2 |\n",
      ({ view }) => {
        const cut = ["P1", "P2", "Q1", "Q2"].map((text) => cellIds(view, text));
        view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 0)));
        const clipboard = cutSelection(view);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "W1"), cellHolding(doc, "X2"));
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        expect(blocks(view.state.doc)).toEqual([["table", "P1P2Q1Q2"]]);
        const pasted = ["P1", "P2", "Q1", "Q2"].map((text) => cellIds(view, text));
        expect(pasted.map((ids) => ids.cell)).toEqual(cut.map((ids) => ids.cell));
        expect(pasted.map((ids) => ids.paragraph)).toEqual(cut.map((ids) => ids.paragraph));
      }
    );
  });

  test("a cut whole table pasted into another table's cells keeps each cell's paragraph id by its place, an empty cell's included", async () => {
    await withEditor(
      "| H1 | H2 |\n| --- | --- |\n| A1 |  |\n\n| W1 | W2 |\n| --- | --- |\n| X1 | X2 |\n",
      ({ view }) => {
        const paragraphIds = (table: ProseMirrorNode | null): unknown[][] => {
          const rows: unknown[][] = [];
          table?.forEach((row) => {
            const cells: unknown[] = [];
            row.forEach((cell) => {
              cells.push(cell.firstChild?.attrs.blockId);
            });
            rows.push(cells);
          });
          return rows;
        };
        const cut = paragraphIds(view.state.doc.firstChild);
        expect(view.state.doc.firstChild?.child(1).child(1).textContent).toBe("");
        expect(new Set(cut.flat().filter((id) => typeof id === "string" && id !== "")).size).toBe(
          4
        );
        view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 0)));
        const clipboard = cutSelection(view);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "W1"), cellHolding(doc, "X2"));
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        expect(blocks(view.state.doc)).toEqual([["table", "H1H2A1"]]);
        expect(paragraphIds(view.state.doc.firstChild)).toEqual(cut);
      }
    );
  });

  test("a cut cell pasted over two cells keeps its paragraph's id in the first alone", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n", ({ view }) => {
      expect(view.state.doc.firstChild?.childCount).toBe(3);
      const cut = cellIds(view, "A1").paragraph;
      const a1 = cellHolding(view.state.doc, "A1");
      selectCells(view, a1, a1);
      const clipboard = cutSelection(view);
      selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
      const selection = view.state.selection;
      expect(selection instanceof CellSelection).toBe(true);
      const selected: string[] = [];
      (selection as CellSelection).forEachCell((cell) => {
        selected.push(cell.textContent);
      });
      expect(selected).toEqual(["B1", "B2"]);
      withHTMLElementGlobal(() => pasteEvent(view, clipboard));

      const row = view.state.doc.firstChild?.child(2);
      expect(row?.textContent).toBe("A1A1");
      expect(row?.child(0).firstChild?.attrs.blockId).toBe(cut);
      expect(row?.child(1).firstChild?.attrs.blockId).not.toBe(cut);
    });
  });

  test("a cut paragraph pasted onto two selected cells keeps its id in the first alone", async () => {
    await withEditor("Delta.\n\n| x | y |\n| --- | --- |\n", ({ view }) => {
      const delta = idOf(view.state.doc, "Delta.");
      selectBlock(view, "Delta.");
      const clipboard = cutSelection(view);
      selectCells(view, cellHolding(view.state.doc, "x"), cellHolding(view.state.doc, "y"));
      withHTMLElementGlobal(() => pasteEvent(view, clipboard));

      const row = view.state.doc.firstChild?.firstChild;
      expect(row?.textContent).toBe("Delta.Delta.");
      expect(row?.child(0).firstChild?.attrs.blockId).toBe(delta);
      expect(row?.child(1).firstChild?.attrs.blockId).not.toBe(delta);
    });
  });

  test("a cut of a table's cells, one of whose paragraphs holds the table's id, pasted once the table is gone, gives that id to no block, since the table kept it through the cut", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| B1 | B2 |\n\nEnd.\n", ({ view, ydoc }) => {
      const tableId = view.state.doc.firstChild?.attrs.blockId as string;
      peerUpdate(ydoc, (fragment) => {
        const cell = childElement(childElement(childElement(fragment, 0), 0), 0);
        childElement(cell, 0).setAttribute("blockId", tableId);
      });
      expect(holdersOf(view.state.doc, tableId)).toEqual(["H1H2B1B2", "H1"]);
      const before = everyBlock(view.state.doc);
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "H1"), cellHolding(doc, "B2"));
      const clipboard = cutSelection(view);
      expect(holdersOf(view.state.doc, tableId)).toEqual([""]);
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 0)));
      view.dispatch(view.state.tr.deleteSelection());
      caretAtEndOf(view, "End.");
      withHTMLElementGlobal(() => pasteEvent(view, clipboard));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "End."],
        ["table", "H1H2B1B2"],
      ]);
      expect(holdersOf(view.state.doc, tableId)).toEqual([]);
      const structure = everyBlock(view.state.doc).filter((block) => block.type !== "paragraph");
      const old = new Set(before.map((block) => block.id));
      for (const block of structure) expect(old.has(block.id), block.type).toBe(false);
    });
  });
});
