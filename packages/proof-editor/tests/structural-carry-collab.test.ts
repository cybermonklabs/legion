/**
 * The structural carry written from the page (src/structural-carry-plugin.ts), on real editors in
 * a room that relays each page's frames as the sender wrote them or as the room re-encodes them,
 * and that a page can leave and rejoin through the server's SyncStep2.
 *
 * Bob types into a table row or a list item while Alice, unseen, replaces it: a header-row delete,
 * a Tab or a Shift-Tab, a list's new type. At `main` Bob's text is deleted with the element; here
 * Bob's page writes it into the element that holds the same block id, as Bob's own edit, and both
 * editors, both documents and the server read the same.
 */

import { afterEach, beforeAll, describe, expect, mock, setSystemTime, spyOn, test } from "bun:test";
import { closeHistory } from "@milkdown/kit/prose/history";
import type { Node, Schema } from "@milkdown/kit/prose/model";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  initProseMirrorDoc,
  prosemirrorToYXmlFragment,
  updateYFragment,
  ySyncPluginKey,
  yXmlFragmentToProseMirrorRootNode,
} from "y-prosemirror";
import * as Y from "yjs";
import { holdEditsToBlock } from "../src/block-edit-hold";
import type { ItemRange } from "../src/item-ranges";
import * as itemRanges from "../src/item-ranges";
import {
  constructProofEditor,
  type DeliberateDeleteReporter,
  type ProofEditorConstruction,
  type ProofEditorHandle,
} from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless";
import { endOfTask } from "../src/progressive-build";
import {
  PROMOTION_META,
  PROMOTION_YIELD_META,
  type PromotionRange,
  type PromotionRun,
  PromotionYield,
  readPromotionRuns,
} from "../src/promotion-yield";
import * as carryPlanner from "../src/structural-carry";
import * as alignment from "../src/structural-carry-alignment";
import {
  STRUCTURAL_CARRY_META,
  STRUCTURAL_CARRY_TR_META,
  structuralCarryOf,
} from "../src/structural-carry-plugin";
import {
  runTableAction,
  run as runTableTransaction,
  tableItemTransaction,
} from "../src/table-commands";
import {
  applyInRoom,
  contentOf,
  DOCS_ITEM,
  elementById,
  findElement,
  itemOf,
  nodeById,
  type Piece,
  positionIn,
  textblockId,
  textOf,
  UNIT_TESTS_ITEM,
} from "./carry-documents";
import { withDomWindow } from "./dom-window";
import { press, pressKey, typeText } from "./marks-editor";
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

/**
 * The mark the editor gives what a person types: its actor is the process's current one, set by
 * the last editor built, which is Bob's in every room here, so Alice's typing carries it too.
 */
const AUTHORED = { proofAuthored: { by: "human:bob", id: null } };

/** The strong mark the seed's `**…**` reads as. */
const STRONG = { strong: { marker: "*" } };

const TABLE = "Peer\n\n| H1 | H2 |\n| --- | --- |\n| **A1** | A2 |\n| B1 | B2 |";
/** Three body rows, so a second header-row delete promotes the row with the strong cell. */
const THREE_ROW_TABLE =
  "Peer\n\n| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| **B1** | B2 |\n| C1 | C2 |";
const TAB_LIST = "- KFIRST\n- **KTAR**GET\n- KLAST\n";
const SHIFT_TAB_LIST = "- KFIRST\n  - **KTAR**GET\n- KLAST\n";
const NESTED_LIST = "- KFIRST\n  - KMID\n  - **KTAR**GET\n- KLAST\n";
const TASK_LIST = "- [ ] KFIRST\n- [ ] **KTAR**GET\n- [ ] KLAST\n";
const CHECKED_TASK_LIST = "- [ ] KFIRST\n- [x] **KTAR**GET\n- [ ] KLAST\n";
/** A list whose second item holds a character the page deletes, then a Tab copies. */
const AZB_LIST = "- first\n- azb\n- last\n";
/** `AZB_LIST`, then a table right after it, where `placeInCell` finds one. */
const LIST_AND_TABLE = `${AZB_LIST}\n| H1 | H2 |\n| --- | --- |\n| **A1** | A2 |\n| B1 | B2 |`;

// ---------------------------------------------------------------------------------------------
// A room of real editors.

type Relay = "sender" | "room";

/** How the replacement reaches the typist: as a frame through each relay, or in a reconnect. */
type Delivery = "the sender relay" | "the room relay" | "a reconnect";
const DELIVERIES: readonly Delivery[] = ["the sender relay", "the room relay", "a reconnect"];

/** Which of the two edits each writer made unseen by the other happens first. */
type Order = "the typing first" | "the edit first";
const ORDERS: readonly Order[] = ["the typing first", "the edit first"];

interface Page {
  readonly name: string;
  doc: Y.Doc;
  view: EditorView;
  construction: ProofEditorConstruction;
  /** The handle, once the build has adopted the document. */
  handle: ProofEditorHandle | undefined;
  bound: Promise<ProofEditorHandle>;
  online: boolean;
}

interface PageOptions {
  readonly reporter?: DeliberateDeleteReporter;
  readonly betweenBatches?: (batchesDone: number) => Promise<void>;
}

interface RoomOptions {
  readonly relay: Relay;
  readonly undo?: "shared" | "local";
  readonly carol?: boolean;
  readonly bob?: PageOptions;
}

interface Room {
  readonly alice: Page;
  readonly bob: Page;
  readonly carol: Page | undefined;
  readonly pages: readonly Page[];
  readonly server: Y.Doc;
  /** Relays every held frame of each page online and of the server, in the order written. */
  sync(): void;
  /** Relays `page`'s held frames alone, merged into one where `merged` says so. */
  send(page: Page, merged?: boolean): void;
  disconnect(page: Page): void;
  /** Hands `page` the server's SyncStep2, and the server what `page` wrote while away. */
  reconnect(page: Page): void;
  /** Waits out each page's microtasks and tasks and relays what they wrote, until none writes. */
  settle(): Promise<void>;
  /** `page` reloads: a new document and editor, a new client, synced from the server. */
  reload(page: Page): Promise<void>;
}

async function withRoom(
  markdown: string,
  options: RoomOptions,
  run: (room: Room) => Promise<void> | void
): Promise<void> {
  const server = new Y.Doc();
  prosemirrorToYXmlFragment(parse(markdown), server.getXmlFragment("prosemirror"));
  const seed = Y.encodeStateAsUpdate(server);
  const pending: { from: Y.Doc; update: Uint8Array }[] = [];
  const docs: Y.Doc[] = [server];
  const listen = (doc: Y.Doc): void => {
    doc.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== RELAY) pending.push({ from: doc, update });
    });
  };
  listen(server);
  const pages: Page[] = [];
  const online = (doc: Y.Doc): boolean =>
    doc === server || pages.some((page) => page.doc === doc && page.online);
  const relay = (from: Y.Doc, update: Uint8Array): void => {
    if (options.relay === "sender" || from === server) {
      if (from !== server) Y.applyUpdate(server, update, RELAY);
      for (const page of pages) {
        if (page.online && page.doc !== from) Y.applyUpdate(page.doc, update, RELAY);
      }
      return;
    }
    // The room's own encoding of what it applied, as a room re-encodes a frame.
    const written: Uint8Array[] = [];
    applyInRoom(server, update, RELAY, (bytes) => {
      written.push(bytes);
    });
    for (const page of pages) {
      if (!page.online || page.doc === from) continue;
      for (const bytes of written) Y.applyUpdate(page.doc, bytes, RELAY);
    }
  };
  const take = (doc: Y.Doc): Uint8Array[] => {
    const frames: Uint8Array[] = [];
    for (let index = 0; index < pending.length; ) {
      if (pending[index].from === doc) frames.push(pending.splice(index, 1)[0].update);
      else index += 1;
    }
    return frames;
  };
  try {
    await withDomWindow(async (window) => {
      const open = async (name: string, own: PageOptions = {}, synced?: Uint8Array) => {
        const doc = new Y.Doc();
        docs.push(doc);
        Y.applyUpdate(doc, synced ?? seed, RELAY);
        listen(doc);
        const root = window.document.body.appendChild(window.document.createElement("div"));
        const construction = await constructProofEditor(root as unknown as HTMLElement, {
          access: "edit",
          betweenBatches: own.betweenBatches,
          deliberateDeleteReporter: own.reporter,
          heatMapMode: "hidden",
          onMarkClick: () => {},
          onMarkHover: () => {},
          undo: options.undo,
          user: { color: "#0369a1", name },
          ydoc: doc,
        });
        const page: Page = {
          bound: construction.bind(),
          construction,
          doc,
          handle: undefined,
          name,
          online: true,
          view: construction.view,
        };
        void page.bound.then((handle) => {
          page.handle = handle;
        });
        if (own.betweenBatches === undefined) await page.bound;
        return page;
      };
      try {
        const alice = await open("alice");
        pages.push(alice);
        const carol = options.carol ? await open("carol") : undefined;
        if (carol !== undefined) pages.push(carol);
        const bob = await open("bob", options.bob);
        pages.push(bob);
        const sync = (): void => {
          for (let index = 0; index < pending.length; ) {
            const { from, update } = pending[index];
            if (!online(from)) {
              index += 1;
              continue;
            }
            pending.splice(index, 1);
            relay(from, update);
          }
        };
        const room: Room = {
          alice,
          bob,
          carol,
          disconnect(page) {
            page.online = false;
          },
          pages,
          reconnect(page) {
            page.online = true;
            take(page.doc);
            Y.applyUpdate(
              page.doc,
              Y.encodeStateAsUpdate(server, Y.encodeStateVector(page.doc)),
              RELAY
            );
            relay(page.doc, Y.encodeStateAsUpdate(page.doc, Y.encodeStateVector(server)));
          },
          async reload(page) {
            take(page.doc);
            await page.construction.destroy();
            const fresh = await open(page.name, {}, Y.encodeStateAsUpdate(server));
            Object.assign(page, { ...fresh, name: page.name });
          },
          send(page, merged = false) {
            const frames = take(page.doc);
            if (frames.length === 0) return;
            if (merged) relay(page.doc, Y.mergeUpdates(frames));
            else for (const frame of frames) relay(page.doc, frame);
          },
          server,
          async settle() {
            for (let round = 0; round < 40; round += 1) {
              await endOfTask();
              if (!pending.some(({ from }) => online(from))) return;
              sync();
            }
            throw new Error("the room did not settle");
          },
          sync,
        };
        await run(room);
      } finally {
        for (const page of pages) await page.construction.destroy();
      }
    });
  } finally {
    for (const doc of docs) doc.destroy();
  }
}

// ---------------------------------------------------------------------------------------------
// Reading a document.

/**
 * What a textblock holds and, where a list item holds it, the item's `checked` and the blocks in
 * it: what the carry must bring back.
 */
function readUnit(doc: Y.Doc, unitId: string) {
  const unit = elementById(doc, unitId);
  const parent = unit.parent;
  const item = parent instanceof Y.XmlElement && parent.nodeName === "list_item" ? parent : null;
  return {
    content: contentOf(unit),
    item:
      item === null
        ? null
        : {
            blocks: item.toArray().flatMap((child) =>
              child instanceof Y.XmlElement
                ? [
                    {
                      blockId: child.getAttribute("blockId"),
                      content: child.nodeName === "paragraph" ? contentOf(child) : child.nodeName,
                    },
                  ]
                : []
            ),
            checked: item.getAttribute("checked") ?? null,
          },
  };
}

function caretAt(view: EditorView, pos: number): void {
  view.dom.focus();
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
}

function markdownOf(page: Page): string {
  if (page.handle === undefined) throw new Error(`${page.name}'s editor has not adopted yet`);
  return page.handle.getMarkdown();
}

/** Every editor, every document and the server read the same, and so does their Markdown. */
function expectConverged(room: Room): void {
  const [first, ...rest] = room.pages;
  const fragment = (doc: Y.Doc) => doc.getXmlFragment("prosemirror").toJSON();
  for (const page of room.pages) {
    const fromYjs = yXmlFragmentToProseMirrorRootNode(
      page.doc.getXmlFragment("prosemirror"),
      page.view.state.schema
    );
    expect(page.view.state.doc.toJSON()).toEqual(fromYjs.toJSON());
  }
  for (const page of rest) {
    expect(page.view.state.doc.toJSON()).toEqual(first.view.state.doc.toJSON());
    expect(fragment(page.doc)).toBe(fragment(first.doc));
    expect(markdownOf(page)).toBe(markdownOf(first));
  }
  expect(fragment(room.server)).toBe(fragment(first.doc));
}

/** Runs `run` with `console.warn` silenced, and answers the lines the structural carry warned. */
async function carryWarnings(run: () => Promise<void> | void): Promise<string[]> {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  try {
    await run();
    return warn.mock.calls
      .map(([line]) => String(line))
      .filter((line) => line.startsWith("structural carry:"));
  } finally {
    warn.mockRestore();
  }
}

// ---------------------------------------------------------------------------------------------
// What the writers do.

/** Bob types `KEPT` one letter into the unit, inside its strong run where it opens with one. */
function typesKept(view: EditorView, unitId: string): void {
  caretAt(view, positionIn(view.state.doc, unitId, 1));
  typeText(view, "KEPT");
}

/** Bob checks the task that holds the unit, then types into it. */
function checksAndTypes(view: EditorView, unitId: string): void {
  const { pos } = itemOf(view.state.doc, unitId);
  view.dispatch(view.state.tr.setNodeAttribute(pos, "checked", true));
  typesKept(view, unitId);
}

/** Bob adds a paragraph of his own inside the item that holds the unit, after the unit. */
function addsABlock(view: EditorView, unitId: string): void {
  const { node, pos } = itemOf(view.state.doc, unitId);
  const after = pos + 1 + (node.firstChild?.nodeSize ?? 0);
  const { schema: own } = view.state;
  view.dispatch(view.state.tr.insert(after, own.nodes.paragraph.create(null, own.text("NEW"))));
}

/** A run with two overlapping asks (hashed Yjs mark keys), an astral character and an inline leaf. */
function typesRichRun(view: EditorView, unitId: string): void {
  caretAt(view, positionIn(view.state.doc, unitId, 1));
  const ask = view.state.schema.marks.dispatchAsk;
  view.dispatch(
    view.state.tr
      .addStoredMark(ask.create({ id: "first-ask", by: "bob" }))
      .addStoredMark(ask.create({ id: "second-ask", by: "bob" }))
  );
  typeText(view, "x😀");
  view.dispatch(view.state.tr.replaceSelectionWith(view.state.schema.nodes.hardbreak.create()));
  typeText(view, "y");
}

/** Alice presses `key` with the caret at the end of the unit. */
const alicePresses =
  (key: "Tab" | "Shift-Tab") =>
  (room: Room, unitId: string): void => {
    const { alice } = room;
    caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
    expect(pressKey(alice.view, key).defaultPrevented).toBe(true);
  };

/** Alice's header-row delete from the table menu. */
function alicePromotes(room: Room): void {
  placeInCell(room.alice.view, 0, 0);
  expect(runTableAction(room.alice.view, tableContext(room.alice.view), "delete-row")).toBe(true);
}

/**
 * Alice deletes the first table's header row with a transaction that promotes no row, and table
 * repair (`tableRepairPlugin`) makes the first body row the header in the transaction it appends.
 */
function aliceLeavesTheHeaderToRepair(room: Room): void {
  const { view } = room.alice;
  let at = -1;
  view.state.doc.descendants((node, pos) => {
    if (at < 0 && node.type.name === "table") at = pos;
    return at < 0;
  });
  const table = view.state.doc.nodeAt(at);
  const header = table?.firstChild;
  if (table == null || header == null) throw new Error("the document holds no table");
  const rows = table.content.cut(header.nodeSize);
  const tr = view.state.tr.replaceWith(
    at,
    at + table.nodeSize,
    table.type.create(table.attrs, rows, table.marks)
  );
  expect(tr.doc.nodeAt(at)?.firstChild?.type.name).toBe("table_row");
  view.dispatch(tr);
  const repaired = view.state.doc.nodeAt(at)?.firstChild;
  expect(repaired?.type.name).toBe("table_header_row");
  expect(repaired?.textContent).toBe(rows.firstChild?.textContent);
}

/**
 * An API write that retypes the first list into an ordered list whose items keep their block ids
 * and their paragraphs', the shape the server writes for a list-type replace, read from the
 * server as it stands.
 */
function apiRetypes(room: Room): void {
  const fragment = room.server.getXmlFragment("prosemirror");
  const { doc: stale, meta } = initProseMirrorDoc(fragment, schema);
  const list = stale.child(0);
  const ordered = schema.nodes.ordered_list.create(
    { ...list.attrs, blockId: "a-new-list" },
    list.content
  );
  const retyped = stale.copy(stale.content.replaceChild(0, ordered));
  room.server.transact(() => updateYFragment(room.server, fragment, retyped, meta), ySyncPluginKey);
}

/**
 * Alice's editor numbers its first list: its first item reads as ordered, and Milkdown's
 * `syncListOrderPlugin` makes the list an ordered list in the transaction it appends.
 */
