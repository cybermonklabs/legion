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
 */

import { afterEach, beforeAll, describe, expect, setSystemTime, spyOn, test } from "bun:test";
import { schemaCtx } from "@milkdown/kit/core";
import { Clock, Container, Ctx } from "@milkdown/kit/ctx";
import type { Node, Schema } from "@milkdown/kit/prose/model";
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
import { createProofEditor } from "../src/lib";
import { createHeadlessProof, withBlockIds } from "../src/lib-headless";
import { endOfTask } from "../src/progressive-build";
import { promotionYieldWork, resetPromotionYieldWork } from "../src/promotion-yield";
import { carryWork, resetCarryWork } from "../src/structural-carry";
import { type StructuralCarry, structuralCarryOf } from "../src/structural-carry-plugin";
import { runTableAction, tableItemTransaction } from "../src/table-commands";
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

type Change = (state: EditorState) => Node;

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

  /**
   * Writes `change` of the document as the binding writes an editor's transaction, a diff of the
   * document with y-prosemirror's origin, after the block-id plugin has given a block a command
   * made without one (a Tab's new list) its id.
   */
  write(change: Change): void {
    const fragment = this.doc.getXmlFragment("prosemirror");
    const { doc, meta } = initProseMirrorDoc(fragment, schema);
    const next = withBlockIds(change(EditorState.create({ doc, schema })));
    this.doc.transact(() => updateYFragment(this.doc, fragment, next, meta), ySyncPluginKey);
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

/** The first node of `doc` that holds `blockId`, and where it starts. */
function nodeById(doc: Node, blockId: string): { node: Node; pos: number } {
  let found: { node: Node; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (found === undefined && node.attrs.blockId === blockId) found = { node, pos };
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no node holds ${blockId}`);
  return found;
}

/** The position in the textblock with `blockId` at content offset `offset`, its end by default. */
function positionIn(doc: Node, blockId: string, offset?: number): number {
  const { node, pos } = nodeById(doc, blockId);
  return pos + 1 + (offset ?? node.content.size);
}

/** The list item of `doc` whose first textblock holds `blockId`, and where it starts. */
function itemOf(doc: Node, blockId: string): { node: Node; pos: number } {
  const $pos = doc.resolve(nodeById(doc, blockId).pos);
  for (let depth = $pos.depth; depth > 0; depth -= 1) {
    const node = $pos.node(depth);
    if (node.type.name === "list_item") return { node, pos: $pos.before(depth) };
  }
  throw new Error(`no list item holds ${blockId}`);
}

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
    passed: 0,
    scanned: UPDATES_PER_EDIT,
    walked: 0,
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
});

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
