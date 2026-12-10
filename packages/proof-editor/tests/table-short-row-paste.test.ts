/**
 * A paste into a table that the editor holds with a short row throws nothing and writes what the
 * same paste, with the same clipboard, writes into that table once the editor has repaired it; and
 * the repair places a short row's missing cells by where the row comes from
 * (`src/table-editing.ts`).
 *
 * A priority's description editor loads its text with `setMarkdown`, which keeps a short row as
 * written, and the editor repairs the table only at the reader's first edit of it, so the paste
 * meets the table unrepaired.
 *
 * Each paste row runs the real editor stack twice over the same document, loaded by `setMarkdown`:
 * once holding the table unrepaired, and once after an edit of the table has made the editor
 * repair it. Both runs paste the same clipboard, a copy of six cells of a full table, so a row
 * isolates the paste from the copy.
 *
 * A short row that the edit did not make shorter takes its missing cells at its end, as Markdown
 * reads a short row and Go's parse pads it: one the table held as loaded, and one the edit brought
 * in whole, as a paste of Markdown text or a transaction that inserts rows does. An Undo or a
 * Redo, local or shared, makes no row shorter, though a row it gives back can hold fewer cells
 * than before it: one Undo of a paste into a table with a short row gives each cell back the
 * column it held before the paste, and one Redo gives back the table the paste wrote. Those rows
 * run two editors on one document, and the other editor loads the table, so that the history of
 * the one that pastes holds the paste alone. A row that the edit made shorter keeps
 * prosemirror-tables' placement: a deletion from the paragraph before a table into its first
 * header cell puts the header row's missing cell at its start, as Go's reject of the same cut does
 * (`TestRejectSuggestionDeletesTheInsertsText`), so `b` stays over its column. A deletion from
 * that paragraph into the first body row removes the header row, and the empty header row
 * ProseMirror's fitting puts back is that header with its cells cut away, so the body row it cut
 * keeps `D` over its column.
 *
 * The editor writes the repair it appends to a change from the Yjs document, such as a shared
 * Undo, to the Yjs document a microtask later (`src/table-repair.ts`). So the shared Undo rows
 * come in pairs: one presses the Redo in the Undo's own task, before that write, and the other
 * pauses between the two, which lets the write run and reach the other editor. Local Undo has no
 * paused row: prosemirror-history keeps its Redo only while no other editor writes, and the other
 * editor here writes back the cells' `alignment`, which it reads as `null` where the Yjs document
 * stores none and this editor reads Milkdown's default, `"left"`.
 *
 * One more paused row puts a heading above the table, and its one Undo step holds words typed
 * into the heading as well as the paste. The heading's id is written apart from that step, so the
 * Undo gives the heading back its words with the id of the words typed, and Milkdown's heading-id
 * plugin sets the id again in a change of its own inside the Undo's redraw, before Yjs has pushed
 * the item the deferred write folds into.
 *
 * Two more paused rows put a code block with a language in place of the heading, in an editor
 * whose code highlighter answers during the Undo's redraw: always, or for a text it has drawn
 * before. The highlighter's redraw then dispatches a change of its own before the deferred write.
 */