function aliceNumbersTheList(room: Room): void {
  const { view } = room.alice;
  const { tr } = view.state;
  let pos = 1;
  view.state.doc.child(0).forEach((item, _offset, index) => {
    tr.setNodeMarkup(pos, undefined, {
      ...item.attrs,
      label: `${index + 1}.`,
      listType: index === 0 ? "ordered" : item.attrs.listType,
    });
    pos += item.nodeSize;
  });
  view.dispatch(tr);
  expect(view.state.doc.child(0).type.name).toBe("ordered_list");
}

interface CarryCase {
  readonly markdown: string;
  /** The seeded text of the textblock Bob writes into. */
  readonly unit: string;
  readonly type: (view: EditorView, unitId: string) => void;
  readonly replace: (room: Room, unitId: string) => void;
  readonly expectedList?: { type: string; items: readonly string[] };
  /**
   * What the unit reads on every page and the server, its text and its pieces, and the cell and
   * row that hold it.
   */
  readonly carried?: {
    readonly text: string;
    readonly content: readonly Piece[];
    readonly cell: string;
    readonly row: string;
  };
  /** How many frames bring the replacement to Bob through each delivery. */
  readonly frames?: Readonly<Record<Delivery, number>>;
}

/**
 * Bob writes into the unit as `c` says while the other writer replaces it unseen, in `order`, the
 * replacement reaching Bob as `delivery` says: once the room settles, every editor, document and
 * the server read the same, and the unit's block id holds what Bob's unit held, its marks and its
 * item's `checked` and blocks included.
 */
async function expectCarried(c: CarryCase, delivery: Delivery, order: Order): Promise<void> {
  await withRoom(
    c.markdown,
    { relay: delivery === "the sender relay" ? "sender" : "room" },
    async (room) => {
      const { bob } = room;
      const unitId = textblockId(bob.view.state.doc, c.unit);
      if (delivery === "a reconnect") room.disconnect(bob);
      if (order === "the edit first") c.replace(room, unitId);
      c.type(bob.view, unitId);
      const before = readUnit(bob.doc, unitId);
      if (order === "the typing first") c.replace(room, unitId);
      let frames = 0;
      const count = (_update: Uint8Array, origin: unknown): void => {
        if (origin === RELAY) frames += 1;
      };
      bob.doc.on("update", count);
      room.sync();
      if (delivery === "a reconnect") room.reconnect(bob);
      bob.doc.off("update", count);
      if (c.frames !== undefined) expect(frames).toBe(c.frames[delivery]);
      await room.settle();
      expectConverged(room);
      for (const doc of [room.alice.doc, bob.doc, room.server]) {
        if (c.carried !== undefined) {
          const unit = elementById(doc, unitId);
          expect(textOf(unit)).toBe(c.carried.text);
          expect(contentOf(unit)).toEqual([...c.carried.content]);
          const cell = unit.parent as Y.XmlElement;
          expect([cell.nodeName, (cell.parent as Y.XmlElement).nodeName]).toEqual([
            c.carried.cell,
            c.carried.row,
          ]);
        }
        expect(readUnit(doc, unitId)).toEqual(before);
        if (c.expectedList !== undefined) {
          const list = yXmlFragmentToProseMirrorRootNode(
            doc.getXmlFragment("prosemirror"),
            schema
          ).child(0);
          expect({
            type: list.type.name,
            items: list.children.map((item) => item.textContent),
          }).toEqual({ ...c.expectedList, items: [...c.expectedList.items] });
        }
      }
    }
  );
}

function eachDelivery(c: CarryCase, orders: readonly Order[] = ORDERS): void {
  for (const delivery of DELIVERIES) {
    for (const order of orders) {
      test(`${order}, through ${delivery}`, async () => {
        await expectCarried(c, delivery, order);
      });
    }
  }
}

// ---------------------------------------------------------------------------------------------

describe("carries text typed into a body row a promotion took", () => {
  eachDelivery({ markdown: TABLE, replace: alicePromotes, type: typesKept, unit: "A1" });
  describe("with overlapping marks, an astral character and a hard break", () => {
    eachDelivery({ markdown: TABLE, replace: alicePromotes, type: typesRichRun, unit: "A1" }, [
      "the typing first",
    ]);
  });
  // Through a reconnect both promotions reach the page in one frame, and the first promotion's
  // header character, which the second deleted, arrives collected: a wildcard before the live
  // character the page's own one is equal to. Through a relay they arrive as two.
  describe("promoted by the second of two header-row deletes", () => {
    eachDelivery(
      {
        carried: {
          cell: "table_header",
          content: [
            { marks: STRONG, text: "B" },
            { marks: { ...STRONG, ...AUTHORED }, text: "KEPT" },
            { marks: STRONG, text: "1" },
          ],
          row: "table_header_row",
          text: "BKEPT1",
        },
        frames: { "a reconnect": 1, "the room relay": 2, "the sender relay": 2 },
        markdown: THREE_ROW_TABLE,
        replace: (room) => {
          alicePromotes(room);
          alicePromotes(room);
        },
        type: typesKept,
        unit: "B1",
      },
      ["the typing first"]
    );
  });
});

describe("carries text typed into a body row table repair promoted", () => {
  eachDelivery({
    markdown: TABLE,
    replace: aliceLeavesTheHeaderToRepair,
    type: typesKept,
    unit: "A1",
  });
});

describe("carries text typed into an item Tab or Shift-Tab moved", () => {
  const cases: readonly (readonly [string, CarryCase])[] = [
    [
      "an unchecked task",
      { markdown: TASK_LIST, replace: alicePresses("Tab"), type: typesKept, unit: "KTARGET" },
    ],
    [
      "a checked task",
      {
        markdown: CHECKED_TASK_LIST,
        replace: alicePresses("Tab"),
        type: typesKept,
        unit: "KTARGET",
      },
    ],
    [
      "a task the typist checks",
      { markdown: TASK_LIST, replace: alicePresses("Tab"), type: checksAndTypes, unit: "KTARGET" },
    ],
    [
      "a plain item, Tab",
      { markdown: TAB_LIST, replace: alicePresses("Tab"), type: typesKept, unit: "KTARGET" },
    ],
    [
      "a plain item, Shift-Tab",
      {
        markdown: SHIFT_TAB_LIST,
        replace: alicePresses("Shift-Tab"),
        type: typesKept,
        unit: "KTARGET",
      },
    ],
    [
      "a nested item, Tab",
      { markdown: NESTED_LIST, replace: alicePresses("Tab"), type: typesKept, unit: "KTARGET" },
    ],
    [
      "a nested item, Shift-Tab",
      {
        markdown: NESTED_LIST,
        replace: alicePresses("Shift-Tab"),
        type: typesKept,
        unit: "KTARGET",
      },
    ],
    [
      "a block the typist added inside the item",
      { markdown: TAB_LIST, replace: alicePresses("Tab"), type: addsABlock, unit: "KTARGET" },
    ],
  ];
  for (const [name, c] of cases) {
    describe(name, () => {
      eachDelivery(c, name === "a plain item, Tab" ? ORDERS : ["the typing first"]);
    });
  }
});

describe("carries text typed into an item of a retyped list", () => {
  eachDelivery({
    markdown: TAB_LIST,
    replace: (room) => apiRetypes(room),
    type: typesKept,
    unit: "KTARGET",
    expectedList: { type: "ordered_list", items: ["KFIRST", "KKEPTTARGET", "KLAST"] },
  });
});

describe("carries text typed into a list Milkdown's syncListOrderPlugin retypes", () => {
  eachDelivery({
    markdown: TAB_LIST,
    replace: (room) => aliceNumbersTheList(room),
    type: typesKept,
    unit: "KTARGET",
    expectedList: { type: "ordered_list", items: ["KFIRST", "KKEPTTARGET", "KLAST"] },
  });
});

describe("an item's delete and Undo before a peer retypes its list", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`the ordered list keeps its exact items on both pages and the server, through the ${relay} relay`, async () => {
      await withRoom(
        "Intro\n\n- KFIRST\n- KTARGET\n- KLAST\n",
        { relay, undo: "shared" },
        async (room) => {
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "KTARGET");
          const item = itemOf(bob.view.state.doc, unitId);
          bob.view.dispatch(
            bob.view.state.tr.setSelection(NodeSelection.create(bob.view.state.doc, item.pos))
          );
          expect(press(bob.view, "Delete", { keyCode: 46 })).toBe(true);
          await room.settle();
          expect(bob.view.state.doc.child(1).children.map((node) => node.textContent)).toEqual([
            "KFIRST",
            "KLAST",
          ]);
          expect(pressKey(bob.view, "Mod-z").defaultPrevented).toBe(true);
          await room.settle();
          for (const page of [alice, bob]) {
            expect(page.view.state.doc.child(1).children.map((node) => node.textContent)).toEqual([
              "KFIRST",
              "KTARGET",
              "KLAST",
            ]);
          }
          const listPos = alice.view.state.doc.child(0).nodeSize;
          const list = alice.view.state.doc.child(1);
          alice.view.dispatch(
            alice.view.state.tr.setNodeMarkup(
              listPos,
              alice.view.state.schema.nodes.ordered_list,
              list.attrs
            )
          );
          expect(alice.view.state.doc.child(1).type.name).toBe("ordered_list");
          await room.settle();
          expectConverged(room);
          const expected = [
            { type: "paragraph", text: "Intro" },
            { type: "ordered_list", items: ["KFIRST", "KTARGET", "KLAST"] },
          ];
          for (const doc of [
            alice.view.state.doc,
            bob.view.state.doc,
            yXmlFragmentToProseMirrorRootNode(room.server.getXmlFragment("prosemirror"), schema),
          ]) {
            const shape: unknown[] = [];
            doc.forEach((node) => {
              if (node.type.name === "paragraph") {
                shape.push({ type: node.type.name, text: node.textContent });
              } else {
                const items: string[] = [];
                node.forEach((child) => {
                  items.push(child.textContent);
                });
                shape.push({ type: node.type.name, items });
              }
            });
            expect(shape).toEqual(expected);
          }
        }
      );
    });
  }
});

/** Bob's text carried into the item Alice's Tab moved; answers the unit's id. */
async function carryATab(room: Room, delivery?: Delivery): Promise<string> {
  const unitId = textblockId(room.bob.view.state.doc, "KTARGET");
  if (delivery === "a reconnect") room.disconnect(room.bob);
  typesKept(room.bob.view, unitId);
  alicePresses("Tab")(room, unitId);
  room.sync();
  if (delivery === "a reconnect") room.reconnect(room.bob);
  await room.settle();
  expect(textOf(elementById(room.alice.doc, unitId))).toBe("KKEPTTARGET");
  return unitId;
}

describe("one Undo removes the carried text, on the shared and on the local surface", () => {
  for (const undo of ["shared", "local"] as const) {
    for (const delivery of DELIVERIES) {
      const relay = delivery === "the sender relay" ? "sender" : "room";
      test(`${undo} undo, through ${delivery}`, async () => {
        await withRoom(TAB_LIST, { relay, undo }, async (room) => {
          const unitId = await carryATab(room, delivery);
          expectConverged(room);
          expect(pressKey(room.bob.view, "Mod-z").defaultPrevented).toBe(true);
          await room.settle();
          expectConverged(room);
          for (const doc of [room.alice.doc, room.bob.doc, room.server]) {
            expect(textOf(elementById(doc, unitId))).toBe("KTARGET");
          }
        });
      });
    }
  }
});

describe("the caret follows the carried text", () => {
  for (const delivery of DELIVERIES) {
    test(`through ${delivery}`, async () => {
      await withRoom(
        TAB_LIST,
        { relay: delivery === "the sender relay" ? "sender" : "room" },
        async (room) => {
          const { bob } = room;
          const unitId = textblockId(bob.view.state.doc, "KTARGET");
          if (delivery === "a reconnect") room.disconnect(bob);
          typesKept(bob.view, unitId);
          alicePresses("Tab")(room, unitId);
          room.sync();
          if (delivery === "a reconnect") room.reconnect(bob);
          await room.settle();
          // The typist types on: the letters land right after the carried run.
          typeText(bob.view, "ON");
          await room.settle();
          expectConverged(room);
          for (const doc of [room.alice.doc, bob.doc, room.server]) {
            expect(textOf(elementById(doc, unitId))).toBe("KKEPTONTARGET");
          }
        }
      );
    });
  }
});

/** Enough paragraphs after a document's first blocks for its build to take several batches. */
const PARAGRAPHS = Array.from({ length: 40 }, (_, index) => `Paragraph ${index}.`).join("\n\n");
/** A list the first batch builds, and the paragraphs after it. */
const LONG = `${TAB_LIST}\n${PARAGRAPHS}\n`;
const LONG_AZB = `${AZB_LIST}\n${PARAGRAPHS}\n`;

/** A build held after its first batch until `release` is called. */
function heldBuild() {
  const { promise, resolve } = Promise.withResolvers<void>();
  return {
    betweenBatches: async (batchesDone: number) => {
      if (batchesDone === 1) await promise;
    },
    release: () => resolve(),
  };
}

describe("carries during the progressive build", () => {
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    test(`the inserts go in through the build's writer, through ${delivery}`, async () => {
      const held = heldBuild();
      await withRoom(
        LONG,
        { bob: { betweenBatches: held.betweenBatches }, relay },
        async (room) => {
          const { bob } = room;
          await endOfTask();
          expect(bob.handle).toBeUndefined();
          const unitId = textblockId(bob.view.state.doc, "KTARGET");
          if (delivery === "a reconnect") room.disconnect(bob);
          typesKept(bob.view, unitId);
          const before = readUnit(bob.doc, unitId);
          alicePresses("Tab")(room, unitId);
          room.sync();
          if (delivery === "a reconnect") room.reconnect(bob);
          await room.settle();
          // Carried while the build still holds: the editor, Bob's document and the room have it.
          expect(bob.handle).toBeUndefined();
          expect(readUnit(bob.doc, unitId)).toEqual(before);
          expect(readUnit(room.alice.doc, unitId)).toEqual(before);
          expect(nodeById(bob.view.state.doc, unitId).node.textContent).toBe("KKEPTTARGET");
          held.release();
          await bob.bound;
          await room.settle();
          expectConverged(room);
          expect(readUnit(room.server, unitId)).toEqual(before);
        }
      );
    });

    test(`a compensating delete waits for the adoption, through ${delivery}`, async () => {
      const held = heldBuild();
      await withRoom(
        LONG_AZB,
        { bob: { betweenBatches: held.betweenBatches }, relay },
        async (room) => {
          const { alice, bob } = room;
          await endOfTask();
          const unitId = textblockId(bob.view.state.doc, "azb");
          if (delivery === "a reconnect") room.disconnect(bob);
          deletesTheZ(bob.view, unitId);
          caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
          expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
          room.sync();
          if (delivery === "a reconnect") room.reconnect(bob);
          await room.settle();
          // The build skips a write with y-prosemirror's origin: the delete waits.
          expect(textOf(elementById(bob.doc, unitId))).toBe("azb");
          held.release();
          await bob.bound;
          await room.settle();
          expectConverged(room);
          for (const doc of [alice.doc, bob.doc, room.server]) {
            expect(textOf(elementById(doc, unitId))).toBe("ab");
          }
        }
      );
    });
  }

  test("a compensating delete whose write fails at the adoption is dropped with one warning, and the editor still adopts the document", async () => {
    const held = heldBuild();
    await withRoom(
      LONG_AZB,
      { bob: { betweenBatches: held.betweenBatches }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        await endOfTask();
        const unitId = textblockId(bob.view.state.doc, "azb");
        deletesTheZ(bob.view, unitId);
        caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
        room.sync();
        await room.settle();
        const fail = spyOn(itemRanges, "deleteItemRanges").mockImplementationOnce(() => {
          throw new Error("delete refused");
        });
        try {
          const warnings = await carryWarnings(async () => {
            held.release();
            await bob.bound;
          });
          expect(warnings).toEqual([expect.stringContaining("whose write failed: delete refused")]);
        } finally {
          fail.mockRestore();
        }
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unitId))).toBe("azb");
        }
      }
    );
  });

  test("a promotion yield whose write fails at the adoption is dropped with one warning, and the waiting compensating delete still goes in", async () => {
    const held = heldBuild();
    await withRoom(
      LONG_AZB,
      { bob: { betweenBatches: held.betweenBatches }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        await endOfTask();
        const unitId = textblockId(bob.view.state.doc, "azb");
        deletesTheZ(bob.view, unitId);
        caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
        room.sync();
        await room.settle();
        const fail = spyOn(PromotionYield.prototype, "adopted").mockImplementationOnce(() => {
          throw new Error("yield refused");
        });
        try {
          const warnings = await carryWarnings(async () => {
            held.release();
            await bob.bound;
          });
          expect(fail).toHaveBeenCalledTimes(1);
          expect(warnings).toEqual([expect.stringContaining("whose write failed: yield refused")]);
        } finally {
          fail.mockRestore();
        }
        expect(bob.handle).toBeDefined();
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unitId))).toBe("ab");
        }
      }
    );
  });
});

