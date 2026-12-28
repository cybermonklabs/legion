import { describe, expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { AllSelection, NodeSelection } from "@milkdown/kit/prose/state";
import { deleteRow } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { blockIdOf } from "../src/editor/schema/block-ids";
import {
  BLOCKS,
  BY,
  blockOf,
  CALLOUT,
  caretAtEndOf,
  caretAtTheEnd,
  DIRECTIVE,
  DOCUMENT,
  everyBlock,
  holdersOf,
  idOf,
  idOfType,
  inlineHtml,
  inputOf,
  selectBlock,
  selectRange,
  startOfWords,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import {
  type Clipboard,
  cellHolding,
  copySelection,
  cutSelection,
  endOfText,
  pasteEvent,
  placeCaret,
  selectCells,
  tableRows,
  withDomGlobals,
  withHTMLElementGlobal,
} from "./paste";

const GRID = "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n";
const THREE_ROWS = "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n| C1 | C2 |\n";
const CELL_BESIDE = "Other.\n\n| H1 | H2 |\n| --- | --- |\n| Alpha | B2 |\n";
const DECISION =
  "Lead.\n\n:::plan_task{#t1}\nBuild it.\n:::\n\n::::decision{#d1}\nWe chose.\n\n:::reading{#r1}\nFirst.\n:::\n\n:::reading{#r2}\nSecond.\n:::\n::::\n";

function commentOnText(view: EditorView, text: string): string {
  const to = endOfText(view.state.doc, text);
  return comment(view, text, BY, "", { from: to - text.length, to }).id as string;
}

function tableOf(view: EditorView, nth = 0): ProseMirrorNode {
  const tables: ProseMirrorNode[] = [];
  view.state.doc.forEach((node) => {
    if (node.type.spec.tableRole === "table") tables.push(node);
  });
  const table = tables[nth];
  if (table === undefined) throw new Error(`the document holds no table ${nth}`);
  return table;
}

function rowOf(view: EditorView, row: number, nth = 0): ProseMirrorNode {
  return tableOf(view, nth).child(row);
}

function cellIdsAt(
  view: EditorView,
  row: number,
  column: number,
  nth = 0
): { cell: string | null; paragraph: string | null } {
  const cell = rowOf(view, row, nth).child(column);
  return { cell: blockIdOf(cell), paragraph: cell.firstChild ? blockIdOf(cell.firstChild) : null };
}

function idsIn(view: EditorView): Set<string> {
  return new Set(everyBlock(view.state.doc).map((block) => block.id));
}

function selectCellsOf(view: EditorView, from: string, to: string): void {
  const { doc } = view.state;
  selectCells(view, cellHolding(doc, from), cellHolding(doc, to));
}

function paste(view: EditorView, clipboard: Clipboard): void {
  withHTMLElementGlobal(() => pasteEvent(view, clipboard));
}

function holdShift(view: EditorView, keyCode: number): void {
  inputOf(view).shiftKey = true;
  inputOf(view).lastKeyCode = keyCode;
}

function withPageEvents<T>(run: () => T): T {
  return withDomGlobals(["HTMLElement", "ClipboardEvent"], run);
}

function typedNodeAt(view: EditorView, type: string, text: string): number {
  let found: number | undefined;
  view.state.doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (node.type.name === type && node.textContent === text) found = pos;
    return true;
  });
  if (found === undefined) throw new Error(`no ${type} reads ${JSON.stringify(text)}`);
  return found;
}

function typesIn(view: EditorView): Set<string> {
  const types = new Set<string>();
  view.state.doc.descendants((node) => {
    types.add(node.type.name);
    return true;
  });
  return types;
}

