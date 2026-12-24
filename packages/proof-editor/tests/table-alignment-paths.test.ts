import { expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { accept, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import type * as Y from "yjs";
import type { DocumentJSON } from "../src/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { runTableAction, runTableInsert, type TableItem } from "../src/table-commands";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { clipboardOfCells, typeText, withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  type ColumnAlignment,
  cellAlignments,
  cellHolding,
  columnAlignmentOf,
  DOM_GLOBALS,
  delimiterAlignments,
  drag,
  endOfText,
  NOT_STORED,
  pasteClipboard,
  pasteHtml,
  placeCaret,
  selectCells,
  storedAlignments,
  storedCells,
  tableRows,
  withDomGlobals,
} from "./paste";
import { tableContext } from "./table-actions";
import {
  alignmentChanges,
  DEPLOYED_DEFAULT,
  expectNothingStored,
  keepRedoOverAbsentAlignments,
  ROOM,
  readAsDeployed,
  seedParsedTable,
  setMarkdownOverAbsentAlignments,
  storeNone,
  TABLE,
  typeAndRelay,
  typeOverAbsentAlignments,
  WORD,
} from "./table-alignment-room";
import { type Room, withTwoEditors } from "./two-editors";

let engine: Promise<HeadlessProofEditor> | undefined;

function headlessProof(): Promise<HeadlessProofEditor> {
  engine ??= createHeadlessProof({ blockSchema: serverBlockSchema });
  return engine;
}

function unaligned(rows: number, columns: number): string[][] {
  return Array.from({ length: rows }, () => Array.from({ length: columns }, () => "none"));
}

function theTable(doc: ProseMirrorNode): { node: ProseMirrorNode; pos: number } {
  const tables: { node: ProseMirrorNode; pos: number }[] = [];
  doc.forEach((node, pos) => {
    if (node.type.spec.tableRole === "table") tables.push({ node, pos });
  });
  const [table] = tables;
  if (table === undefined || tables.length > 1) {
    throw new Error(`the document holds ${tables.length} tables`);
  }
  return table;
}

function endOfCell(doc: ProseMirrorNode, row: number, column: number): number {
  const table = theTable(doc);
  let pos = table.pos + 1;
  for (let r = 0; r < row; r += 1) pos += table.node.child(r).nodeSize;
  const cells = table.node.child(row);
  pos += 1;
  for (let c = 0; c < column; c += 1) pos += cells.child(c).nodeSize;
  return pos + cells.child(column).nodeSize - 2;
}

function typeIntoCell(room: Room, view: EditorView, row: number, column: number): void {
  const pos = endOfCell(view.state.doc, row, column);
  typeAndRelay(room, view, pos, `the word typed in row ${row}, column ${column}`);
  expect(theTable(view.state.doc).node.child(row).child(column).textContent).toEndWith(WORD);
}

function writtenColumns(stored: string[][][]): ColumnAlignment[][] {
  return stored.map(([headers = []]) => headers.map(columnAlignmentOf));
}

function expectTheEmptyParagraph(view: EditorView): void {
  expect(blocks(view.state.doc), "the document the path starts from").toEqual([["paragraph", ""]]);
}

function caretInTheEmptyParagraph(view: EditorView): void {
  expectTheEmptyParagraph(view);
  placeCaret(view, 1);
}

function selectBetween(view: EditorView, from: string, to: string): void {
  const { doc } = view.state;
  selectCells(view, cellHolding(doc, from), cellHolding(doc, to));
}

function dropHtml(view: EditorView, pos: number, html: string): void {
  const dataTransfer = new window.DataTransfer();
  dataTransfer.setData("text/html", html);
  const event = withDomGlobals(DOM_GLOBALS, () => {
    try {
      return drag(view, "drop", dataTransfer, { inside: -1, pos });
    } finally {
      Reflect.deleteProperty(view, "posAtCoords");
    }
  });
  expect(event.defaultPrevented, "the drop was not taken").toBe(true);
}

function runTableItem(view: EditorView, text: string, item: TableItem): void {
  placeCaret(view, endOfText(view.state.doc, text));
  expect(runTableAction(view, tableContext(view), item), `the ${item} command`).toBe(true);
}

function storeTableRows(
  server: Y.Doc,
  { parseMarkdown }: HeadlessProofEditor,
  markdown: string,
  rows: number[]
): void {
  const parsed = parseMarkdown(markdown);
  const table = parsed.child(0);
  const kept = table.copy(Fragment.from(rows.map((index) => table.child(index))));
  prosemirrorToYXmlFragment(parsed.copy(Fragment.from(kept)), server.getXmlFragment("prosemirror"));
  storeNone(server);
}

const BODY_ROWS_TABLE = "| h1 | h2 |\n| --- | --- |\n| a | b |\n| c | d |\n";

interface CellPath {
  name: string;
  seed?: string;
  store?: (server: Y.Doc, headless: HeadlessProofEditor) => void;
  make(room: Room, headless: HeadlessProofEditor): void | Promise<void>;
  madeByBob?: boolean;
  stored: string[][][];
}

const PATHS: CellPath[] = [
  {
    make: ({ aliceHandle }) => aliceHandle.setMarkdown(TABLE),
    name: "setMarkdown",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      expect(cellAlignments(alice.state.doc)).toEqual([unaligned(2, 2)]);
    },
    name: `a Yjs load of a document as the document service stores it, "none" in each unaligned cell`,
    seed: TABLE,
    store: storeNone,
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      caretInTheEmptyParagraph(alice);
      typeText(alice, "|2x2|");
      typeText(alice, " ");
    },
    name: "the typed table input rule `|2x2| `",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      caretInTheEmptyParagraph(alice);
      withDomGlobals(DOM_GLOBALS, () => pasteClipboard(alice, { text: TABLE }));
    },
    name: "a Markdown table pasted as plain text",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      caretInTheEmptyParagraph(alice);
      withDomGlobals(DOM_GLOBALS, () =>
        pasteHtml(
          alice,
          "<table><tr><th>A</th><th>B</th></tr><tr><td>c</td><td>d</td></tr></table>"
        )
      );
    },
    name: "an unstyled HTML table with a header row pasted into a paragraph",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      caretInTheEmptyParagraph(alice);
      withDomGlobals(DOM_GLOBALS, () =>
        pasteHtml(alice, "<table><tr><td>c</td><td>d</td></tr></table>")
      );
    },
    name: "an unstyled HTML table of one row of td cells pasted into a paragraph, whose header cells tablePasteRule adds",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      caretInTheEmptyParagraph(alice);
      withDomGlobals(DOM_GLOBALS, () =>
        pasteHtml(
          alice,
          "<table><tr><td>A</td><td>B</td></tr><tr><td>c</td><td>d</td></tr></table>"
        )
      );
    },
    name: "an unstyled HTML table of two rows of td cells pasted into a paragraph, whose first row tablePasteRule makes the header",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      caretInTheEmptyParagraph(alice);
      withDomGlobals(DOM_GLOBALS, () =>
        pasteHtml(
          alice,
          '<table><tr><th>A</th><th style="text-align: center">B</th></tr><tr><td>c</td><td style="text-align: center">d</td></tr></table>'
        )
      );
    },
    name: "a styled HTML table pasted into a paragraph, its second column centred",
    stored: [
      [
        ["none", "center"],
        ["none", "center"],
      ],
    ],
  },
  {
    make: ({ alice }) => {
      expectTheEmptyParagraph(alice);
      dropHtml(
        alice,
        1,
        "<table><tr><th>A</th><th>B</th></tr><tr><td>c</td><td>d</td></tr></table>"
      );
    },
    name: "an HTML table with a header row dropped into the document",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      expectTheEmptyParagraph(alice);
      dropHtml(alice, 1, "<table><tr><td>c</td><td>d</td></tr></table>");
    },
    name: "an HTML table of td cells dropped into the document, whose header cells tablePasteRule adds",
    stored: [unaligned(2, 2)],
  },
  {
    make: async ({ alice }) => {
      const clipboard = await clipboardOfCells(TABLE, "a", "d");
      caretInTheEmptyParagraph(alice);
      withDomGlobals(DOM_GLOBALS, () => pasteHtml(alice, clipboard.html, clipboard.text));
    },
    name: "a whole table copied in the editor and pasted into a paragraph",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown(TABLE);
      selectBetween(alice, "a", "d");
      withDomGlobals(DOM_GLOBALS, () => pasteClipboard(alice, { text: "w\tx\ny\tz\n" }));
      expect(tableRows(alice.state.doc)).toEqual([
        ["table_header:w", "table_header:x"],
        ["table_cell:y", "table_cell:z"],
      ]);
    },
    name: "tab-separated values pasted onto a cell selection",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown(TABLE);
      selectBetween(alice, "c", "c");
      withDomGlobals(DOM_GLOBALS, () => pasteClipboard(alice, { text: "pasted" }));
      expect(tableRows(alice.state.doc)[1]).toEqual(["table_cell:pasted", "table_cell:d"]);
    },
    name: "plain text pasted onto a cell selection",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown(TABLE);
      selectBetween(alice, "c", "d");
      withDomGlobals(DOM_GLOBALS, () =>
        pasteClipboard(alice, { html: "<p>one</p><p>two</p>", text: "one\ntwo" })
      );
      expect(tableRows(alice.state.doc)[1]).toEqual(["table_cell:one", "table_cell:two"]);
    },
    name: "HTML paragraphs pasted onto a cell selection, one cell for each",
    stored: [unaligned(2, 2)],
  },
  {
    make: async ({ alice, aliceHandle }) => {
      const clipboard = await clipboardOfCells("| p | q |\n| --- | --- |\n| 1 | 2 |\n", "1", "2");
      aliceHandle.setMarkdown(TABLE);
      selectBetween(alice, "c", "d");
      withDomGlobals(DOM_GLOBALS, () => pasteClipboard(alice, clipboard));
      expect(tableRows(alice.state.doc)[1]).toEqual(["table_cell:1", "table_cell:2"]);
    },
    name: "cells copied in the editor and pasted onto a cell selection",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown(TABLE);
      placeCaret(alice, endOfText(alice.state.doc, "d"));
      withDomGlobals(DOM_GLOBALS, () =>
        pasteClipboard(alice, {
          html: "<table><tr><td>w</td><td>x</td></tr><tr><td>y</td><td>z</td></tr></table>",
        })
      );
      expect(tableRows(alice.state.doc)).toEqual([
        ["table_header:a", "table_header:b", "table_header:"],
        ["table_cell:c", "table_cell:w", "table_cell:x"],
        ["table_cell:", "table_cell:y", "table_cell:z"],
      ]);
    },
    name: "an HTML grid pasted with the caret in the table's last cell, which grows the table by a row and a column",
    stored: [unaligned(3, 3)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown("| h1 | h2 |\n| --- | --- |\n| x |\n");
      expect(tableRows(alice.state.doc), "the short row as loaded").toEqual([
        ["table_header:h1", "table_header:h2"],
        ["table_cell:x"],
      ]);
      placeCaret(alice, endOfText(alice.state.doc, "x"));
      typeText(alice, "y");
      expect(tableRows(alice.state.doc), "the repair at the first edit").toEqual([
        ["table_header:h1", "table_header:h2"],
        ["table_cell:xy", "table_cell:"],
      ]);
    },
    name: "the repair that fills a short row at the first edit of its table",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown("| h1 | h2 |\n| --- | --- |\n| x |\n| y |\n");
      placeCaret(alice, endOfText(alice.state.doc, "x"));
      withDomGlobals(DOM_GLOBALS, () =>
        pasteClipboard(alice, { html: "<table><tr><td>p</td></tr></table>" })
      );
      expect(tableRows(alice.state.doc), "the paste and its repair").toEqual([
        ["table_header:h1", "table_header:h2"],
        ["table_cell:p", "table_cell:"],
        ["table_cell:y", "table_cell:"],
      ]);
    },
    name: "a grid paste into a table with short rows, whose insertCells fills each row first",
    stored: [unaligned(3, 2)],
  },
  {
    make: ({ alice }) => {
      placeCaret(alice, endOfText(alice.state.doc, "a"));
      typeText(alice, "!");
      expect(tableRows(alice.state.doc), "the repair at the first edit").toEqual([
        ["table_header:a!", "table_header:b"],
        ["table_cell:", "table_cell:"],
      ]);
    },
    name: "the repair that gives a table of a header row alone a body row",
    store: (server, headless) => storeTableRows(server, headless, TABLE, [0]),
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      placeCaret(alice, endOfText(alice.state.doc, "c"));
      typeText(alice, "!");
      expect(tableRows(alice.state.doc), "the repair at the first edit").toEqual([
        ["table_header:a", "table_header:b"],
        ["table_cell:c!", "table_cell:d"],
      ]);
    },
    name: "the repair that makes the first body row of a table with no header row its header",
    store: (server, headless) => storeTableRows(server, headless, BODY_ROWS_TABLE, [1, 2]),
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ alice }) => {
      caretInTheEmptyParagraph(alice);
      expect(runTableInsert(alice, tableContext(alice)), "the insert-table command").toBe(true);
    },
    name: "the insert-table command",
    stored: [unaligned(3, 3)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown(TABLE);
      runTableItem(alice, "c", "add-row-above");
    },
    name: "the add-row-above command",
    stored: [unaligned(3, 2)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown(TABLE);
      runTableItem(alice, "c", "add-row-below");
    },
    name: "the add-row-below command",
    stored: [unaligned(3, 2)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown(TABLE);
      runTableItem(alice, "c", "add-column-left");
    },
    name: "the add-column-left command",
    stored: [unaligned(2, 3)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown(TABLE);
      runTableItem(alice, "c", "add-column-right");
    },
    name: "the add-column-right command",
    stored: [unaligned(2, 3)],
  },
  {
    make: ({ alice, aliceHandle }) => {
      aliceHandle.setMarkdown("| a | b |\n| --- | --- |\n| c | d |\n| e | f |\n");
      runTableItem(alice, "a", "delete-row");
      expect(tableRows(alice.state.doc)).toEqual([
        ["table_header:c", "table_header:d"],
        ["table_cell:e", "table_cell:f"],
      ]);
    },
    name: "the delete-row command on the header row, which makes the next row the header",
    stored: [unaligned(2, 2)],
  },
  {
    make: ({ aliceHandle }, { parseMarkdown }) => {
      const parsed = parseMarkdown(TABLE);
      expect(cellAlignments(parsed), "the tree's alignments").toEqual([
        [
          [null, null],
          [null, null],
        ],
      ]);
      aliceHandle.setDocumentJSON(parsed.toJSON() as DocumentJSON);
    },
    name: "setDocumentJSON of a tree whose cells hold a null alignment",
    stored: [unaligned(2, 2)],
  },
  {
    madeByBob: true,
    make: ({ bob }) => {
      const suggestion = suggestReplace(bob, "old", "human:alice", TABLE, { from: 1, to: 4 });
      if (suggestion === null) throw new Error("the suggestion was not written");
      expect(accept(bob, suggestion.id), "the accept").toBe(true);
    },
    name: "the accept of a suggestion whose text is a Markdown table",
    seed: "old\n\nafter\n",
    stored: [unaligned(2, 2)],
  },
];