describe("the row hold lets the carry through", () => {
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    test(`through ${delivery}`, async () => {
      await withRoom(TASK_LIST, { relay }, async (room) => {
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "KTARGET");
        if (delivery === "a reconnect") room.disconnect(bob);
        const item = itemOf(bob.view.state.doc, unitId);
        const itemId = item.node.attrs.blockId as string;
        // Bob checks the task, and then the row holds his edits to that item while he types.
        bob.view.dispatch(bob.view.state.tr.setNodeAttribute(item.pos, "checked", true));
        caretAt(bob.view, positionIn(bob.view.state.doc, unitId, 1));
        holdEditsToBlock(bob.view, () => itemId);
        typeText(bob.view, "KEPT");
        const before = readUnit(bob.doc, unitId);
        alicePresses("Tab")(room, unitId);
        room.sync();
        if (delivery === "a reconnect") room.reconnect(bob);
        await room.settle();
        expectConverged(room);
        expect(readUnit(bob.doc, unitId)).toEqual(before);
        expect(before.item?.checked).toBe(true);
      });
    });
  }
});

/** Bob deletes the character at `index` of the textblock holding `unitId`. */
function deletesAt(view: EditorView, unitId: string, index: number): void {
  const at = positionIn(view.state.doc, unitId, index);
  view.dispatch(view.state.tr.delete(at, at + 1));
}

/** Bob deletes the `z` of the textblock reading `azb`, inserting nothing. */
function deletesTheZ(view: EditorView, unitId: string): void {
  deletesAt(view, unitId, 1);
}

/** Bob deletes the list item that holds the unit, whole. */
function deletesTheItem(view: EditorView, unitId: string): void {
  const { node, pos } = itemOf(view.state.doc, unitId);
  view.dispatch(view.state.tr.delete(pos, pos + node.nodeSize));
}

/** One write of Alice's that replaces the item holding `unitId`. */
type Replace = (room: Room, unitId: string) => void;

/**
 * Bob deletes with `remove`, inserting nothing, while Alice replaces the item unseen with each of
 * `replace` in turn (a Tab by default), with no task between them, in `order`, delivered as
 * `delivery` says, Alice's writes as one frame where `merged` says so; the room then settles.
 */
async function deleteBesideATab(
  room: Room,
  remove: (view: EditorView, unitId: string) => void,
  unitText: string,
  delivery: Delivery,
  order: Order,
  replace: readonly Replace[] = [alicePresses("Tab")],
  merged = false
): Promise<string> {
  const { alice, bob } = room;
  const unitId = textblockId(bob.view.state.doc, unitText);
  if (delivery === "a reconnect") room.disconnect(bob);
  const replaceAll = () => {
    for (const each of replace) each(room, unitId);
  };
  if (order === "the edit first") replaceAll();
  remove(bob.view, unitId);
  if (order === "the typing first") replaceAll();
  if (delivery === "a reconnect") {
    room.sync();
    room.reconnect(bob);
  } else if (order === "the typing first") {
    // Bob's delete reaches the room first, then Alice's writes reach Bob.
    room.send(bob);
    room.send(alice, merged);
  } else {
    room.send(alice, merged);
    room.send(bob);
  }
  await room.settle();
  return unitId;
}

/**
 * What a deliberate delete leaves once the room converged, on every page and the server: the
 * unit reads `text`, or, where the page deleted the item, no element holds its block id and no
 * page's Markdown holds `gone`.
 */
type Held = { readonly text: string } | { readonly gone: string };

function expectHeld(room: Room, unitId: string, held: Held): void {
  expectConverged(room);
  if ("text" in held) {
    for (const doc of [...room.pages.map(({ doc }) => doc), room.server]) {
      expect(textOf(elementById(doc, unitId))).toBe(held.text);
    }
    return;
  }
  for (const page of room.pages) {
    expect(markdownOf(page)).not.toContain(held.gone);
    expect(findElement(page.doc, unitId)).toBeUndefined();
  }
  expect(findElement(room.server, unitId)).toBeUndefined();
}

/** Bob's two deletes in the `azb` item, and what each leaves. */
const AZB_REMOVALS: readonly (readonly [
  string,
  (view: EditorView, unitId: string) => void,
  Held,
])[] = [
  ["z", deletesTheZ, { text: "ab" }],
  ["item", deletesTheItem, { gone: "azb" }],
];

describe("the page's own deletes", () => {
  for (const delivery of DELIVERIES) {
    for (const order of ORDERS) {
      const which = order === "the typing first" ? "the delete" : "the Tab";
      for (const [what, remove, held] of AZB_REMOVALS) {
        test(`Bob's deleted ${what} stays deleted, ${which} first, through ${delivery}`, async () => {
          await withRoom(
            AZB_LIST,
            { relay: delivery === "the sender relay" ? "sender" : "room" },
            async (room) => {
              const unitId = await deleteBesideATab(room, remove, "azb", delivery, order);
              expectHeld(room, unitId, held);
            }
          );
        });
      }
    }
  }
});

describe("the carry's own deletes do not enter the log, and an entry they explain follows the copy", () => {
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    test(`a character the carry deletes in the copy, through ${delivery}`, async () => {
      setSystemTime(new Date("2026-12-10T10:00:00Z"));
      await withRoom(AZB_LIST, { relay }, async (room) => {
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "azb");
        if (delivery === "a reconnect") room.disconnect(bob);
        const log = structuralCarryOf(bob.view)?.log;
        if (log === undefined) throw new Error("the editor installed no structural carry");
        deletesTheZ(bob.view, unitId);
        const [logged] = log.characters(unitId);
        expect(log.characters(unitId)).toHaveLength(1);
        setSystemTime(new Date("2026-12-10T10:00:10Z"));
        alicePresses("Tab")(room, unitId);
        room.sync();
        if (delivery === "a reconnect") room.reconnect(bob);
        await room.settle();
        expect(textOf(elementById(bob.doc, unitId))).toBe("ab");
        const item = elementById(bob.doc, unitId)._item;
        const [a] = liveCharacterIds(bob.doc, unitId, "a");
        const [b] = liveCharacterIds(bob.doc, unitId, "b");
        if (a === undefined || b === undefined || item === null) throw new Error("no copy to read");
        const { client, clock } = item.id;
        // The copy writes azb as one run, so its z, which the carry deleted, follows its a.
        const z = { client: a.client, clock: a.clock + 1 };
        expect(Y.getItem(bob.doc.store, Y.createID(z.client, z.clock)).deleted).toBe(true);
        expect(log.characters(unitId)).toEqual([
          { ...logged, after: b, before: a, id: z, unit: { client, clock } },
        ]);
        expect(log.size).toBe(1);
      });
    });

    test(`a copy of an item the carry deletes, through ${delivery}`, async () => {
      setSystemTime(new Date("2026-12-10T10:00:00Z"));
      await withRoom(AZB_LIST, { relay }, async (room) => {
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "azb");
        if (delivery === "a reconnect") room.disconnect(bob);
        const itemId = itemOf(bob.view.state.doc, unitId).node.attrs.blockId as string;
        const log = structuralCarryOf(bob.view)?.log;
        if (log === undefined) throw new Error("the editor installed no structural carry");
        deletesTheItem(bob.view, unitId);
        const logged = log.element(itemId);
        expect(logged?.at).toBe(Date.parse("2026-12-10T10:00:00Z"));
        setSystemTime(new Date("2026-12-10T10:00:10Z"));
        alicePresses("Tab")(room, unitId);
        room.sync();
        if (delivery === "a reconnect") room.reconnect(bob);
        await room.settle();
        expect(findElement(bob.doc, unitId)).toBeUndefined();
        expect(log.element(itemId)).toEqual(logged);
        expect(log.size).toBe(1);
      });
    });
  }
});

/**
 * Alice's editor makes its first list a bullet list again: the list, and each item's `listType`
 * and label, as a bullet list's.
 */
function aliceUnnumbersTheList(room: Room): void {
  const { view } = room.alice;
  const list = view.state.doc.child(0);
  const { tr } = view.state;
  tr.setNodeMarkup(0, view.state.schema.nodes.bullet_list, list.attrs);
  let pos = 1;
  list.forEach((item) => {
    tr.setNodeMarkup(pos, undefined, { ...item.attrs, label: "•", listType: "bullet" });
    pos += item.nodeSize;
  });
  view.dispatch(tr);
  expect(view.state.doc.child(0).type.name).toBe("bullet_list");
}

/** Two writes of Alice's that each replace the item, the second from the view the first left. */
const SECOND_REPLACEMENTS: readonly (readonly [string, Replace, Replace])[] = [
  ["Alice Tabs, then Shift-Tabs", alicePresses("Tab"), alicePresses("Shift-Tab")],
  [
    "Alice's list-order plugin numbers the list, then Alice makes it a bullet list again",
    (room) => aliceNumbersTheList(room),
    (room) => aliceUnnumbersTheList(room),
  ],
];

describe("a deliberate delete holds through a second stale replacement of the copy the carry deleted in", () => {
  for (const [name, first, second] of SECOND_REPLACEMENTS) {
    for (const relay of ["sender", "room"] as const) {
      test(`${name} from a view that missed both Bob's delete and the carry's, through the ${relay} relay`, async () => {
        await withRoom(AZB_LIST, { relay }, async (room) => {
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "azb");
          deletesTheZ(bob.view, unitId);
          first(room, unitId);
          room.send(alice);
          await endOfTask();
          expect(textOf(elementById(bob.doc, unitId))).toBe("ab");
          second(room, unitId);
          room.send(alice);
          await endOfTask();
          expect(textOf(elementById(bob.doc, unitId))).toBe("ab");
          await room.settle();
          expectHeld(room, unitId, { text: "ab" });
        });
      });
    }
  }
});

describe("a deliberate delete holds through two stale replacements whose frames arrive together", () => {
  for (const [name, first, second] of SECOND_REPLACEMENTS) {
    for (const delivery of DELIVERIES) {
      const relay = delivery === "the sender relay" ? "sender" : "room";
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "the delete" : "the replacements";
        for (const [what, remove, held] of AZB_REMOVALS) {
          test(`${name}: Bob's deleted ${what} stays deleted, ${which} first, through ${delivery}`, async () => {
            await withRoom(AZB_LIST, { relay }, async (room) => {
              const unitId = await deleteBesideATab(room, remove, "azb", delivery, order, [
                first,
                second,
              ]);
              expectHeld(room, unitId, held);
            });
          });
        }
      }
    }
  }
});

/**
 * Runs `steps` in a room where Bob builds `markdown` progressively and his build is held after
 * its first batch; then Bob's frames go, his build adopts the document, and `held` must stand.
 */
async function whileBobsBuildIsHeld(
  markdown: string,
  relay: Relay,
  steps: (room: Room) => Promise<string>,
  held: Held
): Promise<void> {
  const build = heldBuild();
  await withRoom(
    markdown,
    { bob: { betweenBatches: build.betweenBatches }, relay },
    async (room) => {
      await endOfTask();
      expect(room.bob.handle).toBeUndefined();
      const unitId = await steps(room);
      room.send(room.bob);
      await room.settle();
      build.release();
      await room.bob.bound;
      await room.settle();
      expectHeld(room, unitId, held);
    }
  );
}

describe("a deliberate delete holds through two stale replacements while the page's build is held", () => {
  for (const [name, first, second] of SECOND_REPLACEMENTS) {
    for (const relay of ["sender", "room"] as const) {
      for (const [what, remove, held] of AZB_REMOVALS) {
        test(`${name}, each in a task of its own: Bob's deleted ${what} stays deleted, through the ${relay} relay`, async () => {
          await whileBobsBuildIsHeld(
            LONG_AZB,
            relay,
            async (room) => {
              const unitId = textblockId(room.bob.view.state.doc, "azb");
              remove(room.bob.view, unitId);
              first(room, unitId);
              room.send(room.alice);
              await endOfTask();
              second(room, unitId);
              room.send(room.alice);
              await endOfTask();
              return unitId;
            },
            held
          );
        });
      }
      test(`${name}, each in a task of its own: Bob types q beside the z the carry has not deleted yet, through the ${relay} relay`, async () => {
        await whileBobsBuildIsHeld(
          LONG_AZB,
          relay,
          async (room) => {
            const { alice, bob } = room;
            const unitId = textblockId(bob.view.state.doc, "azb");
            deletesTheZ(bob.view, unitId);
            first(room, unitId);
            room.send(alice);
            await endOfTask();
            expect(textOf(elementById(bob.doc, unitId))).toBe("azb");
            caretAt(bob.view, positionIn(bob.view.state.doc, unitId, 1));
            typeText(bob.view, "q");
            expect(textOf(elementById(bob.doc, unitId))).toBe("aqzb");
            second(room, unitId);
            room.send(alice);
            await endOfTask();
            return unitId;
          },
          { text: "aqb" }
        );
      });
    }
  }
});

/** Bob deletes the a, then the y, then the z of the textblock reading `xyazw`, leaving `xw`. */
function deletesAYZ(view: EditorView, unitId: string): void {
  deletesAt(view, unitId, 2);
  deletesAt(view, unitId, 1);
  deletesAt(view, unitId, 1);
}

/**
 * Alice's outliner move of the item holding the unit one place up, as a cut and then a paste
 * before the item that stood above it, each a transaction of its own.
 */
function aliceMovesUpInTwo(): readonly Replace[] {
  let cut: { node: Node; destination: number } | undefined;
  return [
    (room, unitId) => {
      const { view } = room.alice;
      const { node, pos } = itemOf(view.state.doc, unitId);
      const above = view.state.doc.resolve(pos).nodeBefore;
      if (above === null) throw new Error("no item stands above the unit's");
      cut = { destination: pos - above.nodeSize, node };
      view.dispatch(view.state.tr.delete(pos, pos + node.nodeSize));
    },
    (room) => {
      if (cut === undefined) throw new Error("Alice cut nothing");
      const { view } = room.alice;
      view.dispatch(view.state.tr.insert(cut.destination, cut.node));
    },
  ];
}

describe("a deleted character whose logged neighbours both left the unit stays deleted", () => {
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    for (const order of ORDERS) {
      const which = order === "the typing first" ? "the deletes" : "Alice's writes";
      test(`in xyazw Bob deletes a, then y, then z, beside a stale Tab, ${which} first, through ${delivery}: xw`, async () => {
        await withRoom("- first\n- xyazw\n- last\n", { relay }, async (room) => {
          const unitId = await deleteBesideATab(room, deletesAYZ, "xyazw", delivery, order);
          expectHeld(room, unitId, { text: "xw" });
        });
      });
      test(`in xyazw Bob deletes a, then y, then z, beside a stale move of the item up as a cut and a paste, ${which} first, through ${delivery}: xw`, async () => {
        await withRoom("- A\n- B\n- xyazw\n", { relay }, async (room) => {
          const unitId = await deleteBesideATab(
            room,
            deletesAYZ,
            "xyazw",
            delivery,
            order,
            aliceMovesUpInTwo()
          );
          expectHeld(room, unitId, { text: "xw" });
          for (const page of room.pages) {
            const items = page.view.state.doc.child(0).children.map((item) => item.textContent);
            expect(items).toEqual(["A", "xw", "B"]);
          }
        });
      });
    }
  }
  const LONG_YZAZW = `- first\n- yzazw\n- last\n\n${PARAGRAPHS}\n`;
  for (const relay of ["sender", "room"] as const) {
    test(`in yzazw Bob deletes both z's, Alice's Tab arrives while his build is held, Bob deletes a beside the z's the carry has not deleted yet, then Alice's Shift-Tab arrives, through the ${relay} relay: yw`, async () => {
      await whileBobsBuildIsHeld(
        LONG_YZAZW,
        relay,
        async (room) => {
          const { alice, bob } = room;
          const unitId = textblockId(bob.view.state.doc, "yzazw");
          deletesAt(bob.view, unitId, 1);
          deletesAt(bob.view, unitId, 2);
          alicePresses("Tab")(room, unitId);
          room.send(alice);
          await endOfTask();
          expect(textOf(elementById(bob.doc, unitId))).toBe("yzazw");
          deletesAt(bob.view, unitId, 2);
          expect(textOf(elementById(bob.doc, unitId))).toBe("yzzw");
          alicePresses("Shift-Tab")(room, unitId);
          room.send(alice);
          await endOfTask();
          return unitId;
        },
        { text: "yw" }
      );
    });
  }
});

/** How Alice's or Carol's writes reach Bob: as their frames, as one merged frame, or on a reconnect. */
type Via = "separate frames" | "one merged frame" | "a reconnect";
const VIAS: readonly Via[] = ["separate frames", "one merged frame", "a reconnect"];

/** The delivery `deleteBesideATab` reads for `via` through `relay`. */
function deliveryOf(relay: Relay, via: Via): Delivery {
  if (via === "a reconnect") return "a reconnect";
  return relay === "sender" ? "the sender relay" : "the room relay";
}

/** Bob deletes the characters or inline nodes at `offsets` of the unit, in turn. */
function deletesInTurn(...offsets: readonly number[]) {
  return (view: EditorView, unitId: string): void => {
    for (const offset of offsets) deletesAt(view, unitId, offset);
  };
}

