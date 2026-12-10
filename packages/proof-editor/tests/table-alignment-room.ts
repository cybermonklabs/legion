/**
 * What the table alignment suites (tests/table-alignment-peers.test.ts and
 * tests/table-alignment-paths.test.ts) read off a room of two editors (tests/two-editors.ts): the
 * editor of an earlier release that one of the room's editors stands in for, the updates an editor
 * writes, each change of a cell's alignment the shared document records, and the steps of an
 * editor's local Redo. And the rows both suites run over a table whose shared cells store no
 * alignment, as an editor of an earlier release writes one it loaded from Markdown: its parser
 * gives a column that aligns nowhere `null`, and y-prosemirror stores no `null` attribute.
 */

import { expect } from "bun:test";
import type { EditorState } from "@milkdown/kit/prose/state";
import type { Transform } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { endOfTask } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { pressKey, typeText } from "./marks-editor";
import { endOfText, NOT_STORED, placeCaret, storedAlignments, tableRows } from "./paste";
import { RELAY, type Room, withTwoEditors } from "./two-editors";

/** The room both suites open: the document service's block schema, awareness, as a browser's
 *  editor has it, and each editor's local Undo. */
export const ROOM = { awareness: true, blockSchema: serverBlockSchema, undo: "local" } as const;

/** The fields of a node type that prosemirror-model reads to fill in an attribute a node is
 *  created without, both marked `@internal`: each attribute's `default`, which `computeAttrs` reads
 *  when y-prosemirror builds a node from the attributes a Yjs element stores, and `defaultAttrs`,
 *  which a node created with no attributes at all takes whole (`createAndFill()`). */
interface AttributeDefaults {
  attrs: Record<string, { default: unknown }>;
  defaultAttrs: Record<string, unknown> | null;
}

/** The default alignment an editor built from an earlier release gives a table cell and a header
 *  cell, `"left"`, which it reads in each cell that stores no alignment. */
export const DEPLOYED_DEFAULT = "left";

/** Makes `view` read table cells as an editor built from an earlier release does: its schema's
 *  cell and header cell types fill in a missing alignment with `DEPLOYED_DEFAULT`. Each editor of a
 *  room has a schema of its own, so the other editor reads as before. */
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

/** Counts the updates `ydoc` emits for changes its own editor made, which are the updates the
 *  relay did not apply to it. */
export function updatesOf(ydoc: Y.Doc): { count: number } {
  const updates = { count: 0 };
  ydoc.on("update", (_update: Uint8Array, origin: unknown) => {
    if (origin !== RELAY) updates.count += 1;
  });
  return updates;
}

/** Records each change of a cell's `alignment` in `ydoc` from now on, as its action, the value
 *  before it and the value after it. */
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
export function redoSteps(state: EditorState): number {
  const plugin = state.plugins.find(
    (candidate) => "key" in candidate && candidate.key === HISTORY_KEY
  );
  // prosemirror-history exports no type of its plugin state, so this names the part read here.
  const history = plugin?.getState(state) as LocalHistory | undefined;
  if (history === undefined) throw new Error("the editor runs no local history");
  return history.undone.popEvent(state, false)?.transform.steps.length ?? 0;
}

/** A cell whose stored `alignment` changed: where it stands, as its table, row and column, and
 *  what it stored before and after (`storedAlignments`). */
interface StoredChange {
  cell: string;
  from: unknown;
  to: unknown;
}

/** Each cell whose stored alignment differs between `before` and `after`, two readings of the
 *  same tables (`storedAlignments`). */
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

/** The forms of an alignment every reader takes as none: the document service's and this
 *  editor's `"none"`, and no attribute at all. */
const UNSET = new Set<unknown>(["none", NOT_STORED]);

/** A table whose columns align nowhere. The room seeds it as `prosemirrorToYXmlFragment` writes
 *  the headless engine's parse, which gives each such column `null`, so its shared cells store
 *  no alignment: what an editor of an earlier release writes for a table it loaded from
 *  Markdown. */
const ABSENT_TABLE = "| a | b |\n| --- | --- |\n| c | d |\n";

/** The word the absent-alignment rows type. */
const TYPED = "typed";

/** Checks that the room's seed stores no alignment in any cell of `ABSENT_TABLE`. */
function expectNothingStored(room: Room): void {
  expect(storedAlignments(room.server), "the seed").toEqual([
    [
      [NOT_STORED, NOT_STORED],
      [NOT_STORED, NOT_STORED],
    ],
  ]);
}