import { expect, setSystemTime, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { cellAround } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yUndoPluginKey, yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import type * as Y from "yjs";
import type { CodeHighlighter, CodeToken } from "../src/code-highlighting";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { pressKey, typeText, withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  pasteHtml,
  pastePlainText,
  placeCaret,
  selectCells,
  tableRows,
  withDomGlobals,
} from "./paste";
import { SHARED_UNDO, withTwoEditors } from "./two-editors";

/** A table a test loads with `setMarkdown`, which keeps its short rows as written, and what the
 *  editor's repair makes of it. */
interface TableFixture {
  name: string;
  markdown: string;
  /** The cells each row holds as loaded. */
  loaded: number[];
  /** Each row of the repaired table, each cell as its type and its text. */
  repaired: string[][];
}

const header = (...texts: string[]) => texts.map((text) => `table_header:${text}`);
const row = (...texts: string[]) => texts.map((text) => `table_cell:${text}`);

const ONE_MISSING_CELL: TableFixture = {
  loaded: [2, 2, 1, 2],
  markdown: "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| c | d |\n",
  name: "a row missing one cell",
  repaired: [header("h1", "h2"), row("a", "b"), row("x", ""), row("c", "d")],
};

const TWO_ADJACENT_MISSING_CELLS: TableFixture = {
  loaded: [3, 3, 1, 3],
  markdown: "| h1 | h2 | h3 |\n| --- | --- | --- |\n| a | b | c |\n| x |\n| d | e | f |\n",
  name: "a row missing two adjacent cells",
  repaired: [header("h1", "h2", "h3"), row("a", "b", "c"), row("x", "", ""), row("d", "e", "f")],
};

const TWO_SHORT_ROWS: TableFixture = {
  loaded: [2, 2, 1, 1, 2],
  markdown: "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| y |\n| c | d |\n",
  name: "two short rows one after the other",
  repaired: [header("h1", "h2"), row("a", "b"), row("x", ""), row("y", ""), row("c", "d")],
};

/** The tables whose short rows the editor holds as written once `setMarkdown` has loaded them,
 *  each with its rows after an edit of the table (`editTheTable`) as `repaired`. */
const TABLES: TableFixture[] = [ONE_MISSING_CELL, TWO_ADJACENT_MISSING_CELLS, TWO_SHORT_ROWS];

/** The document's second table, a full one: the clipboard is copied from it, and one paste
 *  lands in its cell `1`. */
const SECOND_TABLE = "| p | q |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n";
const SECOND_TABLE_ROWS = [header("p", "q"), row("1", "2"), row("3", "4"), row("5", "6")];

/** The paragraph after both tables, at whose end one paste lands. */
const PARAGRAPH = "After the tables.";

/** Where a paste puts the caret, and whether that is in the short-row table. */
interface Target {
  name: string;
  inTheShortTable: boolean;
  text: string;
}

const TARGETS: Target[] = [
  { inTheShortTable: true, name: "with the caret in a full row of the table", text: "a" },
  { inTheShortTable: true, name: "with the caret in the short row", text: "x" },
  { inTheShortTable: false, name: "with the caret in the second table", text: "1" },
  { inTheShortTable: false, name: "with the caret after the tables", text: PARAGRAPH },
];

/** The names a copy and a paste of a table reach: `HTMLElement` for the DOM round trip of a
 *  table, and `CSSStyleRule` for prosemirror-view's walk of `document.styleSheets` as it reads
 *  clipboard HTML (tests/paste-matrix.test.ts). */
const DOM_GLOBALS = ["HTMLElement", "CSSStyleRule"] as const;

const EDITING = { access: "edit", blockSchema: serverBlockSchema } as const;

type NodeJson = {
  type: string;
  attrs?: Record<string, unknown>;
  content?: NodeJson[];
  marks?: unknown[];
  text?: string;
};

/** `node` as JSON without the block ids, which each load mints afresh. */
function withoutBlockIds(node: NodeJson): NodeJson {
  const attrs = { ...node.attrs };
  delete attrs[BLOCK_ID_ATTR];
  return { ...node, attrs, content: node.content?.map(withoutBlockIds) };
}

function textOf(node: NodeJson): string {
  return node.text ?? (node.content ?? []).map(textOf).join("");
}

/** The blocks the editor holds and those the Yjs document holds, which y-prosemirror reads into
 *  a tree as its binding does. Each is compared with its own in the other run: an attribute the
 *  editor holds as null is no attribute in the Yjs document. */
interface Blocks {
  editor: NodeJson[];
  yjsDocument: NodeJson[];
}

function blocksHeld(view: EditorView, ydoc: Y.Doc): Blocks {
  const blocksOf = (doc: ProseMirrorNode) =>
    withoutBlockIds(doc.toJSON() as NodeJson).content ?? [];
  const tree = yXmlFragmentToProseMirrorRootNode(
    ydoc.getXmlFragment("prosemirror"),
    view.state.schema
  );
  return { editor: blocksOf(view.state.doc), yjsDocument: blocksOf(tree) };
}

/** `blocks` as a failure reads them: each table as its rows, each cell as its type and its text,
 *  and any other block as its type and its text. */
function cellsAndText({ editor, yjsDocument }: Blocks) {
  const read = (blocks: NodeJson[]) =>
    blocks.map((block) =>
      block.type === "table"
        ? (block.content ?? []).map((tableRow) =>
            (tableRow.content ?? []).map((cell) => `${cell.type}:${textOf(cell)}`)
          )
        : `${block.type}:${textOf(block)}`
    );
  return { editor: read(editor), yjsDocument: read(yjsDocument) };
}

/** Each row of `doc`'s first table, each cell as its type and its text. */
function firstTable(doc: ProseMirrorNode): string[][] {
  const table = doc.firstChild;
  if (table?.type.spec.tableRole !== "table") throw new Error("the document opens with no table");
  return tableRows(table);
}

/** Each table among `doc`'s blocks, as its rows (`tableRows`). */
function tablesOf(doc: ProseMirrorNode): string[][][] {
  const tables: string[][][] = [];
  doc.forEach((block) => {
    if (block.type.spec.tableRole === "table") tables.push(tableRows(block));
  });
  return tables;
}

/** The position at the end of the one text node of `doc` that reads `text` whole. */
function endOfText(doc: ProseMirrorNode, text: string): number {
  const ends: number[] = [];
  doc.descendants((node, pos) => {
    if (node.isText && node.text === text) ends.push(pos + text.length);
    return true;
  });
  if (ends.length !== 1) {
    throw new Error(`the document holds ${ends.length} text nodes reading ${JSON.stringify(text)}`);
  }
  return ends[0];
}

function cellHolding(doc: ProseMirrorNode, text: string) {
  const $cell = cellAround(doc.resolve(endOfText(doc, text)));
  if ($cell === null) throw new Error(`"${text}" stands in no cell`);
  return $cell;
}

/** The clipboard a reader's copy of the cells `1` to `6` of the second table writes, made once:
 *  the cell selection a drag from `1` to `6` makes, copied through a real `copy` event, which
 *  prosemirror-view's copy handler answers by writing its clipboard serialization. */
let copied: Required<Clipboard> | undefined;
async function theClipboard(): Promise<Required<Clipboard>> {
  if (copied !== undefined) return copied;
  let made: Required<Clipboard> | undefined;
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(SECOND_TABLE);
      const doc = view.state.doc;
      selectCells(view, cellHolding(doc, "1").pos, cellHolding(doc, "6").pos);
      const clipboardData = new window.DataTransfer();
      withDomGlobals(DOM_GLOBALS, () =>
        view.dom.dispatchEvent(
          new window.ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData })
        )
      );
      made = {
        html: clipboardData.getData("text/html"),
        text: clipboardData.getData("text/plain"),
      };
    },
    EDITING
  );
  if (made === undefined || !made.html.includes(">6<")) {
    throw new Error("the copy of the second table's cells wrote no clipboard HTML holding them");
  }
  copied = made;
  return made;
}

