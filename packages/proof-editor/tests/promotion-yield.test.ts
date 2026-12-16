/**
 * `PromotionYield` (src/promotion-yield.ts) on real Yjs documents: two concurrent header-row
 * deletes of one table keep one copy of each run they insert alike, and nothing else is deleted.
 *
 * The rows on bare documents write each edit through y-prosemirror's `updateYFragment` from the
 * ProseMirror command, as the binding does, a header-row delete from the table menu's own command
 * with the `promotion` marker on its Yjs transaction. They set each writer's client, and relay
 * each frame as its sender wrote it or as a room re-encodes it, the page's frames first or the
 * other writer's. The rows of the witness records replay the captured frames, and the rows in
 * ./two-editors.ts run the real editors, each of which records its own promotion from the marker
 * its header-row delete puts on the Yjs transaction the binding writes for it
 * (src/structural-carry-plugin.ts). A page of this release is a document with a yield built as
 * the structural carry builds one; a page of the previous release and the API are writers without
 * it.
 */

import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import { schemaCtx } from "@milkdown/kit/core";
import { Clock, Container, Ctx } from "@milkdown/kit/ctx";
import type { Node, Schema } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  prosemirrorToYXmlFragment,
  ySyncPluginKey,
  yXmlFragmentToProseMirrorRootNode,
} from "y-prosemirror";
import * as Y from "yjs";
import type { ItemRange } from "../src/item-ranges";
import { createHeadlessProof } from "../src/lib-headless";
import {
  addPromotionRange,
  PROMOTION_RECORD_BOUND,
  PROMOTION_YIELD_META,
  type PromotionRun,
  PromotionYield,
  type PromotionYieldOptions,
  promotionYieldWork,
  readPromotionRuns,
  resetPromotionYieldWork,
} from "../src/promotion-yield";
import { structuralCarryOf } from "../src/structural-carry-plugin";
import { runTableAction, tableItemTransaction } from "../src/table-commands";
import { applyInRoom, type Change, marksKey, writeAsBinding } from "./carry-documents";
import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import {
  bytes,
  type Capture,
  type RecordNode,
  readCapture,
  replay,
} from "./structural-carry-fixture";
import { placeInCell, tableContext } from "./table-actions";
import { type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

let schema: Schema;
let parse: (markdown: string) => Node;
let serialize: (doc: Node) => string;

beforeAll(async () => {
  const proof = await createHeadlessProof();
  schema = proof.schema;
  parse = (markdown) => proof.parseMarkdown(markdown);
  serialize = (doc) => proof.serializeMarkdown(doc);
});

const RELAY = "relay";
const SEED = 1;
const SERVER = 2;
/**
 * A writer's client when it is the lower one, and when it is the higher: every client of the
 * witness records lies between them.
 */
const LOW = 1_000;
const HIGH = 4_294_967_000;
/** The client of a third page, a typist or an observer. */
const THIRD = 5_000;

const STRONG = { strong: { marker: "*" } };
const TABLE = "Peer\n\n| H1 | H2 |\n| --- | --- |\n| **A1** | A2 |\n| B1 | B2 |";
const PLAIN_TABLE = "Peer\n\n| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |";
const HEADER_ROWS = ["table_header_row", "table_row"];

// ---------------------------------------------------------------------------------------------
// Reading a document.

interface Piece {
  readonly text: string;
  readonly marks: Record<string, unknown>;
}

/** A paragraph's text in runs of equal marks. */
function piecesOf(paragraph: Y.XmlElement): Piece[] {
  const pieces: Piece[] = [];
  for (const child of paragraph.toArray()) {
    if (!(child instanceof Y.XmlText)) throw new Error("a header paragraph holds an inline node");
    for (const op of child.toDelta() as {
      insert: string;
      attributes?: Record<string, unknown>;
    }[]) {
      const marks = op.attributes ?? {};
      const last = pieces.at(-1);
      if (last !== undefined && marksKey(last.marks) === marksKey(marks)) {
        pieces[pieces.length - 1] = { marks, text: last.text + op.insert };
      } else {
        pieces.push({ marks, text: op.insert });
      }
    }
  }
  return pieces;
}

/** The `index`th table of `doc`. */
function tableOf(doc: Y.Doc, index = 0): Y.XmlElement {
  const tables = doc
    .getXmlFragment("prosemirror")
    .toArray()
    .filter((child): child is Y.XmlElement => child instanceof Y.XmlElement)
    .filter((child) => child.nodeName === "table");
  const table = tables[index];
  if (table === undefined) throw new Error(`the document has no table ${index}`);
  return table;
}

function rowNames(doc: Y.Doc, table = 0): string[] {
  return tableOf(doc, table)
    .toArray()
    .map((row) => (row instanceof Y.XmlElement ? row.nodeName : "text"));
}

function cellPieces(doc: Y.Doc, row: number, column: number, table = 0): Piece[] {
  const cell = (tableOf(doc, table).get(row) as Y.XmlElement).get(column) as Y.XmlElement;
  return piecesOf(cell.get(0) as Y.XmlElement);
}

function cellText(doc: Y.Doc, row: number, column: number, table = 0): string {
  return cellPieces(doc, row, column, table)
    .map(({ text }) => text)
    .join("");
}

function headerTexts(doc: Y.Doc, table = 0): string[] {
  const header = tableOf(doc, table).get(0) as Y.XmlElement;
  return header.toArray().map((_, column) => cellText(doc, 0, column, table));
}

function markdownOf(doc: Y.Doc): string {
  return serialize(yXmlFragmentToProseMirrorRootNode(doc.getXmlFragment("prosemirror"), schema));
}

/** Whether the character `(client, clock)` of `doc` is live. */
function isLive(doc: Y.Doc, client: number, clock: number): boolean {
  if (clock >= Y.getState(doc.store, client)) return false;
  const struct = Y.getItem(doc.store, Y.createID(client, clock));
  return struct instanceof Y.Item && !struct.deleted;
}

/** Every character id of `ranges`, as `client:clock`, sorted. */
function idsOf(ranges: readonly ItemRange[]): string[] {
  const ids: string[] = [];
  for (const { id, length } of ranges) {
    for (let k = 0; k < length; k++) ids.push(`${id.client}:${id.clock + k}`);
  }
  return ids.sort();
}

function idsOfRuns(runs: readonly PromotionRun[]): string[] {
  return idsOf(
    runs.map(({ start, characters }) => ({
      id: { client: start.client, clock: start.clock },
      length: characters.length,
    }))
  );
}

function liveIds(doc: Y.Doc, ids: readonly string[]): string[] {
  return ids.filter((id) => {
    const [client, clock] = id.split(":").map(Number);
    return isLive(doc, client, clock);
  });
}

/** The header text `client` inserted at its clocks from `from` on, in runs. */
function ownRuns(doc: Y.Doc, client: number, from: number): PromotionRun[] {
  return readPromotionRuns(doc, { client, from, to: Y.getState(doc.store, client) });
}

/** A yield's write, as its document's `afterTransaction` read it. */
interface YieldWrite {
  readonly origin: unknown;
  readonly addToHistory: unknown;
  /** The ranges the meta `promotionYield` names. */
  readonly reported: string[];
  /** Every character id the transaction's delete set holds. */
  readonly deleted: string[];
  /** Whether everything the transaction deleted was text. */
  readonly textOnly: boolean;
}

function logYields(doc: Y.Doc): YieldWrite[] {
  const writes: YieldWrite[] = [];
  doc.on("afterTransaction", (transaction: Y.Transaction) => {
    const reported = transaction.meta.get(PROMOTION_YIELD_META) as ItemRange[] | undefined;
    if (reported === undefined) return;
    let textOnly = true;
    const deleted: ItemRange[] = [];
    transaction.deleteSet.clients.forEach((ranges, client) => {
      for (const { clock, len } of ranges) deleted.push({ id: { client, clock }, length: len });
    });
    Y.iterateDeletedStructs(transaction, transaction.deleteSet, (struct) => {
      if (!(struct instanceof Y.Item) || !(struct.content instanceof Y.ContentString)) {
        textOnly = false;
      }
    });
    writes.push({
      addToHistory: transaction.meta.get("addToHistory"),
      deleted: idsOf(deleted),
      origin: transaction.origin,
      reported: idsOf(reported),
      textOnly,
    });
  });
  return writes;
}

/** Every write of `writes` is a yield as the binding draws it, and together they deleted `ids`. */
function expectYielded(writes: readonly YieldWrite[], ids: readonly string[]): void {
  for (const write of writes) {
    expect(write.origin).toBe(ySyncPluginKey);
    expect(write.addToHistory).toBe(false);
    expect(write.textOnly).toBe(true);
    expect(write.reported).toEqual(write.deleted);
  }
  expect(writes.flatMap(({ deleted }) => deleted).sort()).toEqual([...ids].sort());
}

// ---------------------------------------------------------------------------------------------
// Writing a document as the binding does.

/** Where the content of the paragraph of cell (`row`, `column`) of table `table` starts. */
function cellStart(doc: Node, row: number, column: number, table = 0): number {
  let seen = 0;
  let found: { node: Node; pos: number } | undefined;
  doc.forEach((node, pos) => {
    if (found === undefined && node.type.name === "table" && seen++ === table)
      found = { node, pos };
  });
  if (found === undefined) throw new Error(`the document has no table ${table}`);
  let pos = found.pos + 1;
  for (let index = 0; index < row; index++) pos += found.node.child(index).nodeSize;
  const rowNode = found.node.child(row);
  pos += 1;
  for (let index = 0; index < column; index++) pos += rowNode.child(index).nodeSize;
  // Past the cell's and the paragraph's open tokens.
  return pos + 2;
}

/** The table menu's header-row delete, with the caret in the first header cell of `table`. */
const promotion =
  (table = 0): Change =>
  (state) => {
    const ctx = new Ctx(new Container(), new Clock()).inject(schemaCtx, schema);
    const caret = TextSelection.create(state.doc, cellStart(state.doc, 0, 0, table));
    const tr = tableItemTransaction(ctx, state.apply(state.tr.setSelection(caret)), "delete-row");
    if (tr === undefined) throw new Error("the header row cannot be deleted");
    return tr.doc;
  };

const typing =
  (row: number, column: number, offset: number, text: string): Change =>
  (state) =>
    state.tr.insertText(text, cellStart(state.doc, row, column) + offset).doc;

const deleting =
  (row: number, column: number, from: number, to: number): Change =>
  (state) => {
    const start = cellStart(state.doc, row, column);
    return state.tr.delete(start + from, start + to).doc;
  };

type Release = "previous" | "this";

/**
 * A promotion yield on `doc` as the structural carry builds one (./structural-carry-plugin.ts):
 * given the document's client ids, each transaction's added before the yield reads it.
 */
function promotionYieldOn(doc: Y.Doc, options?: PromotionYieldOptions): PromotionYield {
  const own = new Set([doc.clientID]);
  const promotions = new PromotionYield(doc, own, options);
  doc.on("afterTransaction", (transaction: Y.Transaction) => {
    own.add(doc.clientID);
    promotions.onTransaction(transaction);
  });
  return promotions;
}

/** A page, of this release or the previous one, or the API: one document and its held frames. */
class Writer {
  readonly doc = new Y.Doc();
  readonly promotions: PromotionYield | undefined;
  readonly yields: YieldWrite[];
  /** The header runs this writer's promotions inserted. */
  readonly runs: PromotionRun[] = [];
  /** Updates this writer wrote that the room has not taken. */
  outbox: Uint8Array[] = [];
  /** Updates the room holds for this writer. */
  inbox: Uint8Array[] = [];
  closed = false;
  /** How many format items Yjs's own cleanup deleted in this writer's document. */
  formatsCleaned = 0;

  constructor(
    readonly name: string,
    client: number,
    seed: Uint8Array,
    release: Release,
    options?: PromotionYieldOptions
  ) {
    this.doc.clientID = client;
    Y.applyUpdate(this.doc, seed, RELAY);
    this.doc.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== RELAY) this.outbox.push(update);
    });
    this.promotions = release === "this" ? promotionYieldOn(this.doc, options) : undefined;
    this.yields = logYields(this.doc);
    // Yjs's format cleanup is a local transaction of its own, with no origin (yjs `YText.js`,
    // `cleanupYTextAfterTransaction`).
    this.doc.on("afterTransaction", (transaction: Y.Transaction) => {
      if (!transaction.local || transaction.origin !== null) return;
      Y.iterateDeletedStructs(transaction, transaction.deleteSet, (struct) => {
        if (struct instanceof Y.Item && struct.content instanceof Y.ContentFormat) {
          this.formatsCleaned += 1;
        }
      });
    });
  }

  get client(): number {
    return this.doc.clientID;
  }

  /** The ids of the header text this writer's promotions inserted. */
  get runIds(): string[] {
    return idsOfRuns(this.runs);
  }

  /**
   * Writes `change` as the binding writes a ProseMirror transaction; a promotion's write carries
   * the marker the page's header-row delete puts on it, the range of the clocks it wrote.
   */
  write(change: Change, promotes = false): this {
    writeAsBinding(this.doc, schema, change, (transaction, diff) => {
      if (!promotes) {
        diff();
        return;
      }
      const { client, doc } = this;
      const range = { client, from: Y.getState(doc.store, client), to: 0 };
      addPromotionRange(transaction, range);
      diff();
      range.to = Y.getState(doc.store, client);
    });
    return this;
  }

  promote(table = 0): this {
    const from = Y.getState(this.doc.store, this.client);
    this.write(promotion(table), true);
    this.runs.push(...ownRuns(this.doc, this.client, from));
    return this;
  }

  /** One promotion of each table of `tables`, each its own write, as a reader makes them. */
  promoteEach(tables: readonly number[]): this {
    for (const table of tables) this.promote(table);
    return this;
  }
}

