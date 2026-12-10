/**
 * `planCarry` (src/structural-carry.ts) on real Yjs documents: what a remote structural edit took
 * from a page's own text, and where the page puts it. Each row writes the replacement through
 * y-prosemirror's `updateYFragment` from the ProseMirror command, as the binding does, or takes it
 * from the witness fixtures, and applies the plan to a copy of the page's document to read the
 * result. The rows on bare documents set each writer's clocks; the rows in ./two-editors.ts run
 * the real editors and relay each frame as its sender wrote it or as a room re-encodes it.
 */

import { beforeAll, describe, expect, test } from "bun:test";
import { schemaCtx } from "@milkdown/kit/core";
import { Clock, Container, Ctx } from "@milkdown/kit/ctx";
import { Fragment, type Node, type Schema } from "@milkdown/kit/prose/model";
import { type Command, EditorState, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { liftListItem, sinkListItem } from "@milkdown/prose/schema-list";
import {
  initProseMirrorDoc,
  prosemirrorToYXmlFragment,
  updateYFragment,
  ySyncPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";
import { createHeadlessProof, withBlockIds } from "../src/lib-headless";
import {
  type CarriedNode,
  type CarryPlan,
  carryWork,
  type DeletionLog,
  type ItemId,
  type PendingMoves,
  planCarry,
  resetCarryWork,
} from "../src/structural-carry";
import { runTableAction, tableItemTransaction } from "../src/table-commands";
import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { bytes, readCapture, replay } from "./structural-carry-fixture";
import { placeInCell, tableContext } from "./table-actions";
import { type Room, withTwoEditors } from "./two-editors";

const NO_LOG: DeletionLog = {
  characters: () => [],
  element: () => undefined,
  hasBlockId: () => false,
  size: 0,
  units: () => [],
};

const NO_PENDING: PendingMoves = { hasBlockId: () => false, record: () => undefined, size: 0 };

let schema: Schema;
let parse: (markdown: string) => Node;

beforeAll(async () => {
  const proof = await createHeadlessProof();
  schema = proof.schema;
  parse = (markdown) => proof.parseMarkdown(markdown);
});

// ---------------------------------------------------------------------------------------------
// Reading a page's plans and the result of each.

interface Planned {
  readonly plan: CarryPlan;
  /** The page's document as it stood when the plan was made, deleted content included. */
  readonly state: Uint8Array;
}

interface Watch {
  readonly plans: Planned[];
  readonly own: Set<number>;
  /** Whether a call of `planCarry` changed the document it read. */
  mutated: boolean;
}

/**
 * Plans the carry of each remote transaction `doc` applies, inside `afterTransaction` as the page
 * does, with every client id the document has had as its own.
 */
function watchCarry(doc: Y.Doc): Watch {
  const watch: Watch = { mutated: false, own: new Set([doc.clientID]), plans: [] };
  doc.on("afterTransaction", (transaction: Y.Transaction) => {
    watch.own.add(doc.clientID);
    if (transaction.local) return;
    const state = Y.encodeStateAsUpdate(doc);
    const plan = planCarry(transaction, watch.own, NO_LOG, NO_PENDING);
    if (!Buffer.from(state).equals(Buffer.from(Y.encodeStateAsUpdate(doc)))) watch.mutated = true;
    if (plan !== undefined) watch.plans.push({ plan, state });
  });
  return watch;
}

function documentOf(state: Uint8Array): Y.Doc {
  const doc = new Y.Doc();
  Y.applyUpdate(doc, state);
  return doc;
}

/** The live element of `doc` that holds `blockId`, the first in document order. */
function elementById(doc: Y.Doc, blockId: string): Y.XmlElement {
  const find = (parent: Y.XmlFragment): Y.XmlElement | undefined => {
    for (const child of parent.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.getAttribute("blockId") === blockId) return child;
      const inner = find(child);
      if (inner !== undefined) return inner;
    }
  };
  const found = find(doc.getXmlFragment("prosemirror"));
  if (found === undefined) throw new Error(`no live element holds ${blockId}`);
  return found;
}

type Piece = { readonly text: string; readonly marks: Record<string, unknown> } | { node: string };

function marksKey(marks: Record<string, unknown>): string {
  return JSON.stringify(Object.entries(marks).sort(([a], [b]) => (a < b ? -1 : 1)));
}

/** A textblock's content: its text in runs of equal marks, and its inline nodes by name. */
function contentOf(element: Y.XmlElement): Piece[] {
  const pieces: Piece[] = [];
  for (const child of element.toArray()) {
    if (child instanceof Y.XmlElement) {
      pieces.push({ node: child.nodeName });
      continue;
    }
    if (!(child instanceof Y.XmlText)) continue;
    for (const op of child.toDelta() as {
      insert: unknown;
      attributes?: Record<string, unknown>;
    }[]) {
      if (typeof op.insert !== "string") throw new Error("a text holds an embed");
      const marks = op.attributes ?? {};
      const last = pieces.at(-1);
      if (last !== undefined && "text" in last && marksKey(last.marks) === marksKey(marks)) {
        pieces[pieces.length - 1] = { marks, text: last.text + op.insert };
      } else {
        pieces.push({ marks, text: op.insert });
      }
    }
  }
  return pieces;
}

function textOf(element: Y.XmlElement): string {
  return contentOf(element)
    .map((piece) => ("text" in piece ? piece.text : `<${piece.node}>`))
    .join("");
}

/** The ops of `text`'s delta from `from` on. */
function deltaFrom(text: Y.XmlText, from: number) {
  const ops: { insert: string; attributes: Record<string, unknown> }[] = [];
  let at = 0;
  for (const op of text.toDelta() as { insert: string; attributes?: Record<string, unknown> }[]) {
    const end = at + op.insert.length;
    if (end > from)
      ops.push({
        attributes: op.attributes ?? {},
        insert: op.insert.slice(Math.max(0, from - at)),
      });
    at = end;
  }
  return ops;
}

/** Yjs types for `nodes`: an element for each element, one text for each run of texts. */
function toYTypes(nodes: readonly CarriedNode[]): (Y.XmlElement | Y.XmlText)[] {
  const types: (Y.XmlElement | Y.XmlText)[] = [];
  const texts: [Y.XmlText, { insert: string; attributes: Record<string, unknown> }[]][] = [];
  for (const node of nodes) {
    if (node.kind === "text") {
      const last = texts.at(-1);
      if (last !== undefined && types.at(-1) === last[0]) {
        last[1].push({ attributes: { ...node.marks }, insert: node.text });
      } else {
        const text = new Y.XmlText();
        types.push(text);
        texts.push([text, [{ attributes: { ...node.marks }, insert: node.text }]]);
      }
      continue;
    }
    const element = new Y.XmlElement(node.nodeName);
    for (const [key, value] of Object.entries(node.attributes)) {
      // Yjs types attribute values by the element's type parameter; this is a value a page wrote.
      element.setAttribute(key, value as string);
    }
    element.insert(0, toYTypes(node.children));
    types.push(element);
  }
  for (const [text, delta] of texts) text.applyDelta(delta);
  return types;
}

/** The live child of `target` that content offset `offset` falls in or at the end of. */
function locate(target: Y.XmlElement, offset: number) {
  const children = target.toArray();
  let at = 0;
  for (let index = 0; index < children.length; index++) {
    const child = children[index];
    if (child instanceof Y.XmlText) {
      if (offset <= at + child.length) return { index, local: offset - at, text: child };
      at += child.length;
    } else {
      if (offset <= at) return { index, local: 0, text: undefined };
      at += 1;
    }
  }
  return { index: children.length, local: 0, text: undefined };
}

/** Inserts a planned run into `target` at content offset `offset`, as the plan writes it. */
function insertRun(target: Y.XmlElement, offset: number, content: readonly CarriedNode[]): void {
  let at = offset;
  for (const node of content) {
    const { index, local, text } = locate(target, at);
    if (node.kind === "text") {
      if (text !== undefined) {
        text.insert(local, node.text, { ...node.marks });
      } else {
        const fresh = new Y.XmlText();
        target.insert(index, [fresh]);
        fresh.insert(0, node.text, { ...node.marks });
      }
      at += node.text.length;
      continue;
    }
    const element = toYTypes([node]);
    if (text !== undefined && local > 0 && local < text.length) {
      const tail = deltaFrom(text, local);
      text.delete(local, text.length - local);
      const rest = new Y.XmlText();
      target.insert(index + 1, [...element, rest]);
      rest.applyDelta(tail);
    } else {
      target.insert(text !== undefined && local > 0 ? index + 1 : index, element);
    }
    at += 1;
  }
}

/** A copy of the page's document as it stood at the plan, with the plan written into it. */
function carried({ plan, state }: Planned): Y.Doc {
  const doc = documentOf(state);
  doc.transact(() => {
    for (const { targetBlockId, runs } of plan.units) {
      const target = elementById(doc, targetBlockId);
      for (const { offset, content } of [...runs].reverse()) insertRun(target, offset, content);
    }
    for (const { blockId, key, value } of plan.attributes) {
      // Yjs types attribute values by the element's type parameter; this is a value a page wrote.
      elementById(doc, blockId).setAttribute(key, value as string);
    }
    for (const { parentBlockId, index, nodes } of [...plan.blocks].sort(
      (a, b) => b.index - a.index
    )) {
      elementById(doc, parentBlockId).insert(index, toYTypes(nodes));
    }
  });
  return doc;
}

/** The one plan a page made, checked to have read without writing. */
function onlyPlan(watch: Watch): Planned {
  expect(watch.mutated).toBe(false);
  expect(watch.plans).toHaveLength(1);
  return watch.plans[0];
}

/** The text of `blockId` on the page once its one plan, if it made one, is written. */
function resultText(page: Writer, watch: Watch, blockId: string): string {
  expect(watch.mutated).toBe(false);
  expect(watch.plans.length).toBeLessThanOrEqual(1);
  const [planned] = watch.plans;
  return textOf(elementById(planned === undefined ? page.doc : carried(planned), blockId));
}

// ---------------------------------------------------------------------------------------------
// Writers on bare documents: each writes as the binding does, `updateYFragment` from the
// ProseMirror document a command produced, with origin `ySyncPluginKey`.

const RELAY = "relay";
const SEED = 1;
const PAGE = 2;
const ALICE = 3;
const CAROL = 4;
const API = 5;
const SERVER = 6;
const LATER_PAGE = 7;

interface Seed {
  readonly update: Uint8Array;
  readonly doc: Node;
}

function seed(markdown: string): Seed {
  const doc = parse(markdown);
  const ydoc = new Y.Doc();
  ydoc.clientID = SEED;
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  const update = Y.encodeStateAsUpdate(ydoc);
  ydoc.destroy();
  return { doc, update };
}

/** The block id of the textblock of `doc` that reads `text`. */
function textblockId(doc: Node, text: string): string {
  let found: string | undefined;
  doc.descendants((node) => {
    if (found === undefined && node.isTextblock && node.textContent === text) {
      found = node.attrs.blockId;
    }
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no textblock reads ${text}`);
  return found;
}

/** The block id of the list item whose first textblock reads `text`. */
function itemId(doc: Node, text: string): string {
  let found: string | undefined;
  doc.descendants((node) => {
    if (
      found === undefined &&
      node.type.name === "list_item" &&
      node.firstChild?.textContent === text
    ) {
      found = node.attrs.blockId;
    }
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no list item reads ${text}`);
  return found;
}

/** The position in the textblock with `blockId` at content offset `offset`, its end by default. */
function positionIn(doc: Node, blockId: string, offset?: number): number {
  let found = -1;
  doc.descendants((node, pos) => {
    if (found < 0 && node.isTextblock && node.attrs.blockId === blockId) {
      found = pos + 1 + (offset ?? node.content.size);
    }
    return found < 0;
  });
  if (found < 0) throw new Error(`no textblock holds ${blockId}`);
  return found;
}

function caretIn(state: EditorState, blockId: string, offset?: number): EditorState {
  const selection = TextSelection.create(state.doc, positionIn(state.doc, blockId, offset));
  return state.apply(state.tr.setSelection(selection));
}

type Change = (state: EditorState) => Node;

const typing =
  (blockId: string, text: string, offset?: number): Change =>
  (state) =>
    state.tr.insertText(text, positionIn(state.doc, blockId, offset)).doc;

function commandIn(command: () => Command, blockId: string): Change {
  return (state) => {
    let doc: Node | undefined;
    command()(caretIn(state, blockId), (tr) => {
      doc = tr.doc;
    });
    if (doc === undefined) throw new Error(`the command did not apply in ${blockId}`);
    return doc;
  };
}

const tab = (blockId: string) => commandIn(() => sinkListItem(schema.nodes.list_item), blockId);
const shiftTab = (blockId: string) =>
  commandIn(() => liftListItem(schema.nodes.list_item), blockId);

/** The header-row delete of the table menu, with the caret in the header cell `headerCellId`. */
const promote =
  (headerCellId: string): Change =>
  (state) => {
    const ctx = new Ctx(new Container(), new Clock()).inject(schemaCtx, schema);
    const tr = tableItemTransaction(ctx, caretIn(state, headerCellId), "delete-row");
    if (tr === undefined) throw new Error("the header row cannot be deleted");
    return tr.doc;
  };

/** Deletes the list item whose first textblock holds `blockId`, as a reader's delete does. */
const deleteItem =
  (blockId: string): Change =>
  (state) => {
    let range: { from: number; to: number } | undefined;
    state.doc.descendants((node, pos) => {
      if (
        range === undefined &&
        node.type.name === "list_item" &&
        node.firstChild?.attrs.blockId === blockId
      ) {
        range = { from: pos, to: pos + node.nodeSize };
      }
      return range === undefined;
    });
    if (range === undefined) throw new Error(`no list item holds ${blockId}`);
    return state.tr.delete(range.from, range.to).doc;
  };

class Writer {
  readonly doc = new Y.Doc();
  private sent: Uint8Array[] = [];

  constructor(client: number, { update }: Seed) {
    this.doc.clientID = client;
    Y.applyUpdate(this.doc, update, RELAY);
    this.doc.on("update", (bytes: Uint8Array, origin: unknown) => {
      if (origin !== RELAY) this.sent.push(bytes);
    });
  }

  /**
   * Writes `change` of the document as the binding writes a ProseMirror transaction, after the
   * block-id plugin has given a block a command made without one (a Tab's new list) its id.
   */
  write(change: Change): this {
    const fragment = this.doc.getXmlFragment("prosemirror");
    const { doc, meta } = initProseMirrorDoc(fragment, schema);
    const next = withBlockIds(change(EditorState.create({ doc, schema })));
    this.doc.transact(() => updateYFragment(this.doc, fragment, next, meta), ySyncPluginKey);
    return this;
  }

  /** The updates this writer wrote since the last call. */
  flush(): Uint8Array[] {
    const sent = this.sent;
    this.sent = [];
    return sent;
  }

  /** Applies each update as a frame of its own, as one process relays a sender's frames. */
  receive(updates: readonly Uint8Array[]): this {
    for (const update of updates) Y.applyUpdate(this.doc, update, RELAY);
    return this;
  }

  /** Applies `updates` as one frame: a catch-up batch, which merges the rows a room had not read. */
  receiveMerged(updates: readonly Uint8Array[]): this {
    Y.applyUpdate(this.doc, Y.mergeUpdates([...updates]), RELAY);
    return this;
  }
}

/** What a room's own `update` events write while it applies `update` in one transaction. */
function reencode(room: Writer, update: Uint8Array): Uint8Array[] {
  const written: Uint8Array[] = [];
  const keep = (bytes: Uint8Array): void => {
    written.push(bytes);
  };
  room.doc.on("update", keep);
  try {
    Y.applyUpdate(room.doc, update, RELAY);
  } finally {
    room.doc.off("update", keep);
  }
  return written;
}

/** What a room's SyncStep2 hands `page` on a reconnect: everything the room holds it lacks. */
function syncStep2(room: Writer, page: Writer): Uint8Array {
  return Y.encodeStateAsUpdate(room.doc, Y.encodeStateVector(page.doc));
}

// ---------------------------------------------------------------------------------------------
// Real editors in a room of ./two-editors.ts.

const TABLE = "Peer\n\n| H1 | H2 |\n| --- | --- |\n| **A1** | A2 |\n| B1 | B2 |";
const TAB_LIST = "- KFIRST\n- **KTAR**GET\n- KLAST\n";
const SHIFT_TAB_LIST = "- KFIRST\n  - **KTAR**GET\n- KLAST\n";

/** The position where the text node of `view` reading `text` starts. */
function textNode(view: EditorView, text: string): number {
  let found = -1;
  view.state.doc.descendants((node, pos) => {
    if (found < 0 && node.isText && node.text === text) found = pos;
    return found < 0;
  });
  if (found < 0) throw new Error(`no text node reads ${text}`);
  return found;
}

function caretAt(view: EditorView, pos: number): void {
  view.dom.focus();
  placeCaret(view, pos);
}

/** How the page types, and into which textblock (by its seeded text). */
interface Typist {
  readonly name: string;
  readonly unit: string;
  type(view: EditorView): void;
}

function typists(unit: string, strongRun: string, plainRun: string): Typist[] {
  const atEnd = (view: EditorView) => caretAt(view, textNode(view, plainRun) + plainRun.length);
  return [
    {
      name: `inside the strong run of **${strongRun}**, as one frame`,
      type(view) {
        caretAt(view, textNode(view, strongRun) + 1);
        typeText(view, "KEPT");
      },
      unit,
    },
    {
      name: "one frame per letter",
      type(view) {
        atEnd(view);
        for (const letter of "KEPT") typeText(view, letter);
      },
      unit,
    },
    {
      name: "with strong switched on",
      type(view) {
        atEnd(view);
        view.dispatch(view.state.tr.addStoredMark(view.state.schema.marks.strong.create()));
        typeText(view, "KEPT");
      },
      unit,
    },
    {
      name: "with an astral character and a hard break",
      type(view) {
        atEnd(view);
        typeText(view, "x😀");
        view.dispatch(
          view.state.tr.replaceSelectionWith(view.state.schema.nodes.hardbreak.create())
        );
        typeText(view, "y");
      },
      unit,
    },
  ];
}

const TABLE_TYPISTS = [
  ...typists("A1", "A1", "A2").slice(0, 1),
  ...typists("A2", "A1", "A2").slice(1),
];
const LIST_TYPISTS = typists("KTARGET", "KTAR", "GET");

/**
 * When the replacing edit happens: before the page types, after it while the page's typing is
 * still held, or after the room has taken the page's typing (an API write, which reads no page).
 */
type Order = "the edit first" | "the typing first" | "the typing reaches the room first";

interface RoomCarry {
  /** The page's textblock just before the replacement reached it. */
  readonly before: Piece[];
  /** Its target as the replacement left it, as at `main`. */
  readonly atMain: Piece[];
  /** Its target with the plan written. */
  readonly after: Piece[];
}

/**
 * Bob types as `typist` says while `replacement` (made from the room once it is synced) replaces
 * his textblock, in `order`, the frames relayed as `relay` says. Answers what Bob had, what the
 * replacement left, and what the plan of Bob's page makes of it.
 */
async function carryInRoom(
  markdown: string,
  typist: Typist,
  replacement: (room: Room) => () => void,
  order: Order,
  relay: "room" | "sender"
): Promise<RoomCarry> {
  let result: RoomCarry | undefined;
  await withTwoEditors(
    markdown,
    (room) => {
      room.sync();
      const watch = watchCarry(room.bobDoc);
      const unit = textblockId(room.bob.state.doc, typist.unit);
      const replace = replacement(room);
      if (order === "the edit first") replace();
      typist.type(room.bob);
      const before = contentOf(elementById(room.bobDoc, unit));
      if (order === "the typing reaches the room first") room.sync();
      if (order !== "the edit first") replace();
      room.sync();
      const planned = onlyPlan(watch);
      expect(planned.plan.units.map(({ targetBlockId }) => targetBlockId)).toEqual([unit]);
      result = {
        after: contentOf(elementById(carried(planned), unit)),
        atMain: contentOf(elementById(documentOf(planned.state), unit)),
        before,
      };
    },
    { relay }
  );
  if (result === undefined) throw new Error("the room did not run");
  return result;
}

function expectCarried({ before, atMain, after }: RoomCarry): void {
  expect(atMain).not.toEqual(before);
  expect(after).toEqual(before);
}

/** Alice's header-row delete from the table menu. */
const alicePromotes = (room: Room) => () => {
  placeInCell(room.alice, 0, 0);
  expect(runTableAction(room.alice, tableContext(room.alice), "delete-row")).toBe(true);
};

/** Alice presses `key` with the caret at the end of the item Bob types into. */
const alicePresses = (key: "Tab" | "Shift-Tab") => (room: Room) => () => {
  caretAt(room.alice, textNode(room.alice, "GET") + "GET".length);
  expect(pressKey(room.alice, key).defaultPrevented).toBe(true);
};

/**
 * An API write that retypes the first list into an ordered list whose items keep their block ids
 * and their paragraphs', the shape the server writes for a list-type replace, read from the room
 * as it stood before the page typed.
 */
const apiRetypes = (room: Room) => {
  const fragment = room.server.getXmlFragment("prosemirror");
  const stale = initProseMirrorDoc(fragment, schema).doc;
  return () => {
    const list = stale.child(0);
    const ordered = schema.nodes.ordered_list.create(
      { ...list.attrs, blockId: "a-new-list" },
      list.content
    );
    const retyped = stale.copy(stale.content.replaceChild(0, ordered));
    const { meta } = initProseMirrorDoc(fragment, schema);
    room.server.transact(
      () => updateYFragment(room.server, fragment, retyped, meta),
      ySyncPluginKey
    );
  };
};

// ---------------------------------------------------------------------------------------------
// The witness records.

const TYPED_HEADER = [
  {
    marks: { proofAuthored: { by: "human:bob", id: null }, strong: { marker: "*" } },
    text: "KEPT",
  },
  { marks: { strong: { marker: "*" } }, text: "A1" },
];
const TYPED_ITEM = [
  { marks: {}, text: "KTARGET" },
  { marks: { proofAuthored: { by: "human:bob", id: null } }, text: "KEPT" },
];

/**
 * Replays every page of `file` with the carry planned on each incoming frame. Answers, for the
 * typist page B, what its one plan makes of the textblock that held `unitText`, and checks that
 * every other page plans nothing.
 */
function replayRecord(file: string, unitText: string): { planned: Planned[]; unit: string } {
  const capture = readCapture(file);
  let typist: Planned[] = [];
  for (const page of Object.keys(capture.pages)) {
    let watch: Watch | undefined;
    const doc = replay(capture, page, (seeded) => {
      watch = watchCarry(seeded);
    });
    if (watch === undefined) throw new Error("the replay did not seed");
    expect(watch.mutated).toBe(false);
    if (page === "B") typist = watch.plans;
    else expect(watch.plans).toEqual([]);
    doc.destroy();
  }
  const seeded = new Y.Doc();
  Y.applyUpdate(seeded, bytes(capture.seed));
  const unit = textblockId(
    initProseMirrorDoc(seeded.getXmlFragment("prosemirror"), schema).doc,
    unitText
  );
  return { planned: typist, unit };
}

function expectRecordCarried(file: string, unitText: string, expected: Piece[]): void {
  const { planned, unit } = replayRecord(file, unitText);
  expect(planned).toHaveLength(1);
  expect(contentOf(elementById(documentOf(planned[0].state), unit))).not.toEqual(expected);
  expect(contentOf(elementById(carried(planned[0]), unit))).toEqual(expected);
}

const ORDERS = ["a-first", "b-first", "both-local"] as const;
const PROCESSES = ["1-process", "2-processes"] as const;

function records(kind: string, orders: readonly string[]): string[] {
  return orders.flatMap((order) =>
    PROCESSES.filter((processes) => !(order === "both-local" && processes === "1-process")).map(
      (processes) => `${kind}-${order}-${processes}.json`
    )
  );
}

// ---------------------------------------------------------------------------------------------

describe("plans the carry of a promoted body row", () => {
  for (const file of [
    ...records("T-menu-delete-type", ORDERS),
    ...records("T-api-delete-row", ["api-while-held", "page-before-api"]),
  ]) {
    test(`from the record ${file}`, () => {
      expectRecordCarried(file, "A1", TYPED_HEADER);
    });
  }

  for (const relay of ["sender", "room"] as const) {
    for (const order of ["the typing first", "the edit first"] as const) {
      test(`${TABLE_TYPISTS[1].name}, ${order}, through the ${relay} relay`, async () => {
        expectCarried(await carryInRoom(TABLE, TABLE_TYPISTS[1], alicePromotes, order, relay));
      });
    }
  }

  for (const typist of [TABLE_TYPISTS[0], TABLE_TYPISTS[2], TABLE_TYPISTS[3]]) {
    test(`${typist.name}, through the room relay`, async () => {
      const carry = await carryInRoom(TABLE, typist, alicePromotes, "the typing first", "room");
      expectCarried(carry);
    });
  }

  test("the planned runs give each character its marks", async () => {
    // The editor marks what a reader types as theirs (`proofAuthored`), beside the strong mark.
    const strong = { strong: { marker: "*" } };
    const authored = { proofAuthored: { by: "human:bob", id: null } };
    const inside = await carryInRoom(
      TABLE,
      TABLE_TYPISTS[0],
      alicePromotes,
      "the typing first",
      "sender"
    );
    expect(inside.after).toEqual([
      { marks: strong, text: "A" },
      { marks: { ...strong, ...authored }, text: "KEPT" },
      { marks: strong, text: "1" },
    ]);
    const switched = await carryInRoom(
      TABLE,
      TABLE_TYPISTS[2],
      alicePromotes,
      "the typing first",
      "sender"
    );
    expect(switched.after).toEqual([
      { marks: {}, text: "A2" },
      { marks: { ...strong, ...authored }, text: "KEPT" },
    ]);
    const astral = await carryInRoom(
      TABLE,
      TABLE_TYPISTS[3],
      alicePromotes,
      "the typing first",
      "sender"
    );
    expect(astral.after).toEqual([
      { marks: {}, text: "A2" },
      { marks: authored, text: "x😀" },
      { node: "hardbreak" },
      { marks: authored, text: "y" },
    ]);
  });
});

describe("plans the carry of an item Tab or Shift-Tab moved", () => {
  for (const file of [...records("K-tab", ORDERS), ...records("K-shift-tab", ORDERS)]) {
    test(`from the record ${file}`, () => {
      expectRecordCarried(file, "KTARGET", TYPED_ITEM);
    });
  }

  for (const [key, markdown] of [
    ["Tab", TAB_LIST],
    ["Shift-Tab", SHIFT_TAB_LIST],
  ] as const) {
    for (const relay of ["sender", "room"] as const) {
      for (const order of ["the typing first", "the edit first"] as const) {
        test(`${key}, ${LIST_TYPISTS[1].name}, ${order}, through the ${relay} relay`, async () => {
          expectCarried(
            await carryInRoom(markdown, LIST_TYPISTS[1], alicePresses(key), order, relay)
          );
        });
      }
    }
    for (const typist of [LIST_TYPISTS[0], LIST_TYPISTS[2], LIST_TYPISTS[3]]) {
      test(`${key}, ${typist.name}, through the room relay`, async () => {
        const carry = await carryInRoom(
          markdown,
          typist,
          alicePresses(key),
          "the typing first",
          "room"
        );
        expectCarried(carry);
      });
    }
  }
});

describe("plans the carry of an item of a retyped list", () => {
  for (const file of records("K-markdown-replace", ["api-while-held", "page-before-api"])) {
    test(`the record ${file}, whose new items have fresh ids, plans nothing`, () => {
      expect(replayRecord(file, "KTARGET").planned).toEqual([]);
      // The page's typing is lost, as at `main`: no live element holds its item's block id.
      const doc = replay(readCapture(file), "B");
      expect(JSON.stringify(doc.getXmlFragment("prosemirror").toJSON())).not.toContain("KEPT");
      doc.destroy();
    });
  }

  for (const relay of ["sender", "room"] as const) {
    for (const order of [
      "the typing first",
      "the edit first",
      "the typing reaches the room first",
    ] as const) {
      test(`the items keep their ids, ${order}, through the ${relay} relay`, async () => {
        expectCarried(await carryInRoom(TAB_LIST, LIST_TYPISTS[1], apiRetypes, order, relay));
      });
    }
  }

  for (const typist of [LIST_TYPISTS[0], LIST_TYPISTS[2], LIST_TYPISTS[3]]) {
    test(`the items keep their ids, ${typist.name}`, async () => {
      expectCarried(await carryInRoom(TAB_LIST, typist, apiRetypes, "the typing first", "room"));
    });
  }
});

describe("the boundary", () => {
  test("the replacing writer saw none, some and all of the page's characters", () => {
    for (const [seen, carriedText] of [
      [0, "Bxyz"],
      [1, "Bxyz"],
      [3, "Bxyz"],
    ] as const) {
      const list = seed("- A\n- B\n");
      const b = textblockId(list.doc, "B");
      const page = new Writer(PAGE, list);
      const watch = watchCarry(page.doc);
      const alice = new Writer(ALICE, list);
      for (const letter of "xyz") page.write(typing(b, letter));
      const typed = page.flush();
      alice.receive(typed.slice(0, seen)).write(tab(b));
      page.receive(alice.flush());
      expect(resultText(page, watch, b)).toBe(carriedText);
      expect(watch.plans.length).toBe(seen === 3 ? 0 : 1);
    }
  });

  test("a character the replacing writer saw and deleted before copying stays deleted", () => {
    const list = seed("- A\n- B\n");
    const b = textblockId(list.doc, "B");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    for (const letter of "xyz") page.write(typing(b, letter));
    alice.receive(page.flush());
    alice.write((state) => {
      const at = positionIn(state.doc, b, 2);
      return state.tr.delete(at, at + 1).doc;
    });
    alice.write(tab(b));
    page.receiveMerged(alice.flush());
    expect(watch.plans).toEqual([]);
    expect(resultText(page, watch, b)).toBe("Bxz");
  });

  test("a copy of another unit by the same writer raises the boundary at a lower clock, not at a higher one", () => {
    for (const [first, carriedText] of [
      ["S", "Q"],
      ["Q", "Qa"],
    ] as const) {
      const list = seed("- P\n- Q\n- R\n- S\n");
      const q = textblockId(list.doc, "Q");
      const s = textblockId(list.doc, "S");
      const page = new Writer(PAGE, list);
      const watch = watchCarry(page.doc);
      const alice = new Writer(ALICE, list);
      page.write(typing(q, "a")).write(typing(s, "b"));
      alice.receive(page.flush());
      alice.write((state) => {
        const at = positionIn(state.doc, q, 1);
        return state.tr.delete(at, at + 1).doc;
      });
      const order = first === "S" ? [s, q] : [q, s];
      for (const unit of order) alice.write(tab(unit));
      page.receiveMerged(alice.flush());
      expect(resultText(page, watch, q)).toBe(carriedText);
      expect(resultText(page, watch, s)).toBe("Sb");
    }
  });

  for (const delivery of ["one catch-up batch", "one SyncStep2"] as const) {
    test(`the v5 review's trace in ${delivery}: x is carried into U`, () => {
      const list = seed("- P\n- Q\n- R\n- S\n");
      const q = textblockId(list.doc, "Q");
      const s = textblockId(list.doc, "S");
      const page = new Writer(PAGE, list);
      const watch = watchCarry(page.doc);
      const alice = new Writer(ALICE, list);
      const room = new Writer(SERVER, list);
      page.write(typing(q, "x")).write(typing(s, "y"));
      const typed = page.flush();
      room.receive(typed);
      alice.write(tab(q));
      alice.receive(typed);
      alice.write(tab(s));
      const replaced = alice.flush();
      if (delivery === "one catch-up batch") {
        page.receive(reencode(room, Y.mergeUpdates(replaced)));
      } else {
        room.receive(replaced);
        page.receive([syncStep2(room, page)]);
      }
      expect(resultText(page, watch, q)).toBe("Qx");
      expect(resultText(page, watch, s)).toBe("Sy");
    });
  }

  test("a later unrelated item of the writer whose origin names a page's character does not raise U's boundary", () => {
    const doc = seed("- P\n- Q\n\nZ");
    const q = textblockId(doc.doc, "Q");
    const z = textblockId(doc.doc, "Z");
    const page = new Writer(PAGE, doc);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, doc);
    page.write(typing(q, "x")).write(typing(z, "w"));
    const typed = page.flush();
    alice.write(tab(q));
    alice.receive(typed).write(typing(z, "v"));
    page.receiveMerged(alice.flush());
    expect(resultText(page, watch, q)).toBe("Qx");
  });

  test("a character of T that the writer's promotion kept is no evidence", () => {
    // The page types x, then y at the start of the body cell; the writer saw both, deleted x and
    // promoted, keeping the header's own y as the prefix of its diff: x comes back.
    const table = seed("Peer\n\n| H1 | yH |\n| --- | --- |\n| A1 | B |\n| C1 | C2 |");
    const header = textblockId(table.doc, "H1");
    const cell = textblockId(table.doc, "B");
    const page = new Writer(PAGE, table);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, table);
    page.write(typing(cell, "x")).write(typing(cell, "y", 0));
    alice.receive(page.flush());
    alice.write((state) => {
      const at = positionIn(state.doc, cell, 2);
      return state.tr.delete(at, at + 1).doc;
    });
    alice.write(promote(header));
    page.receiveMerged(alice.flush());
    expect(resultText(page, watch, cell)).toBe("yBx");
  });

  test("a boundary for each of the page's clients", () => {
    const list = seed("- A\n- B\n\nZ");
    const b = textblockId(list.doc, "B");
    const z = textblockId(list.doc, "Z");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(z, "x".repeat(100))).write(typing(b, "q"));
    expect(Y.getState(page.doc.store, PAGE)).toBe(101);
    alice.receive(page.flush());
    // Yjs gives an open document a new client when it takes its own for another's.
    page.doc.clientID = LATER_PAGE;
    watch.own.add(LATER_PAGE);
    page.write(typing(b, "r"));
    expect(Y.getState(page.doc.store, LATER_PAGE)).toBe(1);
    page.flush();
    alice.write(tab(b));
    page.receive(alice.flush());
    expect(resultText(page, watch, b)).toBe("Bqr");
  });
});