describe("a hard break Bob deletes comes back beside a stale replacement, as at main, while the character he deletes beside it stays deleted and Alice's typing stays", () => {
  /** Alice, unseen, Tabs the item and types c at its end. */
  const tabAndTypeC: Replace = (room, unitId) => {
    alicePresses("Tab")(room, unitId);
    caretAt(room.alice.view, positionIn(room.alice.view.state.doc, unitId));
    typeText(room.alice.view, "c");
  };
  /**
   * Bob's deletes in `ab<hard break>cd`, by offset in turn, what Bob then reads, and what every
   * surface reads at the end.
   */
  const SEQUENCES: readonly (readonly [string, readonly number[], string, string])[] = [
    ["c", [3], "ab<hardbreak>d", "ab<hardbreak>dc"],
    ["c, then the break, which merges the texts", [3, 2], "abd", "ab<hardbreak>dc"],
    ["the break, which merges the texts, then c", [2, 2], "abd", "ab<hardbreak>dc"],
    ["d, then the break, which merges the texts", [4, 2], "abc", "ab<hardbreak>cc"],
    ["b, then the break, which merges the texts", [1, 1], "acd", "a<hardbreak>cdc"],
  ];
  for (const [deletes, offsets, read, text] of SEQUENCES) {
    for (const relay of ["sender", "room"] as const) {
      for (const via of VIAS) {
        for (const order of ORDERS) {
          const which = order === "the typing first" ? "Bob's deletes" : "Alice's writes";
          test(`in ab<hard break>cd Bob deletes ${deletes}; Alice, stale, Tabs and types c at the end; ${which} first, through the ${relay} relay, ${via}: ${text}`, async () => {
            await withRoom("- first\n- ab\\\n  cd\n- last\n", { relay }, async (room) => {
              const remove = (view: EditorView, unitId: string): void => {
                deletesInTurn(...offsets)(view, unitId);
                expect(textOf(elementById(room.bob.doc, unitId))).toBe(read);
              };
              const unitId = await deleteBesideATab(
                room,
                remove,
                "ab\ncd",
                deliveryOf(relay, via),
                order,
                [tabAndTypeC],
                via === "one merged frame"
              );
              expectHeld(room, unitId, { text });
            });
          });
        }
      }
    }
  }
});

describe("the characters Bob deletes until a text beside an inline node is empty stay deleted beside a stale Tab", () => {
  const SEEDS: readonly (readonly [string, string, string, string])[] = [
    ["a hard break", "- first\n- ab\\\n  xyz\n- last\n", "ab\nxyz", "ab<hardbreak>"],
    ["an image", "- first\n- ab![i](https://example.com/i.png)xyz\n- last\n", "abxyz", "ab<image>"],
  ];
  for (const [node, markdown, unitText, text] of SEEDS) {
    for (const delivery of DELIVERIES) {
      const relay = delivery === "the sender relay" ? "sender" : "room";
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "the deletes" : "the Tab";
        test(`after ${node}, Bob deletes y, x and z of xyz, ${which} first, through ${delivery}: ${text}`, async () => {
          await withRoom(markdown, { relay }, async (room) => {
            const unitId = await deleteBesideATab(
              room,
              deletesInTurn(4, 3, 3),
              unitText,
              delivery,
              order
            );
            expectHeld(room, unitId, { text });
          });
        });
      }
    }
  }
});

describe("Bob's deleted character stays deleted where he then puts a hard break inside its word, and Alice's typing stays", () => {
  /** Bob deletes the x of `abcxd`, then puts a hard break after b, which writes c and d again. */
  const deletesXAndBreaks = (view: EditorView, unitId: string): void => {
    deletesAt(view, unitId, 3);
    caretAt(view, positionIn(view.state.doc, unitId, 2));
    view.dispatch(view.state.tr.replaceSelectionWith(view.state.schema.nodes.hardbreak.create()));
  };
  const aliceTypesX: Replace = (room, unitId) => {
    caretAt(room.alice.view, positionIn(room.alice.view.state.doc, unitId, 2));
    typeText(room.alice.view, "x");
  };
  const ALICES: readonly (readonly [string, readonly Replace[]])[] = [
    ["types x after b, then Tabs", [aliceTypesX, alicePresses("Tab")]],
    ["Tabs, then types x after b", [alicePresses("Tab"), aliceTypesX]],
  ];
  for (const [alices, writes] of ALICES) {
    for (const relay of ["sender", "room"] as const) {
      for (const via of VIAS) {
        for (const order of ORDERS) {
          const which = order === "the typing first" ? "Bob's edits" : "Alice's writes";
          // Bob's break is lost: the alignment matches his rewritten c and d to Alice's copies,
          // which she never saw (d-boundary's fourth case).
          test(`in abcxd Alice, stale, ${alices}; ${which} first, through the ${relay} relay, ${via}: abxcd`, async () => {
            await withRoom("- first\n- abcxd\n- last\n", { relay }, async (room) => {
              const unitId = await deleteBesideATab(
                room,
                deletesXAndBreaks,
                "abcxd",
                deliveryOf(relay, via),
                order,
                writes,
                via === "one merged frame"
              );
              expectHeld(room, unitId, { text: "abxcd" });
            });
          });
        }
      }
    }
  }
});

describe("a neighbour of Bob's deleted character that a later edit deletes or types over hands over its place", () => {
  /** Alice deletes the character at `index` of the unit in her stale view. */
  const aliceDeletesAt =
    (index: number): Replace =>
    (room, unitId) =>
      deletesAt(room.alice.view, unitId, index);
  for (const relay of ["sender", "room"] as const) {
    for (const via of VIAS) {
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "Bob's delete" : "Alice's writes";
        test(`in xyazw Bob deletes a; Alice, stale, deletes y and z, then Tabs; ${which} first, through the ${relay} relay, ${via}: xw`, async () => {
          await withRoom("- first\n- xyazw\n- last\n", { relay }, async (room) => {
            const unitId = await deleteBesideATab(
              room,
              deletesInTurn(2),
              "xyazw",
              deliveryOf(relay, via),
              order,
              [aliceDeletesAt(1), aliceDeletesAt(2), alicePresses("Tab")],
              via === "one merged frame"
            );
            expectHeld(room, unitId, { text: "xw" });
          });
        });
      }
    }
    for (const delivery of DELIVERIES) {
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "Bob's edits" : "Alice's Tab";
        test(`in xyazw Bob deletes a, then types q over y, beside a stale Tab, ${which} first, through ${delivery}: xqzw`, async () => {
          await withRoom(
            "- first\n- xyazw\n- last\n",
            { relay: delivery === "the sender relay" ? "sender" : "room" },
            async (room) => {
              const typesQOverY = (view: EditorView, unitId: string): void => {
                deletesAt(view, unitId, 2);
                const at = positionIn(view.state.doc, unitId, 1);
                view.dispatch(view.state.tr.insertText("q", at, at + 1));
              };
              const unitId = await deleteBesideATab(room, typesQOverY, "xyazw", delivery, order);
              expectHeld(room, unitId, { text: "xqzw" });
            }
          );
        });
      }
    }
  }
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    test(`in xyazw Bob deletes a, then y, then undoes the y, beside a stale Tab, through ${delivery}: the a comes back, as at main`, async () => {
      await withRoom("- first\n- xyazw\n- last\n", { relay, undo: "local" }, async (room) => {
        const undoesTheY = (view: EditorView, unitId: string): void => {
          deletesAt(view, unitId, 2);
          view.dispatch(closeHistory(view.state.tr));
          deletesAt(view, unitId, 1);
          expect(pressKey(view, "Mod-z").defaultPrevented).toBe(true);
          expect(textOf(elementById(room.bob.doc, unitId))).toBe("xyzw");
        };
        const unitId = await deleteBesideATab(
          room,
          undoesTheY,
          "xyazw",
          delivery,
          "the typing first"
        );
        expectHeld(room, unitId, { text: "xyazw" });
      });
    });
  }
});

/** Alice types `text` at `offset` of the unit in her stale view. */
const aliceTypes =
  (offset: number, text: string): Replace =>
  (room, unitId) => {
    const { view } = room.alice;
    caretAt(view, positionIn(view.state.doc, unitId, offset));
    typeText(view, text);
  };

/**
 * Alice, unseen, writes each of `alice` (a Tab by default) into the item reading `unitText`; Bob
 * deletes the character at `offset` and the room takes his delete; Carol, who saw it, edits with
 * `edit`; her writes, then Alice's as one frame, reach Bob as `via` says; the room then settles.
 */
async function carolEditsBesideATab(
  room: Room,
  unitText: string,
  offset: number,
  edit: (view: EditorView, unitId: string) => void,
  via: Via,
  alice: readonly Replace[] = [alicePresses("Tab")]
): Promise<string> {
  const { bob, carol } = room;
  if (carol === undefined) throw new Error("the room has no third page");
  const unitId = textblockId(bob.view.state.doc, unitText);
  for (const write of alice) write(room, unitId);
  deletesAt(bob.view, unitId, offset);
  room.send(bob);
  if (via === "a reconnect") room.disconnect(bob);
  edit(carol.view, unitId);
  if (via === "a reconnect") {
    room.sync();
    room.reconnect(bob);
  } else {
    room.send(carol, via === "one merged frame");
    room.send(room.alice, true);
  }
  await room.settle();
  return unitId;
}

describe("a neighbour of Bob's deleted character that another writer deletes, types over or writes again hands over its place", () => {
  /**
   * Each row: what Carol does, the seed, the unit's text, the offset of Bob's delete, Carol's
   * edit, what every surface reads for each way Carol's writes reach Bob (none for a way the row
   * leaves out), and Alice's writes.
   */
  const ROWS: readonly (readonly [
    string,
    string,
    string,
    number,
    (view: EditorView, unitId: string) => void,
    (via: Via) => string | undefined,
    (readonly Replace[])?,
  ])[] = [
    [
      "Carol deletes y and z",
      "- first\n- xyazw\n- last\n",
      "xyazw",
      2,
      deletesInTurn(1, 1),
      () => "xw",
    ],
    [
      "Carol types Q over y",
      "- first\n- xyazw\n- last\n",
      "xyazw",
      2,
      (view, unitId) => {
        const at = positionIn(view.state.doc, unitId, 1);
        view.dispatch(view.state.tr.insertText("Q", at, at + 1));
      },
      () => "xQzw",
    ],
    // The break's delete merges the texts and writes y, z and w again, which the pairing pairs.
    [
      "Carol deletes the break before y",
      "- first\n- x\\\n  yazw\n- last\n",
      "x\nyazw",
      3,
      deletesInTurn(1),
      () => "x<hardbreak>yzw",
    ],
    // In one frame of Carol's, the merge writes p again between x and q, and q goes: a's place
    // beside the copy of p is unknown, so its entry retires and a comes back, as at main, and the
    // a Alice typed after x stays. Placed after x, it would delete her a. A reconnect is left out:
    // Alice's writes then arrive in the same transaction, which the page plans from the
    // neighbours a had before it, and Carol's page carries the z her merge wrote again by an
    // alignment its client ids decide (the generated test's case c).
    [
      "Carol deletes the break before p, then q",
      "- first\n- x\\\n  pqaz\n- last\n",
      "x\npqaz",
      4,
      deletesInTurn(1, 2),
      (via) =>
        via === "a reconnect"
          ? undefined
          : via === "one merged frame"
            ? "xa<hardbreak>paz"
            : "xa<hardbreak>pz",
      [aliceTypes(1, "a"), alicePresses("Tab")],
    ],
  ];
  for (const [edit, markdown, unitText, offset, carols, read, alice] of ROWS) {
    for (const relay of ["sender", "room"] as const) {
      for (const via of VIAS) {
        const text = read(via);
        if (text === undefined) continue;
        test(`in ${unitText.replace("\n", "<hard break>")} Bob deletes the character at ${offset}; ${edit}; then Alice's stale writes arrive, through the ${relay} relay, ${via}: ${text}`, async () => {
          await withRoom(markdown, { carol: true, relay }, async (room) => {
            const unitId = await carolEditsBesideATab(room, unitText, offset, carols, via, alice);
            expectHeld(room, unitId, { text });
          });
        });
      }
    }
  }
});

/** Bob's edits, at offsets in turn: a number deletes, `break` inserts a hard break there. */
function bobEdits(...edits: readonly (number | readonly ["break", number])[]) {
  return (view: EditorView, unitId: string): void => {
    for (const edit of edits) {
      if (typeof edit === "number") {
        deletesAt(view, unitId, edit);
        continue;
      }
      const at = positionIn(view.state.doc, unitId, edit[1]);
      view.dispatch(view.state.tr.insert(at, view.state.schema.nodes.hardbreak.create()));
    }
  };
}

describe("a letter Bob deleted stays deleted where another writer types at its place in a frame of its own", () => {
  const ROWS: readonly (readonly [
    string,
    string,
    (view: EditorView, unitId: string) => void,
    Replace,
    string,
  ])[] = [
    // Alice's Z names Bob's deleted j as the item to its right, so it stands before it.
    [
      "Bob deletes j; Alice types Z between h and j",
      "bcdfghj",
      bobEdits(6),
      aliceTypes(6, "Z"),
      "bcdfghZ",
    ],
    // Her Z names the deleted b and c as the items to its left and right.
    [
      "Bob deletes b, f, then c; Alice types Z between b and c",
      "bcdf",
      bobEdits(0, 2, 0),
      aliceTypes(1, "Z"),
      "Zd",
    ],
    // Bob's break writes d and f again after it, while Alice's Z, between the old d and f,
    // stands before the break in Bob's document.
    [
      "Bob puts a hard break after c and deletes d; Alice types Z between d and f",
      "bcdf",
      bobEdits(["break", 2], 3),
      aliceTypes(3, "Z"),
      "bcZf",
    ],
  ];
  for (const [edits, unitText, remove, typing, text] of ROWS) {
    for (const relay of ["sender", "room"] as const) {
      for (const order of ORDERS) {
        const which = order === "the typing first" ? "Bob's edits" : "Alice's writes";
        test(`in ${unitText} ${edits}, then Tabs; ${which} first, through the ${relay} relay, separate frames: ${text}`, async () => {
          await withRoom(`- first\n- ${unitText}\n- last\n`, { relay }, async (room) => {
            const unitId = await deleteBesideATab(
              room,
              remove,
              unitText,
              deliveryOf(relay, "separate frames"),
              order,
              [typing, alicePresses("Tab")]
            );
            expectHeld(room, unitId, { text });
          });
        });
      }
    }
  }
  // Carol, who has not seen Bob's delete, types Z before his deleted j, and Alice, who has her Z
  // but not Bob's delete, Tabs. Carol's Z, matched in Alice's copy, names j as the item to its
  // right, so j's place is after it.
  for (const relay of ["sender", "room"] as const) {
    test(`in bcdfghj Bob deletes j; Carol, who has not seen it, types Z between h and j; Alice, who has her Z, Tabs, through the ${relay} relay: bcdfghZ`, async () => {
      await withRoom("- first\n- bcdfghj\n- last\n", { carol: true, relay }, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no third page");
        const unitId = textblockId(bob.view.state.doc, "bcdfghj");
        deletesAt(bob.view, unitId, 6);
        caretAt(carol.view, positionIn(carol.view.state.doc, unitId, 6));
        typeText(carol.view, "Z");
        room.send(carol);
        alicePresses("Tab")(room, unitId);
        room.send(alice);
        room.send(bob);
        await room.settle();
        expectHeld(room, unitId, { text: "bcdfghZ" });
      });
    });
  }
});

describe("a hard break Bob deletes and another he inserts are told apart by nothing", () => {
  const ROWS: readonly (readonly [
    string,
    string,
    string,
    (view: EditorView, unitId: string) => void,
    readonly Replace[],
    string,
  ])[] = [
    // The alignment matches Bob's new break, at the start, to Alice's copy of the one he deleted
    // after b, so it reads Bob's deleted b as standing after the break, and b comes back.
    [
      "in b<hard break>cdf Bob deletes the break, then b, then puts a break at the start; Alice, stale, Tabs",
      "- first\n- b\\\n  cdf\n",
      "b\ncdf",
      bobEdits(1, 0, ["break", 0]),
      [alicePresses("Tab")],
      "b<hardbreak>cdf",
    ],
    // Bob's break after b writes c and d again with his ids, and Alice's copy holds the c after b
    // and before her copy of the deleted break: the alignment cannot match Bob's c to it, so his
    // c is carried and c reads twice.
    [
      "in bc<hard break>d Bob deletes the break, puts one after b, then deletes d, then b; Alice, stale, types Z at the start and Tabs",
      "- first\n- bc\\\n  d\n",
      "bc\nd",
      bobEdits(2, ["break", 1], 3, 0),
      [aliceTypes(0, "Z"), alicePresses("Tab")],
      "Zc<hardbreak>c",
    ],
  ];
  for (const [steps, markdown, unitText, remove, writes, text] of ROWS) {
    for (const relay of ["sender", "room"] as const) {
      for (const via of VIAS) {
        for (const order of ORDERS) {
          const which = order === "the typing first" ? "Bob's edits" : "Alice's writes";
          test(`${steps}; ${which} first, through the ${relay} relay, ${via}: ${text}`, async () => {
            await withRoom(markdown, { relay }, async (room) => {
              const unitId = await deleteBesideATab(
                room,
                remove,
                unitText,
                deliveryOf(relay, via),
                order,
                writes,
                via === "one merged frame"
              );
              expectHeld(room, unitId, { text });
            });
          });
        }
      }
    }
  }
});

