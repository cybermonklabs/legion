import { expect, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import type * as Y from "yjs";
import type { ProofEditorHandle } from "../src/lib";
import { createHeadlessProof, type HeadlessProofEditor } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { clipboardOfCells, pressKey, typeText } from "./marks-editor";
import {
  type Clipboard,
  cellAlignments,
  DOM_GLOBALS,
  delimiterAlignments,
  endOfText,
  pasteHtml,
  placeCaret,
  storedAlignments,
  tableRows,
  withDomGlobals,
} from "./paste";
import {
  alignmentChanges,
  DEPLOYED_DEFAULT,
  expectNothingStored,
  ROOM,
  readAsDeployed,
  redoSteps,
  seedParsedTable,
  storeNone,
  TABLE,
  typeAndRelay,
  updatesOf,
  WORD,
} from "./table-alignment-room";
import { type Room, withTwoEditors } from "./two-editors";

const header = (...texts: string[]) => texts.map((text) => `table_header:${text}`);
const row = (...texts: string[]) => texts.map((text) => `table_cell:${text}`);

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
  markdown: TABLE,
  name: "a regular table",
};

const SHORT_ROWS: TableFixture = {
  alignments: [["none", "none"], ["none"], ["none"]],
  markdown: "| h1 | h2 |\n| --- | --- |\n| x |\n| y |\n",
  name: "a table with short rows",
};

const COPIED_TABLE = "| p | q |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n| 5 | 6 |\n";

let copied: Required<Clipboard> | undefined;
async function theClipboard(): Promise<Required<Clipboard>> {
  copied ??= await clipboardOfCells(COPIED_TABLE, "1", "6");
  return copied;
}

let engine: Promise<HeadlessProofEditor> | undefined;

function headlessProof(): Promise<HeadlessProofEditor> {
  engine ??= createHeadlessProof({ blockSchema: serverBlockSchema });
  return engine;
}

const PASTED = [header("h1", "h2"), row("1", "2"), row("3", "4"), row("5", "6")];
const UNDONE = [header("h1", "h2"), row("x", ""), row("y", "")];

const SERVER_NONE = "none";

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

const ROLES = [
  { loader: "Bob", reader: "Alice" },
  { loader: "Alice", reader: "Bob" },
] as const;

function typeIntoEachCell(room: Room, first: Peer, second: Peer): void {
  const turns = [
    { text: "a", typist: first },
    { text: "b", typist: second },
    { text: "c", typist: first },
    { text: "d", typist: second },
  ];
  for (const { text, typist } of turns) {
    const pos = endOfText(typist.view.state.doc, text);
    typeAndRelay(room, typist.view, pos, `the word typed after ${text}`);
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
        const none = [REGULAR.alignments];
        storeNone(room.server);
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

const UNALIGNED_TABLE_HTML = "<table><tr><th>A</th></tr><tr><td>B</td></tr></table>";

test(`a table pasted with no alignment stores "none" in each cell, which an editor of an earlier release reads as "none" and keeps through its typing`, async () => {
  const headless = await headlessProof();
  await withTwoEditors(
    "",
    (room) => {
      readAsDeployed(room.bob);
      expect(room.alice.state.schema).not.toBe(room.bob.state.schema);
      seedParsedTable(room, headless);
      expectNothingStored(room);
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
      expect(delimiterAlignments(room.bobHandle.getMarkdown()), "Bob's markdown").toEqual([[null]]);
    },
    ROOM
  );
});