/** Has `view` type `TYPED` at the end of the text `text`, and relays it. */
function typeAfter(room: Room, view: EditorView, text: string): void {
  placeCaret(view, endOfText(view.state.doc, text));
  typeText(view, TYPED);
  room.sync();
  const other = view === room.alice ? room.bob : room.alice;
  expect(tableRows(other.state.doc), `the word typed after ${text}, as relayed`).toEqual(
    tableRows(view.state.doc)
  );
}

/**
 * Over `ABSENT_TABLE`, Alice, who read the table from Yjs, types a word into a body cell and then
 * into a header cell. The relayed update of each word stores `"none"` in the cell it is typed
 * into, her reading of it, and changes the stored alignment of no other cell.
 */
export async function typeOverAbsentAlignments(): Promise<void> {
  await withTwoEditors(
    ABSENT_TABLE,
    (room) => {
      expectNothingStored(room);
      for (const [text, cell] of [
        ["c", "table 0, row 1, column 0"],
        ["a", "table 0, row 0, column 0"],
      ] as const) {
        const before = storedAlignments(room.server);
        const changes = alignmentChanges(room.server);
        typeAfter(room, room.alice, text);
        expect(
          changedAlignments(before, storedAlignments(room.server)),
          `the cells whose stored alignment the word typed after ${text} changed`
        ).toEqual([{ cell, from: NOT_STORED, to: "none" }]);
        expect(changes, `the alignment changes the word typed after ${text} sent`).toEqual([
          'add undefined to "none"',
        ]);
      }
    },
    ROOM
  );
}

/** How many cells a `setMarkdown` load over `ABSENT_TABLE`, and the first word typed after it,
 *  change the stored alignment of, out of `cells`. */
export interface LoadWrites {
  cells: number;
  load: number;
  firstWord: number;
}

/** What `setMarkdownOverAbsentAlignments` read: y-prosemirror writes the loaded table's
 *  difference from the shared one, which holds the `"none"` of each of its cells, so the first
 *  typed word finds no cell left to change. */
export const SET_MARKDOWN_WRITES: LoadWrites = { cells: 4, firstWord: 0, load: 4 };

/**
 * Over `ABSENT_TABLE`, Alice loads the same Markdown with `setMarkdown` and then types a word into
 * a body cell. Each cell the load or the word changes the stored alignment of stores a form every
 * reader takes as none; how many there are is the answer.
 */
export async function setMarkdownOverAbsentAlignments(): Promise<LoadWrites> {
  let writes: LoadWrites | undefined;
  await withTwoEditors(
    ABSENT_TABLE,
    (room) => {
      expectNothingStored(room);
      const seeded = storedAlignments(room.server);
      room.aliceHandle.setMarkdown(ABSENT_TABLE);
      room.sync();
      const loaded = storedAlignments(room.server);
      const atLoad = changedAlignments(seeded, loaded);
      typeAfter(room, room.alice, "c");
      const atFirstWord = changedAlignments(loaded, storedAlignments(room.server));
      for (const change of [...atLoad, ...atFirstWord]) {
        expect(UNSET.has(change.to), `${change.cell} stores ${JSON.stringify(change.to)}`).toBe(
          true
        );
      }
      writes = { cells: seeded.flat(2).length, firstWord: atFirstWord.length, load: atLoad.length };
      console.log(
        `setMarkdown over a table whose ${writes.cells} shared cells store no alignment: the load changed the stored alignment of ${writes.load} (${JSON.stringify(atLoad)}), the first typed word of ${writes.firstWord} (${JSON.stringify(atFirstWord)})`
      );
    },
    ROOM
  );
  if (writes === undefined) throw new Error("the room never ran");
  return writes;
}

/**
 * Over `ABSENT_TABLE`, Alice, who read the table from Yjs, types a word into a body cell and undoes
 * it, which leaves her a Redo. Two selections of hers, each relayed with what the table repair
 * writes after it (src/table-repair.ts dispatches its write-back in a microtask), send no update
 * and leave the Redo whole, and the Redo then gives the word back.
 */
export async function keepRedoOverAbsentAlignments(): Promise<void> {
  await withTwoEditors(
    ABSENT_TABLE,
    async (room) => {
      expectNothingStored(room);
      // Focused, as a typist is, so that the cursor plugin publishes her caret after each step as
      // it does in a browser.
      room.alice.dom.focus();
      typeAfter(room, room.alice, "c");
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