type Relay = "room" | "sender";
const RELAYS: readonly Relay[] = ["sender", "room"];

/**
 * A room that holds each writer's frames both ways: `send` has it take a writer's frames, and
 * hold, for every other open writer, the sender's own bytes (`"sender"`) or the bytes of the
 * room's own `update` event for that apply (`"room"`), whose delete set names every item the apply
 * deleted in the room. What the room writes of its own while it applies a frame, Yjs's format
 * cleanup, it holds for every open writer, the sender too, as ./two-editors.ts relays a write of
 * its server. `deliver` hands a writer what the room holds for it.
 */
class BareRoom {
  readonly server = new Y.Doc();
  readonly writers: Writer[] = [];

  constructor(
    readonly seed: Uint8Array,
    readonly relay: Relay
  ) {
    this.server.clientID = SERVER;
    Y.applyUpdate(this.server, seed, RELAY);
  }

  join(name: string, client: number, release: Release = "this", options?: PromotionYieldOptions) {
    const writer = new Writer(name, client, this.seed, release, options);
    this.writers.push(writer);
    return writer;
  }

  open(): Writer[] {
    return this.writers.filter(({ closed }) => !closed);
  }

  send(from: Writer): void {
    const updates = from.outbox;
    from.outbox = [];
    for (const update of updates) this.take(update, from);
  }

  /** The room takes an update no page sent, as an API write reaches it. */
  inject(update: Uint8Array): void {
    this.take(update, undefined);
  }

  private take(update: Uint8Array, from: Writer | undefined): void {
    const reencoded: Uint8Array[] = [];
    const own: Uint8Array[] = [];
    applyInRoom(this.server, update, RELAY, (bytes, origin) => {
      (origin === RELAY ? reencoded : own).push(bytes);
    });
    const relayed = this.relay === "room" ? reencoded : [update];
    for (const writer of this.open()) {
      if (writer !== from) writer.inbox.push(...relayed);
      writer.inbox.push(...own);
    }
  }

  /** Hands `to` what the room holds for it, one frame each. */
  deliver(to: Writer): void {
    const updates = to.inbox;
    to.inbox = [];
    for (const update of updates) Y.applyUpdate(to.doc, update, RELAY);
  }

  /** Hands `to` the room's SyncStep2: everything the room holds that `to` lacks, as one update. */
  reconnect(to: Writer): void {
    to.inbox = [];
    Y.applyUpdate(to.doc, Y.encodeStateAsUpdate(this.server, Y.encodeStateVector(to.doc)), RELAY);
  }

  /** Sends and delivers until no open writer holds a frame either way. */
  settle(): void {
    for (let busy = true; busy; ) {
      busy = false;
      for (const writer of this.open()) {
        if (writer.outbox.length > 0) {
          this.send(writer);
          busy = true;
        }
      }
      for (const writer of this.open()) {
        if (writer.inbox.length > 0) {
          this.deliver(writer);
          busy = true;
        }
      }
    }
  }

  /** The page closes: its yield stops and the room relays nothing more to it. */
  close(writer: Writer): void {
    writer.promotions?.destroy();
    writer.closed = true;
  }

  /** The documents of every open writer and the room's own. */
  docs(): Y.Doc[] {
    return [...this.open().map(({ doc }) => doc), this.server];
  }

  /** Every document reads the same tree, and every yield was a yield as the binding draws it. */
  expectConverged(): void {
    const trees = this.docs().map((doc) => doc.getXmlFragment("prosemirror").toJSON());
    expect(new Set(trees).size).toBe(1);
    for (const writer of this.writers) {
      for (const write of writer.yields) {
        expect(write.origin).toBe(ySyncPluginKey);
        expect(write.addToHistory).toBe(false);
        expect(write.textOnly).toBe(true);
      }
    }
  }