describe("the cases the rules decide wrongly", () => {
  test("case 1: a third writer's duplicate character", () => {
    const list = seed("- A\n- B\n");
    const b = textblockId(list.doc, "B");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    page.write(typing(b, "y"));
    carol.write(typing(b, "y"));
    page.receive(carol.flush());
    alice.receive(page.flush()).write(tab(b));
    page.receive(alice.flush());
    expect(resultText(page, watch, b)).toBe("Byy");
  });

  test("case 2: a delete by the writer merged with its replacement comes back", () => {
    const list = seed("- A\n- B\n");
    const b = textblockId(list.doc, "B");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(b, "x"));
    alice.receive(page.flush());
    alice.write((state) => {
      const at = positionIn(state.doc, b, 1);
      return state.tr.delete(at, at + 1).doc;
    });
    alice.write(tab(b));
    page.receiveMerged(alice.flush());
    expect(resultText(page, watch, b)).toBe("Bx");
  });

  test("case 2: the v7 review's xy, with a y the promotion kept", () => {
    const table = seed("Peer\n\n| H1 | Hy |\n| --- | --- |\n| A1 | A |\n| C1 | C2 |");
    const header = textblockId(table.doc, "H1");
    const cell = textblockId(table.doc, "A");
    const page = new Writer(PAGE, table);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, table);
    page.write(typing(cell, "x")).write(typing(cell, "y"));
    alice.receive(page.flush());
    alice.write((state) => {
      const at = positionIn(state.doc, cell, 1);
      return state.tr.delete(at, at + 1).doc;
    });
    alice.write(promote(header));
    page.receiveMerged(alice.flush());
    expect(resultText(page, watch, cell)).toBe("Axy");
  });

  test("case 3: the aa duplicate from repeated characters", () => {
    const list = seed("- A\n- B\n\nZ");
    const b = textblockId(list.doc, "B");
    const z = textblockId(list.doc, "Z");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(z, "0123456789")).write(typing(b, "a")).write(typing(b, "a"));
    alice.receive(page.flush());
    // The writer deletes the first a, at clock 10, by its item: a diff of the editor's document
    // would delete the second of two equal characters.
    alice.doc.transact(() => {
      const text = elementById(alice.doc, b).get(0);
      if (!(text instanceof Y.XmlText)) throw new Error("B holds no text");
      text.delete(1, 1);
    });
    alice.write(tab(b));
    page.receiveMerged(alice.flush());
    expect(resultText(page, watch, b)).toBe("Baa");
  });

  test("case 4: the writer's T typed after its copy, in one frame with it, loses the whole KEPT", () => {
    const list = seed("- A\n- B\n\nZ");
    const b = textblockId(list.doc, "B");
    const z = textblockId(list.doc, "Z");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(z, "0123456789")).write(typing(b, "KEPT"));
    alice.write(tab(b)).write(typing(b, "T"));
    page.receiveMerged(alice.flush());
    expect(watch.plans).toEqual([]);
    expect(resultText(page, watch, b)).toBe("BT");
  });

  test("case 4: the writer's copy holds a character equal to a later one of the page, ahead of an earlier unique one", () => {
    const list = seed("- A\n- B\n");
    const b = textblockId(list.doc, "B");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(b, "q")).write(typing(b, "z", 1));
    alice.write(typing(b, "z")).write(tab(b));
    page.receiveMerged(alice.flush());
    expect(watch.plans).toEqual([]);
    expect(resultText(page, watch, b)).toBe("Bz");
  });

  test("case 4: the writer's character matched to another client's raises the boundary through a later replacement", () => {
    for (const typesAfter of [true, false]) {
      const list = seed("- P\n- Q\n- R\n- S\n");
      const q = textblockId(list.doc, "Q");
      const s = textblockId(list.doc, "S");
      const page = new Writer(PAGE, list);
      const watch = watchCarry(page.doc);
      const alice = new Writer(ALICE, list);
      const carol = new Writer(CAROL, list);
      carol.write(typing(q, "m"));
      const third = carol.flush();
      page.receive(third);
      page.write(typing(q, "x")).write(typing(s, "y"));
      alice.write(tab(q));
      // The page's x names Carol's m as its origin, so Alice takes m too: the deleted Q holds both.
      alice.receive(third).receive(page.flush());
      alice.write(tab(s));
      // Alice's m, typed after both copies, matches Carol's: the copy's clock rises past S's copy,
      // whose y then bounds the page's x. Without it, x is carried as in the v5 review's trace.
      if (typesAfter) alice.write(typing(q, "m"));
      page.receiveMerged(alice.flush());
      expect(watch.plans).toHaveLength(typesAfter ? 0 : 1);
      expect(resultText(page, watch, q)).toBe(typesAfter ? "Qm" : "Qx");
      expect(resultText(page, watch, s)).toBe("Sy");
    }
  });

  test("case 5: an own character matched to a character the promotion kept is not carried", () => {
    const table = seed("Peer\n\n| H1 | Hy |\n| --- | --- |\n| A1 | A |\n| C1 | C2 |");
    const header = textblockId(table.doc, "H1");
    const cell = textblockId(table.doc, "A");
    const page = new Writer(PAGE, table);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, table);
    page.write(typing(cell, "y"));
    alice.receive(page.flush()).write(promote(header));
    page.receive(alice.flush());
    expect(watch.plans).toEqual([]);
    expect(resultText(page, watch, cell)).toBe("Ay");
  });

  test("case 5: an own character matched to another writer's is not carried, and is lost", () => {
    const list = seed("- A\n- B\n");
    const b = textblockId(list.doc, "B");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    page.write(typing(b, "y"));
    page.flush();
    alice.write(tab(b));
    const tabbed = alice.flush();
    carol.receive(tabbed).write(typing(b, "y"));
    page.receiveMerged([...tabbed, ...carol.flush()]);
    expect(watch.plans).toEqual([]);
    expect(resultText(page, watch, b)).toBe("By");
  });
});