/**
 * Picks from a seed (mulberry32): `pick(n)` answers a whole number below `n`, the same for one
 * seed on every run, so a failure reproduces from its seed.
 */
function seeded(seed: number): (n: number) => number {
  let state = seed >>> 0;
  return (n) => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return Math.floor((((t ^ (t >>> 14)) >>> 0) / 4_294_967_296) * n);
  };
}

describe("generated: Bob deletes letters and inserts or deletes hard breaks beside a stale Tab", () => {
  const LETTERS = "bcdfghjkmnp";
  // The oracle, on every page and the server: Alice's Z reads once; a letter Bob kept reads once,
  // in its order; and a letter Bob deleted reads nowhere while his log holds its entry. The stated
  // cases, one by one:
  // (a) A letter whose entry retired reads at most once: its neighbour handed over past a
  //     character the same transaction wrote again (`DeliberateDeleteLog.handOver`).
  // (b) Where Bob deletes a hard break and inserts another, a letter he deleted reads at most
  //     once: the alignment can match his new break to Alice's copy of the deleted one, which
  //     ProseMirror and y-prosemirror tell apart from no other, so the place it reads for the
  //     letters he deleted lies on their other side (d-boundary's fourth case).
  // (c) Where Bob inserts or deletes a hard break inside a text, y-prosemirror writes the text
  //     after it again with his ids; a letter of it that the alignment cannot match to Alice's copy
  //     is carried and reads at most twice, and the order is not read.
  // Hard breaks are left out: a deleted one comes back, as at main, and one Bob inserted is lost
  // in the fourth case.
  for (let run = 1; run <= 150; run++) {
    test(`seed ${run}`, async () => {
      const pick = seeded(run);
      const word = LETTERS.slice(0, 3 + pick(6));
      const split = pick(2) === 0 ? 0 : 1 + pick(word.length - 1);
      const left = word.slice(0, split);
      const right = word.slice(split);
      const markdown = `- first\n- ${split === 0 ? word : `${left}\\\n  ${right}`}\n`;
      const relay = pick(2) === 0 ? "sender" : "room";
      const via = VIAS[pick(VIAS.length)];
      const order = ORDERS[pick(ORDERS.length)];
      const typed = pick(2) === 0;
      const zAt = pick(word.length + (split > 0 ? 2 : 1));
      const tokens: string[] = [...word];
      if (split > 0) tokens.splice(split, 0, "original break");
      const edits: (readonly ["delete" | "break", number, string])[] = [];
      for (let count = 1 + pick(5); count > 0; count--) {
        if (tokens.length > 0 && pick(3) < 2) {
          const at = pick(tokens.length);
          const [token] = tokens.splice(at, 1);
          edits.push(["delete", at, token ?? ""]);
        } else {
          const at = pick(tokens.length + 1);
          tokens.splice(at, 0, "break");
          edits.push(["break", at, "break"]);
        }
      }
      const deleted = new Set(edits.flatMap(([, , token]) => (token.length === 1 ? [token] : [])));
      const breaks = edits.filter(([edit, , token]) => edit === "break" || token.endsWith("break"));
      const swapped =
        breaks.some(([edit]) => edit === "delete") && breaks.some(([edit]) => edit === "break");
      await withRoom(markdown, { relay }, async (room) => {
        let held = new Set<string>();
        const bobEdits = (view: EditorView, unitId: string): void => {
          for (const [edit, at] of edits) {
            const position = positionIn(view.state.doc, unitId, at);
            const { schema, tr } = view.state;
            if (edit === "break")
              view.dispatch(tr.insert(position, schema.nodes.hardbreak.create()));
            else view.dispatch(tr.delete(position, position + 1));
          }
          const log = structuralCarryOf(view)?.log;
          held = new Set(log?.characters(unitId).map(({ content }) => content));
        };
        const aliceTypesZ: Replace = (writing, unitId) => {
          const { view } = writing.alice;
          caretAt(view, positionIn(view.state.doc, unitId, zAt));
          typeText(view, "Z");
        };
        const unitId = await deleteBesideATab(
          room,
          bobEdits,
          split === 0 ? word : `${left}\n${right}`,
          deliveryOf(relay, via),
          order,
          typed ? [aliceTypesZ, alicePresses("Tab")] : [alicePresses("Tab")],
          via === "one merged frame"
        );
        expectConverged(room);
        for (const doc of [...room.pages.map((page) => page.doc), room.server]) {
          const letters = [...textOf(elementById(doc, unitId)).replaceAll("<hardbreak>", "")];
          const count = (letter: string) => letters.filter((each) => each === letter).length;
          for (const letter of word) {
            if (!deleted.has(letter)) {
              expect(count(letter)).toBeGreaterThanOrEqual(1);
              expect(count(letter)).toBeLessThanOrEqual(breaks.length > 0 ? 2 : 1);
            } else if (held.has(letter) && !swapped) {
              expect([letter, count(letter)]).toEqual([letter, 0]);
            } else expect(count(letter)).toBeLessThanOrEqual(1);
          }
          if (typed) expect(count("Z")).toBe(1);
          if (breaks.length > 0) continue;
          const order = letters.filter((letter) => letter !== "Z");
          expect(order).toEqual([...word].filter((letter) => order.includes(letter)));
        }
      });
    });
  }
});

// ---------------------------------------------------------------------------------------------
// The classes the listener reads.

/** A local transaction of a page's document that changed it, with the classes its meta names. */
interface Written {
  readonly carry: ItemRange[] | undefined;
  readonly promotion: readonly PromotionRange[] | undefined;
  readonly yielded: unknown;
  readonly inserted: number;
  readonly deleted: ItemRange[];
}

/** Records each local transaction of `doc` that changes it, as the listener reads its meta. */
function recordWrites(doc: Y.Doc): Written[] {
  const writes: Written[] = [];
  doc.on("afterTransaction", (transaction: Y.Transaction) => {
    if (!transaction.local) return;
    const client = doc.clientID;
    const inserted =
      (transaction.afterState.get(client) ?? 0) - (transaction.beforeState.get(client) ?? 0);
    const deleted: ItemRange[] = [];
    for (const [owner, ranges] of transaction.deleteSet.clients) {
      for (const { clock, len } of ranges)
        deleted.push({ id: { client: owner, clock }, length: len });
    }
    if (inserted === 0 && deleted.length === 0) return;
    writes.push({
      carry: transaction.meta.get(STRUCTURAL_CARRY_META),
      deleted,
      inserted,
      promotion: transaction.meta.get(PROMOTION_META),
      yielded: transaction.meta.get(PROMOTION_YIELD_META),
    });
  });
  return writes;
}

function classOf(write: Written): string {
  const classes = [
    write.carry === undefined ? "" : "carry",
    write.promotion === undefined ? "" : "promotion",
    write.yielded === undefined ? "" : "promotion yield",
  ].filter((name) => name !== "");
  return classes.length === 0 ? "ordinary" : classes.join(" + ");
}

/** The ids of the text `client` wrote into `doc`'s first header cell, live now. */
function headerTextIds(doc: Y.Doc, client: number): string[] {
  const table = doc
    .getXmlFragment("prosemirror")
    .toArray()
    .find((child) => child instanceof Y.XmlElement && child.nodeName === "table") as Y.XmlElement;
  const header = table.get(0) as Y.XmlElement;
  const ids: string[] = [];
  const visit = (type: Y.XmlElement | Y.XmlText): void => {
    if (type instanceof Y.XmlText) {
      for (let item = type._start; item !== null; item = item.right) {
        if (item.deleted || !(item.content instanceof Y.ContentString)) continue;
        if (item.id.client !== client) continue;
        for (let offset = 0; offset < item.length; offset += 1) {
          ids.push(`${client}:${item.id.clock + offset}`);
        }
      }
      return;
    }
    for (const child of type.toArray()) {
      if (child instanceof Y.XmlElement || child instanceof Y.XmlText) visit(child);
    }
  };
  visit(header);
  return ids;
}

function runIds(runs: readonly PromotionRun[]): string[] {
  return runs.flatMap(({ characters, start }) =>
    Array.from({ length: characters.length }, (_, k) => `${start.client}:${start.clock + k}`)
  );
}

describe("the listener classifies each local transaction", () => {
  test("several remote frames queue one carry dispatch", async () => {
    await withRoom(
      "- first\n- alpha\n\nGap\n\n- second\n- bravo",
      { relay: "room" },
      async (room) => {
        const { bob } = room;
        const units = ["alpha", "bravo"].map((text) => textblockId(bob.view.state.doc, text));
        const writes = recordWrites(bob.doc);
        for (const id of units) typesKept(bob.view, id);
        const before = units.map((id) => readUnit(bob.doc, id));
        for (const id of units) alicePresses("Tab")(room, id);
        writes.length = 0;
        room.send(room.alice);
        expect(writes).toEqual([]);
        await Promise.resolve();
        expect(writes.map(classOf)).toEqual(["carry"]);
        await room.settle();
        expectConverged(room);
        for (const doc of [room.alice.doc, bob.doc, room.server]) {
          expect(units.map((id) => readUnit(doc, id))).toEqual(before);
        }
      }
    );
  });

  for (const building of [false, true]) {
    for (const delivery of DELIVERIES) {
      const relay = delivery === "the sender relay" ? "sender" : "room";
      const writer = `${building ? "the progressive writer" : "the binding"}, through ${delivery}`;

      /** A room whose Bob writes through `writer`: the build held after its first batch. */
      async function inRoom(
        markdown: string,
        run: (room: Room, release: () => Promise<void>) => Promise<void>
      ): Promise<void> {
        const { promise, resolve } = Promise.withResolvers<void>();
        await withRoom(
          markdown,
          {
            bob: building
              ? {
                  betweenBatches: async (batchesDone) => {
                    if (batchesDone === 1) await promise;
                  },
                }
              : {},
            relay,
          },
          async (room) => {
            if (building) await endOfTask();
            expect(room.bob.handle === undefined).toBe(building);
            if (delivery === "a reconnect") room.disconnect(room.bob);
            try {
              await run(room, async () => {
                resolve();
                await room.bob.bound;
              });
            } finally {
              resolve();
              await room.bob.bound;
            }
          }
        );
      }

      const padded = (markdown: string) => (building ? `${markdown}\n\n${PARAGRAPHS}\n` : markdown);

      test(`a carry, then an ordinary edit, through ${writer}: the carry's writes read their class, deferred to the microtask`, async () => {
        await inRoom(padded(AZB_LIST), async (room, release) => {
          const { alice, bob } = room;
          const writes = recordWrites(bob.doc);
          const unitId = textblockId(bob.view.state.doc, "azb");
          const otherId = textblockId(bob.view.state.doc, "first");
          // A text carry and a compensating delete in one plan.
          deletesTheZ(bob.view, unitId);
          caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
          typeText(bob.view, "K");
          expect(writes.map(classOf)).toEqual(["ordinary", "ordinary"]);
          writes.length = 0;
          caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
          expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
          room.send(alice);
          if (delivery === "a reconnect") room.reconnect(bob);
          // The plan waits for the microtask: nothing is written inside the remote transaction.
          expect(writes).toEqual([]);
          await Promise.resolve();
          // The inserts went in at once; the delete waits for the adoption during the build.
          expect(writes.map(classOf)).toEqual(building ? ["carry"] : ["carry", "carry"]);
          if (building) {
            await release();
            expect(writes.map(classOf)).toEqual(["carry", "carry"]);
          }
          const deletes = writes.find((write) => write.inserted === 0);
          const inserts = writes.find((write) => write.inserted > 0);
          expect(deletes?.carry).toEqual(deletes?.deleted);
          expect(deletes?.carry).toHaveLength(1);
          expect(inserts?.carry).toEqual([]);
          writes.length = 0;
          // An ordinary edit right after a carry reads no class.
          caretAt(bob.view, positionIn(bob.view.state.doc, otherId));
          typeText(bob.view, "X");
          expect(writes.map(classOf)).toEqual(["ordinary"]);
          await room.settle();
          expectConverged(room);
          expect(textOf(elementById(alice.doc, unitId))).toBe("abK");
        });
      });

      test(`the one-shot marker is cleared without a write or after a throw, through ${writer}`, async () => {
        await inRoom(padded(AZB_LIST), async (room) => {
          const { bob } = room;
          const carry = structuralCarryOf(bob.view);
          if (carry === undefined) throw new Error("the editor installed no structural carry");
          const writes = recordWrites(bob.doc);
          const unitId = textblockId(bob.view.state.doc, "azb");
          carry.marker.mark("carry", () => {});
          caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
          typeText(bob.view, "X");
          const failure = new Error("dispatch refused");
          expect(() =>
            carry.marker.mark("promotion", () => {
              throw failure;
            })
          ).toThrow(failure);
          typeText(bob.view, "Y");
          expect(writes.map(classOf)).toEqual(["ordinary", "ordinary"]);
        });
      });

      test(`a carry excludes only its item ids in an outer transaction, through ${writer}`, async () => {
        await inRoom(padded(AZB_LIST), async ({ bob }) => {
          const carry = structuralCarryOf(bob.view);
          if (carry === undefined) throw new Error("the editor installed no structural carry");
          const unitId = textblockId(bob.view.state.doc, "azb");
          const otherId = textblockId(bob.view.state.doc, "last");
          const writes = recordWrites(bob.doc);
          bob.doc.transact((transaction) => {
            carry.marker.mark("carry", () => {
              const at = positionIn(bob.view.state.doc, unitId, 1);
              bob.view.dispatch(
                bob.view.state.tr.delete(at, at + 1).setMeta(STRUCTURAL_CARRY_TR_META, true)
              );
            });
            expect(transaction.meta.has(STRUCTURAL_CARRY_META)).toBe(true);
            const at = positionIn(bob.view.state.doc, otherId, 1);
            bob.view.dispatch(bob.view.state.tr.delete(at, at + 1));
          });
          expect(writes.map(classOf)).toEqual(["carry"]);
          expect(writes[0].carry).toHaveLength(1);
          expect(writes[0].deleted).toHaveLength(2);
          expect(carry.log.characters(unitId)).toEqual([]);
          expect(carry.log.characters(otherId).map(({ content }) => content)).toEqual(["a"]);
        });
      });

      test(`a promotion and a promotion yield, through ${writer}`, async () => {
        await inRoom(padded(TABLE), async (room, release) => {
          const { alice, bob } = room;
          const writes = recordWrites(bob.doc);
          const client = bob.doc.clientID;
          const from = Y.getState(bob.doc.store, client);
          placeInCell(bob.view, 0, 0);
          expect(
            runTableTransaction(
              bob.view,
              tableItemTransaction(tableContext(bob.view), bob.view.state, "delete-row")
            )
          ).toBe(true);
          const promotions = writes.filter((write) => write.promotion !== undefined);
          expect(promotions.map(classOf)).toEqual(["promotion"]);
          expect(promotions[0].promotion).toEqual([
            {
              client,
              from,
              to: Y.getState(bob.doc.store, client),
            },
          ]);
          expect(structuralCarryOf(bob.view)?.promotions.size).toBe(1);
          writes.length = 0;
          // Alice promotes unseen: the higher client's run is yielded on Bob's page.
          alicePromotes(room);
          room.send(alice);
          if (delivery === "a reconnect") room.reconnect(bob);
          room.send(bob);
          if (building) {
            expect(writes.map(classOf)).toEqual([]);
            await release();
          }
          expect(writes.map(classOf)).toEqual(["promotion yield"]);
          await room.settle();
          expectConverged(room);
        });
      });

      test(`a carry and a promotion inside an open Yjs transaction, through ${writer}`, async () => {
        await inRoom(padded(LIST_AND_TABLE), async (room) => {
          const { alice, bob } = room;
          const writes = recordWrites(bob.doc);
          const carry = structuralCarryOf(bob.view);
          if (carry === undefined) throw new Error("the editor installed no structural carry");
          const unitId = textblockId(bob.view.state.doc, "azb");
          const lastId = textblockId(bob.view.state.doc, "last");
          caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
          typeText(bob.view, "K");
          caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
          expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
          room.send(alice);
          if (delivery === "a reconnect") room.reconnect(bob);
          writes.length = 0;
          // The carry and a deliberate delete of another character, in one outer transaction.
          bob.doc.transact(() => {
            carry.flush();
            const at = positionIn(bob.view.state.doc, lastId, 1);
            bob.view.dispatch(bob.view.state.tr.delete(at, at + 1));
          });
          expect(writes.map(classOf)).toEqual(["carry"]);
          expect(writes[0].carry).toEqual([]);
          // The log takes the ordinary delete the carry's transaction holds.
          expect(carry.log.characters(lastId).map(({ content }) => content)).toEqual(["a"]);
          writes.length = 0;
          // A promotion and another header insert, in one outer transaction.
          const client = bob.doc.clientID;
          const from = Y.getState(bob.doc.store, client);
          let to = 0;
          bob.doc.transact(() => {
            placeInCell(bob.view, 0, 0);
            expect(runTableAction(bob.view, tableContext(bob.view), "delete-row")).toBe(true);
            to = Y.getState(bob.doc.store, client);
            placeInCell(bob.view, 0, 1);
            typeText(bob.view, "Z");
          });
          expect(writes.map(classOf)).toEqual(["promotion"]);
          const [range] = writes[0].promotion ?? [];
          expect(range).toEqual({ client, from, to });
          const typed = headerTextIds(bob.doc, client).filter(
            (id) => Number(id.split(":")[1]) >= to
          );
          expect(typed).toHaveLength(1);
          const runs = runIds(readPromotionRuns(bob.doc, range));
          expect(runs.length).toBeGreaterThan(0);
          for (const id of typed) expect(runs).not.toContain(id);
          expect(carry.promotions.size).toBe(1);
        });
      });
    }
  }

  for (const undo of ["shared", "local"] as const) {
    for (const delivery of DELIVERIES) {
      const relay = delivery === "the sender relay" ? "sender" : "room";
      test(`a native Undo and Redo, ${undo}: no class, and the restore retires the log entry, through ${delivery}`, async () => {
        await withRoom(AZB_LIST, { relay, undo }, async (room) => {
          const { bob } = room;
          const writes = recordWrites(bob.doc);
          const log = structuralCarryOf(bob.view)?.log;
          if (log === undefined) throw new Error("the editor installed no structural carry");
          const unitId = textblockId(bob.view.state.doc, "azb");
          if (delivery === "a reconnect") room.disconnect(bob);
          deletesTheZ(bob.view, unitId);
          expect(log.characters(unitId)).toHaveLength(1);
          expect(pressKey(bob.view, "Mod-z").defaultPrevented).toBe(true);
          expect(textOf(elementById(bob.doc, unitId))).toBe("azb");
          expect(log.characters(unitId)).toHaveLength(0);
          expect(pressKey(bob.view, "Mod-Shift-z").defaultPrevented).toBe(true);
          expect(textOf(elementById(bob.doc, unitId))).toBe("ab");
          expect(log.characters(unitId)).toHaveLength(1);
          expect(writes.map(classOf)).toEqual(["ordinary", "ordinary", "ordinary"]);
          room.sync();
          if (delivery === "a reconnect") room.reconnect(bob);
          await room.settle();
          expectConverged(room);
        });
      });
    }
  }
});

