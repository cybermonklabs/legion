/**
 * A body the live editor loads with `setMarkdown` reads as the headless engine reads it. The pmdoc
 * fixture table (`packages/envoy/internal/dispatch/pmdoc/testdata/fixtures.json`) stores, for each
 * file of its corpus, the reading of the engine's parse (`readDocument`, as `gen/gen.ts` takes it),
 * which Go's reader is held to as well; the first row loads every fixture's Markdown into one live
 * editor and reads its document the same way. A fixture that reads otherwise is a defect of the
 * live parse, never of the table, so no fixture is left out and no reading is regenerated.
 *
 * A load is not an edit: prosemirror-tables' `fixTables`, which gives a table with a header row
 * alone a cell for each column of its empty body row, waits for the table's first edit after
 * `setMarkdown`, after `setDocumentJSON` and after the third load, the live document's first
 * sync, which `createProofEditor` builds a batch of blocks at a time from the Yjs document the
 * server holds (`src/table-editing.ts`, `src/progressive-build.ts`). The next rows load the
 * corpus's `table-header-only` fixture each of those three ways and hold that the load leaves the
 * table as the engine reads it; that `setMarkdown` and `setDocumentJSON` write it as the engine
 * writes it, and that the first sync writes no body row of empty cells and nothing to the Yjs
 * document; and that the repair then runs at the table's first edit. Another writer's change is
 * no edit of this reader's either: the two rows after them send the same table to an open editor
 * as a peer's Yjs update, and hold that the editor writes nothing back and that the table's first
 * edit repairs it, and that the reader's undo of deleting that table, through y-prosemirror's own
 * undo manager, brings it back repaired. The table of rows after those holds that such a table,
 * unrepaired after the first sync or after another writer's change, is safe under the reader's
 * keys: from the end of either header cell, a vertical arrow takes no cell and no caret from the
 * empty body row, whose slots no cell fills, and writes nothing, so the edit after it changes
 * that header cell alone, or the paragraph after the table, and keeps both columns. The four rows
 * after it hold the same of a short row, which a `setMarkdown` load leaves unrepaired: no arrow
 * takes the slot after its last cell, alone or inside a rectangle of cells. The next holds that
 * the wrapped `tableEditing` keeps a whole table node-selected as the preset's own did. The last
 * holds the writer: what the live editor writes is what the engine writes, so a document it saves
 * and loads again reads as the engine reads it.
 */

import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import {
  EditorState,
  NodeSelection,
  type Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { CellSelection, tableEditingKey } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, undo, yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import { type DocumentReading, readDocument } from "../src/document-reading";
import { blockIdsPluginKey } from "../src/editor/schema/block-ids-plugin";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { DOCUMENT_LOAD_META } from "../src/table-editing";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

interface Fixture {
  name: string;
  markdown: string;
  reading: DocumentReading;
  /** The parsed document as one Yjs update, base64: the room's state as the server holds it. */
  yjs_update_v1_b64: string;
}

const fixtures: Fixture[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
);

/** The text the editor holds before the first fixture, so a load that replaced nothing shows. */
const SENTINEL_INITIAL_TEXT = "SENTINEL_INITIAL_TEXT";

/** Where `live` first reads otherwise than `fixture`: the first table or paragraph that differs. */
function firstDifference(live: DocumentReading, fixture: DocumentReading): string {
  for (const key of ["tables", "paragraphs"] as const) {
    for (let index = 0; index < Math.max(live[key].length, fixture[key].length); index++) {
      if (!Bun.deepEquals(live[key][index], fixture[key][index])) {
        return `${key}[${index}] reads ${JSON.stringify(live[key][index])} live, ${JSON.stringify(fixture[key][index])} in the table (${live[key].length} ${key} live, ${fixture[key].length} in the table)`;
      }
    }
  }
  return "a difference outside its tables and paragraphs";
}

test("live editor setMarkdown matches every pmdoc fixture table reading", async () => {
  if (fixtures.length === 0) {
    throw new Error("UNKNOWN: fixtures.json holds no fixture, so no reading is compared");
  }
  const names = fixtures.map((fixture) => fixture.name);
  expect(
    names.filter((name, index) => names.indexOf(name) !== index),
    "fixtures.json names these fixtures more than once"
  ).toEqual([]);
  expect(
    fixtures.length,
    "fixtures.json holds fewer fixtures than its corpus"
  ).toBeGreaterThanOrEqual(209);

  const mismatches: { name: string; difference: string }[] = [];
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ handle, view }) => {
      expect(
        readDocument(view.state.doc, window.document).paragraphs.map(({ text }) => text),
        "the editor does not start from the document it was seeded with"
      ).toEqual([SENTINEL_INITIAL_TEXT]);
      for (const { name, markdown, reading } of fixtures) {
        try {
          handle.setMarkdown(markdown);
        } catch (error) {
          mismatches.push({ name, difference: `setMarkdown threw ${error}` });
          continue;
        }
        const live = readDocument(handle.view.state.doc, window.document);
        if (!Bun.deepEquals(live, reading)) {
          mismatches.push({ name, difference: firstDifference(live, reading) });
        }
      }
    },
    { blockSchema: serverBlockSchema }
  );
  const matched = fixtures.length - mismatches.length;
  console.log(`live-headless-parity: matched ${matched}/${fixtures.length} fixture readings`);
  expect(
    mismatches.map(({ name }) => name),
    `the live editor reads ${mismatches.length} of ${fixtures.length} fixtures otherwise than the engine:\n` +
      mismatches.map(({ name, difference }) => `${name}: ${difference}`).join("\n")
  ).toEqual([]);
});