describe("a copy deleted in the same frame", () => {
  for (const sent of ["with its content", "as a collected tombstone"] as const) {
    test(`sent ${sent}: the page's character the copy held stays deleted`, () => {
      const list = seed("- A\n- B\n");
      const b = textblockId(list.doc, "B");
      const page = new Writer(PAGE, list);
      const watch = watchCarry(page.doc);
      const alice = new Writer(ALICE, list);
      const room = new Writer(SERVER, list);
      page.write(typing(b, "x"));
      const typed = page.flush();
      alice.receive(typed);
      room.receive(typed);
      alice.write(tab(b));
      alice.write((state) => {
        const at = positionIn(state.doc, b, 1);
        return state.tr.delete(at, at + 1).doc;
      });
      const merged = Y.mergeUpdates(alice.flush());
      const frames = sent === "with its content" ? [merged] : reencode(room, merged);
      const tombstones = frames.flatMap((frame) =>
        Y.decodeUpdate(frame).structs.filter(
          (struct) => struct instanceof Y.Item && struct.content instanceof Y.ContentDeleted
        )
      );
      expect(tombstones.length > 0).toBe(sent === "as a collected tombstone");
      page.receive(frames);
      expect(watch.plans).toEqual([]);
      expect(resultText(page, watch, b)).toBe("B");
    });
  }
});