describe("the carry deletes by item id", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`the copy's z of a logged delete, and another writer's typed z in the same merged frame, through the ${relay} relay and reconnect`, async () => {
      await withRoom(AZB_LIST, { carol: true, relay }, async (room) => {
        const { alice, bob, carol } = room;
        if (carol === undefined) throw new Error("the room has no third page");
        const writes = recordWrites(bob.doc);
        const unitId = textblockId(bob.view.state.doc, "azb");
        room.disconnect(bob);
        deletesTheZ(bob.view, unitId);
        alicePresses("Tab")(room, unitId);
        room.sync();
        // Carol, who saw the Tab and not Bob's delete, types a z right after the copy's z.
        caretAt(carol.view, positionIn(carol.view.state.doc, unitId, 2));
        typeText(carol.view, "z");
        room.sync();
        const copy = elementById(alice.doc, unitId);
        const zs = (copy.get(0) as Y.XmlText).toDelta() as { insert: string }[];
        expect(zs.map(({ insert }) => insert).join("")).toBe("azzb");
        const copyZ = charId(alice.doc, unitId, alice.doc.clientID, "z");
        const typedZ = charId(alice.doc, unitId, carol.doc.clientID, "z");
        writes.length = 0;
        // Bob's reconnect brings the Tab and Carol's z in one SyncStep2.
        room.reconnect(bob);
        await room.settle();
        const carried = writes.filter((write) => write.carry !== undefined && write.inserted === 0);
        expect(carried).toHaveLength(1);
        expect(carried[0].carry).toEqual([{ id: copyZ, length: 1 }]);
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unitId))).toBe("azb");
          expect(charId(doc, unitId, carol.doc.clientID, "z")).toEqual(typedZ);
        }
      });
    });
  }
});

/** The id of the live character `text` that `client` wrote in the textblock with `blockId`. */
function charId(doc: Y.Doc, blockId: string, client: number, text: string) {
  const element = elementById(doc, blockId);
  for (const child of element.toArray()) {
    if (!(child instanceof Y.XmlText)) continue;
    for (let item = child._start; item !== null; item = item.right) {
      if (item.deleted || item.id.client !== client) continue;
      if (!(item.content instanceof Y.ContentString)) continue;
      const at = item.content.str.indexOf(text);
      if (at >= 0) return { client, clock: item.id.clock + at };
    }
  }
  throw new Error(`no live ${text} of ${client} in ${blockId}`);
}

/** The id of each live `character` in the textblock with `blockId`, in document order. */
function liveCharacterIds(doc: Y.Doc, blockId: string, character: string) {
  const ids: { client: number; clock: number }[] = [];
  for (const child of elementById(doc, blockId).toArray()) {
    if (!(child instanceof Y.XmlText)) continue;
    for (let item = child._start; item !== null; item = item.right) {
      if (item.deleted || !(item.content instanceof Y.ContentString)) continue;
      let clock = item.id.clock;
      for (const each of item.content.str) {
        if (each === character) ids.push({ client: item.id.client, clock });
        clock += each.length;
      }
    }
  }
  return ids;
}

describe("the promoter's Undo of its header delete leaves the carried text in the header row", () => {
  for (const delivery of DELIVERIES) {
    const relay = delivery === "the sender relay" ? "sender" : "room";
    test(`through ${delivery}`, async () => {
      await withRoom(TABLE, { relay, undo: "shared" }, async (room) => {
        const { alice, bob } = room;
        const unitId = textblockId(bob.view.state.doc, "A1");
        if (delivery === "a reconnect") room.disconnect(bob);
        typesKept(bob.view, unitId);
        alicePromotes(room);
        room.sync();
        if (delivery === "a reconnect") room.reconnect(bob);
        await room.settle();
        expect(textOf(elementById(alice.doc, unitId))).toBe("AKEPT1");
        expect(pressKey(alice.view, "Mod-z").defaultPrevented).toBe(true);
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          const table = doc
            .getXmlFragment("prosemirror")
            .toArray()
            .find(
              (child): child is Y.XmlElement =>
                child instanceof Y.XmlElement && child.nodeName === "table"
            );
          if (table === undefined) throw new Error("the document holds no table");
          const rows = table.toArray().map((row) => {
            if (!(row instanceof Y.XmlElement)) throw new Error("the table holds a text");
            return [
              row.nodeName,
              row.toArray().map((cell) => contentOf((cell as Y.XmlElement).get(0) as Y.XmlElement)),
            ];
          });
          // The Undo takes back Alice's own items, the promoted row's text with the strong format
          // items around it, and restores the header she deleted: Bob's KEPT stays in it, his
          // authorship mark on it and no strong.
          expect(rows).toEqual([
            [
              "table_header_row",
              [
                [
                  { marks: {}, text: "H" },
                  { marks: AUTHORED, text: "KEPT" },
                  { marks: {}, text: "1" },
                ],
                [{ marks: {}, text: "H2" }],
              ],
            ],
            ["table_row", [[{ marks: STRONG, text: "A1" }], [{ marks: {}, text: "A2" }]]],
            ["table_row", [[{ marks: {}, text: "B1" }], [{ marks: {}, text: "B2" }]]],
          ]);
        }
      });
    });
  }
});

describe("typing restored after a reload into a replaced element is not carried", () => {
  for (const relay of ["sender", "room"] as const) {
    test(`the restored rows of the earlier client land in the deleted item, through the ${relay} relay and reload`, async () => {
      await withRoom(TAB_LIST, { relay }, async (room) => {
        const { bob } = room;
        const unitId = textblockId(bob.view.state.doc, "KTARGET");
        room.disconnect(bob);
        const typed: Uint8Array[] = [];
        const keep = (update: Uint8Array) => {
          typed.push(update);
        };
        bob.doc.on("update", keep);
        typesKept(bob.view, unitId);
        bob.doc.off("update", keep);
        const earlier = bob.doc.clientID;
        alicePresses("Tab")(room, unitId);
        room.sync();
        // The page reloads with a new client and syncs; then it restores the earlier page's rows.
        await room.reload(bob);
        expect(bob.doc.clientID).not.toBe(earlier);
        Y.applyUpdate(bob.doc, Y.mergeUpdates(typed), "restore");
        expect(structuralCarryOf(bob.view)?.ownClients.has(earlier)).toBe(false);
        await room.settle();
        expectConverged(room);
        for (const doc of [room.alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unitId))).toBe("KTARGET");
        }
      });
    });
  }
});

describe("the report of a compensating delete", () => {
  /** A reporter whose monitoring is on or off, recording each call. */
  function spyReporter(tracking: boolean) {
    const enabled = mock(() => tracking);
    const report = mock<DeliberateDeleteReporter["report"]>((..._report) => {});
    return { enabled, report, reporter: { enabled, report } satisfies DeliberateDeleteReporter };
  }

  for (const delivery of DELIVERIES) {
    async function withReporter(
      reporter: DeliberateDeleteReporter | undefined,
      markdown: string,
      run: (room: Room) => Promise<void>
    ): Promise<void> {
      await withRoom(
        markdown,
        { bob: { reporter }, relay: delivery === "the sender relay" ? "sender" : "room" },
        run
      );
    }

    test(`tracking on: a fresh character and a paste each report their case alone, through ${delivery}`, async () => {
      const spy = spyReporter(true);
      await withReporter(spy.reporter, AZB_LIST, async (room) => {
        await deleteBesideATab(room, deletesTheZ, "azb", delivery, "the typing first");
        expect(spy.report.mock.calls).toEqual([["fresh-character"]]);
      });
      const paste = spyReporter(true);
      await withReporter(paste.reporter, AZB_LIST, async (room) => {
        await deleteBesideATab(room, deletesTheItem, "azb", delivery, "the typing first");
        expect(paste.report.mock.calls).toEqual([["paste"]]);
      });
    });

    test(`tracking off: the reporter is asked, and nothing is reported, through ${delivery}`, async () => {
      const spy = spyReporter(false);
      await withReporter(spy.reporter, AZB_LIST, async (room) => {
        const unitId = await deleteBesideATab(
          room,
          deletesTheZ,
          "azb",
          delivery,
          "the typing first"
        );
        expect(textOf(elementById(room.bob.doc, unitId))).toBe("ab");
        expect(spy.enabled).toHaveBeenCalledTimes(1);
        expect(spy.report).not.toHaveBeenCalled();
      });
    });

    test(`no reporter: the delete is made and nothing is reported, through ${delivery}`, async () => {
      await withReporter(undefined, AZB_LIST, async (room) => {
        const unitId = await deleteBesideATab(
          room,
          deletesTheItem,
          "azb",
          delivery,
          "the typing first"
        );
        expectConverged(room);
        expect(findElement(room.bob.doc, unitId)).toBeUndefined();
      });
    });

    test(`a carry that deletes nothing through the log, and a deliberate local delete, report nothing, through ${delivery}`, async () => {
      const spy = spyReporter(true);
      await withReporter(spy.reporter, TAB_LIST, async (room) => {
        await carryATab(room, delivery);
        const unitId = textblockId(room.bob.view.state.doc, "KLAST");
        const at = positionIn(room.bob.view.state.doc, unitId, 1);
        room.bob.view.dispatch(room.bob.view.state.tr.delete(at, at + 1));
        await room.settle();
        expectConverged(room);
        expect(spy.enabled).not.toHaveBeenCalled();
        expect(spy.report).not.toHaveBeenCalled();
      });
    });
  }
});