for (const path of PATHS) {
  test(`${path.name}: each cell stores an alignment, "none" where nobody aligned the column, and an editor of an earlier release typing into a header and a body cell changes none`, async () => {
    const headless = await headlessProof();
    const { store } = path;
    await withTwoEditors(
      path.seed ?? "",
      async (room) => {
        const reader = path.madeByBob ? room.alice : room.bob;
        const name = path.madeByBob ? "Alice" : "Bob";
        readAsDeployed(reader);
        await path.make(room, headless);
        room.sync();
        const made = storedAlignments(room.server);
        expect(made.flat(2), "a cell that stores no alignment").not.toContain(NOT_STORED);
        expect(made, "the alignment each cell stores").toEqual(path.stored);
        expect(cellAlignments(reader.state.doc), `${name}'s reading`).toEqual(path.stored);

        const changes = alignmentChanges(room.server);
        const table = theTable(reader.state.doc).node;
        const lastRow = table.childCount - 1;
        const lastColumn = table.child(lastRow).childCount - 1;
        typeIntoCell(room, reader, 0, 0);
        typeIntoCell(room, reader, lastRow, lastColumn);
        expect(storedAlignments(room.server), `the alignments after ${name}'s typing`).toEqual(
          made
        );
        expect(changes, `the alignment changes ${name}'s typing sent`).toEqual([]);
        const columns = writtenColumns(path.stored);
        expect(delimiterAlignments(room.aliceHandle.getMarkdown()), "Alice's Markdown").toEqual(
          columns
        );
        expect(delimiterAlignments(room.bobHandle.getMarkdown()), "Bob's Markdown").toEqual(
          columns
        );
      },
      { ...ROOM, store: store && ((server) => store(server, headless)) }
    );
  });
}