describe("attributes", () => {
  for (const seen of [false, true]) {
    test(`the page's checked toggle on the moved item, ${seen ? "seen" : "unseen"} by the writer`, () => {
      const list = seed("- [ ] A\n- [ ] B\n");
      const item = itemId(list.doc, "B");
      const page = new Writer(PAGE, list);
      const watch = watchCarry(page.doc);
      const alice = new Writer(ALICE, list);
      page.write((state) => {
        let at = -1;
        state.doc.descendants((node, pos) => {
          if (node.attrs.blockId === item) at = pos;
          return at < 0;
        });
        return state.tr.setNodeAttribute(at, "checked", true).doc;
      });
      const toggled = page.flush();
      if (seen) alice.receive(toggled);
      alice.write(tab(textblockId(list.doc, "B")));
      page.receive(alice.flush());
      const checked = (doc: Y.Doc): unknown => elementById(doc, item).getAttributes().checked;
      if (seen) {
        expect(watch.plans).toEqual([]);
        expect(checked(page.doc)).toBe(true);
        return;
      }
      const planned = onlyPlan(watch);
      expect(planned.plan.attributes).toEqual([{ blockId: item, key: "checked", value: true }]);
      expect(planned.plan.units).toEqual([]);
      expect(checked(documentOf(planned.state))).toBe(false);
      expect(checked(carried(planned))).toBe(true);
    });
  }
});