describe("a whole paragraph pasted into a cell's text", () => {
  for (const [name, transfer] of [
    ["copy", copySelection],
    ["cut", cutSelection],
  ] as const) {
    const source: [string, string][] = name === "copy" ? [["paragraph", "Other."]] : [];
    test(`a ${name} of a whole paragraph pasted at the end of a cell's text stays in the cell, which keeps its ids`, async () => {
      await withEditor(CELL_BESIDE, ({ view }) => {
        const other = idOf(view.state.doc, "Other.");
        const cell = cellIdsAt(view, 1, 0);
        selectBlock(view, "Other.");
        const clipboard = transfer(view);
        expect(clipboard.html).toContain('data-pm-slice="0 0 []"');
        caretAtEndOf(view, "Alpha");
        paste(view, clipboard);

        expect(blocks(view.state.doc)).toEqual([...source, ["table", "H1H2AlphaOther.B2"]]);
        expect(cellIdsAt(view, 1, 0)).toEqual(cell);
        expect(holdersOf(view.state.doc, other)).toEqual(name === "copy" ? ["Other."] : []);
      });
    });

    test(`a ${name} of a whole paragraph pasted in the middle of a cell's text stays in the cell, which keeps its ids`, async () => {
      await withEditor(CELL_BESIDE, ({ view }) => {
        const other = idOf(view.state.doc, "Other.");
        const cell = cellIdsAt(view, 1, 0);
        selectBlock(view, "Other.");
        const clipboard = transfer(view);
        placeCaret(view, startOfWords(view.state.doc, "Alpha") + 2);
        paste(view, clipboard);

        expect(blocks(view.state.doc)).toEqual([...source, ["table", "H1H2AlOther.phaB2"]]);
        expect(cellIdsAt(view, 1, 0)).toEqual(cell);
        expect(holdersOf(view.state.doc, other)).toEqual(name === "copy" ? ["Other."] : []);
      });
    });
  }
});

describe("the copy's plain text", () => {
  test("a copy of a whole reading writes its directive with its written id", async () => {
    await withEditor(DECISION, ({ view }) => {
      const reading = typedNodeAt(view, "reading", "First.");
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, reading)));
      expect(copySelection(view).text).toBe(":::reading{#r1}\nFirst.\n:::\n");
    });
  });

  test("words copied from a paragraph across a whole plan task into a decision's second reading write the task's and the first reading's directives with their written ids", async () => {
    await withEditor(DECISION, ({ view }) => {
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "ad."), startOfWords(doc, "Second.") + 3);
      expect(copySelection(view).text).toBe(
        "ad.\n\n:::plan_task{#t1}\nBuild it.\n:::\n\nWe chose.\n\n:::reading{#r1}\nFirst.\n:::\n\nSec\n"
      );
    });
  });
});

describe("a grid paste over a short row", () => {
  test("a copy of both header cells of a table loaded with a short row, pasted at the short row's one cell, brings the header's comment into no pasted cell", async () => {
    await withEditor("", ({ handle, view }) => {
      handle.setMarkdown(
        '| H | <span data-proof="comment" data-id="c1" data-by="bob">Q</span> |\n| --- | --- |\n| x |\n'
      );
      expect([rowOf(view, 0).childCount, rowOf(view, 1).childCount]).toEqual([2, 1]);
      expect(markedText(rowOf(view, 0), "c1")).toBe("Q");
      selectCellsOf(view, "H", "Q");
      const copied = copySelection(view);
      placeCaret(view, endOfText(view.state.doc, "x"));
      expect(rowOf(view, 1).childCount).toBe(1);
      paste(view, copied);

      expect(rowOf(view, 1).textContent).toBe("HQ");
      expect(markedText(rowOf(view, 0), "c1")).toBe("Q");
      expect(markedText(rowOf(view, 1), "c1")).toBe("");
    });
  });
});

describe("a paste that carries no clipboard data", () => {
  test("view.pasteHTML onto selected cells of a copy of commented cells gives the copies new ids and brings the comment into no pasted cell", async () => {
    await withEditor(GRID, ({ view }) => {
      const id = commentOnText(view, "A2");
      selectCellsOf(view, "A1", "A2");
      const copied = copySelection(view);
      const before = idsIn(view);
      selectCellsOf(view, "B1", "B2");
      withPageEvents(() => view.pasteHTML(copied.html));

      expect(rowOf(view, 2).textContent).toBe("A1A2");
      for (const column of [0, 1]) {
        const pasted = cellIdsAt(view, 2, column);
        expect(before.has(pasted.paragraph ?? ""), `the pasted paragraph ${column}`).toBe(false);
      }
      expect(markedText(rowOf(view, 1), id)).toBe("A2");
      expect(markedText(rowOf(view, 2), id)).toBe("");
    });
  });

  test("view.pasteText of a cut typed block's Markdown parses it and keeps the block's id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      selectBlock(view, "Mine.");
      const { text } = cutSelection(view);
      caretAtTheEnd(view);
      withPageEvents(() => view.pasteText(text));

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Mine."]]);
      expect(idOf(view.state.doc, "Mine.")).toBe("k");
    });
  });

  test("view.pasteHTML of a cut's HTML within 50 ms of a drag that dropped nothing is the cut's move, which keeps the block's id and its comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const id = commentOnText(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const { html } = cutSelection(view);
      caretAtEndOf(view, "End.");
      view.dragging = { slice: view.state.selection.content(), move: true };
      try {
        withPageEvents(() => view.pasteHTML(html));
      } finally {
        view.dragging = null;
      }

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });

  test("view.pasteHTML of a cut's HTML with a clipboard event holding it, during a drag, is the cut's move, which keeps the block's id and its comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const id = commentOnText(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const { html, text } = cutSelection(view);
      caretAtEndOf(view, "End.");
      view.dragging = { slice: view.state.selection.content(), move: true };
      try {
        withPageEvents(() => {
          const clipboardData = new window.DataTransfer();
          clipboardData.setData("text/html", html);
          clipboardData.setData("text/plain", text);
          view.pasteHTML(html, new window.ClipboardEvent("paste", { clipboardData }));
        });
      } finally {
        view.dragging = null;
      }

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });
});

