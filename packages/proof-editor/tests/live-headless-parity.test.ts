import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
import {
  EditorState,
  NodeSelection,
  type Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { CellSelection, cellAround, tableEditingKey } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, undo, yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import { type DocumentReading, readDocument } from "../src/document-reading";
import { blockIdsPluginKey } from "../src/editor/schema/block-ids-plugin";
import { BLOCK_ID_ATTR, createHeadlessProof, withBlockIds } from "../src/lib-headless.js";
import { withNullAlignmentsAsNone } from "../src/table-cell-alignment";
import { DOCUMENT_LOAD_META } from "../src/table-editing";
import { serverBlockSchema } from "./block-schema-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";

interface Fixture {
  name: string;
  markdown: string;
  reading: DocumentReading;
  yjs_update_v1_b64: string;
}

const fixtures: Fixture[] = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/fixtures.json", import.meta.url),
    "utf8"
  )
);

const SENTINEL_INITIAL_TEXT = "SENTINEL_INITIAL_TEXT";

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

test("the live editor reads a stored staged pull request but cannot create it", async () => {
  const [staged]: Fixture[] = JSON.parse(
    readFileSync(
      new URL(
        "../../envoy/internal/dispatch/pmdoc/testdata/plan-with-pull-request.json",
        import.meta.url
      ),
      "utf8"
    )
  );
  if (staged === undefined) throw new Error("no stored plan task fixture");
  const stored = new Y.Doc();
  Y.applyUpdate(stored, Buffer.from(staged.yjs_update_v1_b64, "base64"));
  try {
    await withMarksEditor(
      stored,
      ({ handle, view }) => {
        const task = view.state.doc.child(1);
        expect(task.type.name).toBe("plan_task");
        expect(task.attrs.pull_request).toBe("acme/widgets#41");
        const live = readDocument(view.state.doc, window.document);
        expect(live, firstDifference(live, staged.reading)).toEqual(staged.reading);
        expect(() => handle.setMarkdown(staged.markdown.replace("#imported", "#new-task"))).toThrow(
          'this editor cannot write "acme/widgets#41" into typed block "plan_task" attribute "pull_request" yet'
        );
      },
      { blockSchema: serverBlockSchema }
    );
  } finally {
    stored.destroy();
  }
});

function headerOnlyTable(): Fixture {
  const entry = fixtures.find(({ name }) => name === "table-header-only");
  if (entry === undefined) throw new Error("fixtures.json holds no table-header-only fixture");
  return entry;
}

const UNREPAIRED = ["table_header_row[table_header, table_header]", "table_row[]"];
const REPAIRED = [
  "table_header_row[table_header, table_header]",
  "table_row[table_cell, table_cell]",
];
const HEADER_ROW_ALONE = ["table_header_row[table_header, table_header]"];
const NO_COLUMN = ["table_header_row[]", "table_row[]"];

function findTable(doc: ProseMirrorNode): { table: ProseMirrorNode; at: number } | undefined {
  let found: { table: ProseMirrorNode; at: number } | undefined;
  doc.descendants((node, at) => {
    if (found === undefined && node.type.name === "table") found = { table: node, at };
    return found === undefined;
  });
  return found;
}

function firstTable(doc: ProseMirrorNode): { table: ProseMirrorNode; at: number } {
  const found = findTable(doc);
  if (found === undefined) throw new Error("the document holds no table");
  return found;
}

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

function rowsOfEachTable(doc: ProseMirrorNode): string[][] {
  const read: string[][] = [];
  doc.descendants((node) => {
    if (node.type.name !== "table") return true;
    read.push(rows(node));
    return false;
  });
  return read;
}

function emptyCellRows(markdown: string): string[] {
  return markdown.split("\n").filter((line) => /^\|(?:[ \t]*\|)+[ \t]*$/.test(line));
}