describe("a block the page added inside a moved item", () => {
  for (const seen of [false, true]) {
    test(`${seen ? "seen" : "unseen"} by the writer`, () => {
      const list = seed("- A\n- B\n");
      const b = textblockId(list.doc, "B");
      const item = itemId(list.doc, "B");
      const page = new Writer(PAGE, list);
      const watch = watchCarry(page.doc);
      const alice = new Writer(ALICE, list);
      page.write((state) => {
        const paragraph = schema.nodes.paragraph.create(
          { blockId: "the-page-s-block" },
          schema.text("New", [schema.marks.strong.create()])
        );
        return state.tr.insert(positionIn(state.doc, b) + 1, paragraph).doc;
      });
      const added = page.flush();
      if (seen) alice.receive(added);
      alice.write(tab(b));
      page.receive(alice.flush());
      if (seen) {
        expect(watch.plans).toEqual([]);
        return;
      }
      const planned = onlyPlan(watch);
      expect(planned.plan.blocks).toEqual([
        {
          index: 1,
          nodes: [
            {
              attributes: { blockId: "the-page-s-block" },
              children: [{ kind: "text", marks: { strong: { marker: "*" } }, text: "New" }],
              kind: "element",
              nodeName: "paragraph",
            },
          ],
          parentBlockId: item,
        },
      ]);
      const children = elementById(carried(planned), item).toArray();
      expect(
        children.map((child) => (child instanceof Y.XmlElement ? textOf(child) : "?"))
      ).toEqual(["B", "New"]);
    });
  }
});