test("tab-separated values pasted into a plain paragraph make no table, so no cell", async () => {
  await withTwoEditors(
    "",
    (room) => {
      caretInTheEmptyParagraph(room.alice);
      withDomGlobals(DOM_GLOBALS, () => pasteClipboard(room.alice, { text: "w\tx\ny\tz\n" }));
      room.sync();
      expect(blocks(room.alice.state.doc).map(([type]) => type)).not.toContain("table");
      expect(storedCells(room.server)).toEqual([]);
    },
    ROOM
  );
});

test(`the simulation: a table whose cells store no alignment, as prosemirrorToYXmlFragment writes the headless engine's parse, reads as "left" in Bob, whose typing stores that reading`, async () => {
  const headless = await headlessProof();
  await withTwoEditors(
    "",
    (room) => {
      readAsDeployed(room.bob);
      seedParsedTable(room, headless);
      expectNothingStored(room);
      expect(cellAlignments(room.alice.state.doc), "Alice's reading").toEqual([unaligned(2, 2)]);
      expect(cellAlignments(room.bob.state.doc), "Bob's reading").toEqual([
        unaligned(2, 2).map((cells) => cells.map(() => DEPLOYED_DEFAULT)),
      ]);
      typeIntoCell(room, room.bob, 0, 0);
      expect(storedAlignments(room.server)[0]?.[0], "the header row after Bob's typing").toEqual([
        DEPLOYED_DEFAULT,
        NOT_STORED,
      ]);
      expect(delimiterAlignments(room.aliceHandle.getMarkdown()), "Alice's Markdown").toEqual([
        ["left", null],
      ]);
    },
    ROOM
  );
});