/** The corpus's table with a header row alone (`testdata/corpus/table-header-only.md`), which
 *  every reader reads as that row and one empty body row. */
function headerOnlyTable(): Fixture {
  const entry = fixtures.find(({ name }) => name === "table-header-only");
  if (entry === undefined) throw new Error("fixtures.json holds no table-header-only fixture");
  return entry;
}

/** The rows a header-only table reads as until its first edit: its header row and a body row of
 *  no cells. */
const UNREPAIRED = ["table_header_row[table_header, table_header]", "table_row[]"];
/** The rows it reads as once its first edit has repaired it: a cell for each column. */
const REPAIRED = [
  "table_header_row[table_header, table_header]",
  "table_row[table_cell, table_cell]",
];

/** The first table of `doc` and where it starts, or undefined where `doc` holds none. */
function findTable(doc: ProseMirrorNode): { table: ProseMirrorNode; at: number } | undefined {
  let found: { table: ProseMirrorNode; at: number } | undefined;
  doc.descendants((node, at) => {
    if (found === undefined && node.type.name === "table") found = { table: node, at };
    return found === undefined;
  });
  return found;
}

/** The first table of `doc`, and where it starts. */
function firstTable(doc: ProseMirrorNode): { table: ProseMirrorNode; at: number } {
  const found = findTable(doc);
  if (found === undefined) throw new Error("the document holds no table");
  return found;
}

/** The type of each row of `table`, with the type of each of its cells. */
function rows(table: ProseMirrorNode): string[] {
  const read: string[] = [];
  table.forEach((row) => {
    const cells: string[] = [];
    row.forEach((cell) => {
      cells.push(cell.type.name);
    });
    read.push(`${row.type.name}[${cells.join(", ")}]`);
  });
  return read;
}

/** The lines of `markdown` that are a table row of empty cells alone, such as `|  |  |`. */
function emptyCellRows(markdown: string): string[] {
  return markdown.split("\n").filter((line) => /^\|(?:[ \t]*\|)+[ \t]*$/.test(line));
}

/** The position after the text node of `doc` that holds `text` alone, such as a header cell's. */
function endOfText(doc: ProseMirrorNode, text: string): number {
  let end: number | undefined;
  doc.descendants((node, at) => {
    if (end === undefined && node.isText && node.text === text) end = at + node.nodeSize;
    return end === undefined;
  });
  if (end === undefined) throw new Error(`the document holds no text node "${text}"`);
  return end;
}

/** An ordinary edit of the table: an `x` typed after the `h1` of its first header cell. */
function typeInTheFirstHeaderCell(view: EditorView): void {
  view.dispatch(view.state.tr.insertText("x", endOfText(view.state.doc, "h1")));
}

