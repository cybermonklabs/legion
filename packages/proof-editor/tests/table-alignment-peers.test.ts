/**
 * Two editors of one shared document read a table cell that stores no alignment alike, as no
 * alignment (`null`): the editor that loads the table from Markdown (`setMarkdown`) and the editor
 * that reads the same cells from the Yjs document, which holds no alignment for such a cell, since
 * y-prosemirror stores no `null` attribute.
 *
 * Where the two readings differ, an edit writes an alignment nobody chose. y-prosemirror writes an
 * editor's reading of each cell that editor changed into the Yjs document, so a text edit stores
 * the reading of the cell it is typed into. And `@milkdown/preset-gfm`'s `keepTableAlignPlugin`
 * gives each body cell of a table that a change reaches the alignment of its column's header
 * cell, which y-prosemirror writes into the Yjs document with the editor's next transaction, a
 * selection alone included. Such a write reaches the other editor as a change it did not make,
 * which empties that editor's local Redo.
 *
 * A cell that stores the document service's `"none"`, its value for a column with no alignment,
 * reads as `"none"` in both editors, and a text edit leaves it stored as it is.
 *
 * An editor built from an earlier release reads a cell that stores no alignment as `"left"`, so it
 * reads a table loaded from Markdown as left-aligned, and its next edit of such a cell's text
 * stores that reading. A table cell that a paste brings in with no alignment of its own stores
 * `"none"`, which such an editor reads, and keeps through its edits, as no alignment.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorState } from "@milkdown/kit/prose/state";
import type { Transform } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import type { ProofEditorHandle } from "../src/lib";
import { endOfTask } from "../src/progressive-build";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { pressKey, typeText } from "./marks-editor";
import {
  clipboardOfCells,
  delimiterCells,
  endOfText,
  pasteHtml,
  placeCaret,
  tableRows,
  withDomGlobals,
} from "./paste";
import { type Room, withTwoEditors } from "./two-editors";

const header = (...texts: string[]) => texts.map((text) => `table_header:${text}`);
const row = (...texts: string[]) => texts.map((text) => `table_cell:${text}`);

/** A table whose columns align nowhere (`---`), and the alignment each cell of each of its rows
 *  holds once an editor has read it. */
interface TableFixture {
  name: string;
  markdown: string;
  alignments: unknown[][];
}

const REGULAR: TableFixture = {
  alignments: [
    [null, null],
    [null, null],
  ],
  markdown: "| a | b |\n| --- | --- |\n| c | d |\n",
  name: "a regular table",
};

const SHORT_ROWS: TableFixture = {
  alignments: [[null, null], [null], [null]],
  markdown: "| h1 | h2 |\n| --- | --- |\n| x |\n| y |\n",
  name: "a table with short rows",
};

/** The table whose cells `1` to `6` the clipboard holds. */
const COPIED_TABLE = "| p | q |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n";

/** `SHORT_ROWS` after a paste of the clipboard with the caret at the end of `x`, and after one
 *  Undo of that paste (tests/table-short-row-paste.test.ts). */
const PASTED = [header("h1", "h2"), row("1", "2"), row("3", "4"), row("5", "6")];
const UNDONE = [header("h1", "h2"), row("x", ""), row("y", "")];

/** The names a copy and a paste of a table reach: `HTMLElement` for the DOM round trip of a
 *  table, and `CSSStyleRule` for prosemirror-view's walk of `document.styleSheets` as it reads
 *  clipboard HTML (tests/paste-matrix.test.ts). */
const DOM_GLOBALS = ["HTMLElement", "CSSStyleRule"] as const;

/** The origin the room's relay applies each update with (tests/two-editors.ts). */
const RELAY = "relay";

const ROOM = { awareness: true, blockSchema: serverBlockSchema, undo: "local" } as const;

/** The word each editor types into a cell. */
const WORD = "word";

/** What `storedAlignments` reads for a cell whose element stores no `alignment`. */
const NOT_STORED = "not stored";