const ALIGNED_TABLE = "| L | C | R |\n| :--- | :---: | ---: |\n| l | c | r |\n";

const ALIGNED: ColumnAlignment[] = ["left", "center", "right"];

const PASTES: { name: string; clipboard: Clipboard; lands: string }[] = [
  { clipboard: { text: "word" }, lands: "word", name: "plain text" },
  { clipboard: { text: "w1\tw2" }, lands: "w1", name: "tab-separated values" },
  {
    clipboard: { html: "<table><tr><td>word</td></tr></table>" },
    lands: "word",
    name: "an unstyled HTML cell",
  },
];

const TARGETS = [
  { column: 0, row: 0, text: "L" },
  { column: 1, row: 0, text: "C" },
  { column: 2, row: 0, text: "R" },
  { column: 1, row: 1, text: "c" },
];

function expectAlignedColumns(
  view: EditorView,
  ydoc: Y.Doc,
  markdown: string,
  { column, lands, row }: { column: number; lands: string; row: number }
): void {
  expect(theTable(view.state.doc).node.child(row).child(column).textContent, "the paste").toBe(
    lands
  );
  expect(delimiterAlignments(markdown), "the delimiter row").toEqual([ALIGNED]);
  expect(storedAlignments(ydoc)[0]?.[0], "the header cells' stored alignments").toEqual(ALIGNED);
  expect(cellAlignments(view.state.doc), "each cell's alignment").toEqual([[ALIGNED, ALIGNED]]);
}