  destroy(): void {
    for (const writer of this.writers) writer.doc.destroy();
    this.server.destroy();
  }
}

function seedOf(markdown: string): Uint8Array {
  const ydoc = new Y.Doc();
  ydoc.clientID = SEED;
  prosemirrorToYXmlFragment(parse(markdown), ydoc.getXmlFragment("prosemirror"));
  const update = Y.encodeStateAsUpdate(ydoc);
  ydoc.destroy();
  return update;
}

/** The Markdown of `markdown` once it is a Yjs document and is read back from it. */
function markdownOfSeed(markdown: string): string {
  const ydoc = new Y.Doc();
  try {
    Y.applyUpdate(ydoc, seedOf(markdown));
    return markdownOf(ydoc);
  } finally {
    ydoc.destroy();
  }
}

function inRoom(seed: Uint8Array, relay: Relay, run: (room: BareRoom) => void): void {
  const room = new BareRoom(seed, relay);
  try {
    run(room);
  } finally {
    room.destroy();
  }
}

type Order = "the page's frames first" | "the other writer's frames first";
const ORDERS: readonly Order[] = ["the page's frames first", "the other writer's frames first"];

interface Case {
  readonly relay: Relay;
  readonly order: Order;
  readonly pageLower: boolean;
}

const CASES: readonly Case[] = RELAYS.flatMap((relay) =>
  ORDERS.flatMap((order) => [true, false].map((pageLower) => ({ order, pageLower, relay })))
);

function caseName({ relay, order, pageLower }: Case): string {
  return `${order}, the page the ${pageLower ? "lower" : "higher"} client, through the ${relay} relay`;
}

/** The page's client and the other writer's. */
function clientsOf({ pageLower }: Case): [number, number] {
  return pageLower ? [LOW, HIGH] : [HIGH, LOW];
}

/**
 * The page's and the other writer's held frames reach the room in `order`, the first writer's
 * reaching the second before the second's reach the first, and the room then settles.
 */
function exchange(room: BareRoom, page: Writer, other: Writer, order: Order): void {
  const [first, second] = order === "the page's frames first" ? [page, other] : [other, page];
  room.send(first);
  room.deliver(second);
  room.send(second);
  room.settle();
}

type Delivery = "as separate frames" | "as a room's encoding" | "as a SyncStep2";
const DELIVERIES: readonly Delivery[] = [
  "as separate frames",
  "as a room's encoding",
  "as a SyncStep2",
];

/**
 * The page's and the other writer's held frames reach the room in `order`, the page takes the
 * other's as `delivery` says, frame by frame or in the room's SyncStep2 once both reached it, and
 * the room then settles.
 */
function deliverAs(
  room: BareRoom,
  page: Writer,
  other: Writer,
  order: Order,
  delivery: Delivery
): void {
  if (delivery !== "as a SyncStep2") {
    exchange(room, page, other, order);
    return;
  }
  const [first, second] = order === "the page's frames first" ? [page, other] : [other, page];
  room.send(first);
  room.send(second);
  room.reconnect(page);
  room.settle();
}

/** A page of this release and another writer, in a room over `markdown` that `c` describes. */
function twoWriters(
  markdown: string,
  c: Case,
  run: (room: BareRoom, page: Writer, other: Writer) => void,
  otherRelease: Release = "this"
): void {
  const [pageClient, otherClient] = clientsOf(c);
  inRoom(seedOf(markdown), c.relay, (room) => {
    const page = room.join("page", pageClient);
    const other = room.join("other", otherClient, otherRelease);
    run(room, page, other);
  });
}

interface Race {
  readonly room: BareRoom;
  readonly page: Writer;
  readonly other: Writer;
  readonly lower: Writer;
  readonly higher: Writer;
}

function lowerAndHigher(page: Writer, other: Writer): [Writer, Writer] {
  return page.client < other.client ? [page, other] : [other, page];
}

/**
 * The page and the other writer each promote unseen by the other, the frames are relayed as `c`
 * says, every document reads the same, and `check` reads the result.
 */
function racePromotions(
  markdown: string,
  c: Case,
  check: (race: Race) => void,
  otherRelease: Release = "this"
): void {
  twoWriters(
    markdown,
    c,
    (room, page, other) => {
      page.promote();
      other.promote();
      exchange(room, page, other, c.order);
      room.expectConverged();
      const [lower, higher] = lowerAndHigher(page, other);
      check({ higher, lower, other, page, room });
    },
    otherRelease
  );
}

function promotionsOf(writer: Writer): PromotionYield {
  if (writer.promotions === undefined) throw new Error(`${writer.name} is not of this release`);
  return writer.promotions;
}

/** The ids of the text `client` wrote at its clocks from `from` on, live when this is called. */
function textIds(doc: Y.Doc, client: number, from: number): string[] {
  const ids: string[] = [];
  for (let clock = from; clock < Y.getState(doc.store, client); clock++) {
    const struct = Y.getItem(doc.store, Y.createID(client, clock));
    if (struct instanceof Y.Item && !struct.deleted && struct.content instanceof Y.ContentString) {
      ids.push(`${client}:${clock}`);
    }
  }
  return ids;
}

/** Writes `change` with `writer` and answers the ids of the text it typed. */
function typed(writer: Writer, change: Change): string[] {
  const from = Y.getState(writer.doc.store, writer.client);
  writer.write(change);
  return textIds(writer.doc, writer.client, from);
}

/** The ids of the live format items of the text of cell (`row`, `column`), sorted. */
function liveFormatIds(doc: Y.Doc, row: number, column: number): string[] {
  const cell = (tableOf(doc).get(row) as Y.XmlElement).get(column) as Y.XmlElement;
  const ids: string[] = [];
  for (const text of (cell.get(0) as Y.XmlElement).toArray()) {
    for (let item = (text as Y.XmlText)._start; item !== null; item = item.right) {
      if (!item.deleted && item.content instanceof Y.ContentFormat) {
        ids.push(`${item.id.client}:${item.id.clock}`);
      }
    }
  }
  return ids.sort();
}

/**
 * The live format ids of the first header cell where the race `c` describes runs between two
 * pages of the previous release, which yield nothing: the header reads both runs, as at `main`.
 */
function formatsWithoutYield(markdown: string, c: Case): string[] {
  const [pageClient, otherClient] = clientsOf(c);
  let formats: string[] = [];
  inRoom(seedOf(markdown), c.relay, (room) => {
    const page = room.join("page", pageClient, "previous").promote();
    const other = room.join("other", otherClient, "previous").promote();
    exchange(room, page, other, c.order);
    room.expectConverged();
    expect(cellText(room.server, 0, 0)).toBe("AA1");
    formats = liveFormatIds(room.server, 0, 0);
  });
  return formats;
}

/** The header runs `writer`'s promotions inserted into cell (`row`, `column`) of table `table`. */
function cellRuns(writer: Writer, row: number, column: number, table = 0): PromotionRun[] {
  const cell = (tableOf(writer.doc, table).get(row) as Y.XmlElement).get(column) as Y.XmlElement;
  return writer.runs.filter(({ paragraph }) => paragraph === cell.get(0));
}

function cellRunIds(writer: Writer, row: number, column: number, table = 0): string[] {
  return idsOfRuns(cellRuns(writer, row, column, table));
}

// ---------------------------------------------------------------------------------------------
// The witness records.

const RECORD_ORDERS = ["a-first", "b-first", "both-local"] as const;
const PROCESSES = ["1-process", "2-processes"] as const;

function records(kind: string, orders: readonly string[]): string[] {
  return orders.flatMap((order) =>
    PROCESSES.filter((processes) => !(order === "both-local" && processes === "1-process")).map(
      (processes) => `${kind}-${order}-${processes}.json`
    )
  );
}

const API_RECORDS = records("T-api-delete-row", ["api-while-held", "page-before-api"]);

/** The text of each header cell of a record's tree, which is what `main` leaves. */
function recordHeaderTexts(tree: RecordNode): string[] {
  const table = tree.content?.find(({ type }) => type === "table");
  const header = table?.content?.[0];
  return (header?.content ?? []).map((cell) =>
    (cell.content?.[0]?.content ?? []).map(({ text }) => text ?? "").join("")
  );
}

/** The API's write of a T-api-delete-row record: page B's one incoming frame. */
function apiWrite(capture: Capture): Uint8Array {
  const frame = capture.pages.B.frames.find(({ direction }) => direction === "in");
  if (frame === undefined) throw new Error(`${capture.heading} holds no incoming frame`);
  return bytes(frame.hex);
}

/** The client of `update`'s first struct, and the ids of the header text it inserted. */
function writtenRunIds(seed: Uint8Array, update: Uint8Array): { client: number; ids: string[] } {
  const doc = new Y.Doc();
  try {
    Y.applyUpdate(doc, seed);
    Y.applyUpdate(doc, update);
    const client = Y.decodeUpdate(update).structs[0].id.client;
    return { client, ids: idsOfRuns(readPromotionRuns(doc, { client, from: 0, to: Infinity })) };
  } finally {
    doc.destroy();
  }
}