/** The value the document service stores for a column with no alignment (`live("none")`,
 *  packages/envoy/internal/dispatch/pmdoc/attrs.go). */
const SERVER_NONE = "none";

/** One editor of the room: its view, its handle and its replica of the shared document. */
interface Peer {
  doc: Y.Doc;
  handle: ProofEditorHandle;
  view: EditorView;
}

type PeerName = "Alice" | "Bob";

function peer(room: Room, name: PeerName): Peer {
  return name === "Alice"
    ? { doc: room.aliceDoc, handle: room.aliceHandle, view: room.alice }
    : { doc: room.bobDoc, handle: room.bobHandle, view: room.bob };
}

/** Who loads the table by `setMarkdown` and who reads it from the Yjs document. Every row runs
 *  with each editor in each role. */
const ROLES = [
  { loader: "Bob", reader: "Alice" },
  { loader: "Alice", reader: "Bob" },
] as const;

/** Each table of `doc`, as the alignment each cell of each of its rows holds. */
function cellAlignments(doc: ProseMirrorNode): unknown[][][] {
  const tables: unknown[][][] = [];
  doc.forEach((block) => {
    if (block.type.spec.tableRole !== "table") return;
    tables.push(
      block.children.map((tableRow) => tableRow.children.map((cell) => cell.attrs.alignment))
    );
  });
  return tables;
}

/** The elements among `parent`'s children: a table's rows, or a row's cells. */
function elementsOf(parent: Y.XmlElement): Y.XmlElement[] {
  return parent.toArray().filter((child): child is Y.XmlElement => child instanceof Y.XmlElement);
}

/** Each table of the shared document, as the element of each cell of each of its rows. */
function storedCells(ydoc: Y.Doc): Y.XmlElement[][][] {
  return ydoc
    .getXmlFragment("prosemirror")
    .toArray()
    .filter(
      (block): block is Y.XmlElement => block instanceof Y.XmlElement && block.nodeName === "table"
    )
    .map((table) => elementsOf(table).map(elementsOf));
}

/** Each table of the shared document, as the `alignment` each cell of each of its rows stores. */
function storedAlignments(ydoc: Y.Doc): unknown[][][] {
  return storedCells(ydoc).map((rows) =>
    rows.map((cells) =>
      cells.map((cell) =>
        cell.hasAttribute("alignment") ? cell.getAttribute("alignment") : NOT_STORED
      )
    )
  );
}

/** Counts the updates `ydoc` emits for changes its own editor made, which are the updates the
 *  relay did not apply to it. */
function updatesOf(ydoc: Y.Doc): { count: number } {
  const updates = { count: 0 };
  ydoc.on("update", (_update: Uint8Array, origin: unknown) => {
    if (origin !== RELAY) updates.count += 1;
  });
  return updates;
}

/** Records each change of a cell's `alignment` in `ydoc` from now on, as its action, the value
 *  before it and the value after it. */
function alignmentChanges(ydoc: Y.Doc): string[] {
  const changes: string[] = [];
  ydoc.getXmlFragment("prosemirror").observeDeep((events) => {
    for (const event of events) {
      const change = event.changes.keys.get("alignment");
      if (change === undefined) continue;
      const now =
        event.target instanceof Y.XmlElement ? event.target.getAttribute("alignment") : "";
      changes.push(`${change.action} ${JSON.stringify(change.oldValue)} to ${JSON.stringify(now)}`);
    }
  });
  return changes;
}

/** The part of prosemirror-history's plugin state that `redoSteps` reads: the branch of undone
 *  events, whose `popEvent` rebuilds the newest one against the document as it is now, without
 *  each step a later change of the document mapped away. */
interface LocalHistory {
  undone: { popEvent(state: EditorState, preserveItems: boolean): { transform: Transform } | null };
}

/** The name prosemirror-history's plugin key takes (`new PluginKey("history")`); the package
 *  exports neither the key nor its name. */
const HISTORY_KEY = "history$";