/** Makes the editor repair the document's first table as it does at the reader's first edit of
 *  it: an edit that touches the table and nothing in it, the table's own attributes set again. The
 *  edit keeps every row as it was, so the repair reads no row as one the edit made shorter. */
function editTheTable(view: EditorView): void {
  const table = view.state.doc.firstChild;
  if (table === null) throw new Error("the document is empty");
  view.dispatch(view.state.tr.setNodeMarkup(0, undefined, table.attrs));
}

/** What a run of one paste held right before the paste and right after it. */
interface Run {
  beforeThePaste: Blocks;
  afterThePaste: Blocks;
}

/**
 * Loads `table`, the second table and the paragraph with `setMarkdown`, repairs the first table
 * where `repaired` is set, and pastes `clipboard` as prosemirror-view's `doPaste` does
 * (`pasteHtml`), with the caret at the end of `target`'s text.
 */
async function paste(
  table: TableFixture,
  target: Target,
  clipboard: Required<Clipboard>,
  repaired: boolean
): Promise<Run> {
  let run: Run | undefined;
  await withMarksEditor(
    "",
    ({ handle, view, ydoc }) => {
      handle.setMarkdown(`${table.markdown}\n${SECOND_TABLE}\n${PARAGRAPH}\n`);
      expect(
        firstTable(view.state.doc).map((cells) => cells.length),
        "the load did not leave the table's short rows as written"
      ).toEqual(table.loaded);
      if (repaired) {
        editTheTable(view);
        expect(firstTable(view.state.doc), "the repair of the table").toEqual(table.repaired);
      }
      placeCaret(view, endOfText(view.state.doc, target.text));
      const beforeThePaste = blocksHeld(view, ydoc);
      withDomGlobals(DOM_GLOBALS, () => pasteHtml(view, clipboard.html, clipboard.text));
      run = { afterThePaste: blocksHeld(view, ydoc), beforeThePaste };
    },
    EDITING
  );
  if (run === undefined) throw new Error("the editor never ran the paste");
  return run;
}