/**
 * The page types into the top-level paragraph Alpha, and an API write unseen by it moves Alpha
 * to the end of the document. The API's diff deletes the element that held the page's typing and
 * writes its block id onto another top-level element: a replacement, outside any list item or
 * row. Answers the page's plans.
 */
function topLevelMove(): Planned[] {
  const doc = seed("Alpha\n\n- L\n\nGamma");
  const alpha = textblockId(doc.doc, "Alpha");
  const page = new Writer(PAGE, doc);
  const watch = watchCarry(page.doc);
  const api = new Writer(API, doc);
  page.write(typing(alpha, "x"));
  page.flush();
  api.write((state) => {
    const [first, list, last] = [0, 1, 2].map((index) => state.doc.child(index));
    return state.doc.copy(
      state.doc.content.replaceChild(0, list).replaceChild(1, last).replaceChild(2, first)
    );
  });
  const typed = elementById(page.doc, alpha);
  resetCarryWork();
  page.receive(api.flush());
  expect(typed._item?.deleted).toBe(true);
  expect(textOf(elementById(page.doc, alpha))).toBe("Alpha");
  expect(carryWork.passed).toBe(1);
  expect(watch.mutated).toBe(false);
  return watch.plans;
}

describe("scope", () => {
  test("a top-level paragraph moved by the API plans nothing", () => {
    expect(topLevelMove()).toEqual([]);
  });

  test("a deleted element with no live twin plans nothing", () => {
    const list = seed("- A\n- B\n- C\n");
    const b = textblockId(list.doc, "B");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(b, "x"));
    page.flush();
    alice.write(deleteItem(b));
    resetCarryWork();
    page.receive(alice.flush());
    expect(carryWork.passed).toBe(1);
    expect(watch.plans).toEqual([]);
  });
});