/**
 * `update` as a second API process, of client `to`, writes it against the same document: every
 * struct of client `from`, and each origin, right origin and parent that names one of its items,
 * under `to`, encoded as Yjs writes an update (yjs `encoding.js` `writeClientsStructs`,
 * `DeleteSet.js` `writeDeleteSet`).
 */
function writtenAs(update: Uint8Array, from: number, to: number): Uint8Array {
  const { ds, structs } = Y.decodeUpdate(update);
  const moved = (id: Y.ID): Y.ID => (id.client === from ? Y.createID(to, id.clock) : id);
  const byClient = new Map<number, (Y.Item | Y.GC | Y.Skip)[]>();
  for (const struct of structs) {
    const id = moved(struct.id);
    const rewritten =
      struct instanceof Y.Item
        ? new Y.Item(
            id,
            null,
            struct.origin === null ? null : moved(struct.origin),
            null,
            struct.rightOrigin === null ? null : moved(struct.rightOrigin),
            // A decoded item's parent is the root type's name or the id of the type that holds it.
            struct.parent instanceof Y.ID ? moved(struct.parent) : struct.parent,
            struct.parentSub,
            struct.content
          )
        : new (struct instanceof Y.GC ? Y.GC : Y.Skip)(id, struct.length);
    const listed = byClient.get(id.client);
    if (listed === undefined) byClient.set(id.client, [rewritten]);
    else listed.push(rewritten);
  }
  const encoder = new Y.UpdateEncoderV1();
  encoder.writeLen(byClient.size);
  for (const [client, written] of [...byClient].sort(([a], [b]) => b - a)) {
    encoder.writeLen(written.length);
    encoder.writeClient(client);
    encoder.writeLen(written[0].id.clock);
    for (const struct of written) struct.write(encoder, 0);
  }
  const deletes = [...ds.clients]
    .map(([client, ranges]) => [client === from ? to : client, ranges] as const)
    .sort(([a], [b]) => b - a);
  encoder.writeLen(deletes.length);
  for (const [client, ranges] of deletes) {
    encoder.resetDsCurVal();
    encoder.writeLen(client);
    encoder.writeLen(ranges.length);
    for (const { clock, len } of ranges) {
      encoder.writeDsClock(clock);
      encoder.writeDsLen(len);
    }
  }
  return encoder.toUint8Array();
}

// ---------------------------------------------------------------------------------------------
// Real editors in a room of ./two-editors.ts.

interface Page {
  readonly view: EditorView;
  readonly doc: Y.Doc;
  readonly markdown: () => string;
  readonly promotions: PromotionYield;
  readonly yields: YieldWrite[];
  readonly runIds: string[];
}

type EditorOrder = "alice's frames first" | "bob's frames first";
const EDITOR_ORDERS: readonly EditorOrder[] = ["alice's frames first", "bob's frames first"];

/** The yield the editor of `view` installed on its document (src/structural-carry-plugin.ts). */
function editorsYield(view: EditorView): PromotionYield {
  const carry = structuralCarryOf(view);
  if (carry === undefined) throw new Error("the editor installed no promotion yield");
  return carry.promotions;
}

/**
 * Alice and Bob, pages of this release, in a room over `markdown` relaying as `relay` says, Alice
 * the lower client or the higher. Each page's editor installs its own yield.
 */
async function withPages(
  markdown: string,
  relay: Relay,
  aliceLower: boolean,
  run: (alice: Page, bob: Page, room: Room) => void,
  sharedUndo = false
): Promise<void> {
  await withTwoEditors(
    markdown,
    (room) => {
      room.sync();
      room.aliceDoc.clientID = aliceLower ? LOW : HIGH;
      room.bobDoc.clientID = aliceLower ? HIGH : LOW;
      const alice: Page = {
        doc: room.aliceDoc,
        markdown: () => room.aliceHandle.getMarkdown(),
        promotions: editorsYield(room.alice),
        runIds: [],
        view: room.alice,
        yields: logYields(room.aliceDoc),
      };
      const bob: Page = {
        doc: room.bobDoc,
        markdown: () => room.bobHandle.getMarkdown(),
        promotions: editorsYield(room.bob),
        runIds: [],
        view: room.bob,
        yields: logYields(room.bobDoc),
      };
      run(alice, bob, room);
    },
    sharedUndo ? { ...SHARED_UNDO, relay } : { relay }
  );
}

/**
 * The page's header-row delete from the table menu, which the editor's yield records from the
 * marker the command puts on the Yjs transaction the binding writes for it.
 */
function promoteOnPage(page: Page): void {
  placeInCell(page.view, 0, 0);
  const client = page.doc.clientID;
  const from = Y.getState(page.doc.store, client);
  expect(runTableAction(page.view, tableContext(page.view), "delete-row")).toBe(true);
  page.runIds.push(...idsOfRuns(ownRuns(page.doc, client, from)));
  expect(page.promotions.size).toBe(1);
}

// ---------------------------------------------------------------------------------------------

describe("two pages' promotions leave A1 and A2", () => {
  for (const file of records("T-two-header-deletes", RECORD_ORDERS)) {
    test(`from the record ${file}`, () => {
      const capture = readCapture(file);
      expect(recordHeaderTexts(capture.tree)).toEqual(["AA1", "AA2"]);
      const pages = Object.entries(capture.pages).map(([name, { client, frames }]) => {
        let yields: YieldWrite[] = [];
        const doc = replay(capture, name, (seeded) => {
          const promotions = promotionYieldOn(seeded);
          yields = logYields(seeded);
          // A replay's local transactions are the page's own frames, each recorded with the clocks
          // it gave the page's client, and Yjs's format cleanup, which inserts nothing and so
          // records nothing.
          seeded.on("afterTransaction", (transaction: Y.Transaction) => {
            if (transaction.local && !transaction.meta.has(PROMOTION_YIELD_META)) {
              const own = seeded.clientID;
              promotions.recordPromotion(transaction, {
                client: own,
                from: transaction.beforeState.get(own) ?? 0,
                to: transaction.afterState.get(own) ?? 0,
              });
            }
          });
        });
        const own = frames.find(({ direction }) => direction === "out");
        if (own === undefined) throw new Error(`page ${name} sent nothing`);
        return { client, doc, own: writtenRunIds(bytes(capture.seed), bytes(own.hex)), yields };
      });
      try {
        const higher = pages.reduce((a, b) => (a.client > b.client ? a : b));
        const expected = serialize(parse("Intro\n\n| **A1** | A2 |\n| --- | --- |\n| B1 | B2 |"));
        for (const { doc, yields } of pages) {
          expect(rowNames(doc)).toEqual(HEADER_ROWS);
          expect(headerTexts(doc)).toEqual(["A1", "A2"]);
          expect(cellPieces(doc, 0, 0)).toEqual([{ marks: STRONG, text: "A1" }]);
          expect(markdownOf(doc)).toBe(expected);
          expectYielded(yields, higher.own.ids);
        }
        const trees = pages.map(({ doc }) => doc.getXmlFragment("prosemirror").toJSON());
        expect(new Set(trees).size).toBe(1);
      } finally {
        for (const { doc } of pages) doc.destroy();
      }
    });
  }

  for (const relay of RELAYS) {
    for (const order of EDITOR_ORDERS) {
      for (const aliceLower of [true, false]) {
        const client = aliceLower ? "lower" : "higher";
        test(`in two editors, ${order}, Alice the ${client} client, through the ${relay} relay`, async () => {
          await withPages(TABLE, relay, aliceLower, (alice, bob, room) => {
            const [first, second] = order === "alice's frames first" ? [alice, bob] : [bob, alice];
            promoteOnPage(first);
            promoteOnPage(second);
            room.sync();
            const higher = aliceLower ? bob : alice;
            // Read back through Yjs, as the editors read theirs: a cell's unset alignment reads left.
            const expected = markdownOfSeed("Peer\n\n| **A1** | A2 |\n| --- | --- |\n| B1 | B2 |");
            for (const page of [alice, bob]) {
              expect(rowNames(page.doc)).toEqual(HEADER_ROWS);
              expect(headerTexts(page.doc)).toEqual(["A1", "A2"]);
              expect(cellPieces(page.doc, 0, 0)).toEqual([{ marks: STRONG, text: "A1" }]);
              expect(page.markdown()).toBe(expected);
              expect(markdownOf(page.doc)).toBe(expected);
              expectYielded(page.yields, higher.runIds);
            }
            expect(alice.doc.getXmlFragment("prosemirror").toJSON()).toBe(
              bob.doc.getXmlFragment("prosemirror").toJSON()
            );
          });
        });
      }
    }
  }
});