for (const table of TABLES) {
  test(`${table.name}: the editor's repair puts each missing cell at the end of its row`, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(`${table.markdown}\n${PARAGRAPH}\n`);
        expect(
          firstTable(view.state.doc).map((cells) => cells.length),
          "the load did not leave the table's short rows as written"
        ).toEqual(table.loaded);
        editTheTable(view);
        expect(firstTable(view.state.doc)).toEqual(table.repaired);
      },
      EDITING
    );
  });

  for (const target of TARGETS) {
    test(`${table.name}: a paste ${target.name} writes what the same paste writes into the repaired table`, async () => {
      const clipboard = await theClipboard();
      const unrepaired = await paste(table, target, clipboard, false);
      const repaired = await paste(table, target, clipboard, true);
      // A paste elsewhere leaves the short-row table as it found it, repaired or not.
      const written = ({ afterThePaste }: Run): Blocks =>
        target.inTheShortTable
          ? afterThePaste
          : {
              editor: afterThePaste.editor.slice(1),
              yjsDocument: afterThePaste.yjsDocument.slice(1),
            };
      const otherwise =
        "the paste into the table held with its short rows wrote otherwise than the same paste into the table repaired, in the editor or in the Yjs document";
      // By cells and text first, so that a failure shows the grid each paste left.
      expect(cellsAndText(written(unrepaired)), otherwise).toEqual(cellsAndText(written(repaired)));
      expect(written(unrepaired), otherwise).toEqual(written(repaired));
      if (target.inTheShortTable) {
        expect(
          unrepaired.afterThePaste.editor.filter((block) => block.type === "table"),
          "the paste left another number of tables in the document"
        ).toHaveLength(2);
      } else {
        const { afterThePaste: after, beforeThePaste: before } = unrepaired;
        expect(
          { editor: after.editor[0], yjsDocument: after.yjsDocument[0] },
          "a paste outside the short-row table changed it"
        ).toEqual({ editor: before.editor[0], yjsDocument: before.yjsDocument[0] });
      }
    });
  }
}

/** The paragraph above a full table, at whose end a paste of Markdown text lands. */
const PASTE_HERE = "Paste the table here.";

test(`${TWO_SHORT_ROWS.name}, pasted as Markdown text above a full table: the repair puts each missing cell at the end of its row`, async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`${PASTE_HERE}\n\n${SECOND_TABLE}`);
      placeCaret(view, endOfText(view.state.doc, PASTE_HERE));
      withDomGlobals(DOM_GLOBALS, () => pastePlainText(view, TWO_SHORT_ROWS.markdown));
      // The pasted table is now the document's first table, the full one its second.
      expect(tablesOf(view.state.doc)).toEqual([TWO_SHORT_ROWS.repaired, SECOND_TABLE_ROWS]);
    },
    EDITING
  );
});

test("two short rows that one transaction inserts above a full table's body rows: the repair puts each missing cell at the end of its row", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown(`${SECOND_TABLE}\n${PARAGRAPH}\n`);
      const { schema } = view.state;
      const { paragraph, table_cell, table_row } = schema.nodes;
      const shortRow = (text: string) =>
        table_row.create(null, table_cell.create(null, paragraph.create(null, schema.text(text))));
      const headerRow = view.state.doc.firstChild?.firstChild;
      if (!headerRow) throw new Error("the document opens with no table");
      // Each new row takes the index a full row held before the edit.
      view.dispatch(view.state.tr.insert(1 + headerRow.nodeSize, [shortRow("x"), shortRow("y")]));
      expect(firstTable(view.state.doc)).toEqual([
        header("p", "q"),
        row("x", ""),
        row("y", ""),
        ...SECOND_TABLE_ROWS.slice(1),
      ]);
    },
    EDITING
  );
});