for (const { clipboard, lands, name } of PASTES) {
  for (const { column, row, text } of TARGETS) {
    test(`${name} pasted onto the cell ${text} of a table aligned left, centre and right, selected alone, keeps each column's alignment`, async () => {
      await withMarksEditor(
        ALIGNED_TABLE,
        ({ handle, view, ydoc }) => {
          selectBetween(view, text, text);
          withDomGlobals(DOM_GLOBALS, () => pasteClipboard(view, clipboard));
          expectAlignedColumns(view, ydoc, handle.getMarkdown(), { column, lands, row });
        },
        { access: "edit", blockSchema: serverBlockSchema }
      );
    });
  }
}

for (const { column, row, text } of TARGETS.filter((target) => target.row === 0)) {
  test(`an unstyled HTML cell pasted with the caret in the header cell ${text} of a table aligned left, centre and right keeps each column's alignment`, async () => {
    await withMarksEditor(
      ALIGNED_TABLE,
      ({ handle, view, ydoc }) => {
        placeCaret(view, endOfText(view.state.doc, text));
        withDomGlobals(DOM_GLOBALS, () =>
          pasteClipboard(view, { html: "<table><tr><td>word</td></tr></table>" })
        );
        expectAlignedColumns(view, ydoc, handle.getMarkdown(), { column, lands: "word", row });
      },
      { access: "edit", blockSchema: serverBlockSchema }
    );
  });
}

