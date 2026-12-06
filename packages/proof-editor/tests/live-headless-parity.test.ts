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
 * table as the engine reads it and writes it as the engine writes it, that the first sync writes
 * nothing to the Yjs document, and that the repair then runs at the table's first edit. Another
 * writer's change is no edit of this reader's either: the two rows after them send the same table
 * to an open editor as a peer's Yjs update, and hold that the editor writes nothing back and that
 * the table's first edit repairs it, and that the reader's undo of deleting that table, through
 * y-prosemirror's own undo manager, brings it back repaired. The next holds that the wrapped
 * `tableEditing` keeps a whole table node-selected as the preset's own did. The last holds the
 * writer: what the live editor writes is what the engine writes, so a document it saves and loads
 * again reads as the engine reads it.
 */

import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import {
  EditorState,
  NodeSelection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { tableEditingKey } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, undo } from "y-prosemirror";
import * as Y from "yjs";
import { type DocumentReading, readDocument } from "../src/document-reading";
import { blockIdsPluginKey } from "../src/editor/schema/block-ids-plugin";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { DOCUMENT_LOAD_META } from "../src/table-editing";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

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

/** The first table of `doc`, and where it starts. */
function firstTable(doc: ProseMirrorNode): { table: ProseMirrorNode; at: number } {
  let found: { table: ProseMirrorNode; at: number } | undefined;
  doc.descendants((node, at) => {
    if (found === undefined && node.type.name === "table") found = { table: node, at };
    return found === undefined;
  });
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

/** An ordinary edit of the table: an `x` typed after the `h1` of its first header cell. */
function typeInTheFirstHeaderCell(view: EditorView): void {
  let afterHeader: number | undefined;
  view.state.doc.descendants((node, at) => {
    if (afterHeader === undefined && node.isText && node.text === "h1") {
      afterHeader = at + node.nodeSize;
    }
    return afterHeader === undefined;
  });
  if (afterHeader === undefined) throw new Error("the table's first header cell holds no h1");
  view.dispatch(view.state.tr.insertText("x", afterHeader));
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
        "after setDocumentJSON the live editor writes the table otherwise than the engine writes its own reading"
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

test("the live document's first sync of a header-only table writes nothing, and the first edit inside it repairs the empty body row", async () => {
  const { markdown, yjs_update_v1_b64 } = headerOnlyTable();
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
    markdown,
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
    { access: "edit", blockSchema: serverBlockSchema, ydoc }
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
      // which the repair follows, as it did before another writer's change was skipped.
      expect(undo(view.state), "y-prosemirror's undo manager undid nothing").toBe(true);
      expect(
        rows(firstTable(view.state.doc).table),
        "the reader's undo brought the other writer's table back without the repair"
      ).toEqual(REPAIRED);
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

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