describe("an element above the alignment's size bound keeps the page's typed text: the band aligns it, or the fallback once the band's cells run out", () => {
  /** A reporter whose monitoring is on, recording each call. */
  function spyReporter() {
    const enabled = mock(() => true);
    const report = mock<DeliberateDeleteReporter["report"]>((..._report) => {});
    return { enabled, report, reporter: { enabled, report } satisfies DeliberateDeleteReporter };
  }

  /**
   * Runs `deliver` with `console.warn` silenced, expects it to raise no error, and answers the
   * lines it wrote.
   */
  function warned(deliver: () => void): string[] {
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    try {
      expect(deliver).not.toThrow();
      return warn.mock.calls.map(([line]) => String(line));
    } finally {
      warn.mockRestore();
    }
  }

  /**
   * The lines the page warns for elements that take the fallback, each `[element, target]`
   * characters long, and no other: a transaction whose reading failed warns a line of its own.
   */
  function fallbackLines(...fallbacks: (readonly [number, number])[]) {
    return fallbacks.map(([element, target]) =>
      expect.stringContaining(
        `structural carry: matched no character of an element of ${element} characters with its target's ${target}:`
      )
    );
  }

  /** Types `text` into the textblock with `unitId` at content `offset`, its end by default. */
  function types(view: EditorView, unitId: string, text: string, offset?: number): void {
    caretAt(view, positionIn(view.state.doc, unitId, offset));
    typeText(view, text);
  }

  /** Deletes the character at content `offset` of the textblock with `unitId`. */
  function deletes(view: EditorView, unitId: string, offset: number): void {
    const at = positionIn(view.state.doc, unitId, offset);
    view.dispatch(view.state.tr.delete(at, at + 1));
  }

  /** Writes `text` over content offsets `from` to `to` of the textblock with `unitId`. */
  function writesOver(view: EditorView, unitId: string, text: string, from: number, to: number) {
    const { doc } = view.state;
    view.dispatch(
      view.state.tr.insertText(text, positionIn(doc, unitId, from), positionIn(doc, unitId, to))
    );
  }

  /**
   * Deletes the last and the first character of the textblock with `unitId`, then types `typed`
   * at its end, in one transaction.
   */
  function dropsTheEnds(view: EditorView, unitId: string, typed: string): void {
    const tr = view.state.tr;
    const end = positionIn(view.state.doc, unitId);
    const start = positionIn(view.state.doc, unitId, 0);
    tr.delete(end - 1, end).delete(start, start + 1);
    tr.insertText(typed, tr.mapping.map(end));
    view.dispatch(tr);
  }

  /**
   * Runs `deliver` as `warned` does, and answers the lines Bob's page warned and the lengths, the
   * unit's and the target's, each alignment was called with: the whole table (`alignTokens`) and
   * the band (`alignTokensBanded`).
   */
  function observe(deliver: () => void) {
    carryPlanner.resetCarryWork();
    const whole = spyOn(alignment, "alignTokens");
    const band = spyOn(alignment, "alignTokensBanded");
    try {
      const warnings = warned(deliver);
      return {
        band: band.mock.calls.map(([unit, target]) => [unit.length, target.length]),
        warnings,
        whole: whole.mock.calls.map(([unit, target]) => [unit.length, target.length]),
      };
    } finally {
      whole.mockRestore();
      band.mockRestore();
    }
  }

  /**
   * Bob, offline, writes as `bob` says while Alice, unseen, writes as `alice` says, then Tabs the
   * unit, or replaces it as `replace` says; Bob reconnects. Answers what `observe` read of the
   * reconnect.
   */
  function bobReconnects(
    room: Room,
    unitId: string,
    bob: (view: EditorView) => void,
    alice: (view: EditorView) => void,
    replace: (room: Room) => void = (tabbed) => alicePresses("Tab")(tabbed, unitId)
  ) {
    room.disconnect(room.bob);
    bob(room.bob.view);
    alice(room.alice.view);
    replace(room);
    room.send(room.alice);
    return observe(() => room.reconnect(room.bob));
  }

  /** Expects `content` of the textblock with `unitId` on both pages and on the server. */
  function expectEverywhere(room: Room, unitId: string, content: Piece[]): void {
    for (const doc of [room.alice.doc, room.bob.doc, room.server]) {
      expect(contentOf(elementById(doc, unitId))).toEqual(content);
    }
  }

  for (const [m, n, reported] of [
    [1_000, 1_000, false],
    [100, 9_900, true],
    [1_000, 2_001, true],
  ] as const) {
    test(`${m} by ${n} characters, Bob's K at the start and Alice's q's at the end: ${reported ? "the band's cells run out, so the element takes the fallback, reported once with the two lengths, and the K is kept, at the element's start" : "the band aligns it, with no fallback, no report and no warning, and the K is kept"}`, async () => {
      expect((m + 1) * (n + 1)).toBeGreaterThan(alignment.ALIGNMENT_BOUND);
      const base = "a".repeat(m - 1);
      const added = "q".repeat(n - base.length);
      const spy = spyReporter();
      await withRoom(
        `- first\n- ${base}\n`,
        { bob: { reporter: spy.reporter }, relay: "room" },
        async (room) => {
          const unit = textblockId(room.bob.view.state.doc, base);
          const observed = bobReconnects(
            room,
            unit,
            (view) => types(view, unit, "K", 0),
            (view) => types(view, unit, added)
          );
          expect(observed).toEqual({
            band: [[m, n]],
            warnings: reported ? fallbackLines([m, n]) : [],
            whole: [],
          });
          expect(carryPlanner.carryWork.alignments).toBe(reported ? 0 : 1);
          expect(spy.enabled).toHaveBeenCalledTimes(reported ? 1 : 0);
          expect(spy.report.mock.calls).toEqual(reported ? [["alignment-fallback", [m, n]]] : []);
          await room.settle();
          expectConverged(room);
          expectEverywhere(room, unit, [
            { marks: AUTHORED, text: "K" },
            { marks: {}, text: base },
            { marks: AUTHORED, text: added },
          ]);
        }
      );
    });
  }

  test("a heavily different copy, 1,000 b's against 1,000 a's and Bob's K: the band runs out of cells, reports once, and keeps the K on every page and the server", async () => {
    const base = "a".repeat(1_000);
    const replacement = "b".repeat(1_000);
    const spy = spyReporter();
    await withRoom(
      `- first\n- ${base}\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, base);
        const observed = bobReconnects(
          room,
          unit,
          (view) => types(view, unit, "K", 0),
          (view) => {
            view.dispatch(
              view.state.tr.insertText(
                replacement,
                positionIn(view.state.doc, unit, 0),
                positionIn(view.state.doc, unit)
              )
            );
          }
        );
        expect(observed).toEqual({
          band: [[1_001, 1_000]],
          warnings: fallbackLines([1_001, 1_000]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_001, 1_000]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [room.alice.doc, room.bob.doc, room.server]) {
          expect(textOf(elementById(doc, unit))).toBe(`K${replacement}`);
        }
      }
    );
  });

  test('with no evidence, all Bob\'s own text in a fallback element reads twice on every page and the server: Alice saw "Note: " and " (see above)", added 1,000 b\'s and Tabbed it', async () => {
    const base = "a".repeat(1_000);
    const half = "a".repeat(500);
    const added = "b".repeat(1_000);
    const spy = spyReporter();
    await withRoom(
      `- first\n- ${base}\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const unit = textblockId(bob.view.state.doc, base);
        types(bob.view, unit, "Note: ", 0);
        types(bob.view, unit, " (see above)", 506);
        room.send(bob);
        types(alice.view, unit, added);
        alicePresses("Tab")(room, unit);
        expect(warned(() => room.send(alice, true))).toEqual(fallbackLines([1_018, 2_018]));
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_018, 2_018]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, unit))).toBe(
            `Note:  (see above)Note: ${half} (see above)${half}${added}`
          );
        }
      }
    );
  });

  test("Bob types w and v after an item's first character; Alice saw both, deleted w and the item's first and last characters, typed 1,000 b's at its end and Tabbed it, in one merged frame: the element takes the fallback, reported once, so w comes back and v reads twice on every page and the server", async () => {
    const text = `P${"a".repeat(999)}Q`;
    const spy = spyReporter();
    await withRoom(
      `- A\n- ${text}\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const v = textblockId(bob.view.state.doc, text);
        types(bob.view, v, "w", 1);
        types(bob.view, v, "v", 2);
        room.send(bob);
        deletes(alice.view, v, 1);
        deletes(alice.view, v, 0);
        deletes(alice.view, v, 1_000);
        types(alice.view, v, "b".repeat(1_000));
        alicePresses("Tab")(room, v);
        expect(observe(() => room.send(alice, true))).toEqual({
          band: [[1_003, 2_000]],
          warnings: fallbackLines([1_003, 2_000]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_003, 2_000]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, v))).toBe(`wvv${"a".repeat(999)}${"b".repeat(1_000)}`);
        }
      }
    );
  });

  test("Bob types w and v at the end of 1,000 a's; Alice saw both, wrote 1,000 b's over the a's and w and Tabbed it, in one merged frame: the element takes the fallback, reported once, the b's name v as their right origin, so w stays deleted and v reads once on every page and the server", async () => {
    const text = "a".repeat(1_000);
    const spy = spyReporter();
    await withRoom(
      `- A\n- ${text}\n`,
      { bob: { reporter: spy.reporter }, relay: "sender" },
      async (room) => {
        const { alice, bob } = room;
        const v = textblockId(bob.view.state.doc, text);
        // Bob's characters carry no mark, so no format item of his stands between Alice's b's and
        // his v, and the room relays her frames as she wrote them: its own encoding would send her
        // b's, which the Tab deletes with their element, collected, naming nothing.
        for (const typed of ["w", "v"]) {
          bob.view.dispatch(bob.view.state.tr.insertText(typed, positionIn(bob.view.state.doc, v)));
        }
        room.send(bob);
        writesOver(alice.view, v, "b".repeat(1_000), 0, 1_001);
        const named: { client: number; clock: number }[] = [];
        for (
          let item = (elementById(alice.doc, v).get(0) as Y.XmlText)._start;
          item;
          item = item.right
        ) {
          if (item.id.client === alice.doc.clientID && item.rightOrigin !== null) {
            named.push({ client: item.rightOrigin.client, clock: item.rightOrigin.clock });
          }
        }
        expect(named).toEqual(liveCharacterIds(alice.doc, v, "v"));
        alicePresses("Tab")(room, v);
        expect(observe(() => room.send(alice, true))).toEqual({
          band: [[1_002, 1_001]],
          warnings: fallbackLines([1_002, 1_001]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_002, 1_001]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(textOf(elementById(doc, v))).toBe(`${"b".repeat(1_000)}v`);
        }
      }
    );
  });

  for (const [name, text, typedAt, rewrite, fallback, small, rewritten] of [
    [
      "V rewritten before y: V takes the fallback, reported once, the b's name y as their right origin, which shows Alice held x, so x stays deleted",
      "a".repeat(1_000),
      undefined,
      (view: EditorView, v: string) => writesOver(view, v, "b".repeat(1_000), 0, 1_000),
      [1_001, 1_001],
      "small",
      `${"b".repeat(1_000)}y`,
    ],
    [
      "y after V's first character, Alice drops V's first and last characters and types 1,000 b's at its end: U aligns by its whole table and V alone takes the fallback, reported once, nothing shows Alice held x or y, so x comes back in U and y reads twice in V",
      `P${"a".repeat(999)}Q`,
      1,
      (view: EditorView, v: string) => dropsTheEnds(view, v, "b".repeat(1_000)),
      [1_002, 2_000],
      "smallx",
      `yy${"a".repeat(999)}${"b".repeat(1_000)}`,
    ],
  ] as const) {
    test(`the mixed transaction on every page and the server, Bob's x in a small item U and y in an item V, which Alice saw, deleted x and Tabbed V, then U, in one merged frame, ${name}`, async () => {
      const spy = spyReporter();
      // As in the row of the b's that name v: Bob's characters carry no mark, and the room
      // relays Alice's frames as she wrote them.
      await withRoom(
        `- A\n- ${text}\n- C\n- small\n`,
        { bob: { reporter: spy.reporter }, relay: "sender" },
        async (room) => {
          const { alice, bob } = room;
          const v = textblockId(bob.view.state.doc, text);
          const u = textblockId(bob.view.state.doc, "small");
          for (const [unit, offset, typed] of [
            [u, undefined, "x"],
            [v, typedAt, "y"],
          ] as const) {
            const at = positionIn(bob.view.state.doc, unit, offset);
            bob.view.dispatch(bob.view.state.tr.insertText(typed, at));
          }
          room.send(bob);
          deletes(alice.view, u, 5);
          rewrite(alice.view, v);
          alicePresses("Tab")(room, v);
          alicePresses("Tab")(room, u);
          expect(observe(() => room.send(alice, true))).toEqual({
            band: [[...fallback]],
            warnings: fallbackLines(fallback),
            whole: [[6, 5]],
          });
          expect(spy.report.mock.calls).toEqual([["alignment-fallback", [...fallback]]]);
          await room.settle();
          expectConverged(room);
          for (const doc of [alice.doc, bob.doc, room.server]) {
            expect([textOf(elementById(doc, u)), textOf(elementById(doc, v))]).toEqual([
              small,
              rewritten,
            ]);
          }
        }
      );
    });
  }

  test("Bob checks a task item nested in an item, adds an item after it and types v after the item's first character; Alice saw all three, dropped the item's first and last characters, typed 1,000 b's at its end, Tabbed it, then unchecked her copy of the task item and deleted her copy of the added item, in one merged frame: the element takes the fallback, reported once, and Bob's page writes back the task item's checked state and the added item with its block id, and v reads twice; Alice's page, whose delete of her copy of the added item is within its 60 s, then deletes it again (decision D8)", async () => {
    const text = `P${"a".repeat(999)}Q`;
    const spy = spyReporter();
    await withRoom(
      `- A\n- ${text}\n  - [ ] T\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const v = textblockId(bob.view.state.doc, text);
        const t = textblockId(bob.view.state.doc, "T");
        const task: unknown = itemOf(bob.view.state.doc, t).node.attrs.blockId;
        if (typeof task !== "string") throw new Error("the task item holds no block id");
        const checks = (view: EditorView, checked: boolean) =>
          view.dispatch(
            view.state.tr.setNodeAttribute(itemOf(view.state.doc, t).pos, "checked", checked)
          );
        checks(bob.view, true);
        const { node, pos } = itemOf(bob.view.state.doc, t);
        const { schema: own } = bob.view.state;
        bob.view.dispatch(
          bob.view.state.tr.insert(
            pos + node.nodeSize,
            own.nodes.list_item.create(
              { blockId: "the-page-s-item" },
              own.nodes.paragraph.create({ blockId: "the-page-s-item-text" }, own.text("N"))
            )
          )
        );
        types(bob.view, v, "v", 1);
        room.send(bob);
        dropsTheEnds(alice.view, v, "b".repeat(1_000));
        alicePresses("Tab")(room, v);
        checks(alice.view, false);
        const added = itemOf(alice.view.state.doc, "the-page-s-item-text");
        alice.view.dispatch(alice.view.state.tr.delete(added.pos, added.pos + added.node.nodeSize));
        const read = (doc: Y.Doc) => {
          const item = elementById(doc, task);
          const items = (item.parent as Y.XmlElement).toArray().map((each) => {
            const listed = each as Y.XmlElement;
            return [listed.getAttribute("blockId"), textOf(listed.get(0) as Y.XmlElement)];
          });
          return {
            checked: item.getAttribute("checked") as unknown,
            items,
            paragraph: textOf(elementById(doc, v)),
          };
        };
        expect(observe(() => room.send(alice, true))).toEqual({
          band: [[1_002, 2_000]],
          warnings: fallbackLines([1_002, 2_000]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_002, 2_000]]]);
        const alices = recordWrites(alice.doc);
        const paragraph = `vv${"a".repeat(999)}${"b".repeat(1_000)}`;
        // The carry's write, in the microtask after the transaction.
        await Promise.resolve();
        expect(read(bob.doc)).toEqual({
          checked: true,
          items: [
            [task, "T"],
            ["the-page-s-item", "N"],
          ],
          paragraph,
        });
        await room.settle();
        expectConverged(room);
        expect(alices.map((write) => [classOf(write), write.inserted])).toEqual([["carry", 0]]);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(read(doc)).toEqual({ checked: true, items: [[task, "T"]], paragraph });
        }
      }
    );
  });

  test("Bob deletes the z of an item; Alice, who did not see it, types a z of her own after the 250th a, drops the item's first and last characters, types 1,000 b's at its end and Tabs it: the element takes the fallback, reported once, its logged delete explains nothing, and on every page and the server the copy's z comes back and Alice's stays, each by its id", async () => {
    const text = `P${"a".repeat(500)}z${"a".repeat(499)}Q`;
    const spy = spyReporter();
    await withRoom(
      `- A\n- ${text}\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const v = textblockId(room.bob.view.state.doc, text);
        let zs: { client: number; clock: number }[] = [];
        const observed = bobReconnects(
          room,
          v,
          (view) => deletes(view, v, 501),
          (view) => {
            types(view, v, "z", 251);
            deletes(view, v, 0);
            deletes(view, v, 1_001);
            types(view, v, "b".repeat(1_000));
          },
          (tabbed) => {
            alicePresses("Tab")(tabbed, v);
            zs = liveCharacterIds(tabbed.alice.doc, v, "z");
          }
        );
        expect(zs.map(({ client }) => client)).toEqual([
          room.alice.doc.clientID,
          room.alice.doc.clientID,
        ]);
        expect(observed).toEqual({
          band: [[1_001, 2_001]],
          warnings: fallbackLines([1_001, 2_001]),
          whole: [],
        });
        expect(spy.report.mock.calls).toEqual([["alignment-fallback", [1_001, 2_001]]]);
        await room.settle();
        expectConverged(room);
        for (const doc of [room.alice.doc, room.bob.doc, room.server]) {
          expect(textOf(elementById(doc, v))).toBe(
            `${"a".repeat(250)}z${"a".repeat(250)}z${"a".repeat(499)}${"b".repeat(1_000)}`
          );
          expect(liveCharacterIds(doc, v, "z")).toEqual(zs);
        }
      }
    );
  });

  /**
   * Bob types K at `typed` into an item that reads `ab` again and again to `length` characters,
   * while Alice, unseen, types q at `changed` and Tabs it: the best alignment leaves the K and the
   * q alone unmatched, so the first band, 9 diagonals wide, holds it where its cells are within
   * the bound.
   */
  async function abItem(length: number, typed: number, changed: number, aligned: boolean) {
    const spy = spyReporter();
    const text = "ab".repeat(length / 2);
    const element = length + 1;
    expect((element + 1) * (element + 1)).toBeGreaterThan(alignment.ALIGNMENT_BOUND);
    await withRoom(
      `- first\n- ${text}\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, text);
        const observed = bobReconnects(
          room,
          unit,
          (view) => types(view, unit, "K", typed),
          (view) => types(view, unit, "q", changed)
        );
        const warnings = aligned ? [] : fallbackLines([element, element]);
        expect(observed).toEqual({ band: [[element, element]], warnings, whole: [] });
        expect(carryPlanner.carryWork.alignments).toBe(aligned ? 1 : 0);
        expect(spy.report.mock.calls).toEqual(
          aligned ? [] : [["alignment-fallback", [element, element]]]
        );
        await room.settle();
        expectConverged(room);
        expectEverywhere(
          room,
          unit,
          aligned
            ? [
                { marks: {}, text: text.slice(0, typed) },
                { marks: AUTHORED, text: "K" },
                { marks: {}, text: text.slice(typed, changed) },
                { marks: AUTHORED, text: "q" },
                { marks: {}, text: text.slice(changed) },
              ]
            : [
                { marks: AUTHORED, text: "K" },
                { marks: {}, text: text.slice(0, changed) },
                { marks: AUTHORED, text: "q" },
                { marks: {}, text: text.slice(changed) },
              ]
        );
      }
    );
  }

  test("a 2,001-character item of alternating a and b whose copy differs in two places: the first band, 8 wide, takes 17,989 cells and aligns it, with no fallback and no report, and the K is carried where Bob typed it", async () => {
    await abItem(2_000, 700, 1_300, true);
  });

  test("a 400,001-character item whose copy differs in one character near the middle: the first band would take 3,599,989 cells, so the element takes the fallback, reported once, and the K is kept, at the element's start", async () => {
    await abItem(400_000, 200_000, 200_010, false);
  });

  test('the reader\'s item: Bob types "Note: " at the start of a 1,200-character item that ends "…the unit tests." and " Add more tests." at its end, and Alice, who saw neither, Tabs it: the band aligns it, nothing is reported or warned, and both runs are kept whole on every page and the server', async () => {
    const spy = spyReporter();
    await withRoom(
      `- first\n- ${UNIT_TESTS_ITEM}\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, UNIT_TESTS_ITEM);
        const observed = bobReconnects(
          room,
          unit,
          (view) => {
            types(view, unit, "Note: ", 0);
            types(view, unit, " Add more tests.");
          },
          () => {}
        );
        await room.settle();
        expectConverged(room);
        expectEverywhere(room, unit, [
          { marks: AUTHORED, text: "Note: " },
          { marks: {}, text: UNIT_TESTS_ITEM },
          { marks: AUTHORED, text: " Add more tests." },
        ]);
        expect(observed).toEqual({ band: [[1_222, 1_200]], warnings: [], whole: [] });
        expect(spy.enabled).not.toHaveBeenCalled();
        expect(spy.report).not.toHaveBeenCalled();
      }
    );
  });

  test("the reader's item, with \" too\" typed first into a small item that Alice's numbering of the list replaces in the same transaction: the band aligns the first and the table the second, and all three runs are kept whole", async () => {
    const spy = spyReporter();
    await withRoom(
      `- first\n- ${UNIT_TESTS_ITEM}\n- small\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, UNIT_TESTS_ITEM);
        const small = textblockId(room.bob.view.state.doc, "small");
        const observed = bobReconnects(
          room,
          unit,
          (view) => {
            types(view, small, " too");
            types(view, unit, "Note: ", 0);
            types(view, unit, " Add more tests.");
          },
          () => {},
          aliceNumbersTheList
        );
        await room.settle();
        expectConverged(room);
        expectEverywhere(room, unit, [
          { marks: AUTHORED, text: "Note: " },
          { marks: {}, text: UNIT_TESTS_ITEM },
          { marks: AUTHORED, text: " Add more tests." },
        ]);
        expectEverywhere(room, small, [
          { marks: {}, text: "small" },
          { marks: AUTHORED, text: " too" },
        ]);
        expect(observed).toEqual({ band: [[1_222, 1_200]], warnings: [], whole: [[9, 5]] });
        expect(carryPlanner.carryWork.alignments).toBe(2);
        expect(spy.report).not.toHaveBeenCalled();
      }
    );
  });

  test('Bob types "the guide and " before "the docs" at the end of a 1,193-character item, and Alice, who saw nothing, Tabs it: the band aligns it, and no "the " is lost', async () => {
    const spy = spyReporter();
    const at = DOCS_ITEM.indexOf("the docs");
    await withRoom(
      `- first\n- ${DOCS_ITEM}\n`,
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const unit = textblockId(room.bob.view.state.doc, DOCS_ITEM);
        const observed = bobReconnects(
          room,
          unit,
          (view) => types(view, unit, "the guide and ", at),
          () => {}
        );
        await room.settle();
        expectConverged(room);
        // Bob's binding writes his typing as y-prosemirror's diff of the text: the "the " he typed
        // first reads as the item's own, so his items are "guide and the " after it, and the
        // authorship mark, which the binding writes by place, was on "guide and " of them. The
        // band matches every character of Alice's copy, and his 14 are carried whole.
        expectEverywhere(room, unit, [
          { marks: {}, text: `${DOCS_ITEM.slice(0, at)}the ` },
          { marks: AUTHORED, text: "guide and " },
          { marks: {}, text: "the docs." },
        ]);
        expect(observed).toEqual({ band: [[1_207, 1_193]], warnings: [], whole: [] });
        expect(spy.report).not.toHaveBeenCalled();
      }
    );
  });

  for (const [added, reported] of [
    ["q", false],
    ["q".repeat(1_001), true],
  ] as const) {
    test(`a 1,000-character item and a small one in one transaction, Alice's numbering, with ${reported ? "1,001 q's" : "a q"} of hers at the end of the first: ${reported ? "the first takes the fallback, reported once, the small one aligns" : "the band aligns the first and the table the small one, with no report"}, and both keep the typed text`, async () => {
      const base = "a".repeat(999);
      const spy = spyReporter();
      await withRoom(
        `- first\n- ${base}\n- small\n`,
        { bob: { reporter: spy.reporter }, relay: "room" },
        async (room) => {
          const big = textblockId(room.bob.view.state.doc, base);
          const small = textblockId(room.bob.view.state.doc, "small");
          const observed = bobReconnects(
            room,
            big,
            (view) => {
              types(view, big, "K", 0);
              types(view, small, "K");
            },
            (view) => types(view, big, added),
            aliceNumbersTheList
          );
          const target = 999 + added.length;
          expect(observed).toEqual({
            band: [[1_000, target]],
            warnings: reported ? fallbackLines([1_000, target]) : [],
            whole: [[6, 5]],
          });
          expect(carryPlanner.carryWork.alignments).toBe(reported ? 1 : 2);
          expect(spy.report.mock.calls).toEqual(
            reported ? [["alignment-fallback", [1_000, target]]] : []
          );
          await room.settle();
          expectConverged(room);
          expectEverywhere(room, big, [
            { marks: AUTHORED, text: "K" },
            { marks: {}, text: base },
            { marks: AUTHORED, text: added },
          ]);
          expectEverywhere(room, small, [
            { marks: {}, text: "small" },
            { marks: AUTHORED, text: "K" },
          ]);
        }
      );
    });
  }

  for (const [where, text, failing] of [
    ["within the bound", "target", "alignTokens"],
    ["above the bound", "a".repeat(999), "alignTokensBanded"],
  ] as const) {
    test(`an allocation failure ${where} takes the fallback, reports the element's lengths and keeps the K, at the element's start`, async () => {
      const spy = spyReporter();
      await withRoom(
        `- first\n- ${text}\n`,
        { bob: { reporter: spy.reporter }, relay: "room" },
        async (room) => {
          const { alice, bob } = room;
          const unit = textblockId(bob.view.state.doc, text);
          types(bob.view, unit, "K");
          types(alice.view, unit, "q");
          alicePresses("Tab")(room, unit);
          const fail = spyOn(alignment, failing).mockImplementation(() => {
            throw new RangeError("allocation refused");
          });
          const length = text.length + 1;
          try {
            // One frame: Alice's Tab, with her q, reaches Bob's K.
            expect(warned(() => room.send(alice, true))).toEqual(fallbackLines([length, length]));
          } finally {
            fail.mockRestore();
          }
          expect(spy.report.mock.calls).toEqual([["alignment-fallback", [length, length]]]);
          await room.settle();
          expectConverged(room);
          expectEverywhere(room, unit, [
            { marks: AUTHORED, text: "K" },
            { marks: {}, text },
            { marks: AUTHORED, text: "q" },
          ]);
        }
      );
    });
  }

  test("an alignment error other than an allocation failure takes no fallback: the page carries nothing for that transaction, reports nothing and warns one line", async () => {
    const spy = spyReporter();
    await withRoom(
      "- first\n- target\n",
      { bob: { reporter: spy.reporter }, relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const unit = textblockId(bob.view.state.doc, "target");
        types(bob.view, unit, "K");
        types(alice.view, unit, "q");
        alicePresses("Tab")(room, unit);
        const fail = spyOn(alignment, "alignTokens").mockImplementation(() => {
          throw new TypeError("alignment defect");
        });
        try {
          expect(warned(() => room.send(alice, true))).toEqual([
            expect.stringContaining("whose reading failed: alignment defect"),
          ]);
        } finally {
          fail.mockRestore();
        }
        expect(spy.report).not.toHaveBeenCalled();
        await room.settle();
        expectConverged(room);
        expectEverywhere(room, unit, [
          { marks: {}, text: "target" },
          { marks: AUTHORED, text: "q" },
        ]);
      }
    );
  });

  for (const delivery of ["a catch-up batch", "a reconnect's SyncStep2"] as const) {
    for (const [added, reported] of [
      ["q", false],
      ["q".repeat(1_001), true],
    ] as const) {
      test(`two pages promote one table at once while the other's frame, with ${reported ? "1,001 q's" : "a q"} of Alice's at its end, replaces a second table's long first body cell, ${reported ? "which takes the fallback: the fallback is reported" : "which the band aligns: nothing is reported"}, the yield keeps one copy, and the page's deliberate delete made before it stays in the log and deletes the copy of its character, through ${delivery}`, async () => {
        const long = "a".repeat(999);
        const spy = spyReporter();
        await withRoom(
          `${TABLE}\n\n| G1 | G2 |\n| --- | --- |\n| ${long} | C2 |\n| D1 | D2 |`,
          { bob: { reporter: spy.reporter }, relay: "room" },
          async (room) => {
            const { alice, bob } = room;
            const carry = structuralCarryOf(bob.view);
            if (carry === undefined) throw new Error("the editor installed no structural carry");
            const [a1, a2, g1, cell, c2] = ["A1", "A2", "G1", long, "C2"].map((text) =>
              textblockId(bob.view.state.doc, text)
            );
            /** The ids of the header text `page`'s header-row delete `promote` wrote. */
            const promotionIds = (page: Page, promote: () => void): string[] => {
              const client = page.doc.clientID;
              const from = Y.getState(page.doc.store, client);
              promote();
              const to = Y.getState(page.doc.store, client);
              return runIds(readPromotionRuns(page.doc, { client, from, to }));
            };
            if (delivery === "a reconnect's SyncStep2") room.disconnect(bob);
            // Both pages delete the first table's header row unseen by each other.
            const bobs = promotionIds(bob, () => {
              placeInCell(bob.view, 0, 0);
              expect(runTableAction(bob.view, tableContext(bob.view), "delete-row")).toBe(true);
            });
            const alices = promotionIds(alice, () => alicePromotes(room));
            // Bob types into the second table's first body cell and deletes the C of C2, which
            // Alice does not see; she ends the long cell with her q's and promotes that row.
            types(bob.view, cell, "K", 0);
            const at = positionIn(bob.view.state.doc, c2, 0);
            bob.view.dispatch(bob.view.state.tr.delete(at, at + 1));
            const logged = () => carry.log.characters(c2).map(({ content }) => content);
            expect([logged(), carry.log.size]).toEqual([["C"], 1]);
            types(alice.view, cell, added);
            caretAt(alice.view, positionIn(alice.view.state.doc, g1));
            expect(runTableAction(alice.view, tableContext(alice.view), "delete-row")).toBe(true);
            const copied = charId(alice.doc, c2, alice.doc.clientID, "C");
            const writes = recordWrites(bob.doc);
            // Alice's frames reach Bob in one transaction: the room's apply of all of them merged,
            // or the server's state encoded against Bob's state vector when he comes back.
            const deliver =
              delivery === "a catch-up batch"
                ? () => room.send(alice, true)
                : () => {
                    room.send(alice);
                    room.reconnect(bob);
                  };
            expect(warned(deliver)).toEqual(
              reported ? fallbackLines([1_000, 999 + added.length]) : []
            );
            const fallback: Parameters<DeliberateDeleteReporter["report"]>[] = [
              ["alignment-fallback", [1_000, 999 + added.length]],
            ];
            expect(spy.report.mock.calls).toEqual(reported ? fallback : []);
            // Bob's own yield, in the transaction that brought Alice's frames, deleted the higher
            // client's copy of the promoted row's text.
            expect([textOf(elementById(bob.doc, a1)), textOf(elementById(bob.doc, a2))]).toEqual([
              "A1",
              "A2",
            ]);
            const yields = writes.filter((write) => write.yielded !== undefined);
            expect(yields.map(classOf)).toEqual(["promotion yield"]);
            expect(
              yields[0].deleted
                .flatMap(({ id, length }) =>
                  Array.from({ length }, (_, k) => `${id.client}:${id.clock + k}`)
                )
                .sort()
            ).toEqual((bob.doc.clientID > alice.doc.clientID ? bobs : alices).sort());
            await room.settle();
            expectConverged(room);
            // The log still holds the delete Bob made before the transaction, and its compensating
            // delete took the copy's C by its id.
            expect([logged(), carry.log.size]).toEqual([["C"], 1]);
            const compensating = writes.filter(
              (write) => write.carry !== undefined && write.inserted === 0
            );
            expect(compensating.map(({ carry: ids }) => ids)).toEqual([
              [{ id: copied, length: 1 }],
            ]);
            const reports: Parameters<DeliberateDeleteReporter["report"]>[] = [
              ...(reported ? fallback : []),
              ["fresh-character"],
            ];
            expect(spy.report.mock.calls).toEqual(reports);
            for (const doc of [alice.doc, bob.doc, room.server]) {
              expect(textOf(elementById(doc, a1))).toBe("A1");
              expect(textOf(elementById(doc, a2))).toBe("A2");
              expect(textOf(elementById(doc, c2))).toBe("2");
            }
            expectEverywhere(room, cell, [
              { marks: AUTHORED, text: "K" },
              { marks: {}, text: long },
              { marks: AUTHORED, text: added },
            ]);
          }
        );
      });
    }
  }
});

