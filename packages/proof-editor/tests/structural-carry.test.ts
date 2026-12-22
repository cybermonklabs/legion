/**
 * `planCarry` (src/structural-carry.ts) on real Yjs documents: what a remote structural edit took
 * from a page's own text, and where the page puts it. Each row writes the replacement through
 * y-prosemirror's `updateYFragment` from the ProseMirror command, as the binding does, or takes it
 * from the witness fixtures, and applies the plan to a copy of the page's document to read the
 * result. The rows on bare documents set each writer's clocks; the rows in ./two-editors.ts run
 * the real editors and relay each frame as its sender wrote it or as a room re-encodes it. The
 * rows of the page's books (src/structural-carry-log.ts) record the page's local transactions
 * into its log of deliberate deletes, keep its pending records of moves in two transactions, and
 * step the time the books read. The rows of the unlike pool (src/structural-carry-spare.ts) hand
 * it an aligned unit's tokens directly.
 */

import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import { schemaCtx } from "@milkdown/kit/core";
import { Clock, Container, Ctx } from "@milkdown/kit/ctx";
import { history, redo as historyRedo, undo as historyUndo } from "@milkdown/kit/prose/history";
import { Fragment, type Node, type Schema } from "@milkdown/kit/prose/model";
import {
  type Command,
  EditorState,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { liftListItem, sinkListItem } from "@milkdown/prose/schema-list";
import {
  defaultDeleteFilter,
  defaultProtectedNodes,
  initProseMirrorDoc,
  prosemirrorToYXmlFragment,
  updateYFragment,
  ySyncPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";
import * as itemRanges from "../src/item-ranges";
import { type ItemId, ItemRangeSet } from "../src/item-ranges";
import { createHeadlessProof, withBlockIds } from "../src/lib-headless";
import { moveOutlineRange, moveSelectedOutline } from "../src/outliner-structure";
import { type Parked, parkedOf, parksMore } from "../src/parked-updates";
import { planCarry } from "../src/structural-carry";
import * as absent from "../src/structural-carry-absent";
import * as alignment from "../src/structural-carry-alignment";
import * as explanation from "../src/structural-carry-explain";
import { DELETION_LOG_BOUND, DeliberateDeleteLog } from "../src/structural-carry-log";
import { PENDING_MOVE_BOUND, PendingMoveStore } from "../src/structural-carry-pending";
import { expandedMembers, marksKey } from "../src/structural-carry-read";
import { LookCounts, sparePool, UnlikePool } from "../src/structural-carry-spare";
import * as carryTarget from "../src/structural-carry-target";
import {
  type CarriedNode,
  type CarryPlan,
  carryWork,
  type DeletionLog,
  type Member,
  type PendingMoveRecord,
  type PendingMoves,
  type Refusal,
  resetCarryWork,
} from "../src/structural-carry-types";
import type { AlignedUnit } from "../src/structural-carry-units";
import { runTableAction, tableItemTransaction } from "../src/table-commands";
import {
  alignmentsOf,
  applyInRoom,
  type Change,
  contentOf,
  DOCS_ITEM,
  elementById,
  type Piece,
  positionIn,
  retypeList,
  textblockId,
  textOf,
  UNIT_TESTS_ITEM,
  writeAsBinding,
} from "./carry-documents";
import { typesAs, withRoom } from "./carry-test-room";
import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { bytes, readCapture, replay, SYNC_STEP2_CAPTURE } from "./structural-carry-fixture";
import { placeInCell, tableContext } from "./table-actions";
import { type Room, withTwoEditors } from "./two-editors";

const NO_LOG: DeletionLog = {
  characters: () => [],
  element: () => undefined,
  hasBlockId: () => false,
  removedFormats: () => new Map(),
  restoredLook: () => undefined,
  size: 0,
  units: () => [],
  writtenLook: () => undefined,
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
  /** The plans that carry: runs, attributes, blocks or compensating deletes. */
  readonly plans: Planned[];
  /** The pending records of moves in two transactions the plans kept, which carry nothing yet. */
  readonly kept: PendingMoveRecord[];
  /** The tokens, the unit's and the target's, of the elements that took the fallback. */
  readonly fallbacks: (readonly [number, number])[];
  readonly own: Set<number>;
  /** Whether a call of `planCarry` changed the document it read. */
  mutated: boolean;
}

/**
 * A page's books, read on a clock the row sets: its log of deliberate deletes and its pending
 * records of moves in two transactions.
 */
class Books {
  /** The time the books read, in milliseconds. */
  time = 0;
  readonly log = new DeliberateDeleteLog(() => this.time);
  readonly pending = new PendingMoveStore(() => this.time);
}

/**
 * Plans the carry of each remote transaction `doc` applies, inside `afterTransaction` as the page
 * does, with every client id the document has had as its own and the relay-race guard's reading
 * of what the document parked as the transaction began. With `books`, it settles each plan into the
 * pending records and the log's moves, and then reads each transaction into the log as the page
 * does; without, it reads an empty log and no pending record.
 */
function watchCarry(doc: Y.Doc, books?: Books): Watch {
  const watch: Watch = {
    fallbacks: [],
    kept: [],
    mutated: false,
    own: new Set([doc.clientID]),
    plans: [],
  };
  const parked = new WeakMap<Y.Transaction, Parked>();
  const planned = (transaction: Y.Transaction): void => {
    const state = Y.encodeStateAsUpdate(doc);
    const log = books?.log ?? NO_LOG;
    const before = parked.get(transaction);
    const plan = planCarry(transaction, watch.own, log, books?.pending ?? NO_PENDING, {
      parksMore: before === undefined ? undefined : () => parksMore(before, doc),
    });
    if (!Buffer.from(state).equals(Buffer.from(Y.encodeStateAsUpdate(doc)))) watch.mutated = true;
    if (plan === undefined) return;
    watch.fallbacks.push(...plan.fallbacks);
    books?.pending.settle(plan);
    books?.log.follow(plan.moves);
    watch.kept.push(...plan.pending);
    const { attributes, blocks, deletes, units } = plan;
    if (units.length + attributes.length + blocks.length + deletes.length > 0) {
      watch.plans.push({ plan, state });
    }
  };
  doc.on("beforeTransaction", (transaction: Y.Transaction) => {
    if (!transaction.local) parked.set(transaction, parkedOf(doc));
  });
  doc.on("afterTransaction", (transaction: Y.Transaction) => {
    watch.own.add(doc.clientID);
    if (!transaction.local) planned(transaction);
    books?.log.record(transaction, [], [], transaction.local);
  });
  return watch;
}

function documentOf(state: Uint8Array): Y.Doc {
  const doc = new Y.Doc();
  Y.applyUpdate(doc, state);
  return doc;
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

/** Deletes the items `length` code units long from `id` on, by their ids, as the page does. */
function deleteById(transaction: Y.Transaction, { client, clock }: ItemId, length: number): void {
  const { store } = transaction.doc;
  Y.getItemCleanStart(transaction, Y.createID(client, clock));
  Y.getItemCleanEnd(transaction, store, Y.createID(client, clock + length - 1));
  const structs = store.clients.get(client) ?? [];
  for (let index = Y.findIndexSS(structs, clock); index < structs.length; index++) {
    const struct = structs[index];
    if (struct.id.clock >= clock + length) break;
    if (struct instanceof Y.Item && !struct.deleted) struct.delete(transaction);
  }
}

/**
 * A copy of the page's document as it stood at the plan, with the plan written into it: its
 * inserts, at offsets counted as the target stood after the transaction, then its deletes by id.
 */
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
  doc.transact((transaction) => {
    for (const { id, length } of plan.deletes) deleteById(transaction, id, length);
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

/**
 * The page's document once its one plan, if it made one, is written, then each of `others`' once
 * that document reaches it: what each writer reads.
 */
function resultDocs(page: Writer, watch: Watch, others: readonly Writer[]): Y.Doc[] {
  expect(watch.mutated).toBe(false);
  expect(watch.plans.length).toBeLessThanOrEqual(1);
  const [planned] = watch.plans;
  const written = planned === undefined ? page.doc : carried(planned);
  for (const { doc } of others) {
    Y.applyUpdate(doc, Y.encodeStateAsUpdate(written, Y.encodeStateVector(doc)), RELAY);
  }
  return [written, ...others.map(({ doc }) => doc)];
}

/** The text of `blockId` in each of `docs`. */
function textsOf(docs: readonly Y.Doc[], blockId: string): string[] {
  return docs.map((doc) => textOf(elementById(doc, blockId)));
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

function caretIn(state: EditorState, blockId: string, offset?: number): EditorState {
  const selection = TextSelection.create(state.doc, positionIn(state.doc, blockId, offset));
  return state.apply(state.tr.setSelection(selection));
}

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

/** A ProseMirror transaction a command builds on `state`, or undefined where it does not apply. */
type Steps = (state: EditorState) => Transaction | undefined;

class Writer {
  readonly doc = new Y.Doc();
  private sent: Uint8Array[] = [];

  constructor(client: number, { update }: Pick<Seed, "update">) {
    this.doc.clientID = client;
    Y.applyUpdate(this.doc, update, RELAY);
    this.doc.on("update", (bytes: Uint8Array, origin: unknown) => {
      if (origin !== RELAY) this.sent.push(bytes);
    });
  }

  /**
   * Writes `change` of the document as the binding writes a ProseMirror transaction, after the
   * block-id plugin has given a block a command made without one (a Tab's new list) its id. With
   * `history`, the write says `addToHistory`, so the shared Undo (`sharedUndo`) captures it.
   */
  write(change: Change, history = false): this {
    writeAsBinding(this.doc, schema, change, (transaction, diff) => {
      if (history) transaction.meta.set("addToHistory", true);
      diff();
    });
    return this;
  }

  /**
   * Writes each step of the transaction `steps` builds as a write of its own, as the outliner's
   * `dispatchMove` dispatches a move's cut and its paste (src/shared-undo.ts), calling `between`
   * after each step's write.
   */
  writeSteps(steps: Steps, between?: (index: number) => void): this {
    const fragment = this.doc.getXmlFragment("prosemirror");
    const { doc, meta } = initProseMirrorDoc(fragment, schema);
    const tr = steps(EditorState.create({ doc, schema }));
    if (tr === undefined || tr.steps.length < 2) throw new Error("the move made no cut and paste");
    let current = doc;
    tr.steps.forEach((step, index) => {
      const result = step.apply(current);
      if (result.doc === null)
        throw new Error(`step ${index} of the move failed: ${result.failed}`);
      current = withBlockIds(result.doc);
      const next = current;
      this.doc.transact(() => updateYFragment(this.doc, fragment, next, meta), ySyncPluginKey);
      between?.(index);
    });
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
  applyInRoom(room.doc, update, RELAY, (bytes) => {
    written.push(bytes);
  });
  return written;
}

/** What a room's SyncStep2 hands `page` on a reconnect: everything the room holds it lacks. */
function syncStep2(room: Writer, page: Writer): Uint8Array {
  return Y.encodeStateAsUpdate(room.doc, Y.encodeStateVector(page.doc));
}

type Relay = "room" | "sender";
const RELAYS: readonly Relay[] = ["sender", "room"];

/** `frames` as a page receives them: as their sender wrote them, or as `room` re-encodes each. */
function relayed(room: Writer, frames: readonly Uint8Array[], relay: Relay): Uint8Array[] {
  return relay === "sender" ? [...frames] : frames.flatMap((frame) => reencode(room, frame));
}

type Delivery = "separate frames" | "one catch-up batch" | "one SyncStep2";

/** Hands `page` the frames another writer sent, each alone, merged, or in `room`'s SyncStep2. */
function deliver(page: Writer, room: Writer, frames: Uint8Array[], delivery: Delivery): void {
  if (delivery === "separate frames") page.receive(frames);
  if (delivery === "one catch-up batch") page.receiveMerged(frames);
  if (delivery === "one SyncStep2") page.receive([syncStep2(room.receive(frames), page)]);
}

/**
 * The shared Undo's manager over `writer`'s document, with the settings of `EditorUndoManager`
 * (src/shared-undo.ts), which needs an editor view: it captures the binding's writes that say
 * `addToHistory` (`Writer.write` with `history`).
 */
function sharedUndo(writer: Writer): Y.UndoManager {
  return new Y.UndoManager(writer.doc.getXmlFragment("prosemirror"), {
    captureTransaction: (transaction) =>
      transaction.meta.get("addToHistory") !== false &&
      (transaction.origin !== ySyncPluginKey || transaction.meta.has("addToHistory")),
    deleteFilter: (item) => defaultDeleteFilter(item, defaultProtectedNodes),
    trackedOrigins: new Set([ySyncPluginKey]),
  });
}

/**
 * An editor state of `writer`'s document with ProseMirror's history, whose each transaction the
 * binding writes to Yjs as a diff, the Undo and Redo of the history among them.
 */
class HistoryEditor {
  private state: EditorState;
  /** The binding's mapping of Yjs types to the state's nodes, which each write keeps. */
  private readonly binding;

  constructor(private readonly writer: Writer) {
    this.binding = initProseMirrorDoc(writer.doc.getXmlFragment("prosemirror"), schema);
    this.state = EditorState.create({ doc: this.binding.doc, plugins: [history()], schema });
  }

  edit(build: (state: EditorState) => Transaction): this {
    this.apply(build(this.state));
    return this;
  }

  undo(): this {
    expect(historyUndo(this.state, (tr) => this.apply(tr))).toBe(true);
    return this;
  }

  redo(): this {
    expect(historyRedo(this.state, (tr) => this.apply(tr))).toBe(true);
    return this;
  }

  private apply(tr: Transaction): void {
    this.state = this.state.apply(tr);
    const { doc } = this.writer;
    const next = this.state.doc;
    doc.transact((transaction) => {
      transaction.meta.set("addToHistory", true);
      updateYFragment(doc, doc.getXmlFragment("prosemirror"), next, this.binding.meta);
    }, ySyncPluginKey);
  }
}

/** The Undo and Redo the restore rows run: the shared Undo's, or ProseMirror history's. */
type UndoKind = "the shared Undo" | "ProseMirror's history";
const UNDO_KINDS: readonly UndoKind[] = ["the shared Undo", "ProseMirror's history"];

/** A page's edits, each a step that `undo` takes back and `redo` does again. */
interface Undoable {
  write(change: (state: EditorState) => Transaction): void;
  undo(): void;
  redo(): void;
}

function undoable(page: Writer, kind: UndoKind): Undoable {
  if (kind === "ProseMirror's history") {
    const editor = new HistoryEditor(page);
    return {
      redo: () => editor.redo(),
      undo: () => editor.undo(),
      write: (change) => editor.edit(change),
    };
  }
  const manager = sharedUndo(page);
  return {
    redo: () => expect(manager.redo()).not.toBeNull(),
    undo: () => expect(manager.undo()).not.toBeNull(),
    write: (change) => {
      manager.stopCapturing();
      page.write((state) => change(state).doc, true);
    },
  };
}

/** Deletes `length` characters of the textblock with `blockId` from content offset `offset`. */
const deleting =
  (blockId: string, offset: number, length = 1) =>
  (state: EditorState): Transaction => {
    const at = positionIn(state.doc, blockId, offset);
    return state.tr.delete(at, at + length);
  };

const deleteAt =
  (blockId: string, offset: number, length = 1): Change =>
  (state) =>
    deleting(blockId, offset, length)(state).doc;

/** Types `text` with the strong mark at the end of the textblock with `blockId`. */
const typingStrong =
  (blockId: string, text: string): Change =>
  (state) =>
    state.tr.insert(
      positionIn(state.doc, blockId),
      schema.text(text, [schema.marks.strong.create()])
    ).doc;

/** The node and position of the list item whose first textblock holds `blockId`. */
function itemNode(doc: Node, blockId: string): { node: Node; pos: number } {
  let found: { node: Node; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (found === undefined && node.type.name === "list_item") {
      if (node.firstChild?.attrs.blockId === blockId) found = { node, pos };
    }
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no list item holds ${blockId}`);
  return found;
}

/** Deletes the table row that holds the textblock with `blockId`. */
const deleteRow =
  (blockId: string): Change =>
  (state) => {
    const $pos = state.doc.resolve(positionIn(state.doc, blockId, 0));
    for (let depth = $pos.depth; depth > 0; depth--) {
      if ($pos.node(depth).type.name === "table_row") {
        return state.tr.delete($pos.before(depth), $pos.after(depth)).doc;
      }
    }
    throw new Error(`no table row holds ${blockId}`);
  };

/** Inserts `node` at the end of the document's first list, as a paste of a copied item does. */
const pasteAtListEnd =
  (node: Node): Change =>
  (state) =>
    state.tr.insert(state.doc.child(0).nodeSize - 1, node).doc;

/** The outliner's Alt-Up (-1) or Alt-Down (1) of the block that holds the textblock `blockId`. */
const altMove =
  (blockId: string, direction: -1 | 1): Steps =>
  (state) =>
    moveSelectedOutline(caretIn(state, blockId), direction);

/** The outliner's drag of the item whose first textblock holds `blockId` to its list's `index`. */
const dragTo =
  (blockId: string, index: number): Steps =>
  (state) => {
    const { node, pos } = itemNode(state.doc, blockId);
    const $item = state.doc.resolve(pos);
    const end = index >= $item.parent.childCount;
    const destination = end ? $item.end() : $item.posAtIndex(index);
    const tr = state.tr;
    expect(moveOutlineRange(tr, pos, pos + node.nodeSize, destination)).toBe(true);
    return tr;
  };

/** The live characters of the textblock with `blockId`, each with its item id. */
function liveCharacters(doc: Y.Doc, blockId: string): { text: string; id: ItemId }[] {
  const found: { text: string; id: ItemId }[] = [];
  for (const child of elementById(doc, blockId).toArray()) {
    if (!(child instanceof Y.XmlText)) continue;
    for (let item = child._start; item !== null; item = item.right) {
      if (item.deleted || !(item.content instanceof Y.ContentString)) continue;
      let offset = 0;
      for (const text of item.content.str) {
        found.push({ id: { client: item.id.client, clock: item.id.clock + offset }, text });
        offset += text.length;
      }
    }
  }
  return found;
}

/** The id of the one live character of `client` in the textblock with `blockId` that reads `text`. */
function characterId(doc: Y.Doc, blockId: string, text: string, client: number): ItemId {
  const found = liveCharacters(doc, blockId).filter(
    (character) => character.text === text && character.id.client === client
  );
  expect(found).toHaveLength(1);
  return found[0].id;
}

/** The item id of the live element of `doc` that holds `blockId`. */
function elementItemId(doc: Y.Doc, blockId: string): ItemId {
  const item = elementById(doc, blockId)._item;
  if (item === null) throw new Error(`${blockId} has no item`);
  return { client: item.id.client, clock: item.id.clock };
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

/** The block ids of every textblock of `doc` that reads `text`, in document order. */
function textblockIds(doc: Node, text: string): string[] {
  const found: string[] = [];
  doc.descendants((node) => {
    if (node.isTextblock && node.textContent === text) found.push(node.attrs.blockId);
    return true;
  });
  return found;
}

/** Runs `run` with `console.warn` recorded and silenced, and answers the lines it wrote. */
function warnings(run: () => void): string[] {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  try {
    run();
    return warn.mock.calls.map((call) => String(call[0]));
  } finally {
    warn.mockRestore();
  }
}

/** Runs `run`, the apply of a remote update, and expects it to raise no error and warn nothing. */
function expectCleanApply(run: () => void): void {
  let lines: string[] = [];
  expect(() => {
    lines = warnings(run);
  }).not.toThrow();
  expect(lines).toEqual([]);
}

/** A page of `client` with its books, watched as the binding watches it. */
function bookedPage(start: Pick<Seed, "update">, client = PAGE) {
  const page = new Writer(client, start);
  const books = new Books();
  const watch = watchCarry(page.doc, books);
  return { books, page, watch };
}

/**
 * A list item `item-<name>` holding a paragraph `para-<name>` that reads `text`, written straight
 * into Yjs: the rows of the log's bound hold more items than a ProseMirror diff writes quickly,
 * and the carry reads only node names and block ids.
 */
function rawItem(name: string, text: string): Y.XmlElement {
  const item = new Y.XmlElement("list_item");
  item.setAttribute("blockId", `item-${name}`);
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.setAttribute("blockId", `para-${name}`);
  const content = new Y.XmlText();
  content.insert(0, text);
  paragraph.insert(0, [content]);
  item.insert(0, [paragraph]);
  return item;
}

/** A seed of two lists written straight into Yjs: `count` items `0`, `1`, …, then `others`. */
function rawSeed(count: number, others: readonly [string, string][]): Pick<Seed, "update"> {
  const ydoc = new Y.Doc();
  ydoc.clientID = SEED;
  const first = new Y.XmlElement("bullet_list");
  first.setAttribute("blockId", "list-1");
  first.insert(
    0,
    Array.from({ length: count }, (_, index) => rawItem(`${index}`, `${index}`))
  );
  const second = new Y.XmlElement("bullet_list");
  second.setAttribute("blockId", "list-2");
  second.insert(
    0,
    others.map(([name, text]) => rawItem(name, text))
  );
  ydoc.getXmlFragment("prosemirror").insert(0, [first, second]);
  const update = Y.encodeStateAsUpdate(ydoc);
  ydoc.destroy();
  return { update };
}

/** The list `index` (0 or 1) of a document `rawSeed` began. */
function rawList(doc: Y.Doc, index: number): Y.XmlElement {
  const list = doc.getXmlFragment("prosemirror").get(index);
  if (!(list instanceof Y.XmlElement)) throw new Error(`no list ${index}`);
  return list;
}

/** Writes `edit` into `writer`'s document straight through Yjs, as the binding's origin does. */
function writeRaw(writer: Writer, edit: (doc: Y.Doc) => void): void {
  writer.doc.transact(() => edit(writer.doc), ySyncPluginKey);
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

test("carries through a captured SyncStep2", () => {
  // This is a ygo room's captured reconnect, not Yjs's encodeStateAsUpdate standing in for it.
  const capture = readCapture(SYNC_STEP2_CAPTURE);
  expect(
    capture.pages.B.frames.some(
      (frame) => frame.direction === "in" && frame.fate === "released" && frame.step === "step2"
    )
  ).toBe(true);
  expect(
    capture.pages.B.frames.some((frame) => frame.direction === "out" && frame.fate === "never sent")
  ).toBe(true);
  expectRecordCarried(SYNC_STEP2_CAPTURE, "KTARGET", TYPED_ITEM);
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
    test(`a writer that Tabs one item before it sees the page's typing and the other after, in ${delivery}: the first item's x is carried and the second keeps its y`, () => {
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

  for (const delivery of ["separate frames", "one catch-up batch", "one SyncStep2"] as const) {
    test(`the page deletes a body cell's z and types xz, and a writer that missed both promotes the row, through ${delivery}: the page's new z matches the copy of the old one, so x is not carried (case 6)`, () => {
      const table = seed("Peer\n\n| H1 | H2 |\n| --- | --- |\n| z | A2 |\n| C1 | C2 |");
      const [header, cell, c2] = ["H1", "z", "C2"].map((text) => textblockId(table.doc, text));
      const { books, page, watch } = bookedPage(table);
      const alice = new Writer(ALICE, table);
      const room = new Writer(SERVER, table);
      page.write(deleteAt(cell, 0));
      expect(books.log.characters(cell)).toHaveLength(1);
      page.write(typing(cell, "xz"));
      room.receive(page.flush());
      alice.write(typing(c2, "!")).write(promote(header));
      deliver(page, room, alice.flush(), delivery);
      expect(watch.plans).toEqual([]);
      expect(textOf(elementById(page.doc, cell))).toBe("z");
    });
  }

  /** A table whose header cell and first body cell both read `z`, and their block ids. */
  function twoZs() {
    const table = seed("Peer\n\n| z | H2 |\n| --- | --- |\n| z | A2 |\n| C1 | C2 |");
    const [header, cell] = textblockIds(table.doc, "z");
    return { cell, header, table };
  }

  test("a header that keeps a z, and the page's deleted body z typed again after an x: the header reads xz", () => {
    const { cell, header, table } = twoZs();
    const { page, watch } = bookedPage(table);
    const alice = new Writer(ALICE, table);
    page.write(deleteAt(cell, 0)).write(typing(cell, "xz"));
    page.flush();
    alice.write(promote(header));
    page.receive(alice.flush());
    expect(resultText(page, watch, cell)).toBe("xz");
  });

  test("a header that keeps a z, and the page's body z deleted and not typed again: the header keeps its z, the deleted character back (case 7)", () => {
    const { cell, header, table } = twoZs();
    const { books, page, watch } = bookedPage(table);
    const alice = new Writer(ALICE, table);
    page.write(deleteAt(cell, 0));
    expect(books.log.characters(cell)).toHaveLength(1);
    page.flush();
    alice.write(promote(header));
    resetCarryWork();
    page.receive(alice.flush());
    expect(carryWork.passed).toBe(1);
    expect(watch.plans).toEqual([]);
    expect(textOf(elementById(page.doc, cell))).toBe("z");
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

  test("case 2: the page's xy, whose x the writer deleted before it promoted, beside a y the promotion kept", () => {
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
      // whose y then bounds the page's x. Without it, x is carried, as where the writer Tabs Q
      // before it sees the page's typing.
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

  test("case 6: a delete, a retype of the same character and a stale replacement lose the x", () => {
    const list = seed("- A\n- z\n");
    const unit = textblockId(list.doc, "z");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write(deleteAt(unit, 0)).write(typing(unit, "xz"));
    page.flush();
    alice.write(tab(unit));
    page.receive(alice.flush());
    expect(watch.plans).toEqual([]);
    expect(textOf(elementById(page.doc, unit))).toBe("z");
  });

  test("case 7: a character the promotion kept, beside the page's logged delete of an equal one, stays", () => {
    // The promotion's diff of `Hz` into the body's `z` keeps the header's `z` as its suffix.
    const table = seed("Peer\n\n| Hz | H2 |\n| --- | --- |\n| z | A2 |\n| C1 | C2 |");
    const [header, cell] = ["Hz", "z"].map((text) => textblockId(table.doc, text));
    const { books, page, watch } = bookedPage(table);
    const alice = new Writer(ALICE, table);
    page.write(deleteAt(cell, 0));
    expect(books.log.characters(cell)).toHaveLength(1);
    page.flush();
    alice.write(promote(header));
    resetCarryWork();
    page.receive(alice.flush());
    expect(carryWork.alignments).toBe(1);
    expect(watch.plans).toEqual([]);
    expect(liveCharacters(page.doc, cell).map(({ id, text }) => [text, id.client])).toEqual([
      ["z", SEED],
    ]);
  });

  for (const delivery of ["one catch-up batch", "one SyncStep2"] as const) {
    test(`case 8 in one merged frame, ${delivery}: c's fresh z, typed after her copy, is no copy of the page's logged delete, and the item reads azb`, () => {
      const list = seed("- A\n- azb\n");
      const unit = textblockId(list.doc, "azb");
      const { page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      const room = new Writer(SERVER, list);
      page.write(deleteAt(unit, 1));
      const deleted = page.flush();
      room.receive(deleted);
      alice
        .receive(deleted)
        .write(tab(unit))
        .write(typing(unit, "z", 1));
      const fresh = characterId(alice.doc, unit, "z", ALICE);
      deliver(page, room, alice.flush(), delivery);
      expect(watch.plans).toEqual([]);
      expect(characterId(page.doc, unit, "z", ALICE)).toEqual(fresh);
      expect(textOf(elementById(page.doc, unit))).toBe("azb");
    });
  }

  test("case 8 needs one merged frame: in separate frames the copy explains nothing, and c's later z stays", () => {
    const list = seed("- A\n- azb\n");
    const unit = textblockId(list.doc, "azb");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write(deleteAt(unit, 1));
    alice
      .receive(page.flush())
      .write(tab(unit))
      .write(typing(unit, "z", 1));
    page.receive(alice.flush());
    expect(watch.plans).toEqual([]);
    expect(textOf(elementById(page.doc, unit))).toBe("azb");
  });

  for (const [time, expected] of [
    [59_999, "ab"],
    [60_000, "azb"],
  ] as const) {
    test(`case 8: a stale copy that still holds the deleted z, ${time < 60_000 ? "within the entry's 60 s, has it deleted" : "after them, brings it back as at main"}`, () => {
      const list = seed("- A\n- azb\n");
      const unit = textblockId(list.doc, "azb");
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      page.write(deleteAt(unit, 1));
      page.flush();
      alice.write(tab(unit));
      books.time = time;
      page.receive(alice.flush());
      expect(resultText(page, watch, unit)).toBe(expected);
      expect(watch.plans.map(({ plan }) => plan.deletes)).toEqual(
        time < 60_000
          ? [[{ id: characterId(alice.doc, unit, "z", ALICE), kind: "fresh-character", length: 1 }]]
          : []
      );
    });
  }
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

describe("a collected copy token stands only for a page letter the frame that brought it deleted", () => {
  // Alice types y at the end of her copy and deletes it, so the room collects it and Carol's page
  // reads it as a letter whose content is gone.
  for (const [delivery, kept] of [
    ["offline, and gets Alice's writes in her reconnect's answer, as ygo cuts it", true],
    [
      "and the room gets it before Alice's writes, in one merged frame, through the room relay",
      false,
    ],
  ] as const) {
    test(`Carol types x at the end of B ${delivery}; Alice, who never had x, Tabs B, types y after it and deletes it: x is ${kept ? "carried, since no delete set of the answer names it" : "lost, as at main, since the room's frame names it among its deletes"}`, async () => {
      await withRoom("- A\n- B\n", { carol: true, relay: "room" }, async (room) => {
        const { alice, carol } = room;
        if (carol === undefined) throw new Error("the room has no third page");
        const unit = textblockId(alice.view.state.doc, "B");
        if (kept) room.disconnect(carol);
        typesAs(carol.view, unit, 1, "x", "human:carol");
        caretAt(alice.view, positionIn(alice.view.state.doc, unit));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
        typesAs(alice.view, unit, 1, "y", "human:alice");
        const at = positionIn(alice.view.state.doc, unit, 1);
        alice.view.dispatch(alice.view.state.tr.delete(at, at + 1));
        if (kept) {
          room.sync();
          await room.settle();
          room.reconnect(carol);
        } else {
          room.send(carol);
          room.send(alice, true);
        }
        await room.settle();
        for (const doc of [alice.doc, room.bob.doc, carol.doc, room.server]) {
          expect(textOf(elementById(doc, unit))).toBe(kept ? "Bx" : "B");
        }
      });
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

/**
 * The page types into the top-level paragraph Alpha, and another writer, unseen by it, moves
 * Alpha past the list below it with the outliner's Alt-Down: a cut and a paste, outside any list
 * item or row. Answers the page's plans, and checks that it kept no pending record.
 */
function topLevelOutlinerMove(): Planned[] {
  const doc = seed("Alpha\n\n- L\n\nGamma");
  const alpha = textblockId(doc.doc, "Alpha");
  const { books, page, watch } = bookedPage(doc);
  const alice = new Writer(ALICE, doc);
  page.write(typing(alpha, "x"));
  page.flush();
  alice.writeSteps(altMove(alpha, 1));
  resetCarryWork();
  page.receive(alice.flush());
  expect(textOf(elementById(page.doc, alpha))).toBe("Alpha");
  expect(carryWork.passed).toBe(1);
  expect(watch.kept).toEqual([]);
  expect(books.pending.size).toBe(0);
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

  test("a top-level paragraph moved by the outliner plans nothing", () => {
    expect(topLevelOutlinerMove()).toEqual([]);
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
    expect(carryWork).toEqual({
      alignments: 0,
      carried: [],
      explained: [],
      logBlocks: 0,
      logCompared: 0,
      logScanned: 0,
      passed: 0,
      refused: [],
      scanned: 0,
      spared: [],
      walked: 0,
      withheld: [],
    });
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

  test("with entries in the page's log and a pending record, a transaction that touches none of them returns before walking any item", () => {
    const list = seed("- A\n- B\n- Exy\n- C\n- D\n");
    const [a, c, d, exy] = ["A", "C", "D", "Exy"].map((text) => textblockId(list.doc, text));
    const aItem = itemId(list.doc, "A");
    const dItem = itemId(list.doc, "D");
    const { books, page } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    page.write(deleteAt(exy, 1)).write(deleteItem(d)).write(typing(c, "KEPT"));
    alice.receive(page.flush());
    carol.write(deleteItem(c));
    page.receive(carol.flush());
    expect(books.log.characters(exy)).toHaveLength(1);
    expect(books.log.element(dItem)).toBeDefined();
    expect(books.pending.record(c)).toBeDefined();
    const passes = (writer: Writer, write: () => void): number => {
      resetCarryWork();
      write();
      page.receive(writer.flush());
      return carryWork.passed;
    };
    expect(passes(alice, () => alice.write(typing(a, "y")))).toBe(0);
    expect(carryWork.walked).toBe(0);
    expect(carryWork.alignments).toBe(0);
    // One that writes a logged block id onto an existing element.
    const writesLoggedId = () =>
      writeRaw(alice, (doc) => elementById(doc, aItem).setAttribute("blockId", dItem));
    expect(passes(alice, writesLoggedId)).toBe(1);
    // One that copies a character the page deliberately deleted: a stale Tab of its item.
    expect(passes(carol, () => carol.write(tab(exy)))).toBe(1);
    // One that gives a lone paragraph the block id of a pending record's unit, pasted by the
    // writer whose cut freed it.
    const paragraph = schema.nodes.paragraph.create({ blockId: c }, schema.text("C"));
    const pastesUnitId = () =>
      carol.write((state) => state.tr.insert(state.doc.content.size, paragraph).doc);
    expect(passes(carol, pastesUnitId)).toBe(1);
  });
});

describe("two writers replace one element", () => {
  /**
   * Alice and Carol each make their edit unseen by the other, and every writer then takes the
   * other's frames; Bob, the page, typed nothing. Each page keeps its books, and no page plans
   * anything, so no page deletes another's copy or a row, and all three read what `main` reads.
   */
  function race(markdown: string, edits: (list: Seed) => [Change, Change]): Writer {
    const list = seed(markdown);
    const [alice, carol] = edits(list);
    const writers = [ALICE, CAROL, PAGE].map((client) => new Writer(client, list));
    const watches = writers.map((writer) => watchCarry(writer.doc, new Books()));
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

  test("the page's own outliner drag beside a remote Tab: no page deletes the other's copy", () => {
    const list = seed("- A\n- B\n- C\n");
    const c = textblockId(list.doc, "C");
    const cItem = itemId(list.doc, "C");
    const pages = [bookedPage(list, PAGE), bookedPage(list, ALICE)];
    const [mine, theirs] = pages;
    mine.page.writeSteps(dragTo(c, 0));
    theirs.page.write(tab(c));
    const [fromMine, fromTheirs] = pages.map(({ page }) => page.flush());
    mine.page.receive(fromTheirs);
    theirs.page.receive(fromMine);
    for (const { watch } of pages) {
      expect(watch.mutated).toBe(false);
      expect(watch.plans).toEqual([]);
    }
    const trees = pages.map(({ page }) => page.doc.getXmlFragment("prosemirror").toJSON());
    expect(new Set(trees).size).toBe(1);
    expect(holders(mine.page.doc, cItem)).toBe(2);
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

  test("the API's retype of the list", async () => {
    expectCarried(
      await carryInRoom(TAB_LIST, LIST_TYPISTS[1], apiRetypes, "the typing first", "sender")
    );
  });

  test("not a top-level paragraph moved by the API", () => {
    expect(topLevelMove()).toEqual([]);
  });

  /**
   * The page types into `unitText`'s textblock while another writer, unseen by it, moves the
   * block with a cut and a paste the page receives as two frames: the cut keeps a pending record
   * and the paste carries the page's typing, which at `main` is lost.
   */
  function carriesThroughCutAndPaste(
    markdown: string,
    unitText: string,
    move: (unit: string) => Steps
  ) {
    const list = seed(markdown);
    const unit = textblockId(list.doc, unitText);
    const { books, page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write(typing(unit, "KEPT"));
    page.flush();
    alice.writeSteps(move(unit));
    const frames = alice.flush();
    expect(frames).toHaveLength(2);
    page.receive(frames);
    expect(watch.kept.map(({ unitBlockId }) => unitBlockId)).toEqual([unit]);
    expect(books.pending.size).toBe(0);
    const planned = onlyPlan(watch);
    expect(planned.plan.taken).toEqual([unit]);
    expect(textOf(elementById(documentOf(planned.state), unit))).toBe(unitText);
    expect(textOf(elementById(carried(planned), unit))).toBe(`${unitText}KEPT`);
  }

  test("the outliner's drag of an item, a cut and a paste", () => {
    carriesThroughCutAndPaste("- A\n- B\n- C\n", "B", (unit) => dragTo(unit, 3));
  });

  test("the outliner's Alt-Up of an item, a cut and a paste", () => {
    carriesThroughCutAndPaste("- A\n- B\n- C\n", "B", (unit) => altMove(unit, -1));
  });

  test("the outliner's Alt-Down of an item, a cut and a paste", () => {
    carriesThroughCutAndPaste("- A\n- B\n- C\n", "B", (unit) => altMove(unit, 1));
  });

  test("not a top-level paragraph moved by the outliner", () => {
    expect(topLevelOutlinerMove()).toEqual([]);
  });
});

describe("the page's own deletes", () => {
  describe("the page deleted a, y and z of xyazw, which a stale outliner move cuts and pastes in two transactions", () => {
    const MOVES: readonly (readonly [string, (unit: string) => Steps])[] = [
      ["drag", (unit) => dragTo(unit, 0)],
      ["Alt-Up", (unit) => altMove(unit, -1)],
    ];
    for (const [move, steps] of MOVES) {
      for (const delivery of ["separate frames", "one catch-up batch", "one SyncStep2"] as const) {
        test(`the outliner's ${move}, delivered as ${delivery}: the paste reads xw`, () => {
          const list = seed("- A\n- B\n- xyazw\n");
          const unit = textblockId(list.doc, "xyazw");
          const { page, watch } = bookedPage(list);
          const alice = new Writer(ALICE, list);
          const room = new Writer(SERVER, list);
          page.write(deleteAt(unit, 2));
          page.write(deleteAt(unit, 1));
          page.write(deleteAt(unit, 1));
          room.receive(page.flush());
          expect(textOf(elementById(page.doc, unit))).toBe("xw");
          alice.writeSteps(steps(unit));
          const frames = alice.flush();
          expect(frames).toHaveLength(2);
          deliver(page, room, frames, delivery);
          expect(resultText(page, watch, unit)).toBe("xw");
        });
      }
    }
  });

  test("a seeded character of X the page deliberately deleted, which a Tab's stale copy holds, is deleted in the copy", () => {
    const list = seed("- A\n- Xyz\n");
    const unit = textblockId(list.doc, "Xyz");
    const { books, page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write(deleteAt(unit, 1));
    expect(books.log.characters(unit).map(({ content }) => content)).toEqual(["y"]);
    alice.write(tab(unit));
    const copied = characterId(alice.doc, unit, "y", ALICE);
    page.receive(alice.flush());
    const planned = onlyPlan(watch);
    expect(planned.plan).toMatchObject({ attributes: [], blocks: [], units: [] });
    expect(planned.plan.deletes).toEqual([{ id: copied, kind: "fresh-character", length: 1 }]);
    expect(textOf(elementById(documentOf(planned.state), unit))).toBe("Xyz");
    expect(textOf(elementById(carried(planned), unit))).toBe("Xz");
  });

  /** The page deletes item C, and a writer that did not see the delete Tabs it 59.999 s later. */
  function tabOfADeletedItem() {
    const list = seed("- A\n- B\n- C\n");
    const c = textblockId(list.doc, "C");
    const cItem = itemId(list.doc, "C");
    const { books, page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write(deleteItem(c));
    expect(books.log.element(cItem)).toEqual({ at: 0, blockId: cItem });
    alice.write(tab(c));
    const copy = elementItemId(alice.doc, cItem);
    books.time = 59_999;
    page.receive(alice.flush());
    return { alice, c, cItem, copy, page, watch };
  }

  test("a seeded list item the page deliberately deleted, which a Tab copied within 60 s, is deleted", () => {
    const { cItem, copy, watch } = tabOfADeletedItem();
    const planned = onlyPlan(watch);
    expect(planned.plan).toMatchObject({ attributes: [], blocks: [], units: [] });
    expect(planned.plan.deletes).toEqual([{ id: copy, kind: "paste", length: 1 }]);
    expect(holders(documentOf(planned.state), cItem)).toBe(1);
    expect(holders(carried(planned), cItem)).toBe(0);
  });

  test("the guard: a new copy of the item, while a live element held its block id before the transaction, is left alone", () => {
    const { alice, c, cItem, page, watch } = tabOfADeletedItem();
    // The page has not written the first plan: Alice's Tab copy is live when her Shift-Tab of it
    // replaces it with another copy.
    expect(holders(page.doc, cItem)).toBe(1);
    alice.write(shiftTab(c));
    page.receive(alice.flush());
    expect(watch.plans).toHaveLength(1);
    expect(holders(page.doc, cItem)).toBe(1);
  });

  /**
   * The page lifts N out of X with Shift-Tab, types into N, then deletes X; 30 s later a writer
   * that saw neither edit replaces the list that holds them, so its copy of X holds a copy of N.
   * The paste guard deletes only what the page deleted: the copy of X stays, as at `main`, and N
   * with it keeps its text and the page's typing after the lift.
   */
  const STALE_REPLACEMENTS: readonly (readonly [string, (p: string) => Change])[] = [
    ["a Tab of P", (p) => tab(p)],
    ["a retype of the list", () => retypeList],
  ];
  for (const [name, replace] of STALE_REPLACEMENTS) {
    test(`a copy of a deleted item holding an item the page lifted out of it is left, the lifted item with it, after ${name}`, () => {
      const list = seed("- A\n- P\n  - X\n    - N\n");
      const [p, x, n] = ["P", "X", "N"].map((text) => textblockId(list.doc, text));
      const [xItem, nItem] = ["X", "N"].map((text) => itemId(list.doc, text));
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      page.write(shiftTab(n));
      page.write(typing(n, "MORE"));
      page.write(deleteItem(x));
      expect(books.log.element(xItem)).toEqual({ at: 0, blockId: xItem });
      expect(books.log.element(nItem)).toBeUndefined();
      alice.write(replace(p));
      books.time = 30_000;
      page.receive(alice.flush());
      const result = carried(onlyPlan(watch));
      expect(holders(result, nItem)).toBe(1);
      expect(textOf(elementById(result, n))).toBe("NMORE");
      expect(holders(result, xItem)).toBe(1);
    });

    test(`inside that left copy, the copies of items the page deleted, holding nothing unlogged, are deleted, after ${name}`, () => {
      const list = seed("- A\n- P\n  - X\n    - D\n    - E\n    - N\n");
      const [p, x, n] = ["P", "X", "N"].map((text) => textblockId(list.doc, text));
      const [xItem, dItem, eItem, nItem] = ["X", "D", "E", "N"].map((text) =>
        itemId(list.doc, text)
      );
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      page.write(shiftTab(n));
      page.write(typing(n, "MORE"));
      page.write(deleteItem(textblockId(list.doc, "D")));
      page.write(deleteItem(x));
      for (const item of [xItem, dItem, eItem]) {
        expect(books.log.element(item)).toEqual({ at: 0, blockId: item });
      }
      expect(books.log.element(nItem)).toBeUndefined();
      alice.write(replace(p));
      books.time = 30_000;
      page.receive(alice.flush());
      const planned = onlyPlan(watch);
      expect(planned.plan.deletes).toEqual(
        [dItem, eItem].map((item) => ({
          id: elementItemId(alice.doc, item),
          kind: "paste",
          length: 1,
        }))
      );
      const result = carried(planned);
      expect(holders(result, xItem)).toBe(1);
      expect(textOf(elementById(result, x))).toBe("X");
      expect(holders(result, nItem)).toBe(1);
      expect(textOf(elementById(result, n))).toBe("NMORE");
      expect(holders(result, dItem)).toBe(0);
      expect(holders(result, eItem)).toBe(0);
    });
  }

  /** The page deletes E, the only item of P's nested list, and a writer that saw no delete
   *  replaces P: its copy of P holds a copy of E. ProseMirror fills the emptied list with a new
   *  item, which y-prosemirror writes into E's element: only E's block id leaves the page. */
  for (const [name, replace] of STALE_REPLACEMENTS) {
    for (const deleteFirst of [true, false]) {
      const order = deleteFirst ? "the page's delete first" : "the replacement first";
      test(`the only item of a nested list the page deleted stays deleted after ${name}, ${order}`, () => {
        const list = seed("- A\n- P\n  - E\n");
        const [p, e] = ["P", "E"].map((text) => textblockId(list.doc, text));
        const eItem = itemId(list.doc, "E");
        const { books, page, watch } = bookedPage(list);
        const alice = new Writer(ALICE, list);
        alice.write(replace(p));
        let result: Y.Doc;
        if (deleteFirst) {
          page.write(deleteItem(e));
          expect(books.log.element(eItem)).toEqual({ at: 0, blockId: eItem });
          books.time = 30_000;
          page.receive(alice.flush());
          const planned = onlyPlan(watch);
          const copy = elementItemId(alice.doc, eItem);
          expect(planned.plan.deletes).toEqual([{ id: copy, kind: "paste", length: 1 }]);
          result = carried(planned);
        } else {
          page.receive(alice.flush());
          page.write(deleteItem(e));
          result = page.doc;
        }
        expect(holders(result, eItem)).toBe(0);
        expect(holders(result, e)).toBe(0);
      });
    }
  }

  test("a seeded body row the page deliberately deleted while another page's header delete promoted it plans nothing, and its text stays the header's", () => {
    const table = seed("Peer\n\n| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |");
    const [header, a1, a2] = ["H1", "A1", "A2"].map((text) => textblockId(table.doc, text));
    const { books, page, watch } = bookedPage(table);
    const alice = new Writer(ALICE, table);
    page.write(deleteRow(a1));
    expect(books.log.size).toBe(1);
    alice.write(promote(header));
    resetCarryWork();
    page.receive(alice.flush());
    expect(carryWork.passed).toBe(1);
    expect(watch.plans).toEqual([]);
    expect(watch.kept).toEqual([]);
    expect(textOf(elementById(page.doc, a1))).toBe("A1");
    expect(textOf(elementById(page.doc, a2))).toBe("A2");
  });
});

describe("sequential edits keep their text", () => {
  for (const [name, text, offset, length, fixed] of [
    ["Helllo fixed to Hello", "Helllo", 3, 1, "Hello"],
    ["I saw  the cat with one of its two spaces deleted", "I saw  the cat", 5, 1, "I saw the cat"],
  ] as const) {
    for (const [when, time] of [
      ["within the entry's 60 s", 59_999],
      ["minutes later", 300_000],
    ] as const) {
      test(`${name}, then another page's Tab of the item, which has the fix, ${when}: the copy reads ${fixed}, and the page deletes nothing`, () => {
        const list = seed(`- A\n- ${text}\n`);
        const unit = textblockId(list.doc, text);
        const { books, page, watch } = bookedPage(list);
        const alice = new Writer(ALICE, list);
        page.write(deleteAt(unit, offset, length));
        alice.receive(page.flush()).write(tab(unit));
        books.time = time;
        expect(books.log.characters(unit)).toHaveLength(time < 60_000 ? length : 0);
        resetCarryWork();
        page.receive(alice.flush());
        expect(carryWork.passed).toBe(time < 60_000 ? 1 : 0);
        expect(watch.plans).toEqual([]);
        expect(textOf(elementById(page.doc, unit))).toBe(fixed);
      });
    }
  }
});

describe("a restored character retires its entry", () => {
  for (const kind of UNDO_KINDS) {
    test(`a character deleted, undone, then x typed after it, then a peer's Tab, through ${kind}: zx stays`, () => {
      const list = seed("- A\n- z\n");
      const unit = textblockId(list.doc, "z");
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      const edits = undoable(page, kind);
      edits.write(deleting(unit, 0));
      expect(books.log.characters(unit)).toHaveLength(1);
      edits.undo();
      expect(books.log.characters(unit)).toEqual([]);
      edits.write((state) => state.tr.insertText("x", positionIn(state.doc, unit)));
      alice.write(tab(unit));
      page.receive(alice.flush());
      expect(resultText(page, watch, unit)).toBe("zx");
      expect(books.log.characters(unit)).toEqual([]);
    });

    test(`a character deleted, undone and redone, then a peer's Tab, through ${kind}: the Redo deletes it again, and the copy's is deleted`, () => {
      const list = seed("- A\n- azb\n");
      const unit = textblockId(list.doc, "azb");
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      const edits = undoable(page, kind);
      edits.write(deleting(unit, 1));
      edits.undo();
      expect(books.log.characters(unit)).toEqual([]);
      edits.redo();
      expect(books.log.characters(unit).map(({ content }) => content)).toEqual(["z"]);
      alice.write(tab(unit));
      const copied = characterId(alice.doc, unit, "z", ALICE);
      page.receive(alice.flush());
      const planned = onlyPlan(watch);
      expect(planned.plan.deletes).toEqual([{ id: copied, kind: "fresh-character", length: 1 }]);
      expect(textOf(elementById(carried(planned), unit))).toBe("ab");
    });

    test(`a run of characters deleted and undone, which the Undo recreates with new ids, through ${kind}: every entry retires before a peer's Tab`, () => {
      const list = seed("- A\n- I saw the cat\n");
      const unit = textblockId(list.doc, "I saw the cat");
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      const edits = undoable(page, kind);
      edits.write(deleting(unit, 6, 4));
      expect(books.log.characters(unit).map(({ content }) => content)).toEqual([..."the "]);
      edits.undo();
      expect(books.log.characters(unit)).toEqual([]);
      alice.write(tab(unit));
      page.receive(alice.flush());
      expect(watch.plans).toEqual([]);
      expect(textOf(elementById(page.doc, unit))).toBe("I saw the cat");
    });

    test(`a z the page deletes and restores by Undo, while a writer that saw only the delete Tabs and types a fresh z, through ${kind}: the item reads azb`, () => {
      const list = seed("- A\n- azb\n");
      const unit = textblockId(list.doc, "azb");
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      const edits = undoable(page, kind);
      edits.write(deleting(unit, 1));
      alice.receive(page.flush());
      edits.undo();
      expect(books.log.characters(unit)).toEqual([]);
      page.flush();
      alice.write(tab(unit)).write(typing(unit, "z", 1));
      page.receiveMerged(alice.flush());
      expect(watch.plans).toEqual([]);
      expect(textOf(elementById(page.doc, unit))).toBe("azb");
    });
  }

  test("the middle l of Helllo deleted and restored through ProseMirror's history: its entry retires", () => {
    const list = seed("- A\n- Helllo\n");
    const unit = textblockId(list.doc, "Helllo");
    const { books, page } = bookedPage(list);
    const edits = undoable(page, "ProseMirror's history");
    edits.write(deleting(unit, 3));
    expect(books.log.characters(unit).map(({ content }) => content)).toEqual(["l"]);
    edits.undo();
    expect(books.log.characters(unit)).toEqual([]);
    expect(textOf(elementById(page.doc, unit))).toBe("Helllo");
  });

  test("the middle l of Helllo deleted by its item and put back by a ProseMirror insert, which the binding writes among the equal characters between other neighbours: its entry retires", () => {
    const list = seed("- A\n- Helllo\n");
    const unit = textblockId(list.doc, "Helllo");
    const { books, page } = bookedPage(list);
    const seeded = liveCharacters(page.doc, unit).map(({ id }) => id);
    writeRaw(page, (doc) => {
      const text = elementById(doc, unit).get(0);
      if (!(text instanceof Y.XmlText)) throw new Error("Helllo holds no text");
      text.delete(3, 1);
    });
    const [entry] = books.log.characters(unit);
    expect(entry).toMatchObject({ after: seeded[4], before: seeded[2], content: "l" });
    page.write(typing(unit, "l", 3));
    const restored = liveCharacters(page.doc, unit);
    // The diff puts the l after the last of the equal ones: between other neighbours.
    expect(restored.map(({ id }) => id.client)).toEqual([SEED, SEED, SEED, SEED, PAGE, SEED]);
    expect(books.log.characters(unit)).toEqual([]);
  });

  test("the page deletes the b of xb and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b; Alice, who has Carol's c, Tabs: her copy's b, in the deleted b's look, stands for the page's b, which is not carried, and the item reads xbc", () => {
    const list = seed("- A\n- xb\n");
    const unit = textblockId(list.doc, "xb");
    // Yjs orders inserts after the same item by client, the lower first: Carol's c before the
    // page's b.
    const { books, page, watch } = bookedPage(list, LATER_PAGE);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    page.write(deleteAt(unit, 1));
    expect(books.log.characters(unit).map(({ content }) => content)).toEqual(["b"]);
    page.write(typingStrong(unit, "b"));
    expect(books.log.characters(unit)).toEqual([]);
    carol.write(typing(unit, "c"));
    const carols = carol.flush();
    alice.receive(carols).write(tab(unit));
    page.receive(carols);
    expect(liveCharacters(page.doc, unit).map(({ text }) => text)).toEqual(["x", "c", "b"]);
    page.receive(alice.flush());
    expect(resultText(page, watch, unit)).toBe("xbc");
  });

  /**
   * Carol types b after x, and the page deletes it and types b again at its place, strong; Carol,
   * unseen, types c at the end, which Yjs orders before the page's b. Then `typist` types a new b
   * before the c, which reaches the page in one frame with Alice's Tab; Alice saw the page's
   * delete where `sawDelete`. Answers what the room read with every edit but the Tab, and what the
   * page, Alice, Carol and the room read once the page's plan is written.
   */
  function newBBesideARetypedB(typist: "Carol" | "Alice", sawDelete: boolean) {
    const list = seed("- A\n- x\n");
    const unit = textblockId(list.doc, "x");
    // Yjs orders inserts after the same item by client, the lower first: Carol's c before the
    // page's b.
    const { books, page, watch } = bookedPage(list, LATER_PAGE);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    const room = new Writer(SERVER, list);
    carol.write(typing(unit, "b"));
    const carolsB = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsB);
    page.write(deleteAt(unit, 1));
    expect(books.log.characters(unit).map(({ content }) => content)).toEqual(["b"]);
    const deleted = page.flush();
    if (sawDelete) alice.receive(deleted);
    room.receive(deleted);
    page.write(typingStrong(unit, "b"));
    expect(books.log.characters(unit)).toEqual([]);
    room.receive(page.flush());
    carol.write(typing(unit, "c"));
    const carolsC = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsC);
    expect(liveCharacters(page.doc, unit).map(({ text }) => text)).toEqual(["x", "c", "b"]);
    const writer = typist === "Carol" ? carol : alice;
    writer.write(typing(unit, "b", textOf(elementById(writer.doc, unit)).indexOf("c")));
    const newB = writer.flush();
    if (writer === carol) alice.receive(newB);
    room.receive(newB);
    const withoutTab = textOf(elementById(room.doc, unit));
    alice.write(tab(unit));
    const tabbed = alice.flush();
    room.receive(tabbed);
    page.receiveMerged([...newB, ...tabbed]);
    return { reads: textsOf(resultDocs(page, watch, [alice, carol, room]), unit), withoutTab };
  }

  test("Carol types b after x, and the page deletes it, which Alice sees, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, then a second b before her c, which Alice has and the page has not; Alice Tabs, and the page gets her Tab and Carol's second b in one frame: her copy's b, in the deleted b's look, is Carol's second b, so the page's b is carried and every page reads xbcb", () => {
    const { reads, withoutTab } = newBBesideARetypedB("Carol", true);
    expect(withoutTab).toBe("xbcb");
    expect(reads).toEqual(["xbcb", "xbcb", "xbcb", "xbcb"]);
  });

  test("Carol types b after x, and the page deletes it, which Alice sees, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b; Alice types a b of her own before the c and Tabs, and the page gets both in one frame: her copy's b, in the deleted b's look, is her own new b, so the page's b is carried and every page reads xbcb", () => {
    const { reads, withoutTab } = newBBesideARetypedB("Alice", true);
    expect(withoutTab).toBe("xbcb");
    expect(reads).toEqual(["xbcb", "xbcb", "xbcb", "xbcb"]);
  });

  test("Carol types b after x, and the page deletes it, which Alice does not see, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, then a second b before her c, which Alice has and the page has not; Alice Tabs, and the page gets her Tab and Carol's second b in one frame: her copy holds the deleted b and Carol's second b, one more than the frame brought, which stands for the page's b, so it is not carried and every page reads xbbc", () => {
    const { reads, withoutTab } = newBBesideARetypedB("Carol", false);
    expect(withoutTab).toBe("xbcb");
    expect(reads).toEqual(["xbbc", "xbbc", "xbbc", "xbbc"]);
  });

  /**
   * Carol types b after x, and the page deletes it, which Alice does not see, and types b again at
   * its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b,
   * and Alice, who has Carol's c, Tabs. Then Carol, who has not had the Tab, types a second b
   * before her c, which Alice never has, and the page gets it and the Tab in one frame. Carol,
   * whose page carries too, gets the page's edits and the Tab as `carolGets` says. Answers what
   * the room read with every edit but the Tab, and what the page, Alice, Carol and the room read
   * once each page's plan is written and every document has what the others hold.
   */
  function secondBAliceNeverHad(carolGets: "the edits, then the Tab" | "both in one frame") {
    const list = seed("- A\n- x\n");
    const unit = textblockId(list.doc, "x");
    // Yjs orders inserts after the same item by client, the lower first: Carol's c before the
    // page's b.
    const { books, page, watch } = bookedPage(list, LATER_PAGE);
    const carols = bookedPage(list, CAROL);
    const carol = carols.page;
    const alice = new Writer(ALICE, list);
    const room = new Writer(SERVER, list);
    carol.write(typing(unit, "b"));
    const carolsB = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsB);
    page.write(deleteAt(unit, 1));
    expect(books.log.characters(unit).map(({ content }) => content)).toEqual(["b"]);
    page.write(typingStrong(unit, "b"));
    expect(books.log.characters(unit)).toEqual([]);
    const edits = page.flush();
    room.receive(edits);
    carol.write(typing(unit, "c"));
    const carolsC = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsC);
    expect(liveCharacters(page.doc, unit).map(({ text }) => text)).toEqual(["x", "c", "b"]);
    alice.write(tab(unit));
    const tabbed = alice.flush();
    carol.write(typing(unit, "b", 2));
    const secondB = carol.flush();
    room.receive(secondB);
    const withoutTab = textOf(elementById(room.doc, unit));
    room.receive(tabbed);
    page.receiveMerged([...secondB, ...tabbed]);
    if (carolGets === "both in one frame") carol.receiveMerged([...edits, ...tabbed]);
    else carol.receive(edits).receive(tabbed);
    const written = (writer: Writer, { mutated, plans }: Watch): Y.Doc => {
      expect(mutated).toBe(false);
      expect(plans.length).toBeLessThanOrEqual(1);
      return plans.length === 0 ? documentOf(Y.encodeStateAsUpdate(writer.doc)) : carried(plans[0]);
    };
    const docs = [written(page, watch), alice.doc, written(carol, carols.watch), room.doc];
    for (const to of docs) {
      for (const from of docs) {
        if (to !== from) Y.applyUpdate(to, Y.encodeStateAsUpdate(from, Y.encodeStateVector(to)));
      }
    }
    return { reads: textsOf(docs, unit), withoutTab };
  }

  test("Carol types b after x, and the page deletes it, which Alice does not see, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, and Alice Tabs; Carol, who has not had the Tab, types a second b before her c, which Alice never has, and the page gets it and the Tab in one frame; Carol gets the page's edits and the Tab in one frame: the page cannot tell the copy's b, the deleted one's, from a copy of Carol's second b, so it carries its b, Carol carries hers, and every page reads xbbcb", () => {
    const { reads, withoutTab } = secondBAliceNeverHad("both in one frame");
    expect(withoutTab).toBe("xbcb");
    expect(reads).toEqual(["xbbcb", "xbbcb", "xbbcb", "xbbcb"]);
  });

  test("Carol types b after x, and the page deletes it, which Alice does not see, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, and Alice Tabs; Carol, who has not had the Tab, types a second b before her c, which Alice never has, and the page gets it and the Tab in one frame; Carol gets the page's edits, then the Tab: her page pairs her second b with the copy's b and carries nothing, the page carries its b, and every page reads xbcb", () => {
    const { reads, withoutTab } = secondBAliceNeverHad("the edits, then the Tab");
    expect(withoutTab).toBe("xbcb");
    expect(reads).toEqual(["xbcb", "xbcb", "xbcb", "xbcb"]);
  });

  /**
   * Runs `run` under the take before the narrowing: a letter the page typed again takes a spare
   * in the deleted letter's look whatever letters of that look the update brought into the
   * replaced element from other writers (`LookCounts.takeBeyond` keeping none).
   */
  function underTheOldTake<T>(run: () => T): T {
    const takeBeyond = LookCounts.prototype.takeBeyond;
    const oldTake = spyOn(LookCounts.prototype, "takeBeyond").mockImplementation(function (
      this: LookCounts,
      key,
      marks
    ) {
      return takeBeyond.call(this, key, marks, 0);
    });
    try {
      return run();
    } finally {
      oldTake.mockRestore();
    }
  }

  test("under the take before the narrowing (a control), Carol's second b reaching the page in the Tab's frame, Alice having seen the page's delete: her copy's b, Carol's second b, is taken for the page's b, which is not carried, and every page reads xbc where the narrowing reads xbcb", () => {
    const { reads } = underTheOldTake(() => newBBesideARetypedB("Carol", true));
    expect(reads).toEqual(["xbc", "xbc", "xbc", "xbc"]);
  });

  test("under the take before the narrowing (a control), Alice's own new b reaching the page in her Tab's frame, Alice having seen the page's delete: her copy's b, her own new b, is taken for the page's b, which is not carried, and every page reads xbc where the narrowing reads xbcb", () => {
    const { reads } = underTheOldTake(() => newBBesideARetypedB("Alice", true));
    expect(reads).toEqual(["xbc", "xbc", "xbc", "xbc"]);
  });

  test("under the take before the narrowing (a control), Carol's second b that Alice never had reaching the page in the Tab's frame, and Carol getting the page's edits and the Tab in one frame: the copy's b is taken for the page's b, which is not carried, and every page reads xbbc where the narrowing reads xbbcb", () => {
    const { reads } = underTheOldTake(() => secondBAliceNeverHad("both in one frame"));
    expect(reads).toEqual(["xbbc", "xbbc", "xbbc", "xbbc"]);
  });

  test("under the take before the narrowing (a control), Carol's second b that Alice never had reaching the page in the Tab's frame, and Carol getting the page's edits, then the Tab: the copy's b is taken for the page's b, which is not carried, and every page reads xbc where the narrowing reads xbcb", () => {
    const { reads } = underTheOldTake(() => secondBAliceNeverHad("the edits, then the Tab"));
    expect(reads).toEqual(["xbc", "xbc", "xbc", "xbc"]);
  });

  /**
   * Carol types b after x, and the page deletes it, which Alice sees, and types b again at its
   * place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, then a
   * second b before her c, which Alice has and the page has not. Alice moves the item by `move`, a
   * cut and a paste, and the page gets Carol's second b in one frame with the cut, or a frame
   * before it, as `secondB` says, and the paste a frame after the cut. Answers what the room read
   * with every edit but the move, and what the page, Alice, Carol and the room read once the
   * page's plan is written.
   */
  function newBBesideAMovedRetypedB(
    move: (unit: string) => Steps,
    secondB: "with the cut" | "a frame before the cut"
  ) {
    const list = seed("- A\n- x\n");
    const unit = textblockId(list.doc, "x");
    // Yjs orders inserts after the same item by client, the lower first: Carol's c before the
    // page's b.
    const { books, page, watch } = bookedPage(list, LATER_PAGE);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    const room = new Writer(SERVER, list);
    carol.write(typing(unit, "b"));
    const carolsB = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsB);
    page.write(deleteAt(unit, 1));
    const deleted = page.flush();
    for (const writer of [alice, room]) writer.receive(deleted);
    page.write(typingStrong(unit, "b"));
    expect(books.log.characters(unit)).toEqual([]);
    room.receive(page.flush());
    carol.write(typing(unit, "c"));
    const carolsC = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsC);
    expect(liveCharacters(page.doc, unit).map(({ text }) => text)).toEqual(["x", "c", "b"]);
    carol.write(typing(unit, "b", textOf(elementById(carol.doc, unit)).indexOf("c")));
    const newB = carol.flush();
    for (const writer of [alice, room]) writer.receive(newB);
    const withoutMove = textOf(elementById(room.doc, unit));
    alice.writeSteps(move(unit));
    const frames = alice.flush();
    expect(frames).toHaveLength(2);
    const [cut, paste] = frames;
    room.receive(frames);
    if (secondB === "with the cut") page.receiveMerged([...newB, cut]);
    else page.receive([...newB, cut]);
    expect(watch.kept.map(({ unitBlockId }) => unitBlockId)).toEqual([unit]);
    page.receive([paste]);
    return { reads: textsOf(resultDocs(page, watch, [alice, carol, room]), unit), withoutMove };
  }

  const MOVES: readonly (readonly [string, (unit: string) => Steps])[] = [
    ["Alt-Up", (unit) => altMove(unit, -1)],
    ["drag", (unit) => dragTo(unit, 0)],
  ];
  for (const [name, move] of MOVES) {
    test(`Carol types b after x, and the page deletes it, which Alice sees, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, then a second b before her c, which Alice has; Alice moves the item by the outliner's ${name}, a cut and a paste, and the page gets Carol's second b in one frame with the cut: the paste counts no letter the cut's frame brought, so her copy's b, in the deleted b's look, stands for the page's b, which is not carried, and every page reads xbc, as at main, where the run with no move reads xbcb and so does Carol's second b a frame before the cut`, () => {
      const { reads, withoutMove } = newBBesideAMovedRetypedB(move, "with the cut");
      expect(withoutMove).toBe("xbcb");
      expect(reads).toEqual(["xbc", "xbc", "xbc", "xbc"]);
    });

    test(`Carol types b after x, and the page deletes it, which Alice sees, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, then a second b before her c, which Alice has; Alice moves the item by the outliner's ${name}, a cut and a paste, and the page gets Carol's second b a frame before the cut: the alignment pairs it with her copy's b, so the paste carries the page's b and every page reads xbcb`, () => {
      const { reads, withoutMove } = newBBesideAMovedRetypedB(move, "a frame before the cut");
      expect(withoutMove).toBe("xbcb");
      expect(reads).toEqual(["xbcb", "xbcb", "xbcb", "xbcb"]);
    });
  }

  /**
   * Carol types b after x, and the page deletes it, which Alice sees, and types b again at its
   * place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, then a
   * second b before her c, which every page gets. Carol deletes her second b, which the page and
   * the room get and Alice does not, and Alice Tabs; the page gets the Tab a frame alone. Answers
   * what the room read with every edit but the Tab, and what the page, Alice, Carol and the room
   * read once the page's plan is written.
   */
  function deletedSecondB() {
    const list = seed("- A\n- x\n");
    const unit = textblockId(list.doc, "x");
    // Yjs orders inserts after the same item by client, the lower first: Carol's c before the
    // page's b.
    const { books, page, watch } = bookedPage(list, LATER_PAGE);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    const room = new Writer(SERVER, list);
    carol.write(typing(unit, "b"));
    const carolsB = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsB);
    page.write(deleteAt(unit, 1));
    const deleted = page.flush();
    for (const writer of [alice, room]) writer.receive(deleted);
    page.write(typingStrong(unit, "b"));
    expect(books.log.characters(unit)).toEqual([]);
    room.receive(page.flush());
    carol.write(typing(unit, "c"));
    carol.write(typing(unit, "b", 2));
    const carolsCB = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsCB);
    expect(liveCharacters(page.doc, unit).map(({ text }) => text)).toEqual(["x", "b", "c", "b"]);
    carol.write(deleteAt(unit, 2));
    const carolsDelete = carol.flush();
    for (const writer of [page, room]) writer.receive(carolsDelete);
    const withoutTab = textOf(elementById(room.doc, unit));
    alice.write(tab(unit));
    const tabbed = alice.flush();
    for (const writer of [page, room]) writer.receive(tabbed);
    return { reads: textsOf(resultDocs(page, watch, [alice, carol, room]), unit), withoutTab };
  }

  test("Carol types b after x, and the page deletes it, which Alice sees, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, then a second b before her c, which every page gets; Carol deletes her second b, which the page gets and Alice does not, and Alice Tabs: the page counts no letter deleted before the Tab, so her copy's b, Carol's deleted second b in the deleted b's look, stands for the page's b, which is not carried, Carol's deleted b comes back, and every page reads xbc, as at main, where the run with no Tab reads xcb", () => {
    const { reads, withoutTab } = deletedSecondB();
    expect(withoutTab).toBe("xcb");
    expect(reads).toEqual(["xbc", "xbc", "xbc", "xbc"]);
  });

  /**
   * Carol types b after x, and the page deletes it, which Alice sees, and types b again at its
   * place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, then a
   * second b before her c, which every page gets. Carol, whose page carries too, deletes her
   * second b, which the page and the room get and Alice does not, then gets the page's delete and
   * its strong b; Alice Tabs, and the page, Carol and the room get the Tab a frame alone. Answers
   * what the room read with every edit but the Tab, what every page and the room read with no
   * page's plan written, as at `main`, and what they read once each page's plan is written and
   * every document has what the others hold.
   */
  function carolHoldsTheRetypedB() {
    const list = seed("- A\n- x\n");
    const unit = textblockId(list.doc, "x");
    // Yjs orders inserts after the same item by client, the lower first: Carol's c before the
    // page's b.
    const { books, page, watch } = bookedPage(list, LATER_PAGE);
    const carols = bookedPage(list, CAROL);
    const carol = carols.page;
    const alice = new Writer(ALICE, list);
    const room = new Writer(SERVER, list);
    carol.write(typing(unit, "b"));
    const carolsB = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsB);
    page.write(deleteAt(unit, 1));
    page.write(typingStrong(unit, "b"));
    expect(books.log.characters(unit)).toEqual([]);
    const [deleted, retyped] = page.flush();
    alice.receive([deleted]);
    room.receive([deleted, retyped]);
    carol.write(typing(unit, "c"));
    carol.write(typing(unit, "b", 2));
    const carolsCB = carol.flush();
    for (const writer of [page, alice, room]) writer.receive(carolsCB);
    expect(liveCharacters(page.doc, unit).map(({ text }) => text)).toEqual(["x", "b", "c", "b"]);
    carol.write(deleteAt(unit, 2));
    expect(carols.books.log.characters(unit).map(({ content }) => content)).toEqual(["b"]);
    const carolsDelete = carol.flush();
    for (const writer of [page, room]) writer.receive(carolsDelete);
    carol.receive([deleted, retyped]);
    expect(liveCharacters(carol.doc, unit).map(({ text }) => text)).toEqual(["x", "c", "b"]);
    const withoutTab = textOf(elementById(room.doc, unit));
    alice.write(tab(unit));
    const tabbed = alice.flush();
    for (const writer of [page, carol, room]) writer.receive(tabbed);
    const shared = (docs: readonly Y.Doc[]): string[] => {
      for (const to of docs) {
        for (const from of docs) {
          if (to !== from) Y.applyUpdate(to, Y.encodeStateAsUpdate(from, Y.encodeStateVector(to)));
        }
      }
      return textsOf(docs, unit);
    };
    const writers = [page, alice, carol, room];
    const atMain = shared(writers.map(({ doc }) => documentOf(Y.encodeStateAsUpdate(doc))));
    const written = (writer: Writer, { mutated, plans }: Watch): Y.Doc => {
      expect(mutated).toBe(false);
      expect(plans.length).toBeLessThanOrEqual(1);
      return plans.length === 0 ? documentOf(Y.encodeStateAsUpdate(writer.doc)) : carried(plans[0]);
    };
    const reads = shared([written(page, watch), alice.doc, written(carol, carols.watch), room.doc]);
    return { atMain, reads, withoutTab };
  }

  test("the thirteenth case, widened, worse than main: Carol types b after x, and the page deletes it, which Alice sees, and types b again at its place, strong; Carol, unseen, types c at the end, which Yjs orders before the page's b, then a second b before her c, which every page gets; Carol deletes her second b, which Alice does not get, then gets the page's delete and its strong b, and Alice Tabs: Carol's page ranks the page's strong b, another writer's, first for Alice's copy of her deleted b, which leaves her c unmatched, so it carries her c again and every page reads c twice, xcbc, where main reads xbc and the run with no Tab xcb", () => {
    const { atMain, reads, withoutTab } = carolHoldsTheRetypedB();
    expect(withoutTab).toBe("xcb");
    expect(atMain).toEqual(["xbc", "xbc", "xbc", "xbc"]);
    expect(reads).toEqual(["xcbc", "xcbc", "xcbc", "xcbc"]);
  });

  test("under a tie-break that ranks another writer's match first only in equal marks (a control), Carol's page pairs her c with Alice's copy of it and the page's strong b with nothing, so her c is not carried again and every page reads xc", () => {
    const align = alignment.alignTokens;
    // The real alignment, with each letter of another writer that no target letter of its content
    // holds in its look read as the page's own: its match then ranks as an own one, as a match in
    // other marks does under that tie-break.
    const marksOnly = spyOn(alignment, "alignTokens").mockImplementation((unit, target, replacer) =>
      align(
        unit.map((token) =>
          token.own ||
          target.some(
            (each) =>
              each.key === token.key &&
              (each.known === undefined ? (each.copyMarks ?? each.marks) : each.marks) ===
                (token.wroteMarks ?? token.marks)
          )
            ? token
            : { ...token, own: true }
        ),
        target,
        replacer
      )
    );
    try {
      expect(carolHoldsTheRetypedB().reads).toEqual(["xc", "xc", "xc", "xc"]);
    } finally {
      marksOnly.mockRestore();
    }
  });
});