/** Tables that a deletion from the paragraph before each into its first header cell cuts, each
 *  with its rows after the deletion as `repaired`. */
const CUT_TABLES: TableFixture[] = [
  {
    loaded: [2, 2],
    markdown: "Intro QQ\n\n| ZZNext | b |\n| --- | --- |\n| c | d |\n",
    name: "a deletion from the paragraph before a table into its first header cell: the repair puts the header row's missing cell at its start",
    repaired: [header("", "b"), row("c", "d")],
  },
  {
    loaded: [2, 2, 1],
    markdown: "Intro QQ\n\n| ZZNext | b |\n| --- | --- |\n| c | d |\n| e |\n",
    name: "the same deletion above a row the table held short: the repair puts the header row's missing cell at its start and the short row's at its end",
    repaired: [header("", "b"), row("c", "d"), row("e", "")],
  },
];

for (const cut of CUT_TABLES) {
  test(cut.name, async () => {
    await withMarksEditor(
      "",
      ({ handle, view }) => {
        handle.setMarkdown(cut.markdown);
        expect(
          tablesOf(view.state.doc).map((rows) => rows.map((cells) => cells.length)),
          "the load did not leave the table's rows as written"
        ).toEqual([cut.loaded]);
        // From `QQ` through `ZZ`, deleted as Backspace's `deleteSelection` deletes a selection.
        const { doc } = view.state;
        const from = endOfText(doc, "Intro QQ") - "QQ".length;
        const to = endOfText(doc, "ZZNext") - "Next".length;
        view.dispatch(view.state.tr.setSelection(TextSelection.create(doc, from, to)));
        view.dispatch(view.state.tr.deleteSelection());
        expect(tablesOf(view.state.doc)).toEqual([cut.repaired]);
      },
      EDITING
    );
  });
}

test("a deletion from before the table into a body cell keeps D in its original column", async () => {
  await withMarksEditor(
    "Intro QQ\n\n| H1 | H2 |\n| --- | --- |\n| ZZC | D |\n| E | F |\n",
    ({ view }) => {
      const { doc } = view.state;
      const from = endOfText(doc, "Intro QQ") - "QQ".length;
      const to = endOfText(doc, "ZZC") - "C".length;
      view.dispatch(view.state.tr.delete(from, to));
      expect(tablesOf(view.state.doc)).toEqual([[header("", ""), row("", "D"), row("E", "F")]]);
    },
    EDITING
  );
});

test("the same deletion above a row the table held short: the cut body row keeps D in its column and the short row's missing cell goes at its end", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown("Intro QQ\n\n| H1 | H2 |\n| --- | --- |\n| ZZC | D |\n| E | F |\n| G |\n");
      expect(
        tablesOf(view.state.doc).map((rows) => rows.map((cells) => cells.length)),
        "the load did not leave the table's rows as written"
      ).toEqual([[2, 2, 2, 1]]);
      const { doc } = view.state;
      const from = endOfText(doc, "Intro QQ") - "QQ".length;
      const to = endOfText(doc, "ZZC") - "C".length;
      view.dispatch(view.state.tr.delete(from, to));
      expect(tablesOf(view.state.doc)).toEqual([
        [header("", ""), row("", "D"), row("E", "F"), row("G", "")],
      ]);
    },
    EDITING
  );
});

test("a short header row inserted whole keeps its first cell in column one", async () => {
  await withMarksEditor(
    "| H1 | H2 |\n| --- | --- |\n| A | B |\n",
    ({ view }) => {
      const oldHeader = view.state.doc.child(0).child(0);
      const replacement = oldHeader.copy(oldHeader.content.cut(0, oldHeader.child(0).nodeSize));
      view.dispatch(view.state.tr.replaceWith(1, 1 + oldHeader.nodeSize, replacement));
      expect(tablesOf(view.state.doc)).toEqual([[header("H1", ""), row("A", "B")]]);
    },
    EDITING
  );
});