function endOfText(doc: ProseMirrorNode, text: string): number {
  let end: number | undefined;
  doc.descendants((node, at) => {
    if (end === undefined && node.isText && node.text === text) end = at + node.nodeSize;
    return end === undefined;
  });
  if (end === undefined) throw new Error(`the document holds no text node "${text}"`);
  return end;
}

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
  const ydoc = new Y.Doc();
  Y.applyUpdate(ydoc, Buffer.from(yjs_update_v1_b64, "base64"));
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

type Paragraphs = (text: string) => ProseMirrorNode;

function stampedRoom(schema: Schema, blocks: (paragraph: Paragraphs) => ProseMirrorNode[]): Y.Doc {
  const paragraph: Paragraphs = (text) => schema.nodes.paragraph.create(null, schema.text(text));
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(
    withBlockIds(schema.topNodeType.create(null, blocks(paragraph))),
    ydoc.getXmlFragment("prosemirror")
  );
  return ydoc;
}

function headerRowAloneTable(schema: Schema, paragraph: Paragraphs): ProseMirrorNode {
  const { table, table_header, table_header_row } = schema.nodes;
  return table.create(
    null,
    table_header_row.create(null, [
      table_header.create(null, paragraph("h1")),
      table_header.create(null, paragraph("h2")),
    ])
  );
}

function noColumnTable(schema: Schema): ProseMirrorNode {
  const { table, table_header_row, table_row } = schema.nodes;
  return table.create(null, [table_header_row.create(), table_row.create()]);
}