/** How many steps the editor's next local Redo applies. */
function redoSteps(state: EditorState): number {
  const plugin = state.plugins.find(
    (candidate) => "key" in candidate && candidate.key === HISTORY_KEY
  );
  // prosemirror-history exports no type of its plugin state, so this names the part read here.
  const history = plugin?.getState(state) as LocalHistory | undefined;
  if (history === undefined) throw new Error("the editor runs no local history");
  return history.undone.popEvent(state, false)?.transform.steps.length ?? 0;
}

/** The fields of a node type that prosemirror-model reads to fill in an attribute a node is
 *  created without, both marked `@internal`: each attribute's `default`, which `computeAttrs` reads
 *  when y-prosemirror builds a node from the attributes a Yjs element stores, and `defaultAttrs`,
 *  which a node created with no attributes at all takes whole (`createAndFill()`). */
interface AttributeDefaults {
  attrs: Record<string, { default: unknown }>;
  defaultAttrs: Record<string, unknown> | null;
}

/** `view`'s table cell type and header cell type, each as the alignment its `alignment` attribute
 *  defaults to and the alignment its `defaultAttrs` hold. */
function defaultAlignments(view: EditorView): unknown[][] {
  const { table_cell, table_header } = view.state.schema.nodes;
  return [table_cell, table_header].map((type) => {
    const { attrs, defaultAttrs } = type as unknown as AttributeDefaults;
    return [attrs.alignment?.default, defaultAttrs?.alignment];
  });
}

/** The default alignment an editor built from an earlier release gives a table cell and a header
 *  cell, `"left"`, which it reads in each cell that stores no alignment. */
const DEPLOYED_DEFAULT = "left";

/** Makes `view` read table cells as an editor built from an earlier release does: its schema's
 *  cell and header cell types fill in a missing alignment with `DEPLOYED_DEFAULT`. Each editor of a
 *  room has a schema of its own, so the other editor reads as before. */
function readAsDeployed(view: EditorView): void {
  const { table_cell, table_header } = view.state.schema.nodes;
  for (const type of [table_cell, table_header]) {
    const { attrs, defaultAttrs } = type as unknown as AttributeDefaults;
    if (attrs.alignment === undefined || defaultAttrs === null) {
      throw new Error(`the schema's ${type.name} has no default alignment to replace`);
    }
    attrs.alignment.default = DEPLOYED_DEFAULT;
    defaultAttrs.alignment = DEPLOYED_DEFAULT;
  }
}

/**
 * Has `first` and then `second` each type `WORD` at the end of a header cell's text and then of a
 * body cell's text of `REGULAR`, relaying each word before the next, and checks that each word
 * reaches the other editor.
 */
function typeIntoEachCell(room: Room, first: Peer, second: Peer): void {
  const turns = [
    { other: second, text: "a", typist: first },
    { other: first, text: "b", typist: second },
    { other: second, text: "c", typist: first },
    { other: first, text: "d", typist: second },
  ];
  for (const { other, text, typist } of turns) {
    placeCaret(typist.view, endOfText(typist.view.state.doc, text));
    typeText(typist.view, WORD);
    room.sync();
    expect(tableRows(other.view.state.doc), `the word typed after ${text}`).toEqual(
      tableRows(typist.view.state.doc)
    );
  }
  const typed = [header(`a${WORD}`, `b${WORD}`), row(`c${WORD}`, `d${WORD}`)];
  expect(tableRows(first.view.state.doc)).toEqual(typed);
  expect(tableRows(second.view.state.doc)).toEqual(typed);
}