/** A table loaded with its short rows as written and pasted into: the cells `1` to `6` of the
 *  clipboard (`theClipboard`) with the caret at the end of `caret`'s text. `pasted` is each row of
 *  the table the paste writes, and `undone` each row of the table one Undo of the paste gives back,
 *  with every cell in the column it held before the paste and each missing cell at the end of its
 *  row. */
interface PastedFixture {
  name: string;
  markdown: string;
  /** The cells each row holds as loaded. */
  loaded: number[];
  caret: string;
  pasted: string[][];
  undone: string[][];
}

const PASTED_TABLES: PastedFixture[] = [
  {
    caret: "y",
    loaded: [3, 3, 1, 2, 3],
    markdown:
      "| h1 | h2 | h3 |\n| --- | --- | --- |\n| a | b | c |\n| x |\n| y | z |\n| d | e | f |\n",
    name: "a row missing two cells above a row missing one, pasted into with the caret in the second",
    pasted: [
      header("h1", "h2", "h3"),
      row("a", "b", "c"),
      row("x", "", ""),
      row("1", "2", ""),
      row("3", "4", "f"),
      row("5", "6", ""),
    ],
    undone: [
      header("h1", "h2", "h3"),
      row("a", "b", "c"),
      row("x", "", ""),
      row("y", "z", ""),
      row("d", "e", "f"),
    ],
  },
  {
    caret: "x",
    loaded: [2, 1, 1],
    markdown: "| h1 | h2 |\n| --- | --- |\n| x |\n| y |\n",
    name: "two rows missing one cell each, pasted into with the caret in the first",
    pasted: [header("h1", "h2"), row("1", "2"), row("3", "4"), row("5", "6")],
    undone: [header("h1", "h2"), row("x", ""), row("y", "")],
  },
];

const UNDO_MODES = [
  { name: "local Undo", options: { awareness: true, undo: "local" }, pause: false },
  { name: "shared Undo", options: SHARED_UNDO, pause: false },
  {
    name: "shared Undo and a pause between the Undo and the Redo",
    options: SHARED_UNDO,
    pause: true,
  },
] as const;

for (const table of PASTED_TABLES) {
  for (const mode of UNDO_MODES) {
    test(`${table.name}, with ${mode.name}: one Undo gives each cell back the column it held before the paste, and one Redo gives back the table the paste wrote`, async () => {
      const clipboard = await theClipboard();
      await withTwoEditors(
        "",
        async ({ alice, bob, bobHandle, sync }) => {
          // The other editor loads the table, so that Alice's history holds her paste alone.
          bobHandle.setMarkdown(table.markdown);
          sync();
          expect(
            firstTable(alice.state.doc).map((cells) => cells.length),
            "the load did not leave the table's short rows as written"
          ).toEqual(table.loaded);
          // Focused, as the reader who pastes is, so that the cursor plugin publishes her caret
          // after each step as it does in a browser.
          alice.dom.focus();
          placeCaret(alice, endOfText(alice.state.doc, table.caret));
          withDomGlobals(DOM_GLOBALS, () => pasteHtml(alice, clipboard.html, clipboard.text));
          sync();
          expect(firstTable(alice.state.doc), "the paste").toEqual(table.pasted);
          expect(pressKey(alice, "Mod-z").defaultPrevented, "the Undo was not taken").toBe(true);
          sync();
          if (mode.pause) {
            // A microtask turn runs the editor's deferred write of its repair to the Yjs
            // document, and the end of the task runs anything that write queued in turn.
            await Promise.resolve();
            await endOfTask();
            sync();
            expect(
              firstTable(bob.state.doc),
              "the table the other editor reads from the Yjs document after the pause"
            ).toEqual(table.undone);
          }
          expect(firstTable(alice.state.doc), "one Undo of the paste").toEqual(table.undone);
          expect(pressKey(alice, "Mod-Shift-z").defaultPrevented, "the Redo was not taken").toBe(
            true
          );
          sync();
          expect(firstTable(alice.state.doc), "one Redo after the Undo").toEqual(table.pasted);
        },
        { ...mode.options, blockSchema: serverBlockSchema }
      );
    });
  }
}

/** The heading above the table in the row below, and the words the reader types at its end in
 *  the Undo step that also holds her paste into the table. */
const HEADING = "Pasted below";
const HEADING_WORDS = " today";