describe("a grid paste", () => {
  test("a copy of two cells pasted onto two other selected cells gives the copies new ids, and the copied cells keep theirs and their comment", async () => {
    await withEditor(GRID, ({ view }) => {
      const id = commentOnText(view, "A2");
      const source = [cellIdsAt(view, 1, 0), cellIdsAt(view, 1, 1)];
      selectCellsOf(view, "A1", "A2");
      const copied = copySelection(view);
      const before = idsIn(view);
      selectCellsOf(view, "B1", "B2");
      paste(view, copied);

      expect(tableRows(view.state.doc).slice(1)).toEqual([
        ["table_cell:A1", "table_cell:A2"],
        ["table_cell:A1", "table_cell:A2"],
      ]);
      expect([cellIdsAt(view, 1, 0), cellIdsAt(view, 1, 1)]).toEqual(source);
      for (const column of [0, 1]) {
        const pasted = cellIdsAt(view, 2, column);
        expect(before.has(pasted.cell ?? ""), `the pasted cell ${column}`).toBe(false);
        expect(before.has(pasted.paragraph ?? ""), `the pasted paragraph ${column}`).toBe(false);
      }
      expect(markedText(rowOf(view, 1), id)).toBe("A2");
      expect(markedText(rowOf(view, 2), id)).toBe("");
    });
  });

  test("a saved copy of a row pasted onto selected cells once the row is deleted gives the copies new ids and no comment", async () => {
    await withEditor(GRID, ({ view }) => {
      const id = commentOnText(view, "A2");
      const source = [cellIdsAt(view, 1, 0), cellIdsAt(view, 1, 1)].flatMap((ids) => [
        ids.cell,
        ids.paragraph,
      ]);
      selectCellsOf(view, "A1", "A2");
      const copied = copySelection(view);
      placeCaret(view, endOfText(view.state.doc, "A1"));
      deleteRow(view.state, view.dispatch);
      expect(tableRows(view.state.doc)).toHaveLength(2);
      selectCellsOf(view, "B1", "B2");
      paste(view, copied);

      expect(rowOf(view, 1).textContent).toBe("A1A2");
      for (const held of source) expect(holdersOf(view.state.doc, held ?? "")).toEqual([]);
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  test("a copied grid pasted back at a caret over the cells it copied gives them new ids, and the comment stays where it stood", async () => {
    await withEditor("| Left | Q | Tail |\n| --- | --- | --- |\n| a | b | c |\n", ({ view }) => {
      const id = commentOnText(view, "Q");
      const tail = cellIdsAt(view, 0, 2);
      selectCellsOf(view, "Left", "Q");
      const copied = copySelection(view);
      const before = idsIn(view);
      placeCaret(view, endOfText(view.state.doc, "Left"));
      paste(view, copied);

      expect(rowOf(view, 0).textContent).toBe("LeftQTail");
      for (const column of [0, 1]) {
        const pasted = cellIdsAt(view, 0, column);
        expect(before.has(pasted.cell ?? ""), `the pasted cell ${column}`).toBe(false);
        expect(before.has(pasted.paragraph ?? ""), `the pasted paragraph ${column}`).toBe(false);
      }
      expect(cellIdsAt(view, 0, 2)).toEqual(tail);
      expect(markedText(rowOf(view, 0).child(0), id)).toBe("");
      expect(markedText(rowOf(view, 0).child(1), id)).toBe("Q");
    });
  });

  test("a cut row pasted at a caret in another row's cell keeps its paragraphs' ids and its comment", async () => {
    await withEditor(GRID, ({ view }) => {
      const id = commentOnText(view, "A2");
      const cut = [cellIdsAt(view, 1, 0), cellIdsAt(view, 1, 1)];
      selectCellsOf(view, "A1", "A2");
      const clipboard = cutSelection(view);
      placeCaret(view, endOfText(view.state.doc, "B1"));
      paste(view, clipboard);

      expect(tableRows(view.state.doc).slice(1)).toEqual([
        ["table_cell:", "table_cell:"],
        ["table_cell:A1", "table_cell:A2"],
      ]);
      expect([cellIdsAt(view, 2, 0).paragraph, cellIdsAt(view, 2, 1).paragraph]).toEqual(
        cut.map((ids) => ids.paragraph)
      );
      expect([cellIdsAt(view, 1, 0).cell, cellIdsAt(view, 1, 1).cell]).toEqual(
        cut.map((ids) => ids.cell)
      );
      expect(markedText(rowOf(view, 2), id)).toBe("A2");
    });
  });

  test("a cut of body cells pasted into text outside the table keeps their paragraphs' ids and comment, and gives the new table, rows and cells new ids", async () => {
    await withEditor(`${GRID}\nEnd.\n`, ({ view }) => {
      const id = commentOnText(view, "A2");
      const texts = ["A1", "A2", "B1", "B2"];
      const paragraphs = texts.map((text, index) => {
        const ids = cellIdsAt(view, 1 + Math.floor(index / 2), index % 2);
        return [text, ids.paragraph] as const;
      });
      const before = idsIn(view);
      selectCellsOf(view, "A1", "B2");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      paste(view, clipboard);

      expect(blocks(view.state.doc)).toEqual([
        ["table", "H1H2"],
        ["paragraph", "End."],
        ["table", "A1A2B1B2"],
      ]);
      for (const [text, paragraph] of paragraphs) {
        const cell = view.state.doc.nodeAt(cellHolding(view.state.doc, text));
        expect(cell?.firstChild ? blockIdOf(cell.firstChild) : null, text).toBe(paragraph);
      }
      const moved = new Set(paragraphs.map(([, paragraph]) => paragraph));
      const pasted = tableOf(view, 1);
      const wrappers: (string | null)[] = [blockIdOf(pasted)];
      pasted.forEach((row) => {
        wrappers.push(blockIdOf(row));
        row.forEach((cell) => {
          wrappers.push(blockIdOf(cell));
        });
      });
      for (const wrapper of wrappers) {
        expect(wrapper === null || before.has(wrapper) || moved.has(wrapper)).toBe(false);
      }
      expect(markedText(view.state.doc, id)).toBe("A2");
    });
  });

  test("a cut of cells pasted over the whole document keeps their paragraphs' ids and comment, and reuses no id of the shells it left", async () => {
    await withEditor(`${GRID}\nEnd.\n`, ({ view }) => {
      const id = commentOnText(view, "A2");
      const cut = [cellIdsAt(view, 1, 0).paragraph, cellIdsAt(view, 1, 1).paragraph];
      selectCellsOf(view, "A1", "A2");
      const clipboard = cutSelection(view);
      const left = idsIn(view);
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      paste(view, clipboard);

      expect(blocks(view.state.doc)).toEqual([["table", "A1A2"]]);
      const pasted = everyBlock(view.state.doc);
      expect(
        ["A1", "A2"].map(
          (text) =>
            pasted.find((block) => block.type === "paragraph" && block.text === text)?.id ?? null
        )
      ).toEqual(cut);
      const moved = new Set(cut);
      for (const block of pasted.filter((found) => !moved.has(found.id))) {
        expect(left.has(block.id), `${block.type} ${block.text}`).toBe(false);
      }
      expect(markedText(view.state.doc, id)).toBe("A2");
    });
  });

  test("a cut of two cells pasted onto one selected cell moves the first cell's paragraph id alone, and the clipped cell's comment goes nowhere", async () => {
    await withEditor(GRID, ({ view }) => {
      const id = commentOnText(view, "A2");
      const first = cellIdsAt(view, 1, 0).paragraph;
      const clipped = cellIdsAt(view, 1, 1).paragraph;
      selectCellsOf(view, "A1", "A2");
      const clipboard = cutSelection(view);
      selectCellsOf(view, "B1", "B1");
      paste(view, clipboard);

      expect(tableRows(view.state.doc)[2]).toEqual(["table_cell:A1", "table_cell:B2"]);
      expect(cellIdsAt(view, 2, 0).paragraph).toBe(first);
      expect(holdersOf(view.state.doc, clipped ?? "")).toEqual([]);
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  test("a grid pasted at a caret past the table's last cell keeps every other cell's ids, and gives the cells it pastes and the cells it adds new ids and no comment", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n", ({ view }) => {
      const id = commentOnText(view, "H1");
      const kept = [cellIdsAt(view, 0, 0), cellIdsAt(view, 0, 1), cellIdsAt(view, 1, 0)];
      selectCellsOf(view, "H1", "A2");
      const copied = copySelection(view);
      const before = idsIn(view);
      placeCaret(view, endOfText(view.state.doc, "A2"));
      paste(view, copied);

      expect(tableRows(view.state.doc).map((row) => row.map((cell) => cell.split(":")[1]))).toEqual(
        [
          ["H1", "H2", ""],
          ["A1", "H1", "H2"],
          ["", "A1", "A2"],
        ]
      );
      expect([cellIdsAt(view, 0, 0), cellIdsAt(view, 0, 1), cellIdsAt(view, 1, 0)]).toEqual(kept);
      for (const [row, column] of [
        [0, 2],
        [1, 1],
        [1, 2],
        [2, 0],
        [2, 1],
        [2, 2],
      ] as const) {
        const ids = cellIdsAt(view, row, column);
        expect(before.has(ids.cell ?? ""), `the cell at ${row}, ${column}`).toBe(false);
        expect(before.has(ids.paragraph ?? ""), `the paragraph at ${row}, ${column}`).toBe(false);
      }
      expect(markedText(view.state.doc, id)).toBe("H1");
      expect(markedText(rowOf(view, 0).child(0), id)).toBe("H1");
    });
  });

  test("a grid from a spreadsheet pasted at a caret in a cell gives its cells and paragraphs new ids", async () => {
    await withEditor(GRID, ({ view }) => {
      const before = idsIn(view);
      placeCaret(view, endOfText(view.state.doc, "A1"));
      paste(view, {
        html:
          '<meta charset="utf-8"><google-sheets-html-origin>' +
          '<table cellspacing="0" cellpadding="0" dir="ltr" border="1"><colgroup><col width="100"><col width="100"></colgroup>' +
          '<tbody><tr style="height:21px;"><td style="padding:2px 3px;">S1</td><td style="padding:2px 3px;">S2</td></tr></tbody>' +
          "</table></google-sheets-html-origin>",
        text: "S1\tS2",
      });

      expect(rowOf(view, 1).textContent).toBe("S1S2");
      for (const column of [0, 1]) {
        const ids = cellIdsAt(view, 1, column);
        expect(before.has(ids.cell ?? ""), `the cell ${column}`).toBe(false);
        expect(before.has(ids.paragraph ?? ""), `the paragraph ${column}`).toBe(false);
      }
      const all = everyBlock(view.state.doc).map((block) => block.id);
      expect(new Set(all).size).toBe(all.length);
    });
  });

  for (const [name, html, ids] of [
    [
      "upper-case DATA-BLOCK-ID attributes on its cells and paragraphs",
      '<table><tr><td DATA-BLOCK-ID="f1"><p DATA-BLOCK-ID="f2">U1</p></td><td DATA-BLOCK-ID="f3"><p>U2</p></td></tr></table>',
      ["f1", "f2", "f3"],
    ],
    [
      "a data-pm-slice whose context names a table's id, around a row, a cell and a paragraph that name theirs",
      `<table data-pm-slice='1 1 ["table",{"blockId":"f4"}]'><tr data-block-id="f5"><td data-block-id="f6"><p data-block-id="f7">U1</p></td><td><p>U2</p></td></tr></table>`,
      ["f4", "f5", "f6", "f7"],
    ],
    [
      "a typed section inside a cell",
      '<table><tr><td><section data-proof-block-type="callout" data-block-id="f8" data-proof-block-attr-kind="note" data-proof-block-attr-title="T"><p data-block-id="f9">U1</p></section></td><td><p>U2</p></td></tr></table>',
      ["f8", "f9"],
    ],
  ] as const) {
    test(`a grid from another document with ${name}, pasted onto selected cells, gives no block an id it names`, async () => {
      await withEditor(GRID, ({ view }) => {
        selectCellsOf(view, "A1", "A2");
        paste(view, { html, text: "U1\tU2" });

        expect(rowOf(view, 1).textContent).toBe("U1U2");
        for (const id of ids) expect(holdersOf(view.state.doc, id), id).toEqual([]);
        expect(typesIn(view).has("callout")).toBe(false);
      });
    });
  }

  test("a grid from another document whose cell holds an inline HTML node naming an id, pasted onto selected cells, leaves the node no id", async () => {
    await withEditor(GRID, ({ view }) => {
      selectCellsOf(view, "A1", "A2");
      paste(view, {
        html: '<table><tr><td><p>V1<span data-type="html" data-value="X" data-block-id="f10">X</span></p></td><td><p data-block-id="f11">V2</p></td></tr></table>',
        text: "V1X\tV2",
      });

      expect(inlineHtml(view.state.doc)).toEqual([["X", null]]);
      expect(holdersOf(view.state.doc, "f10")).toEqual([]);
      expect(holdersOf(view.state.doc, "f11")).toEqual([]);
    });
  });

  test("a grid from another document whose cell holds a table, pasted onto selected cells, flattens it into the cell and gives no block an id it names", async () => {
    await withEditor(GRID, ({ view }) => {
      selectCellsOf(view, "A1", "A2");
      paste(view, {
        html: '<table><tr><td><table><tr><td data-block-id="f12"><p data-block-id="f13">N1</p></td><td><p>N2</p></td></tr></table></td><td><p>O2</p></td></tr></table>',
        text: "N1 N2\tO2",
      });

      expect(blocks(view.state.doc).map(([type]) => type)).toEqual(["table"]);
      expect(rowOf(view, 1).child(1).textContent).toBe("O2");
      expect(rowOf(view, 1).child(0).textContent).toContain("N1");
      expect(holdersOf(view.state.doc, "f12")).toEqual([]);
      expect(holdersOf(view.state.doc, "f13")).toEqual([]);
    });
  });

  test("one Undo of a grid paste gives each replaced cell and paragraph its id and its comment back", async () => {
    await withEditor(GRID, ({ view, press }) => {
      const id = commentOnText(view, "B2");
      const replaced = [cellIdsAt(view, 2, 0), cellIdsAt(view, 2, 1)];
      selectCellsOf(view, "A1", "A2");
      const copied = copySelection(view);
      selectCellsOf(view, "B1", "B2");
      paste(view, copied);
      expect(rowOf(view, 2).textContent).toBe("A1A2");
      press("Mod-z");

      expect(rowOf(view, 2).textContent).toBe("B1B2");
      expect([cellIdsAt(view, 2, 0), cellIdsAt(view, 2, 1)]).toEqual(replaced);
      expect(markedText(rowOf(view, 2), id)).toBe("B2");
    });
  });

  test("a cut of cells pasted over the cells an undo restored gives them new ids, and the comment stays where it stood", async () => {
    await withEditor(GRID, ({ view, press }) => {
      const id = commentOnText(view, "A2");
      const cut = [cellIdsAt(view, 1, 0).paragraph, cellIdsAt(view, 1, 1).paragraph];
      selectCellsOf(view, "A1", "A2");
      const clipboard = cutSelection(view);
      press("Mod-z");
      selectCellsOf(view, "A1", "A2");
      paste(view, clipboard);

      expect(rowOf(view, 1).textContent).toBe("A1A2");
      for (const [column, paragraph] of cut.entries()) {
        expect(cellIdsAt(view, 1, column).paragraph).not.toBe(paragraph);
      }
      expect(markedText(rowOf(view, 1).child(1), id)).toBe("A2");
      expect(markedText(view.state.doc, id)).toBe("A2");
    });
  });

  test("a cut of cells pasted twice moves their paragraphs' ids and their comment with the first paste alone", async () => {
    await withEditor(THREE_ROWS, ({ view }) => {
      const id = commentOnText(view, "A2");
      const cut = [cellIdsAt(view, 1, 0).paragraph, cellIdsAt(view, 1, 1).paragraph];
      selectCellsOf(view, "A1", "A2");
      const clipboard = cutSelection(view);
      selectCellsOf(view, "B1", "B2");
      paste(view, clipboard);
      selectCellsOf(view, "C1", "C2");
      paste(view, clipboard);

      expect(rowOf(view, 2).textContent).toBe("A1A2");
      expect(rowOf(view, 3).textContent).toBe("A1A2");
      expect([cellIdsAt(view, 2, 0).paragraph, cellIdsAt(view, 2, 1).paragraph]).toEqual(cut);
      expect(markedText(rowOf(view, 2), id)).toBe("A2");
      expect(markedText(rowOf(view, 3), id)).toBe("");
    });
  });

  test("a cut of cells pasted, the paste undone, and pasted again gives new ids and no comment", async () => {
    await withEditor(GRID, ({ view, press }) => {
      const id = commentOnText(view, "A2");
      const cut = [cellIdsAt(view, 1, 0).paragraph, cellIdsAt(view, 1, 1).paragraph];
      selectCellsOf(view, "A1", "A2");
      const clipboard = cutSelection(view);
      selectCellsOf(view, "B1", "B2");
      paste(view, clipboard);
      press("Mod-z");
      expect(rowOf(view, 2).textContent).toBe("B1B2");
      for (const paragraph of cut) expect(holdersOf(view.state.doc, paragraph ?? "")).toEqual([]);
      selectCellsOf(view, "B1", "B2");
      paste(view, clipboard);

      expect(rowOf(view, 2).textContent).toBe("A1A2");
      for (const paragraph of cut) expect(holdersOf(view.state.doc, paragraph ?? "")).toEqual([]);
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });
});

describe("a plain-text paste", () => {
  test("a plain-text paste of the editor's copy of commented words gives the block it adds a new id and no comment", async () => {
    await withEditor("Alpha beta.\n\nGamma delta.\n\nEnd.\n", ({ view }) => {
      const id = commentOnText(view, "Gamma delta.");
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "beta."), startOfWords(doc, "delta."));
      const { text } = copySelection(view);
      const before = idsIn(view);
      const end = idOf(view.state.doc, "End.");
      caretAtEndOf(view, "End.");
      pasteEvent(view, { text });

      expect(blocks(view.state.doc).slice(-2)).toEqual([
        ["paragraph", "End.beta."],
        ["paragraph", "Gamma"],
      ]);
      expect(idOf(view.state.doc, "End.beta.")).toBe(end);
      expect(before.has(idOf(view.state.doc, "Gamma"))).toBe(false);
      expect(markedText(view.state.doc, id)).toBe("Gamma delta.");
    });
  });

  test("an ordinary cut pasted as plain text gives the block it adds a new id and no comment, and the text it joins keeps the destination's id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOnText(view, "Delta.");
      const delta = idOf(view.state.doc, "Delta.");
      const end = idOf(view.state.doc, "End.");
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "gamma."), startOfWords(doc, "Delta.") + 3);
      const { text } = cutSelection(view);
      expect(text).not.toContain("{#");
      caretAtEndOf(view, "End.");
      pasteEvent(view, { text });

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Beta ta."],
        ["paragraph", "End.gamma."],
        ["paragraph", "Del"],
      ]);
      expect(idOf(view.state.doc, "End.gamma.")).toBe(end);
      expect(idOf(view.state.doc, "Del")).not.toBe(delta);
      expect(holdersOf(view.state.doc, delta)).toEqual([]);
      expect(markedText(view.state.doc, id)).toBe("ta.");
    });
  });

  test("a plain-text paste that writes one free id twice keeps it on the first block and gives the second a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      pasteEvent(view, {
        text: ':::callout{#c7 kind="note" title="T"}\nOne.\n:::\n\n:::callout{#c7 kind="note" title="T"}\nTwo.\n:::\n',
      });

      expect(blocks(view.state.doc).slice(-2)).toEqual([
        ["callout", "One."],
        ["callout", "Two."],
      ]);
      expect(holdersOf(view.state.doc, "c7")).toEqual(["One."]);
    });
  });

  test("a plain-text paste that writes a mark and a free id keeps both", async () => {
    await withEditor("", ({ view }) => {
      pasteEvent(view, {
        text: ':::ask{#a7}\n<span data-dispatch="ask" data-id="x">\n\nQ?\n\n</span>\n:::\n',
      });

      expect(markedText(view.state.doc, "x")).toBe("Q?");
      expect(idOfType(view.state.doc, "ask", "Q?")).toBe("a7");
    });
  });

  test("a cut pasted as plain text, then its HTML pasted, keeps the written id on the first paste and gives the second a new id and no comment", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      const { pos } = blockOf(view.state.doc, "Mine.");
      const { id } = comment(view, "Mine", BY, "", { from: pos + 2, to: pos + 6 });
      selectBlock(view, "Mine.");
      const clipboard = cutSelection(view);
      caretAtTheEnd(view);
      pasteEvent(view, { text: clipboard.text });
      caretAtTheEnd(view);
      pasteEvent(view, clipboard);

      expect(blocks(view.state.doc)).toEqual([
        ...BLOCKS,
        ["callout", "Mine."],
        ["callout", "Mine."],
      ]);
      expect(idOf(view.state.doc, "Mine.", 0)).toBe("k");
      expect(idOf(view.state.doc, "Mine.", 1)).not.toBe("k");
      expect(markedText(view.state.doc, id as string)).toBe("");
    });
  });

  test("a plain-text paste of a directive into a code block writes it as text and keeps the code block's id", async () => {
    await withEditor("Lead.\n\n```\ncode\n```\n", ({ view }) => {
      const code = idOfType(view.state.doc, "code_block", "code");
      caretAtEndOf(view, "code");
      pasteEvent(view, { text: DIRECTIVE });

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Lead."],
        ["code_block", `code${DIRECTIVE}`],
      ]);
      expect(idOfType(view.state.doc, "code_block", `code${DIRECTIVE}`)).toBe(code);
      expect(holdersOf(view.state.doc, "k9")).toEqual([]);
    });
  });

  test("a Shift paste of HTML alone takes the HTML's rules: a block another document names gets a new id, and the cut's move keeps its id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      holdShift(view, 86);
      paste(view, { html: '<p data-pm-slice="0 0 []" data-block-id="foreign">Copy</p>' });
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Copy"]);
      expect(holdersOf(view.state.doc, "foreign")).toEqual([]);

      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const { html } = cutSelection(view);
      caretAtEndOf(view, "Copy");
      holdShift(view, 86);
      paste(view, { html });

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
    });
  });

  test("a Shift+Insert paste of both formats takes the HTML: the cut's move keeps its id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      holdShift(view, 45);
      paste(view, clipboard);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
    });
  });

  test("a Shift paste of both formats onto table cells writes the text's cells with new ids and none the HTML names", async () => {
    await withEditor(GRID, ({ view }) => {
      const before = idsIn(view);
      selectCellsOf(view, "H1", "H2");
      holdShift(view, 86);
      paste(view, {
        html: '<table><tr><td data-block-id="f14"><p data-block-id="f15">X1</p></td><td>X2</td></tr></table>',
        text: "T1\tT2",
      });

      expect(rowOf(view, 0).textContent).toBe("T1T2");
      for (const column of [0, 1]) {
        const ids = cellIdsAt(view, 0, column);
        expect(before.has(ids.cell ?? ""), `the cell ${column}`).toBe(false);
        expect(before.has(ids.paragraph ?? ""), `the paragraph ${column}`).toBe(false);
      }
      expect(holdersOf(view.state.doc, "f14")).toEqual([]);
      expect(holdersOf(view.state.doc, "f15")).toEqual([]);
    });
  });

  test("a Shift paste of HTML alone onto table cells writes the HTML's grid and gives no block an id it names", async () => {
    await withEditor(GRID, ({ view }) => {
      selectCellsOf(view, "H1", "H2");
      holdShift(view, 86);
      paste(view, {
        html: '<table><tr><td data-block-id="f16"><p data-block-id="f17">G1</p></td><td>G2</td></tr></table>',
      });

      expect(rowOf(view, 0).textContent).toBe("G1G2");
      expect(holdersOf(view.state.doc, "f16")).toEqual([]);
      expect(holdersOf(view.state.doc, "f17")).toEqual([]);
    });
  });

  test("a paste with no clipboard data captured in a code block writes the text it catches as text and keeps the code block's id", async () => {
    await withEditor("Lead.\n\n```\ncode\n```\n", async ({ view }) => {
      const code = idOfType(view.state.doc, "code_block", "code");
      caretAtEndOf(view, "code");
      const before = view.state.doc;
      view.dispatchEvent(new window.Event("paste"));
      const hidden = view.dom.parentNode?.lastElementChild as
        | HTMLTextAreaElement
        | null
        | undefined;
      expect(hidden?.tagName).toBe("TEXTAREA");
      if (hidden) hidden.value = DIRECTIVE;
      await until("the captured paste lands", () => !view.state.doc.eq(before));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Lead."],
        ["code_block", `code${DIRECTIVE}`],
      ]);
      expect(idOfType(view.state.doc, "code_block", `code${DIRECTIVE}`)).toBe(code);
      expect(holdersOf(view.state.doc, "k9")).toEqual([]);
    });
  });

  test("a plain-text paste of a typed directive at a caret in a cell writes its words into the cell, which keeps its ids", async () => {
    await withEditor(GRID, ({ view }) => {
      const cell = cellIdsAt(view, 1, 0);
      caretAtEndOf(view, "A1");
      paste(view, { text: CALLOUT });

      expect(rowOf(view, 1).child(0).textContent).toBe("A1Mine.");
      expect(cellIdsAt(view, 1, 0)).toEqual(cell);
      expect(holdersOf(view.state.doc, "k")).toEqual([]);
      expect(typesIn(view).has("callout")).toBe(false);
    });
  });
});