describe("a page's promotion beside the API's", () => {
  for (const file of API_RECORDS) {
    for (const c of CASES) {
      test(`${file}, ${caseName(c)}`, () => {
        const capture = readCapture(file);
        const api = apiWrite(capture);
        const written = writtenRunIds(bytes(capture.seed), api);
        inRoom(bytes(capture.seed), c.relay, (room) => {
          const page = room.join("page", c.pageLower ? LOW : HIGH);
          page.promote();
          if (c.order === "the page's frames first") {
            room.send(page);
            room.inject(api);
          } else {
            room.inject(api);
            room.send(page);
          }
          room.settle();
          room.expectConverged();
          expectYielded(page.yields, page.client > written.client ? page.runIds : written.ids);
          for (const doc of room.docs()) {
            expect(rowNames(doc)).toEqual(HEADER_ROWS);
            expect(headerTexts(doc)).toEqual(["A1", "A2"]);
            expect(cellPieces(doc, 0, 0)).toEqual([{ marks: STRONG, text: "A1" }]);
          }
        });
      });
    }
  }
});

describe("a promotion beside a page of the previous release", () => {
  for (const c of CASES) {
    test(caseName(c), () => {
      racePromotions(
        TABLE,
        c,
        ({ room, page, other, higher }) => {
          expect(other.yields).toEqual([]);
          expectYielded(page.yields, higher.runIds);
          for (const doc of room.docs()) {
            expect(headerTexts(doc)).toEqual(["A1", "A2"]);
            expect(cellPieces(doc, 0, 0)).toEqual([{ marks: STRONG, text: "A1" }]);
          }
        },
        "previous"
      );
    });
  }
});

describe("typing is never deleted", () => {
  for (const c of CASES) {
    test(`the same letter typed at one place before the promotions, ${caseName(c)}`, () => {
      twoWriters(PLAIN_TABLE, c, (room, page, other) => {
        typed(page, typing(1, 0, 2, "Z"));
        typed(other, typing(1, 0, 2, "Z"));
        exchange(room, page, other, c.order);
        expect(cellText(page.doc, 1, 0)).toBe("A1ZZ");
        page.promote();
        other.promote();
        exchange(room, page, other, c.order);
        room.expectConverged();
        expectYielded(page.yields, lowerAndHigher(page, other)[1].runIds);
        for (const doc of room.docs()) expect(headerTexts(doc)).toEqual(["A1ZZ", "A2"]);
      });
    });

    test(`the same letter typed at one place while the promotions race, ${caseName(c)}`, () => {
      twoWriters(PLAIN_TABLE, c, (room, page, other) => {
        page.promote();
        other.promote();
        const letters = [
          ...typed(page, typing(0, 0, 2, "Z")),
          ...typed(other, typing(0, 0, 2, "Z")),
        ];
        expect(letters).toHaveLength(2);
        exchange(room, page, other, c.order);
        room.expectConverged();
        expectYielded(page.yields, lowerAndHigher(page, other)[1].runIds);
        for (const doc of room.docs()) {
          expect(headerTexts(doc)).toEqual(["A1ZZ", "A2"]);
          expect(liveIds(doc, letters)).toEqual(letters);
        }
      });
    });

    test(`the same letter typed at one place after the yield, ${caseName(c)}`, () => {
      twoWriters(PLAIN_TABLE, c, (room, page, other) => {
        page.promote();
        other.promote();
        exchange(room, page, other, c.order);
        const letters = [
          ...typed(page, typing(0, 0, 1, "Z")),
          ...typed(other, typing(0, 0, 1, "Z")),
        ];
        expect(letters).toHaveLength(2);
        exchange(room, page, other, c.order);
        room.expectConverged();
        expectYielded(page.yields, lowerAndHigher(page, other)[1].runIds);
        for (const doc of room.docs()) {
          expect(headerTexts(doc)).toEqual(["AZZ1", "A2"]);
          expect(liveIds(doc, letters)).toEqual(letters);
        }
      });
    });

    test(`the one exception: a letter typed where a racing promotion's run goes, ${caseName(c)}`, () => {
      // The other writer is a page that does not promote: it types A into the header H1 between
      // the H and the 1, the very place and neighbours of the page's promotion's A.
      twoWriters(PLAIN_TABLE, c, (room, page, typist) => {
        page.promote();
        const letter = typed(typist, typing(0, 0, 1, "A"));
        expect(letter).toHaveLength(1);
        exchange(room, page, typist, c.order);
        room.expectConverged();
        expect(typist.yields).toEqual([]);
        for (const doc of room.docs()) expect(headerTexts(doc)).toEqual(["A1", "A2"]);
        if (c.pageLower) {
          // The typist is the higher client: the page takes its letter for the run and deletes it.
          expectYielded(page.yields, letter);
          for (const doc of room.docs()) expect(liveIds(doc, letter)).toEqual([]);
        } else {
          expectYielded(page.yields, cellRunIds(page, 0, 0));
          for (const doc of room.docs()) expect(liveIds(doc, letter)).toEqual(letter);
        }
      });
    });
  }
});

describe("runs that do not match stay", () => {
  for (const c of CASES) {
    test(`two header texts, ${caseName(c)}`, () => {
      twoWriters(PLAIN_TABLE, c, (room, page, other) => {
        // The other writer reads its header cell as G1 when it promotes.
        other.write(deleting(0, 0, 0, 1)).write(typing(0, 0, 0, "G"));
        page.promote();
        other.promote();
        exchange(room, page, other, c.order);
        room.expectConverged();
        const [, higher] = lowerAndHigher(page, other);
        const firstCell = [...cellRunIds(page, 0, 0), ...cellRunIds(other, 0, 0)];
        expectYielded(page.yields, cellRunIds(higher, 0, 1));
        for (const doc of room.docs()) {
          expect(headerTexts(doc)).toEqual(["AA1", "A2"]);
          expect(liveIds(doc, firstCell)).toEqual(firstCell);
        }
      });
    });

    test(`a different right neighbour, ${caseName(c)}`, () => {
      twoWriters(PLAIN_TABLE, c, (room, page, other) => {
        // The other writer reads its header cell as Hx1 and the body cell as Ax1: its A goes
        // after the same H as the page's A, with the same character, but before its own x.
        other.write(typing(0, 0, 1, "x")).write(typing(1, 0, 1, "x"));
        page.promote();
        other.promote();
        const [theirs] = other.runs;
        expect(theirs.characters).toBe("A");
        expect(theirs.origin).toEqual(page.runs[0].origin);
        expect(theirs.rightOrigin).not.toEqual(page.runs[0].rightOrigin);
        exchange(room, page, other, c.order);
        room.expectConverged();
        const [, higher] = lowerAndHigher(page, other);
        const firstCell = [...cellRunIds(page, 0, 0), ...cellRunIds(other, 0, 0)];
        expectYielded(page.yields, cellRunIds(higher, 0, 1));
        for (const doc of room.docs()) {
          expect(headerTexts(doc)).toEqual([c.pageLower ? "AAx1" : "AxA1", "A2"]);
          expect(liveIds(doc, firstCell)).toEqual(firstCell);
        }
      });
    });
  }
});

describe("a delete before a promotion", () => {
  for (const c of CASES) {
    test(caseName(c), () => {
      twoWriters(PLAIN_TABLE, c, (room, page, other) => {
        // The other writer deletes the header's 1 and then promotes; the page promotes directly.
        other.write(deleting(0, 0, 1, 2));
        page.promote();
        other.promote();
        expect(headerTexts(page.doc)).toEqual(["A1", "A2"]);
        expect(headerTexts(other.doc)).toEqual(["A1", "A2"]);
        exchange(room, page, other, c.order);
        room.expectConverged();
        const [, higher] = lowerAndHigher(page, other);
        expectYielded(page.yields, cellRunIds(higher, 0, 1));
        for (const doc of room.docs()) expect(headerTexts(doc)).toEqual(["AA1", "A2"]);
      });
    });
  }
});

describe("a body cell seen differently", () => {
  for (const c of CASES) {
    test(caseName(c), () => {
      twoWriters(PLAIN_TABLE, c, (room, page, other) => {
        // The other writer reads the first body cell as B1 when it promotes.
        other.write(deleting(1, 0, 0, 1)).write(typing(1, 0, 0, "B"));
        page.promote();
        other.promote();
        exchange(room, page, other, c.order);
        room.expectConverged();
        const [, higher] = lowerAndHigher(page, other);
        const firstCell = [...cellRunIds(page, 0, 0), ...cellRunIds(other, 0, 0)];
        expectYielded(page.yields, cellRunIds(higher, 0, 1));
        const both = c.pageLower ? "AB1" : "BA1";
        for (const doc of room.docs()) {
          expect(headerTexts(doc)).toEqual([both, "A2"]);
          expect(liveIds(doc, firstCell)).toEqual(firstCell);
        }
      });
    });
  }
});