test("the live document's first sync of a table whose room holds its header row and no body row writes nothing, and the first edit inside it gives it a body row of empty cells", async () => {
  const { schema } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const ydoc = stampedRoom(schema, (paragraph) => [
    paragraph("Start."),
    headerRowAloneTable(schema, paragraph),
    paragraph("End."),
  ]);
  const updates = countUpdates(ydoc);
  await withMarksEditor(
    ydoc,
    (editor) => {
      const { view } = editor;
      const afterTheBuild = { rows: rows(firstTable(view.state.doc).table), yjsUpdates: updates() };
      view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
      expect(
        {
          afterTheBuild,
          afterTheCaretMove: {
            rows: rows(firstTable(view.state.doc).table),
            yjsUpdates: updates(),
          },
        },
        "the first sync, or the caret move after it, neither of them an edit, gave the table a body row the room does not hold, or wrote to the Yjs document"
      ).toEqual({
        afterTheBuild: { rows: HEADER_ROW_ALONE, yjsUpdates: 0 },
        afterTheCaretMove: { rows: HEADER_ROW_ALONE, yjsUpdates: 0 },
      });

      typeInTheFirstHeaderCell(view);

      const edited = {
        after: "End.",
        before: "Start.",
        cells: [
          ["h1x", "h2"],
          ["", ""],
        ],
      };
      expect(
        { rows: rows(firstTable(view.state.doc).table), ...bothReadings(editor) },
        "the first edit of the table did not give it a body row of empty cells, or its typed character did not land in the h1 cell, in the editor or in the Yjs document"
      ).toEqual({ editor: edited, rows: REPAIRED, yjsDocument: edited });
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

function changeAsAnotherWriter(ydoc: Y.Doc, change: (fragment: Y.XmlFragment) => void): void {
  const peer = new Y.Doc();
  Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
  peer.transact(() => change(peer.getXmlFragment("prosemirror")));
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(ydoc)));
}

function appendAsAnotherWriter(
  ydoc: Y.Doc,
  tree: ProseMirrorNode,
  {
    at = "end",
    alongside,
  }: { at?: "end" | "start"; alongside?: (fragment: Y.XmlFragment) => void } = {}
) {
  const theirs = new Y.Doc();
  prosemirrorToYXmlFragment(tree, theirs.getXmlFragment("prosemirror"));
  const blocks = theirs
    .getXmlFragment("prosemirror")
    .toArray()
    .map((block) => block.clone() as Y.XmlElement | Y.XmlText);
  changeAsAnotherWriter(ydoc, (fragment) => {
    alongside?.(fragment);
    fragment.insert(at === "start" ? 0 : fragment.length, blocks);
  });
}

function startIntoStarted(fragment: Y.XmlFragment): void {
  const start = fragment.get(0);
  const text = start instanceof Y.XmlElement ? start.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) {
    throw new Error("the room's first block holds no text for the other writer to edit");
  }
  text.insert("Start".length, "ed");
}

function writtenBackAround(
  view: EditorView,
  updates: () => number,
  change: () => void
): { afterTheChange: number; afterTheCaretMove: number } {
  change();
  const writtenBack = () => updates() - 1;
  const afterTheChange = writtenBack();
  view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
  return { afterTheChange, afterTheCaretMove: writtenBack() };
}

test("a header-only table another writer sends to the open editor writes nothing back, and the first edit inside it repairs the empty body row", async () => {
  const { markdown } = headerOnlyTable();
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  await withMarksEditor(
    SENTINEL_INITIAL_TEXT,
    ({ handle, view, ydoc }) => {
      appendAsAnotherWriter(ydoc, engine.parseMarkdown(markdown));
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

      const { table, at } = firstTable(view.state.doc);
      view.dispatch(view.state.tr.delete(at, at + table.nodeSize));
      expect(
        depths().yjs,
        "y-prosemirror's undo manager did not capture the reader's delete of the table"
      ).toBe(1);

      expect(undo(view.state), "y-prosemirror's undo manager undid nothing").toBe(true);
      expect(
        rows(firstTable(view.state.doc).table),
        "the reader's undo brought the other writer's table back without the repair"
      ).toEqual(REPAIRED);
    },
    { access: "edit", blockSchema: serverBlockSchema, undo: "shared" }
  );
});

test("a header-only table another writer sends beside a table with no column, which the open left and their change does not change, writes nothing back", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const ydoc = stampedRoom(engine.schema, (paragraph) => [
    paragraph("Start."),
    noColumnTable(engine.schema),
    paragraph("Middle."),
    paragraph("End."),
  ]);
  const updates = countUpdates(ydoc);
  await withMarksEditor(
    ydoc,
    ({ view }) => {
      expect(
        { tables: rowsOfEachTable(view.state.doc), yjsUpdates: updates() },
        "the first sync repaired or removed the table with no column, or wrote to the Yjs document, so no unchanged broken table stands beside the other writer's change"
      ).toEqual({ tables: [NO_COLUMN], yjsUpdates: 0 });

      const writtenBack = writtenBackAround(view, updates, () =>
        appendAsAnotherWriter(ydoc, engine.parseMarkdown(headerOnlyTable().markdown), {
          alongside: startIntoStarted,
        })
      );

      expect(
        {
          first: view.state.doc.firstChild?.textContent,
          tables: rowsOfEachTable(view.state.doc),
          writtenBack,
        },
        "the editor wrote back to the Yjs document as the other writer's change arrived, or at the caret move after it, neither of them an edit, or gave their header-only table a body row of cells their document does not hold: the table with no column beside it, which their change did not change, decided the repair; or their change did not arrive as one that edits Start. and adds their table"
      ).toEqual({
        first: "Started.",
        tables: [NO_COLUMN, UNREPAIRED],
        writtenBack: { afterTheChange: 0, afterTheCaretMove: 0 },
      });
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

test("another writer's change around a table whose room holds its header row and no body row, which the open left and their change does not change, writes nothing back", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const { schema } = engine;
  const ydoc = stampedRoom(schema, (paragraph) => [
    paragraph("Start."),
    headerRowAloneTable(schema, paragraph),
    paragraph("Middle."),
    paragraph("End."),
  ]);
  const updates = countUpdates(ydoc);
  await withMarksEditor(
    ydoc,
    ({ view }) => {
      expect(
        { tables: rowsOfEachTable(view.state.doc), yjsUpdates: updates() },
        "the first sync gave the table a body row the room does not hold, or wrote to the Yjs document, so no unchanged table with no body row stands inside the other writer's change"
      ).toEqual({ tables: [HEADER_ROW_ALONE], yjsUpdates: 0 });

      const writtenBack = writtenBackAround(view, updates, () =>
        appendAsAnotherWriter(ydoc, engine.parseMarkdown("After."), { alongside: startIntoStarted })
      );

      expect(
        {
          first: view.state.doc.firstChild?.textContent,
          last: view.state.doc.lastChild?.textContent,
          tables: rowsOfEachTable(view.state.doc),
          writtenBack,
        },
        "the editor gave the table, which the other writer's change did not change, a body row of empty cells, or wrote back to the Yjs document as their change arrived or at the caret move after it, neither of them an edit; or their change did not arrive as one that edits Start. and adds a paragraph after End."
      ).toEqual({
        first: "Started.",
        last: "After.",
        tables: [HEADER_ROW_ALONE],
        writtenBack: { afterTheChange: 0, afterTheCaretMove: 0 },
      });
    },
    { access: "edit", blockSchema: serverBlockSchema }
  );
});

const TABLES_AFTER_THREE_DELETED_BLOCKS: {
  name: string;
  rows: string[];
  make(schema: Schema, paragraph: Paragraphs): ProseMirrorNode;
}[] = [
  {
    make: headerRowAloneTable,
    name: "a table whose room holds its header row and no body row",
    rows: HEADER_ROW_ALONE,
  },
  {
    make: noColumnTable,
    name: "a table with no column",
    rows: NO_COLUMN,
  },
];

for (const { make, name, rows: held } of TABLES_AFTER_THREE_DELETED_BLOCKS) {
  test(`another writer's change that deletes the three blocks before ${name}, which the open left and their change does not change, writes nothing back`, async () => {
    const { schema } = await createHeadlessProof({ blockSchema: serverBlockSchema });
    const ydoc = stampedRoom(schema, (paragraph) => [
      paragraph("P1"),
      paragraph("P2"),
      paragraph("P3"),
      paragraph("P4"),
      make(schema, paragraph),
      paragraph("P5"),
    ]);
    const updates = countUpdates(ydoc);
    await withMarksEditor(
      ydoc,
      ({ view }) => {
        expect(
          { tables: rowsOfEachTable(view.state.doc), yjsUpdates: updates() },
          "the first sync repaired or removed the table, or wrote to the Yjs document, so no unchanged table stands after the blocks the other writer's change deletes"
        ).toEqual({ tables: [held], yjsUpdates: 0 });

        const writtenBack = writtenBackAround(view, updates, () =>
          changeAsAnotherWriter(ydoc, (fragment) => fragment.delete(0, 3))
        );

        expect(
          {
            first: view.state.doc.firstChild?.textContent,
            tables: rowsOfEachTable(view.state.doc),
            writtenBack,
          },
          "the editor repaired or removed the table, which the other writer's change did not change, or wrote back to the Yjs document as their change arrived or at the caret move after it, neither of them an edit; or their change did not arrive as one that deletes P1, P2 and P3"
        ).toEqual({
          first: "P4",
          tables: [held],
          writtenBack: { afterTheChange: 0, afterTheCaretMove: 0 },
        });
      },
      { access: "edit", blockSchema: serverBlockSchema }
    );
  });
}

interface UnrepairedTable {
  name: string;
  markdown: string;
  yjsUpdate?: string;
  grid: (string | null)[][];
}

const HEADER_ONLY: UnrepairedTable = {
  grid: [
    ["h1", "h2"],
    [null, null],
  ],
  markdown: headerOnlyTable().markdown,
  name: "table-header-only",
  yjsUpdate: headerOnlyTable().yjs_update_v1_b64,
};

const SHORT_ROW: UnrepairedTable = {
  grid: [
    ["h1", "h2"],
    ["x", null],
    ["a", "b"],
  ],
  markdown: "| h1 | h2 |\n| --- | --- |\n| x |\n| a | b |\n",
  name: "table-short-row",
};
const SHORT_ROW_AFTER_A_FULL_ROW: UnrepairedTable = {
  grid: [
    ["h1", "h2"],
    ["a", "b"],
    ["x", null],
    ["c", "d"],
  ],
  markdown: "| h1 | h2 |\n| --- | --- |\n| a | b |\n| x |\n| c | d |\n",
  name: "table-short-row-after-a-full-row",
};

interface TableReading {
  before: string;
  cells: string[][];
  after: string;
}

function tableReading(doc: ProseMirrorNode): TableReading | "no table" {
  const found = findTable(doc);
  if (found === undefined) return "no table";
  const cells: string[][] = [];
  found.table.forEach((row) => {
    const texts: string[] = [];
    row.forEach((cell) => {
      texts.push(cell.textContent);
    });
    cells.push(texts);
  });
  return {
    after: doc.textBetween(found.at + found.table.nodeSize, doc.content.size, "\n"),
    before: doc.textBetween(0, found.at, "\n"),
    cells,
  };
}

function bothReadings({ view, ydoc }: MarksEditor) {
  const tree = yXmlFragmentToProseMirrorRootNode(
    ydoc.getXmlFragment("prosemirror"),
    view.state.schema
  );
  return { editor: tableReading(view.state.doc), yjsDocument: tableReading(tree) };
}

function selected(selection: Selection): string {
  if (selection instanceof CellSelection) {
    const ranges = [...selection.ranges].sort((one, other) => one.$from.pos - other.$from.pos);
    const covered = ranges.map(({ $from: { parent } }) =>
      parent.type.spec.tableRole === "row"
        ? `the whole row "${parent.textContent}"`
        : `"${parent.textContent}"`
    );
    return `cells ${covered.join(", ")}`;
  }
  if (selection instanceof TextSelection && selection.empty) {
    const { parent, parentOffset } = selection.$head;
    const before = parent.textBetween(0, parentOffset);
    return `caret "${before}|${parent.textBetween(parentOffset, parent.content.size)}"`;
  }
  return `${selection.constructor.name} from ${selection.from} to ${selection.to}`;
}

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

function dragAcross({ view }: MarksEditor, from: string, to: string): void {
  const cellAt = (text: string) => {
    const $cell = cellAround(view.state.doc.resolve(endOfText(view.state.doc, text)));
    if ($cell === null) throw new Error(`"${text}" stands in no cell`);
    return $cell;
  };
  const $anchor = cellAt(from);
  view.dispatch(
    view.state.tr
      .setSelection(new CellSelection($anchor, cellAt(to)))
      .setMeta(tableEditingKey, $anchor.pos)
  );
  view.dispatch(view.state.tr.setMeta(tableEditingKey, -1));
}

function typeText(view: EditorView, text: string): void {
  const { $from, $to } = view.state.selection;
  const deflt = () => view.state.tr.insertText(text);
  const taken = view.someProp("handleTextInput", (handleTextInput) =>
    handleTextInput(view, $from.pos, $to.pos, text, deflt)
  );
  if (!taken) view.dispatch(deflt());
}

type HeldUnrepaired = MarksEditor & {
  updates(): number;
};

function countUpdates(ydoc: Y.Doc): () => number {
  let updates = 0;
  ydoc.on("update", () => {
    updates += 1;
  });
  return () => updates;
}

const EDITING = { access: "edit", blockSchema: serverBlockSchema } as const;

const AFTER_THE_TABLE = "After the table.";

const LOADS: {
  load: string;
  hold(
    table: UnrepairedTable,
    after: string | undefined,
    run: (held: HeldUnrepaired) => void
  ): Promise<void>;
}[] = [
  {
    load: "after setMarkdown",
    hold: (table, after, run) =>
      withMarksEditor(
        SENTINEL_INITIAL_TEXT,
        (editor) => {
          const body = table.markdown + (after === undefined ? "" : `\n${after}\n`);
          editor.handle.setMarkdown(`${SENTINEL_INITIAL_TEXT}\n\n${body}`);
          run({ ...editor, updates: countUpdates(editor.ydoc) });
        },
        EDITING
      ),
  },
  {
    load: "after the live first sync",
    async hold(table, after, run) {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
      const ydoc = new Y.Doc();
      if (table.yjsUpdate === undefined) {
        prosemirrorToYXmlFragment(
          engine.parseMarkdown(table.markdown),
          ydoc.getXmlFragment("prosemirror")
        );
      } else {
        Y.applyUpdate(ydoc, Buffer.from(table.yjsUpdate, "base64"));
      }
      appendAsAnotherWriter(ydoc, engine.parseMarkdown(SENTINEL_INITIAL_TEXT), { at: "start" });
      if (after !== undefined) appendAsAnotherWriter(ydoc, engine.parseMarkdown(after));
      const updates = countUpdates(ydoc);
      await withMarksEditor(ydoc, (editor) => run({ ...editor, updates }), EDITING);
    },
  },
  {
    load: "after another writer's change",
    async hold(table, after, run) {
      const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
      const theirs = table.markdown + (after === undefined ? "" : `\n${after}\n`);
      await withMarksEditor(
        SENTINEL_INITIAL_TEXT,
        (editor) => {
          appendAsAnotherWriter(editor.ydoc, engine.parseMarkdown(theirs));
          run({ ...editor, updates: countUpdates(editor.ydoc) });
        },
        EDITING
      );
    },
  },
];

interface Outcome {
  edited?: Record<string, string>;
  repaired: boolean;
  grid?: (string | null)[][];
  before?: string;
  after?: string;
}

function readingAfter(
  table: UnrepairedTable,
  after: string | undefined,
  outcome: Outcome
): TableReading {
  const cells = (outcome.grid ?? table.grid).map((row) =>
    row.flatMap((cell) => {
      if (cell === null) return outcome.repaired ? [""] : [];
      return [outcome.edited?.[cell] ?? cell];
    })
  );
  return {
    after: outcome.after ?? after ?? "",
    before: outcome.before ?? SENTINEL_INITIAL_TEXT,
    cells,
  };
}

interface FirstEdit {
  table: UnrepairedTable;
  from: string;
  keys: string;
  after?: string;
  act(held: HeldUnrepaired): void;
  selects: string;
  edit(held: HeldUnrepaired): void;
  leaves: Outcome;
}

const shiftArrowDown = (held: HeldUnrepaired) => pressOnOneLine(held, "Shift-ArrowDown");
const arrowDown = (held: HeldUnrepaired) => pressOnOneLine(held, "ArrowDown");
const backspace = ({ press }: HeldUnrepaired) => press("Backspace");
const typeY = ({ view }: HeldUnrepaired) => typeText(view, "y");

function keyedFirstEdits(table: UnrepairedTable, from: string): FirstEdit[] {
  return [
    {
      act: shiftArrowDown,
      edit: backspace,
      from,
      keys: "Shift+ArrowDown selects that cell alone, and Backspace empties it",
      leaves: { edited: { [from]: "" }, repaired: true },
      selects: `cells "${from}"`,
      table,
    },
    {
      act: shiftArrowDown,
      edit: typeY,
      from,
      keys: "Shift+ArrowDown selects that cell alone, and a typed character replaces its text",
      leaves: { edited: { [from]: "y" }, repaired: true },
      selects: `cells "${from}"`,
      table,
    },
    {
      act: arrowDown,
      edit: typeY,
      from,
      keys: "ArrowDown, with nothing after the table, leaves the caret where it is, and a typed character joins that cell's text",
      leaves: { edited: { [from]: `${from}y` }, repaired: true },
      selects: `caret "${from}|"`,
      table,
    },
  ];
}

function draggedFirstEdit(table: UnrepairedTable, from: string, to: string): FirstEdit {
  return {
    act: (held) => dragAcross(held, from, to),
    edit: backspace,
    from,
    keys: `a drag from ${from} to ${to} selects those two cells alone, and Backspace empties them`,
    leaves: { edited: { [from]: "", [to]: "" }, repaired: true },
    selects: `cells "${from}", "${to}"`,
    table,
  };
}

const FIRST_EDITS: FirstEdit[] = [
  ...keyedFirstEdits(HEADER_ONLY, "h1"),
  ...keyedFirstEdits(HEADER_ONLY, "h2"),
  draggedFirstEdit(HEADER_ONLY, "h1", "h2"),
  ...keyedFirstEdits(SHORT_ROW, "h2"),
  draggedFirstEdit(SHORT_ROW, "h2", "b"),
  ...keyedFirstEdits(SHORT_ROW_AFTER_A_FULL_ROW, "b"),
  draggedFirstEdit(SHORT_ROW_AFTER_A_FULL_ROW, "b", "d"),
  {
    act: arrowDown,
    after: AFTER_THE_TABLE,
    edit: typeY,
    from: "h1",
    keys: "ArrowDown, with a paragraph after the table, leaves the table for that paragraph, and a typed character lands there, outside the table",
    leaves: { after: `y${AFTER_THE_TABLE}`, repaired: false },
    selects: `caret "|${AFTER_THE_TABLE}"`,
    table: HEADER_ONLY,
  },
  {
    act: ({ press }) => press("Shift-ArrowRight"),
    edit: backspace,
    from: "x",
    keys: "Shift+ArrowRight, toward the missing slot after x, selects x alone, and Backspace empties it",
    leaves: { edited: { x: "" }, repaired: true },
    selects: `cells "x"`,
    table: SHORT_ROW,
  },
  {
    act: (held) => {
      shiftArrowDown(held);
      held.press("Shift-ArrowRight");
    },
    edit: backspace,
    from: "x",
    keys: "Shift+ArrowDown then Shift+ArrowRight select x, a and b, real cells alone, as a drag over the same rectangle does, and Backspace deletes their two rows, leaving the header row and one empty body row",
    leaves: {
      grid: [
        ["h1", "h2"],
        [null, null],
      ],
      repaired: true,
    },
    selects: `cells "x", "a", "b"`,
    table: SHORT_ROW,
  },
  {
    act: (held) => pressOnOneLine(held, "Shift-ArrowUp"),
    edit: backspace,
    from: "b",
    keys: "Shift+ArrowUp, toward the missing slot above b, selects b alone, and Backspace empties it",
    leaves: { edited: { b: "" }, repaired: true },
    selects: `cells "b"`,
    table: SHORT_ROW,
  },
  {
    act: (held) => pressOnOneLine(held, "ArrowUp"),
    edit: typeY,
    from: "b",
    keys: "ArrowUp, toward the missing slot above b, leaves the table for the paragraph before it, and a typed character lands there, outside the table",
    leaves: { before: `${SENTINEL_INITIAL_TEXT}y`, repaired: false },
    selects: `caret "${SENTINEL_INITIAL_TEXT}|"`,
    table: SHORT_ROW,
  },
];

for (const { load, hold } of LOADS) {
  for (const { act, after, edit, from, keys, leaves, selects, table } of FIRST_EDITS) {
    test(`${table.name} held unrepaired ${load}, from the end of ${from}: ${keys}`, async () => {
      await hold(table, after, (held) => {
        const { updates, view } = held;
        const unrepaired = readingAfter(table, after, { repaired: false });
        expect(
          bothReadings(held),
          "the editor or the Yjs document does not hold the table unrepaired, so no slot of it is missing"
        ).toEqual({ editor: unrepaired, yjsDocument: unrepaired });
        view.dispatch(
          view.state.tr.setSelection(
            TextSelection.create(view.state.doc, endOfText(view.state.doc, from))
          )
        );

        act(held);
        const beforeTheEdit = { selection: selected(view.state.selection), yjsUpdates: updates() };

        edit(held);

        const left = readingAfter(table, after, leaves);
        expect(
          { beforeTheEdit, ...bothReadings(held) },
          "the reader's selection took a cell or a caret from a slot of the table that no cell fills, or the caret move, keys or drag before the edit, none of them an edit, wrote to the Yjs document; or the edit left the table otherwise, in the editor or in the Yjs document: a lost column, a changed cell the reader did not select, or no repair of a table it edited"
        ).toEqual({
          beforeTheEdit: { selection: selects, yjsUpdates: 0 },
          editor: left,
          yjsDocument: left,
        });
      });
    });
  }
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
        ).toEqual(withoutBlockIds(withNullAlignmentsAsNone(engine.parseMarkdown(written))));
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