describe("no work for an ordinary transaction", () => {
  /** A page that plans each remote transaction with `log`, and the transactions it planned. */
  function ordinaryPage(list: Seed, log: DeletionLog = NO_LOG) {
    const page = new Writer(PAGE, list);
    const plans: (CarryPlan | undefined)[] = [];
    page.doc.on("afterTransaction", (transaction: Y.Transaction) => {
      if (!transaction.local) plans.push(planCarry(transaction, new Set([PAGE]), log, NO_PENDING));
    });
    return { page, plans };
  }

  test("a remote transaction whose delete set holds no own client returns before walking any item", () => {
    const list = seed("- A\n- B\n- C\n");
    const a = textblockId(list.doc, "A");
    const c = textblockId(list.doc, "C");
    const { page, plans } = ordinaryPage(list);
    const alice = new Writer(ALICE, list);
    page.write(typing(a, "x"));
    alice.receive(page.flush());
    alice.write(typing(c, "y"));
    alice.write((state) => {
      const at = positionIn(state.doc, c, 0);
      return state.tr.delete(at, at + 1).doc;
    });
    alice.write(tab(c));
    resetCarryWork();
    page.receive(alice.flush());
    expect(plans).toEqual([undefined, undefined, undefined]);
    expect(carryWork).toEqual({ alignments: 0, passed: 0, scanned: 0, walked: 0 });
  });

  test("a remote delete of the page's own character walks the items", () => {
    const list = seed("- A\n- B\n");
    const a = textblockId(list.doc, "A");
    const { page, plans } = ordinaryPage(list);
    const alice = new Writer(ALICE, list);
    page.write(typing(a, "x"));
    alice.receive(page.flush());
    alice.write((state) => {
      const at = positionIn(state.doc, a, 1);
      return state.tr.delete(at, at + 1).doc;
    });
    resetCarryWork();
    page.receive(alice.flush());
    expect(plans).toEqual([undefined]);
    expect(carryWork.passed).toBe(1);
    expect(carryWork.walked).toBeGreaterThan(0);
  });

  test("a logged block id or a logged unit holds the transaction back from the fast path", () => {
    const list = seed("- A\n- B\n- C\n");
    const a = textblockId(list.doc, "A");
    const b = textblockId(list.doc, "B");
    const c = textblockId(list.doc, "C");
    let unit: ItemId = { client: 0, clock: 0 };
    const log: DeletionLog = {
      ...NO_LOG,
      hasBlockId: (id) => id === b,
      size: 1,
      units: () => [unit],
    };
    const { page } = ordinaryPage(list, log);
    const paragraph = elementById(page.doc, c)._item;
    if (paragraph === null) throw new Error("C has no item");
    unit = { client: paragraph.id.client, clock: paragraph.id.clock };
    const alice = new Writer(ALICE, list);
    const passes = (write: () => void): number => {
      resetCarryWork();
      write();
      page.receive(alice.flush());
      return carryWork.passed;
    };
    // A transaction that touches nothing the log holds returns early, though it scans.
    expect(passes(() => alice.write(typing(a, "y")))).toBe(0);
    expect(carryWork.walked).toBe(0);
    // One that gives new elements a logged block id, one that writes it onto an existing
    // element, and one whose delete set names a logged unit do not.
    expect(passes(() => alice.write(tab(b)))).toBe(1);
    expect(
      passes(() =>
        alice.doc.transact(() => {
          elementById(alice.doc, a).setAttribute("blockId", b);
        })
      )
    ).toBe(1);
    expect(passes(() => alice.write(deleteItem(c)))).toBe(1);
  });
});

