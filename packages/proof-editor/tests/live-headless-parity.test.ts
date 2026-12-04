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
 * `setMarkdown` and after `setDocumentJSON` (`src/table-editing.ts`). The next rows hold that it
 * waits and then runs, and that the wrapped `tableEditing` keeps a whole table node-selected as
 * the preset's own did. The last holds the writer: what the live editor writes is what the engine
 * writes, so a document it saves and loads again reads as the engine reads it.
 */

import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { EditorState, NodeSelection, type Transaction } from "@milkdown/kit/prose/state";
import { tableEditingKey } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { type DocumentReading, readDocument } from "../src/document-reading";
import { blockIdsPluginKey } from "../src/editor/schema/block-ids";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { DOCUMENT_LOAD_META } from "../src/table-editing";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

interface Fixture {
  name: string;
  markdown: string;
  reading: DocumentReading;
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

// The guard is explicit because the row loads all 209 fixtures into one editor, each load redrawing
// the whole document in happy-dom: one run at 6fe28d84 took 1.98 s in a gVisor pod of 2 CPUs that
// other agents share (2026-12-04), within 3 s of the default 5 s a run of this file alone takes.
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
}, 60_000);

/** A table with a header row alone, which reads as that row and one empty body row. */
const HEADER_ONLY_TABLE = "| h1 | h2 |\n| :--- | ---: |\n";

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
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ handle, view }) => {
      const applied = spyOn(EditorState.prototype, "applyTransaction");
      let dispatched: { root: Transaction; transactions: readonly Transaction[] }[];
      try {
        handle.setMarkdown(HEADER_ONLY_TABLE);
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
      ).toEqual(["table_header_row[table_header, table_header]", "table_row[]"]);

      typeInTheFirstHeaderCell(view);

      expect(
        rows(firstTable(view.state.doc).table),
        "the first edit of the table did not repair its empty body row"
      ).toEqual([
        "table_header_row[table_header, table_header]",
        "table_row[table_cell, table_cell]",
      ]);
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

test("first edit inside a header-only table after setDocumentJSON repairs the empty body row", async () => {
  // The tree another reader built of the same Markdown, as a host hands it over: the engine's.
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const tree = parseMarkdown(HEADER_ONLY_TABLE);
  expect(rows(firstTable(tree).table), "the engine's reading of the table").toEqual([
    "table_header_row[table_header, table_header]",
    "table_row[]",
  ]);
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ handle, view }) => {
      handle.setDocumentJSON(tree.toJSON());
      expect(
        rows(firstTable(view.state.doc).table),
        "the load repaired the table: its empty body row holds cells its tree does not"
      ).toEqual(["table_header_row[table_header, table_header]", "table_row[]"]);

      typeInTheFirstHeaderCell(view);

      expect(
        rows(firstTable(view.state.doc).table),
        "the first edit of the table did not repair its empty body row"
      ).toEqual([
        "table_header_row[table_header, table_header]",
        "table_row[table_cell, table_cell]",
      ]);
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
