/**
 * Two editors of one shared document read a table cell whose column aligns nowhere alike, as no
 * alignment (`"none"`): the editor that loads the table from Markdown (`setMarkdown`), which stores
 * `"none"` in each such cell, and the editor that reads the same cells from the Yjs document.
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
 * reads as `"none"` in both editors, and a text edit leaves it stored as it is. A cell that stores
 * no alignment at all, as an editor of an earlier release writes a table it loaded from Markdown,
 * reads as `"none"` in this editor too: a word typed into it stores `"none"` in that cell alone, a
 * `setMarkdown` load over its table stores `"none"` in each of its cells, and the typist's
 * selections keep her Redo (tests/table-alignment-room.ts).
 *
 * An editor built from an earlier release reads a cell that stores no alignment as `"left"`, and
 * its next edit of such a cell's text stores that reading. A table cell that a paste brings in
 * with no alignment of its own stores `"none"`, which such an editor reads, and keeps through its
 * edits, as no alignment.
 */

import { expect, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import type * as Y from "yjs";
import type { ProofEditorHandle } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { clipboardOfCells, pressKey, typeText } from "./marks-editor";
import {
  type Clipboard,
  cellAlignments,
  DOM_GLOBALS,
  delimiterAlignments,
  endOfText,
  NOT_STORED,
  pasteHtml,
  placeCaret,
  storedAlignments,
  storedCells,
  tableRows,
  withDomGlobals,
} from "./paste";
import {
  alignmentChanges,
  DEPLOYED_DEFAULT,
  keepRedoOverAbsentAlignments,
  ROOM,
  readAsDeployed,
  redoSteps,
  SET_MARKDOWN_WRITES,
  setMarkdownOverAbsentAlignments,
  typeOverAbsentAlignments,
  updatesOf,
} from "./table-alignment-room";
import { type Room, withTwoEditors } from "./two-editors";

const header = (...texts: string[]) => texts.map((text) => `table_header:${text}`);
const row = (...texts: string[]) => texts.map((text) => `table_cell:${text}`);

/** A table whose columns align nowhere (`---`), and the alignment each cell of each of its rows
 *  holds once an editor has loaded it from Markdown or read it from Yjs. */
interface TableFixture {
  name: string;
  markdown: string;
  alignments: unknown[][];
}

const REGULAR: TableFixture = {
  alignments: [
    ["none", "none"],
    ["none", "none"],
  ],
  markdown: "| a | b |\n| --- | --- |\n| c | d |\n",
  name: "a regular table",
};

const SHORT_ROWS: TableFixture = {
  alignments: [["none", "none"], ["none"], ["none"]],
  markdown: "| h1 | h2 |\n| --- | --- |\n| x |\n| y |\n",
  name: "a table with short rows",
};

/** The table whose cells `1` to `6` the clipboard holds. */
const COPIED_TABLE = "| p | q |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n";

/** The clipboard a reader's copy of the cells `1` to `6` of `COPIED_TABLE` writes
 *  (`clipboardOfCells`), made once. */
let copied: Required<Clipboard> | undefined;
async function theClipboard(): Promise<Required<Clipboard>> {
  copied ??= await clipboardOfCells(COPIED_TABLE, "1", "6");
  return copied;
}

/** `SHORT_ROWS` after a paste of the clipboard with the caret at the end of `x`, and after one
 *  Undo of that paste (tests/table-short-row-paste.test.ts). */
const PASTED = [header("h1", "h2"), row("1", "2"), row("3", "4"), row("5", "6")];
const UNDONE = [header("h1", "h2"), row("x", ""), row("y", "")];

/** The word each editor types into a cell. */
const WORD = "word";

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
          expect(storedAlignments(room.server)).toEqual([table.alignments]);
          expect(cellAlignments(peer(room, loader).view.state.doc)).toEqual([table.alignments]);
          expect(cellAlignments(peer(room, reader).view.state.doc)).toEqual([table.alignments]);
        },
        ROOM
      );
    });
  }

  test(`${reader} pastes into a table with short rows that ${loader} loaded by setMarkdown and undoes the paste: two selections of ${loader}'s write nothing to Yjs and leave ${reader}'s Redo whole`, async () => {
    const clipboard = await theClipboard();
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

test(`a table whose shared cells store no alignment, as an editor of an earlier release writes one it loaded from Markdown: a word typed by an editor that read it from Yjs stores "none" in its own cell alone, a setMarkdown load over it stores only "none", and the typist's selections keep her Redo`, async () => {
  await typeOverAbsentAlignments();
  expect(await setMarkdownOverAbsentAlignments()).toEqual(SET_MARKDOWN_WRITES);
  await keepRedoOverAbsentAlignments();
});

/** A table whose cells set no alignment, as a page outside the editor writes one. */
const UNALIGNED_TABLE_HTML = "<table><tr><th>A</th></tr><tr><td>B</td></tr></table>";

test(`a table pasted with no alignment stores "none" in each cell, which an editor of an earlier release reads as "none" and keeps through its typing`, async () => {
  // The simulation: Bob's schema alone fills in a missing alignment with the earlier release's
  // "left". A table written to the shared document as the headless engine reads it stores no
  // alignment in its cells, which Bob reads as left-aligned and Alice as "none".
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  await withTwoEditors(
    "",
    (room) => {
      readAsDeployed(room.bob);
      expect(room.alice.state.schema).not.toBe(room.bob.state.schema);
      prosemirrorToYXmlFragment(
        parseMarkdown(REGULAR.markdown),
        room.server.getXmlFragment("prosemirror")
      );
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
      expect(delimiterAlignments(room.aliceHandle.getMarkdown()), "Alice's markdown").toEqual([
        [null],
      ]);
      expect(delimiterAlignments(room.bobHandle.getMarkdown()), "Bob's markdown").toEqual([
        [null],
      ]);
    },
    ROOM
  );
});