describe("views that differ but runs that match", () => {
  for (const c of CASES) {
    test(caseName(c), () => {
      twoWriters(
        "Peer\n\n| H1x | H2 |\n| --- | --- |\n| A1x | A2 |\n| B1 | B2 |",
        c,
        (room, page, other) => {
          // The other writer deletes the trailing x of the header cell and of the body cell first.
          other.write(deleting(0, 0, 2, 3)).write(deleting(1, 0, 2, 3));
          page.promote();
          other.promote();
          exchange(room, page, other, c.order);
          room.expectConverged();
          const [lower, higher] = lowerAndHigher(page, other);
          expectYielded(page.yields, higher.runIds);
          expectYielded(other.yields, higher.runIds);
          for (const doc of room.docs()) {
            expect(headerTexts(doc)).toEqual(["A1", "A2"]);
            expect(liveIds(doc, lower.runIds)).toEqual(lower.runIds);
          }
        }
      );
    });
  }
});

describe("a row that matches in part", () => {
  for (const c of CASES) {
    test(caseName(c), () => {
      twoWriters(PLAIN_TABLE, c, (room, page, other) => {
        // The other writer reads the body row as A1 | B2 when it promotes.
        other.write(deleting(1, 1, 0, 1)).write(typing(1, 1, 0, "B"));
        page.promote();
        other.promote();
        exchange(room, page, other, c.order);
        room.expectConverged();
        const [, higher] = lowerAndHigher(page, other);
        const secondCell = [...cellRunIds(page, 0, 1), ...cellRunIds(other, 0, 1)];
        expectYielded(page.yields, cellRunIds(higher, 0, 0));
        for (const doc of room.docs()) {
          expect(headerTexts(doc)).toEqual(["A1", c.pageLower ? "AB2" : "BA2"]);
          expect(liveIds(doc, secondCell)).toEqual(secondCell);
        }
      });
    });
  }
});

describe("the strong mark survives the yield", () => {
  for (const c of CASES) {
    test(caseName(c), () => {
      const atMain = formatsWithoutYield(TABLE, c);
      racePromotions(TABLE, c, ({ room, page, other, higher }) => {
        expectYielded(page.yields, higher.runIds);
        expectYielded(other.yields, higher.runIds);
        for (const doc of room.docs()) {
          expect(cellPieces(doc, 0, 0)).toEqual([{ marks: STRONG, text: "A1" }]);
          expect(cellPieces(doc, 0, 1)).toEqual([{ marks: {}, text: "A2" }]);
          // The format items Yjs's cleanup left are all still there: the yield deleted none.
          expect(liveFormatIds(doc, 0, 0)).toEqual(atMain);
        }
      });
    });
  }
});

const MARKED_WITH_SUFFIX = [
  { marks: STRONG, text: "A1" },
  { marks: {}, text: " tail" },
];

/**
 * A header `H tail` promoted to `**A1** tail`: each run, A1, carries its own end of the strong
 * mark before the plain suffix. Once a yield deletes the higher run, Yjs's cleanup on a page that
 * receives the yield deletes the lower run's end and the higher run's start (yjs `YText.js`,
 * `cleanupContextlessFormattingGap`), so the higher run's end is what keeps the suffix plain.
 * With `H1 tail` the run is A alone, its end of the mark lies in no gap the cleanup reads, and
 * the cleanup deletes nothing.
 */
const THINNED_TABLE = "Peer\n\n| H tail | H2 |\n| --- | --- |\n| **A1** tail | A2 |\n| B1 | B2 |";

/**
 * The page and the other writer promote, and their frames reach each other as `c.order` says
 * until a page of this release has yielded and sent its yield; a third page then takes all of it,
 * and Yjs's cleanup there deletes format items. Answers that third page.
 */
function thinAtThirdPage(room: BareRoom, page: Writer, other: Writer, c: Case): Writer {
  const third = room.join("third page", THIRD);
  page.promote();
  other.promote();
  const [first, second] = c.order === "the page's frames first" ? [page, other] : [other, page];
  room.send(first);
  room.deliver(second);
  room.send(second);
  if (second.promotions === undefined) {
    room.deliver(first);
    room.send(first);
  }
  room.deliver(third);
  expect(third.formatsCleaned).toBeGreaterThan(0);
  return third;
}

describe("a marked promotion with a plain suffix", () => {
  for (const otherRelease of ["this", "previous"] as const) {
    for (const c of CASES) {
      test(`H1 tail, beside a page of the ${otherRelease} release, ${caseName(c)}`, () => {
        racePromotions(
          "Peer\n\n| H1 tail | H2 |\n| --- | --- |\n| **A1** tail | A2 |\n| B1 | B2 |",
          c,
          ({ room }) => {
            for (const doc of room.docs())
              expect(cellPieces(doc, 0, 0)).toEqual(MARKED_WITH_SUFFIX);
          },
          otherRelease
        );
      });

      test(`H tail, after another page's format cleanup, beside a page of the ${otherRelease} release, ${caseName(c)}`, () => {
        twoWriters(
          THINNED_TABLE,
          c,
          (room, page, other) => {
            const third = thinAtThirdPage(room, page, other, c);
            expect(cellPieces(third.doc, 0, 0)).toEqual(MARKED_WITH_SUFFIX);
            // The cleanup reaches every page, and the yields not yet relayed reach them after it.
            room.send(third);
            room.settle();
            room.expectConverged();
            const [lower, higher] = lowerAndHigher(page, other);
            for (const doc of room.docs()) {
              expect(cellPieces(doc, 0, 0)).toEqual(MARKED_WITH_SUFFIX);
              expect(liveIds(doc, higher.runIds)).toEqual([]);
              expect(liveIds(doc, lower.runIds)).toEqual(lower.runIds);
            }
          },
          otherRelease
        );
      });
    }
  }
});

describe("typing after an earlier format cleanup", () => {
  for (const otherRelease of ["this", "previous"] as const) {
    for (const c of CASES) {
      test(`beside a page of the ${otherRelease} release, ${caseName(c)}`, () => {
        twoWriters(
          THINNED_TABLE,
          c,
          (room, page, other) => {
            // The typist's page, cleaned up, types an A at the end of the strong A1: Yjs puts it
            // right after the higher run, and before that run's end of the mark.
            const typist = thinAtThirdPage(room, page, other, c);
            const letter = typed(typist, typing(0, 0, 2, "A"));
            expect(letter).toHaveLength(1);
            const [lower, higher] = lowerAndHigher(page, other);
            const [client, clock] = letter[0].split(":").map(Number);
            const struct = Y.getItem(typist.doc.store, Y.createID(client, clock));
            expect(struct instanceof Y.Item ? struct.origin?.client : undefined).toBe(
              higher.client
            );
            room.settle();
            room.expectConverged();
            for (const doc of room.docs()) {
              expect(cellPieces(doc, 0, 0)).toEqual([
                { marks: STRONG, text: "A1A" },
                { marks: {}, text: " tail" },
              ]);
              expect(liveIds(doc, letter)).toEqual(letter);
              expect(liveIds(doc, higher.runIds)).toEqual([]);
              expect(liveIds(doc, lower.runIds)).toEqual(lower.runIds);
            }
          },
          otherRelease
        );
      });
    }
  }
});

describe("a promotion followed at once by typing", () => {
  // The second body cell reads AB2, so the second header cell's run is AB. The other writer, a
  // page of the previous release, promotes and types an x at once; the page alone yields.
  const markdown = "Peer\n\n| H1 | H2 |\n| --- | --- |\n| A1 | AB2 |\n| B1 | B2 |";
  const shapes = [
    // The x right after the run: the other writer's run and x are one struct once Yjs merges.
    { name: "typing right after the run", offset: 2, pageLower: "ABx2", pageHigher: "ABx2" },
    // The x between the A and the B: the run is split around it.
    { name: "typing inside the run", offset: 1, pageLower: "ABx2", pageHigher: "AxB2" },
  ] as const;
  for (const delivery of DELIVERIES) {
    for (const shape of shapes) {
      for (const order of ORDERS) {
        for (const pageLower of [true, false]) {
          const relay: Relay = delivery === "as separate frames" ? "sender" : "room";
          const c: Case = { order, pageLower, relay };
          test(`${shape.name}, delivered ${delivery}, ${caseName(c)}`, () => {
            twoWriters(
              markdown,
              c,
              (room, page, other) => {
                page.promote();
                other.promote();
                const run = cellRunIds(other, 0, 1);
                expect(run).toHaveLength(2);
                const letter = typed(other, typing(0, 1, shape.offset, "x"));
                expect(letter).toHaveLength(1);
                const [runStart] = run.map((id) => Number(id.split(":")[1])).sort((a, b) => a - b);
                const struct = Y.getItem(other.doc.store, Y.createID(other.client, runStart));
                // Right after the run, the x merges into the run's struct; inside it, it splits it.
                expect(struct.length).toBe(shape.offset === 2 ? 3 : 1);
                if (delivery === "as a SyncStep2") {
                  const [first, second] =
                    order === "the page's frames first" ? [page, other] : [other, page];
                  room.send(first);
                  room.send(second);
                  // The room holds the run and the x as the other writer's document does.
                  const held = Y.getItem(room.server.store, Y.createID(other.client, runStart));
                  expect(held.length).toBe(shape.offset === 2 ? 3 : 1);
                  room.reconnect(page);
                  room.settle();
                } else {
                  exchange(room, page, other, order);
                }
                room.expectConverged();
                const [lower, higher] = lowerAndHigher(page, other);
                expectYielded(page.yields, higher.runIds);
                for (const doc of room.docs()) {
                  expect(headerTexts(doc)).toEqual([
                    "A1",
                    pageLower ? shape.pageLower : shape.pageHigher,
                  ]);
                  expect(liveIds(doc, letter)).toEqual(letter);
                  expect(liveIds(doc, higher.runIds)).toEqual([]);
                  expect(liveIds(doc, lower.runIds)).toEqual(lower.runIds);
                }
              },
              "previous"
            );
          });
        }
      }
    }
  }
});