describe("an element entry's window", () => {
  for (const [time, deleted] of [
    [59_999, true],
    [60_000, false],
  ] as const) {
    test(`a deliberate paste by another page of an item it copied before this page deleted it, ${deleted ? "within 60 s, is deleted" : "after 60 s, stays"}`, () => {
      const list = seed("- A\n- B\n- C\n");
      const b = textblockId(list.doc, "B");
      const bItem = itemId(list.doc, "B");
      const copied = itemNode(list.doc, b).node;
      const { page, books, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      page.write(deleteItem(b));
      alice.receive(page.flush()).write(pasteAtListEnd(copied));
      const pasted = elementItemId(alice.doc, bItem);
      books.time = time;
      page.receive(alice.flush());
      if (!deleted) {
        expect(watch.plans).toEqual([]);
        expect(textOf(elementById(page.doc, b))).toBe("B");
        return;
      }
      const planned = onlyPlan(watch);
      expect(planned.plan).toMatchObject({ attributes: [], blocks: [], units: [] });
      expect(planned.plan.deletes).toEqual([{ id: pasted, kind: "paste", length: 1 }]);
      expect(holders(carried(planned), bItem)).toBe(0);
    });
  }
});

describe("a typist page that closes", () => {
  test("closed after it sent its text and before the replacement reached it: the new page of the same browser, with a new client, carries nothing", () => {
    const list = seed("- A\n- B\n");
    const b = textblockId(list.doc, "B");
    const room = new Writer(SERVER, list);
    const typist = new Writer(PAGE, list);
    typist.write(typing(b, "KEPT"));
    room.receive(typist.flush());
    typist.doc.destroy();
    const alice = new Writer(ALICE, list);
    alice.write(tab(b));
    const { books, page, watch } = bookedPage(
      { update: Y.encodeStateAsUpdate(room.doc) },
      LATER_PAGE
    );
    expect(textOf(elementById(page.doc, b))).toBe("BKEPT");
    page.receive(alice.flush());
    expect(watch.plans).toEqual([]);
    expect(watch.kept).toEqual([]);
    expect(books.log.size).toBe(0);
    expect(textOf(elementById(page.doc, b))).toBe("B");
  });
});

describe("the log follows the block's life", () => {
  const OWN_MOVES: readonly (readonly [string, (unit: string) => Steps])[] = [
    ["outliner drag", (unit) => dragTo(unit, 4)],
    ["Alt-Up", (unit) => altMove(unit, -1)],
  ];

  for (const relay of RELAYS) {
    for (const [move, steps] of OWN_MOVES) {
      test(`the page's own ${move} of an item, then a remote Tab of it, through the ${relay} relay: the item stays, once`, () => {
        const list = seed("- A\n- B\n- C\n- D\n");
        const c = textblockId(list.doc, "C");
        const cItem = itemId(list.doc, "C");
        const { books, page, watch } = bookedPage(list);
        const alice = new Writer(ALICE, list);
        const room = new Writer(SERVER, list);
        page.writeSteps(steps(c), (index) => {
          // The cut logs the item, and the paste retires its entry.
          expect(books.log.element(cItem) === undefined).toBe(index === 1);
        });
        alice.receive(relayed(room, page.flush(), relay)).write(tab(c));
        page.receive(relayed(room, alice.flush(), relay));
        expect(watch.plans).toEqual([]);
        expect(holders(page.doc, cItem)).toBe(1);
        expect(textOf(elementById(page.doc, c))).toBe("C");
      });
    }

    for (const edit of ["Tab", "outliner drag", "retype"] as const) {
      test(`a deliberate delete and its Undo, then a peer's ${edit} of the item, through the ${relay} relay: the item stays, once`, () => {
        const list = seed("- A\n- B\n- C\n");
        const c = textblockId(list.doc, "C");
        const cItem = itemId(list.doc, "C");
        const { books, page, watch } = bookedPage(list);
        const alice = new Writer(ALICE, list);
        const room = new Writer(SERVER, list);
        const undo = sharedUndo(page);
        page.write(deleteItem(c), true);
        expect(books.log.element(cItem)).toBeDefined();
        expect(undo.undo()).not.toBeNull();
        expect(books.log.element(cItem)).toBeUndefined();
        const restored = page.flush();
        if (relay === "sender") room.receive(restored);
        alice.receive(relayed(room, restored, relay));
        if (edit === "Tab") alice.write(tab(c));
        if (edit === "outliner drag") alice.writeSteps(dragTo(c, 0));
        if (edit === "retype") alice.write(retypeList);
        const replaced = alice.flush();
        if (relay === "sender") room.receive(replaced);
        page.receive(relayed(room, replaced, relay));
        expect(watch.plans).toEqual([]);
        expect(holders(page.doc, cItem)).toBe(1);
        expect(textOf(elementById(page.doc, c))).toBe("C");
        if (edit === "retype") {
          for (const writer of [alice, page, room]) {
            const final = initProseMirrorDoc(writer.doc.getXmlFragment("prosemirror"), schema).doc;
            expect(final.childCount).toBe(1);
            expect(final.child(0).type.name).toBe("ordered_list");
            expect(final.child(0).children.map((item) => item.textContent)).toEqual([
              "A",
              "B",
              "C",
            ]);
          }
        }
      });
    }

    test(`a deliberate delete, its Undo and its Redo, then a peer's Tab within 60 s, through the ${relay} relay: the copy is deleted, since the Redo deletes the item again`, () => {
      const list = seed("- A\n- B\n- C\n");
      const c = textblockId(list.doc, "C");
      const cItem = itemId(list.doc, "C");
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      const room = new Writer(SERVER, list);
      const undo = sharedUndo(page);
      page.write(deleteItem(c), true);
      expect(undo.undo()).not.toBeNull();
      alice.receive(relayed(room, page.flush(), relay));
      expect(undo.redo()).not.toBeNull();
      expect(books.log.element(cItem)).toBeDefined();
      // The room takes the Redo; Alice has not seen it when she presses Tab.
      relayed(room, page.flush(), relay);
      alice.write(tab(c));
      const copy = elementItemId(alice.doc, cItem);
      books.time = 59_999;
      page.receive(relayed(room, alice.flush(), relay));
      const planned = onlyPlan(watch);
      expect(planned.plan.deletes).toEqual([{ id: copy, kind: "paste", length: 1 }]);
      expect(holders(carried(planned), cItem)).toBe(0);
    });
  }
});

describe("a neighbour's hand-over", () => {
  test("keeps the entry's number and time: it still ages out 60 s after the page's own delete, before an entry logged after it", () => {
    const list = seed("- xyazw\n");
    const unit = textblockId(list.doc, "xyazw");
    const { books, page } = bookedPage(list);
    const [x] = liveCharacters(page.doc, unit);
    page.write(deleteAt(unit, 2));
    books.time = 10_000;
    // The y was the a's neighbour before it: its delete hands the x over.
    page.write(deleteAt(unit, 1));
    const a = books.log.characters(unit).find(({ content }) => content === "a");
    expect(a).toMatchObject({ at: 0, before: x?.id });
    books.time = 59_999;
    expect(books.log.characters(unit).map(({ content }) => content)).toEqual(["a", "y"]);
    books.time = 60_000;
    expect(books.log.characters(unit).map(({ content }) => content)).toEqual(["y"]);
  });

  test("reads only a textblock that holds an entry and that a transaction deletes in, and nothing for a remote transaction while the log holds no character", () => {
    const list = seed("- xyazw\n- pqr\n- stu\n");
    const unit = textblockId(list.doc, "xyazw");
    const { page } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    alice.write(deleteAt(textblockId(list.doc, "pqr"), 1));
    resetCarryWork();
    page.receive(alice.flush());
    expect([carryWork.logScanned, carryWork.logBlocks]).toEqual([0, 0]);
    page.write(deleteAt(unit, 2));
    resetCarryWork();
    alice.write(deleteAt(textblockId(list.doc, "stu"), 1));
    page.receive(alice.flush());
    expect([carryWork.logScanned, carryWork.logBlocks]).toEqual([1, 0]);
    alice.write(typing(unit, "k"));
    page.receive(alice.flush());
    expect(carryWork.logBlocks).toBe(0);
    alice.write(deleteAt(unit, 1));
    page.receive(alice.flush());
    expect(carryWork.logBlocks).toBe(1);
  });
});

describe("a move in two transactions", () => {
  test("an unrelated paste does not take a record", () => {
    for (const paste of [
      "a lone paragraph at top level",
      "a list item's paragraph into a list item of another id",
    ] as const) {
      const list = seed("- A\n- B\n- C\n");
      const [a, b] = ["A", "B"].map((text) => textblockId(list.doc, text));
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      page.write(typing(b, "KEPT"));
      page.flush();
      alice.write(deleteItem(b));
      page.receive(alice.flush());
      expect(books.pending.record(b)?.containerBlockId).toBe(itemId(list.doc, "B"));
      const paragraph = schema.nodes.paragraph.create({ blockId: b }, schema.text("B"));
      alice.write((state) => {
        const lone = paste === "a lone paragraph at top level";
        return state.tr.insert(
          lone ? state.doc.content.size : positionIn(state.doc, a) + 1,
          paragraph
        ).doc;
      });
      books.time = 30_000;
      resetCarryWork();
      page.receive(alice.flush());
      expect(carryWork.passed).toBe(1);
      expect(watch.plans).toEqual([]);
      expect(books.pending.record(b)).toBeDefined();
      expect(textOf(elementById(page.doc, b))).toBe("B");
    }
  });

  const REMOTE_MOVES: readonly (readonly [string, (unit: string) => Steps])[] = [
    ["outliner drag", (unit) => dragTo(unit, 0)],
    ["Alt-Up", (unit) => altMove(unit, -1)],
  ];
  for (const [move, steps] of REMOTE_MOVES) {
    for (const delivery of ["separate frames", "one catch-up batch", "one SyncStep2"] as const) {
      test(`a remote ${move} of an item the page types into, delivered as ${delivery}: the typed word lands in the pasted item with its marks, carried once`, () => {
        const list = seed("- A\n- B\n- C\n- D\n");
        const c = textblockId(list.doc, "C");
        const { books, page, watch } = bookedPage(list);
        const alice = new Writer(ALICE, list);
        const room = new Writer(SERVER, list);
        page.write(typingStrong(c, "KEPT"));
        room.receive(page.flush());
        const typed = contentOf(elementById(page.doc, c));
        expect(typed).toHaveLength(2);
        alice.writeSteps(steps(c));
        const frames = alice.flush();
        expect(frames).toHaveLength(2);
        deliver(page, room, frames, delivery);
        expect(watch.kept).toHaveLength(delivery === "separate frames" ? 1 : 0);
        expect(books.pending.size).toBe(0);
        const planned = onlyPlan(watch);
        const atMain = contentOf(elementById(documentOf(planned.state), c));
        expect(atMain).toEqual([{ marks: {}, text: "C" }]);
        expect(contentOf(elementById(carried(planned), c))).toEqual(typed);
      });
    }
  }

  test("a remote deliberate delete of the item with no paste: nothing is carried, and the record goes at its age bound", () => {
    const list = seed("- A\n- B\n- C\n");
    const c = textblockId(list.doc, "C");
    const { books, page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write(typing(c, "KEPT"));
    page.flush();
    alice.write(deleteItem(c));
    page.receive(alice.flush());
    expect(watch.plans).toEqual([]);
    expect(books.pending.size).toBe(1);
    books.time = 59_999;
    expect(warnings(() => expect(books.pending.size).toBe(1))).toEqual([]);
    books.time = 60_000;
    const lines = warnings(() => expect(books.pending.size).toBe(0));
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain("older than 60 s");
  });

  test("a remote deliberate delete that its writer undoes: the page's word is carried into the restored item", () => {
    const list = seed("- A\n- B\n- C\n");
    const c = textblockId(list.doc, "C");
    const { books, page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const aliceUndo = sharedUndo(alice);
    page.write(typing(c, "KEPT"));
    page.flush();
    alice.write(deleteItem(c), true);
    page.receive(alice.flush());
    expect(books.pending.record(c)).toBeDefined();
    expect(aliceUndo.undo()).not.toBeNull();
    page.receive(alice.flush());
    const planned = onlyPlan(watch);
    expect(planned.plan.taken).toEqual([c]);
    expect(textOf(elementById(carried(planned), c))).toBe("CKEPT");
  });

  test("a move whose paste a later remote transaction of another writer precedes: carried", () => {
    const list = seed("- A\n- B\n- C\n- D\n");
    const [a, c] = ["A", "C"].map((text) => textblockId(list.doc, text));
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    page.write(typing(c, "KEPT"));
    page.flush();
    alice.writeSteps(altMove(c, -1));
    const [cut, paste] = alice.flush();
    carol.write(typing(a, "!"));
    page.receive([cut, ...carol.flush(), paste]);
    const planned = onlyPlan(watch);
    expect(textOf(elementById(carried(planned), c))).toBe("CKEPT");
  });

  test("the page's checked toggle on an item it typed into, cut and pasted by another writer, is planned on the pasted item", () => {
    const list = seed("- [ ] A\n- [ ] B\n- [ ] C\n");
    const c = textblockId(list.doc, "C");
    const cItem = itemId(list.doc, "C");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write(typing(c, "KEPT")).write((state) => {
      const { pos } = itemNode(state.doc, c);
      return state.tr.setNodeAttribute(pos, "checked", true).doc;
    });
    page.flush();
    alice.writeSteps(altMove(c, -1));
    page.receive(alice.flush());
    const planned = onlyPlan(watch);
    expect(planned.plan.attributes).toEqual([{ blockId: cItem, key: "checked", value: true }]);
    const result = carried(planned);
    const checked: unknown = elementById(result, cItem).getAttributes().checked;
    expect(checked).toBe(true);
    expect(textOf(elementById(result, c))).toBe("CKEPT");
  });
});

describe("a cut and a late paste", () => {
  test("the cut reaches the page as a frame, the page disconnects, and the paste comes in its reconnect's SyncStep2 within 60 s: carried", () => {
    const list = seed("- A\n- B\n- C\n- D\n");
    const c = textblockId(list.doc, "C");
    const { books, page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const room = new Writer(SERVER, list);
    page.write(typing(c, "KEPT"));
    room.receive(page.flush());
    alice.writeSteps(altMove(c, -1));
    const [cut, paste] = alice.flush();
    page.receive(reencode(room, cut));
    expect(books.pending.record(c)).toBeDefined();
    room.receive([paste]);
    books.time = 59_999;
    page.receive([syncStep2(room, page)]);
    const planned = onlyPlan(watch);
    expect(textOf(elementById(carried(planned), c))).toBe("CKEPT");
    expect(books.pending.size).toBe(0);
  });
});

describe("a move of an item where the page only deleted", () => {
  test("another writer moves the item in two transactions with a copy that still holds the character the page deleted: it is deleted in the paste", () => {
    const list = seed("- A\n- B\n- Cxy\n");
    const unit = textblockId(list.doc, "Cxy");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write(deleteAt(unit, 1));
    page.flush();
    alice.writeSteps(altMove(unit, -1));
    const copied = characterId(alice.doc, unit, "x", ALICE);
    page.receive(alice.flush());
    expect(watch.kept.map(({ unitBlockId }) => unitBlockId)).toEqual([unit]);
    const planned = onlyPlan(watch);
    expect(planned.plan.units).toEqual([]);
    expect(planned.plan.deletes).toEqual([{ id: copied, kind: "fresh-character", length: 1 }]);
    expect(textOf(elementById(carried(planned), unit))).toBe("Cy");
  });
});

describe("a window bounded by a kept letter that may pair with a deleted letter's copy", () => {
  /**
   * In bacaa the page deletes the a, c and a after b, keeping b and the last a. Carol, unseen by
   * the page, types a strong a right before the last a: the binding writes it as a new item after
   * that a and sets the looks by place, so the last a reads strong and hers plain. Alice, who has
   * Carol's a, types c after b and moves the item in two transactions; the page gets Carol's a,
   * Alice's c and the cut in one frame, then the paste, so it plans from its record of the cut,
   * with no members. Its plain last a then pairs with Alice's copy of the first a it deleted, and
   * the window of the deleted c, between b and that pairing, holds only Alice's c. Answers Alice's
   * copy, the page's plans and what the page reads.
   */
  function keptLetterPairsWithADeletedCopy() {
    const list = seed("- A\n- B\n- bacaa\n");
    const unit = textblockId(list.doc, "bacaa");
    const { books, page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    // By index, not through the binding's diff, so the page keeps the last a and not the first.
    writeRaw(page, (doc) => {
      const text = elementById(doc, unit).get(0);
      if (!(text instanceof Y.XmlText)) throw new Error("bacaa holds no text");
      text.delete(1, 3);
    });
    expect(books.log.characters(unit).map(({ content }) => content)).toEqual(["a", "c", "a"]);
    page.flush();
    carol.write((state) => {
      const strongA = schema.text("a", [schema.marks.strong.create()]);
      return state.tr.insert(positionIn(state.doc, unit, 4), strongA).doc;
    });
    const carols = carol.flush();
    alice.receive(carols).write(typing(unit, "c", 1));
    alice.writeSteps(altMove(unit, -1));
    const [typed, cut, paste] = alice.flush();
    page.receiveMerged([...carols, typed, cut]);
    page.receive([paste]);
    const [planned] = watch.plans;
    const result = planned === undefined ? page.doc : carried(planned);
    const [alicesC, seedsC] = liveCharacters(alice.doc, unit).flatMap(({ id, text }) =>
      text === "c" ? [id] : []
    );
    return {
      alicesC,
      copy: contentOf(elementById(alice.doc, unit)),
      live: liveCharacters(result, unit).map(({ id }) => id),
      plans: watch.plans,
      reads: contentOf(elementById(result, unit)),
      seedsC,
    };
  }

  test("in bacaa the page deletes a, c and a after b; Carol, unseen by it, types a strong a right before the last a; Alice, who has it, types c after b and moves the item in two transactions: the deleted a's around the page's kept a leave its pairing uncertain, so the window it bounds explains nothing, Alice's c stays and the deleted letters come back, as at main; with that window read (a control), the page deletes Alice's c by its item, and her c is lost while the seed's c stays", () => {
    const strong = { strong: { marker: "*" } };
    const { alicesC, copy, live, plans, reads } = keptLetterPairsWithADeletedCopy();
    expect(copy).toEqual([
      { marks: {}, text: "bcaca" },
      { marks: strong, text: "a" },
      { marks: {}, text: "a" },
    ]);
    expect(plans).toEqual([]);
    expect(reads).toEqual(copy);
    expect(live).toContainEqual(alicesC);
    const windowRead = spyOn(explanation, "uncertainBound").mockImplementation(() => false);
    try {
      const control = keptLetterPairsWithADeletedCopy();
      expect(control.plans).toHaveLength(1);
      expect(control.plans[0].plan.deletes.map(({ id }) => id)).toContainEqual(control.alicesC);
      expect(control.live).not.toContainEqual(control.alicesC);
      expect(control.live).toContainEqual(control.seedsC);
      expect(control.reads).toEqual([
        { marks: {}, text: "baca" },
        { marks: strong, text: "a" },
        { marks: {}, text: "a" },
      ]);
    } finally {
      windowRead.mockRestore();
    }
  });
});

describe("the pending records' bounds", () => {
  /**
   * The page types into each of 201 items; a writer that saw none of it cuts the first 200 in
   * one transaction, and for `records` 201 the next one in another, then pastes the first item
   * back. A last item the page did not type into keeps the list. Answers the page's watch and
   * the warning lines the second cut and the paste wrote.
   */
  function pendingRecords(records: 200 | 201) {
    const count = PENDING_MOVE_BOUND + 1;
    const items = Array.from({ length: count }, (_, index) => `- L${index}`);
    const list = seed(`${items.join("\n")}\n- Z\n`);
    const ids = items.map((_, index) => textblockId(list.doc, `L${index}`));
    const { books, page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write((state) => {
      const tr = state.tr;
      for (const id of ids) tr.insertText("k", positionIn(tr.doc, id));
      return tr.doc;
    });
    page.flush();
    /** Cuts the first `cut` items of the list, in one transaction. */
    const cutFirst =
      (cut: number): Change =>
      (state) => {
        const first = state.doc.child(0);
        let end = 1;
        for (let index = 0; index < cut; index++) end += first.child(index).nodeSize;
        return state.tr.delete(1, end).doc;
      };
    alice.write(cutFirst(PENDING_MOVE_BOUND));
    page.receive(alice.flush());
    expect(books.pending.size).toBe(PENDING_MOVE_BOUND);
    const lines = warnings(() => {
      if (records === 201) {
        alice.write(cutFirst(1));
        page.receive(alice.flush());
      }
      expect(books.pending.size).toBe(PENDING_MOVE_BOUND);
      alice.write(pasteAtListEnd(itemNode(list.doc, ids[0]).node));
      page.receive(alice.flush());
    });
    return { first: ids[0], lines, page, watch };
  }

  test("at 200 records the oldest stays, and the paste of its unit is carried", () => {
    const { first, lines, watch } = pendingRecords(200);
    expect(lines).toEqual([]);
    expect(textOf(elementById(carried(onlyPlan(watch)), first))).toBe("L0k");
  });

  test("the 201st record drops the oldest with a console.warn line, and the paste of its unit is not carried", () => {
    const { first, lines, page, watch } = pendingRecords(201);
    expect(lines).toHaveLength(1);
    expect(lines[0]).toContain(`bound of ${PENDING_MOVE_BOUND} records`);
    expect(watch.plans).toEqual([]);
    expect(textOf(elementById(page.doc, first))).toBe("L0");
  });

  for (const [time, kept] of [
    [59_999, true],
    [60_000, false],
  ] as const) {
    test(`a record ${kept ? "within 60 s is carried into its paste" : "older than 60 s goes with a console.warn line, and its paste is not carried"}`, () => {
      const list = seed("- A\n- B\n- C\n");
      const c = textblockId(list.doc, "C");
      const { books, page, watch } = bookedPage(list);
      const alice = new Writer(ALICE, list);
      page.write(typing(c, "KEPT"));
      page.flush();
      alice.write(deleteItem(c));
      page.receive(alice.flush());
      books.time = time;
      const lines = warnings(() => {
        alice.write(pasteAtListEnd(itemNode(list.doc, c).node));
        page.receive(alice.flush());
      });
      if (kept) {
        expect(lines).toEqual([]);
        expect(textOf(elementById(carried(onlyPlan(watch)), c))).toBe("CKEPT");
        return;
      }
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain("older than 60 s");
      expect(watch.plans).toEqual([]);
      expect(textOf(elementById(page.doc, c))).toBe("C");
    });
  }
});

describe("the log's bound", () => {
  const SIDES = [
    ["at the bound", 0],
    ["one entry past it", 1],
  ] as const;

  /** The text of the paragraph of item `index` of the second list of a `rawSeed` document. */
  function rawText(doc: Y.Doc, index: number): Y.XmlText {
    const item = rawList(doc, 1).get(index);
    const paragraph = item instanceof Y.XmlElement ? item.get(0) : undefined;
    const text = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
    if (!(text instanceof Y.XmlText)) throw new Error(`item ${index} holds no text`);
    return text;
  }

  for (const [side, over] of SIDES) {
    test(`with element entries only, ${side}: ${over ? "the oldest drops with a console.warn line, and a paste of its item stays" : "a paste of the oldest item is deleted"}`, () => {
      const start = rawSeed(DELETION_LOG_BOUND + 1, []);
      const { books, page, watch } = bookedPage(start);
      const alice = new Writer(ALICE, start);
      writeRaw(page, (doc) => rawList(doc, 0).delete(0, 1));
      const lines = warnings(() =>
        writeRaw(page, (doc) => rawList(doc, 0).delete(0, DELETION_LOG_BOUND - 1 + over))
      );
      expect(lines).toHaveLength(over);
      expect(books.log.size).toBe(DELETION_LOG_BOUND);
      expect(books.log.element("item-0") === undefined).toBe(over === 1);
      writeRaw(alice, (doc) => rawList(doc, 1).insert(0, [rawItem("0", "0")]));
      const pasted = rawList(alice.doc, 1).get(0)._item;
      if (pasted === null) throw new Error("the paste has no item");
      page.receive(alice.flush());
      if (over === 1) {
        expect(watch.plans).toEqual([]);
        return;
      }
      const planned = onlyPlan(watch);
      const id = { client: pasted.id.client, clock: pasted.id.clock };
      expect(planned.plan.deletes).toEqual([{ id, kind: "paste", length: 1 }]);
    });

    test(`with characters and elements mixed, ${side}: ${over ? "the oldest, a character, drops with a console.warn line, and a stale copy keeps it" : "a stale copy of the oldest, a character, has it deleted"}`, () => {
      const half = DELETION_LOG_BOUND / 2;
      const start = rawSeed(half + 1, [
        ["azb", "azb"],
        ["run", "a".repeat(half)],
      ]);
      const { books, page, watch } = bookedPage(start);
      const alice = new Writer(ALICE, start);
      // The oldest entry, the z of azb; then 4,999 characters of a paragraph the page keeps; then
      // 5,000 list items, or 5,001.
      writeRaw(page, (doc) => rawText(doc, 0).delete(1, 1));
      writeRaw(page, (doc) => rawText(doc, 1).delete(0, half - 1));
      const lines = warnings(() => writeRaw(page, (doc) => rawList(doc, 0).delete(0, half + over)));
      expect(lines).toHaveLength(over);
      expect(books.log.size).toBe(DELETION_LOG_BOUND);
      expect(books.log.characters("para-azb")).toHaveLength(1 - over);
      // A stale copy of the azb item, as a Tab writes it, that still holds the z.
      writeRaw(alice, (doc) => {
        const list = rawList(doc, 1);
        list.delete(0, 1);
        list.insert(0, [rawItem("azb", "azb")]);
      });
      const copied = characterId(alice.doc, "para-azb", "z", ALICE);
      page.receive(alice.flush());
      if (over === 1) {
        expect(watch.plans).toEqual([]);
        expect(textOf(elementById(page.doc, "para-azb"))).toBe("azb");
        return;
      }
      const planned = onlyPlan(watch);
      expect(planned.plan.deletes).toEqual([{ id: copied, kind: "fresh-character", length: 1 }]);
      expect(textOf(elementById(carried(planned), "para-azb"))).toBe("ab");
    });
  }
});

describe("the alignment table's size bound", () => {
  /**
   * The page types K at the start of an item that reads `m - 1` a's while Alice, unseen, types
   * q's at its end to `n` characters and Tabs it: the unit is the K and the a's, m characters, its
   * target the a's and the q's, n, and the best alignment leaves the K and the q's unmatched,
   * n - m + 2 in all. Answers the lengths each alignment was called with.
   */
  function typedAtBothEnds(m: number, n: number) {
    const base = "a".repeat(m - 1);
    const added = "q".repeat(n - base.length);
    const list = seed(`- first\n- ${base}\n`);
    const unit = textblockId(list.doc, base);
    const page = new Writer(PAGE, list);
    const alice = new Writer(ALICE, list);
    const watch = watchCarry(page.doc);
    page.write(typing(unit, "K", 0));
    alice.write((state) => {
      const typed = typing(unit, added)(state);
      return tab(unit)(EditorState.create({ doc: typed, schema }));
    });
    const before = textOf(elementById(page.doc, unit));
    const target = textOf(elementById(alice.doc, unit));
    expect([before.length, target.length]).toEqual([m, n]);
    resetCarryWork();
    const sizes = alignmentsOf(() => {
      expect(warnings(() => page.receive(alice.flush()))).toEqual([]);
    });
    return { added, base, sizes, unit, watch };
  }

  for (const [m, n, entries] of [
    [999, 999, alignment.ALIGNMENT_BOUND],
    [9, 99_999, alignment.ALIGNMENT_BOUND],
    [2, 333_332, alignment.ALIGNMENT_BOUND - 1],
    [998, 999, 999_000],
  ] as const) {
    test(`${m} by ${n} characters, ${entries} entries: the whole table aligns them`, () => {
      expect((m + 1) * (n + 1)).toBe(entries);
      const { added, base, sizes, unit, watch } = typedAtBothEnds(m, n);
      expect(sizes).toEqual({ band: [], whole: [[m, n]] });
      expect(carryWork.alignments).toBe(1);
      expect(watch.fallbacks).toEqual([]);
      const planned = onlyPlan(watch);
      expect(textOf(elementById(documentOf(planned.state), unit))).toBe(base + added);
      expect(textOf(elementById(carried(planned), unit))).toBe(`K${base}${added}`);
    });
  }

  for (const [m, n, band] of [
    [1_000, 1_000, "the first band, 8 wide, holds the K and the q"],
    [1_000, 1_006, "the first band, 8 wide, holds the K and the 7 q's on its edge"],
    [1_000, 1_020, "the K and 21 q's need the second band, 40 wide, not the first, 20"],
  ] as const) {
    test(`${m} by ${n} characters, above the bound: ${band}, so the band aligns them and the page's K is carried`, () => {
      expect((m + 1) * (n + 1)).toBeGreaterThan(alignment.ALIGNMENT_BOUND);
      const { added, base, sizes, unit, watch } = typedAtBothEnds(m, n);
      expect(sizes).toEqual({ band: [[m, n]], whole: [] });
      expect(carryWork.alignments).toBe(1);
      expect(watch.fallbacks).toEqual([]);
      expect(textOf(elementById(carried(onlyPlan(watch)), unit))).toBe(`K${base}${added}`);
    });
  }

  for (const [m, n, cells] of [
    [100, 9_900, "the first band, 9,800 wide, takes 980,100 cells, the second 990,000 more"],
    [1_000, 2_001, "the first band, 1,001 wide, takes 1,002,000 cells"],
  ] as const) {
    test(`${m} by ${n} characters: ${cells}, more than the bound, so the element takes the fallback and the page's K is carried at its start`, () => {
      const { added, base, sizes, unit, watch } = typedAtBothEnds(m, n);
      expect(sizes).toEqual({ band: [[m, n]], whole: [] });
      expect(carryWork.alignments).toBe(0);
      expect(watch.fallbacks).toEqual([[m, n]]);
      expect(textOf(elementById(carried(onlyPlan(watch)), unit))).toBe(`K${base}${added}`);
    });
  }

  test("case 1 inside an element whose whole table is above the bound: the band aligns it as the whole table would, so both copies of y read as at its own size", () => {
    const text = `B${"a".repeat(998)}`;
    const list = seed(`- A\n- ${text}\n`);
    const b = textblockId(list.doc, text);
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    page.write(typing(b, "y"));
    carol.write(typing(b, "y"));
    page.receive(carol.flush());
    alice.receive(page.flush()).write(tab(b));
    resetCarryWork();
    const sizes = alignmentsOf(() => page.receive(alice.flush()));
    // The page's 1,001 characters against the copy's 1,000 need more than the bound: the band
    // aligns them, y, y against y, as the whole table does at the element's own size.
    expect(1_002 * 1_001).toBeGreaterThan(alignment.ALIGNMENT_BOUND);
    expect(sizes).toEqual({ band: [[1_001, 1_000]], whole: [] });
    expect(watch.fallbacks).toEqual([]);
    expect(carryWork.alignments).toBe(1);
    expect(resultText(page, watch, b)).toBe(`${text}yy`);
  });
});

describe("an element above the alignment's size bound: the band, or the fallback once its cells run out", () => {
  /**
   * The reader's item, `UNIT_TESTS_ITEM`, into which the page types "Note: " at its start and
   * " Add more tests." at its end, after typing " too" into a small item where `small` says so;
   * a writer who saw none of it Tabs the item, and the small one, in one frame.
   */
  function readersItem(small: boolean) {
    expect(UNIT_TESTS_ITEM).toHaveLength(1_200);
    const list = seed(`- A\n- ${UNIT_TESTS_ITEM}\n- small\n`);
    const item = textblockId(list.doc, UNIT_TESTS_ITEM);
    const other = textblockId(list.doc, "small");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    if (small) page.write(typing(other, " too"));
    page.write(typing(item, "Note: ", 0)).write(typing(item, " Add more tests."));
    alice.write(tab(item));
    if (small) alice.write(tab(other));
    resetCarryWork();
    const sizes = alignmentsOf(() => page.receiveMerged(alice.flush()));
    return { alice, item, other, page, sizes, watch };
  }

  test('the reader\'s item: the page types "Note: " at the start of a 1,200-character item that ends "…the unit tests." and " Add more tests." at its end, and a writer who saw neither Tabs it: the band aligns it, and both runs are carried whole', () => {
    const { alice, item, page, sizes, watch } = readersItem(false);
    const read = `Note: ${UNIT_TESTS_ITEM} Add more tests.`;
    expect(textsOf(resultDocs(page, watch, [alice]), item)).toEqual([read, read]);
    expect(watch.fallbacks).toEqual([]);
    expect(sizes).toEqual({ band: [[1_222, 1_200]], whole: [] });
    expect(carryWork.alignments).toBe(1);
  });

  test('the reader\'s item, with " too" typed first into a small item the same frame Tabs: the band aligns the first and the table the second, and all three runs are carried whole', () => {
    const { alice, item, other, page, sizes, watch } = readersItem(true);
    const docs = resultDocs(page, watch, [alice]);
    const read = `Note: ${UNIT_TESTS_ITEM} Add more tests.`;
    expect(textsOf(docs, item)).toEqual([read, read]);
    expect(textsOf(docs, other)).toEqual(["small too", "small too"]);
    expect(watch.fallbacks).toEqual([]);
    expect(sizes).toEqual({ band: [[1_222, 1_200]], whole: [[9, 5]] });
    expect(carryWork.alignments).toBe(2);
  });

  test('the page\'s "the guide and " stands before the item\'s own "the docs" at the end of a 1,193-character item, and a writer who saw nothing Tabs it: the band matches the item\'s own "the " to the copy\'s, and no "the " is lost', () => {
    expect(DOCS_ITEM).toHaveLength(1_193);
    const list = seed(`- A\n- ${DOCS_ITEM}\n`);
    const item = textblockId(list.doc, DOCS_ITEM);
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    const at = DOCS_ITEM.indexOf("the docs");
    // Written into Yjs at `at`, the page's characters stand before the item's own "the docs", not
    // after its "the " as the binding's diff writes them: the page's "the " and the item's then
    // both match the copy's, and the band matches the item's, another writer's characters.
    const text = elementById(page.doc, item).get(0);
    if (!(text instanceof Y.XmlText)) throw new Error("the item holds no text");
    text.insert(at, "the guide and ");
    alice.write(tab(item));
    const sizes = alignmentsOf(() => page.receive(alice.flush()));
    const read = `${DOCS_ITEM.slice(0, at)}the guide and the docs.`;
    expect(textsOf(resultDocs(page, watch, [alice]), item)).toEqual([read, read]);
    expect(watch.fallbacks).toEqual([]);
    expect(sizes).toEqual({ band: [[1_207, 1_193]], whole: [] });
  });

  /**
   * The page types w and v after the first character of an item, P, 999 a's and Q; Alice saw
   * both, deletes w, P and Q, types `typed` at the end, and Tabs the item, all in one merged frame.
   */
  function seenAndDeleted(typed: string) {
    const text = `P${"a".repeat(999)}Q`;
    const list = seed(`- A\n- ${text}\n`);
    const v = textblockId(list.doc, text);
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(v, "w", 1)).write(typing(v, "v", 2));
    alice.receive(page.flush());
    alice.write(deleteAt(v, 1)).write(deleteAt(v, 0)).write(deleteAt(v, 1_000));
    if (typed !== "") alice.write(typing(v, typed));
    alice.write(tab(v));
    expectCleanApply(() => page.receiveMerged(alice.flush()));
    return { page, v, watch };
  }

  test("the writer saw the page's w and v, deleted w and the element's first and last characters: the band matches v to its copy, so w stays deleted and v reads once", () => {
    const { page, v, watch } = seenAndDeleted("");
    expect(watch.fallbacks).toEqual([]);
    expect(watch.plans).toEqual([]);
    expect(resultText(page, watch, v)).toBe(`v${"a".repeat(999)}`);
  });

  test("the same, and the writer typed 1,000 b's at the end: the element takes the fallback, nothing shows the writer held w or v, so w comes back and v reads twice", () => {
    const { page, v, watch } = seenAndDeleted("b".repeat(1_000));
    expect(watch.fallbacks).toEqual([[1_003, 2_000]]);
    expect(resultText(page, watch, v)).toBe(`wvv${"a".repeat(999)}${"b".repeat(1_000)}`);
  });

  test("the page types w and v at the end of 1,000 a's, and the writer saw both and wrote 1,000 b's over the a's and w: the element takes the fallback, the b's name v as their right origin, so w stays deleted and v reads once", () => {
    const text = "a".repeat(1_000);
    const list = seed(`- A\n- ${text}\n`);
    const v = textblockId(list.doc, text);
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(v, "w")).write(typing(v, "v"));
    alice.receive(page.flush());
    alice.write(
      (state) =>
        state.tr.insertText(
          "b".repeat(1_000),
          positionIn(state.doc, v, 0),
          positionIn(state.doc, v, 1_001)
        ).doc
    );
    alice.write(tab(v));
    expectCleanApply(() => page.receiveMerged(alice.flush()));
    expect(watch.fallbacks).toEqual([[1_002, 1_001]]);
    expect(watch.plans).toEqual([]);
    expect(resultText(page, watch, v)).toBe(`${"b".repeat(1_000)}v`);
  });

  test("the page types K at the start of 1,000 a's, and a writer who did not see it writes 1,000 b's over them: the element takes the fallback, and the K is carried at its start", () => {
    const text = "a".repeat(1_000);
    const list = seed(`- A\n- ${text}\n`);
    const v = textblockId(list.doc, text);
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(v, "K", 0));
    alice.write(
      (state) =>
        state.tr.insertText(
          "b".repeat(1_000),
          positionIn(state.doc, v, 0),
          positionIn(state.doc, v, 1_000)
        ).doc
    );
    alice.write(tab(v));
    expectCleanApply(() => page.receiveMerged(alice.flush()));
    expect(watch.fallbacks).toEqual([[1_001, 1_000]]);
    expect(resultText(page, watch, v)).toBe(`K${"b".repeat(1_000)}`);
  });

  test('with no evidence, all of the page\'s own text in an element that takes the fallback reads twice: the writer saw "Note: " and " (see above)", typed 1,000 b\'s at the end and Tabbed it', () => {
    const text = "a".repeat(1_000);
    const list = seed(`- A\n- ${text}\n`);
    const v = textblockId(list.doc, text);
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(v, "Note: ", 0)).write(typing(v, " (see above)", 506));
    alice.receive(page.flush());
    alice.write(typing(v, "b".repeat(1_000))).write(tab(v));
    expectCleanApply(() => page.receiveMerged(alice.flush()));
    expect(watch.fallbacks).toEqual([[1_018, 2_018]]);
    const half = "a".repeat(500);
    expect(resultText(page, watch, v)).toBe(
      `Note:  (see above)Note: ${half} (see above)${half}${"b".repeat(1_000)}`
    );
  });

  /** The page of a mixed transaction once Alice's frame merged, its two items and its watch. */
  interface MixedTransaction {
    readonly page: Writer;
    readonly u: string;
    readonly v: string;
    readonly watch: Watch;
  }

  /**
   * The page types x into a small item U, then y into an item V of `text`, at `offset` (its end
   * by default); Alice saw both, deletes x, rewrites V as `edit` says, and Tabs V, then U, all
   * in one merged frame.
   */
  function mixedTransaction(
    text: string,
    offset: number | undefined,
    edit: (v: string) => Change
  ): MixedTransaction {
    const list = seed(`- A\n- ${text}\n- C\n- small\n`);
    const v = textblockId(list.doc, text);
    const u = textblockId(list.doc, "small");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    page.write(typing(u, "x")).write(typing(v, "y", offset));
    alice.receive(page.flush());
    alice.write(deleteAt(u, 5)).write(edit(v)).write(tab(v)).write(tab(u));
    expectCleanApply(() => page.receiveMerged(alice.flush()));
    return { page, u, v, watch };
  }

  /** Deletes V's first and last characters, then types `typed` at its end. */
  const dropsTheEnds =
    (typed: string) =>
    (v: string): Change =>
    (state) => {
      const tr = state.tr;
      const end = positionIn(state.doc, v);
      const start = positionIn(state.doc, v, 0);
      tr.delete(end - 1, end).delete(start, start + 1);
      if (typed !== "") tr.insertText(typed, tr.mapping.map(end));
      return tr.doc;
    };

  test("the mixed transaction, V rewritten before y: V takes the fallback, the b's name y as their right origin, which shows the writer held x, so x stays deleted", () => {
    const { page, u, v, watch } = mixedTransaction(
      "a".repeat(1_000),
      undefined,
      (v) => (state) =>
        state.tr.insertText(
          "b".repeat(1_000),
          positionIn(state.doc, v, 0),
          positionIn(state.doc, v, 1_000)
        ).doc
    );
    expect(watch.fallbacks).toEqual([[1_001, 1_001]]);
    expect(watch.plans).toEqual([]);
    expect(resultText(page, watch, u)).toBe("small");
    expect(resultText(page, watch, v)).toBe(`${"b".repeat(1_000)}y`);
  });

  test("the mixed transaction, y after V's first character, which the writer drops with the last: the band matches y to its copy, which shows the writer held x, so x stays deleted and y reads once", () => {
    const { page, u, v, watch } = mixedTransaction(`P${"a".repeat(999)}Q`, 1, dropsTheEnds(""));
    expect(watch.fallbacks).toEqual([]);
    expect(watch.plans).toEqual([]);
    expect(resultText(page, watch, u)).toBe("small");
    expect(resultText(page, watch, v)).toBe(`y${"a".repeat(999)}`);
  });

  test("the same, and the writer typed 1,000 b's at V's end: U aligns by its whole table and V alone takes the fallback, nothing shows the writer held x or y, so x comes back in U and y reads twice in V", () => {
    let mixed: MixedTransaction | undefined;
    const calls = alignmentsOf(() => {
      mixed = mixedTransaction(`P${"a".repeat(999)}Q`, 1, dropsTheEnds("b".repeat(1_000)));
    });
    if (mixed === undefined) throw new Error("the mixed transaction did not run");
    const { page, u, v, watch } = mixed;
    // U, "smallx" against Alice's "small", by its whole table; V only through the band, which
    // reaches the cell limit, so the fallback is V's alone.
    expect(calls.whole).toEqual([[6, 5]]);
    expect(calls.band).toEqual([[1_002, 2_000]]);
    expect(watch.fallbacks).toEqual([[1_002, 2_000]]);
    expect(resultText(page, watch, u)).toBe("smallx");
    expect(resultText(page, watch, v)).toBe(`yy${"a".repeat(999)}${"b".repeat(1_000)}`);
  });

  /** Sets `checked` on the list item whose first textblock holds `blockId`. */
  const checking =
    (blockId: string, checked: boolean): Change =>
    (state) =>
      state.tr.setNodeAttribute(itemNode(state.doc, blockId).pos, "checked", checked).doc;

  /** The block ids of the list item the page adds in `checkedAndAdded`, and of its paragraph. */
  const ADDED_ITEM = "the-page-s-item";
  const ADDED_TEXT = "the-page-s-item-text";

  /**
   * Under an item whose paragraph reads P, 999 a's and Q, and which holds a task item T, the page
   * checks T, adds an item N after it and types v after P; Alice saw all three, drops P and Q,
   * types `typed` at the end and Tabs the item, then unchecks her copy of T and deletes her copy
   * of N, all in one merged frame, so no origin of her edits names the page's checked entry or N.
   * Answers, once the page's plan, if it made one, is written: T's `checked`, each item of T's
   * list by its block id and its text, and the paragraph's text; and the alignments it ran.
   */
  function checkedAndAdded(typed: string) {
    const text = `P${"a".repeat(999)}Q`;
    const list = seed(`- A\n- ${text}\n  - [ ] T\n`);
    const v = textblockId(list.doc, text);
    const t = textblockId(list.doc, "T");
    const task = itemId(list.doc, "T");
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    const adding: Change = (state) => {
      const { node, pos } = itemNode(state.doc, t);
      const added = schema.nodes.list_item.create(
        { blockId: ADDED_ITEM },
        schema.nodes.paragraph.create({ blockId: ADDED_TEXT }, schema.text("N"))
      );
      return state.tr.insert(pos + node.nodeSize, added).doc;
    };
    page
      .write(checking(t, true))
      .write(adding)
      .write(typing(v, "v", 1));
    alice.receive(page.flush());
    alice.write(dropsTheEnds(typed)(v)).write(tab(v));
    alice.write(checking(t, false)).write(deleteItem(ADDED_TEXT));
    const sizes = alignmentsOf(() => expectCleanApply(() => page.receiveMerged(alice.flush())));
    expect(watch.mutated).toBe(false);
    expect(watch.plans.length).toBeLessThanOrEqual(1);
    const [planned] = watch.plans;
    const result = planned === undefined ? page.doc : carried(planned);
    const taskList = elementById(result, task).parent;
    if (!(taskList instanceof Y.XmlElement)) throw new Error("no list holds the task item");
    const items = taskList.toArray().map((item) => {
      const first = item instanceof Y.XmlElement ? item.get(0) : undefined;
      if (!(item instanceof Y.XmlElement) || !(first instanceof Y.XmlElement)) {
        throw new Error("the task item's list holds something other than an item");
      }
      return [item.getAttribute("blockId"), textOf(first)];
    });
    const checked: unknown = elementById(result, task).getAttributes().checked;
    return {
      checked,
      items,
      paragraph: textOf(elementById(result, v)),
      sizes,
      task,
      watch,
    };
  }

  test("the page checks a task item nested in the element, adds an item after it and types v after the element's first character; the writer saw all three, deleted the element's first and last characters, Tabbed it, then unchecked its copy of the task item and deleted its copy of the added item, in one merged frame: the band matches v to its copy, which shows the writer held all three, so the uncheck and the delete stand", () => {
    const { checked, items, paragraph, sizes, task, watch } = checkedAndAdded("");
    expect(sizes).toEqual({ band: [[1_002, 1_000]], whole: [] });
    expect(watch.fallbacks).toEqual([]);
    expect(watch.plans).toEqual([]);
    expect(checked).toBe(false);
    expect(items).toEqual([[task, "T"]]);
    expect(paragraph).toBe(`v${"a".repeat(999)}`);
  });

  test("the checked task item and the added item, and the writer typed 1,000 b's at the end: the element takes the fallback, nothing shows the writer held the page's checked entry, its added item or v, so the task item reads checked again, the added item comes back with its block id, and v reads twice", () => {
    const { checked, items, paragraph, sizes, task, watch } = checkedAndAdded("b".repeat(1_000));
    expect(sizes).toEqual({ band: [[1_002, 2_000]], whole: [] });
    expect(watch.fallbacks).toEqual([[1_002, 2_000]]);
    expect(checked).toBe(true);
    expect(items).toEqual([
      [task, "T"],
      [ADDED_ITEM, "N"],
    ]);
    expect(paragraph).toBe(`vv${"a".repeat(999)}${"b".repeat(1_000)}`);
  });

  /**
   * The page deletes the z of P, 500 a's, z, 499 a's and Q; Alice, who has not seen the delete,
   * types a z of her own after the 250th a, drops P and Q, types `typed` at the end and Tabs it.
   * Answers the page's document once its plan, if it made one, is written, and its z's.
   */
  function loggedDelete(typed: string) {
    const text = `P${"a".repeat(500)}z${"a".repeat(499)}Q`;
    const list = seed(`- A\n- ${text}\n`);
    const v = textblockId(list.doc, text);
    const { books, page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    page.write(deleteAt(v, 501));
    expect(books.log.characters(v)).toHaveLength(1);
    page.flush();
    alice
      .write(typing(v, "z", 251))
      .write(deleteAt(v, 0))
      .write(deleteAt(v, 1_001));
    if (typed !== "") alice.write(typing(v, typed));
    alice.write(tab(v));
    expectCleanApply(() => page.receiveMerged(alice.flush()));
    const [planned] = watch.plans;
    const result = planned === undefined ? page.doc : carried(planned);
    const zs = liveCharacters(result, v).filter(({ text: character }) => character === "z");
    return { result, v, watch, zs };
  }

  test("a logged delete in an element the band aligns explains the copy's character, which is deleted, and another writer's equal one stays", () => {
    const { result, v, watch, zs } = loggedDelete("");
    expect(watch.fallbacks).toEqual([]);
    expect(textOf(elementById(result, v))).toBe(`${"a".repeat(250)}z${"a".repeat(749)}`);
    // Alice's copy's text starts at her clock 5: her own z, at 250, stays, and the copy of the z
    // the page deleted, at 501, is deleted by its id.
    expect(zs).toEqual([{ id: { client: ALICE, clock: 255 }, text: "z" }]);
    expect(watch.plans[0].plan.deletes).toEqual([
      { id: { client: ALICE, clock: 506 }, kind: "fresh-character", length: 1 },
    ]);
  });

  test("a logged delete in an element that takes the fallback explains nothing: the copy's character comes back, and another writer's equal one stays", () => {
    const { result, v, watch, zs } = loggedDelete("b".repeat(1_000));
    expect(watch.fallbacks).toEqual([[1_001, 2_001]]);
    expect(textOf(elementById(result, v))).toBe(
      `${"a".repeat(250)}z${"a".repeat(250)}z${"a".repeat(499)}${"b".repeat(1_000)}`
    );
    // Each z is an item of Alice's copy, whose text starts at her clock 1,005, after her b's, by
    // its id: her own z at 250, then the copy of the z the page deleted, at 501, which comes back.
    expect(zs).toEqual([
      { id: { client: ALICE, clock: 1_255 }, text: "z" },
      { id: { client: ALICE, clock: 1_506 }, text: "z" },
    ]);
    expect(watch.plans).toEqual([]);
  });

  test("the page types an authored y into 1,000 a's; a writer who did not see it types 1,001 b's at the end, Tabs the item and, after her copy, types a y in the page's look into it, in one merged frame: the element takes the fallback by its sizes alone, her y is no copy of the page's, so the page's y is carried, at the copy's start, and reads once", () => {
    const text = "a".repeat(1_000);
    const list = seed(`- A\n- ${text}\n`);
    const v = textblockId(list.doc, text);
    const page = new Writer(PAGE, list);
    const watch = watchCarry(page.doc);
    const alice = new Writer(ALICE, list);
    // Her y equals the page's in content and marks, authorship included.
    const typesAuthoredY =
      (offset: number): Change =>
      (state) => {
        const authored = schema.marks.proofAuthored.create({ by: "human:bob" });
        const y = schema.text("y", [authored]);
        return state.tr.insert(positionIn(state.doc, v, offset), y).doc;
      };
    page.write(typesAuthoredY(500));
    alice
      .write(typing(v, "b".repeat(1_001)))
      .write(tab(v))
      .write(typesAuthoredY(250));
    expectCleanApply(() => page.receiveMerged(alice.flush()));
    expect(alignment.fallsBackBySize(1_001, 2_002)).toBe(true);
    expect(watch.fallbacks).toEqual([[1_001, 2_002]]);
    expect(resultText(page, watch, v)).toBe(
      `y${"a".repeat(250)}y${"a".repeat(750)}${"b".repeat(1_001)}`
    );
  });
});

describe("the unlike pool", () => {
  const his = '{"proofAuthored":"bob"}';
  const hers = '{"proofAuthored":"alice"}';
  /**
   * A unit whose one letter, an a of another writer than the page in his look, the alignment
   * matched to the replacer's a in hers, which she wrote after her copy where `later`.
   */
  const unitWith = (later: boolean): AlignedUnit => ({
    absent: new Map(),
    copyClock: 0,
    deletes: [],
    element: undefined,
    fallback: undefined,
    fallsBack: false,
    logged: [],
    matches: Int32Array.of(0),
    moves: [],
    order: { children: [], hidden: [], origins: [] },
    record: undefined,
    replacer: ALICE,
    target: new Y.XmlElement("paragraph"),
    targetBlockId: "unit",
    targetLength: 1,
    targetTokens: [
      {
        client: ALICE,
        clock: 0,
        fresh: true,
        key: "a",
        later,
        length: 1,
        live: true,
        marks: hers,
        offset: 0,
      },
    ],
    tokens: [
      {
        client: CAROL,
        clock: 0,
        key: "a",
        length: 1,
        marks: his,
        node: { kind: "text", marks: { proofAuthored: "bob" }, text: "a" },
        own: false,
      },
    ],
  });

  test("an a the replacer wrote after her copy, matched to another writer's in other marks, is no spare of the page's a in her look; one of her copy is", () => {
    expect(new UnlikePool(unitWith(true)).take("a", hers, 1, 0, true)).toBe(false);
    expect(new UnlikePool(unitWith(false)).take("a", hers, 1, 0, true)).toBe(true);
  });
});

describe("the spare pool's counts by run", () => {
  const hers = '{"proofAuthored":"alice"}';
  const his = '{"proofAuthored":"bob"}';
  /** An a of the replacer's copy, in her look. */
  const copied = (clock: number): alignment.TargetToken => ({
    client: ALICE,
    clock,
    fresh: true,
    key: "a",
    later: false,
    length: 1,
    live: true,
    marks: hers,
    offset: clock,
  });
  /** A unit whose target holds two a's of her copy and nothing matched, with `tokens`. */
  const unitOf = (tokens: AlignedUnit["tokens"], fallback: boolean): AlignedUnit => ({
    absent: new Map(),
    copyClock: 0,
    deletes: [],
    element: undefined,
    fallback: fallback ? [tokens.length, 2] : undefined,
    fallsBack: false,
    logged: [],
    matches: new Int32Array(tokens.length).fill(-1),
    moves: [],
    order: { children: [], hidden: [], origins: [] },
    record: undefined,
    replacer: ALICE,
    target: new Y.XmlElement("paragraph"),
    targetBlockId: "unit",
    targetLength: 2,
    targetTokens: [copied(0), copied(1)],
    tokens,
  });
  /** An a of the unit, the page's own or Carol's. */
  const letter = (own: boolean): AlignedUnit["tokens"][number] => ({
    client: own ? PAGE : CAROL,
    clock: 0,
    key: "a",
    length: 1,
    marks: his,
    node: { kind: "text", marks: { proofAuthored: "bob" }, text: "a" },
    own,
  });

  test("a count of a's that a throw cuts short leaves none behind: once keepSurplus throws after counting Carol's a, a fresh pool of the copy's two a's holds both", () => {
    new Y.Doc().transact((transaction) => {
      const reading = { transaction, unwritten: new ItemRangeSet([]) };
      // Carol's a is counted, then the boundary of the page's own a throws.
      const fails = unitOf([letter(false), letter(true)], true);
      expect(() =>
        sparePool(reading, NO_LOG, fails, () => {
          throw new Error("boundary");
        })
      ).toThrow("boundary");
      const pool = sparePool(reading, NO_LOG, unitOf([], false), () => -1);
      expect(pool.size).toBe(2);
      expect([1, 2, 3].map(() => pool.take("a", hers))).toEqual([true, true, false]);
    });
  });

  test("a copy whose inline node holds a BigInt attribute throws in a unit that falls back by its sizes after its a's are counted; the next pool of the copy's two a's holds both", () => {
    const doc = new Y.Doc();
    doc.transact((transaction) => {
      const target = new Y.XmlElement("paragraph");
      doc.getXmlFragment("prosemirror").insert(0, [target]);
      const text = new Y.XmlText();
      const node = new Y.XmlElement("hardbreak");
      target.insert(0, [text, node]);
      text.insert(0, "aa");
      // `inlineKey` writes a node's attributes as JSON, which holds no BigInt.
      node.setAttribute("n", 1n as unknown as string);
      const reading = { transaction, unwritten: new ItemRangeSet([]) };
      const fallsBack: AlignedUnit = {
        ...unitOf([], true),
        fallsBack: true,
        replacer: doc.clientID,
        target,
        targetTokens: [],
      };
      expect(() => sparePool(reading, NO_LOG, fallsBack, () => -1)).toThrow(TypeError);
      const pool = sparePool(reading, NO_LOG, unitOf([], false), () => -1);
      expect(pool.size).toBe(2);
      expect([1, 2, 3].map(() => pool.take("a", hers))).toEqual([true, true, false]);
    });
  });
});

describe("the reads of a target that build no tokens, against its tokens", () => {
  /** An empty document of `client`. */
  function emptyDoc(client: number): Y.Doc {
    const doc = new Y.Doc();
    doc.clientID = client;
    return doc;
  }

  /** A text that reads `content`, to write into a copy. */
  function yText(content: string): Y.XmlText {
    const text = new Y.XmlText();
    text.insert(0, content);
    return text;
  }

  /** Writes Alice's copy into `alice`, in one transaction: a paragraph `twin` of `children`. */
  function writeCopy(alice: Y.Doc, children: (Y.XmlText | Y.XmlElement)[]): Y.XmlElement {
    const twin = new Y.XmlElement("paragraph");
    twin.insert(0, children);
    twin.setAttribute("blockId", "twin");
    alice.getXmlFragment("prosemirror").insert(0, [twin]);
    return twin;
  }

  /**
   * Applies what `writer` holds to an empty page and reads Alice's copy there inside the page's
   * transaction, as the planner does. Expects the reads a unit that falls back by its sizes makes
   * without building tokens to answer as the copy's tokens do: `targetLength` their count, and
   * `forEachCopyToken` the key and marks of each live token of her copy (`inCopy`), in order.
   * Answers the tokens.
   */
  function mirrored(writer: Y.Doc): alignment.TargetToken[] {
    const page = emptyDoc(PAGE);
    let read:
      | { copy: (string | undefined)[][]; length: number; tokens: alignment.TargetToken[] }
      | undefined;
    const reads = (transaction: Y.Transaction) => {
      if (transaction.local) return;
      const reading = { transaction, unwritten: new ItemRangeSet([]) };
      const twin = elementById(page, "twin");
      const copy: (string | undefined)[][] = [];
      carryTarget.forEachCopyToken(reading, twin, ALICE, (key, marks) => copy.push([key, marks]));
      const length = carryTarget.targetLength(reading, twin);
      read = { copy, length, tokens: carryTarget.targetTokens(reading, twin, ALICE) };
    };
    page.on("afterTransaction", reads);
    Y.applyUpdate(page, Y.encodeStateAsUpdate(writer));
    page.off("afterTransaction", reads);
    if (read === undefined) throw new Error("the page read no transaction");
    const { copy, length, tokens } = read;
    expect(length).toBe(tokens.length);
    expect(copy).toEqual(
      tokens
        .filter((token) => token.live && alignment.inCopy(token, ALICE))
        .map(({ key, marks }) => [key, marks])
    );
    return tokens;
  }

  test("a surrogate pair is one token", () => {
    const alice = emptyDoc(ALICE);
    writeCopy(alice, [yText("a\u{1F600}b")]);
    expect(mirrored(alice).map(({ key }) => key)).toEqual(["a", "\u{1F600}", "b"]);
  });

  test("a letter Yjs collected before it reached the page is a wildcard, not live", () => {
    const alice = emptyDoc(ALICE);
    const twin = writeCopy(alice, [yText("abc")]);
    (twin.get(0) as Y.XmlText).delete(1, 1);
    expect(mirrored(alice).map(({ key, live }) => [key, live])).toEqual([
      ["a", true],
      [alignment.WILDCARD, false],
      ["c", true],
    ]);
  });

  test("a text the frame wrote and deleted, its content kept, reads as tokens that are not live", () => {
    const alice = emptyDoc(ALICE);
    alice.gc = false;
    const twin = writeCopy(alice, [yText("ab")]);
    twin.insert(1, [yText("cd")]);
    twin.delete(1, 1);
    expect(mirrored(alice).map(({ key, live }) => [key, live])).toEqual([
      ["a", true],
      ["b", true],
      ["c", false],
      ["d", false],
    ]);
  });

  test("another writer's format item in the copy gives its letters its look", () => {
    const alice = emptyDoc(ALICE);
    writeCopy(alice, [yText("abcd")]);
    const carol = emptyDoc(CAROL);
    Y.applyUpdate(carol, Y.encodeStateAsUpdate(alice));
    (elementById(carol, "twin").get(0) as Y.XmlText).format(1, 2, { strong: true });
    expect(mirrored(carol).map(({ key, marks }) => [key, marks])).toEqual([
      ["a", "{}"],
      ["b", '{"strong":true}'],
      ["c", '{"strong":true}'],
      ["d", "{}"],
    ]);
  });

  test("a letter she typed into her copy after it, and a text she wrote after it, are no copy", () => {
    const alice = emptyDoc(ALICE);
    const twin = writeCopy(alice, [rawBreak(), yText("abc")]);
    (twin.get(1) as Y.XmlText).insert(1, "x");
    twin.insert(0, [yText("yz")]);
    const tokens = mirrored(alice);
    expect(tokens.filter(({ later }) => later === true).map(({ key }) => key)).toEqual([
      "y",
      "z",
      "x",
    ]);
  });

  test("her inline node is of the copy, and another writer's is not", () => {
    const alice = emptyDoc(ALICE);
    writeCopy(alice, [yText("ab"), rawBreak(), yText("c")]);
    const carol = emptyDoc(CAROL);
    Y.applyUpdate(carol, Y.encodeStateAsUpdate(alice));
    elementById(carol, "twin").insert(3, [rawBreak()]);
    const breaks = mirrored(carol).filter(({ key }) => alignment.isInlineKey(key));
    expect(breaks.map(({ client }) => client)).toEqual([ALICE, CAROL]);
  });
});

/** A hard break, written straight through Yjs with the attributes the binding gives one. */
function rawBreak(): Y.XmlElement {
  const hardbreak = new Y.XmlElement("hardbreak");
  // Yjs types attribute values by the element's type parameter; the binding writes this one.
  hardbreak.setAttribute("isInline", false as unknown as string);
  return hardbreak;
}

/** Types `text` at the end of the first text of `writer`'s live textblock `blockId`. */
function appendToFirstText(writer: Writer, blockId: string, text: string): void {
  writeRaw(writer, (doc) => {
    const first = elementById(doc, blockId).get(0);
    if (!(first instanceof Y.XmlText)) throw new Error("the textblock's first child is no text");
    first.insert(first.length, text);
  });
}

/** Runs `run` with `absentNodes` reading each target token as `reading` gives it. */
function absentNodesReading(
  reading: (
    token: alignment.TargetToken,
    at: number,
    target: readonly alignment.TargetToken[]
  ) => alignment.TargetToken,
  run: () => void
): void {
  const read = absent.absentNodes;
  const spy = spyOn(absent, "absentNodes").mockImplementation((target, ...rest) =>
    read(target.map(reading), ...rest)
  );
  try {
    run();
  } finally {
    spy.mockRestore();
  }
}

/** How a seam over `targetTokens` reads a twin: `read` answers as the source does. */
type TwinReading = (
  twin: Y.XmlElement,
  replacer: number | undefined,
  read: () => alignment.TargetToken[]
) => alignment.TargetToken[];

const asItIs: TwinReading = (_twin, _replacer, read) => read();

/**
 * The guard of the twin's whole subtree, as first agreed: a twin whose highest clock of the
 * replacer's is no attribute of its own proves nothing.
 */
const wholeSubtreeGuard: TwinReading = (twin, replacer, read) => {
  const tokens = read();
  let highest: Y.Item | undefined;
  const pending = twin._item === null ? [] : [twin._item];
  for (let item = pending.pop(); item !== undefined; item = pending.pop()) {
    const end = item.id.clock + item.length;
    if (
      item.id.client === replacer &&
      (highest === undefined || end > highest.id.clock + highest.length)
    ) {
      highest = item;
    }
    if (!(item.content instanceof Y.ContentType)) continue;
    for (let child = item.content.type._start; child !== null; child = child.right)
      pending.push(child);
    for (const entry of item.content.type._map.values()) {
      for (let value: Y.Item | null = entry; value !== null; value = value.left)
        pending.push(value);
    }
  }
  const proves = highest?.parent === twin && highest.parentSub !== null;
  return proves ? tokens : tokens.map((token) => ({ ...token, copyRun: false }));
};

/** The twin read with only its live attribute items, its overwritten ones hidden. */
const liveAttributesOnly: TwinReading = (twin, _replacer, read) => {
  const lefts = [...twin._map.values()].map((entry) => [entry, entry.left] as const);
  for (const [entry] of lefts) entry.left = null;
  try {
    return read();
  } finally {
    for (const [entry, left] of lefts) entry.left = left;
  }
};

/** Runs `run` with `targetTokens` reading each twin as `reading` does, handing `seen` each answer. */
function targetTokensReading(
  reading: TwinReading,
  run: () => void,
  seen: (tokens: readonly alignment.TargetToken[]) => void = () => {}
): void {
  const read = carryTarget.targetTokens;
  const spy = spyOn(carryTarget, "targetTokens").mockImplementation((source, twin, replacer) => {
    const tokens = reading(twin, replacer, () => read(source, twin, replacer));
    seen(tokens);
    return tokens;
  });
  try {
    run();
  } finally {
    spy.mockRestore();
  }
}

/**
 * Runs `run` with `lostRuns` checking the boundary before its absent branch, so that it skips
 * every token of the page's at or below the boundary at its first check. Once `explainLogged`,
 * which reads a unit after its alignment and before `lostRuns`, has read it, each inline node of
 * the page's that nothing matched and that lies at or below the boundary the planner hands it
 * reads as no token of the page's. Answers whether a unit was read so.
 */
function boundaryFirst(run: () => void): boolean {
  const explain = explanation.explainLogged;
  let reached = false;
  // The seam leans on how the planner calls `explainLogged`, which no type pins: `explain` hands
  // it the unit's own tokens array, which `lostRuns` reads next, and `held`, the boundary that
  // `lostRuns` reads for the same replacer and copy clock; and it calls it only for a unit with
  // logged deletes, so a unit that logs none never reaches the seam, which `reached` reports.
  const spy = spyOn(explanation, "explainLogged").mockImplementation(
    (unit, target, matches, replacer, logged, order, members, held, refused) => {
      const explained = explain(
        unit,
        target,
        matches,
        replacer,
        logged,
        order,
        members,
        held,
        refused
      );
      const tokens = unit as alignment.UnitToken[];
      tokens.forEach((token, at) => {
        if (
          token.own &&
          alignment.isInlineKey(token.key) &&
          matches[at] < 0 &&
          token.clock <= held(token.client)
        ) {
          tokens[at] = { ...token, own: false };
        }
      });
      reached = true;
      return explained;
    }
  );
  try {
    run();
  } finally {
    spy.mockRestore();
  }
  return reached;
}

describe("an inline node of the page's beside a letter the replacer appended to a text after her copy", () => {
  type Appends =
    | "nothing"
    | "a"
    | "a after Carol's c"
    | "a after a bold and an unbold"
    | "x, y and a in three writes"
    | "a in a twin written attributes first";
  /**
   * Straight through Yjs, Bob types b after a as a text of its own, then his break between them,
   * so the copy's evidence of what Alice saw of his, her b's match, stays below his break; Alice
   * and Carol have seen both. He then types a and a break after his break and deletes both: his
   * log holds the a, and his Undo keeps the break's item, so his members read a, break, a, break,
   * b. Alice Tabs. With `appends` "a" she types a at the end of her copy's first text; with "a
   * after Carol's c", Carol, who has her copy, types c there first, and Alice, who has Carol's c,
   * types a after it; with "a after a bold and an unbold", she bolds and unbolds that text's last
   * letter first, so her a follows her removed format item; with "x, y and a in three writes",
   * Bob has also typed y after his a and deleted it, which his log holds, and Alice types x, y and
   * a there one write each, so each letter reaches Bob as an item of its own, after the one
   * before; with "a in a twin written attributes first", she replaces his item by hand instead of
   * a Tab (`attributesFirst`), so her copy's subtree ends with a letter, and types a after it.
   * Bob gets all of it in one frame, as the senders wrote it or, through the `relay` "room", as
   * the room's catch-up batch of what it re-encoded. Alice's a stands before no item, so it is
   * not `later`; were it part of the copy, its only way into the members would pair it with Bob's
   * deleted a, which the carry would then delete, and her break with his deleted one, so his break
   * would read absent and come back beside hers.
   */
  function appendedBesideBreak(appends: Appends, relay: Relay = "sender") {
    const list = seed("- first\n- a\n");
    const unit = textblockId(list.doc, "a");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    const undo = new Y.UndoManager(page.doc.getXmlFragment("prosemirror"), {
      trackedOrigins: new Set([ySyncPluginKey]),
    });
    writeRaw(page, (doc) => elementById(doc, unit).insert(1, [new Y.XmlText("b")]));
    writeRaw(page, (doc) => elementById(doc, unit).insert(1, [rawBreak()]));
    const seen = page.flush();
    alice.receive(seen);
    carol.receive(seen);
    const room = new Writer(SERVER, list).receive(seen);
    if (appends === "x, y and a in three writes") {
      writeRaw(page, (doc) => {
        const first = elementById(doc, unit).get(0);
        if (!(first instanceof Y.XmlText)) throw new Error("Bob's first child is no text");
        first.insert(1, "y");
      });
      writeRaw(page, (doc) => {
        const first = elementById(doc, unit).get(0);
        if (!(first instanceof Y.XmlText)) throw new Error("Bob's first child is no text");
        first.delete(1, 1);
      });
    }
    writeRaw(page, (doc) => {
      const paragraph = elementById(doc, unit);
      const own = paragraph.get(1);
      if (!(own instanceof Y.XmlElement)) throw new Error("Bob's break is not second");
      paragraph.insert(2, [new Y.XmlText("a"), own.clone()]);
    });
    writeRaw(page, (doc) => {
      const paragraph = elementById(doc, unit);
      const typed = paragraph.get(2);
      if (!(typed instanceof Y.XmlText)) throw new Error("Bob's typed a is not third");
      typed.delete(0, 1);
      paragraph.delete(3, 1);
    });
    expect(undo.undoStack.length).toBeGreaterThan(0);
    page.flush();
    if (appends === "a in a twin written attributes first") attributesFirst(alice, unit);
    else alice.write(tab(unit));
    const frames = alice.flush();
    if (appends === "a after Carol's c") {
      carol.receive(frames);
      appendToFirstText(carol, unit, "c");
      const fromCarol = carol.flush();
      frames.push(...fromCarol);
      alice.receive(fromCarol);
    }
    if (appends === "a after a bold and an unbold") {
      for (const strong of [true, null]) {
        writeRaw(alice, (doc) => {
          const first = elementById(doc, unit).get(0);
          if (!(first instanceof Y.XmlText)) throw new Error("the copy's first child is no text");
          first.format(first.length - 1, 1, { strong });
        });
      }
    }
    if (appends === "x, y and a in three writes") {
      for (const letter of "xy") appendToFirstText(alice, unit, letter);
    }
    if (appends !== "nothing") {
      appendToFirstText(alice, unit, "a");
      frames.push(...alice.flush());
    }
    const deliver = () => page.receiveMerged(relayed(room, frames, relay));
    const texts = () => textsOf(resultDocs(page, watch, [alice, carol]), unit);
    return { deliver, texts, watch };
  }

  /**
   * Straight through Yjs, replaces the list item that holds `writer`'s textblock `blockId` with a
   * copy of it written attributes first: the item and the textblock with their attributes, then
   * the textblock's children, an empty text, a break and b, then the empty text's a, which is
   * the last item the copy writes.
   */
  function attributesFirst(writer: Writer, blockId: string): void {
    writeRaw(writer, (doc) => {
      const old = elementById(doc, blockId);
      const item = old.parent;
      const list = item instanceof Y.XmlElement ? item.parent : null;
      if (!(item instanceof Y.XmlElement && list instanceof Y.XmlElement)) {
        throw new Error("the textblock is in no list item");
      }
      const copyOf = (element: Y.XmlElement): Y.XmlElement => {
        const copied = new Y.XmlElement(element.nodeName);
        for (const [key, value] of Object.entries(element.getAttributes())) {
          if (value !== undefined) copied.setAttribute(key, value);
        }
        return copied;
      };
      const twin = copyOf(old);
      const copy = copyOf(item);
      copy.insert(0, [twin]);
      const at = list.toArray().indexOf(item);
      list.delete(at, 1);
      list.insert(at, [copy]);
    });
    writeRaw(writer, (doc) =>
      elementById(doc, blockId).insert(0, [new Y.XmlText(), rawBreak(), new Y.XmlText("b")])
    );
    appendToFirstText(writer, blockId, "a");
  }

  for (const [appends, text] of [
    ["a", "aa<hardbreak>b"],
    ["a after Carol's c", "aca<hardbreak>b"],
    ["a after a bold and an unbold", "aa<hardbreak>b"],
  ] as const) {
    test(`Alice Tabs and appends ${appends} to her copy's first text: every page reads Bob's break once; with every token of hers held, his break comes back beside hers`, () => {
      const row = appendedBesideBreak(appends);
      row.deliver();
      expect(row.texts()).toEqual([text, text, text]);
      const control = appendedBesideBreak(appends);
      absentNodesReading((token) => ({ ...token, copyRun: true }), control.deliver);
      expect(control.texts().map((read) => read.split("<hardbreak>").length - 1)).toEqual([
        2, 2, 2,
      ]);
    });
  }

  test("Alice Tabs and appends nothing: every page reads Bob's break once, which the page holds, so it writes nothing", () => {
    const row = appendedBesideBreak("nothing");
    row.deliver();
    expect(row.texts()).toEqual(["a<hardbreak>b", "a<hardbreak>b", "a<hardbreak>b"]);
    expect(row.watch.plans).toEqual([]);
  });

  for (const relay of RELAYS) {
    test(`Alice Tabs and types x, y and a at the end of her copy's first text one write each, which reach Bob through the ${relay} relay in one frame: every page reads Bob's break once; with only her x free, as the walk back over format items alone left it, his break comes back beside hers`, () => {
      const row = appendedBesideBreak("x, y and a in three writes", relay);
      row.deliver();
      const reads = row.texts();
      expect(reads.map((text) => text.split("<hardbreak>").length - 1)).toEqual([1, 1, 1]);
      const control = appendedBesideBreak("x, y and a in three writes", relay);
      absentNodesReading(
        (token) => (token.key === "x" ? token : { ...token, copyRun: true }),
        control.deliver
      );
      const controlRead = control.texts();
      expect(controlRead.map((text) => text.split("<hardbreak>").length - 1)).toEqual([2, 2, 2]);
    });
  }

  test("a twin written attributes first, whose subtree ends with Alice's a, proves nothing, so her a after it stands free and every page reads Bob's break once; with the proof her chain of a's gives without that guard, his break comes back beside hers", () => {
    const text = "aa<hardbreak>b";
    const row = appendedBesideBreak("a in a twin written attributes first");
    row.deliver();
    expect(row.texts()).toEqual([text, text, text]);
    const control = appendedBesideBreak("a in a twin written attributes first");
    absentNodesReading(
      (token) => (token.key === "a" ? { ...token, copyRun: true } : token),
      control.deliver
    );
    expect(control.texts().map((read) => read.split("<hardbreak>").length - 1)).toEqual([2, 2, 2]);
  });

  /**
   * Bob types a break after abc, which Alice sees, and Alice Tabs. In the same frame, `editor`
   * bolds her copy's b or types z after its a, which splits her copy's one item of abc. Answers
   * what every page reads and whether each of Alice's copied tokens, her fresh ones not `later`,
   * is proven, with `targetTokens` reading each twin as `reading` does.
   */
  function splitCopy(editor: "Carol" | "Alice", edit: "bold" | "insert", reading = asItIs) {
    const list = seed("- first\n- abc\n");
    const unit = textblockId(list.doc, "abc");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    writeRaw(page, (doc) => elementById(doc, unit).insert(1, [rawBreak()]));
    const seen = page.flush();
    alice.receive(seen);
    carol.receive(seen);
    alice.write(tab(unit));
    const frames = alice.flush();
    const writer = editor === "Carol" ? carol.receive(frames) : alice;
    writeRaw(writer, (doc) => {
      const first = elementById(doc, unit).get(0);
      if (!(first instanceof Y.XmlText)) throw new Error("the copy's first child is no text");
      if (edit === "bold") first.format(1, 1, { strong: true });
      else first.insert(1, "z");
    });
    frames.push(...writer.flush());
    const proven: boolean[] = [];
    targetTokensReading(
      reading,
      () => page.receiveMerged(frames),
      (tokens) => {
        for (const { client, copyRun, fresh, later } of tokens) {
          if (client === ALICE && fresh && !later) proven.push(copyRun === true);
        }
      }
    );
    return { proven, texts: textsOf(resultDocs(page, watch, [alice, carol]), unit) };
  }

  for (const edit of ["bold", "insert"] as const) {
    test(`Carol or Alice herself ${edit === "bold" ? "bolds Alice's copied b" : "types z inside Alice's copied abc"} in the frame of her Tab: every copied token of Alice's stays proven, and every page reads Bob's break once; under the guard of the twin's whole subtree, Alice's own edit proves none of them`, () => {
      const text = edit === "bold" ? "abc<hardbreak>" : "azbc<hardbreak>";
      for (const editor of ["Carol", "Alice"] as const) {
        const row = splitCopy(editor, edit);
        expect(row.proven.length).toBeGreaterThan(0);
        expect(row.proven.every(Boolean)).toBe(true);
        expect(row.texts).toEqual([text, text, text]);
      }
      const carol = splitCopy("Carol", edit, wholeSubtreeGuard);
      expect(carol.proven.every(Boolean)).toBe(true);
      const control = splitCopy("Alice", edit, wholeSubtreeGuard);
      expect(control.proven.length).toBeGreaterThan(0);
      expect(control.proven.some(Boolean)).toBe(false);
      expect(control.texts).toEqual([text, text, text]);
    });
  }

  /**
   * Straight through Yjs, Bob types b and then a break after a, which Alice sees. Unseen, he types
   * a break and b between b and his break and deletes both: his log holds the b, and his Undo
   * keeps the break's item, so his members read a, b, break, b, his break. Alice Tabs, then sets
   * her copy of his break's attribute again, types b in a new text after it, and sets her copy's
   * block id again, in the frame of her Tab. The block id she sets writes an attribute item after
   * her new b and overwrites the one her copy wrote. Held, her new b's only way into the members
   * would pair it with his deleted b and her break with his deleted one, so his break would read
   * absent, with one place, after her new b, and come back.
   */
  function overwrittenBlockId() {
    const list = seed("- first\n- a\n");
    const unit = textblockId(list.doc, "a");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const undo = new Y.UndoManager(page.doc.getXmlFragment("prosemirror"), {
      trackedOrigins: new Set([ySyncPluginKey]),
    });
    writeRaw(page, (doc) => elementById(doc, unit).insert(1, [new Y.XmlText("b"), rawBreak()]));
    alice.receive(page.flush());
    writeRaw(page, (doc) => elementById(doc, unit).insert(2, [rawBreak(), new Y.XmlText("b")]));
    writeRaw(page, (doc) => {
      const paragraph = elementById(doc, unit);
      const typed = paragraph.get(3);
      if (!(typed instanceof Y.XmlText)) throw new Error("Bob's second b is not fourth");
      typed.delete(0, 1);
      paragraph.delete(2, 1);
    });
    expect(undo.undoStack.length).toBeGreaterThan(0);
    page.flush();
    alice.write(tab(unit));
    writeRaw(alice, (doc) => {
      const copied = elementById(doc, unit).get(1);
      if (!(copied instanceof Y.XmlElement)) throw new Error("the copy's break is not second");
      // Yjs types attribute values by the element's type parameter; the binding writes this one.
      copied.setAttribute("isInline", false as unknown as string);
    });
    writeRaw(alice, (doc) => {
      const paragraph = elementById(doc, unit);
      paragraph.insert(paragraph.length, [new Y.XmlText("b")]);
    });
    writeRaw(alice, (doc) => {
      const paragraph = elementById(doc, unit);
      const blockId = paragraph.getAttribute("blockId");
      if (blockId === undefined) throw new Error("the copy has no block id");
      paragraph.setAttribute("blockId", blockId);
    });
    const frames = alice.flush();
    return {
      deliver: () => page.receiveMerged(frames),
      texts: () => textsOf(resultDocs(page, watch, [alice]), unit),
    };
  }

  test("Alice's b after her copy, followed by her block id set again, which overwrites her copy's, stays free, and every page reads Bob's break once; with only the live attribute items read, the run stretches over her b, and his break comes back", () => {
    const row = overwrittenBlockId();
    row.deliver();
    expect(row.texts()).toEqual(["ab<hardbreak>b", "ab<hardbreak>b"]);
    const control = overwrittenBlockId();
    targetTokensReading(liveAttributesOnly, control.deliver);
    expect(control.texts().map((read) => read.split("<hardbreak>").length - 1)).toEqual([2, 2]);
  });

  /**
   * Straight through Yjs, Bob types his break `before` or after a, which Alice sees. Unseen, he
   * types a and a break between them, the break next to his first, and deletes both: his log
   * holds the a, and his Undo keeps the break's item, so his members read his first break, a,
   * break, a, or the same the other way round. Alice Tabs and types a in a text of its own on the
   * far side of her copy of his break, as y-prosemirror writes a letter typed beyond a
   * textblock's last or first inline node: its first letter has neither origin nor right origin.
   * Were it part of the copy, its only way into the members would pair it with Bob's deleted a
   * and her break with his deleted one, so his break would read absent and come back.
   */
  function newTextBesideBreak(before: boolean) {
    const list = seed("- first\n- a\n");
    const unit = textblockId(list.doc, "a");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const undo = new Y.UndoManager(page.doc.getXmlFragment("prosemirror"), {
      trackedOrigins: new Set([ySyncPluginKey]),
    });
    writeRaw(page, (doc) => elementById(doc, unit).insert(before ? 0 : 1, [rawBreak()]));
    alice.receive(page.flush());
    const typed = before ? [new Y.XmlText("a"), rawBreak()] : [rawBreak(), new Y.XmlText("a")];
    writeRaw(page, (doc) => elementById(doc, unit).insert(1, typed));
    writeRaw(page, (doc) => {
      const paragraph = elementById(doc, unit);
      const text = paragraph.get(before ? 1 : 2);
      if (!(text instanceof Y.XmlText)) throw new Error("Bob's typed a is not where he typed it");
      text.delete(0, 1);
      paragraph.delete(before ? 2 : 1, 1);
    });
    expect(undo.undoStack.length).toBeGreaterThan(0);
    page.flush();
    alice.write(tab(unit));
    writeRaw(alice, (doc) => {
      const paragraph = elementById(doc, unit);
      paragraph.insert(before ? 0 : paragraph.length, [new Y.XmlText("a")]);
    });
    const frames = alice.flush();
    const deliver = () => page.receiveMerged(frames);
    const texts = () => textsOf(resultDocs(page, watch, [alice]), unit);
    return { deliver, texts };
  }

  for (const before of [false, true]) {
    test(`Alice Tabs and types a in a new text ${before ? "before" : "after"} her copy's break: every page reads Bob's break once; with every token of hers held and none later, his break comes back`, () => {
      const row = newTextBesideBreak(before);
      row.deliver();
      expect(row.texts()).toEqual(["a<hardbreak>a", "a<hardbreak>a"]);
      const control = newTextBesideBreak(before);
      absentNodesReading((token) => ({ ...token, copyRun: true, later: false }), control.deliver);
      expect(control.texts().map((read) => read.split("<hardbreak>").length - 1)).toEqual([2, 2]);
    });
  }

  /**
   * Straight through Yjs, Bob types b and a break after a, which Alice sees, then deletes both:
   * his log holds the b, and his Undo keeps the break's item. He then types a break after a,
   * which Alice never sees, so his members read a, his new break, b, his first break. Alice Tabs
   * and types a at the end of her copy's first text, before her copy of his first break. With her
   * a held to a member like the copy's other letters, the copy has no way into the members: both
   * its a's need his one a. Freed, her a would leave a way, which reads his new break absent with
   * one place, and the carry would write it.
   */
  function noWayCopy() {
    const list = seed("- first\n- a\n");
    const unit = textblockId(list.doc, "a");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const undo = new Y.UndoManager(page.doc.getXmlFragment("prosemirror"), {
      trackedOrigins: new Set([ySyncPluginKey]),
    });
    writeRaw(page, (doc) => elementById(doc, unit).insert(1, [new Y.XmlText("b"), rawBreak()]));
    alice.receive(page.flush());
    writeRaw(page, (doc) => {
      const paragraph = elementById(doc, unit);
      const typed = paragraph.get(1);
      if (!(typed instanceof Y.XmlText)) throw new Error("Bob's b is not second");
      typed.delete(0, 1);
      paragraph.delete(2, 1);
    });
    writeRaw(page, (doc) => elementById(doc, unit).insert(1, [rawBreak()]));
    expect(undo.undoStack.length).toBeGreaterThan(0);
    page.flush();
    alice.write(tab(unit));
    appendToFirstText(alice, unit, "a");
    const frames = alice.flush();
    return { deliver: () => page.receiveMerged(frames), watch };
  }

  test("where the copy has no way into the members while the appended letter is held like the others, freeing it shows no node absent; with only her a free and read as a wildcard, which stands free in every way, the page writes Bob's new break", () => {
    const row = noWayCopy();
    row.deliver();
    expect(row.watch.plans).toEqual([]);
    const control = noWayCopy();
    absentNodesReading(
      (token, at, target) =>
        at === target.map(({ key }) => key).lastIndexOf("a")
          ? { ...token, key: alignment.WILDCARD }
          : { ...token, copyRun: true },
      control.deliver
    );
    const { plan } = onlyPlan(control.watch);
    expect(plan.units.flatMap(({ runs }) => runs)).toEqual([
      {
        content: [
          { attributes: { isInline: false }, children: [], kind: "element", nodeName: "hardbreak" },
        ],
        offset: 1,
      },
    ]);
  });
});

/** A hard break as the carry writes one. */
const HARD_BREAK: CarriedNode = {
  attributes: { isInline: false },
  children: [],
  kind: "element",
  nodeName: "hardbreak",
};

describe("an inline node of the page's that the copy cannot hold, below the boundary another of its nodes raises", () => {
  const firstBreak = [{ content: [HARD_BREAK], offset: 0 }];

  /**
   * Bob's edits of `unitId`, which reads b, c, a break and d: he deletes d and then the break,
   * which his Undo keeps, then puts a break at the start and another after c.
   */
  function deletesThenPutsBreaks(page: Writer, unitId: string): void {
    const undo = new Y.UndoManager(page.doc.getXmlFragment("prosemirror"), {
      trackedOrigins: new Set([ySyncPluginKey]),
    });
    writeRaw(page, (doc) => {
      const last = elementById(doc, unitId).get(2);
      if (!(last instanceof Y.XmlText)) throw new Error("d is not in the third child");
      last.delete(0, 1);
    });
    writeRaw(page, (doc) => elementById(doc, unitId).delete(1, 1));
    writeRaw(page, (doc) => elementById(doc, unitId).insert(0, [rawBreak()]));
    writeRaw(page, (doc) => elementById(doc, unitId).insert(2, [rawBreak()]));
    expect(undo.undoStack.length).toBeGreaterThan(0);
  }

  /**
   * In bc, a break and d, Bob deletes d and then the break, which his Undo keeps, puts a break at
   * the start and another after c, and Alice, who saw none of it, Tabs; where `edits`, she then
   * bolds her copy's c, types y after its b and x at its end, in the frame of her Tab. His members
   * read his first break, b, c, his second break, the deleted break and d; her copy b, c, her break,
   * d. No way of the copy holds his first break, and every way leaves it before b; the alignment
   * pairs his second break with hers, which puts the boundary of what she saw of his past the
   * first, which he wrote before it.
   */
  function breaksAroundStaleCopy(edits: boolean) {
    const list = seed("- first\n- bc\\\n  d\n");
    const unit = textblockId(list.doc, "bc\nd");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    deletesThenPutsBreaks(page, unit);
    const breaks = elementById(page.doc, unit)
      .toArray()
      .flatMap((child) => (child instanceof Y.XmlElement && child._item ? [child._item.id] : []));
    expect(breaks.map(({ client }) => client)).toEqual([PAGE, PAGE]);
    expect(breaks[0].clock).toBeLessThan(breaks[1].clock);
    page.flush();
    alice.write(tab(unit));
    if (edits) {
      writeRaw(alice, (doc) => {
        const paragraph = elementById(doc, unit);
        const first = paragraph.get(0);
        const last = paragraph.get(2);
        if (!(first instanceof Y.XmlText && last instanceof Y.XmlText)) {
          throw new Error("the copy's texts are not first and third");
        }
        first.format(1, 1, { strong: true });
        first.insert(1, "y");
        last.insert(last.length, "x");
      });
    }
    const frames = alice.flush();
    return {
      deliver: () => page.receiveMerged(frames),
      texts: () => textsOf(resultDocs(page, watch, [alice]), unit),
      watch,
    };
  }

  test("Bob's first break, which no way of Alice's copy holds, is carried at its one place, the start, once, though the boundary her pairing of his second break raises lies past it; with the boundary checked before the absent branch, his first break is lost", () => {
    const row = breaksAroundStaleCopy(false);
    row.deliver();
    expect(onlyPlan(row.watch).plan.units.flatMap(({ runs }) => runs)).toEqual(firstBreak);
    expect(row.texts()).toEqual(["<hardbreak>bc<hardbreak>", "<hardbreak>bc<hardbreak>"]);
    const control = breaksAroundStaleCopy(false);
    expect(boundaryFirst(control.deliver)).toBe(true);
    expect(onlyPlan(control.watch).plan.units).toEqual([]);
    expect(control.texts()).toEqual(["bc<hardbreak>", "bc<hardbreak>"]);
  });

  test("where Alice also bolds her copy and types in it in the frame of her Tab, Bob's first break is still carried once at the start; under the guard of the twin's whole subtree, her edits leave her copy unproven, and his first break is lost", () => {
    const row = breaksAroundStaleCopy(true);
    row.deliver();
    expect(onlyPlan(row.watch).plan.units.flatMap(({ runs }) => runs)).toEqual(firstBreak);
    expect(row.texts().map((read) => read.split("<hardbreak>").length - 1)).toEqual([2, 2]);
    const control = breaksAroundStaleCopy(true);
    targetTokensReading(wholeSubtreeGuard, control.deliver);
    expect(control.texts().map((read) => read.split("<hardbreak>").length - 1)).toEqual([1, 1]);
  });

  /**
   * `breaksAroundStaleCopy` in a header-row promotion. In a body cell that reads bcd, Bob types a
   * break after c, which Alice sees. Unseen, he deletes d and then the break, which his Undo keeps,
   * puts a break at the start and another after c, and Alice deletes the header row, which
   * promotes his row. Her promotion keeps the header's paragraph for the promoted cell, an element
   * that stood before her transaction, and writes its block id before its children, so
   * `copyRunProof` proves none of her letters and each stands free. `absentNodes` holds only
   * proven tokens to the members, so it reads no break of his absent, and the alignment pairs his
   * second break with hers, which puts the boundary of what she saw of his past the first. Answers
   * whether each token of her copy is proven.
   */
  function breaksAroundStalePromotion() {
    const table = seed("Peer\n\n| H1 | H2 |\n| --- | --- |\n| bcd | A2 |\n| C1 | C2 |");
    const [header, cell] = ["H1", "bcd"].map((text) => textblockId(table.doc, text));
    const { page, watch } = bookedPage(table);
    const alice = new Writer(ALICE, table);
    page.write(
      (state) =>
        state.tr.insert(positionIn(state.doc, cell, 2), schema.nodes.hardbreak.create()).doc
    );
    alice.receive(page.flush());
    deletesThenPutsBreaks(page, cell);
    page.flush();
    const headerParagraph = elementItemId(alice.doc, header);
    alice.write(promote(header));
    expect(elementItemId(alice.doc, cell)).toEqual(headerParagraph);
    const frames = alice.flush();
    const proven: boolean[] = [];
    const deliver = () =>
      targetTokensReading(
        asItIs,
        () => page.receiveMerged(frames),
        (tokens) => {
          for (const token of tokens) {
            if (alignment.inCopy(token, ALICE)) proven.push(token.copyRun === true);
          }
        }
      );
    const texts = () => textsOf(resultDocs(page, watch, [alice]), cell);
    return { deliver, proven, texts, watch };
  }

  test("in a reused element, a header-row promotion, every letter of the promoter stands free, so Bob's first break, typed unseen into the promoted cell, is lost, as at main; with her letters held to his members, it is carried at its one place, the start, once", () => {
    const row = breaksAroundStalePromotion();
    row.deliver();
    expect(row.proven.length).toBeGreaterThan(0);
    expect(row.proven.some(Boolean)).toBe(false);
    expect(onlyPlan(row.watch).plan.units).toEqual([]);
    expect(row.texts()).toEqual(["bc<hardbreak>", "bc<hardbreak>"]);
    const control = breaksAroundStalePromotion();
    absentNodesReading(
      (token) => (alignment.inCopy(token, ALICE) ? { ...token, copyRun: true } : token),
      control.deliver
    );
    expect(onlyPlan(control.watch).plan.units.flatMap(({ runs }) => runs)).toEqual(firstBreak);
    expect(control.texts()).toEqual(["<hardbreak>bc<hardbreak>", "<hardbreak>bc<hardbreak>"]);
  });
});

describe("a delete of the page's break or letter that reaches it in one frame with the copy", () => {
  const afterB = [{ content: [HARD_BREAK], offset: 3 }];
  const back = "a<hardbreak>b<hardbreak>x";

  /**
   * In a, the seed's break and b, Bob types his break after b and x after his break, which Carol
   * and the room get, and Alice too where `aliceHas`. `deleter` deletes `token`, his break or his
   * x, and Alice has that delete before she Tabs where `shown`. Alice then Tabs, and Bob gets the
   * delete and the Tab in one frame, as `delivery` hands it, or, `apart`, the delete in a frame
   * before the Tab.
   */
  function bobsDeletedToken({
    aliceHas,
    apart,
    deleter,
    delivery,
    shown,
    token,
  }: {
    readonly aliceHas: boolean;
    readonly apart: boolean;
    readonly deleter: "Alice" | "Carol";
    readonly delivery: "one catch-up batch" | "one SyncStep2";
    readonly shown: boolean;
    readonly token: "break" | "x";
  }) {
    const list = seed("- first\n- a\\\n  b\n");
    const unit = textblockId(list.doc, "a\nb");
    const { page, watch } = bookedPage(list);
    const alice = new Writer(ALICE, list);
    const carol = new Writer(CAROL, list);
    const room = new Writer(SERVER, list);
    writeRaw(page, (doc) => {
      const paragraph = elementById(doc, unit);
      paragraph.insert(paragraph.length, [rawBreak(), new Y.XmlText("x")]);
    });
    const typed = page.flush();
    for (const receiver of aliceHas ? [alice, carol, room] : [carol, room]) receiver.receive(typed);
    const writer = deleter === "Alice" ? alice : carol;
    writeRaw(writer, (doc) => {
      const paragraph = elementById(doc, unit);
      const own = paragraph.get(token === "break" ? 3 : 4);
      if (token === "break" && own instanceof Y.XmlElement) paragraph.delete(3, 1);
      else if (token === "x" && own instanceof Y.XmlText) own.delete(0, 1);
      else throw new Error(`Bob's ${token} is not where he typed it`);
    });
    const deleted = writer.flush();
    if (shown) alice.receive(deleted);
    alice.write(tab(unit));
    const tabbed = alice.flush();
    return {
      deliver: () => {
        if (apart) page.receiveMerged(deleted).receiveMerged(tabbed);
        else deliver(page, room, [...deleted, ...tabbed], delivery);
      },
      texts: () => textsOf(resultDocs(page, watch, [alice, carol]), unit),
      watch,
    };
  }

  /**
   * Alice sees Bob's break and x, and `deleter` deletes his break: Alice herself, or Carol, whose
   * delete Alice has before she Tabs unless `unseen`. Bob gets the delete and the Tab in one
   * catch-up batch, or, `apart`, the delete in a frame before the Tab. Her copy's x matches his,
   * which he wrote after his break, so the boundary of what she saw of his lies past his break.
   * Where her copy lacks his break, her only break is the seed's, so no way of her copy into his
   * element holds his break, and every way leaves it right after b.
   */
  function deletedBreak(
    deleter: "Alice" | "Carol",
    { apart = false, unseen = false }: { readonly apart?: boolean; readonly unseen?: boolean } = {}
  ) {
    return bobsDeletedToken({
      aliceHas: true,
      apart,
      deleter,
      delivery: "one catch-up batch",
      shown: deleter === "Carol" && !unseen,
      token: "break",
    });
  }

  /**
   * Alice never has Bob's break or his x: Carol deletes `token`, and Alice Tabs from the seed's
   * view. Bob, back online, gets Carol's delete and the Tab in one frame, as a catch-up batch or
   * as the room's SyncStep2 (`delivery`), or, `apart`, Carol's delete in a frame before the Tab.
   * Nothing Alice wrote names Bob's client, so both his tokens lie above the boundary of what she
   * saw of his.
   */
  function neverHad(
    token: "break" | "x",
    delivery: "one catch-up batch" | "one SyncStep2",
    apart = false
  ) {
    return bobsDeletedToken({
      aliceHas: false,
      apart,
      deleter: "Carol",
      delivery,
      shown: false,
      token,
    });
  }

  for (const deleter of ["Alice", "Carol"] as const) {
    const who =
      deleter === "Alice"
        ? "Alice deletes Bob's break, which she saw, and Tabs"
        : "Carol deletes Bob's break, Alice has her delete and Tabs";
    test(`${who}: with the delete and the Tab in one frame, his break comes back at its one place, right after b, though the boundary her match of his x raises lies past it; with the delete in a frame before the Tab, it stays deleted`, () => {
      const row = deletedBreak(deleter);
      row.deliver();
      expect(onlyPlan(row.watch).plan.units.flatMap(({ runs }) => runs)).toEqual(afterB);
      expect(row.texts()).toEqual([back, back, back]);
      const control = deletedBreak(deleter, { apart: true });
      control.deliver();
      expect(control.watch.plans).toEqual([]);
      const gone = "a<hardbreak>bx";
      expect(control.texts()).toEqual([gone, gone, gone]);
    });
  }

  test("Carol deletes Bob's break, and Alice, who has his break but not her delete, Tabs: the carry writes nothing, since Alice's copy holds his break, and that copy is his break come back, whether Carol's delete reaches him in one frame with the Tab or in a frame before it", () => {
    for (const apart of [false, true]) {
      const row = deletedBreak("Carol", { apart, unseen: true });
      row.deliver();
      expect(row.watch.plans).toEqual([]);
      expect(row.texts()).toEqual([back, back, back]);
    }
  });

  for (const [token, named, left] of [
    ["break", "break", "a<hardbreak>bx"],
    ["x", "letter x", "a<hardbreak>b<hardbreak>"],
  ] as const) {
    test(`Carol deletes Bob's ${named}, which Alice never had, and Alice Tabs from the seed's view: with the delete and the Tab in one frame, as a catch-up batch or the room's SyncStep2, his ${named} comes back with the rest of what he typed, and every page reads a, break, b, break, x; with the delete in a frame before the Tab, his ${named} stays deleted`, () => {
      for (const delivery of ["one catch-up batch", "one SyncStep2"] as const) {
        const row = neverHad(token, delivery);
        row.deliver();
        expect(onlyPlan(row.watch).plan.units.flatMap(({ runs }) => runs)).toEqual([
          { content: [HARD_BREAK, { kind: "text", marks: {}, text: "x" }], offset: 3 },
        ]);
        expect(row.texts()).toEqual([back, back, back]);
      }
      const control = neverHad(token, "one catch-up batch", true);
      control.deliver();
      expect(control.texts()).toEqual([left, left, left]);
    });
  }
});

describe("a character or inline node of the typist that the replacing writer never had comes back where another writer deletes it while the replacement is made and that delete reaches the page after the copy", () => {
  /**
   * On the room relay, in a, the seed's break and b, Bob types `token` after b: his break, or x.
   * The room's first editor plays Carol, who gets it; Alice writes from outside the room, from the
   * room as it stood before Bob typed, so she never has his token. Her Tab reaches the room, and
   * then Carol, who has not had the Tab yet, deletes Bob's token, which reaches the room after
   * the Tab; or, `early`, Carol's delete reaches the room, and Bob, before the Tab. Answers what
   * Bob, Carol, the room and Alice read once every write has gone round.
   */
  async function lateDelete(token: "break" | "x", early = false): Promise<string[]> {
    let reads: string[] = [];
    await withTwoEditors(
      "- first\n- a\\\n  b\n",
      async (room) => {
        const { alice: carol, aliceDoc: carolDoc, bob, bobDoc, server } = room;
        // Each page writes its plan in a microtask, so the room has settled once a turn of them
        // and a relay leave every document as the last turn left the room's.
        const settle = async () => {
          let last: Y.Snapshot | undefined;
          for (let round = 0; round < 20; round += 1) {
            await Promise.resolve();
            room.sync();
            const [now, ...pages] = [server, bobDoc, carolDoc].map((doc) => Y.snapshot(doc));
            const same = pages.every((page) => Y.equalSnapshots(now, page));
            if (same && last !== undefined && Y.equalSnapshots(now, last)) return;
            last = now;
          }
          throw new Error("the room did not settle");
        };
        await settle();
        const unit = textblockId(bob.state.doc, "a\nb");
        const alice = new Writer(ALICE, { update: Y.encodeStateAsUpdate(server) });
        caretAt(bob, textNode(bob, "b") + 1);
        if (token === "break") {
          bob.dispatch(
            bob.state.tr.replaceSelectionWith(bob.state.schema.nodes.hardbreak.create())
          );
        } else typeText(bob, "x");
        await settle();
        const at = token === "break" ? textNode(carol, "b") + 1 : textNode(carol, "x");
        if (early) {
          carol.dispatch(carol.state.tr.delete(at, at + 1));
          await settle();
        }
        alice.write(tab(unit));
        for (const frame of alice.flush()) Y.applyUpdate(server, frame, ALICE);
        if (!early) carol.dispatch(carol.state.tr.delete(at, at + 1));
        await settle();
        Y.applyUpdate(
          alice.doc,
          Y.encodeStateAsUpdate(server, Y.encodeStateVector(alice.doc)),
          RELAY
        );
        reads = textsOf([bobDoc, carolDoc, server, alice.doc], unit);
      },
      { relay: "room" }
    );
    return reads;
  }

  for (const [token, named, read, back] of [
    ["break", "break", "a, break, b, break", "a<hardbreak>b<hardbreak>"],
    ["x", "letter x", "a, break, b, x", "a<hardbreak>bx"],
  ] as const) {
    test(`Carol deletes Bob's ${named}, which Alice never had, and her delete reaches the room after Alice's Tab: Bob's page carries his ${named}, Carol's late delete removes the original, not the carried one, and every page reads ${read}; with her delete reaching the room before the Tab, his ${named} stays deleted`, async () => {
      const gone = "a<hardbreak>b";
      expect(await lateDelete(token)).toEqual([back, back, back, back]);
      expect(await lateDelete(token, true)).toEqual([gone, gone, gone, gone]);
    });
  }
});

describe("the formats around a compensating delete", () => {
  /**
   * In b**a**e**cd**, Bob deletes a and e and types z at the start, and Alice, who has none of it,
   * Tabs. Bob's page deletes her copies of a and e, which leaves her copy's strong-on before a, its
   * strong-off before e and its strong-on before cd side by side, and its carry then writes his z
   * through the binding, which writes the formats of each run of the item again. Answers what
   * Bob's item read before the Tab reached him, and what Bob, Alice and the room read of it once
   * every write has gone round.
   */
  async function formatsAroundADelete(): Promise<{ before: Piece[]; reads: Piece[][] }> {
    let result: { before: Piece[]; reads: Piece[][] } | undefined;
    await withTwoEditors("- first\n- b**a**e**cd**\n", async (room) => {
      const { alice, aliceDoc, bob, bobDoc, server } = room;
      // Each page writes its plan in a microtask, so the room has settled once a turn of them
      // and a relay leave every document as the last turn left the room's.
      const settle = async () => {
        let last: Y.Snapshot | undefined;
        for (let round = 0; round < 20; round += 1) {
          await Promise.resolve();
          room.sync();
          const [now, ...pages] = [server, bobDoc, aliceDoc].map((doc) => Y.snapshot(doc));
          const same = pages.every((page) => Y.equalSnapshots(now, page));
          if (same && last !== undefined && Y.equalSnapshots(now, last)) return;
          last = now;
        }
        throw new Error("the room did not settle");
      };
      await settle();
      const unit = textblockId(bob.state.doc, "baecd");
      for (const at of [2, 1]) {
        const from = positionIn(bob.state.doc, unit, at);
        bob.dispatch(bob.state.tr.delete(from, from + 1));
      }
      bob.dispatch(bob.state.tr.insertText("z", positionIn(bob.state.doc, unit, 0)));
      const before = contentOf(elementById(bobDoc, unit));
      caretAt(alice, positionIn(alice.state.doc, unit));
      expect(pressKey(alice, "Tab").defaultPrevented).toBe(true);
      await settle();
      result = {
        before,
        reads: [bobDoc, aliceDoc, server].map((doc) => contentOf(elementById(doc, unit))),
      };
    });
    if (result === undefined) throw new Error("the room did not run");
    return result;
  }

  test("Bob deletes a and e of b**a**e**cd** and types z at its start, and Alice, who has none of it, Tabs: his page cleans the formats around its delete of her copies of a and e as her page does when it gets that delete, so the write of his z rests on what both kept, and every page reads z, b and **cd**; without his page's cleanup (a control), the write rests on the format item her page dropped and drops the one it kept, and every page reads cd plain", async () => {
    const { before, reads } = await formatsAroundADelete();
    expect(before.map((piece) => ("text" in piece ? [piece.text, piece.marks] : piece))).toEqual([
      ["zb", expect.not.objectContaining({ strong: expect.anything() })],
      ["cd", expect.objectContaining({ strong: expect.anything() })],
    ]);
    expect(reads).toEqual([before, before, before]);
    const [zb] = before;
    if (!("text" in zb)) throw new Error("Bob's item starts with no text");
    const plain: Piece[] = [{ marks: zb.marks, text: "zbcd" }];
    const skip = spyOn(itemRanges, "cleanFormatsAround").mockImplementation(() => {});
    try {
      const control = await formatsAroundADelete();
      expect(control.before).toEqual(before);
      expect(control.reads).toEqual([plain, plain, plain]);
    } finally {
      skip.mockRestore();
    }
  });
});

describe("a run of collected letters among a replaced element's members", () => {
  /** Whole numbers below the bound each call names, from a generator started at `seed`. */
  function draws(seed: number): (below: number) => number {
    let state = seed;
    return (below) => {
      state = (state * 1_103_515_245 + 12_345) & 0x7fffffff;
      return state % below;
    };
  }

  interface Explanation {
    readonly unit: alignment.UnitToken[];
    readonly target: alignment.TargetToken[];
    readonly members: Member[];
    readonly logged: {
      readonly content: string;
      readonly marks: string;
      readonly id: ItemId;
      readonly before: ItemId | null;
      readonly after: ItemId | null;
    }[];
  }

  const PAGE = 1;
  const COPIER = 2;
  const CAROL = 3;
  const plain = marksKey({});
  const bold = marksKey({ strong: true });

  /**
   * A replaced element of `seed`'s: letters of the page and of another writer, some the page
   * deliberately deleted, with runs of 2 to 5 collected letters among them, and a copy of its
   * letters, deleted ones included, with some left out, some added, and looks drawn for each.
   */
  function seeded(seed: number): Explanation {
    const draw = draws(seed);
    const members: Member[] = [];
    const unit: alignment.UnitToken[] = [];
    const logged: {
      content: string;
      marks: string;
      id: ItemId;
      before: ItemId | null;
      after: ItemId | null;
    }[] = [];
    const target: alignment.TargetToken[] = [];
    let collected = 0;
    const letters = 4 + draw(10);
    for (let clock = 0; clock < letters; clock += 1) {
      if (draw(4) === 0) {
        const length = 2 + draw(4);
        members.push({ client: CAROL, clock: collected, key: "", length, marks: undefined });
        collected += length;
      }
      const key = "ab"[draw(2)];
      const marks = draw(3) === 0 ? bold : plain;
      members.push({ client: PAGE, clock, key, marks });
      const id = { client: PAGE, clock };
      if (draw(4) === 0) {
        const kept = unit.at(-1);
        const before = kept === undefined ? null : { client: kept.client, clock: kept.clock };
        logged.push({ after: null, before, content: key, id, marks });
      } else {
        unit.push({ client: PAGE, clock, key, length: 1, marks, own: draw(3) === 0 });
        for (const each of logged) each.after ??= id;
      }
      if (draw(5) !== 0) target.push(copyToken(target.length, key, draw(3) === 0 ? bold : plain));
      if (draw(6) === 0) target.push(copyToken(target.length, "ab"[draw(2)], plain));
    }
    return { logged, members, target, unit };
  }

  function copyToken(clock: number, key: string, marks: string): alignment.TargetToken {
    return {
      client: COPIER,
      clock,
      copyMarks: marks,
      fresh: true,
      key,
      later: false,
      length: 1,
      live: true,
      marks,
      offset: clock,
    };
  }

  /**
   * Another writer's a and b around the z the page deleted, a copy a z b in another look than
   * the page's members, and a run of `collected` letters after them: no copy letter pairs with a
   * member, so where the embedding's table is within the bound its one way pairs nothing and
   * places the z there, and past it the count rule decides.
   */
  function nearBound(collected: number): Explanation {
    return {
      logged: [
        {
          after: { client: PAGE, clock: 2 },
          before: { client: PAGE, clock: 0 },
          content: "z",
          id: { client: PAGE, clock: 1 },
          marks: plain,
        },
      ],
      members: [
        ...[..."azb"].map((key, clock) => ({ client: PAGE, clock, key, marks: bold })),
        { client: CAROL, clock: 0, key: "", length: collected, marks: undefined },
      ],
      target: [..."azb"].map((key, clock) => copyToken(clock, key, plain)),
      unit: [
        { client: PAGE, clock: 0, key: "a", length: 1, marks: plain, own: false },
        { client: PAGE, clock: 2, key: "b", length: 1, marks: plain, own: false },
      ],
    };
  }

  /** What `explainLogged` explains and refuses of `input`, with its members as given. */
  function explained({ logged, target, unit }: Explanation, members: readonly Member[]) {
    const refused: Refusal[] = [];
    const answer = explanation.explainLogged(
      unit,
      target,
      alignment.alignTokens(unit, target, COPIER),
      COPIER,
      logged,
      { children: [], hidden: [], origins: [] },
      members,
      () => -1,
      refused
    );
    return { explained: answer.map(({ at, logged: { id } }) => ({ at, id })), refused };
  }

  test("explainLogged explains and refuses the same with each run as one member with its length as with one member a letter, on seeded elements and on one whose letters put the embedding's table past the bound", () => {
    const inputs = [
      ...Array.from({ length: 200 }, (_, seed) => seeded(seed + 1)),
      nearBound(3),
      // Four copy places by 250,001 member places is past the bound; by 5 it is within it.
      nearBound(249_997),
    ];
    expect(
      inputs.filter(({ members }) => members.some(({ length }) => length !== undefined)).length
    ).toBeGreaterThan(100);
    const answers = inputs.map((input) => explained(input, input.members));
    for (const [index, input] of inputs.entries()) {
      expect(explained(input, expandedMembers(input.members))).toEqual(answers[index]);
    }
    expect(answers.filter(({ explained }) => explained.length > 0).length).toBeGreaterThan(0);
    expect(answers.at(-1)?.explained).toEqual([{ at: 1, id: { client: PAGE, clock: 1 } }]);
  });
});
