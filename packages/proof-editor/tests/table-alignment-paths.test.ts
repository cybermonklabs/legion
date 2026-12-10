/**
 * Each way the live editor makes a table cell stores an alignment in the shared document, which an
 * editor built from an earlier release reads as the live editor does and keeps through its typing.
 *
 * The shared document stores no `null` attribute. An editor built before `"none"` was the table
 * cell schema's default reads a cell that stores no alignment as `"left"` and writes that reading
 * back at its next edit of the cell's text, which the other editor receives as an alignment change
 * nobody chose. So in each row Alice makes table cells by one path of the live editor, Bob reads
 * them as such an editor does (`readAsDeployed`), and the row reads the raw `alignment` each cell
 * stores: every cell stores one, and a column nobody aligned stores `"none"`. Bob then types a
 * word into the table's first header cell and into its last body cell, and no cell's stored
 * alignment changes; both editors write each column nobody aligned as `---`.
 *
 * The second group pastes onto the header cells and a body cell of a table whose columns align
 * left, centre and right: a pasted cell with no alignment of its own keeps the alignment of the
 * cell it replaces, and a column a paste adds aligns nowhere.
 *
 * The last group is the table whose shared cells store no alignment at all, as an editor of an
 * earlier release writes one it loaded from Markdown (tests/table-alignment-room.ts).
 */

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
  DOM_GLOBALS,
  delimiterAlignments,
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
  keepRedoOverAbsentAlignments,
  ROOM,
  readAsDeployed,
  SET_MARKDOWN_WRITES,
  setMarkdownOverAbsentAlignments,
  typeOverAbsentAlignments,
} from "./table-alignment-room";
import { type Room, withTwoEditors } from "./two-editors";

/** A table whose columns align nowhere. */
const TABLE = "| a | b |\n| --- | --- |\n| c | d |\n";

/** The word the earlier release's editor types into the cells a path made. */
const WORD = "word";

/** A `rows` by `columns` table of cells that each store `"none"`. */
function unaligned(rows: number, columns: number): string[][] {
  return Array.from({ length: rows }, () => Array.from({ length: columns }, () => "none"));
}

/** The one table among `doc`'s blocks, and its position. */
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

/** The position at the end of the text of the table's cell at `row` and `column`: where the
 *  caret stands after a click past the cell's last character, or in an empty cell. A cell holds
 *  one paragraph, whose text ends right before the paragraph and the cell close. */
function endOfCell(doc: ProseMirrorNode, row: number, column: number): number {
  const table = theTable(doc);
  let pos = table.pos + 1;
  for (let r = 0; r < row; r += 1) pos += table.node.child(r).nodeSize;
  const cells = table.node.child(row);
  pos += 1;
  for (let c = 0; c < column; c += 1) pos += cells.child(c).nodeSize;
  return pos + cells.child(column).nodeSize - 2;
}

/** Has `view` type `WORD` at the end of the text of the table's cell at `row` and `column`,
 *  relays it, and checks that the other editor holds it. */
function typeIntoCell(room: Room, view: EditorView, row: number, column: number): void {
  placeCaret(view, endOfCell(view.state.doc, row, column));
  typeText(view, WORD);
  room.sync();
  const other = view === room.alice ? room.bob : room.alice;
  expect(tableRows(other.state.doc), `the word typed in row ${row}, column ${column}`).toEqual(
    tableRows(view.state.doc)
  );
  expect(theTable(view.state.doc).node.child(row).child(column).textContent).toEndWith(WORD);
}

/** The columns of each table of `stored` as a Markdown writer spells them: a header cell's
 *  `"none"` is `---`, which `delimiterAlignments` reads as `null`. */
function writtenColumns(stored: string[][][]): ColumnAlignment[][] {
  return stored.map(([headers = []]) =>
    headers.map((alignment) => (alignment === "none" ? null : (alignment as ColumnAlignment)))
  );
}

/** Checks that `view` holds the one empty paragraph of a room opened with `""`. */
function expectTheEmptyParagraph(view: EditorView): void {
  expect(blocks(view.state.doc), "the document the path starts from").toEqual([["paragraph", ""]]);
}

/** Puts the caret in the one empty paragraph of a room opened with `""`. */
function caretInTheEmptyParagraph(view: EditorView): void {
  expectTheEmptyParagraph(view);
  placeCaret(view, 1);
}

/** Selects the cells from the one holding `from` to the one holding `to`. */
function selectBetween(view: EditorView, from: string, to: string): void {
  const { doc } = view.state;
  selectCells(view, cellHolding(doc, from), cellHolding(doc, to));
}

/**
 * Drops `html` onto document position `pos` through prosemirror-view's own drop handler, as a
 * reader's drag of a table from another page does. happy-dom has no layout, so for this one event
 * the view's `posAtCoords`, which the handler and the editor's own drop guards read the drop point
 * with, answers `pos`; and happy-dom's `DragEvent` carries neither a drag's payload nor its
 * coordinates, which are set on the event.
 */
function dropHtml(view: EditorView, pos: number, html: string): void {
  const dataTransfer = new window.DataTransfer();
  dataTransfer.setData("text/html", html);
  const event = new window.DragEvent("drop", { bubbles: true, cancelable: true });
  Object.defineProperties(event, {
    clientX: { value: 0 },
    clientY: { value: 0 },
    dataTransfer: { value: dataTransfer },
  });
  view.posAtCoords = () => ({ inside: -1, pos });
  try {
    withDomGlobals(DOM_GLOBALS, () => view.dispatchEvent(event));
  } finally {
    Reflect.deleteProperty(view, "posAtCoords");
  }
  expect(event.defaultPrevented, "the drop was not taken").toBe(true);
}