describe("case 1: a third writer's duplicate character, with the third writer's page carrying too", () => {
  /** Client ids for Bob and Carol: the lower client's y stands first in the element. */
  const LOW = 10;
  const HIGH = 20;

  for (const [size, text] of [
    ["at its own size", "B"],
    [
      "inside an element whose whole table is above the bound, which the band aligns",
      `B${"a".repeat(998)}`,
    ],
  ] as const) {
    for (const lower of ["Bob", "Carol"] as const) {
      test(`${size}, ${lower} the lower client: Bob's y and Carol's y both stay on every page and on the server`, async () => {
        await withRoom(`- A\n- ${text}\n`, { carol: true, relay: "room" }, async (room) => {
          const { alice, bob, carol } = room;
          if (carol === undefined) throw new Error("the room has no third page");
          bob.doc.clientID = lower === "Bob" ? LOW : HIGH;
          carol.doc.clientID = lower === "Bob" ? HIGH : LOW;
          const unit = textblockId(bob.view.state.doc, text);
          // Bob and Carol each type y at the end of B, unseen by the other.
          for (const page of [bob, carol]) {
            caretAt(page.view, positionIn(page.view.state.doc, unit));
            typeText(page.view, "y");
          }
          // Alice takes Bob's y alone and Tabs B; Bob and Carol take each other's y, then the Tab.
          room.disconnect(carol);
          room.send(bob);
          alicePresses("Tab")(room, unit);
          room.reconnect(carol);
          room.send(alice);
          await room.settle();
          expectConverged(room);
          const names = new Map([
            [alice.doc.clientID, "alice"],
            [bob.doc.clientID, "bob"],
            [carol.doc.clientID, "carol"],
          ]);
          for (const doc of [alice.doc, bob.doc, carol.doc, room.server]) {
            // Alice's copy of Bob's y, which she saw, then the y Bob and the y Carol carried back,
            // the lower client's first: the typist's y twice and the third writer's once.
            expect(liveCharacterIds(doc, unit, "y").map(({ client }) => names.get(client))).toEqual(
              ["alice", ...(lower === "Bob" ? ["bob", "carol"] : ["carol", "bob"])]
            );
            expect(contentOf(elementById(doc, unit))).toEqual([
              { marks: {}, text },
              { marks: AUTHORED, text: "yyy" },
            ]);
          }
        });
      });
    }
  }
});

describe("an error in one carry's write or content drops that carry alone", () => {
  test("a compensating delete whose write fails still lets the carry's text in, with one warning", async () => {
    await withRoom(AZB_LIST, { relay: "room" }, async (room) => {
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "azb");
      // A text carry and a compensating delete in one plan.
      deletesTheZ(bob.view, unitId);
      caretAt(bob.view, positionIn(bob.view.state.doc, unitId));
      typeText(bob.view, "K");
      caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
      expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      const fail = spyOn(itemRanges, "deleteItemRanges").mockImplementationOnce(() => {
        throw new Error("delete refused");
      });
      try {
        const warnings = await carryWarnings(async () => {
          room.send(alice);
          await Promise.resolve();
        });
        expect(warnings).toEqual([expect.stringContaining("whose write failed: delete refused")]);
      } finally {
        fail.mockRestore();
      }
      await room.settle();
      expectConverged(room);
      for (const doc of [alice.doc, bob.doc, room.server]) {
        expect(textOf(elementById(doc, unitId))).toBe("azbK");
      }
    });
  });

  test("content the schema refuses drops its own transaction's carry, and the carry of another transaction in the same microtask is written", async () => {
    await withRoom(
      "- first\n- alpha\n\nGap\n\n- second\n- bravo",
      { relay: "room" },
      async (room) => {
        const { alice, bob } = room;
        const units = ["alpha", "bravo"].map((text) => textblockId(bob.view.state.doc, text));
        for (const [unit, typed] of [
          [units[0], "X"],
          [units[1], "Y"],
        ] as const) {
          caretAt(bob.view, positionIn(bob.view.state.doc, unit));
          typeText(bob.view, typed);
        }
        // Two Tabs, two frames: two transactions whose carries one microtask writes.
        for (const unit of units) alicePresses("Tab")(room, unit);
        const { schema: own } = bob.view.state;
        const refuse = spyOn(own, "text").mockImplementation((text, marks) => {
          if (text === "X") throw new RangeError("the schema refuses X");
          return Object.getPrototypeOf(own).text.call(own, text, marks);
        });
        try {
          const warnings = await carryWarnings(async () => {
            room.send(alice);
            await Promise.resolve();
          });
          expect(warnings).toEqual([
            expect.stringContaining("whose reading failed: the schema refuses X"),
          ]);
        } finally {
          refuse.mockRestore();
        }
        await room.settle();
        expectConverged(room);
        for (const doc of [alice.doc, bob.doc, room.server]) {
          expect(units.map((unit) => textOf(elementById(doc, unit)))).toEqual(["alpha", "bravoY"]);
        }
      }
    );
  });
});

test("a thrown planner error leaves the update applied, the document intact and later listeners running", async () => {
  await withRoom(TAB_LIST, { relay: "room" }, async (room) => {
    const { bob } = room;
    const unit = textblockId(bob.view.state.doc, "KTARGET");
    typesKept(bob.view, unit);
    alicePresses("Tab")(room, unit);
    let applied = false;
    const later = (transaction: Y.Transaction) => {
      if (!transaction.local) applied = true;
    };
    bob.doc.on("afterTransaction", later);
    const fail = spyOn(carryPlanner, "planCarry").mockImplementation(() => {
      throw new Error("planner refused");
    });
    const warn = spyOn(console, "warn").mockImplementation(() => {});
    try {
      expect(() => room.send(room.alice)).not.toThrow();
      expect(applied).toBe(true);
      expect(warn.mock.calls).toEqual([[expect.stringContaining("origin relay")]]);
      expect(String(warn.mock.calls[0][0])).toContain("planner refused");
    } finally {
      warn.mockRestore();
      fail.mockRestore();
      bob.doc.off("afterTransaction", later);
    }
    await room.settle();
    expectConverged(room);
    expect(textOf(elementById(bob.doc, unit))).toBe("KTARGET");
  });
});