test("a table with short rows under a heading, typed into and then pasted into in one shared Undo step, with a pause between the Undo and the Redo: one Undo takes out the words and the paste, and one Redo gives back both", async () => {
  const [table] = PASTED_TABLES;
  const clipboard = await theClipboard();
  await withTwoEditors(
    "",
    async ({ alice, aliceDoc, bob, bobDoc, bobHandle, sync }) => {
      const blocks = (view: EditorView, ydoc: Y.Doc) => cellsAndText(blocksHeld(view, ydoc)).editor;
      // The other editor loads the document, so that Alice's history holds her words and her
      // paste alone.
      bobHandle.setMarkdown(`## ${HEADING}\n\n${table.markdown}`);
      sync();
      expect(
        tablesOf(alice.state.doc).map((rows) => rows.map((cells) => cells.length)),
        "the load did not leave the table's short rows as written"
      ).toEqual([table.loaded]);
      alice.dom.focus();
      placeCaret(alice, endOfText(alice.state.doc, HEADING));
      // Yjs folds the reader's edits made within 500 ms of each other into one Undo step. The
      // clock pinned here keeps the words and the paste inside that window whatever the runner's
      // speed, so that the one step this row undoes and redoes holds both.
      setSystemTime(Date.now());
      try {
        typeText(alice, HEADING_WORDS);
        placeCaret(alice, endOfText(alice.state.doc, table.caret));
        withDomGlobals(DOM_GLOBALS, () => pasteHtml(alice, clipboard.html, clipboard.text));
      } finally {
        setSystemTime();
      }
      sync();
      expect(
        yUndoPluginKey.getState(alice.state)?.undoManager.undoStack,
        "the words and the paste in one Undo step"
      ).toHaveLength(1);
      const written = [`heading:${HEADING}${HEADING_WORDS}`, table.pasted];
      expect(blocks(alice, aliceDoc), "the words and the paste").toEqual(written);
      expect(pressKey(alice, "Mod-z").defaultPrevented, "the Undo was not taken").toBe(true);
      sync();
      const undone = [`heading:${HEADING}`, table.undone];
      expect(blocks(alice, aliceDoc), "one Undo of the words and the paste").toEqual(undone);
      // A microtask turn runs the editor's deferred write of its repair to the Yjs document, and
      // the end of the task runs anything that write queued in turn.
      await Promise.resolve();
      await endOfTask();
      sync();
      expect(
        blocks(bob, bobDoc),
        "what the other editor reads from the Yjs document after the pause"
      ).toEqual(undone);
      expect(pressKey(alice, "Mod-Shift-z").defaultPrevented, "the Redo was not taken").toBe(true);
      sync();
      expect(blocks(alice, aliceDoc), "one Redo after the Undo").toEqual(written);
    },
    { ...SHARED_UNDO, blockSchema: serverBlockSchema }
  );
});

/** The code block above the table in the rows below, and the letters the reader types at its end
 *  in the Undo step that also holds her paste into the table. */
const CODE = "let a = 1";
const CODE_LETTERS = "abc";

/** A highlighter that answers every request inside the call. */
const synchronousHighlighter: CodeHighlighter = (text, _language, draw) => {
  draw([{ from: 0, to: Math.min(1, text.length), style: "color: red" }]);
  return () => {};
};

/** A highlighter that answers a text it has drawn before (a cache hit) inside the call, and any
 *  other a 0 ms timer later, unless the editor cancels the request first. */
function cachingHighlighter(): CodeHighlighter {
  const cache = new Map<string, readonly CodeToken[]>();
  return (text, language, draw) => {
    const key = `${language}\n${text}`;
    const hit = cache.get(key);
    if (hit !== undefined) {
      draw(hit);
      return () => {};
    }
    // A real timer, not a fake clock: the row is about where a host's late answer falls among
    // the editor's microtasks, which only the event loop's own order shows.
    const timer = setTimeout(() => {
      const tokens = [{ from: 0, to: Math.min(1, text.length), style: "color: red" }];
      cache.set(key, tokens);
      draw(tokens);
    }, 0);
    return () => clearTimeout(timer);
  };
}