test("first edit inside a header-only table after setMarkdown repairs the empty body row", async () => {
  const { markdown } = headerOnlyTable();
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ handle, view }) => {
      const applied = spyOn(EditorState.prototype, "applyTransaction");
      let dispatched: { root: Transaction; transactions: readonly Transaction[] }[];
      try {
        handle.setMarkdown(markdown);
        dispatched = applied.mock.calls.map(([root], index) => {
          const result = applied.mock.results[index];
          return { root, transactions: result?.type === "return" ? result.value.transactions : [] };
        });
      } finally {
        applied.mockRestore();
      }

      // The case this row holds: the load is marked, and the block-id plugin, registered after
      // the table plugins, stamps the loaded blocks in a transaction appended to it, so
      // `tableEditing` is called a second time with that unmarked transaction alone.
      const stamps = dispatched.flatMap(({ root, transactions }) =>
        root.getMeta(DOCUMENT_LOAD_META) === true
          ? transactions.filter(
              (transaction) =>
                transaction.getMeta("appendedTransaction") === root &&
                (transaction.getMeta(blockIdsPluginKey)?.stamped ?? 0) > 0
            )
          : []
      );
      if (stamps.length === 0) {
        throw new Error(
          "UNKNOWN: setMarkdown's dispatch appended no block-id stamp to its marked transaction, so the repair's second call never happened"
        );
      }
      expect(
        rows(firstTable(view.state.doc).table),
        "the load repaired the table: its empty body row holds cells its Markdown does not"
      ).toEqual(UNREPAIRED);
      expect(
        handle.getMarkdown(),
        "after setMarkdown the live editor writes the table otherwise than the engine writes its own reading"
      ).toBe(engine.serializeMarkdown(engine.parseMarkdown(markdown)));

      typeInTheFirstHeaderCell(view);

      expect(
        rows(firstTable(view.state.doc).table),
        "the first edit of the table did not repair its empty body row"
      ).toEqual(REPAIRED);
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

test("first edit inside a header-only table after setDocumentJSON repairs the empty body row", async () => {
  const { markdown } = headerOnlyTable();
  // The tree another reader built of the same Markdown, as a host hands it over: the engine's.
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const tree = engine.parseMarkdown(markdown);
  expect(rows(firstTable(tree).table), "the engine's reading of the table").toEqual(UNREPAIRED);
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ handle, view }) => {
      handle.setDocumentJSON(tree.toJSON());
      expect(
        rows(firstTable(view.state.doc).table),
        "the load repaired the table: its empty body row holds cells its tree does not"
      ).toEqual(UNREPAIRED);
      expect(
        handle.getMarkdown(),
        "after setDocumentJSON the live editor writes the table otherwise than the engine writes the tree it loaded"
      ).toBe(engine.serializeMarkdown(tree));

      typeInTheFirstHeaderCell(view);

      expect(
        rows(firstTable(view.state.doc).table),
        "the first edit of the table did not repair its empty body row"
      ).toEqual(REPAIRED);
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

test("the live document's first sync of a header-only table writes nothing, and the first edit inside it repairs the empty body row", async () => {
  const { yjs_update_v1_b64 } = headerOnlyTable();
  // The room's state as the server holds it, which `createProofEditor` builds into the editor a
  // batch of blocks at a time: its construction, then `bind`.
  const ydoc = new Y.Doc();
  Y.applyUpdate(ydoc, Buffer.from(yjs_update_v1_b64, "base64"));
  // Counted from before the editor exists, so a write of the build itself is counted too.
  let updates = 0;
  ydoc.on("update", () => {
    updates += 1;
  });
  await withMarksEditor(
    ydoc,
    ({ handle, view }) => {
      expect(
        rows(firstTable(view.state.doc).table),
        "the first sync repaired the table: its empty body row holds cells the stored document does not"
      ).toEqual(UNREPAIRED);
      expect(
        emptyCellRows(handle.getMarkdown()),
        "after the first sync the live editor writes a body row of empty cells the stored document does not hold"
      ).toEqual([]);
      expect(updates, "the first sync wrote to the Yjs document").toBe(0);

      // A transaction that only moves the caret. y-prosemirror's binding writes what the editor
      // holds and the Yjs document does not at the first transaction after it adopts the build,
      // so a table the build repaired reaches the room here, as a version no one wrote.
      view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
      expect(
        updates,
        "the first transaction after the first sync, which only moved the caret, wrote to the Yjs document"
      ).toBe(0);

      typeInTheFirstHeaderCell(view);

      expect(
        rows(firstTable(view.state.doc).table),
        "the first edit of the table did not repair its empty body row"
      ).toEqual(REPAIRED);
      expect(
        updates,
        "the first edit never reached the Yjs document, so the count reads a document the editor does not write"
      ).toBeGreaterThan(0);
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

/** Appends the blocks of `tree` to the editor's document `ydoc` as another writer's change, as an
 *  agent's write through the API reaches the room: a peer brought up to date with `ydoc` appends
 *  them in one transaction, and `ydoc` takes what the peer holds that it lacks. */
function appendAsAnotherWriter(ydoc: Y.Doc, tree: ProseMirrorNode): void {
  const peer = new Y.Doc();
  Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
  const theirs = new Y.Doc();
  prosemirrorToYXmlFragment(tree, theirs.getXmlFragment("prosemirror"));
  // `prosemirrorToYXmlFragment` writes elements and text alone, never a hook.
  const blocks = theirs
    .getXmlFragment("prosemirror")
    .toArray()
    .map((block) => block.clone() as Y.XmlElement | Y.XmlText);
  peer.transact(() => {
    peer.getXmlFragment("prosemirror").push(blocks);
  });
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(ydoc)));
}

test("a header-only table another writer sends to the open editor writes nothing back, and the first edit inside it repairs the empty body row", async () => {
  const { markdown } = headerOnlyTable();
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ handle, view, ydoc }) => {
      appendAsAnotherWriter(ydoc, engine.parseMarkdown(markdown));
      // Counted from right after their change, so every update counted is this editor's.
      let updates = 0;
      ydoc.on("update", () => {
        updates += 1;
      });

      expect(
        rows(firstTable(view.state.doc).table),
        "the other writer's change was repaired as it arrived: its empty body row holds cells their document does not"
      ).toEqual(UNREPAIRED);
      expect(
        emptyCellRows(handle.getMarkdown()),
        "after the other writer's change the live editor writes a body row of empty cells their document does not hold"
      ).toEqual([]);
      expect(
        updates,
        "the editor wrote back to the Yjs document as the other writer's change arrived"
      ).toBe(0);

      // A transaction that only moves the caret, at which the binding would write a repair the
      // editor made of their change and the Yjs document does not hold.
      view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
      expect(
        updates,
        "the first transaction after the other writer's change, which only moved the caret, wrote to the Yjs document"
      ).toBe(0);

      typeInTheFirstHeaderCell(view);

      expect(
        rows(firstTable(view.state.doc).table),
        "the first edit of the table did not repair its empty body row"
      ).toEqual(REPAIRED);
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

test("a reader's undo, through y-prosemirror's undo manager, of deleting a header-only table another writer sent brings the table back repaired", async () => {
  const { markdown } = headerOnlyTable();
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ depths, view, ydoc }) => {
      appendAsAnotherWriter(ydoc, engine.parseMarkdown(markdown));
      expect(
        rows(firstTable(view.state.doc).table),
        "the other writer's change was repaired as it arrived: its empty body row holds cells their document does not"
      ).toEqual(UNREPAIRED);

      // The undo is of a delete, not of a typed character: the block-id stamp after a first edit's
      // repair carries `addToHistory: false`, so y-prosemirror writes the edit, its repair and the
      // stamp in one Yjs transaction its undo manager does not capture, and Mod-z on that edit is
      // prosemirror-history's, a local edit the repair follows anyway.
      const { table, at } = firstTable(view.state.doc);
      view.dispatch(view.state.tr.delete(at, at + table.nodeSize));
      expect(
        depths().yjs,
        "y-prosemirror's undo manager did not capture the reader's delete of the table"
      ).toBe(1);

      // y-prosemirror's undo puts the table back in the Yjs document as the other writer sent it,
      // and brings it to the editor as a change marked `isUndoRedoOperation`: the reader's own,
      // which the repair follows.
      expect(undo(view.state), "y-prosemirror's undo manager undid nothing").toBe(true);
      expect(
        rows(firstTable(view.state.doc).table),
        "the reader's undo brought the other writer's table back without the repair"
      ).toEqual(REPAIRED);
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

/** The header cells of the corpus table, each by the text it holds. */
const HEADER_CELLS = ["h1", "h2"] as const;
type HeaderCell = (typeof HEADER_CELLS)[number];

/** What a document holds of its first table: each row's type with the types of its cells, each
 *  cell's text, and the text of whatever precedes and follows the table. */
interface TableReading {
  before: string;
  rows: string[];
  cells: string[];
  after: string;
}

/** `doc`'s first table as a `TableReading`, or `no table` where `doc` holds none. */
function tableReading(doc: ProseMirrorNode): TableReading | "no table" {
  const found = findTable(doc);
  if (found === undefined) return "no table";
  const cells: string[] = [];
  found.table.forEach((row) => {
    row.forEach((cell) => {
      cells.push(cell.textContent);
    });
  });
  return {
    after: doc.textBetween(found.at + found.table.nodeSize, doc.content.size, "\n"),
    before: doc.textBetween(0, found.at, "\n"),
    cells,
    rows: rows(found.table),
  };
}

/** The first table as the editor holds it and as the Yjs document holds it, which y-prosemirror
 *  reads into a tree as its binding does. */
function bothReadings({ view, ydoc }: MarksEditor) {
  const tree = yXmlFragmentToProseMirrorRootNode(
    ydoc.getXmlFragment("prosemirror"),
    view.state.schema
  );
  return { editor: tableReading(view.state.doc), yjsDocument: tableReading(tree) };
}

/** What `selection` holds, as a failure shows it: each cell of a cell selection by its type and
 *  text, or a caret by the text of its text block with `|` where the caret stands. */
function selected(selection: Selection): string {
  if (selection instanceof CellSelection) {
    const cells: string[] = [];
    selection.forEachCell((cell) => {
      cells.push(`${cell.type.name} "${cell.textContent}"`);
    });
    return `cells: ${cells.join(", ")}`;
  }
  if (selection instanceof TextSelection && selection.empty) {
    const { parent, parentOffset } = selection.$head;
    const before = parent.textBetween(0, parentOffset);
    return `caret: "${before}|${parent.textBetween(parentOffset, parent.content.size)}"`;
  }
  return `${selection.constructor.name} from ${selection.from} to ${selection.to}`;
}

/** Presses `arrow`, a vertical arrow, as a browser's reader presses it in a text block of one
 *  line. happy-dom lays nothing out, and `view.endOfTextblock` reads from the page's geometry
 *  whether the caret stands on its block's first or last line, which prosemirror-tables asks
 *  before an arrow leaves a cell. So for the press, and no longer, `view` answers what a browser
 *  answers with the caret at the end of `h1`: true for both vertical directions. The press must
 *  ask it, so a key that reached no handler of a table fails here rather than moving nothing. */
function pressOnOneLine(
  { press, view }: MarksEditor,
  arrow: "ArrowDown" | "ArrowUp" | "Shift-ArrowDown" | "Shift-ArrowUp"
) {
  const measured = view.endOfTextblock.bind(view);
  const asked = spyOn(view, "endOfTextblock").mockImplementation((dir, state) =>
    dir === "up" || dir === "down" ? true : measured(dir, state)
  );
  try {
    press(arrow);
    expect(
      asked.mock.calls.map(([dir]) => dir),
      `no key handler asked whether the caret stands on its block's first or last line, so ${arrow} reached none that moves between cells`
    ).toContain(arrow.endsWith("Up") ? "up" : "down");
  } finally {
    asked.mockRestore();
  }
}

/** Types `text` over the selection as ProseMirror takes a typed character: it offers the text to
 *  each `handleTextInput` and, when none takes it, inserts it over the selection itself
 *  (prosemirror-view's keypress handler, and `readDOMChange` for a change it read off the page). */
function typeText(view: EditorView, text: string): void {
  const { $from, $to } = view.state.selection;
  const deflt = () => view.state.tr.insertText(text);
  const taken = view.someProp("handleTextInput", (handleTextInput) =>
    handleTextInput(view, $from.pos, $to.pos, text, deflt)
  );
  if (!taken) view.dispatch(deflt());
}

/** An open editor that holds the corpus's header-only table unrepaired. */
type HeldUnrepaired = MarksEditor & {
  /** How many updates the Yjs document has taken that only this editor can have written. */
  updates(): number;
};

const EDITING = { access: "edit", blockSchema: serverBlockSchema } as const;

/** The two ways an open editor comes to hold the corpus's header-only table unrepaired. Each
 *  runs `run` in such an editor, whose document holds `before` before the table and the blocks
 *  of `after`, when it is given, after the table. */
const HELD_UNREPAIRED: {
  path: string;
  before: string;
  hold(run: (held: HeldUnrepaired) => void, after?: string): Promise<void>;
}[] = [
  {
    before: "",
    path: "after the live first sync",
    async hold(run, after) {
      // The room's state as the server holds it, which the editor builds at its open: the
      // fixture's document, and what another writer appended to it before the open.
      const ydoc = new Y.Doc();
      Y.applyUpdate(ydoc, Buffer.from(headerOnlyTable().yjs_update_v1_b64, "base64"));
      if (after !== undefined) {
        const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
        appendAsAnotherWriter(ydoc, engine.parseMarkdown(after));
      }
      // Counted from before the editor exists, so a write of the build itself is counted too.
      let updates = 0;
      ydoc.on("update", () => {
        updates += 1;
      });
      await withMarksEditor(ydoc, (editor) => run({ ...editor, updates: () => updates }), EDITING);
    },
  },
  {
    before: SENTINEL_INITIAL_TEXT,
    path: "after another writer's change",
    async hold(run, after) {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
      const theirs = headerOnlyTable().markdown + (after === undefined ? "" : `\n${after}`);
      await withMarksEditor(
        SENTINEL_INITIAL_TEXT,
        (editor) => {
          appendAsAnotherWriter(editor.ydoc, engine.parseMarkdown(theirs));
          // Counted from right after their change, so every update counted is this editor's.
          let updates = 0;
          editor.ydoc.on("update", () => {
            updates += 1;
          });
          run({ ...editor, updates: () => updates });
        },
        EDITING
      );
    },
  },
];

/** The table once an edit inside it has left `text` in the header cell `cell`: the other header
 *  cell as it was, both columns, and the two empty cells the repair gives the body row. */
function repairedWith(cell: HeaderCell, text: string): Omit<TableReading, "before"> {
  const headers = HEADER_CELLS.map((header) => (header === cell ? text : header));
  return { after: "", cells: [...headers, "", ""], rows: REPAIRED };
}

/** A paragraph after the table, for the rows whose arrow leaves the table. */
const AFTER_THE_TABLE = "After the table.";

/** What the reader presses with the caret at the end of a header cell, a vertical arrow and then
 *  an edit, and what must come of each. Under each header cell the table's grid holds a slot no
 *  cell fills, which prosemirror-tables' arrows take for a cell: unguarded, Shift+ArrowDown
 *  selects the whole header row as one cell, which Backspace deletes with the table and a typed
 *  character replaces, dropping a column, and ArrowDown puts the caret at the start of `h1`. */
const ARROW_THEN_EDIT: {
  keys: string;
  /** The Markdown of what the document holds after the table: nothing, where it is left out. */
  after?: string;
  arrow: "ArrowDown" | "Shift-ArrowDown";
  /** What the arrow must leave selected, as `selected` reads it. */
  selects(cell: HeaderCell): string;
  edit(held: HeldUnrepaired): void;
  /** What the editor and the Yjs document must hold, of the table and after it, after the edit. */
  leaves(cell: HeaderCell): Omit<TableReading, "before">;
}[] = [
  {
    arrow: "Shift-ArrowDown",
    edit: ({ press }) => press("Backspace"),
    keys: "Shift+ArrowDown selects that cell alone, and Backspace empties it",
    leaves: (cell) => repairedWith(cell, ""),
    selects: (cell) => `cells: table_header "${cell}"`,
  },
  {
    arrow: "Shift-ArrowDown",
    edit: ({ view }) => typeText(view, "y"),
    keys: "Shift+ArrowDown selects that cell alone, and a typed character replaces its text",
    leaves: (cell) => repairedWith(cell, "y"),
    selects: (cell) => `cells: table_header "${cell}"`,
  },
  {
    arrow: "ArrowDown",
    edit: ({ view }) => typeText(view, "y"),
    keys: "ArrowDown, with nothing after the table, leaves the caret there, and a typed character joins that cell's text",
    leaves: (cell) => repairedWith(cell, `${cell}y`),
    selects: (cell) => `caret: "${cell}|"`,
  },
  {
    after: AFTER_THE_TABLE,
    arrow: "ArrowDown",
    edit: ({ view }) => typeText(view, "y"),
    keys: "ArrowDown, with a paragraph after the table, puts the caret in that paragraph, and a typed character lands there",
    // No edit of the table, so it stays as it was, unrepaired.
    leaves: () => ({ after: `y${AFTER_THE_TABLE}`, cells: [...HEADER_CELLS], rows: UNREPAIRED }),
    selects: () => `caret: "|${AFTER_THE_TABLE}"`,
  },
];

for (const { before, path, hold } of HELD_UNREPAIRED) {
  for (const cell of HEADER_CELLS) {
    for (const { after, arrow, edit, keys, leaves, selects } of ARROW_THEN_EDIT) {
      test(`a header-only table held unrepaired ${path}, with the caret at the end of ${cell}: ${keys}`, async () => {
        await hold((held) => {
          const { updates, view } = held;
          expect(
            tableReading(view.state.doc),
            "the editor does not hold the table unrepaired, so no slot under its header row is missing"
          ).toEqual({ after: after ?? "", before, cells: [...HEADER_CELLS], rows: UNREPAIRED });
          view.dispatch(
            view.state.tr.setSelection(
              TextSelection.create(view.state.doc, endOfText(view.state.doc, cell))
            )
          );

          pressOnOneLine(held, arrow);
          // Read before the edit and held to the row's one comparison, so that a failure shows
          // the selection the arrow left beside what the edit then made of the table.
          const afterTheArrow = {
            selection: selected(view.state.selection),
            yjsUpdates: updates(),
          };

          edit(held);

          const left = { before, ...leaves(cell) };
          expect(
            { afterTheArrow, ...bothReadings(held) },
            `${arrow} took a cell or a caret from a slot of the table that no cell fills, or wrote to the Yjs document, where neither it nor the caret move is an edit; or the edit after it left the table otherwise, in the editor or in the Yjs document: a lost column, a changed cell the reader did not select, or no repair of a table it edited`
          ).toEqual({
            afterTheArrow: { selection: selects(cell), yjsUpdates: 0 },
            editor: left,
            yjsDocument: left,
          });
        }, after);
      });
    }
  }
}

/** A paragraph before the table, for the row whose arrow leaves the table upwards. */
const BEFORE_THE_TABLE = "Before the table.";

/** A table whose second row is short, which every reader of its Markdown reads as that row's one
 *  cell: the slot after `x`, above `b`, is missing. `setMarkdown`, a load, leaves the table
 *  unrepaired, as it did before a first sync or another writer's change left one so. */
const SHORT_ROW_TABLE = `${BEFORE_THE_TABLE}\n\n| h1 | h2 |\n| --- | --- |\n| x |\n| a | b |\n`;

const SHORT_ROW_UNREPAIRED: TableReading = {
  after: "",
  before: BEFORE_THE_TABLE,
  cells: ["h1", "h2", "x", "a", "b"],
  rows: [
    "table_header_row[table_header, table_header]",
    "table_row[table_cell]",
    "table_row[table_cell, table_cell]",
  ],
};

/** The short-row table once an edit inside it has repaired it, holding `cells`: the repair gives
 *  the short row its second cell, after `x`. */
function shortRowRepairedWith(cells: string[]): TableReading {
  return {
    ...SHORT_ROW_UNREPAIRED,
    cells,
    rows: [...REPAIRED, "table_row[table_cell, table_cell]"],
  };
}

/** What the reader presses beside the missing slot of the short-row table, with the caret at the
 *  end of the cell `from`, and what must come of it. Unguarded, each Shift+arrow here selects the
 *  whole header row as one cell beside the cells it names, and Backspace then empties `h1` and
 *  `h2`; ArrowUp puts the caret at the start of `h1`. */
const ARROWS_AT_A_SHORT_ROW: {
  keys: string;
  from: "x" | "b";
  press(editor: MarksEditor): void;
  /** What the arrows must leave selected, as `selected` reads it. */
  selects: string;
  edit(editor: MarksEditor): void;
  /** What the editor and the Yjs document must hold after the edit. */
  leaves: TableReading;
}[] = [
  {
    edit: ({ press }) => press("Backspace"),
    from: "x",
    keys: "Shift+ArrowRight from the short row's last cell selects that cell alone, and Backspace empties it",
    leaves: shortRowRepairedWith(["h1", "h2", "", "", "a", "b"]),
    press: ({ press }) => press("Shift-ArrowRight"),
    selects: 'cells: table_cell "x"',
  },
  {
    edit: ({ press }) => press("Backspace"),
    from: "x",
    keys: "Shift+ArrowDown then Shift+ArrowRight from the short row's last cell stop at the cell under it, short of a rectangle that spans the missing slot, and Backspace empties those two cells",
    leaves: shortRowRepairedWith(["h1", "h2", "", "", "", "b"]),
    press: (editor) => {
      pressOnOneLine(editor, "Shift-ArrowDown");
      editor.press("Shift-ArrowRight");
    },
    selects: 'cells: table_cell "x", table_cell "a"',
  },
  {
    edit: ({ press }) => press("Backspace"),
    from: "b",
    keys: "Shift+ArrowUp from the cell under the missing slot selects that cell alone, and Backspace empties it",
    leaves: shortRowRepairedWith(["h1", "h2", "x", "", "a", ""]),
    press: (editor) => pressOnOneLine(editor, "Shift-ArrowUp"),
    selects: 'cells: table_cell "b"',
  },
  {
    edit: ({ view }) => typeText(view, "y"),
    from: "b",
    keys: "ArrowUp from the cell under the missing slot puts the caret in the paragraph before the table, and a typed character lands there",
    // No edit of the table, so it stays as it was, unrepaired.
    leaves: { ...SHORT_ROW_UNREPAIRED, before: `${BEFORE_THE_TABLE}y` },
    press: (editor) => pressOnOneLine(editor, "ArrowUp"),
    selects: `caret: "${BEFORE_THE_TABLE}|"`,
  },
];

for (const { edit, from, keys, leaves, press, selects } of ARROWS_AT_A_SHORT_ROW) {
  test(`a short row held unrepaired after setMarkdown: ${keys}`, async () => {
    await withMarksEditor(
      SENTINEL_INITIAL_TEXT,
      (editor) => {
        const { handle, view } = editor;
        handle.setMarkdown(SHORT_ROW_TABLE);
        expect(
          tableReading(view.state.doc),
          "the editor does not hold the short row unrepaired, so no slot after its cell is missing"
        ).toEqual(SHORT_ROW_UNREPAIRED);
        view.dispatch(
          view.state.tr.setSelection(
            TextSelection.create(view.state.doc, endOfText(view.state.doc, from))
          )
        );

        press(editor);
        const selection = selected(view.state.selection);

        edit(editor);

        expect(
          { selection, ...bothReadings(editor) },
          "an arrow took a cell or a caret from the slot of the table that no cell fills, or the edit after it left the table otherwise, in the editor or in the Yjs document: an emptied header row, a changed cell the reader did not select, or no repair of a table it edited"
        ).toEqual({ editor: leaves, selection: selects, yjsDocument: leaves });
      },
      EDITING
    );
  });
}

test("wrapped tableEditing preserves whole-table NodeSelection on ordinary transactions", async () => {
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ handle, view }) => {
      handle.setMarkdown("Before.\n\n| h1 | h2 |\n| --- | --- |\n| a | b |\n");
      expect(
        tableEditingKey.get(view.state),
        "the editor registers no prosemirror-tables tableEditing"
      ).toBeDefined();

      view.dispatch(
        view.state.tr.setSelection(
          NodeSelection.create(view.state.doc, firstTable(view.state.doc).at)
        )
      );
      // An edit outside the table, which maps the selection over it.
      view.dispatch(view.state.tr.insertText("Just ", 1));

      const { selection } = view.state;
      expect(
        selection instanceof NodeSelection ? selection.node.type.name : selection.constructor.name,
        "tableEditing turned the whole-table node selection into another selection"
      ).toBe("table");
      expect(view.state.doc.child(0).textContent).toBe("Just Before.");
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

type NodeJson = { type: string; attrs?: Record<string, unknown>; content?: NodeJson[] };

/** `doc` as JSON without the block ids, which each parse mints afresh. */
function withoutBlockIds(doc: ProseMirrorNode): NodeJson {
  const strip = (node: NodeJson): NodeJson => {
    const attrs = { ...node.attrs };
    delete attrs[BLOCK_ID_ATTR];
    return { ...node, attrs, content: node.content?.map(strip) };
  };
  return strip(doc.toJSON() as NodeJson);
}

test("the live editor writes an empty paragraph and an empty cell as the headless engine writes them, and reads its own output back", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ handle, view }) => {
      const { schema } = view.state;
      const paragraph = (text?: string) =>
        schema.nodes.paragraph.create(null, text === undefined ? null : schema.text(text));
      const documents: [string, () => void][] = [
        [
          "an empty paragraph",
          () =>
            view.dispatch(
              view.state.tr.replaceWith(0, view.state.doc.content.size, [
                paragraph("a"),
                paragraph(),
                paragraph("b"),
              ])
            ),
        ],
        ["an empty cell", () => handle.setMarkdown("| a | b |\n| --- | --- |\n| x |  |\n")],
      ];
      for (const [holding, load] of documents) {
        load();
        const written = handle.getMarkdown();
        expect(
          written,
          `the live editor writes a document holding ${holding} otherwise than the engine`
        ).toBe(engine.serializeMarkdown(engine.schema.nodeFromJSON(view.state.doc.toJSON())));

        handle.setMarkdown(written);
        const readBack = withoutBlockIds(view.state.doc);
        expect(
          readBack,
          `the live editor reads what it wrote of ${holding} otherwise than the engine reads it`
        ).toEqual(withoutBlockIds(engine.parseMarkdown(written)));
        handle.setMarkdown(handle.getMarkdown());
        expect(
          withoutBlockIds(view.state.doc),
          `a second save and load of ${holding} changes the document again`
        ).toEqual(readBack);
      }
    },
    { blockSchema: serverBlockSchema }
  );
});