/**
 * `longer` reads the first body cell as AB1 when it promotes, and `shorter` as A1: their runs in
 * the first header cell are AB and A, after the same H and before the same 1. Answers the two runs.
 */
function promoteAAndAB(shorter: Writer, longer: Writer): [PromotionRun, PromotionRun] {
  longer.write(typing(1, 0, 1, "B"));
  shorter.promote();
  longer.promote();
  const shortRuns = cellRuns(shorter, 0, 0);
  const longRuns = cellRuns(longer, 0, 0);
  expect(shortRuns.map(({ characters }) => characters)).toEqual(["A"]);
  expect(longRuns.map(({ characters }) => characters)).toEqual(["AB"]);
  const [short] = shortRuns;
  const [long] = longRuns;
  expect(long.origin).toEqual(short.origin);
  expect(long.rightOrigin).toEqual(short.rightOrigin);
  return [short, long];
}

/**
 * A page of this release in a room over `markdown` that `c` describes, and the API's document over
 * the same seed, with the other client: the room takes each update the API writes as `inject` does.
 */
function pageAndApi(
  markdown: string,
  c: Case,
  run: (room: BareRoom, page: Writer, api: Writer) => void
): void {
  const [pageClient, apiClient] = clientsOf(c);
  inRoom(seedOf(markdown), c.relay, (room) => {
    const page = room.join("page", pageClient);
    const api = new Writer("API", apiClient, room.seed, "previous");
    try {
      run(room, page, api);
    } finally {
      api.doc.destroy();
    }
  });
}

/**
 * The page's held frames and the API's writes reach the room in `order`, the API's first for "the
 * other writer's frames first", and the page takes the API's as `delivery` says: frame by frame,
 * the API's reaching the page before the page's reach the room, or in the room's SyncStep2 once
 * both reached it. The room then settles.
 */
function deliverWithApi(
  room: BareRoom,
  page: Writer,
  api: Writer,
  order: Order,
  delivery: Delivery
): void {
  const writes = api.outbox;
  api.outbox = [];
  if (order === "the page's frames first") {
    room.send(page);
    for (const update of writes) room.inject(update);
  } else {
    for (const update of writes) room.inject(update);
    if (delivery !== "as a SyncStep2") room.deliver(page);
    room.send(page);
  }
  if (delivery === "as a SyncStep2") room.reconnect(page);
  room.settle();
}

/**
 * Once the page's run A met `other`'s run AB, `runs` in that order: the page deleted the higher
 * writer's A, and the second cell's higher A, the rest of both runs is live in every document, and
 * the cell reads AB1.
 */
function expectOneAGone(
  room: BareRoom,
  page: Writer,
  other: Writer,
  [own, theirs]: [PromotionRun, PromotionRun]
): void {
  room.expectConverged();
  const [, higher] = lowerAndHigher(page, other);
  const { start } = higher === page ? own : theirs;
  const gone = `${start.client}:${start.clock}`;
  const kept = idsOfRuns([own, theirs]).filter((id) => id !== gone);
  expectYielded(page.yields, [gone, ...cellRunIds(higher, 0, 1)]);
  for (const doc of room.docs()) {
    expect(headerTexts(doc)).toEqual(["AB1", "A2"]);
    expect(liveIds(doc, kept)).toEqual(kept);
  }
}

/**
 * Once the page's run AB met the run A of `other`, which yields nothing: the page deleted only the
 * second cell's higher A, both runs are live in every document, and the cell reads `text`.
 */
function expectBothRunsStay(
  room: BareRoom,
  page: Writer,
  other: Writer,
  runs: readonly PromotionRun[],
  text: string
): void {
  room.expectConverged();
  const [, higher] = lowerAndHigher(page, other);
  const both = idsOfRuns(runs);
  expect(other.yields).toEqual([]);
  expectYielded(page.yields, cellRunIds(higher, 0, 1));
  for (const doc of room.docs()) {
    expect(headerTexts(doc)).toEqual([text, "A2"]);
    expect(liveIds(doc, both)).toEqual(both);
  }
}

describe("two promotions of one cell, one run the start of the other", () => {
  // A page matches its own run alone, wherever the other run ends: a page whose run is the
  // shorter takes the start of the longer for a copy, and a page whose run is the longer finds
  // none in the shorter.
  for (const delivery of DELIVERIES) {
    for (const order of ORDERS) {
      for (const pageLower of [true, false]) {
        const relay: Relay = delivery === "as separate frames" ? "sender" : "room";
        const c: Case = { order, pageLower, relay };
        for (const otherRelease of ["this", "previous"] as const) {
          test(`the page's run A beside the run AB of a page of the ${otherRelease} release: one A goes and the cell reads AB1, delivered ${delivery}, ${caseName(c)}`, () => {
            twoWriters(
              PLAIN_TABLE,
              c,
              (room, page, other) => {
                const runs = promoteAAndAB(page, other);
                deliverAs(room, page, other, order, delivery);
                expectOneAGone(room, page, other, runs);
              },
              otherRelease
            );
          });
        }

        test(`the page's run A beside the API's run AB: one A goes and the cell reads AB1, delivered ${delivery}, ${caseName(c)}`, () => {
          pageAndApi(PLAIN_TABLE, c, (room, page, api) => {
            const runs = promoteAAndAB(page, api);
            deliverWithApi(room, page, api, order, delivery);
            expectOneAGone(room, page, api, runs);
          });
        });

        // Yjs puts the lower client's run first.
        const bothRuns = pageLower ? "ABA1" : "AAB1";
        test(`the page's run AB beside the run A of a page of the previous release: both runs stay and the cell reads ${bothRuns}, delivered ${delivery}, ${caseName(c)}`, () => {
          twoWriters(
            PLAIN_TABLE,
            c,
            (room, page, other) => {
              const runs = promoteAAndAB(other, page);
              deliverAs(room, page, other, order, delivery);
              expectBothRunsStay(room, page, other, runs, bothRuns);
            },
            "previous"
          );
        });

        test(`the page's run AB beside the API's run A: both runs stay and the cell reads ${bothRuns}, delivered ${delivery}, ${caseName(c)}`, () => {
          pageAndApi(PLAIN_TABLE, c, (room, page, api) => {
            const runs = promoteAAndAB(api, page);
            deliverWithApi(room, page, api, order, delivery);
            expectBothRunsStay(room, page, api, runs, bothRuns);
          });
        });
      }
    }
  }
});

describe("a yield during the progressive build", () => {
  for (const c of CASES) {
    test(caseName(c), () => {
      let building = true;
      const [pageClient, otherClient] = clientsOf(c);
      inRoom(seedOf(TABLE), c.relay, (room) => {
        const page = room.join("page", pageClient, "this", {
          isProgressiveBuilding: () => building,
        });
        const other = room.join("other", otherClient, "previous");
        page.promote();
        other.promote();
        exchange(room, page, other, c.order);
        const [, higher] = lowerAndHigher(page, other);
        // The build skips a write with y-prosemirror's origin, so the yield waits.
        expect(page.yields).toEqual([]);
        expect(idsOf(promotionsOf(page).waitingDeletes)).toEqual(higher.runIds);
        room.expectConverged();
        for (const doc of room.docs()) expect(headerTexts(doc)).toEqual(["AA1", "AA2"]);
        building = false;
        expect(idsOf(promotionsOf(page).adopted())).toEqual(higher.runIds);
        expect(promotionsOf(page).waitingDeletes).toEqual([]);
        expectYielded(page.yields, higher.runIds);
        room.settle();
        room.expectConverged();
        for (const doc of room.docs()) expect(headerTexts(doc)).toEqual(["A1", "A2"]);
      });
    });
  }
});

