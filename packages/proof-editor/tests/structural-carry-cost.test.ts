/**
 * What the structural carry costs a page (src/structural-carry.ts, src/promotion-yield.ts and the
 * writer that runs them, src/structural-carry-plugin.ts), on a real editor that a peer's bare
 * document writes to as an editor's binding does.
 *
 * Remote typed updates elsewhere in a 2,000-block document, beside the page's promotion and the
 * peer's Tab, Shift-Tab and retype, walk no item, align nothing and read no header paragraph; the
 * editor draws again only the paragraphs they type into, never the whole document; and the log of
 * the page's deliberate deletes grows only by what a local delete removes. A carry runs one
 * alignment for each replaced element that held the page's own text or a character it
 * deliberately deleted, and none for a transaction that replaces nothing.
 *
 * On bare documents, one element costs the planner and the log by what it holds: the order
 * reading of a paragraph of many hard breaks reads each child's id a bounded number of times, a
 * history of a million collected letters reads as one member, the log reads a paste over a
 * paragraph in a bounded CPU time and compares a typed letter only with entries it may restore,
 * and the plan reads each copy token a bounded number of times where it deletes a run of them. A
 * run of collected letters gives the same plan read as one member as one member a letter.
 */

import { afterEach, beforeAll, describe, expect, setSystemTime, spyOn, test } from "bun:test";
import process from "node:process";
import { schemaCtx } from "@milkdown/kit/core";
import { Clock, Container, Ctx } from "@milkdown/kit/ctx";
import type { Node, Schema } from "@milkdown/kit/prose/model";
import { type Command, type EditorState, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { liftListItem, sinkListItem } from "@milkdown/prose/schema-list";
import { prosemirrorToYXmlFragment, ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { type ItemId, ItemRangeSet } from "../src/item-ranges";
import { createProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless";
import { endOfTask } from "../src/progressive-build";
import { promotionYieldWork, resetPromotionYieldWork } from "../src/promotion-yield";
import { planCarry } from "../src/structural-carry";
import { WILDCARD } from "../src/structural-carry-alignment";
import { DeliberateDeleteLog } from "../src/structural-carry-log";
import { PendingMoveStore } from "../src/structural-carry-pending";
import { type StructuralCarry, structuralCarryOf } from "../src/structural-carry-plugin";
import * as carryRead from "../src/structural-carry-read";
import { members } from "../src/structural-carry-read";
import * as carryTarget from "../src/structural-carry-target";
import {
  type CarryPlan,
  carryWork,
  type DeletionLog,
  type Member,
  type RemovedFormat,
  resetCarryWork,
} from "../src/structural-carry-types";
import { runTableAction, tableItemTransaction } from "../src/table-commands";
import {
  type Change,
  elementById,
  itemOf,
  nodeById,
  positionIn,
  textblockId,
  writeAsBinding,
} from "./carry-documents";
import { withDomWindow } from "./dom-window";
import { typeText } from "./marks-editor";
import { placeInCell, tableContext } from "./table-actions";

let schema: Schema;
let parse: (markdown: string) => Node;

beforeAll(async () => {
  const proof = await createHeadlessProof();
  schema = proof.schema;
  parse = (markdown) => proof.parseMarkdown(markdown);
});

afterEach(() => {
  setSystemTime();
});

const RELAY = "relay";

// ---------------------------------------------------------------------------------------------
// A page and a peer.

/** A peer's bare document, which writes as an editor's binding does, and what it wrote. */
class Peer {
  readonly doc = new Y.Doc();
  private sent: Uint8Array[] = [];

  constructor(seed: Uint8Array) {
    Y.applyUpdate(this.doc, seed, RELAY);
    this.doc.on("update", (bytes: Uint8Array, origin: unknown) => {
      if (origin !== RELAY) this.sent.push(bytes);
    });
  }

  /** Writes `change` as the editor's binding writes a ProseMirror transaction. */
  write(change: Change): void {
    writeAsBinding(this.doc, schema, change);
  }

  /** Types `text` at the end of the top-level paragraph at `index`, as one keystroke's write. */
  type(index: number, text: string): void {
    const paragraph = this.doc.getXmlFragment("prosemirror").get(index);
    const content = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
    if (!(content instanceof Y.XmlText)) throw new Error(`block ${index} holds no text`);
    this.doc.transact(() => content.insert(content.length, text), ySyncPluginKey);
  }

  /** The frames this peer wrote since the last call. */
  flush(): Uint8Array[] {
    const sent = this.sent;
    this.sent = [];
    return sent;
  }
}

interface Room {
  readonly page: EditorView;
  readonly carry: StructuralCarry;
  readonly peer: Peer;
  /** Hands the peer what the page wrote since the last call. */
  toPeer(): void;
  /** Hands the page each frame the peer wrote since the last call, each as a frame of its own. */
  toPage(): void;
  /** Waits out the page's tasks and hands each side what the other wrote, until neither writes. */
  settle(): Promise<void>;
}

/** Runs `run` on a page's editor over `markdown`, beside a peer seeded with the same document. */
async function withRoom(markdown: string, run: (room: Room) => Promise<void>): Promise<void> {
  const seeded = new Y.Doc();
  prosemirrorToYXmlFragment(parse(markdown), seeded.getXmlFragment("prosemirror"));
  const seed = Y.encodeStateAsUpdate(seeded);
  seeded.destroy();
  const doc = new Y.Doc();
  Y.applyUpdate(doc, seed, RELAY);
  const peer = new Peer(seed);
  let written: Uint8Array[] = [];
  doc.on("update", (bytes: Uint8Array, origin: unknown) => {
    if (origin !== RELAY) written.push(bytes);
  });
  const toPeer = (): void => {
    const frames = written;
    written = [];
    for (const frame of frames) Y.applyUpdate(peer.doc, frame, RELAY);
  };
  const deliver = (frames: readonly Uint8Array[]): void => {
    for (const frame of frames) Y.applyUpdate(doc, frame, RELAY);
  };
  try {
    await withDomWindow(async (window) => {
      const root = window.document.body.appendChild(window.document.createElement("div"));
      const handle = await createProofEditor(root as unknown as HTMLElement, {
        access: "edit",
        heatMapMode: "hidden",
        onMarkClick: () => {},
        onMarkHover: () => {},
        user: { color: "#0369a1", name: "page" },
        ydoc: doc,
      });
      try {
        const carry = structuralCarryOf(handle.view);
        if (carry === undefined) throw new Error("the editor installed no structural carry");
        await run({
          carry,
          page: handle.view,
          peer,
          async settle() {
            for (let round = 0; round < 20; round += 1) {
              await endOfTask();
              const frames = peer.flush();
              if (written.length === 0 && frames.length === 0) return;
              toPeer();
              deliver(frames);
            }
            throw new Error("the room did not settle");
          },
          toPage: () => deliver(peer.flush()),
          toPeer,
        });
      } finally {
        await handle.destroy();
      }
    });
  } finally {
    doc.destroy();
    peer.doc.destroy();
  }
}

// ---------------------------------------------------------------------------------------------
// Reading a document and writing into it.

function textOf(view: EditorView, blockId: string): string {
  return nodeById(view.state.doc, blockId).node.textContent;
}

/** The page types `text` into the textblock with `blockId`, at its end by default. */
function pageTypes(view: EditorView, blockId: string, text: string, offset?: number): void {
  const at = positionIn(view.state.doc, blockId, offset);
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
  typeText(view, text);
}

/** The page deletes `length` characters of the textblock with `blockId` from content `offset`. */
function pageDeletes(view: EditorView, blockId: string, offset: number, length = 1): void {
  const at = positionIn(view.state.doc, blockId, offset);
  view.dispatch(view.state.tr.delete(at, at + length));
}

function caretIn(state: EditorState, blockId: string): EditorState {
  const selection = TextSelection.create(state.doc, positionIn(state.doc, blockId));
  return state.apply(state.tr.setSelection(selection));
}

function commandIn(command: Command, blockId: string): Change {
  return (state) => {
    let doc: Node | undefined;
    command(caretIn(state, blockId), (tr) => {
      doc = tr.doc;
    });
    if (doc === undefined) throw new Error(`the command did not apply in ${blockId}`);
    return doc;
  };
}

const tab = (blockId: string) => commandIn(sinkListItem(schema.nodes.list_item), blockId);

/** The header-row delete of the table menu, with the caret in the header cell `headerCellId`. */
const promote =
  (headerCellId: string): Change =>
  (state) => {
    const ctx = new Ctx(new Container(), new Clock()).inject(schemaCtx, schema);
    const tr = tableItemTransaction(ctx, caretIn(state, headerCellId), "delete-row");
    if (tr === undefined) throw new Error("the header row cannot be deleted");
    return tr.doc;
  };

/**
 * The list at top-level `index` as an ordered list whose items keep their block ids and their
 * paragraphs', the shape the API writes for a list-type replace.
 */
const retype =
  (index: number): Change =>
  (state) => {
    const list = state.doc.child(index);
    const ordered = schema.nodes.ordered_list.create(
      { ...list.attrs, blockId: "a-new-list" },
      list.content
    );
    return state.doc.copy(state.doc.content.replaceChild(index, ordered));
  };

// ---------------------------------------------------------------------------------------------

/** The paragraphs after "Peer", the table and the list: 2,000 top-level blocks in all. */
const PARAGRAPHS = 1_997;
const FIRST_PARAGRAPH = 3;
const LIST = "- first\n- azb\n- KTARGET\n- last";
const TABLE = "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |";
const LARGE_DOCUMENT = [
  "Peer",
  TABLE,
  LIST,
  ...Array.from({ length: PARAGRAPHS }, (_, index) => `Paragraph ${FIRST_PARAGRAPH + index}`),
].join("\n\n");

/** The remote typed updates after each of the four structural edits: 1,000 in all. */
const UPDATES_PER_EDIT = 250;
/** A step through the paragraphs prime to their count, so the 1,000 updates land in 1,000. */
const STRIDE = 389;

/**
 * Counts the draws of the whole document y-prosemirror's binding can make: a forced draw, and a
 * snapshot's draw or undraw. Answers how many it has made since.
 */
function countWholeDocumentDraws(view: EditorView): () => number {
  const binding = ySyncPluginKey.getState(view.state)?.binding;
  if (binding == null) throw new Error("the editor holds no binding");
  const spies = ["_forceRerender", "_renderSnapshot", "unrenderSnapshot"].map((name) =>
    spyOn(binding, name)
  );
  return () => spies.reduce((sum, spy) => sum + spy.mock.calls.length, 0);
}

/** The DOM node the editor drew for each top-level block. */
function drawnBlocks(view: EditorView): (globalThis.Node | null)[] {
  const drawn: (globalThis.Node | null)[] = [];
  view.state.doc.forEach((_node, offset) => {
    drawn.push(view.nodeDOM(offset));
  });
  return drawn;
}

/**
 * The peer types one character into each of `UPDATES_PER_EDIT` paragraphs, each update a frame
 * of its own, and the page applies them and runs its tasks: its carry walks and aligns nothing,
 * its promotion yield reads no paragraph, its editor draws again only the paragraphs typed into,
 * keeping every other block's node and DOM, and its log holds what it held.
 */
async function typedUpdates(room: Room, edit: number, draws: () => number): Promise<void> {
  const { carry, page, peer } = room;
  const before = page.state.doc;
  const drawnBefore = drawnBlocks(page);
  const logged = carry.log.size;
  const typed = new Set<number>();
  resetCarryWork();
  resetPromotionYieldWork();
  for (let update = 0; update < UPDATES_PER_EDIT; update += 1) {
    const step = (edit * UPDATES_PER_EDIT + update) * STRIDE;
    const index = FIRST_PARAGRAPH + (step % PARAGRAPHS);
    typed.add(index);
    peer.type(index, "x");
    room.toPage();
  }
  await room.settle();
  expect(typed.size).toBe(UPDATES_PER_EDIT);
  // With an entry in the log, the fast path scans each update's one new struct for a block id;
  // it walks no item of the document.
  expect(carryWork).toEqual({
    alignments: 0,
    carried: [],
    explained: [],
    logBlocks: 0,
    logCompared: 0,
    logScanned: 0,
    passed: 0,
    refused: [],
    scanned: UPDATES_PER_EDIT,
    spared: [],
    walked: 0,
    withheld: [],
  });
  expect(promotionYieldWork.reads).toBe(0);
  expect(draws()).toBe(0);
  const after = page.state.doc;
  expect(after.childCount).toBe(before.childCount);
  const drawnAfter = drawnBlocks(page);
  const rebuilt: number[] = [];
  const redrawn: number[] = [];
  for (let index = 0; index < after.childCount; index += 1) {
    if (after.child(index) !== before.child(index)) rebuilt.push(index);
    if (!typed.has(index) && drawnAfter[index] !== drawnBefore[index]) redrawn.push(index);
  }
  expect(rebuilt).toEqual([...typed].sort((left, right) => left - right));
  expect(redrawn).toEqual([]);
  for (const index of typed) {
    expect(after.child(index).textContent).toBe(`${before.child(index).textContent}x`);
    expect(drawnAfter[index]?.textContent).toBe(after.child(index).textContent);
  }
  expect(carry.log.size).toBe(logged);
}

test("1,000 remote typed updates elsewhere in a 2,000-block document, beside a promotion, a Tab, a Shift-Tab and a retype, cost no walk, alignment, paragraph read, redraw or log entry", async () => {
  // A fixed clock keeps the log's entries inside their window for the whole row.
  setSystemTime(new Date("2026-12-10T10:00:00Z"));
  await withRoom(LARGE_DOCUMENT, async (room) => {
    const { carry, page, peer } = room;
    expect(page.state.doc.childCount).toBe(2_000);
    const draws = countWholeDocumentDraws(page);
    const depth = (blockId: string) =>
      page.state.doc.resolve(itemOf(page.state.doc, blockId).pos).depth;
    // The page deliberately deletes the z of azb: the log holds one character from here on.
    const azb = textblockId(page.state.doc, "azb");
    pageDeletes(page, azb, 1);
    expect(carry.log.size).toBe(1);
    // The page's promotion: a record of the run it wrote into the header, and no log entry.
    placeInCell(page, 0, 0);
    expect(runTableAction(page, tableContext(page), "delete-row")).toBe(true);
    expect(carry.promotions.size).toBe(1);
    expect(carry.log.size).toBe(1);
    room.toPeer();
    await typedUpdates(room, 0, draws);

    // The peer's Tab of the item that holds text the page typed unseen by it: the page carries
    // the text into the item's copy.
    const target = textblockId(page.state.doc, "KTARGET");
    pageTypes(page, target, "KEPT");
    peer.write(tab(target));
    room.toPage();
    await room.settle();
    expect(textOf(page, target)).toBe("KTARGETKEPT");
    expect(depth(target)).toBe(3);
    await typedUpdates(room, 1, draws);

    peer.write(commandIn(liftListItem(schema.nodes.list_item), target));
    room.toPage();
    await room.settle();
    expect(depth(target)).toBe(1);
    await typedUpdates(room, 2, draws);

    peer.write(retype(2));
    room.toPage();
    await room.settle();
    expect(page.state.doc.child(2).type.name).toBe("ordered_list");
    expect(textOf(page, target)).toBe("KTARGETKEPT");
    expect(textOf(page, azb)).toBe("ab");
    await typedUpdates(room, 3, draws);

    // The remote edits logged nothing; a local delete of one character logs one.
    expect(carry.log.size).toBe(1);
    pageDeletes(page, textblockId(page.state.doc, "first"), 0);
    expect(carry.log.size).toBe(2);
  });
  // The row counts work, not time: its updates through a 2,000-block page can pass bun's 5 s
  // default on a shared runner, and a timed-out row runs on beside the next one.
}, 60_000);

describe("the alignment count", () => {
  /** Hands the page the peer's frames and answers the work its carry did on them. */
  function delivered(room: Room): typeof carryWork {
    resetCarryWork();
    room.toPage();
    return { ...carryWork };
  }

  test("a transaction that replaces nothing runs none, even one that deletes the page's own text", async () => {
    await withRoom("- A\n- azb\n", async (room) => {
      const { page, peer } = room;
      const [a, azb] = ["A", "azb"].map((text) => textblockId(page.state.doc, text));
      pageDeletes(page, azb, 1);
      pageTypes(page, a, "x");
      room.toPeer();
      peer.write((state) => state.tr.insertText("y", positionIn(state.doc, a)).doc);
      expect(delivered(room)).toMatchObject({ alignments: 0, passed: 0 });
      // A delete of the page's own x: the carry reads the transaction, which replaces nothing.
      peer.write((state) => {
        const at = positionIn(state.doc, a, 1);
        return state.tr.delete(at, at + 1).doc;
      });
      expect(delivered(room)).toMatchObject({ alignments: 0, passed: 1 });
      await room.settle();
      expect(textOf(page, a)).toBe("Ay");
    });
  });

  test("a replaced element that held the page's own text runs one", async () => {
    await withRoom("- A\n- B\n", async (room) => {
      const { page, peer } = room;
      const b = textblockId(page.state.doc, "B");
      pageTypes(page, b, "x");
      peer.write(tab(b));
      expect(delivered(room)).toMatchObject({ alignments: 1, passed: 1 });
      await room.settle();
      expect(textOf(page, b)).toBe("Bx");
    });
  });

  for (const cells of [["A1", "A2"], ["A1"]] as const) {
    test(`a promoted body row whose ${cells.length === 2 ? "two cells" : "one cell"} held the page's own text runs ${cells.length}`, async () => {
      await withRoom(`Peer\n\n${TABLE}`, async (room) => {
        const { page, peer } = room;
        const header = textblockId(page.state.doc, "H1");
        const typed = cells.map((text) => textblockId(page.state.doc, text));
        for (const cell of typed) pageTypes(page, cell, "x");
        peer.write(promote(header));
        expect(delivered(room)).toMatchObject({ alignments: cells.length, passed: 1 });
        await room.settle();
        for (const [index, cell] of typed.entries()) {
          expect(textOf(page, cell)).toBe(`${cells[index]}x`);
        }
      });
    });
  }

  test("a replaced element that held only a character the page deliberately deleted runs one", async () => {
    await withRoom("- A\n- azb\n", async (room) => {
      const { carry, page, peer } = room;
      const azb = textblockId(page.state.doc, "azb");
      pageDeletes(page, azb, 1);
      expect(carry.log.characters(azb)).toHaveLength(1);
      // The peer has not seen the delete: its copy holds the z again.
      peer.write(tab(azb));
      expect(delivered(room)).toMatchObject({ alignments: 1, passed: 1 });
      await room.settle();
      expect(textOf(page, azb)).toBe("ab");
    });
  });

  test("a replaced element that held neither runs none, though the carry reads the transaction", async () => {
    await withRoom("- [ ] A\n- [ ] B\n", async (room) => {
      const { page, peer } = room;
      const b = textblockId(page.state.doc, "B");
      // The page's one entry is the item's checked attribute, none in the item's paragraph.
      page.dispatch(page.state.tr.setNodeAttribute(itemOf(page.state.doc, b).pos, "checked", true));
      peer.write(tab(b));
      expect(delivered(room)).toMatchObject({ alignments: 0, passed: 1 });
      await room.settle();
      expect(itemOf(page.state.doc, b).node.attrs.checked).toBe(true);
    });
  });
});

// ---------------------------------------------------------------------------------------------
// What one element costs the planner and the log: its children, its history and a paste over it.

/** A hard break, written straight through Yjs with the attributes the binding gives one. */
function rawBreak(): Y.XmlElement {
  const hardbreak = new Y.XmlElement("hardbreak");
  // Yjs types attribute values by the element's type parameter; the binding writes this one.
  hardbreak.setAttribute("isInline", false as unknown as string);
  return hardbreak;
}

/** The first text of the live textblock with `blockId` in `doc`. */
function firstText(doc: Y.Doc, blockId: string): Y.XmlText {
  const text = elementById(doc, blockId).get(0);
  if (!(text instanceof Y.XmlText)) throw new Error(`${blockId} begins with no text`);
  return text;
}

/** The id of the character at `offset` of `text`'s content, deleted characters left out. */
function idAt(text: Y.XmlText, offset: number): ItemId {
  let left = offset;
  for (let item = text._start; item !== null; item = item.right) {
    if (item.deleted || !item.countable) continue;
    if (left < item.length) return { client: item.id.client, clock: item.id.clock + left };
    left -= item.length;
  }
  throw new Error(`the text holds no character at ${offset}`);
}

/**
 * A page's and a peer's bare documents of the list `- A` and `- B`, the second item's paragraph
 * written as `write` leaves it in the document both are seeded with, and the page's log of
 * deliberate deletes, which reads each transaction the page applies after `planned`, where one is
 * set, as the page's carry plans before its log reads. `recordMs` is the CPU time the log's last
 * read took.
 */
function listPair(write: (paragraph: Y.XmlElement) => void) {
  const parsed = parse("- A\n- B");
  const blockId = textblockId(parsed, "B");
  const seeded = new Y.Doc();
  prosemirrorToYXmlFragment(parsed, seeded.getXmlFragment("prosemirror"));
  seeded.transact(() => write(elementById(seeded, blockId)));
  const seed = Y.encodeStateAsUpdate(seeded);
  seeded.destroy();
  const page = new Y.Doc();
  const peer = new Y.Doc();
  Y.applyUpdate(page, seed, RELAY);
  Y.applyUpdate(peer, seed, RELAY);
  const log = new DeliberateDeleteLog(() => 0);
  const pair = {
    blockId,
    log,
    page,
    peer,
    pending: new PendingMoveStore(() => 0),
    planned: undefined as ((transaction: Y.Transaction) => void) | undefined,
    recordMs: 0,
    /** Hands the page what the peer wrote that the page has not seen. */
    toPage(): void {
      Y.applyUpdate(page, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(page)), RELAY);
    },
  };
  page.on("afterTransaction", (transaction: Y.Transaction) => {
    if (!transaction.local) pair.planned?.(transaction);
    const started = process.cpuUsage();
    log.record(transaction, [], [], transaction.local);
    const used = process.cpuUsage(started);
    pair.recordMs = (used.user + used.system) / 1000;
  });
  return pair;
}

/**
 * `log` with each map of removed format items it hands out (`removedFormats`) counting every
 * lookup in it, and the count so far.
 */
function countingFormatReads(log: DeliberateDeleteLog): {
  readonly log: DeletionLog;
  readonly reads: () => number;
} {
  let reads = 0;
  const counted = (formats: ReadonlyMap<string, RemovedFormat>) => {
    const copy = new Map(formats);
    const get = copy.get.bind(copy);
    const has = copy.has.bind(copy);
    copy.get = (key) => {
      reads += 1;
      return get(key);
    };
    copy.has = (key) => {
      reads += 1;
      return has(key);
    };
    return copy;
  };
  return {
    log: {
      characters: (blockId) => log.characters(blockId),
      element: (blockId) => log.element(blockId),
      hasBlockId: (blockId) => log.hasBlockId(blockId),
      removedFormats: (blockId) => counted(log.removedFormats(blockId)),
      restoredLook: (id) => log.restoredLook(id),
      get size() {
        return log.size;
      },
      units: () => log.units(),
      writtenLook: (id) => log.writtenLook(id),
    },
    reads: () => reads,
  };
}

describe("one element's cost to the planner and the log", () => {
  test("a list item's paragraph of 16,000 hard breaks that holds one logged delete, replaced by another writer's Tab: the planner reads each child's origins by its item, carrying KEPT and deleting the copy of the logged z while it reads each child's id at most 64 times", () => {
    const breaks = 16_000;
    const pair = listPair((paragraph) => {
      (paragraph.get(0) as Y.XmlText).insert(1, "z");
      paragraph.insert(
        1,
        Array.from({ length: breaks }, () => [rawBreak(), new Y.XmlText("b")]).flat()
      );
    });
    const { blockId, log, page, peer } = pair;
    page.transact(() => firstText(page, blockId).delete(1, 1));
    const replaced = elementById(page, blockId);
    const last = replaced.get(replaced.length - 1);
    if (!(last instanceof Y.XmlText)) throw new Error("the paragraph ends with no text");
    page.transact(() => last.insert(1, "KEPT"));
    expect(log.characters(blockId)).toHaveLength(1);
    writeAsBinding(peer, schema, tab(blockId));
    // Every read of a child's id while the planner runs, the order reading's lookup of each
    // child's origins among them included.
    const children: [Y.Item, Y.ID][] = [];
    for (let child = replaced._start; child !== null; child = child.right) {
      children.push([child, child.id]);
    }
    expect(children).toHaveLength(2 * breaks + 1);
    let reads = 0;
    let plan: CarryPlan | undefined;
    pair.planned = (transaction) => {
      for (const [child, id] of children) {
        Object.defineProperty(child, "id", {
          configurable: true,
          get() {
            reads += 1;
            return id;
          },
        });
      }
      try {
        plan = planCarry(transaction, new Set([page.clientID]), log, pair.pending);
      } finally {
        for (const [child, id] of children) {
          Object.defineProperty(child, "id", {
            configurable: true,
            enumerable: true,
            value: id,
            writable: true,
          });
        }
      }
    };
    pair.toPage();
    const copy = idAt(firstText(page, blockId), 1);
    expect(plan).toMatchObject({
      attributes: [],
      blocks: [],
      deletes: [{ id: copy, kind: "fresh-character", length: 1 }],
      fallbacks: [],
      pending: [],
      taken: [],
      withheld: false,
    });
    expect(plan?.moves.map(({ entry, id }) => ({ content: entry.content, id }))).toEqual([
      { content: "z", id: copy },
    ]);
    expect(plan?.units.map(({ runs, targetBlockId }) => ({ runs, targetBlockId }))).toEqual([
      {
        runs: [{ content: [{ kind: "text", marks: {}, text: "KEPT" }], offset: 2 * breaks + 2 }],
        targetBlockId: blockId,
      },
    ]);
    // Read in about 10 times a child; a lookup of each origin by a walk of the children reads each
    // child's id about once for each child before it, some 16,000 times here.
    expect(reads).toBeLessThanOrEqual(64 * children.length);
  });

  test("a paragraph whose history holds 1,000,000 letters another writer wrote and deleted, with one logged delete, replaced by his Tab: the planner reads them as one collected run, carrying KEPT and deleting the copy of the logged z, with one member for the run and at most one lookup of the removed formats for each item of the paragraph", () => {
    const collected = 1_000_000;
    const pair = listPair((paragraph) => (paragraph.get(0) as Y.XmlText).insert(1, "z"));
    const { blockId, log, page, peer } = pair;
    const peerText = firstText(peer, blockId);
    peer.transact(() => peerText.insert(2, "x".repeat(collected)));
    peer.transact(() => peerText.delete(2, collected));
    pair.toPage();
    const seeded = idAt(firstText(page, blockId), 0).client;
    page.transact(() => firstText(page, blockId).delete(1, 1));
    page.transact(() => firstText(page, blockId).insert(1, "KEPT"));
    expect(log.characters(blockId)).toHaveLength(1);
    const replaced = elementById(page, blockId);
    let items = 0;
    for (let item = firstText(page, blockId)._start; item !== null; item = item.right) items += 1;
    writeAsBinding(peer, schema, tab(blockId));
    const counting = countingFormatReads(log);
    let plan: CarryPlan | undefined;
    let found: Member[] | undefined;
    pair.planned = (transaction) => {
      plan = planCarry(transaction, new Set([page.clientID]), counting.log, pair.pending);
      found = members(
        { transaction, unwritten: new ItemRangeSet([]) },
        replaced,
        log.characters(blockId),
        log.removedFormats(blockId),
        peer.clientID
      );
    };
    pair.toPage();
    const copy = idAt(firstText(page, blockId), 1);
    expect(plan).toMatchObject({
      deletes: [{ id: copy, kind: "fresh-character", length: 1 }],
      fallbacks: [],
      withheld: false,
    });
    expect(plan?.moves.map(({ entry, id }) => ({ content: entry.content, id }))).toEqual([
      { content: "z", id: copy },
    ]);
    expect(plan?.units.map(({ runs, targetBlockId }) => ({ runs, targetBlockId }))).toEqual([
      {
        runs: [{ content: [{ kind: "text", marks: {}, text: "KEPT" }], offset: 1 }],
        targetBlockId: blockId,
      },
    ]);
    expect(
      found?.map(({ client, clock, key, length }) => ({ client, clock, key, length }))
    ).toEqual([
      expect.objectContaining({ client: seeded, key: "B" }),
      expect.objectContaining({ client: seeded, key: "z" }),
      { client: peer.clientID, clock: 0, key: WILDCARD, length: collected },
      ...[..."KEPT"].map((key, clock) => ({ client: page.clientID, clock, key })),
    ]);
    expect(counting.reads()).toBeLessThanOrEqual(items);
  });

  test("a local paste over a list item's paragraph of 10,000 letters, none of which it writes again: the log holds each deleted letter between the paragraph's ends, and its read of the transaction takes under 1 s of CPU time", () => {
    const count = 10_000;
    const typed = Array.from({ length: count }, letters(7)).join("");
    const pair = listPair((paragraph) => {
      const text = paragraph.get(0) as Y.XmlText;
      text.delete(0, 1);
      text.insert(0, typed);
    });
    const { blockId, log, page } = pair;
    const text = firstText(page, blockId);
    const deleted = Array.from({ length: count }, (_, offset) => idAt(text, offset));
    page.transact(() => {
      text.delete(0, count);
      text.insert(0, typed.toUpperCase());
    });
    const entries = log.characters(blockId);
    expect(entries.map(({ content }) => content).join("")).toBe(typed);
    expect(entries.map(({ id }) => id)).toEqual(deleted);
    expect(
      entries.every(
        ({ after, before, marks }) => after === null && before === null && marks === "{}"
      )
    ).toBe(true);
    // Read in 80 ms of CPU time in a gVisor pod of 2.5 shared CPUs; a read that matches every
    // deleted letter against every inserted one takes over 12 s there.
    expect(pair.recordMs).toBeLessThan(1_000);
  });

  test("a local transaction that types 10,000 letters into a list item's paragraph whose 10,000 letters the page deliberately deleted before, none of them one it puts back: the log keeps every entry and compares each typed letter only with entries of its content and neighbour", () => {
    const count = 10_000;
    const typed = Array.from({ length: count }, letters(11)).join("");
    const pair = listPair((paragraph) => {
      const text = paragraph.get(0) as Y.XmlText;
      text.delete(0, 1);
      text.insert(0, typed);
    });
    const { blockId, log, page } = pair;
    const text = firstText(page, blockId);
    page.transact(() => text.delete(0, count));
    expect(log.characters(blockId)).toHaveLength(count);
    resetCarryWork();
    page.transact(() => text.insert(0, typed.toUpperCase()));
    expect(
      log
        .characters(blockId)
        .map(({ content }) => content)
        .join("")
    ).toBe(typed);
    // A read of every entry for each typed letter compares 100,000,000.
    expect(carryWork.logCompared).toBeLessThanOrEqual(2 * count);
  });

  test("a list item's paragraph a, 10,000 letters, b, whose 10,000 letters the page deliberately deleted, replaced by another writer's Tab: the plan deletes each copy of them between the copy's a and b, reading each copy token at most 100 times", () => {
    const count = 10_000;
    const next = letters(13);
    // c to z, so neither a nor b is equal to a deleted letter around its place.
    const middle = Array.from({ length: count }, () =>
      String.fromCharCode(99 + (next().charCodeAt(0) % 24))
    ).join("");
    const pair = listPair((paragraph) => {
      const text = paragraph.get(0) as Y.XmlText;
      text.delete(0, 1);
      text.insert(0, `a${middle}b`);
    });
    const { blockId, log, page, peer } = pair;
    page.transact(() => firstText(page, blockId).delete(1, count));
    expect(log.characters(blockId)).toHaveLength(count);
    writeAsBinding(peer, schema, tab(blockId));
    let reads = 0;
    let read = 0;
    const tokens = carryTarget.targetTokens;
    const counted = spyOn(carryTarget, "targetTokens").mockImplementation((...args) => {
      const built = tokens(...args);
      read = built.length;
      return new Proxy(built, {
        get(target, property, receiver) {
          if (typeof property === "string" && /^\d+$/.test(property)) reads += 1;
          return Reflect.get(target, property, receiver);
        },
      });
    });
    let plan: CarryPlan | undefined;
    pair.planned = (transaction) => {
      plan = planCarry(transaction, new Set([page.clientID]), log, pair.pending);
    };
    try {
      pair.toPage();
    } finally {
      counted.mockRestore();
    }
    const copy = firstText(page, blockId);
    const copies = Array.from({ length: count }, (_, offset) => idAt(copy, offset + 1));
    // The plan deletes them window by window, one content after another.
    expect([...(plan?.deletes ?? [])].sort((a, b) => a.id.clock - b.id.clock)).toEqual(
      copies.map((id) => ({ id, kind: "fresh-character", length: 1 }))
    );
    expect(
      new Set(plan?.moves.map(({ after, before }) => JSON.stringify({ after, before })))
    ).toEqual(new Set([JSON.stringify({ after: idAt(copy, count + 1), before: idAt(copy, 0) })]));
    expect(read).toBe(count + 2);
    // A walk from each deleted copy token to its live neighbours reads about 100,000,000.
    expect(reads).toBeLessThanOrEqual(100 * read);
  });

  test("over seeded paragraphs whose history holds runs of collected letters that the replacer's copy holds, beside the page's own hard break and its logged delete, the plan reads each run as the letters it stands for: spread into one member a letter, every plan is the same", () => {
    let compared = 0;
    for (let seed = 1; seed <= 48; seed += 1) {
      const draw = draws(seed);
      const text = Array.from({ length: 10 }, () => "ab"[draw(2)]).join("");
      const pair = listPair((paragraph) => {
        const first = paragraph.get(0) as Y.XmlText;
        first.delete(0, 1);
        first.insert(0, text);
        paragraph.insert(1, [rawBreak(), new Y.XmlText("ab")]);
      });
      const { blockId, log, page, peer } = pair;
      // Carol writes runs that the page and the replacer both get, then deletes them, which only
      // the page gets: the page collects them, and the replacer's copy holds them.
      const carol = new Y.Doc();
      Y.applyUpdate(carol, Y.encodeStateAsUpdate(peer), RELAY);
      const send = (from: Y.Doc, to: Y.Doc) =>
        Y.applyUpdate(to, Y.encodeStateAsUpdate(from, Y.encodeStateVector(to)), RELAY);
      for (let run = 0; run < 2; run += 1) {
        const carolText = firstText(carol, blockId);
        const at = draw(carolText.length + 1);
        const length = 2 + draw(3);
        // Letters no other member holds, so only the run can hold their copies.
        carol.transact(() =>
          carolText.insert(at, Array.from({ length }, () => "xy"[draw(2)]).join(""))
        );
        send(carol, peer);
        send(carol, page);
        carol.transact(() => carolText.delete(at, length));
        send(carol, page);
      }
      carol.destroy();
      const pageText = firstText(page, blockId);
      page.transact(() => pageText.delete(draw(pageText.length), 1));
      const paragraph = elementById(page, blockId);
      page.transact(() => paragraph.insert(draw(2) === 0 ? 1 : paragraph.length, [rawBreak()]));
      writeAsBinding(peer, schema, tab(blockId));
      const read = carryRead.members;
      let plans: (CarryPlan | undefined)[] = [];
      pair.planned = (transaction) => {
        const own = new Set([page.clientID]);
        const collapsed = planCarry(transaction, own, log, pair.pending);
        const spread = spyOn(carryRead, "members").mockImplementation((...args) => {
          const found = read(...args);
          return found === undefined ? undefined : [...carryRead.expandedMembers(found)];
        });
        try {
          plans = [collapsed, planCarry(transaction, own, log, pair.pending)];
        } finally {
          spread.mockRestore();
        }
      };
      pair.toPage();
      expect(plans).toHaveLength(2);
      expect(plans[1]).toEqual(plans[0]);
      if (plans[0] !== undefined) compared += 1;
    }
    expect(compared).toBeGreaterThan(0);
  });
});

/** Lower-case letters from a linear congruential generator started at `seed`. */
function letters(seed: number): () => string {
  let state = seed;
  return () => {
    state = (state * 1_103_515_245 + 12_345) & 0x7fffffff;
    return String.fromCharCode(97 + (state % 26));
  };
}

/** Whole numbers below the bound each call names, from a generator started at `seed`. */
function draws(seed: number): (below: number) => number {
  let state = seed;
  return (below) => {
    state = (state * 1_103_515_245 + 12_345) & 0x7fffffff;
    return state % below;
  };
}