describe("two writers replace one element", () => {
  /**
   * Alice and Carol each make their edit unseen by the other, and every writer then takes the
   * other's frames; Bob, the page, typed nothing. No page plans anything, so no page deletes
   * another's copy or a row, and all three read what `main` reads.
   */
  function race(markdown: string, edits: (list: Seed) => [Change, Change]): Writer {
    const list = seed(markdown);
    const [alice, carol] = edits(list);
    const writers = [ALICE, CAROL, PAGE].map((client) => new Writer(client, list));
    const watches = writers.map((writer) => watchCarry(writer.doc));
    writers[0].write(alice);
    writers[1].write(carol);
    const sent = writers.map((writer) => writer.flush());
    for (const [index, writer] of writers.entries()) {
      for (const [from, updates] of sent.entries()) if (from !== index) writer.receive(updates);
    }
    for (const watch of watches) {
      expect(watch.mutated).toBe(false);
      expect(watch.plans).toEqual([]);
    }
    const trees = writers.map((writer) => writer.doc.getXmlFragment("prosemirror").toJSON());
    expect(new Set(trees).size).toBe(1);
    return writers[2];
  }

  /** How many live elements of `doc` hold `blockId`. */
  function holders(doc: Y.Doc, blockId: string): number {
    const count = (parent: Y.XmlFragment): number =>
      parent
        .toArray()
        .reduce(
          (sum, child) =>
            child instanceof Y.XmlElement
              ? sum + (child.getAttribute("blockId") === blockId ? 1 : 0) + count(child)
              : sum,
          0
        );
    return count(doc.getXmlFragment("prosemirror"));
  }

  test("two Tabs of one item keep both copies", () => {
    let b = "";
    const page = race("- A\n- B\n", (list) => {
      b = textblockId(list.doc, "B");
      return [tab(b), tab(b)];
    });
    expect(holders(page.doc, b)).toBe(2);
  });

  test("a Tab beside a Shift-Tab of its parent", () => {
    let x = "";
    const page = race("- A\n  - P\n    - W\n    - X\n", (list) => {
      x = textblockId(list.doc, "X");
      return [tab(x), shiftTab(textblockId(list.doc, "P"))];
    });
    expect(holders(page.doc, x)).toBeGreaterThan(0);
  });

  for (const file of records("T-two-header-deletes", ORDERS)) {
    test(`the record ${file} plans nothing on either page`, () => {
      expect(replayRecord(file, "A1").planned).toEqual([]);
    });
  }

  test("two header deletes on a table of four rows delete no further row", () => {
    const page = race(
      "Peer\n\n| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n| C1 | C2 |",
      (list) => [promote(textblockId(list.doc, "H1")), promote(textblockId(list.doc, "H1"))]
    );
    const table = page.doc.getXmlFragment("prosemirror").get(1);
    if (!(table instanceof Y.XmlElement)) throw new Error("the table is gone");
    expect(
      table.toArray().map((row) => (row instanceof Y.XmlElement ? row.nodeName : "?"))
    ).toEqual(["table_header_row", "table_row", "table_row"]);
  });
});

describe("the edits that carry", () => {
  /**
   * The page types into `unitText`'s textblock while `client` replaces it unseen; at `main` the
   * page's typing is lost, and the plan carries it.
   */
  function carriesOnBareDocuments(
    markdown: string,
    unitText: string,
    client: number,
    edit: (list: Seed) => Change
  ): void {
    const list = seed(markdown);
    const unit = textblockId(list.doc, unitText);
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const writer = new Writer(client, list);
    page.write(typing(unit, "KEPT"));
    page.flush();
    writer.write(edit(list));
    page.receive(writer.flush());
    const planned = onlyPlan(watch);
    expect(textOf(elementById(documentOf(planned.state), unit))).toBe(unitText);
    expect(textOf(elementById(carried(planned), unit))).toBe(`${unitText}KEPT`);
  }

  test("a header promotion by a page", () => {
    carriesOnBareDocuments(TABLE, "A2", ALICE, (list) => promote(textblockId(list.doc, "H1")));
  });

  test("a header promotion by the API", () => {
    expectRecordCarried("T-api-delete-row-api-while-held-1-process.json", "A1", TYPED_HEADER);
  });

  test("Tab", () => {
    carriesOnBareDocuments("- A\n- B\n", "B", ALICE, (list) => tab(textblockId(list.doc, "B")));
  });

  test("Shift-Tab", () => {
    carriesOnBareDocuments("- A\n  - B\n", "B", ALICE, (list) =>
      shiftTab(textblockId(list.doc, "B"))
    );
  });

  test("an API move of an item to another list", () => {
    carriesOnBareDocuments("- A\n- B\n\nMid\n\n- C\n", "B", API, () => (state) => {
      const { doc } = state;
      const [from, , to] = [0, 1, 2].map((index) => doc.child(index));
      const moved = from.child(1);
      return doc.copy(
        doc.content
          .replaceChild(0, from.copy(Fragment.from(from.child(0))))
          .replaceChild(2, to.copy(to.content.addToEnd(moved)))
      );
    });
  });

  test("Milkdown's syncListOrderPlugin retyping a list", async () => {
    // A bullet list whose first item reads as ordered: the plugin's appended transaction makes it
    // an ordered list. The items already carry the labels it would write, since its own label
    // write takes positions inside the list for positions in the document.
    const retypes = (room: Room) => () => {
      const { alice } = room;
      const { tr } = alice.state;
      let pos = 1;
      alice.state.doc.child(0).forEach((item, _offset, index) => {
        tr.setNodeMarkup(pos, undefined, {
          ...item.attrs,
          label: `${index + 1}.`,
          listType: index === 0 ? "ordered" : item.attrs.listType,
        });
        pos += item.nodeSize;
      });
      alice.dispatch(tr);
      expect(alice.state.doc.child(0).type.name).toBe("ordered_list");
    };
    expectCarried(
      await carryInRoom(TAB_LIST, LIST_TYPISTS[1], retypes, "the typing first", "room")
    );
  });

  test("a page's setNodeMarkup retype (K-set-markup)", async () => {
    const retypes = (room: Room) => () => {
      const { alice } = room;
      const list = alice.state.doc.child(0);
      alice.dispatch(
        alice.state.tr.setNodeMarkup(0, alice.state.schema.nodes.ordered_list, list.attrs)
      );
      expect(alice.state.doc.child(0).type.name).toBe("ordered_list");
    };
    expectCarried(
      await carryInRoom(TAB_LIST, LIST_TYPISTS[1], retypes, "the typing first", "sender")
    );
  });

  test("the retype of R4", async () => {
    expectCarried(
      await carryInRoom(TAB_LIST, LIST_TYPISTS[1], apiRetypes, "the typing first", "sender")
    );
  });

  test("not a top-level paragraph moved by the API", () => {
    expect(topLevelMove()).toEqual([]);
  });
});