for (const { loader, reader } of ROLES) {
  for (const table of [REGULAR, SHORT_ROWS]) {
    test(`${table.name} that ${loader} loads by setMarkdown and ${reader} reads from Yjs holds no alignment in any cell of either editor`, async () => {
      await withTwoEditors(
        "",
        (room) => {
          peer(room, loader).handle.setMarkdown(table.markdown);
          room.sync();
          expect(storedAlignments(room.server)).toEqual([
            table.alignments.map((cells) => cells.map(() => NOT_STORED)),
          ]);
          expect(cellAlignments(peer(room, loader).view.state.doc)).toEqual([table.alignments]);
          expect(cellAlignments(peer(room, reader).view.state.doc)).toEqual([table.alignments]);
        },
        ROOM
      );
    });
  }

  test(`${reader} pastes into a table with short rows that ${loader} loaded by setMarkdown and undoes the paste: two selections of ${loader}'s write nothing to Yjs and leave ${reader}'s Redo whole`, async () => {
    const clipboard = await clipboardOfCells(COPIED_TABLE, "1", "6");
    await withTwoEditors(
      "",
      async (room) => {
        const loading = peer(room, loader);
        const pasting = peer(room, reader);
        loading.handle.setMarkdown(SHORT_ROWS.markdown);
        room.sync();
        // Focused, as the reader who pastes is, so that the cursor plugin publishes the caret
        // after each step as it does in a browser.
        pasting.view.dom.focus();
        placeCaret(pasting.view, endOfText(pasting.view.state.doc, "x"));
        withDomGlobals(DOM_GLOBALS, () => pasteHtml(pasting.view, clipboard.html, clipboard.text));
        room.sync();
        expect(tableRows(pasting.view.state.doc), "the paste").toEqual(PASTED);
        expect(pressKey(pasting.view, "Mod-z").defaultPrevented, "the Undo was not taken").toBe(
          true
        );
        room.sync();
        expect(tableRows(pasting.view.state.doc), "one Undo of the paste").toEqual(UNDONE);
        expect(tableRows(loading.view.state.doc), "the Undo as relayed").toEqual(UNDONE);
        expect(cellAlignments(pasting.view.state.doc)).toEqual(
          cellAlignments(loading.view.state.doc)
        );
        const redo = redoSteps(pasting.view.state);
        expect(redo, "the Undo left no step to redo").toBeGreaterThan(0);

        const written = updatesOf(loading.doc);
        placeCaret(loading.view, endOfText(loading.view.state.doc, "h1"));
        room.sync();
        // The table repair writes a repair of a remote change back to Yjs with a transaction it
        // dispatches in a microtask (src/table-repair.ts), which this lets run.
        await Promise.resolve();
        await endOfTask();
        room.sync();
        expect(written.count, "updates after the first selection").toBe(0);
        expect(redoSteps(pasting.view.state), "Redo steps after the first selection").toBe(redo);

        placeCaret(loading.view, endOfText(loading.view.state.doc, "h2"));
        room.sync();
        expect(written.count, "updates after the second selection").toBe(0);
        expect(redoSteps(pasting.view.state), "Redo steps after the second selection").toBe(redo);

        expect(
          pressKey(pasting.view, "Mod-Shift-z").defaultPrevented,
          "the Redo was not taken"
        ).toBe(true);
        room.sync();
        expect(tableRows(pasting.view.state.doc), "one Redo after the Undo").toEqual(PASTED);
      },
      ROOM
    );
  });

  test(`${reader}, who reads a table from Yjs, and ${loader}, who loaded it by setMarkdown, each type into a header cell and a body cell: the shared document records no change of an alignment`, async () => {
    await withTwoEditors(
      "",
      (room) => {
        peer(room, loader).handle.setMarkdown(REGULAR.markdown);
        room.sync();
        const changes = alignmentChanges(room.server);
        typeIntoEachCell(room, peer(room, reader), peer(room, loader));
        expect(changes).toEqual([]);
      },
      ROOM
    );
  });
}

for (const [first, second] of [
  ["Alice", "Bob"],
  ["Bob", "Alice"],
] as const) {
  test(`a table whose cells store the document service's "none" reads "none" in both editors, and ${first} then ${second} typing into its cells records no change of an alignment`, async () => {
    await withTwoEditors(
      REGULAR.markdown,
      (room) => {
        const none = [REGULAR.alignments.map((cells) => cells.map(() => SERVER_NONE))];
        // The document service's write: it stores the value in each cell of the shared document,
        // and the relay brings the change to both editors.
        room.server.transact(() => {
          for (const cell of storedCells(room.server).flat(2)) {
            cell.setAttribute("alignment", SERVER_NONE);
          }
        });
        room.sync();
        expect(storedAlignments(room.server)).toEqual(none);
        expect(cellAlignments(room.alice.state.doc)).toEqual(none);
        expect(cellAlignments(room.bob.state.doc)).toEqual(none);
        const changes = alignmentChanges(room.server);
        typeIntoEachCell(room, peer(room, first), peer(room, second));
        expect(changes).toEqual([]);
        expect(storedAlignments(room.server)).toEqual(none);
      },
      ROOM
    );
  });
}