/** Runs the table command `item` with the caret at the end of the text `text`. */
function runTableItem(view: EditorView, text: string, item: TableItem): void {
  placeCaret(view, endOfText(view.state.doc, text));
  expect(runTableAction(view, tableContext(view), item), `the ${item} command`).toBe(true);
}

/** The document service's `"none"`, written into each cell of the shared document. */
function storeNone(server: Y.Doc): void {
  server.transact(() => {
    for (const cell of storedCells(server).flat(2)) cell.setAttribute("alignment", "none");
  });
}

/** Writes the first table of `markdown` into the shared document with only its rows at `rows`,
 *  as a writer with no live editor can send one: each block keeps the id the parse gave it, and
 *  each cell stores the document service's `"none"`. */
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

/** A table whose two body rows, without its header row, are a table with no header row. */
const BODY_ROWS_TABLE = "| h1 | h2 |\n| --- | --- |\n| a | b |\n| c | d |\n";

/** One path by which the live editor makes table cells. */
interface CellPath {
  name: string;
  /** The Markdown the room opens with, `""` when it is not given. */
  seed?: string;
  /** What the server's document holds further when the editors open it, written against the
   *  headless engine's schema. */
  store?: (server: Y.Doc, headless: HeadlessProofEditor) => void;
  /** Makes the table, or its new cells, in Alice, or in Bob where `madeByBob` is set. */
  make(room: Room, headless: HeadlessProofEditor): void | Promise<void>;
  /** Bob makes the cells and Alice reads them as an earlier release does: the path parses
   *  through the parser of the editor the room opened last. */
  madeByBob?: boolean;
  /** The `alignment` each cell of each table of the shared document stores after `make`. */
  stored: string[][][];
}

const PATHS: CellPath[] = [
  {
    make: ({ aliceHandle }) => aliceHandle.setMarkdown(TABLE),
    name: "setMarkdown",
    stored: [unaligned(2, 2)],
  },
  {
    // Both editors read the cells as they open. Bob reads as an earlier release only from his
    // first edit on, but a cell that stores an alignment reads as that alignment in every
    // release; the release's default reads only a cell that stores none.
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
    // A table of a header row alone, which the load keeps; Alice's first edit of it repairs it
    // (src/table-repair.ts), which adds a body row.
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
    // A table with no header row, which the load keeps; Alice's first edit of it repairs it
    // (src/table-repair.ts), which makes its first row the header (`promotedHeader`).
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
    // A suggestion's accept parses its text through the module-wide parser of proof-sdk's marks
    // plugin, which each editor sets to its own `parserCtx` as it opens (`setDefaultMarkdownParser`
    // in src/lib.ts), so it holds the parser of the editor the room opened last, Bob's.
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
    const headless = await createHeadlessProof({ blockSchema: serverBlockSchema });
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
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  await withTwoEditors(
    "",
    (room) => {
      readAsDeployed(room.bob);
      prosemirrorToYXmlFragment(parseMarkdown(TABLE), room.server.getXmlFragment("prosemirror"));
      room.sync();
      const absent = [unaligned(2, 2).map((cells) => cells.map(() => NOT_STORED))];
      expect(storedAlignments(room.server)).toEqual(absent);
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

/** A table whose columns align left, centre and right, each header cell named for its column. */
const ALIGNED_TABLE = "| L | C | R |\n| :--- | :---: | ---: |\n| l | c | r |\n";

/** The alignment of each column of `ALIGNED_TABLE`, as its delimiter row spells it and as each of
 *  its cells holds it. */
const ALIGNED: ColumnAlignment[] = ["left", "center", "right"];

/** What each clipboard of the second group holds, and the text its paste leaves in the cell it
 *  lands in. */
const PASTES: { name: string; clipboard: Clipboard; lands: string }[] = [
  { clipboard: { text: "word" }, lands: "word", name: "plain text" },
  { clipboard: { text: "w1\tw2" }, lands: "w1", name: "tab-separated values" },
  {
    clipboard: { html: "<table><tr><td>word</td></tr></table>" },
    lands: "word",
    name: "an unstyled HTML cell",
  },
];

/** The cells of `ALIGNED_TABLE` a paste lands on: each header cell, and the body cell `c`. */
const TARGETS = [
  { column: 0, row: 0, text: "L" },
  { column: 1, row: 0, text: "C" },
  { column: 2, row: 0, text: "R" },
  { column: 1, row: 1, text: "c" },
];

/** Checks that the cell at `row` and `column` of `ALIGNED_TABLE` holds `lands` after a paste,
 *  and that each column keeps its alignment: in the delimiter row of `markdown`, in each header
 *  cell's stored alignment, and in each cell's. */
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

test(`a table whose shared cells store no alignment: each word typed by an editor that read it from Yjs stores "none" in its own cell and in no other`, async () => {
  await typeOverAbsentAlignments();
});

test(`a table whose shared cells store no alignment: a setMarkdown load over it, and the first word typed after the load, store only "none"`, async () => {
  expect(await setMarkdownOverAbsentAlignments()).toEqual(SET_MARKDOWN_WRITES);
});

test("a table whose shared cells store no alignment: the typist's two selections after an Undo send no update and keep her Redo", async () => {
  await keepRedoOverAbsentAlignments();
});