describe("the yield deletes the run's ids", () => {
  for (const relay of RELAYS) {
    for (const order of EDITOR_ORDERS) {
      for (const aliceLower of [true, false]) {
        const client = aliceLower ? "lower" : "higher";
        test(`${order}, Alice the ${client} client, through the ${relay} relay`, async () => {
          await withPages(
            TABLE,
            relay,
            aliceLower,
            (alice, bob, room) => {
              const [first, second] =
                order === "alice's frames first" ? [alice, bob] : [bob, alice];
              promoteOnPage(first);
              promoteOnPage(second);
              // The higher page types an A right after its own A, before it sees the other's.
              const [lower, higher] = aliceLower ? [alice, bob] : [bob, alice];
              placeInCell(higher.view, 0, 0);
              placeCaret(higher.view, higher.view.state.selection.head + 1);
              const from = Y.getState(higher.doc.store, higher.doc.clientID);
              typeText(higher.view, "A");
              const letter = textIds(higher.doc, higher.doc.clientID, from);
              expect(letter).toHaveLength(1);
              room.sync();
              for (const page of [alice, bob]) {
                // A lower A, the typed A, and the kept 1.
                expect(cellText(page.doc, 0, 0)).toBe("AA1");
                expect(liveIds(page.doc, letter)).toEqual(letter);
                expect(liveIds(page.doc, lower.runIds)).toEqual(lower.runIds);
                expectYielded(page.yields, higher.runIds);
              }
              expect(pressKey(higher.view, "Mod-z").defaultPrevented).toBe(true);
              room.sync();
              for (const page of [alice, bob]) {
                expect(cellText(page.doc, 0, 0)).toBe("A1");
                expect(liveIds(page.doc, letter)).toEqual([]);
                expect(liveIds(page.doc, lower.runIds)).toEqual(lower.runIds);
              }
              expect(pressKey(higher.view, "Mod-Shift-z").defaultPrevented).toBe(true);
              room.sync();
              for (const page of [alice, bob]) {
                expect(cellText(page.doc, 0, 0)).toBe("AA1");
                expect(liveIds(page.doc, lower.runIds)).toEqual(lower.runIds);
                expect(page.markdown()).toBe(alice.markdown());
              }
            },
            true
          );
        });
      }
    }
  }
});

describe("the record's bound", () => {
  for (const [side, count] of [
    ["at the bound", PROMOTION_RECORD_BOUND],
    ["one past it", PROMOTION_RECORD_BOUND + 1],
  ] as const) {
    const tables = Array.from({ length: count }, () => "| H |\n| --- |\n| A |\n| B |");
    const last = count - 1;
    const dropped = count > PROMOTION_RECORD_BOUND;
    for (const c of CASES) {
      test(`${side}, ${count} records: ${dropped ? "the oldest drops with a warning, and a race of it keeps both runs" : "every record stays, and a race of the oldest yields"}, ${caseName(c)}`, () => {
        const warn = spyOn(console, "warn").mockImplementation(() => {});
        try {
          twoWriters(
            tables.join("\n\n"),
            c,
            (room, page, other) => {
              page.promoteEach(tables.map((_, index) => index));
              expect(promotionsOf(page).size).toBe(PROMOTION_RECORD_BOUND);
              expect(warn.mock.calls.map(([line]) => String(line))).toEqual(
                dropped ? [expect.stringContaining("dropped the oldest promotion record")] : []
              );
              // The other writer races the page's first promotion, whose record is gone past the
              // bound, and its last.
              other.promote(0).promote(last);
              exchange(room, page, other, c.order);
              room.expectConverged();
              const [, higher] = lowerAndHigher(page, other);
              expectYielded(page.yields, [
                ...(dropped ? [] : cellRunIds(higher, 0, 0, 0)),
                ...cellRunIds(higher, 0, 0, last),
              ]);
              for (const doc of room.docs()) {
                expect(headerTexts(doc, 0)).toEqual([dropped ? "AA" : "A"]);
                expect(headerTexts(doc, last)).toEqual(["A"]);
              }
            },
            "previous"
          );
        } finally {
          warn.mockRestore();
        }
      });
    }
  }
});

describe("a promoter that closes", () => {
  const capture = () => readCapture(API_RECORDS[0]);
  for (const c of CASES) {
    test(caseName(c), () => {
      const record = capture();
      const api = apiWrite(record);
      inRoom(bytes(record.seed), c.relay, (room) => {
        const page = room.join("page", c.pageLower ? LOW : HIGH);
        const observer = room.join("observer", THIRD);
        page.promote();
        // The page's promotion reaches the room, and the page closes before the API's reaches it.
        if (c.order === "the page's frames first") {
          room.send(page);
          room.close(page);
          room.inject(api);
        } else {
          room.inject(api);
          room.send(page);
          room.close(page);
        }
        room.settle();
        room.expectConverged();
        expect(page.yields).toEqual([]);
        expect(observer.yields).toEqual([]);
        for (const doc of room.docs()) expect(headerTexts(doc)).toEqual(["AA1", "AA2"]);
      });
    });
  }
});

describe("an API promotion beside a page of the previous release", () => {
  for (const relay of RELAYS) {
    for (const first of ["the API write", "the page's write"] as const) {
      for (const observerBelow of [true, false]) {
        const place = observerBelow ? "below" : "above";
        test(`${first} first, the observing page's client ${place} both, through the ${relay} relay`, () => {
          const record = readCapture(API_RECORDS[0]);
          const api = apiWrite(record);
          const { client } = writtenRunIds(bytes(record.seed), api);
          inRoom(bytes(record.seed), relay, (room) => {
            const observer = room.join("observer", observerBelow ? LOW : HIGH);
            const previous = room.join("previous release", client + 1, "previous");
            expect(observerBelow ? LOW < client : HIGH > client + 1).toBe(true);
            previous.promote();
            if (first === "the API write") {
              room.inject(api);
              room.send(previous);
            } else {
              room.send(previous);
              room.inject(api);
            }
            room.settle();
            room.expectConverged();
            expect(observer.yields).toEqual([]);
            for (const doc of room.docs()) expect(headerTexts(doc)).toEqual(["AA1", "AA2"]);
          });
        });
      }
    }
  }
});

describe("two API promotions", () => {
  for (const relay of RELAYS) {
    for (const first of ["the captured API write", "the second API write"] as const) {
      for (const observerBelow of [true, false]) {
        const place = observerBelow ? "below" : "above";
        test(`${first} first, the observing page's client ${place} both, through the ${relay} relay`, () => {
          const record = readCapture(API_RECORDS[0]);
          const seed = bytes(record.seed);
          const api = apiWrite(record);
          const captured = writtenRunIds(seed, api);
          const second = writtenAs(api, captured.client, captured.client + 1);
          const rewritten = writtenRunIds(seed, second);
          expect(rewritten.client).toBe(captured.client + 1);
          expect(rewritten.ids).toEqual(
            captured.ids.map((id) => `${captured.client + 1}:${id.split(":")[1]}`)
          );
          inRoom(seed, relay, (room) => {
            const observer = room.join("observer", observerBelow ? LOW : HIGH);
            expect(observerBelow ? LOW < captured.client : HIGH > captured.client + 1).toBe(true);
            const writes = first === "the captured API write" ? [api, second] : [second, api];
            for (const update of writes) room.inject(update);
            room.settle();
            room.expectConverged();
            expect(observer.yields).toEqual([]);
            for (const doc of room.docs()) expect(headerTexts(doc)).toEqual(["AA1", "AA2"]);
          });
        });
      }
    }
  }
});

describe("the cost of a record", () => {
  for (const relay of RELAYS) {
    test(`1,000 remote typed updates elsewhere read no header paragraph, through the ${relay} relay`, () => {
      inRoom(seedOf(TABLE), relay, (room) => {
        const page = room.join("page", LOW);
        const typist = room.join("typist", THIRD, "previous");
        const other = room.join("other", HIGH, "previous");
        page.promote();
        other.promote();
        const peer = (typist.doc.getXmlFragment("prosemirror").get(0) as Y.XmlElement).get(0);
        if (!(peer instanceof Y.XmlText)) throw new Error("the first paragraph holds no text");
        for (let letter = 0; letter < 1000; letter++) peer.insert(peer.length, "x");
        room.send(page);
        room.send(typist);
        expect(page.inbox).toHaveLength(1000);
        resetPromotionYieldWork();
        room.deliver(page);
        expect(promotionYieldWork.reads).toBe(0);
        room.send(other);
        room.deliver(page);
        expect(promotionYieldWork.reads).toBeGreaterThan(0);
        expectYielded(page.yields, other.runIds);
        room.settle();
        room.expectConverged();
        for (const doc of room.docs()) expect(headerTexts(doc)).toEqual(["A1", "A2"]);
      });
    });
  }
});