/**
 * Loads a code block in js above the first of `PASTED_TABLES`, types `CODE_LETTERS` at the end of
 * the code and pastes into the table in one shared Undo step, then undoes and redoes that step
 * with a pause between. Where `highlightCode` answers during the Undo's view update, its redraw
 * dispatches a change of its own a microtask after the Undo and before the table repair's deferred
 * write (`src/table-repair.ts`), which no other row has. `waitForTheLoad` lets the highlighter's
 * timers answer the load before the reader types, so that a highlighter with a cache holds the
 * code the Undo gives back.
 */
async function typeIntoCodeAndPasteIntoTable(
  highlightCode: CodeHighlighter,
  waitForTheLoad: boolean
): Promise<void> {
  const [table] = PASTED_TABLES;
  const clipboard = await theClipboard();
  await withTwoEditors(
    "",
    async ({ alice, aliceDoc, bob, bobDoc, bobHandle, sync }) => {
      const blocks = (view: EditorView, ydoc: Y.Doc) => cellsAndText(blocksHeld(view, ydoc)).editor;
      // The other editor loads the document, so that Alice's history holds her letters and her
      // paste alone.
      bobHandle.setMarkdown(`\`\`\`js\n${CODE}\n\`\`\`\n\n${table.markdown}`);
      sync();
      expect(
        tablesOf(alice.state.doc).map((rows) => rows.map((cells) => cells.length)),
        "the load did not leave the table's short rows as written"
      ).toEqual([table.loaded]);
      const code = alice.state.doc.firstChild;
      expect(
        { language: code?.attrs.language, type: code?.type.name },
        "the document's first block"
      ).toEqual({ language: "js", type: "code_block" });
      if (waitForTheLoad) {
        await Promise.resolve();
        await endOfTask();
        sync();
      }
      alice.dom.focus();
      placeCaret(alice, endOfText(alice.state.doc, CODE));
      // As in the heading row, the pinned clock keeps the letters and the paste in one Undo step.
      setSystemTime(Date.now());
      try {
        typeText(alice, CODE_LETTERS);
        placeCaret(alice, endOfText(alice.state.doc, table.caret));
        withDomGlobals(DOM_GLOBALS, () => pasteHtml(alice, clipboard.html, clipboard.text));
      } finally {
        setSystemTime();
      }
      sync();
      expect(
        yUndoPluginKey.getState(alice.state)?.undoManager.undoStack,
        "the letters and the paste in one Undo step"
      ).toHaveLength(1);
      const written = [`code_block:${CODE}${CODE_LETTERS}`, table.pasted];
      expect(blocks(alice, aliceDoc), "the letters and the paste").toEqual(written);
      expect(pressKey(alice, "Mod-z").defaultPrevented, "the Undo was not taken").toBe(true);
      sync();
      const undone = [`code_block:${CODE}`, table.undone];
      expect(blocks(alice, aliceDoc), "one Undo of the letters and the paste").toEqual(undone);
      // A microtask turn runs the editor's deferred write of its repair to the Yjs document, and
      // the end of the task runs anything that write queued in turn.
      await Promise.resolve();
      await endOfTask();
      sync();
      expect(
        blocks(bob, bobDoc),
        "what the other editor reads from the Yjs document after the pause"
      ).toEqual(undone);
      expect(pressKey(alice, "Mod-Shift-z").defaultPrevented, "the Redo was not taken").toBe(true);
      sync();
      expect(blocks(alice, aliceDoc), "one Redo after the Undo").toEqual(written);
    },
    { ...SHARED_UNDO, blockSchema: serverBlockSchema, highlightCode }
  );
}

test("a table with short rows under a code block whose highlighter answers synchronously, typed into and then pasted into in one shared Undo step, with a pause between the Undo and the Redo: one Undo takes out the letters and the paste, and one Redo gives back both", async () => {
  await typeIntoCodeAndPasteIntoTable(synchronousHighlighter, false);
});

test("a table with short rows under a code block whose highlighter answers a text it has drawn before synchronously and any other a timer later, typed into and then pasted into in one shared Undo step, with a pause between the Undo and the Redo: one Undo takes out the letters and the paste, and one Redo gives back both", async () => {
  await typeIntoCodeAndPasteIntoTable(cachingHighlighter(), true);
});
