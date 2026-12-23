import { expect } from "bun:test";
import type { EditorState } from "@milkdown/kit/prose/state";
import type { Transform } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import type { HeadlessProofEditor } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { pressKey, typeText } from "./marks-editor";
import {
  endOfText,
  NOT_STORED,
  placeCaret,
  storedAlignments,
  storedCells,
  tableRows,
} from "./paste";
import { RELAY, type Room, withTwoEditors } from "./two-editors";

export const ROOM = { awareness: true, blockSchema: serverBlockSchema, undo: "local" } as const;

export const TABLE = "| a | b |\n| --- | --- |\n| c | d |\n";

export const WORD = "word";

interface AttributeDefaults {
  attrs: Record<string, { default: unknown }>;
  defaultAttrs: Record<string, unknown> | null;
}

export const DEPLOYED_DEFAULT = "left";

export function readAsDeployed(view: EditorView): void {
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

export function updatesOf(ydoc: Y.Doc): { count: number } {
  const updates = { count: 0 };
  ydoc.on("update", (_update: Uint8Array, origin: unknown) => {
    if (origin !== RELAY) updates.count += 1;
  });
  return updates;
}

export function alignmentChanges(ydoc: Y.Doc): string[] {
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

interface LocalHistory {
  undone: { popEvent(state: EditorState, preserveItems: boolean): { transform: Transform } | null };
}

const HISTORY_KEY = "history$";

export function redoSteps(state: EditorState): number {
  const plugin = state.plugins.find(
    (candidate) => "key" in candidate && candidate.key === HISTORY_KEY
  );
  const history = plugin?.getState(state) as LocalHistory | undefined;
  if (history === undefined) throw new Error("the editor runs no local history");
  return history.undone.popEvent(state, false)?.transform.steps.length ?? 0;
}

interface StoredChange {
  cell: string;
  from: unknown;
  to: unknown;
}

function changedAlignments(before: unknown[][][], after: unknown[][][]): StoredChange[] {
  expect(
    after.map((rows) => rows.map((cells) => cells.length)),
    "the tables changed their shape between the two readings"
  ).toEqual(before.map((rows) => rows.map((cells) => cells.length)));
  const changes: StoredChange[] = [];
  for (const [t, rows] of after.entries()) {
    for (const [r, cells] of rows.entries()) {
      for (const [c, to] of cells.entries()) {
        const from = before[t]?.[r]?.[c];
        if (from !== to) changes.push({ cell: `table ${t}, row ${r}, column ${c}`, from, to });
      }
    }
  }
  return changes;
}

const UNSET = new Set<unknown>(["none", NOT_STORED]);

export function typeAndRelay(room: Room, view: EditorView, pos: number, label: string): void {
  placeCaret(view, pos);
  typeText(view, WORD);
  room.sync();
  const other = view === room.alice ? room.bob : room.alice;
  expect(tableRows(other.state.doc), label).toEqual(tableRows(view.state.doc));
}

export function storeNone(server: Y.Doc): void {
  server.transact(() => {
    for (const cell of storedCells(server).flat(2)) cell.setAttribute("alignment", "none");
  });
}

export function seedParsedTable(room: Room, { parseMarkdown }: HeadlessProofEditor): void {
  prosemirrorToYXmlFragment(parseMarkdown(TABLE), room.server.getXmlFragment("prosemirror"));
  room.sync();
}

export function expectNothingStored(room: Room): void {
  expect(storedAlignments(room.server), "the seed").toEqual([
    [
      [NOT_STORED, NOT_STORED],
      [NOT_STORED, NOT_STORED],
    ],
  ]);
}

export async function typeOverAbsentAlignments(): Promise<void> {
  await withTwoEditors(
    TABLE,
    (room) => {
      expectNothingStored(room);
      for (const [text, cells] of [
        ["b", ["table 0, row 0, column 1"]],
        ["c", ["table 0, row 0, column 0", "table 0, row 1, column 0"]],
      ] as const) {
        const before = storedAlignments(room.server);
        const changes = alignmentChanges(room.server);
        const pos = endOfText(room.alice.state.doc, text);
        typeAndRelay(room, room.alice, pos, `the word typed after ${text}, as relayed`);
        expect(
          changedAlignments(before, storedAlignments(room.server)),
          `the cells whose stored alignment the word typed after ${text} changed`
        ).toEqual(cells.map((cell) => ({ cell, from: NOT_STORED, to: "none" })));
        expect(changes, `the alignment changes the word typed after ${text} sent`).toEqual(
          cells.map(() => 'add undefined to "none"')
        );
      }
    },
    ROOM
  );
}

interface LoadWrites {
  cells: number;
  load: number;
  firstWord: number;
}

const SET_MARKDOWN_WRITES: LoadWrites = { cells: 4, firstWord: 0, load: 4 };

export async function setMarkdownOverAbsentAlignments(): Promise<void> {
  await withTwoEditors(
    TABLE,
    (room) => {
      expectNothingStored(room);
      const seeded = storedAlignments(room.server);
      room.aliceHandle.setMarkdown(TABLE);
      room.sync();
      const loaded = storedAlignments(room.server);
      const atLoad = changedAlignments(seeded, loaded);
      const pos = endOfText(room.alice.state.doc, "c");
      typeAndRelay(room, room.alice, pos, "the word typed after c, as relayed");
      const atFirstWord = changedAlignments(loaded, storedAlignments(room.server));
      for (const change of [...atLoad, ...atFirstWord]) {
        expect(UNSET.has(change.to), `${change.cell} stores ${JSON.stringify(change.to)}`).toBe(
          true
        );
      }
      const writes: LoadWrites = {
        cells: seeded.flat(2).length,
        firstWord: atFirstWord.length,
        load: atLoad.length,
      };
      console.log(
        `setMarkdown over a table whose ${writes.cells} shared cells store no alignment: the load changed the stored alignment of ${writes.load} (${JSON.stringify(atLoad)}), the first typed word of ${writes.firstWord} (${JSON.stringify(atFirstWord)})`
      );
      expect(writes).toEqual(SET_MARKDOWN_WRITES);
    },
    ROOM
  );
}

export async function keepRedoOverAbsentAlignments(): Promise<void> {
  await withTwoEditors(
    TABLE,
    async (room) => {
      expectNothingStored(room);
      room.alice.dom.focus();
      const pos = endOfText(room.alice.state.doc, "c");
      typeAndRelay(room, room.alice, pos, "the word typed after c, as relayed");
      const typed = tableRows(room.alice.state.doc);
      expect(pressKey(room.alice, "Mod-z").defaultPrevented, "the Undo was not taken").toBe(true);
      room.sync();
      const redo = redoSteps(room.alice.state);
      expect(redo, "the Undo left no step to redo").toBeGreaterThan(0);

      const written = updatesOf(room.aliceDoc);
      for (const text of ["a", "b"]) {
        placeCaret(room.alice, endOfText(room.alice.state.doc, text));
        room.sync();
        await Promise.resolve();
        await endOfTask();
        room.sync();
        expect(written.count, `updates after the selection at ${text}`).toBe(0);
        expect(redoSteps(room.alice.state), `Redo steps after the selection at ${text}`).toBe(redo);
      }

      expect(pressKey(room.alice, "Mod-Shift-z").defaultPrevented, "the Redo was not taken").toBe(
        true
      );
      room.sync();
      expect(tableRows(room.bob.state.doc), "the Redo, as relayed").toEqual(typed);
    },
    ROOM
  );
}