/** A table whose cells set no alignment, as a page outside the editor writes one. */
const UNALIGNED_TABLE_HTML = "<table><tr><th>A</th></tr><tr><td>B</td></tr></table>";

test(`a table pasted with no alignment stores "none" in each cell, which an editor of an earlier release reads as "none" and keeps through its typing`, async () => {
  // The simulation: Bob's schema alone fills in a missing alignment with the earlier release's
  // "left", so Bob reads a table Alice loads from Markdown, which stores no alignment, as
  // left-aligned, and Alice reads it as before.
  await withTwoEditors(
    "",
    (room) => {
      readAsDeployed(room.bob);
      expect(room.alice.state.schema).not.toBe(room.bob.state.schema);
      expect(defaultAlignments(room.alice), "Alice's default alignments").toEqual([
        [null, null],
        [null, null],
      ]);
      expect(defaultAlignments(room.bob), "Bob's default alignments").toEqual([
        [DEPLOYED_DEFAULT, DEPLOYED_DEFAULT],
        [DEPLOYED_DEFAULT, DEPLOYED_DEFAULT],
      ]);
      room.aliceHandle.setMarkdown(REGULAR.markdown);
      room.sync();
      expect(storedAlignments(room.server)).toEqual([
        REGULAR.alignments.map((cells) => cells.map(() => NOT_STORED)),
      ]);
      expect(cellAlignments(room.alice.state.doc)).toEqual([REGULAR.alignments]);
      expect(cellAlignments(room.bob.state.doc)).toEqual([
        REGULAR.alignments.map((cells) => cells.map(() => DEPLOYED_DEFAULT)),
      ]);
    },
    ROOM
  );

  await withTwoEditors(
    "",
    (room) => {
      readAsDeployed(room.bob);
      expect(blocks(room.alice.state.doc), "the document Alice pastes into").toEqual([
        ["paragraph", ""],
      ]);
      placeCaret(room.alice, 1);
      withDomGlobals(DOM_GLOBALS, () => pasteHtml(room.alice, UNALIGNED_TABLE_HTML));
      room.sync();
      const none = [[[SERVER_NONE], [SERVER_NONE]]];
      expect(tableRows(room.bob.state.doc), "the paste as relayed").toEqual([
        header("A"),
        row("B"),
      ]);
      expect(storedAlignments(room.server)).toEqual(none);
      expect(cellAlignments(room.alice.state.doc)).toEqual(none);
      expect(cellAlignments(room.bob.state.doc)).toEqual(none);

      const written = updatesOf(room.bobDoc);
      const changes = alignmentChanges(room.server);
      placeCaret(room.bob, endOfText(room.bob.state.doc, "A"));
      typeText(room.bob, WORD);
      room.sync();
      expect(tableRows(room.alice.state.doc), "Bob's typing as relayed").toEqual([
        header(`A${WORD}`),
        row("B"),
      ]);
      expect(written.count, "the updates Bob's typing wrote").toBeGreaterThan(0);
      expect(changes).toEqual([]);
      expect(storedAlignments(room.server)).toEqual(none);
      expect(cellAlignments(room.alice.state.doc)).toEqual(none);
      expect(cellAlignments(room.bob.state.doc)).toEqual(none);
      expect(delimiterCells(room.aliceHandle.getMarkdown()), "Alice's markdown").toEqual(["---"]);
      expect(delimiterCells(room.bobHandle.getMarkdown()), "Bob's markdown").toEqual(["---"]);
    },
    ROOM
  );
});