test("an HTML grid of two cells pasted with the caret in the last header cell of a table aligned left, centre and right adds a column that aligns nowhere and keeps the other three", async () => {
  await withMarksEditor(
    ALIGNED_TABLE,
    ({ handle, view, ydoc }) => {
      placeCaret(view, endOfText(view.state.doc, "R"));
      withDomGlobals(DOM_GLOBALS, () =>
        pasteClipboard(view, { html: "<table><tr><td>w1</td><td>w2</td></tr></table>" })
      );
      expect(tableRows(view.state.doc)).toEqual([
        ["table_header:L", "table_header:C", "table_header:w1", "table_header:w2"],
        ["table_cell:l", "table_cell:c", "table_cell:r", "table_cell:"],
      ]);
      expect(delimiterAlignments(handle.getMarkdown())).toEqual([[...ALIGNED, null]]);
      expect(storedAlignments(ydoc)).toEqual([
        [
          [...ALIGNED, "none"],
          [...ALIGNED, "none"],
        ],
      ]);
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

test(`a table whose shared cells store no alignment: each word typed by an editor that read it from Yjs stores "none" in its own cell, and for a body cell in its column's header cell, and in no other`, async () => {
  await typeOverAbsentAlignments();
});

test(`a table whose shared cells store no alignment: a setMarkdown load over it, and the first word typed after the load, store only "none"`, async () => {
  await setMarkdownOverAbsentAlignments();
});

test("a table whose shared cells store no alignment: the typist's two selections after an Undo send no update and keep her Redo", async () => {
  await keepRedoOverAbsentAlignments();
});
